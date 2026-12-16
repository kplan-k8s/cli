// Package versions finds the version references between KPlan modules in checkouts: the
// versions of the schema, engines, handlers, platforms and packages that manifests and
// application specs name. It checks them against the modules' own versions (or the latest
// published ones) and updates them in place.
package versions

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/spec"
)

// Kind is the kind of a module.
type Kind string

// Module kinds.
const (
	Schema   Kind = "schema"
	Engine   Kind = "engine"
	Handler  Kind = "handler"
	Platform Kind = "platform"
	Package  Kind = "package"
	App      Kind = "app" // an application spec: it has references, no version of its own
)

var manifestKinds = map[string]Kind{
	spec.KindEngine:   Engine,
	spec.KindHandler:  Handler,
	spec.KindPlatform: Platform,
	spec.KindPackage:  Package,
}

// Module is a module checked out locally, with its own version.
type Module struct {
	Kind Kind
	Name string // name of its directory (a package: its manifest's name, if any), usually the last element of its URL
	// Category of a package (its manifest's category, if any): the element of its URL
	// before the name.
	Category string
	Version  string
	File     string // file with the version
}

// Ref is a reference to a version of a module, at the position of the version in a file.
type Ref struct {
	Kind   Kind
	Name   string      // name of the referenced module: the last element of its URL
	Source spec.Source // as written, with the default type and URL filled in
	File   string
	Line   int // of the version scalar, 1-based
	Column int // of the version scalar, 1-based, in characters
	// Minimum says the version is the oldest the referencing module works with, not the one
	// it must have: the schema version of packages, handlers and platform settings, which
	// newer compatible schemas render. Such a reference is never outdated.
	Minimum bool
	style   yaml.Style
}

func (r Ref) String() string { return describe(r.Kind, r.Name) }

func describe(k Kind, name string) string {
	if name == "" || name == string(k) {
		return string(k)
	}
	return fmt.Sprintf("%s '%s'", k, name)
}

// skipDirs are not searched: tools' and build output, test data, and other repositories.
var skipDirs = map[string]bool{"build": true, "dist": true, "testdata": true, "node_modules": true, "vendor": true}

// Scan finds the modules and the references in the directories. It reads every kplan.yaml
// (manifests and application specs) and the kcl.mod of the schema. Hidden directories and
// skipDirs are left out, and symbolic links are not followed.
func Scan(dirs []string) ([]Module, []Ref, error) {
	mods, refs, _, err := scan(dirs)
	return mods, refs, err
}

// scan is Scan, also returning the kind of each file read: the kind of its module, or App
// for application specs.
func scan(dirs []string) ([]Module, []Ref, map[string]Kind, error) {
	var mods []Module
	var refs []Ref
	kinds := map[string]Kind{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != dir && (strings.HasPrefix(d.Name(), ".") || skipDirs[d.Name()]) {
					return filepath.SkipDir
				}
				return nil
			}
			switch d.Name() {
			case spec.ManifestFile:
				m, r, k, err := scanManifest(p)
				if err != nil {
					return err
				}
				mods, refs = append(mods, m...), append(refs, r...)
				if k != "" {
					kinds[p] = k
				}
			case "kcl.mod":
				if name, version := kclModPackage(p); name == spec.ModuleSchema && version != "" {
					mods = append(mods, Module{Kind: Schema, Name: name, Version: version, File: p})
					kinds[p] = Schema
				}
			}
			return nil
		})
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return mods, refs, kinds, nil
}

var (
	kclModNameRE    = regexp.MustCompile(`(?m)^name\s*=\s*"([^"]*)"`)
	kclModVersionRE = regexp.MustCompile(`(?m)^version\s*=\s*"([^"]*)"`)
)

// kclModPackage returns name and version of the [package] in a kcl.mod.
func kclModPackage(p string) (name, version string) {
	data, err := os.ReadFile(p)
	if err != nil {
		return "", ""
	}
	pkg, _, _ := strings.Cut(string(data), "\n[dependencies]")
	if m := kclModNameRE.FindStringSubmatch(pkg); m != nil {
		name = m[1]
	}
	if m := kclModVersionRE.FindStringSubmatch(pkg); m != nil {
		version = m[1]
	}
	return name, version
}

