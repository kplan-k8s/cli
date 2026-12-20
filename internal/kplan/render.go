package kplan

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/fsutil"
	"github.com/kplan-k8s/cli/internal/kclmod"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/spec"
	"github.com/kplan-k8s/cli/internal/workspace"
)

// RequireLockEnv names the environment variable that, set to true, forbids
// rendering without the lock file even if the spec sets enforceLocks: false.
// The Argo CD plugin sets it.
const RequireLockEnv = "KPLAN_REQUIRE_LOCK"

// RenderOptions are the inputs of Render.
type RenderOptions struct {
	Top  string // path of top of apps repo
	App  string // application directory or path to KCL file
	Spec string // path of kplan.yaml
	Lock string // path of the lock file
	Log  *diag.Logger
	// Stderr receives the output of external tools with --debug.
	Stderr io.Writer
	Stdout io.Writer
	// Version of kplan, written into the generated files.
	Version string
}

// Render downloads the locked modules into a workspace (or, with enforceLocks:
// false, resolves them from the spec), verifies their digests, writes the kcl.mod
// files (the application's next to its spec, depending on the workspace's
// modules) and prints the output of `kcl run` for the application.
func Render(ctx context.Context, opts RenderOptions) error {
	topInfo, err := os.Stat(opts.Top)
	if err != nil {
		return fmt.Errorf("TOP %q: %s", opts.Top, err)
	}
	if !topInfo.IsDir() {
		return fmt.Errorf("not a diretory '%q'", opts.Top)
	}

	// kcl may read only files below the directory it is started in, so APP must not
	// lead out of the application.
	if !filepath.IsLocal(opts.App) {
		return fmt.Errorf("invalid APP %q: must be a relative path not going above its start", opts.App)
	}
	appRef := filepath.Join(opts.Top, opts.App)
	fileInfo, err := os.Stat(appRef)
	if err != nil {
		return fmt.Errorf("APP %q: %s", appRef, err)
	}
	// The spec applying to the application: the nearest one above it.
	appDir := opts.App
	if !fileInfo.IsDir() {
		appDir = filepath.Dir(opts.App)
	}
	specfile, err := fsutil.FindUp(opts.Top, appDir, opts.Spec)
	if err != nil {
		return fmt.Errorf("spec file %q: not found under %q for %q: %s", opts.Spec, opts.Top, appDir, err)
	}
	app, err := spec.LoadKPlanIn(specfile, opts.Top, opts.Log)
	if err != nil {
		return fmt.Errorf("spec file %q: unable to load: %s", specfile, err)
	}

	var lockedSpec *lock.Lock
	lockfile := filepath.Join(filepath.Dir(specfile), opts.Lock)
	local := false // modules from the spec's repository: a temporary workspace
	if app.EnforceLocks {
		if lockedSpec, err = lock.Load(lockfile, opts.Log); err != nil {
			return fmt.Errorf("lock file: unable to load: %s", err)
		}
		if err := checkLockCurrent(app, lockedSpec, specfile, lockfile); err != nil {
			return err
		}
		local = hasLocal(lockedSpec)
	}

	m := newModules("", specfile, opts.Top, opts.Log, opts.Stderr)
	var wsDir, pkgRoot string
	if app.EnforceLocks && !local {
		if wsDir, pkgRoot, err = cachedWorkspace(ctx, m, lockedSpec, lockfile, nil, opts.Version, opts.Stderr); err != nil {
			return err
		}
	} else {
		ws, err := workspace.New("", opts.Log)
		if err != nil {
			return fmt.Errorf("render: unable to create workspace: %w", err)
		}
		defer ws.Close()
		m.fetcher.Root = ws.Dir
		if local {
			if err := assembleLocal(ctx, m, lockedSpec, lockfile); err != nil {
				return fmt.Errorf("lock file: unable to fetch: %s", err)
			}
		} else {
			required, err := lockRequired()
			if err != nil {
				return err
			}
			if required {
				return fmt.Errorf("%s: enforceLocks is false, but %s forbids rendering without the lock file", specfile, RequireLockEnv)
			}
			fmt.Fprintf(opts.Stderr, "warning: %s sets enforceLocks: false; rendering from the spec without the lock file\n", specfile)
			if lockedSpec, err = resolveModules(ctx, m, app, specfile); err != nil {
				return err
			}
			warnCredentials(opts.Stderr, lockedSpec, "keep them out of "+constants.DefaultSpecFile)
			pkg, _ := lockedSpec.Get(spec.ModulePackages)
			if err := nestPackage(m, pkg); err != nil {
				return err
			}
		}
		if err := writeWorkspaceFiles(ws.Dir, lockedSpec, opts.Version, opts.Stderr); err != nil {
			return err
		}
		wsDir, pkgRoot = ws.Dir, filepath.Join(ws.Dir, spec.ModulePackages)
	}

	// The application's kcl.mod goes next to its spec, the nearest one above the
	// application for kcl, so that a module repository with test instances in
	// apps/ keeps its own kcl.mod.
	if err := writeAppMod(filepath.Dir(specfile), wsDir, pkgRoot, lockedSpec, ""); err != nil {
		return err
	}

	target := filepath.Join(opts.Top, opts.App)
	// kcl's stderr is passed through and its end kept, to explain known errors.
	tail := &tailWriter{max: 64 << 10}
	kcl, done, err := kclRunner(m.fetcher.Runner.Log, m.fetcher.Runner.Debug)
	if err != nil {
		return err
	}
	defer done()
	out, err := kcl.RunPassStderr(ctx, "", io.MultiWriter(opts.Stderr, tail), "kcl", "run", target)
	if err != nil {
		if hint := kclHint(tail.String()); hint != "" {
			return fmt.Errorf("%w%s", err, hint)
		}
		return err
	}
	_, err = fmt.Fprintln(opts.Stdout, out)
	return err
}

