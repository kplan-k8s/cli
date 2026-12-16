package layers

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const base = `apiVersion: kplan.io/v1alpha2
kind: KPlanPlatform
spec:
  toolchains:
    - engine: { type: oci, url: example.com/engine, version: 0.2.0 }
      schema: { version: 0.1.18 }
      path: .
`

const oldEngine = `apiVersion: kplan.io/v1alpha2
kind: KPlanPlatform
version: 0.1.3
spec:
  toolchains:
    - engine: { type: oci, url: example.com/engine, version: 0.1.0 }
      schema: { version: 0.1.17 }
      path: .
`

// write creates the files (path: content) below root.
func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		f := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// tree lists the files below dir, sorted, with slashes.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

// repo is a repository with a base, shared code and three platforms: prod and test inherit
// the base's toolchains, lab has its own; below a subdirectory, another base with one.
func repo(t *testing.T) string {
	root := t.TempDir()
	write(t, root, map[string]string{
		"kplan.yaml":           base,
		"kcl.mod":              "[package]\nname = \"platform\"\n",
		"README.md":            "not published",
		"settings.k":           "settings = 'base'\n",
		"defaults.k":           "defaults = 1\n",
		"common/lib.k":         "lib = 1\n",
		"common/data.yaml":     "a: 1\n",
		"apps/hello/main.k":    "test instance",
		".github/x.yml":        "hidden",
		"held/DO_NOT_PUBLISH":  "not yet",
		"held/x.k":             "held = 1\n",
		"docs/settings.md":     "documentation",
		"prod/kplan.yaml":      "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.1.0\n",
		"prod/settings.k":      "settings = 'prod'\n",
		"prod/common/lib.k":    "lib = 2\n",
		"lab/kplan.yaml":       oldEngine,
		"lab/settings.k":       "settings = 'lab'\n",
		"test/kplan.yaml":      "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.2.0\nname: staging\n",
		"eu/kplan.yaml":        "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\n",
		"eu/zurich/kplan.yaml": "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 1.0.0\n",
	})
	return root
}

func TestFind(t *testing.T) {
	root := repo(t)
	p, err := Find(filepath.Join(root, "eu", "zurich"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{root, filepath.Join(root, "eu"), filepath.Join(root, "eu", "zurich")}
	if !slices.Equal(p.Layers, want) || p.Name != "zurich" || p.Version != "1.0.0" || !p.Layered() {
		t.Errorf("Find = %+v", p)
	}
	if p, err := Find(filepath.Join(root, "test")); err != nil || p.Name != "staging" {
		t.Errorf("name from kplan.yaml: %+v, %v", p, err)
	}
	if _, err := Find(filepath.Join(root, "eu")); err == nil || !strings.Contains(err.Error(), "a base of platforms") {
		t.Errorf("a base is no platform: %v", err)
	}
	if !IsLeaf(filepath.Join(root, "lab")) || IsLeaf(root) || IsLeaf(filepath.Join(root, "common")) {
		t.Error("IsLeaf")
	}
}

func TestFindRefuses(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"a platform above a platform": {
			"kplan.yaml":     "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.1.0\n",
			"lab/kplan.yaml": oldEngine,
		},
		"name in a base": {
			"kplan.yaml":     "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nname: all\n",
			"lab/kplan.yaml": oldEngine,
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, files)
			if _, err := Find(filepath.Join(root, "lab")); err == nil {
				t.Error("no error")
			}
		})
	}
	// The bases end at a directory without a platform manifest.
	root := t.TempDir()
	write(t, root, map[string]string{
		"kplan.yaml":           base,
		"other/lab/kplan.yaml": oldEngine,
	})
	if p, err := Find(filepath.Join(root, "other", "lab")); err != nil || p.Layered() {
		t.Errorf("bases across a gap: %+v, %v", p, err)
	}
}

// merged returns the merged kplan.yaml of the platform in dir, decoded.
func merged(t *testing.T, dir string) map[string]any {
	t.Helper()
	p, err := Find(dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := p.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "# Built by kplan platform build from: ") {
		t.Errorf("no provenance: %s", data)
	}
	return m
}

func engineOf(m map[string]any) any {
	tc := m["spec"].(map[string]any)["toolchains"].([]any)
	return tc[0].(map[string]any)["engine"].(map[string]any)["version"]
}

func TestManifest(t *testing.T) {
	root := repo(t)
	prod := merged(t, filepath.Join(root, "prod"))
	if prod["version"] != "0.1.0" || prod["name"] != "prod" || prod["kind"] != "KPlanPlatform" || engineOf(prod) != "0.2.0" {
		t.Errorf("prod inherits the toolchains: %v", prod)
	}
	lab := merged(t, filepath.Join(root, "lab"))
	if engineOf(lab) != "0.1.0" || len(lab["spec"].(map[string]any)["toolchains"].([]any)) != 1 {
		t.Errorf("lab replaces the toolchains as a whole: %v", lab)
	}
	if staging := merged(t, filepath.Join(root, "test")); staging["name"] != "staging" {
		t.Errorf("name: %v", staging)
	}
}