// scanManifest reads a kplan.yaml: the module it describes (for manifests), the
// references it contains and its kind. Files that are not kplan documents are ignored.
func scanManifest(p string) ([]Module, []Ref, Kind, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, nil, "", err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, nil, "", fmt.Errorf("%s: %w", p, err)
	}
	if len(doc.Content) == 0 {
		return nil, nil, "", nil
	}
	root := doc.Content[0]
	kind := scalar(get(root, "kind"))
	switch api := scalar(get(root, "apiVersion")); {
	case api == spec.APIVersion:
	case api == spec.APIVersionToolchains && kind == spec.KindPlatform:
	default:
		return nil, nil, "", nil
	}
	body := get(root, "spec")
	var mods []Module
	var refs []Ref
	fileKind := manifestKinds[kind]
	if kind == spec.KindKPlan {
		fileKind = App
	}
	if k, ok := manifestKinds[kind]; ok {
		if v := scalar(get(root, "version")); v != "" {
			m := newModule(k, p, v)
			if n := scalar(get(root, "name")); (k == Package || k == Platform) && n != "" {
				m.Name = n
			}
			if k == Package {
				m.Category = scalar(get(root, "category"))
			}
			mods = append(mods, m)
		}
		if r, ok := schemaRef(p, get(body, "schema")); ok {
			r.Minimum = k == Package || k == Handler
			refs = append(refs, r)
		}
	}
	switch kind {
	case spec.KindPlatform:
		toolchains := []*yaml.Node{body}
		if list := get(body, "toolchains"); list != nil && list.Kind == yaml.SequenceNode {
			toolchains = list.Content
		}
		for _, t := range toolchains {
			if t != body { // the schema of a v1alpha1 platform was read above
				if r, ok := schemaRef(p, get(t, "schema")); ok {
					r.Minimum = true
					refs = append(refs, r)
				}
			}
			if r, ok := sourceRef(p, Engine, get(t, "engine"), spec.ModuleEngine); ok {
				refs = append(refs, r)
			}
			if h := get(t, "handlers"); h != nil && h.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(h.Content); i += 2 {
					if r, ok := sourceRef(p, Handler, h.Content[i+1], h.Content[i].Value); ok {
						refs = append(refs, r)
					}
				}
			}
		}
	case spec.KindKPlan:
		for _, s := range []struct {
			kind Kind
			key  string
		}{{Package, "package"}, {Platform, "platform"}} {
			if r, ok := sourceRef(p, s.kind, get(body, s.key), s.key); ok {
				refs = append(refs, r)
			}
		}
	}
	return mods, refs, fileKind, nil
}

// newModule describes the module of a manifest. It is named after its directory, which
// usually is the last element of its URL (a package after its manifest's name, if any).
func newModule(k Kind, manifest, version string) Module {
	dir := filepath.Dir(manifest)
	m := Module{Kind: k, Name: filepath.Base(dir), Version: version, File: manifest}
	if abs, err := filepath.Abs(dir); err == nil {
		m.Name = filepath.Base(abs)
	}
	return m
}

// schemaRef reads spec.schema of a manifest; path sources are no references. Its type comes from `type` or `source`
// (default oci) and its URL from the type unless `url` is given, as for the platform.
func schemaRef(file string, n *yaml.Node) (Ref, bool) {
	r, ok := ref(file, Schema, n)
	if !ok {
		return r, false
	}
	r.Name = spec.ModuleSchema
	t := scalar(get(n, "type"))
	if t == "" {
		t = scalar(get(n, "source"))
	}
	r.Source.Type = spec.OCI
	if t != "" {
		r.Source.Type = spec.SourceType(t)
	}
	if r.Source.Type == spec.Path {
		return r, false // a directory, versioned with the file naming it
	}
	if r.Source.URL == "" {
		r.Source.URL = map[spec.SourceType]string{spec.OCI: constants.SchemaOCI(), spec.Git: constants.SchemaGit(), spec.Path: constants.DefaultSchemaPath}[r.Source.Type]
	}
	return r, true
}

// sourceRef reads a module reference with type (default oci), url and version;
// path sources are no references. Its name
// is the last element of the URL, else fallback.
func sourceRef(file string, k Kind, n *yaml.Node, fallback string) (Ref, bool) {
	r, ok := ref(file, k, n)
	if !ok {
		return r, false
	}
	r.Source.Type = spec.OCI
	if t := scalar(get(n, "type")); t != "" {
		r.Source.Type = spec.SourceType(t)
	}
	if r.Source.Type == spec.Path {
		return r, false // a directory, versioned with the file naming it
	}
	r.Name = urlName(r.Source.URL)
	if r.Name == "" {
		r.Name = fallback
	}
	return r, true
}

func ref(file string, k Kind, n *yaml.Node) (Ref, bool) {
	v := get(n, "version")
	if v == nil || v.Kind != yaml.ScalarNode || v.Value == "" {
		return Ref{}, false
	}
	return Ref{
		Kind:   k,
		Source: spec.Source{URL: scalar(get(n, "url")), Version: spec.Version(v.Value)},
		File:   file,
		Line:   v.Line,
		Column: v.Column,
		style:  v.Style,
	}, true
}

// urlName returns the last path element of a module URL, without ".git".
func urlName(url string) string {
	if i := strings.Index(url, "://"); i >= 0 {
		url = url[i+3:]
	}
	url = strings.TrimSuffix(strings.TrimRight(strings.ReplaceAll(url, `\`, "/"), "/"), ".git")
	if url == "" {
		return ""
	}
	return path.Base(url)
}

// get returns the value of key in a mapping node, or nil.
func get(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func scalar(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// errNotFound reports a version that is not where the scan found it.
var errNotFound = errors.New("version not found at its position")
