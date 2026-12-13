package kplan

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
)

func prepare(t *testing.T, spec, crs, platform string) (stderr string, err error) {
	t.Helper()
	return prepareWith(t, PrepareOptions{Spec: spec, CRS: crs, Platform: platform})
}

func prepareWith(t *testing.T, opts PrepareOptions) (stderr string, err error) {
	t.Helper()
	var errOut bytes.Buffer
	opts.Lock = filepath.Join(filepath.Dir(opts.Spec), "kplan.lock.yaml")
	opts.Log, opts.Stderr, opts.Version = diag.New(&errOut, false, false), &errOut, "v0.0.0-test"
	err = Prepare(context.Background(), opts)
	return errOut.String(), err
}

func TestPrepare(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	spec := setupHandlers(t)
	checkout := filepath.Dir(spec)
	platform := filepath.Join(checkout, "platform")
	os.MkdirAll(platform, 0o755)
	// the developer's platform lists one of the two handlers
	os.WriteFile(filepath.Join(platform, "kcl.mod"), []byte("[package]\nname = \"platform\"\n\n[dependencies]\nschema = { path = \"../schema\" }\nmonitoring = { path = \"x\" }\n"), 0o644)
	crs := filepath.Join(checkout, "crs")
	stderr, err := prepare(t, spec, crs, platform)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "warning: "+filepath.Join(platform, "kcl.mod")+" does not list handler 'backup' as dependency; add backup = { path = \"") || strings.Contains(stderr, "'monitoring'") {
		t.Errorf("stderr = %q", stderr)
	}
	crsK, _ := os.ReadFile(filepath.Join(crs, "crs.k"))
	if !strings.Contains(string(crsK), "type Schedule = backup.Schedule\n") {
		t.Errorf("crs.k:\n%s", crsK)
	}
	handlersK, _ := os.ReadFile(filepath.Join(platform, "handlers.k"))
	if !strings.Contains(string(handlersK), "import monitoring\nimport backup\n") {
		t.Errorf("handlers.k:\n%s", handlersK)
	}
	// crs/kcl.mod points to the handlers in the workspace
	mod, _ := os.ReadFile(filepath.Join(crs, "kcl.mod"))
	var paths []string
	for _, line := range strings.Split(string(mod), "\n") {
		if name, rest, ok := strings.Cut(line, " = { path = \""); ok {
			p := filepath.Join(crs, strings.TrimSuffix(rest, "\" }"))
			if _, err := os.Stat(filepath.Join(p, "kplan.yaml")); err != nil {
				t.Errorf("crs/kcl.mod: %s points to %s: %v", name, p, err)
			}
			paths = append(paths, name)
		}
	}
	if strings.Join(paths, ",") != "monitoring,backup" {
		t.Errorf("crs/kcl.mod:\n%s", mod)
	}

	// without --platform, only crs is written; a second run uses the cached workspace
	os.Remove(filepath.Join(platform, "handlers.k"))
	if _, err := prepare(t, spec, crs, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(platform, "handlers.k")); err == nil {
		t.Error("handlers.k written without --platform")
	}
}

func TestPrepareNeedsLock(t *testing.T) {
	spec, _ := setup(t, "0.0.15")
	if _, err := prepare(t, spec, filepath.Join(t.TempDir(), "crs"), ""); err == nil || !strings.Contains(err.Error(), "file not found") {
		t.Errorf("error = %v", err)
	}
}

func TestKclModDependencies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kcl.mod")
	os.WriteFile(path, []byte("[package]\nname = \"p\"\n\n[dependencies]\nschema = { path = \"../schema\" }\n\"my_dep\" = \"1.0\"\n\n[profile]\nentries = []\n"), 0o644)
	deps, err := kclModDependencies(path)
	if err != nil || strings.Join(deps, ",") != "schema,my_dep" {
		t.Errorf("dependencies = %v, %v", deps, err)
	}
}

