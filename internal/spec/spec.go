// Package spec reads kplan.yaml files: the application spec (kind KPlan) and the
// manifests shipped inside the package, platform and engine modules.
package spec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/diag"
)

// APIVersion is the apiVersion of every kplan document, except platforms with toolchains.
const APIVersion = "kplan.io/v1alpha1"

// APIVersionToolchains is the apiVersion of a platform manifest with a list of toolchains.
const APIVersionToolchains = "kplan.io/v1alpha2"

// Document kinds.
const (
	KindKPlan    = "KPlan"
	KindPackage  = "KPlanPackage"
	KindPlatform = "KPlanPlatform"
	KindEngine   = "KPlanEngine"
	KindHandler  = "KPlanHandler"
	KindSchema   = "KPlanSchema"
)

// ManifestFile is the name of the manifest at the root of a module.
const ManifestFile = constants.DefaultSpecFile

// Module names. They name the module directories in the workspace and the
// dependencies in the generated kcl.mod files.
const (
	ModuleSchema   = "schema"
	ModulePackages = "packages"
	ModulePlatform = "platform"
	ModuleEngine   = "engine"
	ModuleApp      = "app" // the copied application, never a downloaded module
	ModuleCRS      = "crs" // schemas of the handlers for packages, generated
)

// SourceType says where a module comes from.
type SourceType string

// Source types.
const (
	OCI  SourceType = "oci"
	Git  SourceType = "git"
	Path SourceType = "path"
)

// ParseSourceType validates a source type.
func ParseSourceType(s string) (SourceType, error) {
	switch t := SourceType(s); t {
	case OCI, Git, Path:
		return t, nil
	case "":
		return "", errors.New("source type missing")
	}
	return "", fmt.Errorf("invalid source type %q (want oci, git or path)", s)
}

// Version is a version exactly as written in YAML: `1.30` stays "1.30" instead of
// becoming the number 1.3.
type Version string

// UnmarshalYAML keeps the scalar's text.
func (v *Version) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: version must be a scalar", n.Line)
	}
	if n.ShortTag() == "!!null" {
		*v = ""
	} else {
		*v = Version(n.Value)
	}
	return nil
}

// Source is a module reference: where to get it and which version.
type Source struct {
	Type    SourceType
	URL     string
	Version Version
}

// KPlan is an application spec.
type KPlan struct {
	EnforceLocks bool // true unless the spec sets enforceLocks: false
	Package      Source
	Platform     Source
}

// Package is the manifest of the package module.
type Package struct {
	// Name is the module name (optional): its directory's by default.
	Name string
	// Category (optional) is the part of the repository path before the name: a
	// package is published as <registry>/<category>/<name>, or <registry>/<name>.
	Category      string
	Version       Version
	SchemaVersion Version
}

// Platform is the manifest of the platform module: its toolchains, one of which renders
// an application (see SelectToolchain).
type Platform struct {
	Version Version
	// Toolchains in file order. A platform of apiVersion v1alpha1 has one, the whole module
	// (Path "").
	Toolchains []Toolchain
	// Listed is true for a platform of apiVersion v1alpha2: its toolchains are a list, and
	// the lock records the index of the one chosen.
	Listed bool
}

// Toolchain is an engine with the platform settings written for it and the handlers it
// runs.
type Toolchain struct {
	Engine Source
	// Schema is the schema version the settings are written for, with the source the
	// schema is fetched from (at the version of the engine's schema).
	Schema   Source
	Handlers []Dependency
	// Path is the directory of the settings module inside the platform module, with
	// slashes; "" for the module itself.
	Path string
	// Dependencies are KCL modules inside the platform (path sources relative to its
	// manifest) the settings module depends on.
	Dependencies []Dependency
}

// Schema is the manifest of the schema module. A schema without one is compatible
// with nothing older than itself.
type Schema struct {
	Version Version
	// Packages and Settings are the oldest schema versions that packages and platform
	// settings may be written for to work with this schema.
	Packages, Settings Version
}

// Engine is the manifest of the engine module.
type Engine struct {
	Version       Version
	SchemaVersion Version
	HandlerAPIs   []int        // handler API versions the engine supports; none: no handlers
	Dependencies  []Dependency // in file order
}

