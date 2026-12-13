package kplan

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/spec"
	"github.com/kplan-k8s/cli/internal/workspace"
)

// gitModule creates a git repository with the given files, tagged with version,
// and returns its file:// URL and commit.
func gitModule(t *testing.T, version string, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--quiet")
	git("add", ".")
	git("commit", "--quiet", "-m", "m")
	git("tag", version)
	return "file://" + filepath.ToSlash(dir), git("rev-parse", "HEAD")
}

const header = "apiVersion: kplan.io/v1alpha1\n"

// testHandler is a handler module for setupWith; its manifest is written as given.
type testHandler struct {
	name     string
	manifest string // spec of the KPlanHandler manifest, without header; "{k8s}" is the url of the k8s module
}

// setupOptions extend the application of setup.
type setupOptions struct {
	engineSpec string // added to the engine manifest's spec, e.g. "  handlerAPIs: [1]\n"
	handlers   []testHandler
}

// handlerSpec is the spec of a handler manifest with the given API and schemas.
func handlerSpec(schemaVersion string, api int, schemas string) string {
	return fmt.Sprintf("  schema:\n    version: %s\n  handlerAPI: %d\n  schemas: [%s]\n", schemaVersion, api, schemas)
}

// setup builds an application whose modules all come from local git
// repositories, except the engine: a path source inside the package repository,
// named by the platform's manifest.
func setup(t *testing.T, schemaVersion string) (spec string, commits map[string]string) {
	t.Helper()
	return setupWith(t, schemaVersion, setupOptions{})
}

// setupWith is setup with handlers on the platform (each a git repository).
func setupWith(t *testing.T, schemaVersion string, opts setupOptions) (spec string, commits map[string]string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	commits = map[string]string{}
	var url = map[string]string{}
	url["schema"], commits["schema"] = gitModule(t, "0.0.15", map[string]string{"schema.k": "s = 1\n"})
	url["k8s"], commits["k8s"] = gitModule(t, "1.30", map[string]string{"k8s.k": "k = 1\n"})
	engineManifest := header + "kind: KPlanEngine\nversion: 0.0.30\nspec:\n  schema:\n    version: 0.0.15\n" + opts.engineSpec + "  dependencies:\n    k8s:\n      type: git\n      url: " + url["k8s"] + "\n      version: 1.30\n"
	url["packages"], commits["packages"] = gitModule(t, "0.0.86", map[string]string{
		"kplan.yaml":        header + "kind: KPlanPackage\nname: shop\nversion: 0.0.86\nspec:\n  schema:\n    version: " + schemaVersion + "\n",
		"engine/kplan.yaml": engineManifest,
	})
	// The engine is a path source, relative to the platform's manifest: no digest.
	commits["engine"] = ""
	handlers := ""
	for _, h := range opts.handlers {
		url[h.name], commits[h.name] = gitModule(t, "0.1.0", map[string]string{
			"kplan.yaml": header + "kind: KPlanHandler\nversion: 0.1.0\nspec:\n" + strings.ReplaceAll(h.manifest, "{k8s}", url["k8s"]),
			"handler.k":  "handler = lambda -> {str:} { {} }\n",
		})
		handlers += "    " + h.name + ":\n      type: git\n      url: " + url[h.name] + "\n      version: 0.1.0\n"
	}
	if handlers != "" {
		handlers = "  handlers:\n" + handlers
	}
	url["platform"], commits["platform"] = gitModule(t, "0.0.9", map[string]string{
		"kplan.yaml": header + "kind: KPlanPlatform\nversion: 0.0.9\nspec:\n  schema:\n    version: 0.0.15\n    type: git\n    url: " + url["schema"] + "\n  engine:\n    type: path\n    url: ../packages/engine\n    version: 0.0.30\n" + handlers,
	})
	dir := t.TempDir()
	spec = filepath.Join(dir, "kplan.yaml")
	app := header + "kind: KPlan\nspec:\n  package:\n    type: git\n    url: " + url["packages"] + "\n    version: 0.0.86\n  platform:\n    type: git\n    url: " + url["platform"] + "\n    version: 0.0.9\n"
	if err := os.WriteFile(spec, []byte(app), 0o644); err != nil {
		t.Fatal(err)
	}
	return spec, commits
}

