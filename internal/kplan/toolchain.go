package kplan

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/spec"
)

// A platform has one or more toolchains: an engine with the settings written for it. Resolve
// chooses the one that renders the package: among those whose range of schema versions
// contains the package's, the one with the newest engine. The range of a toolchain is that of
// its engine's schema, which declares how far back it is compatible (schema/kplan.yaml):
// from compatible.packages up to the schema version of the engine.

// toolchain is a toolchain of the platform with the manifests of its engine and schema.
type toolchain struct {
	index  int  // in the platform's list, from 0
	listed bool // the platform has a list of toolchains (v1alpha2)
	spec   spec.Toolchain
	engine *spec.Engine
	schema spec.Schema // compatibility of the engine's schema
}

// label names the toolchain in messages, e.g. "toolchain 2 (engine 0.1.24)", or "engine
// 0.1.24" for the single toolchain of a v1alpha1 platform.
func (t *toolchain) label() string {
	if !t.listed {
		return fmt.Sprintf("engine %s", t.engine.Version)
	}
	return fmt.Sprintf("toolchain %d (engine %s)", t.index+1, t.engine.Version)
}

// renders is the range of schema versions of packages the toolchain renders.
func (t *toolchain) renders() string {
	return versionRange(t.schema.Packages, t.engine.SchemaVersion)
}

// fits says whether the toolchain renders a package (or handler) written for schema v.
func (t *toolchain) fits(v spec.Version) bool {
	return within(v, t.schema.Packages, t.engine.SchemaVersion)
}

func within(v, from, to spec.Version) bool {
	return spec.CompareVersions(string(from), string(v)) <= 0 && spec.CompareVersions(string(v), string(to)) <= 0
}

func versionRange(from, to spec.Version) string {
	if from == to {
		return string(to)
	}
	return string(from) + " – " + string(to)
}

// compatibility returns the compatibility of the schema module in dir, rendered by an
// engine for schema version engineSchema. A schema without a manifest is compatible only
// with its own version.
func compatibility(dir string, engineSchema spec.Version) (spec.Schema, error) {
	s, ok, err := spec.LoadSchema(filepath.Join(dir, spec.ManifestFile))
	if err != nil {
		return spec.Schema{}, err
	}
	if !ok {
		return spec.Schema{Version: engineSchema, Packages: engineSchema, Settings: engineSchema}, nil
	}
	return *s, nil
}

// checkSettings checks that the settings of a toolchain are written for a schema version
// its engine accepts.
func checkSettings(path string, t *toolchain) error {
	settings := t.spec.Schema.Version
	if !within(settings, t.schema.Settings, t.engine.SchemaVersion) {
		return fmt.Errorf("%s: %s: the settings are written for schema %s; the engine renders schema %s, with settings written for %s",
			path, t.label(), settings, t.engine.SchemaVersion, versionRange(t.schema.Settings, t.engine.SchemaVersion))
	}
	return nil
}

// noToolchain explains why no toolchain of the platform renders a package written for
// schema v.
func noToolchain(specPath string, platform *spec.Platform, v spec.Version, ts []*toolchain) error {
	newest := slices.MaxFunc(ts, func(a, b *toolchain) int {
		return spec.CompareVersions(string(a.engine.SchemaVersion), string(b.engine.SchemaVersion))
	})
	if spec.CompareVersions(string(v), string(newest.engine.SchemaVersion)) > 0 {
		return fmt.Errorf("%s: the package needs schema %s; platform %s renders at most %s, with %s: upgrade the platform",
			specPath, v, platform.Version, newest.engine.SchemaVersion, newest.label())
	}
	var ranges []string
	for _, t := range ts {
		ranges = append(ranges, t.renders()+" with "+t.label())
	}
	return fmt.Errorf("%s: the package needs schema %s; platform %s renders %s: upgrade the package, or use a platform with a toolchain for it",
		specPath, v, platform.Version, strings.Join(ranges, ", "))
}

// chooseToolchain returns the toolchain rendering a package written for schema v: the
// one with the newest engine among those that fit, or nil. warn gets a warning for each
// toolchain that is never chosen, its range being covered by one with a newer engine.
func chooseToolchain(ts []*toolchain, v spec.Version, warn func(string)) *toolchain {
	newer := func(a, b *toolchain) bool {
		return spec.CompareVersions(string(a.engine.Version), string(b.engine.Version)) > 0
	}
	for _, t := range ts {
		for _, o := range ts {
			if o != t && newer(o, t) && within(t.schema.Packages, o.schema.Packages, o.engine.SchemaVersion) &&
				within(t.engine.SchemaVersion, o.schema.Packages, o.engine.SchemaVersion) {
				warn(fmt.Sprintf("platform: %s is never chosen: %s renders its schema versions (%s) with a newer engine", t.label(), o.label(), t.renders()))
				break
			}
		}
	}
	var chosen *toolchain
	for _, t := range ts {
		if t.fits(v) && (chosen == nil || newer(t, chosen)) {
			chosen = t
		}
	}
	return chosen
}

// probeToolchains fetches the engine and schema of every toolchain of the platform into
// temporary workspaces, to read their manifests: the platform must have been fetched by m.
func (m *modules) probeToolchains(ctx context.Context, platform *spec.Platform) ([]*toolchain, error) {
	var ts []*toolchain
	for i, tc := range platform.Toolchains {
		t, err := m.probeToolchain(ctx, i, tc)
		if err != nil {
			return nil, err
		}
		ts = append(ts, t)
	}
	return ts, nil
}