// Handler is the manifest of a custom resource handler module.
type Handler struct {
	Version       Version
	SchemaVersion Version
	HandlerAPI    int          // handler API version the handler is built against
	Schemas       []string     // schemas for packages, aliased in the crs module
	Dependencies  []Dependency // in file order
}

// Dependency is a KCL module the engine or a handler depends on.
type Dependency struct {
	Name   string
	Source Source
}

// header is the part every kplan document shares.
type header struct {
	APIVersion string  `yaml:"apiVersion"`
	Kind       string  `yaml:"kind"`
	Version    Version `yaml:"version"`
}

// sourceDoc is a module reference as written.
type sourceDoc struct {
	Type    string  `yaml:"type"`
	URL     string  `yaml:"url"`
	Version Version `yaml:"version"`
	Source  string  `yaml:"source"` // schema only: the type if none is given
}

type schemaVersionDoc struct {
	Schema struct {
		Version Version `yaml:"version"`
	} `yaml:"schema"`
}

// appSpecDoc is an application spec as written.
type appSpecDoc struct {
	header `yaml:",inline"`
	Spec   struct {
		EnforceLocks *bool      `yaml:"enforceLocks"`
		Package      *sourceDoc `yaml:"package"`
		Platform     *sourceDoc `yaml:"platform"`
	} `yaml:"spec"`
}

// LoadKPlan reads an application spec on its own.
func LoadKPlan(path string, log *diag.Logger) (*KPlan, error) {
	return LoadKPlanIn(path, "", log)
}

// LoadKPlanIn reads an application spec with the specs above it, up to and including the
// directory top ("": none): an overlay. Every setting the spec leaves out comes from the
// nearest spec above that has it. The specs above end at a kplan.yaml that is not an
// application spec, e.g. the manifest of the module whose test instances the spec is for.
// A path source from a spec above is rebased onto the directory of path.
func LoadKPlanIn(path, top string, log *diag.Logger) (*KPlan, error) {
	return loadKPlanIn(path, top, nil, log)
}

// LoadKPlanFor reads an application spec as LoadKPlanIn does, with the package pkg instead of
// the one it names (or not: a base): the spec of an application of pkg there, e.g. to
// describe a package before an application uses it.
func LoadKPlanFor(path, top string, pkg Source, log *diag.Logger) (*KPlan, error) {
	return loadKPlanIn(path, top, &pkg, log)
}

func loadKPlanIn(path, top string, pkg *Source, log *diag.Logger) (*KPlan, error) {
	log.Verbosef("Loading %s '%s'", KindKPlan, path)
	var doc appSpecDoc
	if err := load(path, KindKPlan, &doc, &doc.header); err != nil {
		return nil, err
	}
	chain := []string{path}
	docs := []appSpecDoc{doc}
	if top != "" {
		above, err := specsAbove(path, top)
		if err != nil {
			return nil, err
		}
		for _, p := range above {
			var d appSpecDoc
			if err := ReadYAML(p, &d); err != nil {
				return nil, err
			}
			log.Verbosef("        overlay on '%s'", p)
			chain, docs = append(chain, p), append(docs, d)
		}
	}
	for i, d := range docs {
		if d.Version != "" {
			return nil, fmt.Errorf("%s: version: an application spec has none; remove it", chain[i])
		}
	}
	k := &KPlan{EnforceLocks: true}
	for _, d := range docs {
		if d.Spec.EnforceLocks != nil {
			k.EnforceLocks = *d.Spec.EnforceLocks
			break
		}
	}
	var err error
	if pkg != nil {
		k.Package = *pkg
	} else if k.Package, err = inherited(chain, docs, "package", func(d *appSpecDoc) *sourceDoc { return d.Spec.Package }); err != nil {
		return nil, err
	}
	log.Verbosef("        %s '%s'", KindPackage, k.Package.Version)
	if k.Platform, err = inherited(chain, docs, "platform", func(d *appSpecDoc) *sourceDoc { return d.Spec.Platform }); err != nil {
		return nil, err
	}
	log.Verbosef("        %s '%s'", KindPlatform, k.Platform.Version)
	return k, nil
}

