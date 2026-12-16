// Package kplan implements the resolve and render commands on top of the spec,
// lock and source packages.
package kplan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/fsutil"
	"github.com/kplan-k8s/cli/internal/layers"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/runner"
	"github.com/kplan-k8s/cli/internal/source"
	"github.com/kplan-k8s/cli/internal/spec"
	"github.com/kplan-k8s/cli/internal/workspace"
)

// warnCredentials warns about module URLs with embedded credentials: they end up
// in kplan.yaml files and lock files, which are usually committed.
func warnCredentials(w io.Writer, l *lock.Lock, consequence string) {
	for _, e := range l.Entries {
		if diag.HasCredentials(e.Source.URL) {
			fmt.Fprintf(w, "warning: the url of module '%s' (%s) contains credentials; %s. Use a git credential helper, SSH or a registry login instead.\n",
				e.Name, diag.Redact(e.Source.URL), consequence)
		}
	}
}

// resolveModules fetches every module the application needs, starting from its
// spec, and returns them as lock entries. The platform's toolchain is chosen by the
// package's schema version (see toolchain.go).
func resolveModules(ctx context.Context, m *modules, app *spec.KPlan, specPath string) (*lock.Lock, error) {
	if err := m.fetch(ctx, spec.ModulePackages, app.Package, ""); err != nil {
		return nil, err
	}
	pkg, err := loadManifest(m, spec.ModulePackages, func(p string) (*spec.Package, error) { return spec.LoadPackage(p) })
	if err != nil {
		return nil, err
	}
	if err := m.fetch(ctx, spec.ModulePlatform, app.Platform, ""); err != nil {
		return nil, err
	}
	platform, err := loadManifest(m, spec.ModulePlatform, func(p string) (*spec.Platform, error) { return spec.LoadPlatform(p, m.log) })
	if err != nil {
		return nil, err
	}
	platformManifest := filepath.Join(spec.ModulePlatform, spec.ManifestFile)
	t, err := m.resolveToolchain(ctx, platform, pkg.SchemaVersion, specPath)
	if err != nil {
		return nil, err
	}
	if err := checkSettings(platformManifest, t); err != nil {
		return nil, err
	}
	engine, tc := t.engine, t.spec
	if platform.Listed {
		m.log.Verbosef("        %s, schema %s", t.label(), t.renders())
	}
	if err := spec.CheckHandlerNames(platformManifest, tc.Handlers, engine.Dependencies); err != nil {
		return nil, err
	}
	for _, d := range engine.Dependencies {
		if err := m.fetch(ctx, d.Name, d.Source, spec.ModuleEngine); err != nil {
			return nil, err
		}
	}
	// Lock order: schema, packages, platform, engine, the engine's dependencies,
	// then each handler followed by its dependencies not locked before.
	names := append(slices.Clone(lock.Required), dependencyNames(engine.Dependencies)...)
	schemaOwners := map[string]string{} // schema name -> handler
	// Who requires each dependency, to report conflicting versions.
	depOwners := map[string]string{}
	for _, d := range engine.Dependencies {
		depOwners[d.Name] = "engine"
	}
	for _, h := range tc.Handlers {
		if err := m.useCheckout(h.Name, h.Source, true); err != nil {
			return nil, err
		}
		if err := m.fetch(ctx, h.Name, h.Source, spec.ModulePlatform); err != nil {
			return nil, err
		}
		handler, err := loadManifest(m, h.Name, func(p string) (*spec.Handler, error) { return spec.LoadHandler(p, m.log) })
		if err != nil {
			return nil, err
		}
		m.log.Verbosef("        %s '%s' %s (API %d, schemas: %s)", spec.KindHandler, h.Name, handler.Version, handler.HandlerAPI, strings.Join(handler.Schemas, ", "))
		if err := checkHandler(platformManifest, h.Name, handler, t, schemaOwners); err != nil {
			return nil, err
		}
		names = append(names, h.Name)
		for _, d := range handler.Dependencies {
			if slices.ContainsFunc(tc.Handlers, func(o spec.Dependency) bool { return o.Name == d.Name }) {
				return nil, fmt.Errorf("%s: dependency '%s' of handler '%s' has the name of a handler", platformManifest, d.Name, h.Name)
			}
			if e, ok := m.entries[d.Name]; ok {
				if src := lockedSource(d.Source, h.Name); e.RequestedSource() != src {
					return nil, fmt.Errorf("%s: dependency '%s': %s requires %s, handler '%s' requires %s",
						platformManifest, d.Name, depOwners[d.Name], describe(e.RequestedSource()), h.Name, describe(src))
				}
				continue
			}
			depOwners[d.Name] = "handler '" + h.Name + "'"
			if err := m.fetch(ctx, d.Name, d.Source, h.Name); err != nil {
				return nil, err
			}
			names = append(names, d.Name)
		}
	}
	if err := m.checkSharedModules(platformManifest, t); err != nil {
		return nil, err
	}
	l := &lock.Lock{}
	for _, name := range names {
		e := m.entries[name]
		switch {
		case slices.Contains(lock.Required, name):
			e.Role = lock.RoleCore
		case slices.ContainsFunc(tc.Handlers, func(h spec.Dependency) bool { return h.Name == name }):
			e.Role = lock.RoleHandler
		default:
			e.Role = lock.RoleDependency
		}
		if name == spec.ModulePlatform && platform.Listed {
			e.Toolchain = t.index + 1
		}
		l.Entries = append(l.Entries, e)
	}
	return l, nil
}