// fetchLocked downloads the lock's oci and git modules and checks their digests,
// then copies the path sources (which may point into them).
func fetchLocked(ctx context.Context, m *modules, lockedSpec *lock.Lock, lockPath string) error {
	if err := fetchPinned(ctx, m, lockedSpec, lockPath); err != nil {
		return err
	}
	return copyPaths(m, lockedSpec)
}

// cachedWorkspace returns the cached workspace of a lock without modules from the spec's
// repository (keyed by lock.Lock.Hash, without the package) and the root of the lock's
// package in it, setting up what is missing: the workspace from staging (the modules a
// resolve fetched; nil to fetch them), the package from staging or downloaded. A new
// workspace is completed in its staging directory and then installed with one rename, so
// that concurrent runs (an Argo CD refresh of many applications on an empty cache) never use
// it half-filled.
func cachedWorkspace(ctx context.Context, m *modules, l *lock.Lock, lockPath string, staging *workspace.Workspace, toolVersion string, stderr io.Writer) (wsDir, pkgRoot string, err error) {
	ws := workspace.Lookup(l.Hash, m.log)
	if ws == nil {
		if staging == nil {
			if staging, err = workspace.NewStaging(m.log); err != nil {
				return "", "", fmt.Errorf("unable to create workspace: %w", err)
			}
			defer staging.Close()
			if err := fetchLocked(ctx, newModules(staging.Dir, "", m.repo, m.log, stderr), l, lockPath); err != nil {
				return "", "", fmt.Errorf("lock file: unable to fetch: %s", err)
			}
		}
		if _, err := cachePackage(staging.Dir, l); err != nil {
			return "", "", err
		}
		if err := writeWorkspaceFiles(staging.Dir, l, toolVersion, stderr); err != nil {
			return "", "", err
		}
		if ws, err = staging.Install(l.Hash); err != nil {
			return "", "", fmt.Errorf("unable to create workspace: %w", err)
		}
		defer ws.Close()
		if !ws.Cached {
			e, _ := l.Get(spec.ModulePackages)
			return ws.Dir, packageRootDir(ws.Dir, e), nil
		}
		// another run installed it in the meantime: ours is discarded, the package taken from there
		pkgRoot, err = ensurePackage(ctx, m, ws.Dir, l, lockPath)
	} else {
		defer ws.Close()
		if staging != nil && exists(filepath.Join(staging.Dir, spec.ModulePackages)) {
			pkgRoot, err = cachePackageFrom(staging.Dir, ws.Dir, l)
		} else {
			pkgRoot, err = ensurePackage(ctx, m, ws.Dir, l, lockPath)
		}
	}
	if err != nil {
		return "", "", fmt.Errorf("lock file: unable to fetch: %s", err)
	}
	return ws.Dir, pkgRoot, nil
}

// writeWorkspaceFiles writes the kcl.mod files and the generated files of a new
// workspace whose modules have been fetched.
func writeWorkspaceFiles(root string, l *lock.Lock, toolVersion string, stderr io.Writer) error {
	if err := writeModuleFiles(root, l, false, diag.New(io.Discard, false, false)); err != nil {
		return fmt.Errorf("modules %q: unable to write: %s", root, err)
	}
	in, err := generateInput(l, toolVersion, inWorkspace(root))
	if err != nil {
		return err
	}
	if err := writeGenerated(root, l, in, stderr); err != nil {
		return fmt.Errorf("generated files %q: unable to write: %s", root, err)
	}
	return nil
}

