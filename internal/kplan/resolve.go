// Package kplan implements the resolve and render commands on top of the spec,
// lock and source packages.
package kplan

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/source"
	"github.com/kplan-k8s/cli/internal/spec"
	"github.com/kplan-k8s/cli/internal/workspace"
)

// ResolveOptions are the command line flags.
type ResolveOptions struct {
	Spec string // path of kplan.yaml
	Lock string // path of the lock file
	// CustomOCI is an OCI base searched first for the oci modules: CUSTOM_OCI/<last
	// element of the module's URL>. The lock records where a module came from.
	CustomOCI string
	Log       *diag.Logger
	// Stderr receives the output of external tools with --debug.
	Stderr io.Writer
	// Prepare, if set, writes the generated files into the checkout after the
	// lock file, as Prepare does, from the modules resolve fetched. Its Spec and
	// Lock are those of the resolve.
	Prepare *PrepareOptions
	// Memo, if set, is shared by the resolves of one command (resolve DIR): each module
	// is downloaded once.
	Memo *source.Memo
	// Show lists the resolved modules (also with -v); Colors colors the output (on a terminal).
	Show, Colors bool
	// Quiet leaves out the notes about modules taken from CUSTOM_OCI.
	Quiet bool
}

// Resolve downloads the application's package and platform, the engine and schema
// the platform names and the engine's dependencies, checks that they agree on the
// schema version, and writes the lock file. With opts.Prepare, it then prepares
// the checkout without fetching the modules again.
func Resolve(ctx context.Context, opts ResolveOptions) error {
	app, err := spec.LoadKPlanIn(opts.Spec, repository(filepath.Dir(opts.Spec)), opts.Log)
	if err != nil {
		return err
	}
	warnings, err := spec.RenovateWarnings(opts.Spec)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Fprintln(opts.Stderr, "warning:", w)
	}
	// With prepare, the modules are fetched into the cache, where the workspace
	// becomes the cached one for the new lock, as render and prepare use it.
	newWorkspace := func() (*workspace.Workspace, error) { return workspace.New("", opts.Log) }
	if opts.Prepare != nil {
		newWorkspace = func() (*workspace.Workspace, error) { return workspace.NewStaging(opts.Log) }
	}
	ws, err := newWorkspace()
	if err != nil {
		return err
	}
	defer ws.Close()

	m := newModules(ws.Dir, opts.Spec, repository(filepath.Dir(opts.Spec)), opts.Log, opts.Stderr)
	m.customOCI = opts.CustomOCI
	show := (opts.Show || opts.Log.IsVerbose()) && opts.Stderr != nil
	if !show && !opts.Quiet && opts.Stderr != nil {
		// a module from CUSTOM_OCI is noted; the list of --show marks it instead
		m.notes, m.notesColors = opts.Stderr, opts.Colors
	}
	m.fetcher.Memo = opts.Memo
	l, err := resolveModules(ctx, m, app, opts.Spec)
	if err != nil {
		return err
	}
	warnCredentials(opts.Stderr, l, "they are written to the lock file "+opts.Lock)
	if err := lock.Write(opts.Lock, l, opts.Log); err != nil {
		return err
	}
	if show {
		writeResolved(opts.Stderr, opts.Lock, l, ws.Dir, opts.Colors)
	} else if opts.Stderr != nil {
		writeResult(opts.Stderr, opts.Lock, l, ws.Dir, opts.Colors)
	}
	if opts.Prepare == nil {
		return nil
	}
	if err := prepareResolved(ctx, ws, m, opts); err != nil {
		return fmt.Errorf("%s was written, but preparing the checkout failed (run 'kplan prepare %s' to retry): %w", opts.Lock, opts.Spec, err)
	}
	return nil
}

// prepareResolved installs the resolve's workspace as the cached one of the lock
// just written and prepares the checkout from it. For a lock taking modules from
// the spec's repository, it becomes the shared cache of the oci and git modules
// instead, without the copies of the path sources.
func prepareResolved(ctx context.Context, ws *workspace.Workspace, m *modules, opts ResolveOptions) error {
	// The lock as render and prepare read it, for its hash (the cache key).
	l, err := lock.Load(opts.Lock, opts.Log)
	if err != nil {
		return err
	}
	p := *opts.Prepare
	p.Spec, p.Lock = opts.Spec, opts.Lock
	if hasLocal(l) {
		for _, e := range l.Entries {
			if e.Source.Type == spec.Path {
				if err := os.RemoveAll(filepath.Join(ws.Dir, e.Name)); err != nil {
					return err
				}
			}
		}
		pinned, err := installPinned(ws, l)
		if err != nil {
			return err
		}
		defer pinned.Close()
		return prepareCheckout(l, p, func(e lock.Entry) string { return m.moduleDir(l, e, pinned.Dir) })
	}
	dir, _, err := cachedWorkspace(ctx, m, l, opts.Lock, ws, p.Version, p.Stderr)
	if err != nil {
		return err
	}
	return prepareCheckout(l, p, inWorkspace(dir))
}

