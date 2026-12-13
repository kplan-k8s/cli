package kplan

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/fsutil"
	"github.com/kplan-k8s/cli/internal/kclmod"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/spec"
	"github.com/kplan-k8s/cli/internal/workspace"
)

// The package in a workspace is a package root: a directory with a kcl.mod without
// dependencies and the package's files one level down, in <root>/<name>/, where <name> is
// the package's name. The application's kcl.mod names the root as the module packages, so
// `import packages.<name>` imports the directory <name>/: all .k files of the package
// (except tests), as kcl does for a directory. With the files at the top of the module, it
// would import the file <name>.k only, and a package spread over several files would miss
// the others (e.g. its Config schema in config.k).
//
// The root's kcl.mod has no dependencies: engine, schema and crs come from the
// application's kcl.mod, and the root can be linked anywhere. It also stops kcl's search
// for a kcl.mod, which goes upwards without limit and would take any kcl.mod above as the
// root of packages.
//
// In a cached workspace (shared by all locks with the same modules except the package,
// see lock.Lock.Hash), each package has its root at packages/<category>/<name>/<digest>:
// installed once, after its digest was checked, and never changed; versions of the same
// package coexist. In a temporary workspace (a lock with path sources), the root is
// packages/ itself.

// packageRootDir is the root of the package of e in the cached workspace root:
// packages/<category>/<name>/<digest>, category and name from its URL.
func packageRootDir(root string, e lock.Entry) string {
	elems := strings.Split(strings.Trim(strings.TrimPrefix(e.Source.URL, "oci://"), "/"), "/")
	parts := []string{root, spec.ModulePackages}
	if len(elems) > 2 {
		parts = append(parts, safeName(elems[len(elems)-2]))
	}
	parts = append(parts, safeName(strings.TrimSuffix(elems[len(elems)-1], ".git")), safeName(e.Digest))
	return filepath.Join(parts...)
}

// safeName returns s as one path element.
func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r < ' ' {
			return '-'
		}
		return r
	}, s)
	if s == "" || s == "." || s == ".." {
		return "_"
	}
	return s
}

// packageName is the name a package is imported by: the name in its manifest in dir,
// else the last element of its source (its URL, or the directory of a path source).
func packageName(dir, source string) (string, error) {
	if p, err := spec.LoadPackage(filepath.Join(dir, spec.ManifestFile)); err == nil && p.Name != "" {
		return p.Name, nil
	}
	name := strings.TrimSuffix(filepath.Base(strings.TrimRight(filepathToSlash(source), "/")), ".git")
	if err := spec.ValidateModuleName(name); err != nil {
		return "", fmt.Errorf("package %s: its kplan.yaml has no name, and %q, the last element of its source, cannot be imported (%w): give it a name", source, name, err)
	}
	return name, nil
}