// inherited returns the module reference of the nearest spec of the chain that has it, a
// path source rebased onto the directory of the first.
func inherited(chain []string, docs []appSpecDoc, name string, get func(*appSpecDoc) *sourceDoc) (Source, error) {
	for i := range docs {
		d := get(&docs[i])
		if d == nil || *d == (sourceDoc{}) {
			continue
		}
		src, err := d.source(chain[i], name, "")
		if err != nil {
			return Source{}, err
		}
		if i > 0 && src.Type == Path && !filepath.IsAbs(src.URL) {
			// The specs above are absolute (specsAbove), the spec itself may be relative.
			base, err := filepath.Abs(filepath.Dir(chain[0]))
			if err != nil {
				return Source{}, err
			}
			rel, err := filepath.Rel(base, filepath.Join(filepath.Dir(chain[i]), filepath.FromSlash(src.URL)))
			if err != nil {
				return Source{}, fmt.Errorf("%s: %s: %w", chain[i], name, err)
			}
			src.URL = filepath.ToSlash(rel)
		}
		return src, nil
	}
	if len(chain) > 1 {
		return Source{}, fmt.Errorf("%s: missing spec for %s (nor in %s)", chain[0], name, strings.Join(chain[1:], ", "))
	}
	return Source{}, fmt.Errorf("%s: missing spec for %s", chain[0], name)
}

// IsBase reports whether the application spec at path is a base for the specs below it: it
// names no package, nor does any spec above it, up to and including top. A base is not
// resolved on its own.
func IsBase(path, top string) (bool, error) {
	chain := []string{path}
	if top != "" {
		above, err := specsAbove(path, top)
		if err != nil {
			return false, err
		}
		chain = append(chain, above...)
	}
	for _, p := range chain {
		var d appSpecDoc
		if err := ReadYAML(p, &d); err != nil {
			return false, err
		}
		if d.Spec.Package != nil && *d.Spec.Package != (sourceDoc{}) {
			return false, nil
		}
	}
	return true, nil
}

// renovateLine is an oci package or platform line as the Renovate configuration of the
// documentation finds it (a regex manager): type, url and version on one line, in this order.
var renovateLine = regexp.MustCompile(`(package|platform):[ \t]*\{[ \t]*type:[ \t]*oci,[ \t]*url:[ \t]*([^,\s]+),[ \t]*version:[ \t]*([^,\s}]+)`)

// RenovateWarnings returns a warning for each oci package or platform reference of the
// application spec at path (not of the specs above it) that Renovate would not find, as
// it is not written in the form of renovateLine.
func RenovateWarnings(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var d appSpecDoc
	if err := ReadYAML(path, &d); err != nil {
		return nil, err
	}
	var warnings []string
	for _, ref := range []struct {
		key string
		src *sourceDoc
	}{{"package", d.Spec.Package}, {"platform", d.Spec.Platform}} {
		if ref.src == nil || ref.src.Type != string(OCI) {
			continue
		}
		found := false
		for _, m := range renovateLine.FindAllStringSubmatch(string(data), -1) {
			if m[1] == ref.key && m[2] == ref.src.URL && m[3] == string(ref.src.Version) {
				found = true
			}
		}
		if !found {
			warnings = append(warnings, fmt.Sprintf("%s: %s: Renovate does not find this version; write it on one line as { type: oci, url: %s, version: %s }", path, ref.key, ref.src.URL, ref.src.Version))
		}
	}
	return warnings, nil
}

// specsAbove returns the application specs in the directories above path's, nearest first,
// up to and including top. They end at a kplan.yaml of another kind.
func specsAbove(path, top string) ([]string, error) {
	top, err := filepath.Abs(top)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(top, dir)
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return nil, nil // not below top
	}
	var specs []string
	for dir != top {
		dir = filepath.Dir(dir)
		p := filepath.Join(dir, ManifestFile)
		if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var h header
		if err := ReadYAML(p, &h); err != nil {
			return nil, err
		}
		if h.APIVersion != APIVersion || h.Kind != KindKPlan {
			break
		}
		specs = append(specs, p)
	}
	return specs, nil
}

