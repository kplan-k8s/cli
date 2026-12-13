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
	"github.com/kplan-k8s/cli/internal/spec"
)

// Module repositories with test instances in apps/: the spec takes the module
// under development from the checkout with a path source, everything else from
// its repositories.

const packageKclMod = "[package]\nname = \"shop\"\nversion = \"0.1.0\"\n"

// gitModules creates the schema, k8s and (unless platform is false) a platform
// module whose engine is a path source inside the packages, and returns their
// URLs and the engine's manifest.
func gitModules(t *testing.T, platform bool) (url map[string]string, engineManifest string) {
	t.Helper()
	setup(t, "0.0.15") // skips without git, isolates git from the user's configuration
	url = map[string]string{}
	url["schema"], _ = gitModule(t, "0.0.15", map[string]string{"schema.k": "s = 1\n"})
	url["k8s"], _ = gitModule(t, "1.30", map[string]string{"k8s.k": "k = 1\n"})
	engineManifest = header + "kind: KPlanEngine\nversion: 0.0.30\nspec:\n  schema:\n    version: 0.0.15\n  dependencies:\n    k8s:\n      type: git\n      url: " + url["k8s"] + "\n      version: 1.30\n"
	if platform {
		url["platform"], _ = gitModule(t, "0.0.9", map[string]string{"kplan.yaml": platformManifest(url)})
	}
	return url, engineManifest
}

func platformManifest(url map[string]string) string {
	return header + "kind: KPlanPlatform\nversion: 0.0.9\nspec:\n  schema:\n    version: 0.0.15\n    type: git\n    url: " + url["schema"] + "\n  engine:\n    type: path\n    url: ../packages/engine\n"
}

// checkoutOf creates a git checkout (marked by .git) with the given files.
func checkoutOf(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, ".git"), 0o755)
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// packageCheckout is a package repository with an engine inside and test
// instances in apps/, whose spec takes the package from the checkout.
func packageCheckout(t *testing.T, url map[string]string, engineManifest string) string {
	return checkoutOf(t, map[string]string{
		"kcl.mod":           packageKclMod,
		"kplan.yaml":        header + "kind: KPlanPackage\nname: shop\nversion: 0.1.0\nspec:\n  schema:\n    version: 0.0.15\n",
		"shop.k":            "x = 1\n",
		"engine/kplan.yaml": engineManifest,
		"apps/kplan.yaml":   header + "kind: KPlan\nspec:\n  package: { type: path, url: .. }\n  platform: { type: git, url: " + url["platform"] + ", version: 0.0.9 }\n",
		"apps/web/main.k":   "",
	})
}

