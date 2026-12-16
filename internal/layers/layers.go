// Package layers builds a platform from layered directories (engine
// docs/concepts/platform-layers.md): a platform is a directory whose kplan.yaml of kind
// KPlanPlatform has a version; the directories above it with a kplan.yaml of that kind and
// without a version are its bases. Building merges them, top down, into one directory: the
// flat platform kplan and the Argo CD plugin render.
package layers

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/fsutil"
	"github.com/kplan-k8s/cli/internal/kclmod"
	"github.com/kplan-k8s/cli/internal/spec"
)

// HeldBack marks a directory that is not published (as the module Makefile's
// DO_NOT_PUBLISH).
const HeldBack = "DO_NOT_PUBLISH"

// Platform is a platform directory with its bases.
type Platform struct {
	// Dir is the platform's own directory, absolute.
	Dir string
	// Layers are the directories merged, the topmost base first and Dir last.
	Layers []string
	// Name is the platform's name: `name` in its kplan.yaml, else its directory's.
	Name    string
	Version spec.Version
}

// Layered says whether the platform has bases: a platform without is used as it is.
func (p *Platform) Layered() bool { return len(p.Layers) > 1 }

// nameRE is a path component of an OCI repository name.
var nameRE = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`)

// ValidName says whether name can be a platform's name: a path component of an OCI
// repository (platforms/<name>).
func ValidName(name string) bool { return nameRE.MatchString(name) }

// manifest is the part of a kplan.yaml that decides what a directory is.
type manifest struct {
	APIVersion string       `yaml:"apiVersion"`
	Kind       string       `yaml:"kind"`
	Version    spec.Version `yaml:"version"`
	Name       string       `yaml:"name"`
}

// readManifest reads dir's kplan.yaml; ok is false if there is none.
func readManifest(dir string) (m manifest, ok bool, err error) {
	p := filepath.Join(dir, spec.ManifestFile)
	if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
		return m, false, nil
	}
	if err := spec.ReadYAML(p, &m); err != nil {
		return m, true, err
	}
	return m, true, nil
}

// IsPlatform says whether dir has a kplan.yaml of kind KPlanPlatform: a platform or a base.
func IsPlatform(dir string) bool {
	m, ok, err := readManifest(dir)
	return ok && err == nil && m.Kind == spec.KindPlatform
}

// IsLeaf says whether dir is a platform: a kplan.yaml of kind KPlanPlatform with a version,
// not a base.
func IsLeaf(dir string) bool {
	m, ok, err := readManifest(dir)
	return ok && err == nil && m.Kind == spec.KindPlatform && m.Version != ""
}

// Find returns the platform in dir with its bases. dir's kplan.yaml must be a platform's
// (kind KPlanPlatform, with a version); the bases are the directories above it, as long as
// each has a kplan.yaml of that kind. A base has neither a version (that would make it a
// platform, and a platform has none below it) nor a name.
func Find(dir string) (*Platform, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	m, ok, err := readManifest(abs)
	if err != nil {
		return nil, err
	}
	at := filepath.Join(abs, spec.ManifestFile)
	switch {
	case !ok:
		return nil, fmt.Errorf("%s not found", at)
	case m.Kind != spec.KindPlatform:
		return nil, fmt.Errorf("%s: kind %q, want %s", at, m.Kind, spec.KindPlatform)
	case m.Version == "":
		return nil, fmt.Errorf("%s: no version: a base of platforms, not a platform (a platform's kplan.yaml has a version)", at)
	}
	p := &Platform{Dir: abs, Layers: []string{abs}, Name: m.Name, Version: m.Version}
	if p.Name == "" {
		p.Name = filepath.Base(abs)
	}
	for d := filepath.Dir(abs); ; d = filepath.Dir(d) {
		b, ok, err := readManifest(d)
		if err != nil {
			return nil, err
		}
		if !ok || b.Kind != spec.KindPlatform {
			break
		}
		at := filepath.Join(d, spec.ManifestFile)
		if b.Version != "" {
			return nil, fmt.Errorf("%s: a platform (it has a version) above the platform %s: a platform has no platforms below it; remove the version to make it a base", at, abs)
		}
		if b.Name != "" {
			return nil, fmt.Errorf("%s: name in a base: a name is never inherited; set it in the platform's own kplan.yaml", at)
		}
		p.Layers = append([]string{d}, p.Layers...)
		if filepath.Dir(d) == d {
			break
		}
	}
	return p, nil
}

// skipDir says whether a subdirectory of a layer is left out of the platform: hidden
// directories, test instances, builds, documentation and directories held back.
func skipDir(dir, name string) bool {
	if strings.HasPrefix(name, ".") || name == "apps" || name == "build" || name == "docs" {
		return true
	}
	_, err := os.Stat(filepath.Join(dir, name, HeldBack))
	return err == nil
}

// hasPlatform returns the first directory below dir (at any depth, not dir itself) with a
// kplan.yaml of kind KPlanPlatform, skipping what skipDir skips; "" for none.
func hasPlatform(dir string) (string, error) {
	var found string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() || p == dir {
			return nil
		}
		if skipDir(filepath.Dir(p), d.Name()) {
			return filepath.SkipDir
		}
		if IsPlatform(p) {
			found = p
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

// Manifest returns the merged kplan.yaml: the values of the layers' kplan.yaml, a lower
// layer's replacing an upper one's. apiVersion and kind are the same in every layer;
// version and name are the platform's own; each value of spec (e.g. toolchains, a list) is
// replaced as a whole.
func (p *Platform) Manifest() ([]byte, error) {
	var top []*yaml.Node // key, value pairs in order of first appearance
	var specPairs []*yaml.Node
	set := func(pairs *[]*yaml.Node, k, v *yaml.Node) {
		for i := 0; i+1 < len(*pairs); i += 2 {
			if (*pairs)[i].Value == k.Value {
				(*pairs)[i+1] = v
				return
			}
		}
		*pairs = append(*pairs, k, v)
	}
	header := map[string]string{}
	for _, dir := range p.Layers {
		at := filepath.Join(dir, spec.ManifestFile)
		data, err := os.ReadFile(at)
		if err != nil {
			return nil, err
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", at, err)
		}
		if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s: not a mapping", at)
		}
		root := doc.Content[0]
		for i := 0; i+1 < len(root.Content); i += 2 {
			k, v := root.Content[i], root.Content[i+1]
			switch k.Value {
			case "apiVersion", "kind":
				if prev, ok := header[k.Value]; ok && prev != v.Value {
					return nil, fmt.Errorf("%s: %s %s, the layers above have %s: all layers of a platform have the same", at, k.Value, v.Value, prev)
				}
				header[k.Value] = v.Value
				set(&top, k, v)
			case "version", "name":
				if dir != p.Dir {
					return nil, fmt.Errorf("%s: %s in a base", at, k.Value)
				}
				set(&top, k, v)
			case "spec":
				if v.Kind != yaml.MappingNode {
					return nil, fmt.Errorf("%s: spec is not a mapping", at)
				}
				for j := 0; j+1 < len(v.Content); j += 2 {
					set(&specPairs, v.Content[j], v.Content[j+1])
				}
			default:
				set(&top, k, v)
			}
		}
	}
	out := &yaml.Node{Kind: yaml.MappingNode}
	str := func(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: s} }
	value := func(key string) *yaml.Node {
		for i := 0; i+1 < len(top); i += 2 {
			if top[i].Value == key {
				return top[i+1]
			}
		}
		return nil
	}
	for _, key := range []string{"apiVersion", "kind", "version"} {
		if v := value(key); v != nil {
			out.Content = append(out.Content, str(key), v)
		}
	}
	out.Content = append(out.Content, str("name"), str(p.Name))
	for i := 0; i+1 < len(top); i += 2 {
		switch top[i].Value {
		case "apiVersion", "kind", "version", "name":
		default:
			out.Content = append(out.Content, top[i], top[i+1])
		}
	}
	out.Content = append(out.Content, str("spec"), &yaml.Node{Kind: yaml.MappingNode, Content: specPairs})

	var from []string
	base := filepath.Dir(p.Layers[0])
	for _, dir := range p.Layers {
		rel, err := filepath.Rel(base, filepath.Join(dir, spec.ManifestFile))
		if err != nil {
			return nil, err
		}
		from = append(from, filepath.ToSlash(rel))
	}
	out.HeadComment = "Built by kplan platform build from: " + strings.Join(from, ", ")
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{out}}); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Build writes the merged platform into out, which must not exist or be empty: from each
// layer, top down, its *.k files and its subdirectories without platforms or bases in them
// (shared code; hidden directories, apps/, build/, docs/ and directories with a file
// DO_NOT_PUBLISH are left out), a lower layer's files replacing those of the same path;
// the merged kplan.yaml (see Manifest), checked as a platform; a kcl.mod of the module
// platform at the platform's version, and an empty kcl.mod.lock. Symbolic links must point
// into the topmost layer.
func (p *Platform) Build(out string) error {
	if !ValidName(p.Name) {
		where := "its directory's name"
		if p.Name != filepath.Base(p.Dir) {
			where = "name in its kplan.yaml"
		}
		return fmt.Errorf("%s: platform name %q (%s) is no valid path component of a registry: lowercase letters and digits, separated by '.', '_' or '-'; set a valid name in its kplan.yaml", p.Dir, p.Name, where)
	}
	if below, err := hasPlatform(p.Dir); err != nil {
		return err
	} else if below != "" {
		return fmt.Errorf("%s: a platform or base below the platform %s: a platform has none below it", filepath.Join(below, spec.ManifestFile), p.Dir)
	}
	absOut, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	for _, dir := range p.Layers {
		if absOut == dir || isWithin(dir, absOut) {
			return fmt.Errorf("%s: the output would contain the layer %s", out, dir)
		}
		// Inside a layer, only below a directory the build leaves out, e.g. build/.
		if rel, err := filepath.Rel(dir, absOut); err == nil && isWithin(absOut, dir) {
			first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
			if !skipDir(dir, first) {
				return fmt.Errorf("%s: inside the layer %s, the output would be merged into the platform; use e.g. build/", out, dir)
			}
		}
	}
	if entries, err := os.ReadDir(absOut); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s is not empty", out)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(absOut, 0o755); err != nil {
		return err
	}
	confine := p.Layers[0]
	for _, dir := range p.Layers {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			src := filepath.Join(dir, e.Name())
			fi, err := os.Stat(src) // follows a symbolic link
			if err != nil {
				return err
			}
			switch {
			case fi.IsDir():
				if skipDir(dir, e.Name()) {
					continue
				}
				if dir != p.Dir {
					if IsPlatform(src) {
						continue // another platform, or a base of others
					}
					if below, err := hasPlatform(src); err != nil {
						return err
					} else if below != "" {
						continue
					}
				}
				if err := fsutil.CopyTree(src, filepath.Join(absOut, e.Name()), fsutil.CopyOptions{Confine: confine, Skip: []string{".git"}, Exclude: absOut}); err != nil {
					return err
				}
			case fi.Mode().IsRegular() && strings.HasSuffix(e.Name(), ".k"):
				real, err := filepath.EvalSymlinks(src)
				if err != nil {
					return err
				}
				if c, err := filepath.EvalSymlinks(confine); err != nil {
					return err
				} else if !isWithin(real, c) {
					return fmt.Errorf("%s: symlink points outside %s", src, confine)
				}
				data, err := os.ReadFile(src)
				if err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(absOut, e.Name()), data, fi.Mode().Perm()); err != nil {
					return err
				}
			}
		}
	}
	data, err := p.Manifest()
	if err != nil {
		return err
	}
	manifestPath := filepath.Join(absOut, spec.ManifestFile)
	if err := os.WriteFile(manifestPath, data, 0o644); err != nil {
		return err
	}
	if _, err := spec.LoadPlatform(manifestPath, diag.New(io.Discard, false, false)); err != nil {
		return fmt.Errorf("platform %s: the merged %s: %w", p.Name, spec.ManifestFile, err)
	}
	if err := kclmod.WritePaths(absOut, spec.ModulePlatform, string(p.Version), nil); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(absOut, "kcl.mod.lock"), nil, 0o644)
}

// Includes says whether a change of file (absolute, or relative to the current directory)
// changes the platform: its kplan.yaml or a layer's, or a file the build takes (see Build).
// A file that no longer exists, e.g. deleted by the change, is judged by its path.
func (p *Platform) Includes(file string) (bool, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return false, err
	}
	for _, layer := range p.Layers {
		rel, err := filepath.Rel(layer, abs)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			continue
		}
		first, _, nested := strings.Cut(filepath.ToSlash(rel), "/")
		if !nested {
			if first == spec.ManifestFile || strings.HasSuffix(first, ".k") {
				return true, nil
			}
			continue
		}
		if skipDir(layer, first) {
			continue
		}
		if layer == p.Dir {
			return true, nil
		}
		sub := filepath.Join(layer, first)
		if IsPlatform(sub) {
			continue // another platform, or a base of others (or of this one: the next layer)
		}
		if below, err := hasPlatform(sub); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		} else if below != "" {
			continue
		}
		return true, nil
	}
	return false, nil
}

// isWithin says whether p is below dir.
func isWithin(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// Manifests returns the kplan.yaml files of the platform's layers, top down: what a cache
// of a render from the platform's directory depends on besides its .k files.
func (p *Platform) Manifests() []string {
	var files []string
	for _, dir := range p.Layers {
		files = append(files, filepath.Join(dir, spec.ManifestFile))
	}
	return files
}