func TestResolve(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", "/tmp/kplan-cache")
	spec, commits := setup(t, "0.0.15")
	lockPath := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
	var stderr bytes.Buffer
	fmt.Fprintf(os.Stderr, "TestResolve: %q, %q\n", spec, lockPath)
	opts := ResolveOptions{Spec: spec, Lock: lockPath, Log: diag.New(&stderr, true, false), Stderr: &stderr}
	if err := Resolve(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	l, err := lock.Load(lockPath, diag.New(&bytes.Buffer{}, false, false))
	if err != nil {
		t.Fatal(err)
	}
	// -v lists the resolved modules; the engine, a path source, with its own version.
	for _, want := range []string{lockPath + ":\n", "\n  schema    0.0.15  git file://", "\n  engine    0.0.30  path packages/engine\n"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}
	var got []string
	for _, e := range l.Entries {
		got = append(got, e.Name+"="+e.Digest)
	}
	want := []string{
		"schema=" + commits["schema"], "packages=" + commits["packages"], "platform=" + commits["platform"],
		"engine=" + commits["engine"], "k8s=" + commits["k8s"],
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("lock entries:\n got %v\nwant %v", got, want)
	}
	// The engine's path is locked relative to the workspace.
	if engine, _ := l.Get("engine"); engine.Source.URL != "packages/engine" || engine.Digest != "" {
		t.Errorf("engine entry = %+v", engine)
	}
	if k, _ := l.Get("k8s"); k.Source.Version != "1.30" {
		t.Errorf("k8s version = %q, want 1.30 verbatim", k.Source.Version)
	}
	wantLog := "Loading KPlan '" + spec + "'\n        KPlanPackage '0.0.86'\n        KPlanPlatform '0.0.9'\n" +
		"        KPlanEngine '0.0.30'\n        KPlanSchema '0.0.15'\n        k8s '1.30'\nWriting lockfile '" + lockPath + "'\n"
	if !strings.HasPrefix(stderr.String(), wantLog) { // then the list of the modules, see above
		t.Errorf("verbose output:\n%s", stderr.String())
		t.Errorf("-\n")
		t.Errorf("want:\n%s", wantLog)
		t.Errorf("-\n")
	}
	assertNoWorkspaceLeft(t)
}

func TestResolveHandlers(t *testing.T) {
	spec, commits := setupWith(t, "0.0.15", setupOptions{
		engineSpec: "  handlerAPIs: [1]\n",
		handlers: []testHandler{
			// k8s is an engine dependency too: locked once
			{"monitoring", handlerSpec("0.0.15", 1, "ServiceMonitor") + "  dependencies:\n    k8s:\n      type: git\n      url: {k8s}\n      version: 1.30\n"},
			{"backup", handlerSpec("0.0.15", 1, "Schedule")},
		},
	})
	lockPath := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
	var log bytes.Buffer
	if err := Resolve(context.Background(), ResolveOptions{Spec: spec, Lock: lockPath, Log: diag.New(&log, true, false)}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"        KPlanHandler 'monitoring' 0.1.0 (API 1, schemas: ServiceMonitor)\n", "        KPlanHandler 'backup' 0.1.0 (API 1, schemas: Schedule)\n"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("verbose output lacks %q:\n%s", want, log.String())
		}
	}
	l, err := lock.Load(lockPath, diag.New(&bytes.Buffer{}, false, false))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range l.Entries {
		got = append(got, e.Name+"="+e.Digest)
	}
	want := []string{
		"schema=" + commits["schema"], "packages=" + commits["packages"], "platform=" + commits["platform"],
		"engine=" + commits["engine"], "k8s=" + commits["k8s"], "monitoring=" + commits["monitoring"], "backup=" + commits["backup"],
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("lock entries:\n got %v\nwant %v", got, want)
	}
	if got := strings.Join(l.Names(lock.RoleHandler), ","); got != "monitoring,backup" {
		t.Errorf("handlers = %s", got)
	}
	if got := strings.Join(l.Names(lock.RoleCore), ","); got != "schema,packages,platform,engine" {
		t.Errorf("core modules = %s", got)
	}
	assertNoWorkspaceLeft(t)
}

