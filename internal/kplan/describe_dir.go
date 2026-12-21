package kplan

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/fsutil"
	"github.com/kplan-k8s/cli/internal/kclmod"
	"github.com/kplan-k8s/cli/internal/runner"
	"github.com/kplan-k8s/cli/internal/source"
	"github.com/kplan-k8s/cli/internal/spec"
	"github.com/kplan-k8s/cli/internal/workspace"
)

// A package directory is described for the platform of --platform or of the application
// spec in the current directory or above; without either, with the schema version the
// package declares and a stand-in engine (describeWithoutPlatform).

// packageDirTarget returns the absolute directory of target if it is a package directory
// (or its kplan.yaml): one whose kplan.yaml is a KPlanPackage.
func packageDirTarget(target string) (string, bool) {
	dir := target
	if filepath.Base(dir) == spec.ManifestFile {
		dir = filepath.Dir(dir)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", false
	}
	if fileKind(filepath.Join(dir, spec.ManifestFile)) != spec.KindPackage {
		return "", false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	return abs, true
}

// fileKind returns the kind of the manifest at path ("" if none).
func fileKind(path string) string {
	var h struct {
		Kind string `yaml:"kind"`
	}
	if spec.ReadYAML(path, &h) != nil {
		return ""
	}
	return h.Kind
}

// describePackageDirTarget returns the application spec to describe the package directory
// dir with, as describeTarget does for a package reference: the platform of the application
// spec in the current directory or above, or of --platform; nil without either.
func describePackageDirTarget(opts DescribeOptions, run *RunOptions, dir string) (app *spec.KPlan, specfile, top, state string, err error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, "", "", "", err
	}
	top = repository(cwd)
	rel, err := filepath.Rel(top, cwd)
	if err != nil {
		return nil, "", "", "", err
	}
	run.NoLock = true // a lock there is for another package
	run.Package = dir // as --package: the directory replaces the spec's package
	src := spec.Source{Type: spec.Path, URL: dir}
	if found, err := fsutil.FindUp(top, rel, opts.Spec); err == nil && fileKind(found) == spec.KindKPlan {
		specfile = found
		if app, err = spec.LoadKPlanFor(specfile, top, src, opts.Log); err != nil && opts.Platform == "" {
			return nil, "", "", "", fmt.Errorf("%s: %w; or name the platform with --platform DIR", specfile, err)
		}
	}
	if app == nil {
		if opts.Platform == "" {
			return nil, "", "", "", nil
		}
		// --platform replaces the platform (localOverrides)
		specfile = filepath.Join(cwd, opts.Spec)
		app = &spec.KPlan{EnforceLocks: true, Package: src, Platform: spec.Source{Type: spec.Path, URL: "."}}
	}
	state = filepath.Join(workspace.Root(), "describe", shortHash(filepath.Dir(specfile)+"\n"+dir))
	return app, specfile, top, state, nil
}

// standInEngine is the engine of a description without a platform: evaluating a package's
// metadata compiles the package, so the names it uses must exist, but none is called.
const standInEngine = `# Stand-in engine of kplan describe without a platform: names only, never called.
render = lambda app: any, settings: any, config: any -> any { [] }
renderResources = lambda app: any, settings: any -> any { [] }
instanceName = lambda -> str { "" }
`

// describeWithoutPlatform describes the package directory dir without a platform: its
// metadata evaluated with the schema version the package declares and a stand-in engine;
// if that fails (no registry, an engine function the stand-in lacks), what needs no
// evaluation, with a note.
func describeWithoutPlatform(ctx context.Context, dir string, opts DescribeOptions) (*Description, error) {
	p, err := spec.LoadPackage(filepath.Join(dir, spec.ManifestFile))
	if err != nil {
		return nil, err
	}
	name := p.Name
	if name == "" {
		name = filepath.Base(dir)
	}
	d := &Description{
		Package: DescribedPackage{Name: name, Category: p.Category, Version: string(p.Version),
			Schema: string(p.SchemaVersion), Source: describeSource(spec.Source{Type: spec.Path, URL: dir})},
		WithoutPlatform: true,
	}
	files, err := packageSources(dir)
	if err != nil {
		return nil, err
	}
	d.Configuration = configurationSchemas(files)
	hasMetadata := false
	for _, f := range files {
		if topLevelMetadata.Match(f.data) {
			hasMetadata = true
		}
	}
	platformNote := "described without a platform (--platform DIR, or an application spec here or above): " +
		"the toolchain that renders it and whether the platform provides its handlers depend on the platform"
	if !hasMetadata {
		d.Notes = append(d.Notes, platformNote,
			"the package declares no metadata at the top level of its module (metadata = schema.Metadata {...}): owner, storage requirements and handlers are not known")
		return d, nil
	}
	for _, f := range files {
		if importsCRS.Match(f.data) {
			d.Notes = append(d.Notes, platformNote,
				"images, storage requirements and handlers not known: the package uses custom resource handlers (import crs), whose modules only a platform provides")
			return d, nil
		}
	}
	meta, schemaVersion, err := evalStandalone(ctx, dir, name, p.SchemaVersion, opts)
	if err != nil {
		d.Notes = append(d.Notes, platformNote,
			"images, storage requirements and handlers not known: evaluating the metadata failed: "+evalReason(err))
		return d, nil
	}
	applyMetadata(d, meta, nil)
	d.Notes = append(d.Notes, platformNote+"; evaluated with schema "+string(schemaVersion)+
		" (the newest compatible with "+string(p.SchemaVersion)+", which the package is written for) and a stand-in engine")
	return d, nil
}