func TestPrepareCheck(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	spec := setupHandlers(t)
	crs := filepath.Join(filepath.Dir(spec), "crs")
	platform := filepath.Join(filepath.Dir(spec), "platform")
	os.MkdirAll(platform, 0o755)
	check := func() error {
		_, err := prepareWith(t, PrepareOptions{Spec: spec, CRS: crs, Platform: platform, Check: true})
		return err
	}
	if err := check(); err == nil || !strings.Contains(err.Error(), filepath.Join(crs, "crs.k")+" is missing; "+filepath.Join(platform, "handlers.k")+" is missing; run 'kplan prepare") {
		t.Errorf("before prepare: error = %v", err)
	}
	if _, err := os.Stat(crs); err == nil {
		t.Error("--check wrote files")
	}
	if _, err := prepare(t, spec, crs, platform); err != nil {
		t.Fatal(err)
	}
	if err := check(); err != nil {
		t.Errorf("after prepare: error = %v", err)
	}
	// another lock: the handler's digest changed
	lockPath := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
	data, _ := os.ReadFile(lockPath)
	i := strings.Index(string(data), "  backup:")
	j := i + strings.Index(string(data)[i:], "digest: ") + len("digest: ")
	// (a character no commit hash starts with, so the digest always changes)
	os.WriteFile(lockPath, []byte(string(data)[:j]+"x"+string(data)[j+1:]), 0o644)
	if err := check(); err == nil || !strings.Contains(err.Error(), filepath.Join(crs, "crs.k")+" is stale (lock digests differ)") {
		t.Errorf("stale: error = %v", err)
	}
}

func TestPreparePlatformWithoutKclMod(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	spec := setupHandlers(t)
	platform := filepath.Join(t.TempDir(), "platform")
	os.MkdirAll(platform, 0o755)
	stderr, err := prepare(t, spec, filepath.Join(t.TempDir(), "crs"), platform)
	if err != nil {
		t.Fatal(err)
	}
	if want := "warning: cannot read " + filepath.Join(platform, "kcl.mod") + "; it must list the handlers as dependencies\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

// countGit puts a git on PATH that counts its calls into the returned file.
func countGit(t *testing.T) (calls func() int) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not found")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		data, _ := os.ReadFile(log)
		os.Remove(log)
		return strings.Count(string(data), "\n")
	}
}

// resolve with prepare installs its workspace as the lock's cached one, instead
// of fetching the modules again.
func TestResolvePreparesWithoutFetchingAgain(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("KPLAN_CACHEDIR", cache)
	spec := setupHandlers(t)
	lockPath := filepath.Join(filepath.Dir(spec), "kplan.lock.yaml")
	crs := filepath.Join(filepath.Dir(spec), "crs")
	calls := countGit(t)
	resolve := func(prepare *PrepareOptions) {
		t.Helper()
		var errOut bytes.Buffer
		if prepare != nil {
			prepare.Log, prepare.Stderr, prepare.Version = diag.New(&errOut, false, false), &errOut, "v0.0.0-test"
		}
		if err := Resolve(context.Background(), ResolveOptions{Spec: spec, Lock: lockPath, Log: diag.New(&errOut, false, false), Stderr: &errOut, Prepare: prepare}); err != nil {
			t.Fatalf("%v\n%s", err, errOut.String())
		}
	}

	resolve(nil)
	alone := calls()
	if alone == 0 {
		t.Fatal("resolve did not call git")
	}
	if entries, _ := os.ReadDir(cache); len(entries) != 0 {
		t.Errorf("resolve without prepare left %d cache entries", len(entries))
	}

	resolve(&PrepareOptions{CRS: crs})
	if n := calls(); n != alone {
		t.Errorf("resolve with prepare called git %d times, resolve alone %d", n, alone)
	}
	if crsK, _ := os.ReadFile(filepath.Join(crs, "crs.k")); !strings.Contains(string(crsK), "type Schedule = backup.Schedule\n") {
		t.Errorf("crs.k:\n%s", crsK)
	}
	entries, _ := os.ReadDir(cache)
	if len(entries) != 1 || strings.HasPrefix(entries[0].Name(), ".staging-") {
		t.Fatalf("cache entries %v, want only the lock's workspace", entries)
	}
	if _, err := prepareWith(t, PrepareOptions{Spec: spec, CRS: crs, Check: true}); err != nil {
		t.Error(err)
	}
	// prepare uses the installed workspace
	if _, err := prepare(t, spec, crs, ""); err != nil {
		t.Fatal(err)
	}
	if n := calls(); n != 0 {
		t.Errorf("prepare after resolve called git %d times", n)
	}

	// The lock's workspace exists already: resolve fetches, but keeps the cached one.
	resolve(&PrepareOptions{CRS: crs})
	if entries, _ := os.ReadDir(cache); len(entries) != 1 {
		t.Errorf("cache entries %v, want only the lock's workspace", entries)
	}
}
