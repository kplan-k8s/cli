// Package lock reads and writes lock files (kind KPlanLock): every module of an
// application pinned by digest.
package lock

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/spec"
)

// Kind is the kind of a lock file.
const Kind = "KPlanLock"

// Required are the modules every lock pins, in the order resolve writes them.
// Engine dependencies follow them.
var Required = []string{spec.ModuleSchema, spec.ModulePackages, spec.ModulePlatform, spec.ModuleEngine}

// Role says what a locked module is for; it selects the kcl.mod a module gets
// and the modules the generated files refer to.
type Role string

// Roles.
const (
	RoleCore       Role = "core"       // schema, packages, platform, engine
	RoleDependency Role = "dependency" // KCL module the engine or a handler depends on
	RoleHandler    Role = "handler"    // custom resource handler of the platform
)

// Entry is one pinned module.
type Entry struct {
	Name   string
	Role   Role
	Source spec.Source
	Digest string // "" for path sources
	// Requested is the URL the spec or manifest names, if the module was fetched
	// from Source.URL instead (resolve with CUSTOM_OCI); "" otherwise.
	Requested string
	// Toolchain is, for the platform, the number of the toolchain chosen from its list
	// (1 for the first); 0 for a platform with a single one (apiVersion v1alpha1).
	Toolchain int
}

// Toolchain returns the index of the platform's toolchain the lock was resolved for
// (0 for the first or only one).
func (l *Lock) Toolchain() int {
	if e, ok := l.Get(spec.ModulePlatform); ok && e.Toolchain > 0 {
		return e.Toolchain - 1
	}
	return 0
}

// RequestedSource returns the source as the spec or manifest names it.
func (e Entry) RequestedSource() spec.Source {
	s := e.Source
	if e.Requested != "" {
		s.URL = e.Requested
	}
	return s
}

// Names returns the names of the entries with the given role, in lock order.
func (l *Lock) Names(role Role) []string {
	var names []string
	for _, e := range l.Entries {
		if e.Role == role {
			names = append(names, e.Name)
		}
	}
	return names
}

// Lock is the content of a lock file. Entries keep their file order.
type Lock struct {
	Entries []Entry
	// Hash identifies the modules of the lock except the package: the key of the cached
	// workspace, shared by all applications on the same platform, engine and schema. Each
	// package has a directory of its own in it (packages/<category>/<name>/<digest>). With
	// the package in the hash, every application (one package each) had a workspace of its
	// own, with copies of platform, engine, schema and their dependencies.
	Hash string
}

// Get returns the entry for a module.
func (l *Lock) Get(name string) (Entry, bool) {
	i := slices.IndexFunc(l.Entries, func(e Entry) bool { return e.Name == name })
	if i < 0 {
		return Entry{}, false
	}
	return l.Entries[i], true
}

// document is the file layout. spec maps module names to entries; it is a node so
// that the order of the entries is kept.
type document struct {
	APIVersion string    `yaml:"apiVersion"`
	Kind       string    `yaml:"kind"`
	Spec       yaml.Node `yaml:"spec"`
}

type entryDoc struct {
	Role    string       `yaml:"role,omitempty"`
	Type    string       `yaml:"type"`
	URL     string       `yaml:"url"`
	Version spec.Version `yaml:"version,omitempty"`
	Digest  string       `yaml:"digest,omitempty"`
	// Requested is written only for a module fetched from another URL than named.
	Requested string `yaml:"requested,omitempty"`
	// Toolchain is written only for the platform, if it has a list of toolchains.
	Toolchain int `yaml:"toolchain,omitempty"`
}