// LoadPackage reads the manifest of a package module.
func LoadPackage(path string) (*Package, error) {
	var doc struct {
		header   `yaml:",inline"`
		Name     string           `yaml:"name"`
		Category string           `yaml:"category"`
		Spec     schemaVersionDoc `yaml:"spec"`
	}
	if err := load(path, KindPackage, &doc, &doc.header); err != nil {
		return nil, err
	}
	if err := checkManifestVersions(path, doc.Version, doc.Spec.Schema.Version); err != nil {
		return nil, err
	}
	if doc.Name != "" {
		if err := ValidateModuleName(doc.Name); err != nil {
			return nil, fmt.Errorf("%s: name: %w", path, err)
		}
	}
	if doc.Category != "" && !categoryRE.MatchString(doc.Category) {
		return nil, fmt.Errorf("%s: category: %q is not a path of an OCI repository: components of lowercase letters and digits, separated by '.', '_' or '-', joined by '/'", path, doc.Category)
	}
	return &Package{Name: doc.Name, Category: doc.Category, Version: doc.Version, SchemaVersion: doc.Spec.Schema.Version}, nil
}

// categoryRE is a package category: one or more path components of an OCI repository
// name, e.g. "media" or "user-apps/content-management".
var categoryRE = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)

// CategoryOf says whether the repository path parent (a package's repository without
// its name, e.g. "ghcr.io/kplan-k8s/packages/user-apps/content-management")
// ends with the category, component by component.
func CategoryOf(parent, category string) bool {
	return parent == category || strings.HasSuffix(parent, "/"+category)
}

// LoadPlatform reads the manifest of a platform module: apiVersion v1alpha1 with one
// engine, schema and set of handlers, or v1alpha2 with a list of toolchains.
func LoadPlatform(path string, log *diag.Logger) (*Platform, error) {
	var h header
	if err := ReadYAML(path, &h); err != nil {
		return nil, err
	}
	if h.APIVersion == APIVersionToolchains && h.Kind == KindPlatform {
		return loadToolchains(path, log)
	}
	var doc struct {
		header `yaml:",inline"`
		Spec   toolchainDoc `yaml:"spec"`
	}
	if err := load(path, KindPlatform, &doc, &doc.header); err != nil {
		return nil, err
	}
	if doc.Spec.Path != "" || doc.Spec.Dependencies.Kind != 0 {
		return nil, fmt.Errorf("%s: path and dependencies are for toolchains (apiVersion %s)", path, APIVersionToolchains)
	}
	if doc.Version == "" {
		return nil, fmt.Errorf("%s: version missing", path)
	}
	t, err := doc.Spec.toolchain(path, "", false, log)
	if err != nil {
		return nil, err
	}
	return &Platform{Version: doc.Version, Toolchains: []Toolchain{t}}, nil
}

// toolchainDoc is a toolchain as written; in a v1alpha1 platform, its spec.
type toolchainDoc struct {
	Schema       *sourceDoc `yaml:"schema"`
	Engine       *sourceDoc `yaml:"engine"`
	Handlers     yaml.Node  `yaml:"handlers"`
	Path         string     `yaml:"path"`
	Dependencies yaml.Node  `yaml:"dependencies"`
}

func loadToolchains(path string, log *diag.Logger) (*Platform, error) {
	var doc struct {
		header `yaml:",inline"`
		Spec   struct {
			Toolchains []toolchainDoc `yaml:"toolchains"`
		} `yaml:"spec"`
	}
	if err := ReadYAML(path, &doc); err != nil {
		return nil, err
	}
	if doc.Version == "" {
		return nil, fmt.Errorf("%s: version missing", path)
	}
	if len(doc.Spec.Toolchains) == 0 {
		return nil, fmt.Errorf("%s: toolchains missing", path)
	}
	p := &Platform{Version: doc.Version, Listed: true}
	for i, d := range doc.Spec.Toolchains {
		where := fmt.Sprintf("toolchain %d", i+1)
		log.Verbosef("        %s", where)
		t, err := d.toolchain(path, where, true, log)
		if err != nil {
			return nil, err
		}
		p.Toolchains = append(p.Toolchains, t)
	}
	return p, nil
}