// resolveToolchain chooses the platform's toolchain for a package written for schema v and
// fetches its engine and schema.
func (m *modules) resolveToolchain(ctx context.Context, platform *spec.Platform, v spec.Version, specPath string) (*toolchain, error) {
	var t *toolchain
	if len(platform.Toolchains) == 1 {
		t = &toolchain{listed: platform.Listed, spec: platform.Toolchains[0]}
	} else {
		ts, err := m.probeToolchains(ctx, platform)
		if err != nil {
			return nil, err
		}
		if t = chooseToolchain(ts, v, m.warn); t == nil {
			return nil, noToolchain(specPath, platform, v, ts)
		}
	}
	var err error
	if t.engine, t.schema, err = m.fetchEngineSchema(ctx, t.spec); err != nil {
		return nil, err
	}
	if !t.fits(v) {
		return nil, noToolchain(specPath, platform, v, []*toolchain{t})
	}
	return t, nil
}

// checkSharedModules checks the modules inside the platform that the toolchain's settings
// depend on: directories of the platform, named unlike the other modules of the workspace.
func (m *modules) checkSharedModules(path string, t *toolchain) error {
	for _, d := range t.spec.Dependencies {
		if _, taken := m.entries[d.Name]; taken {
			return fmt.Errorf("%s: %s: dependency '%s' has the name of a module of the engine or a handler", path, t.label(), d.Name)
		}
		dir := filepath.Join(m.fetcher.Root, spec.ModulePlatform, filepath.FromSlash(d.Source.URL))
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return fmt.Errorf("%s: %s: dependency '%s': %s is no directory of the platform", path, t.label(), d.Name, d.Source.URL)
		}
	}
	if t.spec.Path != "" {
		dir := filepath.Join(m.fetcher.Root, spec.ModulePlatform, filepath.FromSlash(t.spec.Path))
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return fmt.Errorf("%s: %s: path %s is no directory of the platform", path, t.label(), t.spec.Path)
		}
	}
	return nil
}

// warn prints a warning of a resolve.
func (m *modules) warn(msg string) {
	if m.warnings != nil {
		fmt.Fprintf(m.warnings, "warning: %s\n", msg)
	}
}

