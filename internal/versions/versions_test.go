package versions

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/ocitest"
	"github.com/kplan-k8s/cli/internal/spec"
)

const (
	engineManifest = `apiVersion: kplan.io/v1alpha1
kind: KPlanEngine
version: 0.0.41
spec:
  schema:
    version: 0.0.19  # the schema the engine is built against
  handlerAPIs: [1]
`
	handlerManifest = `apiVersion: kplan.io/v1alpha1
kind: KPlanHandler
version: 0.0.2
spec:
  schema: { version: "0.0.19" }
  handlerAPI: 1
`
	platformManifest = `apiVersion: kplan.io/v1alpha1
kind: KPlanPlatform
version: 1.0.0
spec:
  schema:
    version: '0.0.19'
  engine: { type: oci, url: oci.example.com/kplan/engine, version: 0.0.40 }
  handlers:
    monitoring:
      url: oci.example.com/kplan/handlers/monitoring
      version: 0.0.1 # pinned
`
	appSpec = `apiVersion: kplan.io/v1alpha1
kind: KPlan
spec:
  package:
    type: git
    url: {packages}
    version: 1.0.0
  platform:
    type: oci
    url: oci.example.com/kplan/platform
    version: 0.9.0
`
)

// checkouts writes a wrapper-like tree: the schema at 0.0.20, an engine and a handler
// built against 0.0.19, a platform and an app spec. It returns the tree's root.
func checkouts(t *testing.T, packagesURL string) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"schema/kcl.mod":                                 "[package]\nname = \"schema\"\nversion = \"0.0.20\"\n",
		"engine/engine/kcl.mod":                          "[package]\nname = \"engine\"\nversion = \"0.0.41\"\n\n[dependencies]\nschema = { path = \"../schema\" }\n",
		"engine/engine/kplan.yaml":                       engineManifest,
		"engine/examples/handlers/monitoring/kcl.mod":    "[package]\nname = \"monitoring\"\nversion = \"0.0.2\"\n",
		"engine/examples/handlers/monitoring/kplan.yaml": handlerManifest,
		"platform/kplan.yaml":                            platformManifest,
		"apps/kplan.yaml":                                strings.ReplaceAll(appSpec, "{packages}", packagesURL),
		// not searched
		"engine/build/kplan.yaml":   engineManifest,
		"cli/testdata/kplan.yaml":   platformManifest,
		"engine/.hidden/kplan.yaml": platformManifest,
		// not a kplan document
		"other/kplan.yaml": "kind: Something\n",
	}
	for name, content := range files {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// gitTags creates a repository with the tags and returns its file:// URL.
func gitTags(t *testing.T, tags ...string) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "init")
	for _, tag := range tags {
		git("tag", tag)
	}
	return "file://" + dir
}

func options(root string, offline bool) (Options, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return Options{Dirs: []string{root}, Offline: offline, All: true, Log: diag.New(io.Discard, false, false), Stdout: &out, Stderr: &errOut}, &out, &errOut
}