func TestResolveHandlerChecks(t *testing.T) {
	tests := []struct {
		name string
		opts setupOptions
		want string
	}{
		{"schema version", setupOptions{engineSpec: "  handlerAPIs: [1]\n", handlers: []testHandler{{"monitoring", handlerSpec("0.0.14", 1, "ServiceMonitor")}}},
			"platform/kplan.yaml: handler 'monitoring' requires schema 0.0.14; engine 0.0.30 renders 0.0.15"},
		{"handler API", setupOptions{engineSpec: "  handlerAPIs: [1]\n", handlers: []testHandler{{"monitoring", handlerSpec("0.0.15", 2, "ServiceMonitor")}}},
			"platform/kplan.yaml: handler 'monitoring' 0.1.0 is built for handler API 2; engine 0.0.30 supports 1"},
		{"engine without handlers", setupOptions{handlers: []testHandler{{"monitoring", handlerSpec("0.0.15", 1, "ServiceMonitor")}}},
			"platform/kplan.yaml: handler 'monitoring' 0.1.0 is built for handler API 1; engine 0.0.30 supports no handlers"},
		{"schema conflict", setupOptions{engineSpec: "  handlerAPIs: [1, 2]\n", handlers: []testHandler{
			{"monitoring", handlerSpec("0.0.15", 1, "ServiceMonitor, PodMonitor")},
			{"prom", handlerSpec("0.0.15", 2, "PodMonitor")},
		}}, "platform/kplan.yaml: schema 'PodMonitor' is provided by handlers 'monitoring' and 'prom'"},
		{"dependency version", setupOptions{engineSpec: "  handlerAPIs: [1]\n", handlers: []testHandler{
			{"monitoring", handlerSpec("0.0.15", 1, "ServiceMonitor") + "  dependencies:\n    k8s:\n      type: git\n      url: {k8s}\n      version: 1.29\n"},
		}}, "platform/kplan.yaml: dependency 'k8s': engine requires 1.30 (git file://"},
		{"dependency of two handlers", setupOptions{engineSpec: "  handlerAPIs: [1]\n", handlers: []testHandler{
			{"monitoring", handlerSpec("0.0.15", 1, "ServiceMonitor") + "  dependencies:\n    extra:\n      type: git\n      url: {k8s}\n      version: 1.30\n"},
			{"backup", handlerSpec("0.0.15", 1, "Schedule") + "  dependencies:\n    extra:\n      type: git\n      url: {k8s}\n      version: 1.29\n"},
		}}, "dependency 'extra': handler 'monitoring' requires 1.30 (git file://"},
		{"dependency named like a handler", setupOptions{engineSpec: "  handlerAPIs: [1]\n", handlers: []testHandler{
			{"monitoring", handlerSpec("0.0.15", 1, "ServiceMonitor") + "  dependencies:\n    backup:\n      version: 0.5.0\n"},
			{"backup", handlerSpec("0.0.15", 1, "Schedule")},
		}}, "platform/kplan.yaml: dependency 'backup' of handler 'monitoring' has the name of a handler"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, _ := setupWith(t, "0.0.15", tt.opts)
			lockPath := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
			err := Resolve(context.Background(), ResolveOptions{Spec: spec, Lock: lockPath, Log: diag.New(&bytes.Buffer{}, false, false)})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v\nwant    %s", err, tt.want)
			}
			if _, err := os.Stat(lockPath); err == nil {
				t.Error("lock written despite the error")
			}
		})
	}
	assertNoWorkspaceLeft(t)
}

func TestResolveSchemaMismatch(t *testing.T) {
	spec, _ := setup(t, "0.0.16")
	lockPath := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
	err := Resolve(context.Background(), ResolveOptions{Spec: spec, Lock: lockPath, Log: diag.New(&bytes.Buffer{}, false, false)})
	if err == nil || !strings.Contains(err.Error(), "the package needs schema 0.0.16; platform 0.0.9 renders at most 0.0.15, with engine 0.0.30: upgrade the platform") {
		t.Errorf("error = %v", err)
	}
	if _, err := os.Stat(lockPath); err == nil {
		t.Error("lock written despite the error")
	}
	assertNoWorkspaceLeft(t)
}

// assertNoWorkspaceLeft checks that no kplan-* directory remains in TMPDIR.
func assertNoWorkspaceLeft(t *testing.T) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), "kplan-*"))
	if len(left) > 0 {
		t.Errorf("workspace left behind: %v", left)
	}
}

// assertWorkspaceCached checks that a workspace remains in the cache.
func assertWorkspaceCached(t *testing.T) {
	t.Helper()
	if left, _ := os.ReadDir(workspace.Root()); len(left) == 0 {
		t.Errorf("workspace not cached in %s", workspace.Root())
	}
	// e.g. the debug workspace, for the leftover checks of the next tests
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), "kplan-*"))
	for _, dir := range left {
		os.RemoveAll(dir)
	}
}