// toolchain validates a toolchain; where names it in messages ("" for the spec of a
// v1alpha1 platform), listed says it is one of a v1alpha2 platform.
func (d *toolchainDoc) toolchain(path, where string, listed bool, log *diag.Logger) (Toolchain, error) {
	at := path
	if where != "" {
		at = path + ": " + where
	}
	schema := d.Schema
	if schema == nil {
		schema = &sourceDoc{}
	}
	if schema.Version == "" {
		return Toolchain{}, fmt.Errorf("%s: schema version missing", at)
	}
	var t Toolchain
	var err error
	if t.Engine, err = d.Engine.source(at, ModuleEngine, ""); err != nil {
		return Toolchain{}, err
	}
	log.Verbosef("        %s '%s'", KindEngine, t.Engine.Version)
	// The schema's type comes from `source` (default oci) unless `type` is given,
	// and its URL from the type unless `url` is given.
	schemaType := OCI
	if schema.Source != "" {
		if schemaType, err = ParseSourceType(schema.Source); err != nil {
			return Toolchain{}, fmt.Errorf("%s: schema: %w", at, err)
		}
	}
	if t.Schema, err = schema.source(at, ModuleSchema, schemaType); err != nil {
		return Toolchain{}, err
	}
	if t.Schema.URL == "" {
		t.Schema.URL = map[SourceType]string{OCI: constants.SchemaOCI(), Git: constants.SchemaGit(), Path: constants.DefaultSchemaPath}[t.Schema.Type]
	}
	log.Verbosef("        KPlanSchema '%s'", t.Schema.Version)

	// Handlers are KPlan modules: unlike engine dependencies, they have no default URL.
	if t.Handlers, err = parseDependencies(at, "handlers", &d.Handlers, "", log); err != nil {
		return Toolchain{}, err
	}
	for _, h := range t.Handlers {
		if err := ValidateHandlerName(h.Name); err != nil {
			return Toolchain{}, fmt.Errorf("%s: %w", at, err)
		}
	}
	if !listed {
		return t, nil
	}
	if t.Path, err = platformPath(at, "path", d.Path); err != nil {
		return Toolchain{}, err
	}
	if t.Dependencies, err = parseSharedModules(at, &d.Dependencies, t.Handlers, log); err != nil {
		return Toolchain{}, err
	}
	return t, nil
}

// platformPath checks a directory inside the platform module, relative to its manifest,
// and returns it clean, with slashes; "." becomes "" (the module itself).
func platformPath(at, what, p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("%s: %s missing (\".\" for the platform's directory)", at, what)
	}
	clean := path.Clean(filepathToSlash(p))
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.VolumeName(p) != "" {
		return "", fmt.Errorf("%s: %s %q must be a directory inside the platform, relative to its %s", at, what, p, ManifestFile)
	}
	if clean == "." {
		return "", nil
	}
	return clean, nil
}

// parseSharedModules reads the dependencies of a toolchain's settings: KCL modules inside
// the platform, as path sources (type path, the default; url relative to the manifest).
// Their names must differ from the handlers' and the reserved names.
func parseSharedModules(at string, node *yaml.Node, handlers []Dependency, log *diag.Logger) ([]Dependency, error) {
	if node.Kind != 0 && node.Kind != yaml.MappingNode && node.ShortTag() != "!!null" {
		return nil, fmt.Errorf("%s: dependencies must be a mapping", at)
	}
	var deps []Dependency
	for i := 0; i+1 < len(node.Content); i += 2 {
		name, err := getDependencyName(at, node.Content[i], deps)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(handlers, func(h Dependency) bool { return h.Name == name }) {
			return nil, fmt.Errorf("%s: dependency '%s' has the name of a handler", at, name)
		}
		var d *sourceDoc
		if err := node.Content[i+1].Decode(&d); err != nil {
			return nil, fmt.Errorf("%s: dependency '%s': %w", at, name, err)
		}
		src, err := d.source(at, name, Path)
		if err != nil {
			return nil, err
		}
		if src.Type != Path {
			return nil, fmt.Errorf("%s: dependency '%s': only modules inside the platform (type path) are allowed, not %s", at, name, src.Type)
		}
		if src.URL == "" {
			return nil, fmt.Errorf("%s: url missing for %s", at, name)
		}
		if src.URL, err = platformPath(at, "dependency '"+name+"'", src.URL); err != nil {
			return nil, err
		}
		if src.URL == "" {
			return nil, fmt.Errorf("%s: dependency '%s' is the platform's directory itself", at, name)
		}
		log.Verbosef("        %s (%s)", name, src.URL)
		deps = append(deps, Dependency{Name: name, Source: src})
	}
	return deps, nil
}

