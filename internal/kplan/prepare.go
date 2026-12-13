package kplan

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/generate"
	"github.com/kplan-k8s/cli/internal/kclmod"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/spec"
	"github.com/kplan-k8s/cli/internal/workspace"
)

// PrepareOptions are the inputs of Prepare.
type PrepareOptions struct {
	Spec     string // path of kplan.yaml
	Lock     string // path of the lock file
	CRS      string // directory of the crs module to write; "" for none
	Platform string // platform module to write handlers.k into; "" for none
	Log      *diag.Logger
	Stderr   io.Writer
	Version  string // of kplan, written into the generated files
	Check    bool   // only check that the files exist and match the lock
}

// Prepare writes the generated files into a checkout, for developers: with a crs
// directory, the crs module (crs.k, and a kcl.mod pointing to the handlers) and, with
// a platform directory, its handlers.k. Package authors need neither: `run` generates
// them in its workspace. The handlers are those of the workspace render uses
// for the lock, set up if it is not cached; for a lock taking modules from the
// spec's repository, those of the shared cache or the checkout.
func Prepare(ctx context.Context, opts PrepareOptions) error {
	app, err := spec.LoadKPlanIn(opts.Spec, repository(filepath.Dir(opts.Spec)), opts.Log)
	if err != nil {
		return err
	}
	l, err := lock.Load(opts.Lock, opts.Log)
	if err != nil {
		return err
	}
	if err := checkLockCurrent(app, l, opts.Spec, opts.Lock); err != nil {
		return err
	}
	if opts.CRS == "" && opts.Platform == "" {
		fmt.Fprintf(opts.Stderr, "nothing to prepare for %s: give --crs DIR or --platform DIR\n", opts.Spec)
		return nil
	}
	if opts.Check {
		return checkGenerated(opts, l)
	}
	if hasLocal(l) {
		m := newModules("", opts.Spec, repository(filepath.Dir(opts.Spec)), opts.Log, opts.Stderr)
		pinned, err := pinnedModules(ctx, m, l, opts.Lock)
		if err != nil {
			return err
		}
		defer pinned.Close()
		return prepareCheckout(l, opts, func(e lock.Entry) string { return m.moduleDir(l, e, pinned.Dir) })
	}
	ws, err := workspace.New(l.Hash, opts.Log)
	if err != nil {
		return fmt.Errorf("prepare: unable to create workspace: %w", err)
	}
	defer ws.Close()
	if !ws.Cached {
		m := newModules(ws.Dir, opts.Spec, repository(filepath.Dir(opts.Spec)), opts.Log, opts.Stderr)
		if err := fetchLocked(ctx, m, l, opts.Lock); err != nil {
			return err
		}
		if _, err := cachePackage(ws.Dir, l); err != nil {
			return err
		}
		if err := writeWorkspaceFiles(ws.Dir, l, opts.Version, opts.Stderr); err != nil {
			return err
		}
	}
	return prepareCheckout(l, opts, inWorkspace(ws.Dir))
}

// inWorkspace locates the modules of a lock in the workspace root.
func inWorkspace(root string) func(lock.Entry) string {
	return func(e lock.Entry) string { return filepath.Join(root, e.Name) }
}

// prepareCheckout writes the generated files into the checkout; dirOf locates
// the lock's modules.
func prepareCheckout(l *lock.Lock, opts PrepareOptions, dirOf func(lock.Entry) string) error {
	in, err := generateInput(l, opts.Version, dirOf)
	if err != nil {
		return err
	}

	if opts.CRS != "" {
		if err := writeCRS(l, opts, in, dirOf); err != nil {
			return err
		}
	}
	return writeHandlersK(l, opts, in, dirOf)
}

// writeCRS writes the crs module: crs.k and a kcl.mod pointing to the handlers.
func writeCRS(l *lock.Lock, opts PrepareOptions, in generate.Input, dirOf func(lock.Entry) string) error {
	if err := os.MkdirAll(opts.CRS, 0o755); err != nil {
		return err
	}
	var deps []kclmod.Dep
	handlers := l.Names(lock.RoleHandler)
	for _, h := range handlers {
		e, _ := l.Get(h)
		rel, err := relativePath(opts.CRS, dirOf(e))
		if err != nil {
			return err
		}
		deps = append(deps, kclmod.Dep{Name: h, Path: rel})
	}
	if err := kclmod.WritePaths(opts.CRS, spec.ModuleCRS, CRSVersion, deps); err != nil {
		return err
	}
	opts.Log.Verbosef("Wrote %s", filepath.Join(opts.CRS, "kcl.mod"))
	return writeFile(filepath.Join(opts.CRS, generate.CRSFile), generate.CRSK(in), opts.Log)
}