// checkHandler checks a handler against the toolchain: its schema version (in the range the
// toolchain renders), its handler API (supported by the engine) and its schema names (unique
// over all handlers, as they are aliased in one module). schemaOwners collects the schemas
// of the handlers checked so far.
func checkHandler(path, name string, h *spec.Handler, t *toolchain, schemaOwners map[string]string) error {
	if !t.fits(h.SchemaVersion) {
		return fmt.Errorf("%s: handler '%s' requires schema %s; %s renders %s", path, name, h.SchemaVersion, t.label(), t.renders())
	}
	if !slices.Contains(t.engine.HandlerAPIs, h.HandlerAPI) {
		supported := "supports no handlers"
		if len(t.engine.HandlerAPIs) > 0 {
			var vs []string
			for _, v := range t.engine.HandlerAPIs {
				vs = append(vs, fmt.Sprint(v))
			}
			supported = "supports " + strings.Join(vs, ", ")
		}
		return fmt.Errorf("%s: handler '%s' %s is built for handler API %d; engine %s %s", path, name, h.Version, h.HandlerAPI, t.engine.Version, supported)
	}
	for _, s := range h.Schemas {
		if other, ok := schemaOwners[s]; ok {
			return fmt.Errorf("%s: schema '%s' is provided by handlers '%s' and '%s'", path, s, other, name)
		}
		schemaOwners[s] = name
	}
	return nil
}

// checkLockCurrent checks that a lock was resolved for the spec's package and platform as
// they are now: an overlay's lock gets stale when a spec above it changes.
func checkLockCurrent(app *spec.KPlan, l *lock.Lock, specPath, lockPath string) error {
	for _, want := range []struct {
		name string
		src  spec.Source
	}{{spec.ModulePackages, app.Package}, {spec.ModulePlatform, app.Platform}} {
		e, ok := l.Get(want.name)
		got := e.RequestedSource()
		if ok && got.Type == spec.Path && want.src.Type == spec.Path {
			got.URL, want.src.URL = path.Clean(filepathToSlash(got.URL)), path.Clean(filepathToSlash(want.src.URL))
		}
		if !ok || got != want.src {
			return fmt.Errorf("%s is not resolved for %s as it is now: %s is %s there, %s in the lock; run 'kplan resolve %s'",
				lockPath, specPath, want.name, describe(want.src), describe(got), specPath)
		}
	}
	return nil
}

// describe returns a source for messages: version, type and url.
func describe(s spec.Source) string {
	return fmt.Sprintf("%s (%s %s)", s.Version, s.Type, diag.Redact(s.URL))
}

func dependencyNames(deps []spec.Dependency) []string {
	var names []string
	for _, d := range deps {
		names = append(names, d.Name)
	}
	return names
}

// modules fetches modules into a workspace and remembers what it fetched.
type modules struct {
	fetcher *source.Fetcher
	log     *diag.Logger
	entries map[string]lock.Entry
	// specDir is the directory of the application spec, the base of its path
	// sources; repo is the repository they must stay inside. Both absolute.
	specDir, repo string
	// customOCI (resolve with CUSTOM_OCI) is searched first for oci modules; a
	// module taken from there is reported to notes, colored with notesColors.
	customOCI   string
	notes       io.Writer
	notesColors bool
	// local (run) has the local checkouts replacing modules named by the spec, by
	// name: absolute directories, anywhere.
	local map[string]string
	// packageDir is the directory the package was copied from (a path source): the
	// fallback of its name.
	packageDir string
	// checkouts (run, KPLAN_LOCAL) replace the schema, the engine and handlers.
	checkouts *Checkouts
	// runNotes (run) prints the notes about modules from checkouts and CUSTOM_OCI, which
	// are collected in sourceNotes; without it, a module from CUSTOM_OCI goes to notes.
	runNotes    *runNotes
	sourceNotes []sourceNote
	// warnings gets the warnings of a resolve (nil: none).
	warnings io.Writer
}

// newModules returns the modules of the workspace dir for the application spec
// specFile in the repository repo.
func newModules(dir, specFile, repo string, log *diag.Logger, stderr io.Writer) *modules {
	m := &modules{
		fetcher: &source.Fetcher{
			Root:   dir,
			Runner: &runner.Runner{Log: log, Debug: stderr},
			Log:    log,
		},
		log:      log,
		notes:    io.Discard,
		entries:  map[string]lock.Entry{},
		warnings: stderr,
	}
	m.specDir, _ = filepath.Abs(filepath.Dir(specFile))
	m.repo, _ = filepath.Abs(repo)
	return m
}