// LoadSchema reads the manifest of a schema module. Versions before the manifest
// existed have none: ok is false, and the schema is compatible only with itself.
func LoadSchema(p string) (s *Schema, ok bool, err error) {
	if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	var doc struct {
		header `yaml:",inline"`
		Spec   struct {
			Compatible struct {
				Packages Version `yaml:"packages"`
				Settings Version `yaml:"settings"`
			} `yaml:"compatible"`
		} `yaml:"spec"`
	}
	if err := load(p, KindSchema, &doc, &doc.header); err != nil {
		return nil, false, err
	}
	if doc.Version == "" {
		return nil, false, fmt.Errorf("%s: version missing", p)
	}
	s = &Schema{Version: doc.Version, Packages: doc.Spec.Compatible.Packages, Settings: doc.Spec.Compatible.Settings}
	for _, b := range []struct {
		name string
		v    Version
	}{{"packages", s.Packages}, {"settings", s.Settings}} {
		if b.v == "" {
			return nil, false, fmt.Errorf("%s: compatible.%s missing", p, b.name)
		}
		if CompareVersions(string(b.v), string(s.Version)) > 0 {
			return nil, false, fmt.Errorf("%s: compatible.%s %s is newer than the schema (%s)", p, b.name, b.v, s.Version)
		}
	}
	return s, true, nil
}

// LoadEngine reads the manifest of an engine module.
func LoadEngine(path string, log *diag.Logger) (*Engine, error) {
	var doc struct {
		header `yaml:",inline"`
		Spec   struct {
			schemaVersionDoc `yaml:",inline"`
			HandlerAPIs      []int     `yaml:"handlerAPIs"`
			Dependencies     yaml.Node `yaml:"dependencies"` // a node, to keep the order
		} `yaml:"spec"`
	}
	var err error
	if err = load(path, KindEngine, &doc, &doc.header); err != nil {
		return nil, err
	}
	if err = checkManifestVersions(path, doc.Version, doc.Spec.Schema.Version); err != nil {
		return nil, err
	}
	for _, v := range doc.Spec.HandlerAPIs {
		if v < 1 {
			return nil, fmt.Errorf("%s: handlerAPIs must be positive integers, got %d", path, v)
		}
	}
	e := &Engine{Version: doc.Version, SchemaVersion: doc.Spec.Schema.Version, HandlerAPIs: doc.Spec.HandlerAPIs}
	if e.Dependencies, err = parseDependencies(path, "dependencies", &doc.Spec.Dependencies, constants.KCLOCI(), log); err != nil {
		return nil, err
	}
	return e, nil
}

// parseDependencies reads a mapping of module names to sources (section `what`),
// keeping the file order. The type defaults to oci; the url to <defaultURL>/<name>,
// or is required if defaultURL is "".
func parseDependencies(path, what string, node *yaml.Node, defaultURL string, log *diag.Logger) ([]Dependency, error) {
	if node.Kind != 0 && node.Kind != yaml.MappingNode && node.ShortTag() != "!!null" {
		return nil, fmt.Errorf("%s: %s must be a mapping", path, what)
	}
	var deps []Dependency
	for i := 0; i+1 < len(node.Content); i += 2 {
		name, err := getDependencyName(path, node.Content[i], deps)
		if err != nil {
			return nil, err
		}
		src, err := getDependencySource(path, name, node.Content[i+1], defaultURL)
		if err != nil {
			return nil, err
		}
		log.Verbosef("        %s '%s'", name, src.Version)
		deps = append(deps, Dependency{Name: name, Source: *src})
	}
	return deps, nil
}