func resolveIn(t *testing.T, specFile string, prepare *PrepareOptions) *lock.Lock {
	t.Helper()
	lockPath := filepath.Join(filepath.Dir(specFile), "kplan.lock.yaml")
	if err := Resolve(context.Background(), ResolveOptions{Spec: specFile, Lock: lockPath, Log: diag.New(&bytes.Buffer{}, false, false), Stderr: &bytes.Buffer{}, Prepare: prepare}); err != nil {
		t.Fatal(err)
	}
	l, err := lock.Load(lockPath, diag.New(&bytes.Buffer{}, false, false))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestPackageRepositoryWithTestInstances(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("KPLAN_CACHEDIR", cache)
	url, engineManifest := gitModules(t, true)
	fakeKCL(t)
	top := packageCheckout(t, url, engineManifest)
	l := resolveIn(t, filepath.Join(top, "apps", "kplan.yaml"), nil)

	// The package as written, the engine relative to the workspace; no digests.
	if e, _ := l.Get(spec.ModulePackages); e.Source.Type != spec.Path || e.Source.URL != ".." || e.Digest != "" {
		t.Errorf("packages entry = %+v", e)
	}
	if e, _ := l.Get(spec.ModuleEngine); e.Source.URL != "packages/engine" || e.Digest != "" {
		t.Errorf("engine entry = %+v", e)
	}
	lockData, _ := os.ReadFile(filepath.Join(top, "apps", "kplan.lock.yaml"))
	if strings.Contains(string(lockData), "digest: \"\"") || strings.Contains(string(lockData), "version: \"\"") {
		t.Errorf("empty fields written:\n%s", lockData)
	}

	stdout, _, err := render(t, top, "kplan.yaml", "kplan.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"target apps/web\n", "name = \"kplan\"", "name = \"engine\"", "x = 1\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// The application's kcl.mod is next to the spec; the package's own is kept.
	if data, _ := os.ReadFile(filepath.Join(top, "kcl.mod")); string(data) != packageKclMod {
		t.Errorf("package's kcl.mod changed:\n%s", data)
	}
	// The workspace was temporary; the cache holds only the downloaded modules.
	assertNoWorkspaceLeft(t)
	assertCache(t, cache, l.Hash, "k8s platform schema")

	// A change in the checkout is rendered without resolving again, also through
	// the engine inside the package (whose kcl.mod has its manifest's version).
	os.WriteFile(filepath.Join(top, "shop.k"), []byte("x = 2\n"), 0o644)
	os.WriteFile(filepath.Join(top, "engine", "kplan.yaml"), []byte(strings.Replace(engineManifest, "version: 0.0.30", "version: 0.0.31", 1)), 0o644)
	stdout, _, err = render(t, top, "kplan.yaml", "kplan.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "x = 2\n") || !strings.Contains(stdout, "version = \"0.0.31\"") {
		t.Errorf("change not rendered:\n%s", stdout)
	}

	// Another checkout with the same lock (as a GitOps tool makes for every
	// render) shares the cache and leaves nothing behind.
	other := packageCheckout(t, url, engineManifest)
	resolveIn(t, filepath.Join(other, "apps", "kplan.yaml"), nil)
	if _, _, err := render(t, other, "kplan.yaml", "kplan.lock.yaml"); err != nil {
		t.Fatal(err)
	}
	assertNoWorkspaceLeft(t)
	assertCache(t, cache, l.Hash, "k8s platform schema")
}

// assertCache checks that the cache holds one workspace, named key, with the
// given modules (besides hidden files such as the marker of its last use).
func assertCache(t *testing.T, cache, key, modules string) {
	t.Helper()
	entries, _ := os.ReadDir(cache)
	if len(entries) != 1 || entries[0].Name() != key {
		t.Errorf("cache entries = %v, want only %s", entries, key)
		return
	}
	var names []string
	dirs, _ := os.ReadDir(filepath.Join(cache, key))
	for _, d := range dirs {
		if !strings.HasPrefix(d.Name(), ".") {
			names = append(names, d.Name())
		}
	}
	if strings.Join(names, " ") != modules {
		t.Errorf("cached modules = %v, want %s", names, modules)
	}
}

// Two applications on the same modules, with different packages, share one cached
// workspace; each package has its root in it (packages/<category>/<name>/<digest>), the
// package's files in <root>/<name>/.
func TestPackagesShareWorkspace(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("KPLAN_CACHEDIR", cache)
	url, engineManifest := gitModules(t, true)
	fakeKCL(t)
	pkg := func(name string) string {
		u, _ := gitModule(t, "0.1.0", map[string]string{
			"kplan.yaml":        header + "kind: KPlanPackage\nname: " + name + "\nversion: 0.1.0\nspec:\n  schema:\n    version: 0.0.15\n",
			name + ".k":         "x = 1\n",
			"config.k":          "schema Config:\n    a: int = 1\n",
			"engine/kplan.yaml": engineManifest,
		})
		return u
	}
	top := checkoutOf(t, map[string]string{
		"kplan.yaml":      header + "kind: KPlan\nspec:\n  platform: { type: git, url: " + url["platform"] + ", version: 0.0.9 }\n",
		"shop/kplan.yaml": header + "kind: KPlan\nspec:\n  package: { type: git, url: " + pkg("shop") + ", version: 0.1.0 }\n",
		"shop/main.k":     "",
		"cart/kplan.yaml": header + "kind: KPlan\nspec:\n  package: { type: git, url: " + pkg("cart") + ", version: 0.1.0 }\n",
		"cart/main.k":     "",
	})
	var hashes []string
	for _, app := range []string{"shop", "cart"} {
		l := resolveIn(t, filepath.Join(top, app, "kplan.yaml"), nil)
		hashes = append(hashes, l.Hash)
		var out, errOut bytes.Buffer
		if err := Render(context.Background(), RenderOptions{Top: top, App: app, Spec: "kplan.yaml", Lock: "kplan.lock.yaml",
			Log: diag.New(&errOut, false, false), Stderr: &errOut, Stdout: &out, Version: "v0.0.0-test"}); err != nil {
			t.Fatalf("%s: %v\n%s", app, err, errOut.String())
		}
		e, _ := l.Get(spec.ModulePackages)
		root := packageRootDir(filepath.Join(cache, l.Hash), e)
		for _, f := range []string{"kcl.mod", app + "/" + app + ".k", app + "/config.k"} {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(f))); err != nil {
				t.Errorf("%s: %v", app, err)
			}
		}
		if ws := workspaceOf(t, filepath.Join(top, app)); ws != filepath.Join(cache, l.Hash) {
			t.Errorf("%s: workspace %s", app, ws)
		}
	}
	if hashes[0] != hashes[1] {
		t.Errorf("workspaces %v, want one", hashes)
	}
	entries, _ := os.ReadDir(cache)
	if len(entries) != 1 {
		t.Errorf("cache entries = %v, want one workspace", entries)
	}
	assertNoWorkspaceLeft(t)
}