// writeHandlersK writes handlers.k into the platform module opts.Platform, if given.
func writeHandlersK(l *lock.Lock, opts PrepareOptions, in generate.Input, dirOf func(lock.Entry) string) error {
	handlers := l.Names(lock.RoleHandler)
	if opts.Platform == "" {
		return nil
	}
	if err := writeFile(filepath.Join(opts.Platform, generate.HandlersFile), generate.HandlersK(in), opts.Log); err != nil {
		return err
	}
	// The platform's kcl.mod is the developer's: report what it lacks.
	kclMod, err := kclModDependencies(filepath.Join(opts.Platform, "kcl.mod"))
	if err != nil {
		fmt.Fprintf(opts.Stderr, "warning: %s; it must list the handlers as dependencies\n", err)
		return nil
	}
	for _, h := range handlers {
		if !slices.Contains(kclMod, h) {
			e, _ := l.Get(h)
			fmt.Fprintf(opts.Stderr, "warning: %s does not list handler '%s' as dependency; add %s = { path = \"%s\" }\n",
				filepath.Join(opts.Platform, "kcl.mod"), h, h, mustRel(opts.Platform, dirOf(e)))
		}
	}
	return nil
}

// checkGenerated checks that the generated files of a checkout exist and were
// generated from the lock's digests (their lock line), without fetching anything.
func checkGenerated(opts PrepareOptions, l *lock.Lock) error {
	platform, _ := l.Get(spec.ModulePlatform)
	in := generate.Input{PlatformDigest: platform.Digest}
	for _, e := range l.Entries {
		if e.Role == lock.RoleHandler {
			in.Handlers = append(in.Handlers, generate.Handler{Name: e.Name, Digest: e.Digest})
		}
	}
	var files []string
	// Without handlers, nothing uses crs in a checkout.
	if opts.CRS != "" && len(in.Handlers) > 0 {
		files = append(files, filepath.Join(opts.CRS, generate.CRSFile))
	}
	if opts.Platform != "" {
		files = append(files, filepath.Join(opts.Platform, generate.HandlersFile))
	}
	var problems []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		switch {
		case err != nil:
			problems = append(problems, f+" is missing")
		case generate.FileLockLine(string(data)) != in.LockLine():
			problems = append(problems, f+" is stale (lock digests differ)")
		default:
			opts.Log.Verbosef("%s is up to date", f)
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s; run 'kplan prepare %s'", strings.Join(problems, "; "), opts.Spec)
	}
	return nil
}

func writeFile(path, content string, log *diag.Logger) error {
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	log.Verbosef("Wrote %s", path)
	return nil
}

// relativePath returns target relative to dir, both made absolute first.
func relativePath(dir, target string) (string, error) {
	absDir, err := physical(dir)
	if err != nil {
		return "", err
	}
	absTarget, err := physical(target)
	if err != nil {
		return "", err
	}
	return filepath.Rel(absDir, absTarget)
}

// physical returns the absolute path of p with symbolic links resolved, as the file system
// resolves ".." in a relative path: from a directory below a link (macOS: /var is
// /private/var), a path relative to the link's name would miss its target. A path that does
// not exist (yet) stays as it is.
func physical(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

func mustRel(dir, target string) string {
	rel, err := relativePath(dir, target)
	if err != nil {
		return target
	}
	return rel
}

var (
	lineRE          = regexp.MustCompile(`\r?\n`)
	tableRE         = regexp.MustCompile(`^\s*\[(.*)\]\s*$`)
	dependencyKeyRE = regexp.MustCompile(`^\s*"?([A-Za-z0-9_-]+)"?\s*=`)
)

// kclModDependencies returns the dependency names of a kcl.mod (the keys of its
// [dependencies] table).
func kclModDependencies(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s", path)
	}
	var deps []string
	inDeps := false
	for _, line := range lineRE.Split(string(data), -1) {
		if m := tableRE.FindStringSubmatch(line); m != nil {
			inDeps = m[1] == "dependencies"
			continue
		}
		if m := dependencyKeyRE.FindStringSubmatch(line); inDeps && m != nil {
			deps = append(deps, m[1])
		}
	}
	return deps, nil
}