// writeModuleFiles writes the kcl.mod of every module except the schema and the
// dependencies: the platform depends on the schema and the handlers (the package
// gets the kcl.mod of its package root, see packages.go), crs on the handlers, the engine on the schema and its dependencies, and each
// handler on engine, schema and its dependencies. The handlers' kcl.mod is
// replaced, so that they compile against the workspace's engine. With
// pinnedOnly, only those of the oci and git modules are written, and no crs: the
// shared cache of a lock with path sources (see pinnedModules).
func writeModuleFiles(root string, lockedSpec *lock.Lock, pinnedOnly bool, log *diag.Logger) error {
	handlers := lockedSpec.Names(lock.RoleHandler)
	for _, e := range lockedSpec.Entries {
		if pinnedOnly && e.Source.Type == spec.Path {
			continue
		}
		var deps []string
		switch {
		case e.Name == spec.ModulePlatform:
			if err := writePlatformModules(root, lockedSpec, e, handlers); err != nil {
				return err
			}
			continue
		case e.Name == spec.ModulePackages:
			continue // a package root, with a kcl.mod of its own (see packages.go)
		case e.Name == spec.ModuleEngine:
			engine, err := spec.LoadEngine(filepath.Join(root, spec.ModuleEngine, spec.ManifestFile), log)
			if err != nil {
				return err
			}
			deps = append([]string{spec.ModuleSchema}, dependencyNames(engine.Dependencies)...)
		case e.Role == lock.RoleHandler:
			h, err := spec.LoadHandler(filepath.Join(root, e.Name, spec.ManifestFile), log)
			if err != nil {
				return err
			}
			deps = append([]string{spec.ModuleEngine, spec.ModuleSchema}, dependencyNames(h.Dependencies)...)
		default:
			continue // the schema and dependencies keep their own kcl.mod
		}
		version := e.Source.Version
		if version == "" { // a path source: the module's own version
			var err error
			if version, err = spec.ManifestVersion(filepath.Join(root, e.Name, spec.ManifestFile)); err != nil {
				return err
			}
		}
		if err := kclmod.Write(filepath.Join(root, e.Name), e.Name, string(version), "", deps); err != nil {
			return err
		}
	}
	if pinnedOnly {
		return nil
	}
	// The generated module with the handlers' schemas, also without handlers: the
	// packages always depend on it.
	crs := filepath.Join(root, spec.ModuleCRS)
	if err := os.MkdirAll(crs, 0o755); err != nil {
		return err
	}
	return kclmod.Write(crs, spec.ModuleCRS, CRSVersion, "", handlers)
}

// writePlatformModules writes the kcl.mod of the platform's settings module, the module
// itself or the directory of the lock's toolchain in it: it depends on the schema, the
// handlers and the modules inside the platform the toolchain names, whose kcl.mod is
// written too (depending on the schema).
func writePlatformModules(root string, l *lock.Lock, e lock.Entry, handlers []string) error {
	p, tc, err := lockedToolchain(root, l)
	if err != nil {
		return err
	}
	version := string(e.Source.Version)
	if version == "" { // a path source: the module's own version
		version = string(p.Version)
	}
	platformDir := filepath.Join(root, spec.ModulePlatform)
	dir := filepath.Join(platformDir, filepath.FromSlash(tc.Path))
	paths := func(from string, names []string) ([]kclmod.Dep, error) {
		var deps []kclmod.Dep
		for _, n := range names {
			rel, err := filepath.Rel(from, filepath.Join(root, n))
			if err != nil {
				return nil, err
			}
			deps = append(deps, kclmod.Dep{Name: n, Path: filepath.ToSlash(rel)})
		}
		return deps, nil
	}
	deps, err := paths(dir, append([]string{spec.ModuleSchema}, handlers...))
	if err != nil {
		return err
	}
	for _, d := range tc.Dependencies {
		shared := filepath.Join(platformDir, filepath.FromSlash(d.Source.URL))
		rel, err := filepath.Rel(dir, shared)
		if err != nil {
			return err
		}
		deps = append(deps, kclmod.Dep{Name: d.Name, Path: filepath.ToSlash(rel)})
		schemaDep, err := paths(shared, []string{spec.ModuleSchema})
		if err != nil {
			return err
		}
		if err := kclmod.WritePaths(shared, d.Name, version, schemaDep); err != nil {
			return err
		}
	}
	return kclmod.WritePaths(dir, spec.ModulePlatform, version, deps)
}

// CRSVersion is the version of the generated crs module.
const CRSVersion = "0.0.1"

// lockRequired reads RequireLockEnv.
func lockRequired() (bool, error) {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv(RequireLockEnv))); v {
	case "", "0", "false", "no", "off":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q: use true or false", RequireLockEnv, v)
	}
}