// makePackageRoot makes dst a package root with the package files of the directory
// flat, which it moves there; dst must not exist. source names the package for
// packageName.
func makePackageRoot(flat, dst, source string, version spec.Version) error {
	name, err := packageName(flat, source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	if err := os.Rename(flat, filepath.Join(dst, name)); err != nil {
		return err
	}
	return writeRootMod(dst, version)
}

// writeRootMod writes the kcl.mod of a package root: no dependencies.
func writeRootMod(dst string, version spec.Version) error {
	if version == "" {
		version = constants.DefaultAppVersion
	}
	return kclmod.WritePaths(dst, spec.ModulePackages, string(version), nil)
}

// nestPackage turns the flat package directory packages/ of the workspace of m into a
// package root (see makePackageRoot), for a temporary workspace.
func nestPackage(m *modules, e lock.Entry) error {
	root := m.fetcher.Root
	flat := filepath.Join(root, ".packages-flat")
	if err := os.Rename(filepath.Join(root, spec.ModulePackages), flat); err != nil {
		return err
	}
	source := e.Source.URL
	if e.Source.Type == spec.Path && m.packageDir != "" {
		source = m.packageDir
	}
	return makePackageRoot(flat, filepath.Join(root, spec.ModulePackages), source, e.Source.Version)
}

// installPackage moves the package root src into the cached workspace root as the
// package of e, unless it is there already (installed by another render), and returns
// its path.
func installPackage(root string, e lock.Entry, src string) (string, error) {
	dst := packageRootDir(root, e)
	workspace.Touch(dst)
	if exists(dst) {
		return dst, os.RemoveAll(src)
	}
	workspace.Touch(src)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(src, dst); err != nil {
		if exists(dst) {
			return dst, os.RemoveAll(src)
		}
		return "", fmt.Errorf("package: unable to install in the cache: %w", err)
	}
	return dst, nil
}

// cachePackage moves the flat package directory packages/ of the new cached workspace
// root, fetched with the other modules, to its package root.
func cachePackage(root string, l *lock.Lock) (string, error) {
	return cachePackageFrom(root, root, l)
}

// cachePackageFrom moves the flat package directory packages/ of the workspace from (on
// the same file system) to its package root in the cached workspace root.
func cachePackageFrom(from, root string, l *lock.Lock) (string, error) {
	e, _ := l.Get(spec.ModulePackages)
	tmp, err := os.MkdirTemp(root, ".package-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	flat := filepath.Join(tmp, "flat")
	if err := os.Rename(filepath.Join(from, spec.ModulePackages), flat); err != nil {
		return "", err
	}
	if err := makePackageRoot(flat, filepath.Join(tmp, "root"), e.Source.URL, e.Source.Version); err != nil {
		return "", err
	}
	return installPackage(root, e, filepath.Join(tmp, "root"))
}

// ensurePackage returns the package root of the lock's package in the cached
// workspace root, downloading the package (checking its digest) if it is not there.
func ensurePackage(ctx context.Context, m *modules, root string, l *lock.Lock, lockPath string) (string, error) {
	e, _ := l.Get(spec.ModulePackages)
	dst := packageRootDir(root, e)
	// the use is recorded first, so that a cleanup does not remove it
	workspace.Touch(dst)
	if exists(dst) {
		return dst, nil
	}
	tmp, err := os.MkdirTemp(root, ".package-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	pm := newModules(filepath.Join(tmp, "fetch"), "", m.repo, m.log, m.fetcher.Runner.Debug)
	pm.specDir = m.specDir
	if err := os.Mkdir(pm.fetcher.Root, 0o700); err != nil {
		return "", err
	}
	if err := fetchPinned(ctx, pm, &lock.Lock{Entries: []lock.Entry{e}}, lockPath); err != nil {
		return "", err
	}
	if err := makePackageRoot(filepath.Join(pm.fetcher.Root, spec.ModulePackages), filepath.Join(tmp, "root"), e.Source.URL, e.Source.Version); err != nil {
		return "", err
	}
	return installPackage(root, e, filepath.Join(tmp, "root"))
}

// packageFiles returns the directory with the package's files in a package root.
func packageFiles(pkgRoot string) (string, error) {
	entries, err := os.ReadDir(pkgRoot)
	if err != nil {
		return "", err
	}
	for _, d := range entries {
		p := filepath.Join(pkgRoot, d.Name())
		// a directory, or a link to one (a package used in place, see linkPackage)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() && !strings.HasPrefix(d.Name(), ".") {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: no package directory", pkgRoot)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return !errors.Is(err, fs.ErrNotExist)
}

// writeAppMod writes the application's kcl.mod into specDir, headed by comment ("" for
// none): the modules schema, platform (its settings module, see platformModuleDir), engine
// and crs of the workspace wsDir of the lock l, the package root pkgRoot.
func writeAppMod(specDir, wsDir, pkgRoot string, l *lock.Lock, comment string) error {
	platformDir, err := platformModuleDir(wsDir, l)
	if err != nil {
		return err
	}
	var deps []kclmod.Dep
	for _, name := range []string{spec.ModuleSchema, spec.ModulePackages, spec.ModulePlatform, spec.ModuleEngine, spec.ModuleCRS} {
		dir := filepath.Join(wsDir, name)
		switch name {
		case spec.ModulePackages:
			dir = pkgRoot
		case spec.ModulePlatform:
			dir = platformDir
		}
		rel, err := relativePath(specDir, dir)
		if err != nil {
			return err
		}
		deps = append(deps, kclmod.Dep{Name: name, Path: filepath.ToSlash(rel)})
	}
	content := kclmod.FormatComment(comment, "kplan", constants.DefaultAppVersion, deps)
	if err := fsutil.WriteFile(filepath.Join(specDir, "kcl.mod"), []byte(content), 0o644); err != nil {
		return fmt.Errorf("kcl.mod %q: failed to write: %s", specDir, err)
	}
	return nil
}
