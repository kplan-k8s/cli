package kplan

import (
	"bytes"
	"context"
	"io"
	// "fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/generate"
	"github.com/kplan-k8s/cli/internal/lock"
)

// fakeKCL puts a kcl on PATH that prints its target, the app's kcl.mod (the
// nearest one above the target, as kcl uses it), the engine's kcl.mod,
// crs/crs.k and packages/shop.k, and writes a warning to stderr.
func fakeKCL(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\n" +
		// physical paths: on macOS the temp directory is below the link /var
		"root=\"$(pwd -P)\"\n" +
		"t=\"$2\"; [ -d \"$t\" ] && t=\"$(cd \"$t\" && pwd -P)\"\n" +
		"echo \"target ${t#${root}/}\"\n" +
		"d=\"$2\"; [ -d \"$d\" ] || d=`dirname \"$d\"`\n" +
		"while [ ! -f \"$d/kcl.mod\" ] && [ \"$d\" != / ]; do d=`dirname \"$d\"`; done\n" +
		"cd \"$d\"\n" +
		"cat kcl.mod\n" +
		"m=`grep schema kcl.mod | sed -e 's,.*path = .,,' | sed -e 's,/schema.*,,'`\n" +
		"cat \"${m}/engine/kcl.mod\"\n" +
		"cat \"${m}/crs/crs.k\" 2>/dev/null\n" +
		"p=`grep '^packages' kcl.mod | sed -e 's,.*path = .,,' -e 's,\" }$,,'`\n" +
		"cat \"$p\"/*/shop.k 2>/dev/null\n" +
		"echo 'warning: from kcl' >&2\n"
	if err := os.WriteFile(filepath.Join(bin, "kcl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func render(t *testing.T, dir, spec, lockPath string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	startDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	err = Render(context.Background(), RenderOptions{
		Top:     dir,
		App:     "apps/web",
		Spec:    spec,
		Lock:    lockPath,
		Log:     diag.New(&errOut, false, false),
		Stderr:  &errOut,
		Stdout:  &out,
		Version: "v0.0.0-test",
	})
	if err := os.Chdir(startDir); err != nil {
		t.Fatal(err)
	}
	return out.String(), errOut.String(), err
}

