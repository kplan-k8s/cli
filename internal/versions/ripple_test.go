package versions

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repo is a git repository in a test.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T, dir string, files map[string]string) *repo {
	r := &repo{t, dir}
	os.MkdirAll(dir, 0o755)
	r.git("init", "-q")
	r.write(files)
	r.commit("initial")
	return r
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func (r *repo) write(files map[string]string) {
	for name, content := range files {
		p := filepath.Join(r.dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *repo) commit(msg string) {
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
}

func (r *repo) edit(name, old, new string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	data, _ := os.ReadFile(p)
	if !strings.Contains(string(data), old) {
		r.t.Fatalf("%s lacks %q", name, old)
	}
	os.WriteFile(p, []byte(strings.Replace(string(data), old, new, 1)), 0o644)
}

const (
	shopManifest = "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nversion: 1.0.0\nspec:\n  schema:\n    version: 0.0.19\n"
	shopSpec     = "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  package: { type: oci, url: oci.example.com/kplan/packages/shop, version: 1.0.0 }\n  platform: { type: oci, url: oci.example.com/kplan/platform, version: 2.0.0 }\n"
)

// A new schema version does not ripple to packages: their schema version is a minimum. A new
// package version ripples to the app repositories, whose references are updated.
func TestRipple(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	schema := newRepo(t, filepath.Join(root, "schema"), map[string]string{"kcl.mod": "[package]\nname = \"schema\"\nversion = \"0.0.19\"\n", "main.k": "x = 1\n"})
	schema.git("tag", "0.0.19")
	packages := newRepo(t, filepath.Join(root, "packages"), map[string]string{
		"shop/kcl.mod":    "[package]\nname = \"shop\"\nversion = \"1.0.0\"\n",
		"shop/kplan.yaml": shopManifest,
		"other/x.k":       "y = 1\n",
	})
	packages.git("tag", "shop/1.0.0")
	newRepo(t, filepath.Join(root, "apps"), map[string]string{"kplan.yaml": shopSpec})
	newRepo(t, filepath.Join(root, "apps-lab"), map[string]string{"web/kplan.yaml": shopSpec})
	dirs := []string{filepath.Join(root, "schema"), filepath.Join(root, "packages"), filepath.Join(root, "apps"), filepath.Join(root, "apps-lab")}
	check := func() (string, error) {
		opts, out, _ := options(root, true)
		opts.Dirs = dirs
		err := Check(context.Background(), opts)
		return out.String(), err
	}
	update := func(components ...string) {
		t.Helper()
		opts, _, _ := options(root, true)
		opts.Dirs, opts.Components = dirs, components
		if err := Update(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
	}

	out, err := check()
	if err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	expectRow(t, out, "schema", "released", "ok")
	expectRow(t, out, "packages/shop", "released", "ok")

	// Changes elsewhere in the packages repository do not concern shop.
	packages.write(map[string]string{"other/x.k": "y = 2\n"})
	packages.commit("other")
	out, _ = check()
	expectRow(t, out, "packages/shop", "released")

	// The schema changes: unreleased until its new version is tagged.
	schema.write(map[string]string{"main.k": "x = 2\n"})
	schema.commit("change")
	out, _ = check()
	expectRow(t, out, "schema", "not released: 1 commit since tag 0.0.19")
	schema.edit("kcl.mod", "0.0.19", "0.0.20")
	schema.commit("0.0.20")
	out, _ = check()
	expectRow(t, out, "schema", "not released: version not tagged")
	expectRow(t, out, "packages/shop", "released", "ok")
	schema.git("tag", "0.0.20")
	out, err = check()
	if err != nil {
		t.Errorf("schema released: %v\n%s", err, out)
	}
	expectRow(t, out, "schema", "released")

	// The package is not updated to the new schema.
	update("shop")
	out, _ = check()
	expectRow(t, out, "packages/shop", "released", "ok")

	// The package's author raises its schema version: unreleased until tagged.
	packages.edit("shop/kplan.yaml", "version: 0.0.19", "version: 0.0.20")
	out, _ = check()
	expectRow(t, out, "packages/shop", "not released: uncommitted changes since tag shop/1.0.0", "ok")

	// A new package version, tagged: the apps are outdated.
	packages.edit("shop/kplan.yaml", "version: 1.0.0", "version: 1.1.0")
	packages.commit("shop 1.1.0")
	packages.git("tag", "shop/1.1.0")
	out, err = check()
	if err == nil || !strings.Contains(err.Error(), "2 outdated") {
		t.Errorf("package released: err = %v\n%s", err, out)
	}
	expectRow(t, out, "apps", "shop 1.0.0 / 1.1.0", "platform 2.0.0 / ?")
	expectRow(t, out, "apps-lab/web", "shop 1.0.0 / 1.1.0")

	opts, _, _ := options(root, true)
	opts.Dirs, opts.Components = dirs, []string{"apps", "apps-lab"}
	// the platform is unknown offline: left unchanged, the package updated
	if err := Update(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "2 references left unchanged") {
		t.Errorf("apps update: err = %v", err)
	}
	if out, err = check(); err != nil {
		t.Errorf("apps updated: %v\n%s", err, out)
	}
	expectRow(t, out, "apps", "platform 2.0.0 / ?")
	if strings.Contains(row(t, out, "apps"), "shop") {
		t.Errorf("apps not updated:\n%s", out)
	}
}

// Online, a tag that is not on the remote is reported.
func TestReleaseTagNotPushed(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	remote := filepath.Join(root, "remote.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r := newRepo(t, filepath.Join(root, "engine"), map[string]string{"kplan.yaml": strings.Replace(engineManifest, "  handlerAPIs: [1]\n", "", 1)})
	r.git("remote", "add", "origin", remote)
	r.git("push", "-q", "origin", "HEAD:refs/heads/main")
	r.git("tag", "0.0.41")
	// the schema is checked out (not in git), so nothing is looked up in a registry
	os.MkdirAll(filepath.Join(root, "schema"), 0o755)
	os.WriteFile(filepath.Join(root, "schema", "kcl.mod"), []byte("[package]\nname = \"schema\"\nversion = \"0.0.19\"\n"), 0o644)
	check := func() string {
		opts, out, _ := options(filepath.Join(root, "engine"), false)
		opts.Dirs = append(opts.Dirs, filepath.Join(root, "schema"))
		Check(context.Background(), opts)
		return out.String()
	}
	expectRow(t, check(), "engine", "not released: tag 0.0.41 not pushed to origin")
	r.git("push", "-q", "origin", "0.0.41")
	expectRow(t, check(), "engine", "released")
}

// Examples are not released on their own: no release state, but their references are
// checked.
func TestReleaseSkipsExamples(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	r := newRepo(t, filepath.Join(root, "engine"), map[string]string{
		"engine/kplan.yaml":                       strings.Replace(engineManifest, "  handlerAPIs: [1]\n", "", 1),
		"examples/handlers/monitoring/kplan.yaml": handlerManifest,
	})
	r.git("tag", "0.0.41")
	os.MkdirAll(filepath.Join(root, "schema"), 0o755)
	os.WriteFile(filepath.Join(root, "schema", "kcl.mod"), []byte("[package]\nname = \"schema\"\nversion = \"0.0.20\"\n"), 0o644)
	opts, out, _ := options(root, true)
	opts.Dirs = []string{filepath.Join(root, "engine"), filepath.Join(root, "schema")}
	if err := Check(context.Background(), opts); err == nil {
		t.Errorf("outdated engine reference not reported:\n%s", out)
	}
	// the example is listed with its references (a handler's schema version is a minimum)
	expectRow(t, out.String(), "engine/examples/handlers/monitoring", "ok")
	expectRow(t, out.String(), "engine/engine", "released")
	if strings.Contains(row(t, out.String(), "engine/examples/handlers/monitoring"), "released") {
		t.Errorf("example in the release check:\n%s", out)
	}
}