// fetchPinned downloads the oci and git modules of a lock and checks their
// digests: oci modules are pulled by digest, git modules checked out by version.
func fetchPinned(ctx context.Context, m *modules, l *lock.Lock, lockPath string) error {
	for _, e := range l.Entries {
		if e.Source.Type == spec.Path {
			continue
		}
		if e.Source.Type == spec.OCI {
			if err := m.fetcher.FetchDigest(ctx, e.Name, e.Source, e.Digest); err != nil {
				return fmt.Errorf("%s: %w", lockPath, err)
			}
			m.entries[e.Name] = e
			continue
		}
		if err := m.fetch(ctx, e.Name, e.Source, ""); err != nil {
			return err
		}
		if got := m.entries[e.Name].Digest; got != e.Digest {
			return fmt.Errorf("%s: digest mismatch for '%s': locked %s, got %s", lockPath, e.Name, e.Digest, got)
		}
	}
	return nil
}

// fetch gets a module named by the application spec (owner "") or by the
// manifest of the fetched module owner. A path source is a directory relative to
// the kplan.yaml naming it: in the spec's repository, or inside a module fetched
// before. It has no digest: the commit of the spec, or the digest of the module
// it lies in, pins it.
func (m *modules) fetch(ctx context.Context, name string, src spec.Source, owner string) error {
	if dir, ok := m.local[name]; ok && owner != "" { // a checkout (useCheckout)
		return m.copyLocal(name, spec.Source{Type: spec.Path, URL: dir})
	}
	if src.Type == spec.Path {
		if owner == "" {
			return m.copyLocal(name, src)
		}
		return m.copyInWorkspace(name, lockedSource(src, owner), src.URL)
	}
	fetched, custom := m.custom(ctx, src)
	digest, err := m.fetcher.Fetch(ctx, name, fetched)
	if err != nil {
		if urls := source.CustomURLs(m.customOCI, src.URL); src.Type == spec.OCI && len(urls) > 0 && !custom {
			return fmt.Errorf("%w; version %s is not in %s either", err, src.Version, diag.Redact(strings.Join(urls, ", ")))
		}
		return err
	}
	e := lock.Entry{Name: name, Source: fetched, Digest: digest}
	if custom {
		e.Requested = src.URL
		if m.runNotes != nil {
			m.note(sourceNote{Name: name, Label: name, Version: string(src.Version), Source: fetched.URL, Via: "CUSTOM_OCI"})
		} else {
			c := m.notesColors
			// "note:" is colored by diag.ColorMessages
			fmt.Fprintf(m.notes, "note: %s %s from %s (CUSTOM_OCI)\n", diag.Paint(c, diag.Bold, name), diag.Paint(c, diag.Green, string(src.Version)), diag.Redact(fetched.URL))
		}
	}
	m.entries[name] = e
	return nil
}

// custom returns the source of an oci module in customOCI, and true, if the
// version is there, at the first of source.CustomURLs that has it; else src.
func (m *modules) custom(ctx context.Context, src spec.Source) (spec.Source, bool) {
	if src.Type != spec.OCI {
		return src, false
	}
	for _, url := range source.CustomURLs(m.customOCI, src.URL) {
		c := spec.Source{Type: spec.OCI, URL: url, Version: src.Version}
		tags, err := m.fetcher.Tags(ctx, c)
		switch {
		case err != nil:
			m.log.Verbosef("%s: %s", diag.Redact(url), diag.Redact(err.Error()))
		case !slices.Contains(tags, string(src.Version)):
			m.log.Verbosef("%s: no version %s", diag.Redact(url), src.Version)
		default:
			return c, true
		}
	}
	return src, false
}

