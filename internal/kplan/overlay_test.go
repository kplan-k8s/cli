package kplan

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/spec"
)

// renderApp renders app (relative to top) with the default spec and lock names.
func renderApp(t *testing.T, top, app string) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := Render(context.Background(), RenderOptions{
		Top: top, App: app, Spec: spec.ManifestFile, Lock: "kplan.lock.yaml",
		Log: diag.New(&errOut, false, false), Stderr: &errOut, Stdout: &out, Version: "v0.0.0-test",
	})
	return out.String(), err
}

// An overlay spec takes what it leaves out from the spec above: here one application
// uses another package library, another only sets its version.
func TestOverlaySpecs(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	url, engineManifest := gitModules(t, true)
	fakeKCL(t)
	library := func(x string) map[string]string {
		return map[string]string{
			"kcl.mod":           packageKclMod,
			"kplan.yaml":        header + "kind: KPlanPackage\nname: shop\nversion: 0.1.0\nspec:\n  schema:\n    version: 0.0.15\n",
			"shop.k":            "x = " + x + "\n",
			"engine/kplan.yaml": engineManifest,
		}
	}
	files := map[string]string{
		"apps/kplan.yaml":      header + "kind: KPlan\nspec:\n  package: { type: path, url: ../lib-a }\n  platform: { type: git, url: " + url["platform"] + ", version: 0.0.9 }\n",
		"apps/web/main.k":      "",
		"apps/team/kplan.yaml": header + "kind: KPlan\nspec:\n  package: { type: path, url: ../../lib-b }\n",
		"apps/team/web/main.k": "",
		"apps/same/kplan.yaml": header + "kind: KPlan\nspec: {}\n",
		"apps/same/web/main.k": "",
	}
	for lib, x := range map[string]string{"lib-a": "1", "lib-b": "3"} {
		for name, content := range library(x) {
			files[lib+"/"+name] = content
		}
	}
	top := checkoutOf(t, files)
	for _, dir := range []string{"apps", "apps/team", "apps/same"} {
		resolveIn(t, filepath.Join(top, dir, "kplan.yaml"), nil)
	}
	// the inherited path source, rebased onto the overlay's directory
	l := resolveIn(t, filepath.Join(top, "apps/same/kplan.yaml"), nil)
	if e, _ := l.Get(spec.ModulePackages); e.Source.URL != "../../lib-a" {
		t.Errorf("inherited package = %+v", e.Source)
	}
	for app, want := range map[string]string{"apps/web": "x = 1\n", "apps/team/web": "x = 3\n", "apps/same/web": "x = 1\n"} {
		out, err := renderApp(t, top, app)
		if err != nil {
			t.Fatalf("%s: %v", app, err)
		}
		if !strings.Contains(out, want) {
			t.Errorf("%s: output lacks %q:\n%s", app, want, out)
		}
	}

	// The spec above changes: the overlay that inherits from it needs a new resolve; the
	// one that sets its own package does not.
	os.WriteFile(filepath.Join(top, "apps/kplan.yaml"), []byte(strings.Replace(files["apps/kplan.yaml"], "../lib-a", "../lib-b", 1)), 0o644)
	if _, err := renderApp(t, top, "apps/same/web"); err == nil || !strings.Contains(err.Error(), "is not resolved for") ||
		!strings.Contains(err.Error(), "run 'kplan resolve") {
		t.Errorf("stale lock: err = %v", err)
	}
	if _, err := renderApp(t, top, "apps/team/web"); err != nil {
		t.Errorf("own package: %v", err)
	}
	resolveIn(t, filepath.Join(top, "apps/same/kplan.yaml"), nil)
	if out, err := renderApp(t, top, "apps/same/web"); err != nil || !strings.Contains(out, "x = 3\n") {
		t.Errorf("after resolve: %v\n%s", err, out)
	}
}
