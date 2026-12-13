package kplan

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/lock"
)

// toolchainPlatform is a platform with two toolchains, each with its engine and schema
// inside the platform: the first (engine 0.2.0) renders schema 0.2.0 – 0.2.3, with settings in
// settings/new and the shared module shared/; the second (engine 0.1.9) 0.1.0 – 0.1.5.
// extra is appended to the list of toolchains.
func toolchainPlatform(settingsNew, extra string) map[string]string {
	engine := func(version, schema string) string {
		return header + "kind: KPlanEngine\nversion: " + version + "\nspec:\n  schema:\n    version: " + schema + "\n"
	}
	schema := func(version, packages, settings string) string {
		return header + "kind: KPlanSchema\nversion: " + version + "\nspec:\n  compatible:\n    packages: " + packages + "\n    settings: " + settings + "\n"
	}
	return map[string]string{
		"kplan.yaml": "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.3.0\nspec:\n  toolchains:\n" +
			"    - engine: { type: path, url: engines/new }\n      schema: { type: path, url: schemas/new, version: " + settingsNew + " }\n" +
			"      path: settings/new\n      dependencies:\n        shared: { url: shared }\n" +
			"    - engine: { type: path, url: engines/old }\n      schema: { type: path, url: schemas/old, version: 0.1.4 }\n      path: settings/old\n" +
			extra,
		"engines/new/kplan.yaml":   engine("0.2.0", "0.2.3"),
		"schemas/new/kplan.yaml":   schema("0.2.3", "0.2.0", "0.2.0"),
		"schemas/new/schema.k":     "s = 2\n",
		"engines/old/kplan.yaml":   engine("0.1.9", "0.1.5"),
		"engines/older/kplan.yaml": engine("0.1.8", "0.1.5"),
		"schemas/old/kplan.yaml":   schema("0.1.5", "0.1.0", "0.1.0"),
		"schemas/old/schema.k":     "s = 1\n",
		"settings/new/prod.k":      "settings = {}\n",
		"settings/old/prod.k":      "settings = {}\n",
		"shared/common.k":          "domain = \"example.com\"\n",
	}
}

// setupToolchains is an application of a package written for schema pkgSchema on a
// platform with toolchains (toolchainPlatform).
func setupToolchains(t *testing.T, pkgSchema string, platform map[string]string) string {
	t.Helper()
	setup(t, "0.0.15") // skips without git, isolates git from the user's configuration
	pkgURL, _ := gitModule(t, "0.0.86", map[string]string{
		"kplan.yaml": header + "kind: KPlanPackage\nname: shop\nversion: 0.0.86\nspec:\n  schema:\n    version: " + pkgSchema + "\n",
	})
	platformURL, _ := gitModule(t, "0.3.0", platform)
	dir := t.TempDir()
	spec := filepath.Join(dir, "kplan.yaml")
	app := header + "kind: KPlan\nspec:\n  package:\n    type: git\n    url: " + pkgURL + "\n    version: 0.0.86\n  platform:\n    type: git\n    url: " + platformURL + "\n    version: 0.3.0\n"
	if err := os.WriteFile(spec, []byte(app), 0o644); err != nil {
		t.Fatal(err)
	}
	return spec
}

func resolveToolchains(t *testing.T, spec string) (string, error) {
	t.Helper()
	var stderr bytes.Buffer
	err := Resolve(context.Background(), ResolveOptions{Spec: spec, Lock: filepath.Join(filepath.Dir(spec), "kplan.lock.yaml"), Log: diag.New(&bytes.Buffer{}, false, false), Stderr: &stderr})
	return stderr.String(), err
}

func TestResolveChoosesToolchain(t *testing.T) {
	for _, tt := range []struct {
		pkgSchema string
		toolchain int
		schema    string
	}{
		{"0.2.3", 1, "platform/schemas/new"},
		{"0.2.0", 1, "platform/schemas/new"},
		{"0.1.5", 2, "platform/schemas/old"},
		{"0.1.0", 2, "platform/schemas/old"},
	} {
		t.Run(tt.pkgSchema, func(t *testing.T) {
			spec := setupToolchains(t, tt.pkgSchema, toolchainPlatform("0.2.0", ""))
			if stderr, err := resolveToolchains(t, spec); err != nil || strings.Contains(stderr, "warning") {
				t.Fatalf("error = %v, stderr %q", err, stderr)
			}
			l, err := lock.Load(filepath.Join(filepath.Dir(spec), "kplan.lock.yaml"), diag.New(&bytes.Buffer{}, false, false))
			if err != nil {
				t.Fatal(err)
			}
			if p, _ := l.Get("platform"); p.Toolchain != tt.toolchain {
				t.Errorf("toolchain = %d, want %d", p.Toolchain, tt.toolchain)
			}
			if s, _ := l.Get("schema"); s.Source.URL != tt.schema {
				t.Errorf("schema = %s, want %s", s.Source.URL, tt.schema)
			}
			data, _ := os.ReadFile(filepath.Join(filepath.Dir(spec), "kplan.lock.yaml"))
			if want := "    toolchain: " + string(rune('0'+tt.toolchain)) + "\n"; !strings.Contains(string(data), want) {
				t.Errorf("lock file lacks %q:\n%s", want, data)
			}
		})
	}
	assertNoWorkspaceLeft(t)
}