// LoadHandler reads the manifest of a handler module.
func LoadHandler(path string, log *diag.Logger) (*Handler, error) {
	var doc struct {
		header `yaml:",inline"`
		Spec   struct {
			schemaVersionDoc `yaml:",inline"`
			HandlerAPI       *int      `yaml:"handlerAPI"`
			Schemas          []string  `yaml:"schemas"`
			Dependencies     yaml.Node `yaml:"dependencies"`
		} `yaml:"spec"`
	}
	if err := load(path, KindHandler, &doc, &doc.header); err != nil {
		return nil, err
	}
	if err := checkManifestVersions(path, doc.Version, doc.Spec.Schema.Version); err != nil {
		return nil, err
	}
	if doc.Spec.HandlerAPI == nil {
		return nil, fmt.Errorf("%s: handlerAPI missing", path)
	}
	if *doc.Spec.HandlerAPI < 1 {
		return nil, fmt.Errorf("%s: handlerAPI must be a positive integer, got %d", path, *doc.Spec.HandlerAPI)
	}
	for i, name := range doc.Spec.Schemas {
		if !moduleNameRE.MatchString(name) {
			return nil, fmt.Errorf("%s: invalid schema name %q: use letters, digits and '_', starting with a letter or '_'", path, name)
		}
		if slices.Contains(doc.Spec.Schemas[:i], name) {
			return nil, fmt.Errorf("%s: schema '%s' listed twice", path, name)
		}
	}
	h := &Handler{Version: doc.Version, SchemaVersion: doc.Spec.Schema.Version, HandlerAPI: *doc.Spec.HandlerAPI, Schemas: doc.Spec.Schemas}
	var err error
	if h.Dependencies, err = parseDependencies(path, "dependencies", &doc.Spec.Dependencies, constants.KCLOCI(), log); err != nil {
		return nil, err
	}
	return h, nil
}

func getDependencyName(path string, node *yaml.Node, deps []Dependency) (string, error) {
	name := node.Value
	if slices.Contains(reservedNames, name) {
		return "", fmt.Errorf("%s: reserved name used for dependency '%s'", path, name)
	}
	if err := ValidateModuleName(name); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if slices.ContainsFunc(deps, func(d Dependency) bool { return d.Name == name }) {
		return "", fmt.Errorf("%s: dependency '%s' defined twice", path, name)
	}
	return name, nil
}

func getDependencySource(path, name string, node *yaml.Node, defaultURL string) (*Source, error) {
	var d *sourceDoc
	if err := node.Decode(&d); err != nil {
		return nil, fmt.Errorf("%s: dependency '%s': %w", path, name, err)
	}
	// An oci module unless type says otherwise.
	src, err := d.source(path, name, OCI)
	if err != nil {
		return nil, err
	}
	if src.URL == "" {
		if defaultURL == "" {
			return nil, fmt.Errorf("%s: url missing for %s", path, name)
		}
		src.URL = defaultURL + "/" + name
	}
	return &src, nil
}

// reservedNames cannot be used for engine dependencies or handlers. "app" is
// reserved because the application is copied to the workspace directory of that
// name, "crs" because the workspace has the generated module of that name.
var reservedNames = []string{ModulePackages, ModulePlatform, ModuleEngine, ModuleSchema, ModuleApp, ModuleCRS}

// CheckHandlerNames rejects handlers named like an engine dependency: all modules
// share the workspace, one directory per name.
func CheckHandlerNames(path string, handlers, engineDeps []Dependency) error {
	for _, h := range handlers {
		if slices.ContainsFunc(engineDeps, func(d Dependency) bool { return d.Name == h.Name }) {
			return fmt.Errorf("%s: handler '%s' has the name of an engine dependency; rename the handler", path, h.Name)
		}
	}
	return nil
}

// Module names are KCL identifiers: they are imported by name.
var moduleNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// ValidateModuleName rejects names that are unsafe as a directory name or as a
// kcl.mod dependency key, such as "../x", or that KCL cannot import, such as "my-mod".
func ValidateModuleName(name string) error {
	if !moduleNameRE.MatchString(name) {
		return fmt.Errorf("invalid module name %q: use letters, digits and '_', at most 63 characters, starting with a letter or '_' (the name is imported in KCL)", name)
	}
	return nil
}

// kclKeywords cannot name handlers: the generated handlers.k uses handler names as
// attribute names.
var kclKeywords = []string{
	"import", "as", "schema", "lambda", "if", "elif", "else", "for", "in", "not", "and", "or",
	"is", "rule", "type", "assert", "check", "mixin", "protocol", "True", "False", "None",
	"Undefined", "all", "any", "filter", "map",
}