// useCheckout makes the checkout of KPLAN_LOCAL replacing the schema, the engine or a
// handler, if there is one, the module's local directory, from which fetch copies it,
// and reports it. A path source is not replaced: it is local already.
func (m *modules) useCheckout(name string, src spec.Source, handler bool) error {
	if m.checkouts == nil || src.Type == spec.Path {
		return nil
	}
	var dir string
	var err error
	switch {
	case name == spec.ModuleEngine:
		dir, err = m.checkouts.engineDir()
	case name == spec.ModuleSchema:
		dir, err = m.checkouts.schemaDir()
	case handler:
		dir, err = m.checkouts.handlerDir(name)
	}
	if err != nil || dir == "" {
		return err
	}
	m.note(sourceNote{Name: name, Label: name, Version: checkoutVersion(dir), Source: dir, Via: LocalEnv,
		Named: string(src.Version), NamedBy: "the platform names"})
	if m.local == nil {
		m.local = map[string]string{}
	}
	m.local[name] = dir
	return nil
}

// note prints a note of run and keeps it for the runs that reuse the resolve.
func (m *modules) note(n sourceNote) {
	m.runNotes.print(n)
	m.sourceNotes = append(m.sourceNotes, n)
}

// lockedSource returns a source as the lock records it: a path source named by
// the manifest of module owner relative to the workspace, e.g. "packages/engine"
// for "../packages/engine" in the platform's manifest.
func lockedSource(src spec.Source, owner string) spec.Source {
	if src.Type == spec.Path && owner != "" {
		src.URL = path.Join(owner, filepathToSlash(src.URL))
	}
	return src
}

// namedBySpec says whether module name is named by the application spec (its
// path sources are in the spec's repository) rather than by another module.
func namedBySpec(name string) bool {
	return name == spec.ModulePackages || name == spec.ModulePlatform
}

// copyLocal copies a path source of the application spec: a directory of its
// repository, relative to the spec.
func (m *modules) copyLocal(name string, src spec.Source) error {
	if name == spec.ModulePackages {
		m.packageDir = localDir(m.local, m.specDir, name, src)
	}
	dir, ok := m.local[name]
	if !ok && m.checkouts != nil && !namedBySpec(name) && filepath.IsAbs(src.URL) {
		// a checkout of KPLAN_LOCAL, as a run resolved it before; elsewhere (a lock
		// file, a manifest), an absolute directory is refused below
		dir, ok = src.URL, true
	}
	if ok {
		if built, err := m.buildLayered(name, dir, dir, ""); err != nil {
			return err
		} else if built {
			m.entries[name] = lock.Entry{Name: name, Source: src}
			return nil
		}
		if err := m.fetcher.CopyDir(name, dir, dir, dir); err != nil {
			return err
		}
		// as published: the kcl.mod of the workspace's modules is written, the
		// checkout's lock file would name other dependencies
		if lockFile := filepath.Join(m.fetcher.Root, name, "kcl.mod.lock"); exists(lockFile) {
			if err := os.WriteFile(lockFile, nil, 0o644); err != nil {
				return fmt.Errorf("module '%s': %w", name, err)
			}
		}
		m.entries[name] = lock.Entry{Name: name, Source: src}
		return nil
	}
	if src.URL == "" || filepath.IsAbs(src.URL) || path.IsAbs(filepathToSlash(src.URL)) {
		return fmt.Errorf("module '%s': path source %q must be relative to the spec's directory (e.g. \"..\" for its parent)", name, src.URL)
	}
	dir = filepath.Join(m.specDir, filepath.FromSlash(filepathToSlash(src.URL)))
	if !inside(m.repo, dir) {
		return fmt.Errorf("module '%s': path source %q leaves the repository %s", name, src.URL, m.repo)
	}
	if built, err := m.buildLayered(name, src.URL, dir, m.repo); err != nil {
		return err
	} else if !built {
		if err := m.fetcher.CopyDir(name, src.URL, dir, m.repo); err != nil {
			return err
		}
	}
	m.entries[name] = lock.Entry{Name: name, Source: src}
	return nil
}

