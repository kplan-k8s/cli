package kplan

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/spec"
)

// Platforms from layered directories (layers): a repository with a base and the platforms
// prod and lab below it.

const layeredBase = "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nspec:\n  toolchains:\n" +
	"    - engine: { type: oci, url: example.com/engine, version: 0.2.0 }\n      schema: { version: 0.1.18 }\n      path: .\n"

func layeredRepo(t *testing.T) string {
	t.Helper()
	return checkoutOf(t, map[string]string{
		"kplan.yaml":      layeredBase,
		"settings.k":      "settings = {}\n",
		"common/lib.k":    "lib = 1\n",
		"prod/kplan.yaml": "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.1.0\n",
		"prod/extra.k":    "extra = 1\n",
		"lab/kplan.yaml":  "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.3.0\nname: lab-eu\n",
		"apps/kplan.yaml": header + "kind: KPlan\nspec:\n  platform: { type: path, url: ../prod }\n",
	})
}

// A path source naming a platform with bases is merged into the workspace.
func TestCopyLayeredPlatform(t *testing.T) {
	repo := layeredRepo(t)
	m := newModules(t.TempDir(), filepath.Join(repo, "apps", "kplan.yaml"), repo, diag.New(io.Discard, false, false), io.Discard)
	if err := m.copyLocal(spec.ModulePlatform, spec.Source{Type: spec.Path, URL: "../prod"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(m.fetcher.Root, spec.ModulePlatform)
	for _, f := range []string{"settings.k", "extra.k", "common/lib.k", "kcl.mod"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(f))); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "lab")); err == nil {
		t.Error("another platform copied")
	}
	p, err := spec.LoadPlatform(filepath.Join(dir, spec.ManifestFile), diag.New(io.Discard, false, false))
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != "0.1.0" || len(p.Toolchains) != 1 || p.Toolchains[0].Engine.Version != "0.2.0" {
		t.Errorf("merged platform = %+v", p)
	}
	if e := m.entries[spec.ModulePlatform]; e.Source.URL != "../prod" {
		t.Errorf("entry = %+v", e)
	}

	// The bases must be in the repository, as any path source.
	m = newModules(t.TempDir(), filepath.Join(repo, "prod", "apps", "kplan.yaml"), filepath.Join(repo, "prod"), diag.New(io.Discard, false, false), io.Discard)
	if err := m.copyLocal(spec.ModulePlatform, spec.Source{Type: spec.Path, URL: ".."}); err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Errorf("a base outside the repository: %v", err)
	}
}

// A render of an application from a platform's directory depends on its bases' manifests.
func TestRequestKeyCoversBases(t *testing.T) {
	repo := layeredRepo(t)
	app := &spec.KPlan{Platform: spec.Source{Type: spec.Path, URL: "../prod"}}
	specDir := filepath.Join(repo, "apps")
	before := requestKey(app, specDir, nil, "", nil)
	if err := os.WriteFile(filepath.Join(repo, "kplan.yaml"), []byte(strings.Replace(layeredBase, "0.2.0", "0.2.1", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if requestKey(app, specDir, nil, "", nil) == before {
		t.Error("the key does not change with the base's kplan.yaml")
	}
}

// auto finds a platform by its name and its module's, and no base.
func TestLocateLayeredPlatforms(t *testing.T) {
	root := t.TempDir()
	files(t, root, map[string]string{
		"platforms/kplan.yaml":      layeredBase,
		"platforms/kcl.mod":         kclMod("platform", "0.0.0"),
		"platforms/prod/kplan.yaml": "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.1.0\n",
		"platforms/lab/kplan.yaml":  "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.3.0\nname: lab-eu\n",
	})
	l, err := locate(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.platforms["prod"]; len(got) != 1 || got[0] != filepath.Join(root, "platforms", "prod") {
		t.Errorf("prod = %v", got)
	}
	if got := l.platforms["lab-eu"]; len(got) != 1 || got[0] != filepath.Join(root, "platforms", "lab") {
		t.Errorf("lab-eu = %v", got)
	}
	if got := l.platforms["platform"]; len(got) != 0 {
		t.Errorf("the base found as a platform: %v", got)
	}
	c := &Checkouts{auto: root, located: l}
	if dir, err := c.platformDir("ghcr.io/example/platforms/lab-eu"); err != nil || dir != filepath.Join(root, "platforms", "lab") {
		t.Errorf("platformDir = %q, %v", dir, err)
	}
}

func TestPlatformList(t *testing.T) {
	repo := layeredRepo(t)
	var out bytes.Buffer
	if err := PlatformList(PlatformListOptions{Dir: repo, Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	if want := "lab-eu 0.3.0 lab\nprod 0.1.0 prod\n"; out.String() != want {
		t.Errorf("list = %q, want %q", out.String(), want)
	}
	t.Chdir(repo) // a relative directory
	out.Reset()
	if err := PlatformList(PlatformListOptions{Dir: ".", Stdout: &out}); err != nil || out.String() != "lab-eu 0.3.0 lab\nprod 0.1.0 prod\n" {
		t.Errorf("list . = %q, %v", out.String(), err)
	}
	files(t, repo, map[string]string{
		"eu/prod/kplan.yaml": "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.1.0\n",
		"eu/kplan.yaml":      "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\n",
		"Test/kplan.yaml":    "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.1.0\n",
	})
	err := PlatformList(PlatformListOptions{Dir: repo, Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "both platforms are named prod") || !strings.Contains(err.Error(), `"Test"`) {
		t.Errorf("duplicate and invalid names: %v", err)
	}
}

func TestPlatformBuild(t *testing.T) {
	repo := layeredRepo(t)
	out := filepath.Join(t.TempDir(), "lab")
	var stdout bytes.Buffer
	if err := PlatformBuild(PlatformBuildOptions{Dir: filepath.Join(repo, "lab"), Out: out, Stdout: &stdout}); err != nil {
		t.Fatal(err)
	}
	base := filepath.Base(repo)
	if want := "built platform lab-eu 0.3.0 into " + out + " (layers: " + base + ", " + base + "/lab)\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if data, _ := os.ReadFile(filepath.Join(out, "kcl.mod")); !strings.Contains(string(data), `version = "0.3.0"`) {
		t.Errorf("kcl.mod = %s", data)
	}
}

func TestPlatformAffected(t *testing.T) {
	repo := layeredRepo(t)
	t.Chdir(repo)
	for files, want := range map[string]string{
		"settings.k":              "lab-eu\nprod\n",
		"prod/extra.k\nREADME.md": "prod\n",
		"lab/kplan.yaml":          "lab-eu\n",
		"apps/kplan.yaml":         "",
	} {
		var out bytes.Buffer
		if err := PlatformAffected(PlatformAffectedOptions{Files: strings.Split(files, "\n"), Stdout: &out}); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Errorf("%q: %q, want %q", files, out.String(), want)
		}
	}
}