// Load reads and validates a lock file.
func Load(path string, log *diag.Logger) (*Lock, error) {
	log.Verbosef("Loading %s '%s'", Kind, path)
	var doc document
	if err := spec.ReadYAML(path, &doc); err != nil {
		return nil, err
	}
	if err := spec.CheckHeader(path, Kind, doc.APIVersion, doc.Kind); err != nil {
		return nil, err
	}
	if doc.Spec.Kind != 0 && doc.Spec.Kind != yaml.MappingNode && doc.Spec.ShortTag() != "!!null" {
		return nil, fmt.Errorf("%s: spec must be a mapping", path)
	}
	l := &Lock{}
	for i := 0; i+1 < len(doc.Spec.Content); i += 2 {
		name := doc.Spec.Content[i].Value
		if err := spec.ValidateModuleName(name); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if _, dup := l.Get(name); dup {
			return nil, fmt.Errorf("%s: module '%s' locked twice", path, name)
		}
		e, err := parseEntry(name, doc.Spec.Content[i+1])
		if err != nil {
			return nil, fmt.Errorf("%s: module '%s': %w", path, name, err)
		}
		l.Entries = append(l.Entries, e)
	}
	for _, name := range Required {
		if _, ok := l.Get(name); !ok {
			return nil, fmt.Errorf("%s: no entry for '%s'; run resolve to regenerate the lock", path, name)
		}
	}
	h, err := HashStruct(withoutPackages(doc.Spec))
	if err != nil {
		return nil, fmt.Errorf("%s: hash calculation: %w", path, err)
	}
	l.Hash = h
	return l, nil
}

// withoutPackages returns the spec node without the entry of the package (see Lock.Hash).
func withoutPackages(n yaml.Node) yaml.Node {
	out := n
	out.Content = nil
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != spec.ModulePackages {
			out.Content = append(out.Content, n.Content[i], n.Content[i+1])
		}
	}
	return out
}

func parseEntry(name string, n *yaml.Node) (Entry, error) {
	var d entryDoc
	if err := n.Decode(&d); err != nil {
		return Entry{}, err
	}
	t, err := spec.ParseSourceType(d.Type)
	if err != nil {
		return Entry{}, err
	}
	required := []struct{ name, value string }{{"url", d.URL}}
	// A path source is a directory, pinned by the commit of the spec or by the
	// digest of the module it lies in: it has neither version nor digest of its own.
	if t != spec.Path {
		required = append(required, struct{ name, value string }{"version", string(d.Version)}, struct{ name, value string }{"digest", d.Digest})
	}
	for _, f := range required {
		if f.value == "" {
			return Entry{}, fmt.Errorf("%s missing", f.name)
		}
	}
	role, err := parseRole(name, d.Role)
	if err != nil {
		return Entry{}, err
	}
	if d.Requested != "" && t != spec.OCI {
		return Entry{}, fmt.Errorf("requested is only for oci sources")
	}
	if d.Toolchain != 0 && name != spec.ModulePlatform {
		return Entry{}, fmt.Errorf("toolchain is only for the platform")
	}
	if d.Toolchain < 0 {
		return Entry{}, fmt.Errorf("toolchain must be a positive number, got %d", d.Toolchain)
	}
	return Entry{Name: name, Role: role, Source: spec.Source{Type: t, URL: d.URL, Version: d.Version}, Digest: d.Digest, Requested: d.Requested, Toolchain: d.Toolchain}, nil
}

// parseRole validates a role. Locks written before roles existed have none: core
// modules are known by name, everything else was an engine dependency.
func parseRole(name, role string) (Role, error) {
	core := slices.Contains(Required, name)
	switch r := Role(role); r {
	case RoleCore:
		if !core {
			return "", fmt.Errorf("role core is only for %s", strings.Join(Required, ", "))
		}
		return r, nil
	case RoleDependency, RoleHandler:
		if core {
			return "", fmt.Errorf("role %s for a core module; want core", r)
		}
		return r, nil
	case "":
		if core {
			return RoleCore, nil
		}
		return RoleDependency, nil
	}
	return "", fmt.Errorf("invalid role %q (want core, dependency or handler)", role)
}

// Write writes the lock file.
func Write(path string, l *Lock, log *diag.Logger) error {
	log.Verbosef("Writing lockfile '%s'", path)
	data, err := Marshal(l)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o666)
}

// Marshal returns the lock file content.
func Marshal(l *Lock) ([]byte, error) {
	doc := document{APIVersion: spec.APIVersion, Kind: Kind, Spec: yaml.Node{Kind: yaml.MappingNode}}
	for _, e := range l.Entries {
		var value yaml.Node
		if err := value.Encode(entryDoc{Role: string(e.Role), Type: string(e.Source.Type), URL: e.Source.URL, Version: e.Source.Version, Digest: e.Digest, Requested: e.Requested, Toolchain: e.Toolchain}); err != nil {
			return nil, err
		}
		// Tagged as a string, so names such as "true" are quoted.
		doc.Spec.Content = append(doc.Spec.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: e.Name}, &value)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