// buildLayered merges the platform in dir with its bases into the workspace, as kplan
// platform build does, if module name is the platform and dir a platform with bases; it
// says whether it did. A platform without bases is copied as it is. url is the source as
// written; confine ("": none) the directory the bases must be in, the repository.
func (m *modules) buildLayered(name, url, dir, confine string) (bool, error) {
	if name != spec.ModulePlatform || !layers.IsLeaf(dir) {
		return false, nil
	}
	p, err := layers.Find(dir)
	if err != nil {
		return false, fmt.Errorf("module '%s': path source %q: %w", name, url, err)
	}
	if !p.Layered() {
		return false, nil
	}
	if confine != "" && !inside(confine, p.Layers[0]) {
		return false, fmt.Errorf("module '%s': path source %q: its base %s is outside the repository %s", name, url, p.Layers[0], confine)
	}
	out := filepath.Join(m.fetcher.Root, name)
	if err := os.RemoveAll(out); err != nil {
		return false, fmt.Errorf("module '%s': %w", name, err)
	}
	m.log.Debugf("Build: platform %s from %s", p.Name, strings.Join(p.Layers, ", "))
	if err := p.Build(out); err != nil {
		return false, fmt.Errorf("module '%s': path source %q: %w", name, url, err)
	}
	return true, nil
}

// copyInWorkspace copies a path source inside a module fetched before; src.URL
// is relative to the workspace (see lockedSource), url is the source as written.
func (m *modules) copyInWorkspace(name string, src spec.Source, url string) error {
	rel := path.Clean(src.URL)
	first, _, _ := strings.Cut(rel, "/")
	if _, fetched := m.entries[first]; !filepath.IsLocal(rel) || !fetched || first == name {
		return fmt.Errorf("module '%s': path source %q must point into a module fetched before it (order: packages, platform, engine, schema, dependencies, handlers)", name, url)
	}
	root := m.fetcher.Root
	if err := m.fetcher.CopyDir(name, url, filepath.Join(root, filepath.FromSlash(rel)), root); err != nil {
		return err
	}
	src.URL = rel
	m.entries[name] = lock.Entry{Name: name, Source: src}
	return nil
}