func TestResolveToolchainErrors(t *testing.T) {
	for _, tt := range []struct {
		name, pkgSchema, settingsNew, extra, want string
	}{
		{"package too new", "0.2.4", "0.2.0", "",
			"the package needs schema 0.2.4; platform 0.3.0 renders at most 0.2.3, with toolchain 1 (engine 0.2.0): upgrade the platform"},
		{"package between", "0.1.7", "0.2.0", "",
			"the package needs schema 0.1.7; platform 0.3.0 renders 0.2.0 – 0.2.3 with toolchain 1 (engine 0.2.0), 0.1.0 – 0.1.5 with toolchain 2 (engine 0.1.9): upgrade the package"},
		{"settings too old", "0.2.1", "0.1.9", "",
			"platform/kplan.yaml: toolchain 1 (engine 0.2.0): the settings are written for schema 0.1.9; the engine renders schema 0.2.3, with settings written for 0.2.0 – 0.2.3"},
		{"settings too new", "0.2.1", "0.2.4", "",
			"the settings are written for schema 0.2.4"},
		{"no path", "0.2.1", "0.2.0", "    - engine: { type: path, url: engines/old }\n      schema: { type: path, url: schemas/old, version: 0.1.4 }\n",
			"platform/kplan.yaml: toolchain 3: path missing"},
		{"oci dependency", "0.2.1", "0.2.0", "    - engine: { type: path, url: engines/old }\n      schema: { type: path, url: schemas/old, version: 0.1.4 }\n      path: settings/old\n      dependencies:\n        shared: { type: oci, url: example.com/shared, version: 1 }\n",
			"toolchain 3: dependency 'shared': only modules inside the platform (type path) are allowed, not oci"},
		{"dependency outside", "0.2.1", "0.2.0", "    - engine: { type: path, url: engines/old }\n      schema: { type: path, url: schemas/old, version: 0.1.4 }\n      path: settings/old\n      dependencies:\n        shared: { url: ../shared }\n",
			"toolchain 3: dependency 'shared' \"../shared\" must be a directory inside the platform"},
		{"missing directory", "0.1.2", "0.2.0", "    - engine: { type: path, url: engines/old }\n      schema: { type: path, url: schemas/old, version: 0.1.4 }\n      path: settings/gone\n",
			""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			spec := setupToolchains(t, tt.pkgSchema, toolchainPlatform(tt.settingsNew, tt.extra))
			_, err := resolveToolchains(t, spec)
			if tt.want == "" { // the toolchain with the missing directory is not chosen
				if err != nil {
					t.Errorf("error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v\nwant    %s", err, tt.want)
			}
		})
	}
	assertNoWorkspaceLeft(t)
}

func TestResolveWarnsAboutUnusedToolchain(t *testing.T) {
	older := "    - engine: { type: path, url: engines/older }\n      schema: { type: path, url: schemas/old, version: 0.1.4 }\n      path: settings/old\n"
	spec := setupToolchains(t, "0.1.2", toolchainPlatform("0.2.0", older))
	stderr, err := resolveToolchains(t, spec)
	if err != nil {
		t.Fatal(err)
	}
	if want := "warning: platform: toolchain 3 (engine 0.1.8) is never chosen: toolchain 2 (engine 0.1.9) renders its schema versions (0.1.0 – 0.1.5) with a newer engine\n"; !strings.HasPrefix(stderr, want) {
		t.Errorf("stderr = %q\nwant     %q", stderr, want)
	}
	l, _ := lock.Load(filepath.Join(filepath.Dir(spec), "kplan.lock.yaml"), diag.New(&bytes.Buffer{}, false, false))
	if p, _ := l.Get("platform"); p.Toolchain != 2 {
		t.Errorf("toolchain = %d, want 2", p.Toolchain)
	}
}

func TestRenderToolchain(t *testing.T) {
	spec := setupToolchains(t, "0.2.1", toolchainPlatform("0.2.0", ""))
	fakeKCL(t)
	top := filepath.Dir(spec)
	os.MkdirAll(filepath.Join(top, "apps", "web"), 0o755)
	if _, err := resolveToolchains(t, spec); err != nil {
		t.Fatal(err)
	}
	if _, _, err := render(t, top, filepath.Base(spec), "kplan.lock.yaml"); err != nil {
		t.Fatal(err)
	}
	ws := workspaceOf(t, top)
	app, _ := os.ReadFile(filepath.Join(top, "kcl.mod"))
	if !strings.Contains(string(app), "/platform/settings/new\" }\n") {
		t.Errorf("app kcl.mod does not name the toolchain's settings:\n%s", app)
	}
	for file, want := range map[string]string{
		"platform/settings/new/kcl.mod":    "name = \"platform\"\nedition = \"v",
		"platform/settings/new/kcl.mod#":   "version = \"0.3.0\"\n\n[dependencies]\nschema = { path = \"../../../schema\" }\nshared = { path = \"../../shared\" }\n",
		"platform/shared/kcl.mod":          "name = \"shared\"\n",
		"platform/shared/kcl.mod#":         "[dependencies]\nschema = { path = \"../../schema\" }\n",
		"platform/settings/new/handlers.k": "customResources",
	} {
		data, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(strings.TrimSuffix(file, "#"))))
		if err != nil || !strings.Contains(string(data), want) {
			t.Errorf("%s lacks %q (%v):\n%s", file, want, err, data)
		}
	}
	if _, err := os.Stat(filepath.Join(ws, "platform", "handlers.k")); err == nil {
		t.Error("handlers.k written into the platform's directory, not the toolchain's")
	}
}