func TestMain(m *testing.M) {
	// A private TMPDIR, so leftover checks only see this package's workspaces.
	dir, err := os.MkdirTemp("", "kplan-test-tmp")
	if err != nil {
		panic(err)
	}
	os.Setenv("TMPDIR", dir)
	// The default cache, for tests without KPLAN_CACHEDIR: not the user's.
	os.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	// Not the developer's checkouts (KPLAN_LOCAL, e.g. set in a shell profile).
	os.Unsetenv(LocalEnv)
	os.Unsetenv(LocalPackagesEnv)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestWarnCredentials(t *testing.T) {
	l := &lock.Lock{Entries: []lock.Entry{
		{Name: "packages", Source: spec.Source{Type: spec.Git, URL: "https://bot:s3cret@git.example.com/r"}},
		{Name: "platform", Source: spec.Source{Type: spec.Git, URL: "git@github.com:org/platform.git"}},
	}}
	var w bytes.Buffer
	warnCredentials(&w, l, "they are written to the lock file x")
	if got := w.String(); strings.Count(got, "warning:") != 1 || !strings.Contains(got, "module 'packages' (https://xxxxx@git.example.com/r)") || strings.Contains(got, "s3cret") {
		t.Errorf("warnings = %q", got)
	}
}

// The list of resolve -v: sources other than the specs name are marked, and yellow.
func TestWriteResolved(t *testing.T) {
	t.Setenv("KPLAN_SCHEMA_OCI", "harbor.example.com/mirror/schema")
	t.Setenv("KPLAN_KCL_OCI", "harbor.example.com/kcl/")
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "packages"), 0o755)
	os.WriteFile(filepath.Join(root, "packages", "kplan.yaml"), []byte(header+"kind: KPlanPackage\nversion: 0.4\n"), 0o644)
	l := &lock.Lock{Entries: []lock.Entry{
		{Name: "schema", Role: lock.RoleCore, Source: spec.Source{Type: spec.OCI, URL: "harbor.example.com/mirror/schema", Version: "0.1.4"}},
		{Name: "packages", Role: lock.RoleCore, Source: spec.Source{Type: spec.Path, URL: "../hello"}},
		{Name: "engine", Role: lock.RoleCore, Source: spec.Source{Type: spec.OCI, URL: "harbor.example.com/test/engine", Version: "0.1.11"}, Requested: "ghcr.io/kplan-k8s/engine"},
		{Name: "k8s", Role: lock.RoleDependency, Source: spec.Source{Type: spec.OCI, URL: "harbor.example.com/kcl/k8s", Version: "1.35"}},
		{Name: "monitoring", Role: lock.RoleHandler, Source: spec.Source{Type: spec.OCI, URL: "ghcr.io/acme/monitoring", Version: "0.2.0"}},
	}}
	var out bytes.Buffer
	writeResolved(&out, "kplan.lock.yaml", l, root, false)
	want := "kplan.lock.yaml:\n" +
		"  schema      0.1.4   oci harbor.example.com/mirror/schema (KPLAN_SCHEMA_OCI)\n" +
		"  packages    0.4     path ../hello\n" +
		"  engine      0.1.11  oci harbor.example.com/test/engine (CUSTOM_OCI, for ghcr.io/kplan-k8s/engine)\n" +
		"  k8s         1.35    oci harbor.example.com/kcl/k8s (KPLAN_KCL_OCI)\n" +
		"  monitoring  0.2.0   oci ghcr.io/acme/monitoring\n"
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
	out.Reset()
	writeResolved(&out, "kplan.lock.yaml", l, root, true)
	for _, want := range []string{
		"  \x1b[1mmonitoring\x1b[0m  \x1b[32m0.2.0\x1b[0m   oci ghcr.io/acme/monitoring\n",
		"\x1b[33moci harbor.example.com/test/engine (CUSTOM_OCI, for ghcr.io/kplan-k8s/engine)\x1b[0m\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("colored output lacks %q:\n%q", want, out.String())
		}
	}
}

// --show lists the modules without the progress messages of -v.
func TestResolveShow(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	spec, _ := setup(t, "0.0.15")
	lockPath := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
	var stderr bytes.Buffer
	opts := ResolveOptions{Spec: spec, Lock: lockPath, Log: diag.New(&stderr, false, false), Stderr: &stderr, Show: true}
	if err := Resolve(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if out := stderr.String(); !strings.HasPrefix(out, lockPath+":\n  schema ") || strings.Contains(out, "Loading") {
		t.Errorf("stderr:\n%s", out)
	}
}

// The result of resolve: the lock file and the package, named by its manifest; one from
// CUSTOM_OCI is marked.
func TestWriteResult(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, spec.ModulePackages), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := header + "kind: KPlanPackage\nname: shop\ncategory: retail\nversion: 1.2.0\nspec:\n  schema:\n    version: 0.0.15\n"
	if err := os.WriteFile(filepath.Join(root, spec.ModulePackages, spec.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &lock.Lock{Entries: []lock.Entry{{Name: spec.ModulePackages, Role: lock.RoleCore,
		Source: spec.Source{Type: spec.OCI, URL: "custom.example.com/retail/shop", Version: "1.2.0"}, Requested: "r.example.com/packages/retail/shop"}}}
	var out bytes.Buffer
	writeResult(&out, "apps/shop/kplan.lock.yaml", l, root, false)
	if out.String() != "apps/shop/kplan.lock.yaml: retail/shop 1.2.0 (CUSTOM_OCI)\n" {
		t.Errorf("result = %q", out.String())
	}
	out.Reset()
	l.Entries[0].Requested = ""
	writeResult(&out, "kplan.lock.yaml", l, root, true)
	if out.String() != "kplan.lock.yaml: \x1b[1mretail/shop\x1b[0m \x1b[32m1.2.0\x1b[0m\n" {
		t.Errorf("colored result = %q", out.String())
	}
}