func TestManifestRefuses(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"kplan.yaml":     strings.Replace(base, "v1alpha2", "v1alpha1", 1),
		"lab/kplan.yaml": oldEngine,
	})
	p, err := Find(filepath.Join(root, "lab"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Manifest(); err == nil || !strings.Contains(err.Error(), "apiVersion") {
		t.Errorf("different apiVersions: %v", err)
	}
}

func TestBuild(t *testing.T) {
	root := repo(t)
	p, err := Find(filepath.Join(root, "prod"))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	if err := p.Build(out); err != nil {
		t.Fatal(err)
	}
	want := []string{"common/data.yaml", "common/lib.k", "defaults.k", "kcl.mod", "kcl.mod.lock", "kplan.yaml", "settings.k"}
	if got := tree(t, out); !slices.Equal(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
	for f, want := range map[string]string{"settings.k": "settings = 'prod'\n", "common/lib.k": "lib = 2\n", "defaults.k": "defaults = 1\n"} {
		if data, _ := os.ReadFile(filepath.Join(out, f)); string(data) != want {
			t.Errorf("%s = %q, want %q", f, data, want)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(out, "kcl.mod")); !strings.Contains(string(data), `name = "platform"`) || !strings.Contains(string(data), `version = "0.1.0"`) {
		t.Errorf("kcl.mod = %s", data)
	}
	if err := p.Build(out); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("a second build into the same directory: %v", err)
	}
	if err := p.Build(filepath.Join(root, "prod", "out")); err == nil {
		t.Error("a build into a layer")
	}
	if err := p.Build(root); err == nil {
		t.Error("a build into the topmost layer")
	}
	inBuild := filepath.Join(root, "build", "prod")
	if err := p.Build(inBuild); err != nil {
		t.Errorf("a build into build/ of a layer: %v", err)
	}
	if got := tree(t, inBuild); !slices.Equal(got, want) {
		t.Errorf("files in build/ = %v, want %v", got, want)
	}
}

func TestBuildRefuses(t *testing.T) {
	root := repo(t)
	write(t, root, map[string]string{
		"Lab/kplan.yaml":       oldEngine,
		"nested/kplan.yaml":    oldEngine,
		"nested/x/kplan.yaml":  oldEngine,
		"broken/kplan.yaml":    "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.1.0\nspec:\n  toolchains: []\n",
		"named/kplan.yaml":     "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.1.0\nname: Bad_\n",
		"lowercase/kplan.yaml": "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.1.0\nname: Upper\n",
	})
	for dir, msg := range map[string]string{
		"Lab":       "directory's name",
		"named":     "name in its kplan.yaml",
		"lowercase": "no valid path component",
		"broken":    "toolchains missing",
	} {
		p, err := Find(filepath.Join(root, dir))
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Build(filepath.Join(t.TempDir(), "out")); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: %v, want %q", dir, err, msg)
		}
	}
	if _, err := Find(filepath.Join(root, "nested", "x")); err == nil {
		t.Error("a platform below a platform")
	}
}

func TestValidName(t *testing.T) {
	for name, want := range map[string]bool{"prod": true, "eu-zurich": true, "a.b_c": true, "Lab": false, "-a": false, "a--b": false, "": false, "a/b": false} {
		if ValidName(name) != want {
			t.Errorf("ValidName(%q) = %v", name, !want)
		}
	}
}

func TestIncludes(t *testing.T) {
	root := repo(t)
	find := func(dir string) *Platform {
		p, err := Find(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	prod, zurich := find("prod"), find("eu/zurich")
	for file, want := range map[string][2]bool{ // prod, zurich
		"kplan.yaml":        {true, true}, // the topmost base
		"settings.k":        {true, true}, // shared settings
		"common/lib.k":      {true, true}, // shared code
		"common/gone.k":     {true, true}, // deleted: judged by its path
		"newdir/x.k":        {true, true}, // a new, or deleted, directory of shared code
		"README.md":         {false, false},
		"docs/settings.md":  {false, false},
		"apps/hello/main.k": {false, false},
		"held/x.k":          {false, false},
		"prod/settings.k":   {true, false},
		"prod/common/lib.k": {true, false},
		"lab/settings.k":    {false, false},
		"eu/kplan.yaml":     {false, true},
		"eu/shared.k":       {false, true},
		"eu/zurich/x.k":     {false, true},
		"elsewhere/../up.k": {true, true},
		"../outside.k":      {false, false},
	} {
		for i, p := range []*Platform{prod, zurich} {
			got, err := p.Includes(filepath.Join(root, filepath.FromSlash(file)))
			if err != nil {
				t.Fatal(err)
			}
			if got != want[i] {
				t.Errorf("%s includes %s = %v", p.Name, file, got)
			}
		}
	}
}