// evalStandalone evaluates the top-level metadata of the package in dir (imported as
// packages.<name>) in a temporary workspace: the schema (see fetchCompatibleSchema), the
// stand-in engine, the package. It returns the metadata and the schema version used.
func evalStandalone(ctx context.Context, dir, name string, written spec.Version, opts DescribeOptions) (map[string]any, spec.Version, error) {
	if written == "" {
		return nil, "", fmt.Errorf("the package's kplan.yaml names no schema version (spec.schema.version)")
	}
	tmp, err := os.MkdirTemp("", "kplan-describe-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmp)
	f := &source.Fetcher{Root: tmp, Runner: &runner.Runner{Log: opts.Log, Debug: opts.Stderr}, Log: opts.Log}
	schemaVersion, err := fetchCompatibleSchema(ctx, f, written)
	if err != nil {
		return nil, "", err
	}
	meta, err := evalInWorkspace(ctx, tmp, dir, name, opts)
	return meta, schemaVersion, err
}

// fetchCompatibleSchema fetches into the fetcher's root the schema a platform would render a
// package written for schema written with: the newest release whose compatibility
// (compatible.packages) reaches back to written, as published in the schema's registry.
func fetchCompatibleSchema(ctx context.Context, f *source.Fetcher, written spec.Version) (spec.Version, error) {
	src := spec.Source{Type: spec.OCI, URL: constants.SchemaOCI()}
	tags, err := f.Tags(ctx, src)
	if err != nil {
		return "", err
	}
	var candidates []string
	for _, t := range tags {
		if _, ok := spec.ParseVersion(t); ok && spec.CompareVersions(t, string(written)) >= 0 {
			candidates = append(candidates, t)
		}
	}
	slices.SortFunc(candidates, func(a, b string) int { return spec.CompareVersions(b, a) })
	dir := filepath.Join(f.Root, spec.ModuleSchema)
	for _, v := range candidates {
		src.Version = spec.Version(v)
		if _, err := f.Fetch(ctx, spec.ModuleSchema, src); err != nil {
			return "", err
		}
		compat, err := compatibility(dir, src.Version)
		if err == nil && within(written, compat.Packages, src.Version) {
			return src.Version, nil
		}
		if err := os.RemoveAll(dir); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("no schema release in %s renders packages written for %s", constants.SchemaOCI(), written)
}

// evalInWorkspace evaluates the metadata of the package in dir in the workspace tmp, which
// has the schema: it adds the stand-in engine, the package root and an application.
func evalInWorkspace(ctx context.Context, tmp, dir, name string, opts DescribeOptions) (map[string]any, error) {
	engine := filepath.Join(tmp, spec.ModuleEngine)
	if err := os.MkdirAll(engine, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(engine, "engine.k"), []byte(standInEngine), 0o644); err != nil {
		return nil, err
	}
	if err := kclmod.WritePaths(engine, spec.ModuleEngine, "0.0.0", nil); err != nil {
		return nil, err
	}
	// the package root: packages/<name>, the package directory itself
	pkgRoot := filepath.Join(tmp, spec.ModulePackages)
	if err := os.MkdirAll(pkgRoot, 0o755); err != nil {
		return nil, err
	}
	if err := os.Symlink(dir, filepath.Join(pkgRoot, name)); err != nil {
		return nil, err
	}
	if err := writeRootMod(pkgRoot, ""); err != nil {
		return nil, err
	}
	app := filepath.Join(tmp, "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		return nil, err
	}
	var deps []kclmod.Dep
	for _, m := range []string{spec.ModuleSchema, spec.ModulePackages, spec.ModuleEngine} {
		deps = append(deps, kclmod.Dep{Name: m, Path: "../" + m})
	}
	if err := kclmod.WritePaths(app, "kplan", constants.DefaultAppVersion, deps); err != nil {
		return nil, err
	}
	main := fmt.Sprintf("import packages.%s as pkg\n\nmetadata = pkg.metadata\n", name)
	if err := os.WriteFile(filepath.Join(app, "main.k"), []byte(main), 0o644); err != nil {
		return nil, err
	}
	r, done, err := kclRunner(opts.Log, opts.Stderr)
	if err != nil {
		return nil, err
	}
	defer done()
	out, err := r.Run(ctx, app, "kcl", "run", filepath.Join(app, "main.k"), "--format", "json")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Metadata map[string]any `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return nil, fmt.Errorf("the metadata kcl printed: %w", err)
	}
	if doc.Metadata == nil {
		doc.Metadata = map[string]any{}
	}
	return doc.Metadata, nil
}

// importsCRS matches the import of the custom resource handlers' module.
var importsCRS = regexp.MustCompile(`(?m)^import\s+crs\b`)

// kclError matches kcl's explanation in its error output, e.g. "attribute 'x' not found in
// 'module 'engine”" (the stand-in engine lacks a function the package uses).
var kclError = regexp.MustCompile(`(?m)(attribute '[^']*' not found in .*|cannot find the module .*|pkgpath .* not found.*)$`)

// ansi matches terminal color sequences.
var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

// evalReason returns why evaluating the metadata failed: kcl's explanation if found, else
// the first line of err.
func evalReason(err error) string {
	msg := ansi.ReplaceAllString(err.Error(), "")
	if m := kclError.FindString(msg); m != "" {
		return strings.TrimSpace(m)
	}
	line, _, _ := strings.Cut(msg, "\n")
	return line
}