// ValidateHandlerName checks a handler name: a module name that is no KCL keyword.
func ValidateHandlerName(name string) error {
	if err := ValidateModuleName(name); err != nil {
		return err
	}
	if slices.Contains(kclKeywords, name) {
		return fmt.Errorf("invalid handler name %q: a KCL keyword", name)
	}
	return nil
}

// load reads the YAML file at path into doc and checks its header h (part of doc).
func load(path, kind string, doc any, h *header) error {
	if err := ReadYAML(path, doc); err != nil {
		return err
	}
	return CheckHeader(path, kind, h.APIVersion, h.Kind)
}

// ManifestVersion returns the top-level version of a module manifest, e.g. for a
// module from a path source, whose reference needs no version.
func ManifestVersion(path string) (Version, error) {
	var h header
	if err := ReadYAML(path, &h); err != nil {
		return "", err
	}
	if h.Version == "" {
		return "", fmt.Errorf("%s: version missing", path)
	}
	return h.Version, nil
}

// ReadYAML decodes the YAML file at path into v.
func ReadYAML(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("file not found: %s", path)
	}
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if len(doc.Content) == 0 {
		return nil // empty document
	}
	if doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%s: expected a YAML mapping", path)
	}
	if err := doc.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// CheckHeader checks a document's apiVersion and kind.
func CheckHeader(path, wantKind, apiVersion, kind string) error {
	if apiVersion != APIVersion || kind != wantKind {
		return fmt.Errorf("%s: want apiVersion %s and kind %s, got %q and %q", path, APIVersion, wantKind, apiVersion, kind)
	}
	return nil
}

func checkManifestVersions(path string, version, schema Version) error {
	if version == "" {
		return fmt.Errorf("%s: version missing", path)
	}
	if schema == "" {
		return fmt.Errorf("%s: schema version missing", path)
	}
	return nil
}

// source validates a module reference. defType is used when no type is given;
// "" makes type and url required. A path source needs no version: it is a
// directory, versioned with the file naming it.
func (d *sourceDoc) source(path, name string, defType SourceType) (Source, error) {
	if d == nil || *d == (sourceDoc{}) {
		return Source{}, fmt.Errorf("%s: missing spec for %s", path, name)
	}
	t := defType
	if d.Type != "" || defType == "" {
		var err error
		if t, err = ParseSourceType(d.Type); err != nil {
			return Source{}, fmt.Errorf("%s: %s: %w", path, name, err)
		}
	}
	if d.Version == "" && t != Path {
		return Source{}, fmt.Errorf("%s: version missing for %s", path, name)
	}
	if d.URL == "" && defType == "" {
		return Source{}, fmt.Errorf("%s: url missing for %s", path, name)
	}
	return Source{Type: t, URL: d.URL, Version: d.Version}, nil
}

func filepathToSlash(p string) string { return strings.ReplaceAll(p, `\`, "/") }

// ParseVersion reads a release version: numbers separated by dots, optionally prefixed
// with "v", e.g. 0.0.19, 1.35 or v2.1.0. Anything else (pre-releases, "latest") is not a
// release.
func ParseVersion(v string) ([]int, bool) {
	v = strings.TrimPrefix(v, "v")
	if v == "" {
		return nil, false
	}
	var nums []int
	for _, s := range strings.Split(v, ".") {
		if s == "" || strings.Trim(s, "0123456789") != "" {
			return nil, false
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, false
		}
		nums = append(nums, n)
	}
	return nums, true
}

// CompareVersions orders two versions numerically: -1, 0 or 1. Missing parts count as 0,
// so 1.2 equals 1.2.0. Versions that are not releases compare as text, after all releases.
func CompareVersions(a, b string) int {
	na, okA := ParseVersion(a)
	nb, okB := ParseVersion(b)
	switch {
	case !okA && !okB:
		return strings.Compare(a, b)
	case !okA:
		return 1
	case !okB:
		return -1
	}
	for i := 0; i < max(len(na), len(nb)); i++ {
		x, y := 0, 0
		if i < len(na) {
			x = na[i]
		}
		if i < len(nb) {
			y = nb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