func TestRenderApp(t *testing.T) {
	spec, _ := setup(t, "0.0.15")
	fakeKCL(t)
	os.MkdirAll(filepath.Join(filepath.Dir(spec), "apps", "web"), 0o755)
	lockPath := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
	if err := Resolve(context.Background(), ResolveOptions{Spec: spec, Lock: lockPath, Log: diag.New(&bytes.Buffer{}, false, false)}); err != nil {
		t.Fatal(err)
	}
	// fmt.Println("TestRenderApp", spec, lockPath)
	stdout, stderr, err := render(t, filepath.Dir(spec), filepath.Base(spec), "kplan.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"target apps/web\n",
		"name = \"kplan\"\nedition = \"v" + constants.DefaultKCLEdition + "\"\nversion = \"0.0.1\"\n", // no top-level version in this spec
		"name = \"engine\"\nedition = \"v" + constants.DefaultKCLEdition + "\"\nversion = \"0.0.30\"\n\n[dependencies]\nschema = { path = \"../schema\" }\nk8s = { path = \"../k8s\" }\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// crs exists without handlers, as packages depend on it
	if data, err := os.ReadFile(filepath.Join(workspaceOf(t, filepath.Dir(spec)), "crs", "kcl.mod")); err != nil || !strings.HasSuffix(string(data), "[dependencies]\n\n") {
		t.Errorf("crs/kcl.mod = %q, %v", data, err)
	}
	if stderr != "warning: from kcl\n" {
		t.Errorf("stderr = %q, want kcl's warning passed through", stderr)
	}
	assertWorkspaceCached(t)

	// A changed module no longer matches the lock.
	data, _ := os.ReadFile(lockPath)
	os.WriteFile(lockPath, []byte(strings.Replace(string(data), "digest: ", "digest: 0", 1)), 0o644)
	if _, _, err := render(t, filepath.Dir(spec), filepath.Base(spec), "kplan.lock.yaml"); err == nil || !strings.Contains(err.Error(), "digest mismatch for 'schema'") {
		t.Errorf("tampered lock: error = %v", err)
	}
	assertWorkspaceCached(t)
}

// Concurrent renders on an empty cache (an Argo CD refresh of many applications) each get the
// cached workspace complete, never half-filled by another run that is still fetching.
func TestCachedWorkspaceConcurrent(t *testing.T) {
	spec, _ := setup(t, "0.0.15")
	lockPath := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
	if err := Resolve(context.Background(), ResolveOptions{Spec: spec, Lock: lockPath, Log: diag.New(&bytes.Buffer{}, false, false)}); err != nil {
		t.Fatal(err)
	}
	l, err := lock.Load(lockPath, diag.New(io.Discard, false, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	const runs = 8
	errs := make(chan error, runs)
	for range runs {
		go func() {
			m := newModules("", spec, filepath.Dir(spec), diag.New(io.Discard, false, false), io.Discard)
			wsDir, pkgRoot, err := cachedWorkspace(context.Background(), m, l, lockPath, nil, "v0.0.0-test", io.Discard)
			if err == nil {
				for _, f := range []string{filepath.Join(wsDir, "engine", "kcl.mod"), filepath.Join(wsDir, "schema", "schema.k"), filepath.Join(wsDir, "crs", "kcl.mod"), pkgRoot} {
					if _, statErr := os.Stat(f); statErr != nil {
						err = statErr
						break
					}
				}
			}
			errs <- err
		}()
	}
	for range runs {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(os.Getenv("KPLAN_CACHEDIR"), ".staging-*")); len(left) > 0 {
		t.Errorf("staging directories left: %v", left)
	}
}

// workspaceOf returns the workspace an application's kcl.mod points to.
func workspaceOf(t *testing.T, top string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(top, "kcl.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if p, ok := strings.CutPrefix(line, "schema = { path = \""); ok {
			return filepath.Join(top, strings.TrimSuffix(strings.TrimSuffix(p, "\" }"), "/schema"))
		}
	}
	t.Fatalf("no schema dependency in %s", data)
	return ""
}

// setupHandlers is an application whose platform has two handlers.
func setupHandlers(t *testing.T) string {
	t.Helper()
	spec, _ := setupWith(t, "0.0.15", setupOptions{
		engineSpec: "  handlerAPIs: [1]\n",
		handlers: []testHandler{
			{"monitoring", handlerSpec("0.0.15", 1, "ServiceMonitor, PodMonitor") + "  dependencies:\n    extra:\n      type: git\n      url: {k8s}\n      version: 1.30\n"},
			{"backup", handlerSpec("0.0.15", 1, "Schedule")},
		},
	})
	os.MkdirAll(filepath.Join(filepath.Dir(spec), "apps", "web"), 0o755)
	if err := Resolve(context.Background(), ResolveOptions{Spec: spec, Lock: filepath.Join(filepath.Dir(spec), "kplan.lock.yaml"), Log: diag.New(&bytes.Buffer{}, false, false)}); err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestRenderHandlerModules(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	spec := setupHandlers(t)
	fakeKCL(t)
	if _, _, err := render(t, filepath.Dir(spec), filepath.Base(spec), "kplan.lock.yaml"); err != nil {
		t.Fatal(err)
	}
	ws := workspaceOf(t, filepath.Dir(spec))
	deps := func(module string) string {
		data, err := os.ReadFile(filepath.Join(ws, module, "kcl.mod"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.SplitN(string(data), "[dependencies]\n", 2)[1]
	}
	for module, want := range map[string]string{
		"platform":   "schema = { path = \"../schema\" }\nmonitoring = { path = \"../monitoring\" }\nbackup = { path = \"../backup\" }\n",
		"engine":     "schema = { path = \"../schema\" }\nk8s = { path = \"../k8s\" }\n", // not the handler's extra
		"monitoring": "engine = { path = \"../engine\" }\nschema = { path = \"../schema\" }\nextra = { path = \"../extra\" }\n",
		"backup":     "engine = { path = \"../engine\" }\nschema = { path = \"../schema\" }\n",
		"crs":        "monitoring = { path = \"../monitoring\" }\nbackup = { path = \"../backup\" }\n",
	} {
		if got := deps(module); got != want {
			t.Errorf("%s/kcl.mod dependencies:\n%s\nwant\n%s", module, got, want)
		}
	}
	// The package root: none; the application's kcl.mod names engine, schema and crs.
	app, _ := os.ReadFile(filepath.Join(filepath.Dir(spec), "kcl.mod"))
	for _, want := range []string{"engine = { path", "crs = { path", "packages = { path = \""} {
		if !strings.Contains(string(app), want) {
			t.Errorf("application's kcl.mod lacks %q:\n%s", want, app)
		}
	}
}

func TestRenderGeneratedFiles(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	spec := setupHandlers(t)
	fakeKCL(t)
	if _, stderr, err := render(t, filepath.Dir(spec), filepath.Base(spec), "kplan.lock.yaml"); err != nil || strings.Contains(stderr, "replaced") {
		t.Fatal(err, stderr)
	}
	ws := workspaceOf(t, filepath.Dir(spec))
	l, err := lock.Load(filepath.Join(filepath.Dir(spec), "kplan.lock.yaml"), diag.New(&bytes.Buffer{}, false, false))
	if err != nil {
		t.Fatal(err)
	}
	platform, _ := l.Get("platform")
	monitoring, _ := l.Get("monitoring")
	backup, _ := l.Get("backup")
	lockLine := "# lock: platform " + platform.Digest + ", monitoring " + monitoring.Digest + ", backup " + backup.Digest + "\n"
	for file, want := range map[string][]string{
		"platform/handlers.k": {"# Generated by kplan v0.0.0-test; do not edit.\n", lockLine, "import schema\nimport monitoring\nimport backup\n", "        backup = schema.CustomResourceHandler {\n"},
		"crs/crs.k":           {lockLine, "import monitoring\nimport backup\n\ntype ServiceMonitor = monitoring.ServiceMonitor\ntype PodMonitor = monitoring.PodMonitor\ntype Schedule = backup.Schedule\n"},
	} {
		data, err := os.ReadFile(filepath.Join(ws, file))
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if !strings.Contains(string(data), w) {
				t.Errorf("%s lacks %q:\n%s", file, w, data)
			}
		}
	}
}

// Without the lock, render resolves the handlers and generates the files as well;
// a second locked render reuses the cached workspace with its generated files.
func TestRenderHandlersUnlockedAndCached(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	spec := setupHandlers(t)
	fakeKCL(t)
	data, _ := os.ReadFile(spec)
	os.WriteFile(spec, []byte(strings.Replace(string(data), "spec:\n", "spec:\n  enforceLocks: false\n", 1)), 0o644)
	// the workspace is removed afterwards: the fake kcl prints crs.k
	stdout, _, err := render(t, filepath.Dir(spec), filepath.Base(spec), "kplan.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "type Schedule = backup.Schedule\n") {
		t.Errorf("unlocked render: no crs.k in\n%s", stdout)
	}

	os.WriteFile(spec, data, 0o644)
	for i := 0; i < 2; i++ {
		if _, _, err := render(t, filepath.Dir(spec), filepath.Base(spec), "kplan.lock.yaml"); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		handlersK, err := os.ReadFile(filepath.Join(workspaceOf(t, filepath.Dir(spec)), "platform", "handlers.k"))
		if err != nil || !strings.Contains(string(handlersK), "import backup\n") {
			t.Errorf("run %d: handlers.k = %q, %v", i, handlersK, err)
		}
	}
}

func TestGenerateInputNeedsHandlerManifests(t *testing.T) {
	root := t.TempDir()
	l := &lock.Lock{Entries: []lock.Entry{{Name: "platform", Role: lock.RoleCore, Digest: "d"}, {Name: "monitoring", Role: lock.RoleHandler, Digest: "e"}}}
	if _, err := generateInput(l, "v", inWorkspace(root)); err == nil || !strings.Contains(err.Error(), "file not found") {
		t.Errorf("error = %v", err)
	}
}

func TestRenderReplacesHandlersK(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	var root string
	in := generate.Input{Handlers: []generate.Handler{{Name: "monitoring"}}}
	for _, tt := range []struct{ old, warning string }{
		{"", ""},
		{"# other header\n" + generate.Body(generate.HandlersK(in)), ""}, // same body
		{"import schema\ncustomResources = lambda config: {str:} -> {str:} { {} }\n", "warning: platform: handlers.k replaced by the generated one\n"},
	} {
		root = t.TempDir()
		os.MkdirAll(filepath.Join(root, "platform"), 0o755)
		os.MkdirAll(filepath.Join(root, "crs"), 0o755)
		os.WriteFile(filepath.Join(root, "platform", "kplan.yaml"), []byte(header+"kind: KPlanPlatform\nversion: 0.0.9\nspec:\n  schema:\n    version: 0.0.15\n  engine:\n    type: path\n    url: ../engine\n"), 0o644)
		if tt.old != "" {
			os.WriteFile(filepath.Join(root, "platform", "handlers.k"), []byte(tt.old), 0o644)
		}
		var stderr bytes.Buffer
		if err := writeGenerated(root, &lock.Lock{}, in, &stderr); err != nil {
			t.Fatal(err)
		}
		if stderr.String() != tt.warning {
			t.Errorf("old %q: stderr = %q, want %q", tt.old, stderr.String(), tt.warning)
		}
		if data, _ := os.ReadFile(filepath.Join(root, "platform", "handlers.k")); string(data) != generate.HandlersK(in) {
			t.Errorf("handlers.k not replaced:\n%s", data)
		}
	}
}

func TestRenderUnlocked(t *testing.T) {
	spec, _ := setup(t, "0.0.15")
	fakeKCL(t)
	os.MkdirAll(filepath.Join(filepath.Dir(spec), "apps", "web"), 0o755)
	data, _ := os.ReadFile(spec)
	os.WriteFile(spec, []byte(strings.Replace(string(data), "spec:\n", "spec:\n  enforceLocks: false\n", 1)), 0o644)
	missingLock := filepath.Join(t.TempDir(), "absent.lock.yaml")

	stdout, stderr, err := render(t, filepath.Dir(spec), filepath.Base(spec), "kplan.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "k8s = { path = \"../k8s\" }") {
		t.Errorf("stdout:\n%s", stdout)
	}
	if !strings.Contains(stderr, "enforceLocks: false") {
		t.Errorf("no warning on stderr: %q", stderr)
	}
	if _, err := os.Stat(missingLock); err == nil {
		t.Error("unlocked render wrote a lock file")
	}

	for value, wantErr := range map[string]string{"true": RequireLockEnv + " forbids", "1": "forbids", "maybe": "use true or false", "false": ""} {
		t.Setenv(RequireLockEnv, value)
		_, _, err := render(t, filepath.Dir(spec), filepath.Base(spec), "kplan.lock.yaml")
		if wantErr == "" && err != nil || wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
			t.Errorf("%s=%s: error = %v, want %q", RequireLockEnv, value, err, wantErr)
		}
	}
	assertNoWorkspaceLeft(t)
}

// The workspace must not be copied into itself when TMPDIR is inside the app.
func TestRenderWithTMPDIRInsideApp(t *testing.T) {
	spec, _ := setup(t, "0.0.15")
	fakeKCL(t)
	os.MkdirAll(filepath.Join(filepath.Dir(spec), "apps", "web"), 0o755)
	data, _ := os.ReadFile(spec)
	os.WriteFile(spec, []byte(strings.Replace(string(data), "spec:\n", "spec:\n  enforceLocks: false\n", 1)), 0o644)
	tmp := filepath.Join(filepath.Dir(spec), "tmp")
	os.Mkdir(tmp, 0o755)
	t.Setenv("TMPDIR", tmp)
	if _, _, err := render(t, filepath.Dir(spec), filepath.Base(spec), "kplan.lock.yaml"); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("left in TMPDIR: %v", left)
	}
}

// kcl may read only files below where it starts, so APP must stay inside the app.
func TestRenderRejectsAppOutsideApplication(t *testing.T) {
	spec := filepath.Join(t.TempDir(), "kplan.yaml")
	lock := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
	startDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(spec))
	for _, app := range []string{"/etc", "../packages", "apps/../../x", ""} {
		err := Render(context.Background(), RenderOptions{
			Top:    startDir,
			App:    app,
			Spec:   spec,
			Lock:   lock,
			Log:    diag.New(&bytes.Buffer{}, false, false),
			Stderr: &bytes.Buffer{},
			Stdout: &bytes.Buffer{},
		})
		if err == nil || !strings.Contains(err.Error(), "invalid APP") {
			t.Errorf("APP %q: error = %v", app, err)
		}
	}
}