// resolve with prepare installs the shared cache from the modules it downloaded;
// a second one finds it installed. The package is a path source: resolve writes
// nothing into it, nor a crs module (run generates both in its workspace).
func TestPackageRepositoryResolvePrepares(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("KPLAN_CACHEDIR", cache)
	url, engineManifest := gitModules(t, true)
	top := packageCheckout(t, url, engineManifest)
	specFile := filepath.Join(top, "apps", "kplan.yaml")
	prepare := &PrepareOptions{Log: diag.New(&bytes.Buffer{}, false, false), Stderr: &bytes.Buffer{}, Version: "v0.0.0-test"}
	l := resolveIn(t, specFile, prepare)
	assertCache(t, cache, l.Hash, "k8s platform schema")
	resolveIn(t, specFile, prepare)
	assertCache(t, cache, l.Hash, "k8s platform schema")
	assertNoWorkspaceLeft(t)
	if _, err := os.Stat(filepath.Join(top, "apps", "crs")); !os.IsNotExist(err) {
		t.Errorf("crs written: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(top, "kcl.mod")); string(data) != packageKclMod {
		t.Errorf("package's kcl.mod changed:\n%s", data)
	}
	// A package without kcl.mod gets none.
	os.Remove(filepath.Join(top, "kcl.mod"))
	resolveIn(t, specFile, prepare)
	if _, err := os.Stat(filepath.Join(top, "kcl.mod")); !os.IsNotExist(err) {
		t.Errorf("package kcl.mod written: %v", err)
	}
}

// A platform repository with a handler of its own (a path source inside the
// platform) and one from git: prepare points crs at the checkout and the cache.
func TestPlatformRepositoryWithTestInstances(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("KPLAN_CACHEDIR", cache)
	url, engineManifest := gitModules(t, false)
	fakeKCL(t)
	engineManifest = strings.Replace(engineManifest, "  dependencies:", "  handlerAPIs: [1]\n  dependencies:", 1)
	url["packages"], _ = gitModule(t, "0.0.86", map[string]string{
		"kplan.yaml":        header + "kind: KPlanPackage\nname: shop\nversion: 0.0.86\nspec:\n  schema:\n    version: 0.0.15\n",
		"engine/kplan.yaml": engineManifest,
	})
	handler := func(schemas string) map[string]string {
		return map[string]string{
			"kplan.yaml": header + "kind: KPlanHandler\nversion: 0.1.0\nspec:\n" + handlerSpec("0.0.15", 1, schemas),
			"handler.k":  "handler = lambda -> {str:} { {} }\n",
		}
	}
	url["backup"], _ = gitModule(t, "0.1.0", handler("Schedule"))
	files := map[string]string{
		"kcl.mod":         "[package]\nname = \"platform\"\nversion = \"0.0.9\"\n\n[dependencies]\nmonitoring = { path = \"handlers/monitoring\" }\n",
		"kplan.yaml":      platformManifest(url) + "  handlers:\n    monitoring: { type: path, url: handlers/monitoring }\n    backup: { type: git, url: " + url["backup"] + ", version: 0.1.0 }\n",
		"prod.k":          "settings = {}\n",
		"apps/kplan.yaml": header + "kind: KPlan\nspec:\n  package: { type: git, url: " + url["packages"] + ", version: 0.0.86 }\n  platform: { type: path, url: .. }\n",
		"apps/web/main.k": "",
	}
	for name, content := range handler("ServiceMonitor") {
		files["handlers/monitoring/"+name] = content
	}
	top := checkoutOf(t, files)
	var stderr bytes.Buffer
	prepare := &PrepareOptions{CRS: filepath.Join(top, "apps", "crs"), Platform: top, Log: diag.New(&bytes.Buffer{}, false, false), Stderr: &stderr, Version: "v0.0.0-test"}
	l := resolveIn(t, filepath.Join(top, "apps", "kplan.yaml"), prepare)
	if e, _ := l.Get(spec.ModulePlatform); e.Source.Type != spec.Path || e.Source.URL != ".." || e.Digest != "" {
		t.Errorf("platform entry = %+v", e)
	}
	if e, _ := l.Get("monitoring"); e.Source.URL != "platform/handlers/monitoring" || e.Role != lock.RoleHandler {
		t.Errorf("monitoring entry = %+v", e)
	}
	assertCache(t, cache, l.Hash, "backup k8s packages schema")

	// crs refers to the handler in the checkout and to the one in the cache.
	crsMod, _ := os.ReadFile(filepath.Join(top, "apps", "crs", "kcl.mod"))
	backup, _ := filepath.Rel(filepath.Join(top, "apps", "crs"), filepath.Join(cache, l.Hash, "backup"))
	for _, want := range []string{`monitoring = { path = "../../handlers/monitoring" }`, `backup = { path = "` + backup + `" }`} {
		if !strings.Contains(string(crsMod), want) {
			t.Errorf("crs/kcl.mod lacks %s:\n%s", want, crsMod)
		}
	}
	if _, err := os.Stat(filepath.Join(top, "handlers.k")); err != nil {
		t.Errorf("handlers.k: %v", err)
	}
	// The platform's kcl.mod lacks backup: the hint points to the cache.
	fromPlatform, _ := filepath.Rel(top, filepath.Join(cache, l.Hash, "backup"))
	if !strings.Contains(stderr.String(), "add backup = { path = \""+fromPlatform+"\" }") {
		t.Errorf("stderr = %q", stderr.String())
	}

	stdout, _, err := render(t, top, "kplan.yaml", "kplan.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "import monitoring\nimport backup\n") {
		t.Errorf("crs.k not rendered with both handlers:\n%s", stdout)
	}
	assertNoWorkspaceLeft(t)
	assertCache(t, cache, l.Hash, "backup k8s packages schema")

	// prepare from the lock alone, e.g. after a clone, finds the cache.
	os.RemoveAll(filepath.Join(top, "apps", "crs"))
	p := *prepare
	p.Spec, p.Lock = filepath.Join(top, "apps", "kplan.yaml"), filepath.Join(top, "apps", "kplan.lock.yaml")
	if err := Prepare(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(top, "apps", "crs", "kcl.mod")); string(data) != string(crsMod) {
		t.Errorf("crs/kcl.mod after prepare:\n%s\nwant:\n%s", data, crsMod)
	}
}

func TestPathSourceErrors(t *testing.T) {
	url, engineManifest := gitModules(t, true)
	tests := []struct{ pkg, want string }{
		{"../..", "leaves the repository"},
		{"/etc", "must be relative to the spec's directory"},
		{"../missing", "not found"},
	}
	for _, tt := range tests {
		top := packageCheckout(t, url, engineManifest)
		specFile := filepath.Join(top, "apps", "kplan.yaml")
		data, _ := os.ReadFile(specFile)
		os.WriteFile(specFile, []byte(strings.Replace(string(data), "url: ..", "url: "+tt.pkg, 1)), 0o644)
		err := Resolve(context.Background(), ResolveOptions{Spec: specFile, Lock: filepath.Join(top, "apps", "kplan.lock.yaml"), Log: diag.New(&bytes.Buffer{}, false, false)})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("package %q: error = %v, want %q", tt.pkg, err, tt.want)
		}
	}

	// A path source of a module must point into a module fetched before it.
	url["platform"], _ = gitModule(t, "0.0.9", map[string]string{"kplan.yaml": strings.Replace(platformManifest(url), "../packages/engine", "../handlers/engine", 1)})
	top := packageCheckout(t, url, engineManifest)
	err := Resolve(context.Background(), ResolveOptions{Spec: filepath.Join(top, "apps", "kplan.yaml"), Lock: filepath.Join(top, "apps", "kplan.lock.yaml"), Log: diag.New(&bytes.Buffer{}, false, false)})
	if err == nil || !strings.Contains(err.Error(), `path source "../handlers/engine" must point into a module fetched before it`) {
		t.Errorf("error = %v", err)
	}
	assertNoWorkspaceLeft(t)
}

// With --debug, the workspace is the debug one, with every module downloaded.
func TestPackageRepositoryRenderDebug(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("KPLAN_CACHEDIR", cache)
	url, engineManifest := gitModules(t, true)
	fakeKCL(t)
	top := packageCheckout(t, url, engineManifest)
	resolveIn(t, filepath.Join(top, "apps", "kplan.yaml"), nil)
	var out, errOut bytes.Buffer
	err := Render(context.Background(), RenderOptions{Top: top, App: "apps/web", Spec: "kplan.yaml", Lock: "kplan.lock.yaml",
		Log: diag.New(&errOut, false, true), Stderr: &errOut, Stdout: &out, Version: "v0.0.0-test"})
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut.String())
	}
	if !strings.Contains(out.String(), "x = 1\n") {
		t.Errorf("stdout:\n%s", out.String())
	}
	if entries, _ := os.ReadDir(cache); len(entries) != 0 {
		t.Errorf("cache used with --debug: %v", entries)
	}
}
