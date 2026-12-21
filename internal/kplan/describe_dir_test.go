package kplan

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
)

const describedPackageManifest = header + "kind: KPlanPackage\nname: shop\ncategory: retail\nversion: 0.1.0\nspec:\n  schema:\n    version: 0.1.17\n"

func TestPackageDirTarget(t *testing.T) {
	root := t.TempDir()
	files(t, root, map[string]string{
		"lib/shop/kplan.yaml": describedPackageManifest,
		"lib/shop/shop.k":     describedShop,
		"apps/web/kplan.yaml": header + "kind: KPlan\nspec: {}\n",
	})
	shop := filepath.Join(root, "lib", "shop")
	for target, want := range map[string]bool{
		shop:                                  true,
		filepath.Join(shop, "kplan.yaml"):     true,
		filepath.Join(root, "apps", "web"):    false,
		filepath.Join(shop, "shop.k"):         false,
		filepath.Join(root, "nowhere"):        false,
		"ghcr.io/example/packages/shop:1.0.0": false,
	} {
		if dir, ok := packageDirTarget(target); ok != want || (ok && dir != shop) {
			t.Errorf("%s: %q, %v; want %v", target, dir, ok, want)
		}
	}
}

// The platform comes from --platform or the application spec here or above; a package's
// own kplan.yaml above is none.
func TestDescribePackageDirTarget(t *testing.T) {
	root := checkoutOf(t, map[string]string{
		"lib/shop/kplan.yaml": describedPackageManifest,
		"apps/kplan.yaml":     header + "kind: KPlan\nspec:\n  platform: { type: oci, url: example.com/platforms/reference, version: 0.2.1 }\n",
	})
	shop := filepath.Join(root, "lib", "shop")
	opts := DescribeOptions{Spec: "kplan.yaml", Log: diag.New(io.Discard, false, false)}
	target := func(cwd string, platform string) (bool, string, *RunOptions) {
		t.Helper()
		t.Chdir(cwd)
		o, run := opts, &RunOptions{}
		o.Platform = platform
		app, specfile, _, _, err := describePackageDirTarget(o, run, shop)
		if err != nil {
			t.Fatal(err)
		}
		return app != nil, specfile, run
	}
	if ok, specfile, run := target(filepath.Join(root, "apps"), ""); !ok || specfile != filepath.Join(root, "apps", "kplan.yaml") || run.Package != shop || !run.NoLock {
		t.Errorf("from apps/: %v %s %+v", ok, specfile, run)
	}
	if ok, _, _ := target(shop, ""); ok {
		t.Error("the package's own kplan.yaml taken as the application spec")
	}
	if ok, _, _ := target(root, ""); ok {
		t.Error("a platform without --platform or an application spec")
	}
	if ok, _, _ := target(root, filepath.Join(root, "platform")); !ok {
		t.Error("--platform ignored")
	}
}

// Without a platform, what needs no evaluation is described when the metadata cannot be
// evaluated, with the reason.
func TestDescribeWithoutPlatformFallbacks(t *testing.T) {
	t.Setenv("KPLAN_SCHEMA_OCI", "127.0.0.1:1/kplan/schema") // nothing listens there
	root := t.TempDir()
	files(t, root, map[string]string{
		"shop/kplan.yaml":  describedPackageManifest,
		"shop/shop.k":      describedShop,
		"crs/kplan.yaml":   strings.Replace(describedPackageManifest, "name: shop", "name: crs", 1),
		"crs/crs.k":        "import crs\n" + describedShop,
		"plain/kplan.yaml": strings.Replace(describedPackageManifest, "name: shop", "name: plain", 1),
		"plain/plain.k":    "schema ConfigPlain:\n    x: int\n",
	})
	describe := func(dir string) string {
		t.Helper()
		var out bytes.Buffer
		err := Describe(context.Background(), DescribeOptions{Target: filepath.Join(root, dir), Spec: "kplan.yaml",
			Log: diag.New(io.Discard, false, false), Stderr: io.Discard, Stdout: &out})
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		return out.String()
	}
	t.Chdir(root)
	text := describe("shop")
	for _, want := range []string{"Package         retail/shop 0.1.0\n", "schema ShopConfig(schema.InstanceConfig):", "described without a platform", "evaluating the metadata failed: "} {
		if !strings.Contains(text, want) {
			t.Errorf("shop lacks %q:\n%s", want, text)
		}
	}
	if text := describe("crs"); !strings.Contains(text, "uses custom resource handlers (import crs)") {
		t.Errorf("crs:\n%s", text)
	}
	if text := describe("plain"); !strings.Contains(text, "declares no metadata") {
		t.Errorf("plain:\n%s", text)
	}
}

func TestEvalReason(t *testing.T) {
	kclOut := "command failed: kcl run /tmp/x/main.k --format json: exit status 1\nerror[E2G22]: TypeError\n" +
		" \x1b[1;38;5;12m-->\x1b[0m /tmp/x/main.k:5:5\n  |  \x1b[1;38;5;9m^\x1b[0m \x1b[1;38;5;9mattribute 'somethingNew' not found in 'module 'engine''\x1b[0m\n"
	if got := evalReason(errors.New(kclOut)); got != "attribute 'somethingNew' not found in 'module 'engine''" {
		t.Errorf("kcl's reason: %q", got)
	}
	if got := evalReason(errors.New("module 'schema': not found\ndetails")); got != "module 'schema': not found" {
		t.Errorf("other error: %q", got)
	}
}