func (m *modules) probeToolchain(ctx context.Context, i int, tc spec.Toolchain) (*toolchain, error) {
	tmp, err := os.MkdirTemp("", "kplan-toolchain-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	p := newModules(tmp, "", m.repo, m.log, m.fetcher.Runner.Debug)
	p.warnings, p.customOCI = nil, m.customOCI
	p.fetcher.Memo, p.fetcher.HTTPClient = m.fetcher.Memo, m.fetcher.HTTPClient
	t := &toolchain{index: i, listed: true, spec: tc}
	fail := func(err error) (*toolchain, error) { return nil, fmt.Errorf("platform: toolchain %d: %w", i+1, err) }
	dir, err := m.probeDir(ctx, p, spec.ModuleEngine, tc.Engine)
	if err != nil {
		return fail(err)
	}
	if t.engine, err = spec.LoadEngine(filepath.Join(dir, spec.ManifestFile), discardLog()); err != nil {
		return fail(err)
	}
	if dir, err = m.probeDir(ctx, p, spec.ModuleSchema, renderedSchema(tc, t.engine)); err != nil {
		return fail(err)
	}
	if t.schema, err = compatibility(dir, t.engine.SchemaVersion); err != nil {
		return fail(err)
	}
	return t, nil
}

// probeDir returns the directory of the engine or schema src of a toolchain: the checkout
// of KPLAN_LOCAL replacing it, the directory a path source names in the workspace of m, or
// the module fetched into the workspace of p.
func (m *modules) probeDir(ctx context.Context, p *modules, name string, src spec.Source) (string, error) {
	if m.checkouts != nil && src.Type != spec.Path {
		dir, err := m.checkouts.engineDir()
		if name == spec.ModuleSchema {
			dir, err = m.checkouts.schemaDir()
		}
		if err != nil || dir != "" {
			return dir, err
		}
	}
	if src.Type == spec.Path {
		rel := path.Clean(lockedSource(src, spec.ModulePlatform).URL)
		if !filepath.IsLocal(rel) {
			return "", fmt.Errorf("module '%s': path source %q must point into a module fetched before it", name, src.URL)
		}
		return filepath.Join(m.fetcher.Root, filepath.FromSlash(rel)), nil
	}
	if err := p.fetch(ctx, name, src, spec.ModulePlatform); err != nil {
		return "", err
	}
	return filepath.Join(p.fetcher.Root, name), nil
}

// fetchEngineSchema fetches the engine of a toolchain and the schema it renders (the
// toolchain's schema source at the version of the engine's schema) and returns the engine's
// manifest and the schema's compatibility.
func (m *modules) fetchEngineSchema(ctx context.Context, tc spec.Toolchain) (*spec.Engine, spec.Schema, error) {
	if err := m.useCheckout(spec.ModuleEngine, tc.Engine, false); err != nil {
		return nil, spec.Schema{}, err
	}
	if err := m.fetch(ctx, spec.ModuleEngine, tc.Engine, spec.ModulePlatform); err != nil {
		return nil, spec.Schema{}, err
	}
	engine, err := loadManifest(m, spec.ModuleEngine, func(p string) (*spec.Engine, error) { return spec.LoadEngine(p, m.log) })
	if err != nil {
		return nil, spec.Schema{}, err
	}
	src := renderedSchema(tc, engine)
	if err := m.useCheckout(spec.ModuleSchema, src, false); err != nil {
		return nil, spec.Schema{}, err
	}
	if err := m.fetch(ctx, spec.ModuleSchema, src, spec.ModulePlatform); err != nil {
		return nil, spec.Schema{}, err
	}
	compat, err := compatibility(filepath.Join(m.fetcher.Root, spec.ModuleSchema), engine.SchemaVersion)
	if err != nil {
		return nil, spec.Schema{}, err
	}
	return engine, compat, nil
}

// renderedSchema is the schema a toolchain renders with: from the toolchain's schema source,
// at the version of its engine's schema (a path source as it is).
func renderedSchema(tc spec.Toolchain, engine *spec.Engine) spec.Source {
	src := tc.Schema
	if src.Type != spec.Path {
		src.Version = engine.SchemaVersion
	}
	return src
}

// lockedToolchain returns the toolchain of the platform in the workspace root that the lock
// was resolved for.
func lockedToolchain(root string, l *lock.Lock) (*spec.Platform, spec.Toolchain, error) {
	p, err := spec.LoadPlatform(filepath.Join(root, spec.ModulePlatform, spec.ManifestFile), discardLog())
	if err != nil {
		return nil, spec.Toolchain{}, err
	}
	i := l.Toolchain()
	if i >= len(p.Toolchains) {
		return nil, spec.Toolchain{}, fmt.Errorf("the lock names toolchain %d, the platform has %d; run resolve to regenerate the lock", i+1, len(p.Toolchains))
	}
	return p, p.Toolchains[i], nil
}

// platformModuleDir returns the directory of the settings module of the platform in the
// workspace root: the module itself, or the directory of the lock's toolchain in it.
func platformModuleDir(root string, l *lock.Lock) (string, error) {
	_, tc, err := lockedToolchain(root, l)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, spec.ModulePlatform, filepath.FromSlash(tc.Path)), nil
}

func discardLog() *diag.Logger { return diag.New(io.Discard, false, false) }