// copyPaths copies the path sources of a lock: those of the application spec
// first, as the others may point into them.
func copyPaths(m *modules, l *lock.Lock) error {
	for _, local := range []bool{true, false} {
		for _, e := range l.Entries {
			if e.Source.Type != spec.Path || outsideWorkspace(e) != local {
				continue
			}
			var err error
			if local {
				err = m.copyLocal(e.Name, e.Source)
			} else {
				err = m.copyInWorkspace(e.Name, e.Source, e.Source.URL)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// hasLocal says whether a lock takes modules from the spec's repository.
func hasLocal(l *lock.Lock) bool {
	return slices.ContainsFunc(l.Entries, func(e lock.Entry) bool { return e.Source.Type == spec.Path && outsideWorkspace(e) })
}

// outsideWorkspace says whether a path source lies outside the workspace: named by the
// spec (in its repository), or a checkout replacing a module (an absolute directory).
func outsideWorkspace(e lock.Entry) bool {
	return namedBySpec(e.Name) || filepath.IsAbs(e.Source.URL)
}

// A lock taking modules from the spec's repository (hasLocal) does not pin them:
// they are pinned by the commit of the spec, which may be checked out anywhere,
// e.g. in a new directory for every render of a GitOps tool. Its workspaces are
// therefore temporary, assembled for each use from the shared cache of its oci
// and git modules (pinnedModules) and copies of the path sources.

// pinnedModules returns the cached workspace with the oci and git modules of a
// lock (named after the lock's hash), downloading them if it does not exist yet.
// It is shared by every use of the lock, in any checkout, and never changed once
// installed; the kcl.mod files of its modules are written.
func pinnedModules(ctx context.Context, m *modules, l *lock.Lock, lockPath string) (*workspace.Workspace, error) {
	if cached := workspace.Lookup(l.Hash, m.log); cached != nil {
		return cached, nil
	}
	staging, err := workspace.NewStaging(m.log)
	if err != nil {
		return nil, err
	}
	defer staging.Close()
	pinned := newModules(staging.Dir, "", m.repo, m.log, m.fetcher.Runner.Debug)
	pinned.specDir = m.specDir
	if err := fetchPinned(ctx, pinned, l, lockPath); err != nil {
		return nil, err
	}
	return installPinned(staging, l)
}

// installPinned writes the kcl.mod files of the oci and git modules in a staging
// workspace, moves its package (if fetched) to its package root and installs the
// workspace as the shared cache of the lock; if that exists already, only the package
// is added to it.
func installPinned(staging *workspace.Workspace, l *lock.Lock) (*workspace.Workspace, error) {
	if err := writeModuleFiles(staging.Dir, l, true, diag.New(io.Discard, false, false)); err != nil {
		return nil, err
	}
	pkgRoot := ""
	if exists(filepath.Join(staging.Dir, spec.ModulePackages)) {
		var err error
		if pkgRoot, err = cachePackage(staging.Dir, l); err != nil {
			return nil, err
		}
	}
	installed, err := staging.Install(l.Hash)
	if err != nil || !installed.Cached || pkgRoot == "" {
		return installed, err
	}
	e, _ := l.Get(spec.ModulePackages)
	if _, err := installPackage(installed.Dir, e, pkgRoot); err != nil {
		return nil, err
	}
	return installed, nil
}

// assembleLocal fills the new workspace of m for a lock taking modules from the
// spec's repository: hard links to the shared cache of its oci and git modules,
// then copies of the path sources; the package becomes the package root packages/
// (see packages.go). With --debug, everything is downloaded into the debug workspace
// instead.
func assembleLocal(ctx context.Context, m *modules, l *lock.Lock, lockPath string) error {
	pkg, _ := l.Get(spec.ModulePackages)
	if m.log.IsDebug() {
		if err := fetchLocked(ctx, m, l, lockPath); err != nil {
			return err
		}
		return nestPackage(m, pkg)
	}
	pinned, err := pinnedModules(ctx, m, l, lockPath)
	if err != nil {
		return err
	}
	defer pinned.Close()
	for _, e := range l.Entries {
		if e.Source.Type == spec.Path {
			continue
		}
		src := filepath.Join(pinned.Dir, e.Name)
		if e.Name == spec.ModulePackages {
			// the package's files, flat, so that path sources inside it can be copied
			pkgRoot, err := ensurePackage(ctx, m, pinned.Dir, l, lockPath)
			if err != nil {
				return err
			}
			if src, err = packageFiles(pkgRoot); err != nil {
				return err
			}
		}
		if err := fsutil.LinkTree(src, filepath.Join(m.fetcher.Root, e.Name)); err != nil {
			return fmt.Errorf("module '%s': %w", e.Name, err)
		}
		m.entries[e.Name] = e
	}
	if err := copyPaths(m, l); err != nil {
		return err
	}
	return nestPackage(m, pkg)
}

// moduleDir returns where module e of a lock taking modules from the spec's
// repository lives outside a temporary workspace: in the shared cache pinned, or,
// for a path source, in the checkout (or inside a module of the cache).
func (m *modules) moduleDir(l *lock.Lock, e lock.Entry, pinned string) string {
	switch {
	case e.Source.Type != spec.Path:
		return filepath.Join(pinned, e.Name)
	case filepath.IsAbs(e.Source.URL):
		return e.Source.URL
	case namedBySpec(e.Name):
		return filepath.Join(m.specDir, filepath.FromSlash(filepathToSlash(e.Source.URL)))
	}
	first, rest, _ := strings.Cut(e.Source.URL, "/")
	if owner, ok := l.Get(first); ok {
		return filepath.Join(m.moduleDir(l, owner, pinned), filepath.FromSlash(rest))
	}
	return filepath.Join(pinned, filepath.FromSlash(e.Source.URL))
}

// repository returns the top of the git checkout dir lies in (the directory
// with .git), else dir: the path sources of an application spec stay inside it.
func repository(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	for d := abs; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return abs
		}
		d = parent
	}
}

// inside says whether p is root or lies below it (both absolute and clean).
func inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && filepath.IsLocal(rel)
}

func filepathToSlash(p string) string { return strings.ReplaceAll(p, `\`, "/") }

// loadManifest reads the kplan.yaml of a fetched module.
func loadManifest[T any](m *modules, name string, load func(string) (*T, error)) (*T, error) {
	path := filepath.Join(m.fetcher.Root, name, spec.ManifestFile)
	m.log.Debugf("Checking for: %s", path)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("module '%s': unable to load manifest from '%s'", name, path)
	}
	return load(path)
}