func TestScan(t *testing.T) {
	root := checkouts(t, "https://git.example.com/packages/shop.git")
	mods, refs, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range mods {
		rel, _ := filepath.Rel(root, m.File)
		got = append(got, string(m.Kind)+" "+m.Name+" "+m.Version+" "+rel)
	}
	want := []string{
		"engine engine 0.0.41 engine/engine/kplan.yaml",
		"handler monitoring 0.0.2 engine/examples/handlers/monitoring/kplan.yaml",
		"platform platform 1.0.0 platform/kplan.yaml",
		"schema schema 0.0.20 schema/kcl.mod",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("modules:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	got = nil
	for _, r := range refs {
		rel, _ := filepath.Rel(root, r.File)
		got = append(got, rel+":"+itoa(r.Line)+":"+itoa(r.Column)+" "+r.String()+" "+string(r.Source.Type)+" "+r.Source.URL+" "+string(r.Source.Version))
	}
	want = []string{
		"apps/kplan.yaml:7:14 package 'shop' git https://git.example.com/packages/shop.git 1.0.0",
		"apps/kplan.yaml:11:14 platform oci oci.example.com/kplan/platform 0.9.0",
		"engine/engine/kplan.yaml:6:14 schema oci ghcr.io/kplan-k8s/schema 0.0.19",
		"engine/examples/handlers/monitoring/kplan.yaml:5:22 schema oci ghcr.io/kplan-k8s/schema 0.0.19",
		"platform/kplan.yaml:6:14 schema oci ghcr.io/kplan-k8s/schema 0.0.19",
		"platform/kplan.yaml:7:68 engine oci oci.example.com/kplan/engine 0.0.40",
		"platform/kplan.yaml:11:16 handler 'monitoring' oci oci.example.com/kplan/handlers/monitoring 0.0.1",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("references:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

func sourceVersion(v string) spec.Source { return spec.Source{Version: spec.Version(v)} }

// row returns the line of the component in a table, with its cells; t fails if there is none.
func row(t *testing.T, out, label string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == label {
			return line
		}
	}
	t.Fatalf("no row %q in:\n%s", label, out)
	return ""
}

// expectRow checks that the row of a component contains the texts.
func expectRow(t *testing.T, out, label string, want ...string) {
	t.Helper()
	line := row(t, out, label)
	for _, w := range want {
		if !strings.Contains(line, w) {
			t.Errorf("row %q lacks %q:\n%s", label, w, out)
		}
	}
}

func TestCheckOffline(t *testing.T) {
	root := checkouts(t, "https://git.example.com/packages/shop.git")
	t.Chdir(root)
	opts, out, errOut := options(root, true)
	err := Check(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "5 outdated references") {
		t.Errorf("err = %v", err)
	}
	expectRow(t, out.String(), "apps", "shop 1.0.0 / ?", "platform 0.9.0 / 1.0.0")
	expectRow(t, out.String(), "platform", "schema 0.0.19 / 0.0.20", "engine 0.0.40 / 0.0.41", "monitoring 0.0.1 / 0.0.2")
	expectRow(t, out.String(), "engine/engine", "schema 0.0.19 / 0.0.20")
	// a handler's schema version is a minimum: never outdated
	expectRow(t, out.String(), "engine/examples/handlers/monitoring", "ok")
	expectRow(t, out.String(), "schema", "ok")
	// apps, packages, platforms, handlers, engines, schema
	var labels []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		labels = append(labels, strings.Fields(line)[0])
	}
	if got := strings.Join(labels, " "); got != "apps platform engine/examples/handlers/monitoring engine/engine schema" {
		t.Errorf("order: %s", got)
	}
	if !strings.Contains(errOut.String(), "warning: "+filepath.Join(root, "apps/kplan.yaml")+":7: package 'shop' 1.0.0: unknown: not checked out (offline)") {
		t.Errorf("stderr = %q", errOut.String())
	}
	// the second column is the component's version; application specs have none
	for label, want := range map[string]string{"apps": "shop", "platform": "1.0.0", "schema": "0.0.20"} {
		if f := strings.Fields(row(t, out.String(), label)); f[1] != want {
			t.Errorf("row %q: second column %q, want %q", label, f[1], want)
		}
	}
	// the cells line up
	if a, b := row(t, out.String(), "apps"), row(t, out.String(), "platform"); strings.Index(a, "shop") != strings.Index(b, "schema") {
		t.Errorf("columns do not line up:\n%s", out.String())
	}

	// reversed, and only the components named
	opts, out, _ = options(root, true)
	opts.Reverse, opts.Components = true, []string{"engine", "apps"}
	Check(context.Background(), opts)
	labels = nil
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		labels = append(labels, strings.Fields(line)[0])
	}
	if got := strings.Join(labels, " "); got != "engine/engine engine/examples/handlers/monitoring apps" {
		t.Errorf("reversed selection: %s", got)
	}
	opts.Components = []string{"nothing"}
	if err := Check(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "no component 'nothing'") {
		t.Errorf("unknown component: err = %v", err)
	}
}

// Without All, only the components that are not ok are listed; Provenance tells where each
// version comes from.
func TestCheckNotOkOnly(t *testing.T) {
	root := checkouts(t, "https://git.example.com/packages/shop.git")
	t.Chdir(root)
	opts, out, errOut := options(root, true)
	opts.All, opts.Provenance = false, true
	Check(context.Background(), opts)
	expectRow(t, out.String(), "platform", "schema 0.0.19 / 0.0.20")
	if hasRow(out.String(), "schema") || strings.Contains(out.String(), " ok\n") {
		t.Errorf("an ok component is listed:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "2 more components ok (-v lists them)") {
		t.Errorf("no summary of the hidden components:\n%s", out.String())
	}
	if !strings.Contains(errOut.String(), ": outdated, 0.0.20 (") {
		t.Errorf("no provenance on stderr: %q", errOut.String())
	}

	// all ok: a summary only
	opts, out, errOut = options(root, true)
	opts.All, opts.Components = false, []string{"schema"}
	if err := Check(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "all 1 components ok\n" || errOut.Len() != 0 {
		t.Errorf("stdout %q, stderr %q", got, errOut.String())
	}

	// update lists only the components whose references change
	opts, out, _ = options(root, true)
	opts.All, opts.DryRun = false, true
	Update(context.Background(), opts)
	if hasRow(out.String(), "schema") {
		t.Errorf("update lists an unchanged component:\n%s", out.String())
	}
	expectRow(t, out.String(), "platform", "schema 0.0.19 -> 0.0.20")
}

// hasRow says whether a table has a row for label.
func hasRow(table, label string) bool {
	for _, line := range strings.Split(table, "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == label {
			return true
		}
	}
	return false
}

func TestCheckColors(t *testing.T) {
	root := checkouts(t, "")
	t.Chdir(root)
	opts, out, _ := options(root, true)
	opts.Colors = true
	Check(context.Background(), opts)
	if !strings.Contains(out.String(), "\x1b[32mok\x1b[0m") || !strings.Contains(out.String(), "\x1b[33mschema 0.0.19 / 0.0.20\x1b[0m") ||
		!strings.Contains(out.String(), "\n\x1b[1m") {
		t.Errorf("colors:\n%q", out.String())
	}
}

func TestCheckLatestPublished(t *testing.T) {
	root := checkouts(t, gitTags(t, "0.9.0", "1.0.0", "1.2.0", "1.10.0-rc1", "latest"))
	t.Chdir(root)
	opts, out, _ := options(root, false)
	Check(context.Background(), opts)
	// The platform is checked out: its local version counts, not a registry.
	expectRow(t, out.String(), "apps", " 1.0.0 / 1.2.0", "platform 0.9.0 / 1.0.0")
}

// With CUSTOM_OCI, OCI references are also looked up there: the newest version counts.
func TestCheckCustomOCI(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	reg := ocitest.New()
	srv := httptest.NewTLSServer(reg)
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "https://")
	tag := func(repo, version string) {
		body := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v2/"+repo+"/manifests/"+version, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		resp, err := srv.Client().Do(req)
		if err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("push %s:%s: %v %v", repo, version, err, resp)
		}
		resp.Body.Close()
	}
	tag("official/engine", "0.0.42")
	tag("custom/engine", "0.0.43")
	tag("custom/monitoring", "0.0.1")
	tag("official/platform", "1.1.0")

	root := t.TempDir()
	t.Chdir(root)
	os.MkdirAll(filepath.Join(root, "platform"), 0o755)
	os.WriteFile(filepath.Join(root, "platform", "kplan.yaml"), []byte(strings.NewReplacer("oci.example.com/kplan/engine", host+"/official/engine",
		"oci.example.com/kplan/handlers/monitoring", host+"/official/monitoring").Replace(platformManifest)), 0o644)
	os.MkdirAll(filepath.Join(root, "apps"), 0o755)
	os.WriteFile(filepath.Join(root, "apps", "kplan.yaml"), []byte("apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  platform: { url: "+host+"/official/platform, version: 1.0.0 }\n"), 0o644)
	os.WriteFile(filepath.Join(root, "kcl.mod"), []byte("[package]\nname = \"schema\"\nversion = \"0.0.19\"\n"), 0o644)

	opts, out, errOut := options(root, false)
	opts.httpClient = srv.Client()
	opts.CustomOCI = "oci://" + host + "/custom/"
	opts.Components = []string{"platform", "apps"}
	Check(context.Background(), opts)
	// newer in CUSTOM_OCI; only in CUSTOM_OCI (not at its URL); only at its URL (the platform
	// is checked out, so the app's reference compares with the checkout)
	expectRow(t, out.String(), "platform", "engine 0.0.40 / 0.0.43 (custom)")
	expectRow(t, out.String(), "apps", "ok")
	if line := row(t, out.String(), "platform"); strings.Contains(line, "monitoring") {
		t.Errorf("monitoring 0.0.1 is current:\n%s\n%s", out.String(), errOut.String())
	}

	// without CUSTOM_OCI, the official repositories only
	opts, out, _ = options(root, false)
	opts.httpClient = srv.Client()
	opts.Components = []string{"platform"}
	Check(context.Background(), opts)
	expectRow(t, out.String(), "platform", "engine 0.0.40 / 0.0.42", "monitoring 0.0.1 / ?")
}

func TestUpdateKeepsLayout(t *testing.T) {
	root := checkouts(t, "https://git.example.com/packages/shop.git")
	t.Chdir(root)
	opts, out, errOut := options(root, true)
	err := Update(context.Background(), opts)
	// the package is not checked out: unknown offline
	if err == nil || !strings.Contains(err.Error(), "1 references left unchanged") || !strings.Contains(errOut.String(), "package 'shop' 1.0.0: unknown, unchanged") {
		t.Errorf("err = %v, stderr %q", err, errOut.String())
	}
	if !strings.Contains(out.String(), "updated 5 references in 3 files\n") {
		t.Errorf("output:\n%s", out.String())
	}
	expectRow(t, out.String(), "apps", "shop 1.0.0 ?", "platform 0.9.0 -> 1.0.0")
	expectRow(t, out.String(), "platform", "schema 0.0.19 -> 0.0.20", "engine 0.0.40 -> 0.0.41", "monitoring 0.0.1 -> 0.0.2")
	for file, want := range map[string]string{
		"engine/engine/kplan.yaml": strings.Replace(engineManifest, "version: 0.0.19  #", "version: 0.0.20  #", 1),
		// a handler's schema version is a minimum, raised by its author
		"engine/examples/handlers/monitoring/kplan.yaml": handlerManifest,
		"platform/kplan.yaml": strings.NewReplacer("version: '0.0.19'", "version: '0.0.20'", "version: 0.0.40", "version: 0.0.41",
			"version: 0.0.1 # pinned", "version: 0.0.2 # pinned").Replace(platformManifest),
		// a skipped directory is left alone
		"engine/build/kplan.yaml": engineManifest,
	} {
		got, _ := os.ReadFile(filepath.Join(root, file))
		if string(got) != want {
			t.Errorf("%s:\n%s\nwant:\n%s", file, got, want)
		}
	}
	// Another update finds nothing to do; the rows show the references.
	opts, out, _ = options(root, true)
	opts.Components = []string{"platform"}
	if err := Update(context.Background(), opts); err != nil || !strings.Contains(out.String(), "all references current") {
		t.Errorf("second update: %v\n%s", err, out.String())
	}
	expectRow(t, out.String(), "platform", "schema 0.0.20", "engine 0.0.41", "monitoring 0.0.2")
}

func TestUpdateComponentAndDryRun(t *testing.T) {
	root := checkouts(t, "https://git.example.com/packages/shop.git")
	t.Chdir(root)
	opts, out, _ := options(root, true)
	opts.Components, opts.DryRun = []string{"platform"}, true
	if err := Update(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	expectRow(t, out.String(), "platform", "engine 0.0.40 -> 0.0.41")
	if !strings.Contains(out.String(), "dry run: 3 references would change") || strings.Contains(out.String(), "apps") {
		t.Errorf("output:\n%s", out.String())
	}
	if data, _ := os.ReadFile(filepath.Join(root, "platform/kplan.yaml")); string(data) != platformManifest {
		t.Error("dry run changed the file")
	}
	opts.DryRun = false
	if err := Update(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	// only the platform's references changed
	if data, _ := os.ReadFile(filepath.Join(root, "platform/kplan.yaml")); !strings.Contains(string(data), "version: 0.0.41 }") {
		t.Errorf("platform:\n%s", data)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "engine/engine/kplan.yaml")); string(data) != engineManifest {
		t.Errorf("engine changed:\n%s", data)
	}
}

func TestUpdateErrors(t *testing.T) {
	root := checkouts(t, "https://git.example.com/packages/shop.git")
	t.Chdir(root)
	opts, _, _ := options(root, true)
	opts.Components = []string{"nothing"}
	if err := Update(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "no component 'nothing'") {
		t.Errorf("err = %v", err)
	}
	// A file changed since the scan is not edited.
	if _, err := replace([]string{"version: 0.0.18\n"}, edit{ref: Ref{Line: 1, Column: 10, Source: sourceVersion("0.0.19")}, to: "0.0.20"}); err != errNotFound {
		t.Errorf("changed file: err = %v", err)
	}
}

// Below a package, only its own manifest is a component: its test instances are left out.
func TestComponentsOfPackage(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	for name, content := range map[string]string{
		"packages/kplan.yaml":      shopManifest,
		"packages/apps/kplan.yaml": shopSpec,
		"apps/kplan.yaml":          shopSpec,
		"apps/team/kplan.yaml":     shopSpec,
	} {
		os.MkdirAll(filepath.Join(root, filepath.Dir(name)), 0o755)
		os.WriteFile(filepath.Join(root, name), []byte(content), 0o644)
	}
	opts, out, _ := options(root, true)
	Check(context.Background(), opts)
	var labels []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		labels = append(labels, strings.Fields(line)[0])
	}
	if got := strings.Join(labels, " "); got != "apps apps/team packages" {
		t.Errorf("components: %s\n%s", got, out.String())
	}
}

func TestCompare(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
	}{
		{"0.0.9", "0.0.10", -1}, {"1.2", "1.2.0", 0}, {"v1.3", "1.2.9", 1}, {"1.35", "1.4", 1},
		{"latest", "1.0", 1}, {"1.0-rc1", "1.0", 1}, {"a", "b", -1},
	} {
		if got := compare(tt.a, tt.b); got != tt.want {
			t.Errorf("compare(%s, %s) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
	if got := latest([]string{"0.0.9", "latest", "0.0.10", "v0.0.11-rc", "+1"}); got != "0.0.10" {
		t.Errorf("latest = %q", got)
	}
	if got := latest([]string{"main"}); got != "" {
		t.Errorf("latest without releases = %q", got)
	}
}

// Path sources are directories versioned with the file naming them: no references.
func TestScanSkipsPathSources(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "apps"), 0o755)
	os.WriteFile(filepath.Join(root, "apps", "kplan.yaml"), []byte("apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  package: { type: path, url: .., version: 1.0.0 }\n  platform: { type: oci, url: oci.example.com/kplan/platform, version: 0.9.0 }\n"), 0o644)
	os.WriteFile(filepath.Join(root, "kplan.yaml"), []byte("apiVersion: kplan.io/v1alpha1\nkind: KPlanPlatform\nversion: 1.0.0\nspec:\n  schema: { source: path, version: 0.0.19 }\n  engine: { type: path, url: engine }\n"), 0o644)
	_, refs, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || refs[0].Kind != Platform {
		t.Errorf("references = %+v, want only the platform", refs)
	}
}

// A package is named by its manifest's name, if it has one, else by its directory; an
// application spec has no version of its own.
func TestScanPackageName(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		"lib/mosq/kplan.yaml":  "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nname: mosquitto\nversion: 2.1.2.1\nspec:\n  schema:\n    version: 0.1.1\n",
		"lib/redis/kplan.yaml": "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nversion: 7.2.0\nspec:\n  schema:\n    version: 0.1.1\n",
		"apps/web/kplan.yaml":  "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  package: { type: oci, url: r.example.com/packages/mosquitto, version: 2.1.2 }\n",
	} {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mods, _, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range mods {
		got = append(got, string(m.Kind)+" "+m.Name+" "+m.Version)
	}
	slices.Sort(got)
	if want := "package mosquitto 2.1.2.1,package redis 7.2.0"; strings.Join(got, ",") != want {
		t.Errorf("modules = %v, want %s", got, want)
	}
}

// A package with a category is the local module of references whose URL names it before the
// package's name; one without, of the others.
func TestPackageCategory(t *testing.T) {
	r := newResolver(Options{Offline: true}, []Module{
		{Kind: Package, Name: "exporter", Category: "monitoring", Version: "1.0.0", File: "monitoring/exporter/kplan.yaml"},
		{Kind: Package, Name: "exporter", Category: "databases", Version: "2.0.0", File: "databases/exporter/kplan.yaml"},
		{Kind: Package, Name: "hello", Version: "0.4", File: "hello/kplan.yaml"},
	})
	for url, want := range map[string]string{
		"r.example.com/kplan/monitoring/exporter": "1.0.0",
		"r.example.com/kplan/databases/exporter":  "2.0.0",
		"r.example.com/kplan/exporter":            "",
		"r.example.com/kplan/hello":               "0.4",
		"r.example.com/kplan/demo/hello":          "0.4",
	} {
		got := r.target(context.Background(), Ref{Kind: Package, Name: path.Base(url), Source: spec.Source{Type: spec.OCI, URL: url}})
		if got.version != want {
			t.Errorf("%s: version %q (%v), want %q", url, got.version, got.err, want)
		}
	}
	if got := tagCandidates("media", "navidrome", "0.64.2")[0]; got != "media/navidrome/0.64.2" {
		t.Errorf("first tag candidate = %s", got)
	}
}

// A platform with toolchains references the schema, engine and handlers of each.
func TestScanToolchains(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "kplan.yaml"), []byte("apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 1.0.0\nspec:\n  toolchains:\n"+
		"    - engine: { type: oci, url: oci.example.com/kplan/engine, version: 0.2.0 }\n      schema: { version: 0.2.0 }\n      path: new\n"+
		"      handlers:\n        monitoring: { type: oci, url: oci.example.com/kplan/monitoring, version: 0.1.0 }\n"+
		"    - engine: { type: oci, url: oci.example.com/kplan/engine, version: 0.1.24 }\n      schema: { version: 0.1.17 }\n      path: old\n"), 0o644)
	mods, refs, err := Scan([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) != 1 || mods[0].Kind != Platform || mods[0].Version != "1.0.0" {
		t.Errorf("modules = %+v", mods)
	}
	var got []string
	for _, r := range refs {
		got = append(got, fmt.Sprintf("%s %s %d", r, r.Source.Version, r.Line))
	}
	want := []string{"schema 0.2.0 7", "engine 0.2.0 6", "handler 'monitoring' 0.1.0 10", "schema 0.1.17 12", "engine 0.1.24 11"}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("references = %s\nwant         %s", strings.Join(got, ", "), strings.Join(want, ", "))
	}
}