// writeResolved lists the modules of the lock written to lockPath, from the workspace
// root: name (bold), version (green; a path source's own) and source, yellow with the
// reason where it is not the one the specs name: a module from CUSTOM_OCI, the schema or
// a KCL module from the mirror of KPLAN_SCHEMA_OCI, KPLAN_SCHEMA_GIT or KPLAN_KCL_OCI.
func writeResolved(w io.Writer, lockPath string, l *lock.Lock, root string, colors bool) {
	type row struct{ name, version, source, why string }
	var rows []row
	widths := [2]int{}
	for _, e := range l.Entries {
		r := row{name: e.Name, version: string(e.Source.Version), source: describeSource(e.Source)}
		if r.version == "" {
			r.version = checkoutVersion(filepath.Join(root, e.Name))
		}
		switch {
		case e.Requested != "":
			r.why = "CUSTOM_OCI, for " + diag.Redact(e.Requested)
		case e.Name == spec.ModuleSchema:
			r.why = mirrorOf(e.Source.URL, constants.SchemaOCIEnv, constants.SchemaGitEnv)
		case e.Role == lock.RoleDependency:
			r.why = mirrorOf(e.Source.URL, constants.KCLOCIEnv)
		}
		widths[0] = max(widths[0], len(r.name))
		widths[1] = max(widths[1], len(r.version))
		rows = append(rows, r)
	}
	fmt.Fprintf(w, "%s:\n", lockPath)
	for _, r := range rows {
		source := r.source
		if r.why != "" {
			source = diag.Paint(colors, diag.Yellow, source+" ("+r.why+")")
		}
		fmt.Fprintf(w, "  %s%s  %s%s  %s\n",
			diag.Paint(colors, diag.Bold, r.name), strings.Repeat(" ", widths[0]-len(r.name)),
			diag.Paint(colors, diag.Green, r.version), strings.Repeat(" ", widths[1]-len(r.version)), source)
	}
}

// writeResult prints the package of the lock written to lockPath, from the workspace root:
// "<lock>: <category>/<name> <version>", the name bold and the version green; one from
// CUSTOM_OCI is marked (yellow).
func writeResult(w io.Writer, lockPath string, l *lock.Lock, root string, colors bool) {
	e, ok := l.Get(spec.ModulePackages)
	if !ok {
		return
	}
	dir := filepath.Join(root, spec.ModulePackages)
	name, version := path.Base(strings.TrimRight(diag.Redact(e.Source.URL), "/")), string(e.Source.Version)
	if p, err := spec.LoadPackage(filepath.Join(dir, spec.ManifestFile)); err == nil {
		if p.Name != "" {
			name = p.Name
		}
		if p.Category != "" {
			name = p.Category + "/" + name
		}
		if version == "" {
			version = string(p.Version)
		}
	}
	if version == "" {
		version = checkoutVersion(dir)
	}
	custom := ""
	if e.Requested != "" {
		custom = " " + diag.Paint(colors, diag.Yellow, "(CUSTOM_OCI)")
	}
	fmt.Fprintf(w, "%s: %s %s%s\n", lockPath, diag.Paint(colors, diag.Bold, name), diag.Paint(colors, diag.Green, version), custom)
}

// mirrorOf names the environment variable whose mirror url comes from, "" for none.
func mirrorOf(url string, envs ...string) string {
	for _, env := range envs {
		if v := strings.TrimSuffix(os.Getenv(env), "/"); v != "" && (url == v || strings.HasPrefix(url, v+"/")) {
			return env
		}
	}
	return ""
}

// skipSpecDirs are not searched for application specs: tools' and build output and test data.
var skipSpecDirs = map[string]bool{"build": true, "dist": true, "testdata": true, "node_modules": true, "vendor": true}

// FindSpecs returns the application specs (kplan.yaml of kind KPlan) in dir and below,
// sorted, so that a spec comes before the overlays below it. Hidden directories and
// skipSpecDirs are left out, and so are bases (spec.IsBase): specs for the ones below them,
// without a package.
func FindSpecs(dir string) ([]string, error) {
	var specs []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != dir && (strings.HasPrefix(d.Name(), ".") || skipSpecDirs[d.Name()]) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != spec.ManifestFile {
			return nil
		}
		var h struct {
			APIVersion string `yaml:"apiVersion"`
			Kind       string `yaml:"kind"`
		}
		if err := spec.ReadYAML(p, &h); err != nil || h.APIVersion != spec.APIVersion || h.Kind != spec.KindKPlan {
			return nil
		}
		base, err := spec.IsBase(p, repository(filepath.Dir(p)))
		if err != nil {
			return err
		}
		if !base {
			specs = append(specs, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(specs)
	return specs, nil
}
