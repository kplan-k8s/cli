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

// fakeKCLMetadata puts a kcl on PATH that prints the metadata of a package as JSON, after
// checking that the generated application imports packages.shop.
func fakeKCLMetadata(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\n" +
		"grep -q '^import packages.shop as pkg' \"$2\" || { echo \"bad main.k\" >&2; exit 1; }\n" +
		"[ \"$3 $4\" = '--format json' ] || { echo \"bad args $*\" >&2; exit 1; }\n" +
		`echo '{"metadata": {"name": "shop", "owner": "team-shop", "contact": "shop@example.com", "intendedStage": "prod",` +
		` "images": {"shop": {"repository": "example.com/shop", "tag": "v2.1.0-alpine", "releaseNotes": "https://example.com/shop/releases/v{version}?t={tag}"}, "cache": {"repository": "redis", "tag": "7"}},` +
		` "persistence": {"data": {"optional": false, "multiple": false, "size": "10Gi", "pattern": "database"}, "media": {"optional": true, "multiple": true}},` +
		` "customResourceHandlers": {"monitoring": {"version": "0.1.0", "url": "https://example.com/monitoring"}}}}'` + "\n"
	if err := os.WriteFile(filepath.Join(bin, "kcl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

const describedShop = `import schema

# An item of the shop's catalogue.
schema Item:
    price: float

# Settings of a shop instance,
# for its service owner.
schema ShopConfig(schema.InstanceConfig):
    # items by name
    items: {str: Item}
    currency: str = "CHF"

schema _Internal:
    x: int

metadata = schema.Metadata {
    name = "shop"
    owner = "team-shop"
}
`

func TestDescribeApplication(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	url, engineManifest := gitModules(t, true)
	fakeKCLMetadata(t)
	pkg, _ := gitModule(t, "0.1.0", map[string]string{
		"kplan.yaml":        header + "kind: KPlanPackage\nname: shop\ncategory: retail\nversion: 0.1.0\nspec:\n  schema:\n    version: 0.0.15\n",
		"shop.k":            describedShop,
		"shop_test.k":       "schema NotShown:\n    x: int\n",
		"engine/kplan.yaml": engineManifest,
	})
	top := checkoutOf(t, map[string]string{
		"kplan.yaml":     header + "kind: KPlan\nspec:\n  platform: { type: git, url: " + url["platform"] + ", version: 0.0.9 }\n",
		"web/kplan.yaml": header + "kind: KPlan\nspec:\n  package: { type: git, url: " + pkg + ", version: 0.1.0 }\n",
		"web/main.k":     "",
	})
	var out, errOut bytes.Buffer
	opts := DescribeOptions{Target: filepath.Join(top, "web"), Spec: "kplan.yaml", Lock: "kplan.lock.yaml",
		Log: diag.New(&errOut, false, false), Stderr: &errOut, Stdout: &out, Version: "v0.0.0-test"}
	if err := Describe(context.Background(), opts); err != nil {
		t.Fatalf("%v\n%s", err, errOut.String())
	}
	text := out.String()
	for _, want := range []string{
		"Package         retail/shop 0.1.0\n", "Source          git " + pkg + "\n", "Schema          0.0.15\n",
		"Owner           team-shop\n", "Contact         shop@example.com\n", "Intended stage  prod\n",
		"Images\n  cache        redis:7\n  shop         example.com/shop:v2.1.0-alpine\n               release notes https://example.com/shop/releases/v2.1.0?t=v2.1.0-alpine\n",
		"  data         size 10Gi, pattern database\n", "  media        several volumes (VolumeSet), optional\n",
		"  monitoring   0.1.0 (https://example.com/monitoring), not on the platform: ask your platform operator\n",
		"Configuration\n\n# Settings of a shop instance,\n# for its service owner.\nschema ShopConfig(schema.InstanceConfig):\n    # items by name\n",
		"\n\n# An item of the shop's catalogue.\nschema Item:\n    price: float\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"_Internal", "NotShown", "metadata = "} {
		if strings.Contains(text, unwanted) {
			t.Errorf("output has %q:\n%s", unwanted, text)
		}
	}
	// nothing written into the checkout
	if _, err := os.Stat(filepath.Join(top, "web", "kcl.mod")); !os.IsNotExist(err) {
		t.Errorf("kcl.mod written: %v", err)
	}

	// YAML
	out.Reset()
	opts.YAML = true
	if err := Describe(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"package:\n    name: shop\n    category: retail\n", "owner: team-shop", "customResourceHandlers:\n    - name: monitoring\n      version: 0.1.0\n", "persistence:\n    data:\n", "images:\n    cache:\n        image: redis:7\n    shop:\n        image: example.com/shop:v2.1.0-alpine\n        releaseNotes: https://example.com/shop/releases/v2.1.0?t=v2.1.0-alpine\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("yaml lacks %q:\n%s", want, out.String())
		}
	}
}

// A package without top-level metadata: a note, and the configuration.
func TestDescribeWithoutMetadata(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", t.TempDir())
	url, engineManifest := gitModules(t, true)
	fakeKCLMetadata(t)
	pkg, _ := gitModule(t, "0.1.0", map[string]string{
		"kplan.yaml":        header + "kind: KPlanPackage\nname: shop\nversion: 0.1.0\nspec:\n  schema:\n    version: 0.0.15\n",
		"shop.k":            strings.Split(describedShop, "metadata =")[0],
		"engine/kplan.yaml": engineManifest,
	})
	top := checkoutOf(t, map[string]string{
		"kplan.yaml": header + "kind: KPlan\nspec:\n  platform: { type: git, url: " + url["platform"] + ", version: 0.0.9 }\n  package: { type: git, url: " + pkg + ", version: 0.1.0 }\n",
	})
	var out, errOut bytes.Buffer
	err := Describe(context.Background(), DescribeOptions{Target: top, Spec: "kplan.yaml", Lock: "kplan.lock.yaml",
		Log: diag.New(&errOut, false, false), Stderr: &errOut, Stdout: &out})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "note: the package declares no metadata") || !strings.Contains(out.String(), "schema ShopConfig") || strings.Contains(out.String(), "Owner") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestReleaseNotes(t *testing.T) {
	for tag, want := range map[string]string{
		"2.0.22": "v2.0.22/2.0.22", "v5.6.1": "v5.6.1/v5.6.1", "release-1.9.0": "v1.9.0/release-1.9.0",
		"33.0.10-apache": "v33.0.10/33.0.10-apache", "latest": "vlatest/latest",
	} {
		if got := releaseNotes("v{version}/{tag}", tag); got != want {
			t.Errorf("%s: %s, want %s", tag, got, want)
		}
	}
}

func TestParsePackageRef(t *testing.T) {
	for ref, want := range map[string]spec.Source{
		"r.example.com/packages/retail/shop:1.2.0":  {Type: spec.OCI, URL: "r.example.com/packages/retail/shop", Version: "1.2.0"},
		"oci://r.example.com/shop:1.2.0-rc.1":       {Type: spec.OCI, URL: "r.example.com/shop", Version: "1.2.0-rc.1"},
		"r.example.com:5000/packages/shop:2.0.22.1": {Type: spec.OCI, URL: "r.example.com:5000/packages/shop", Version: "2.0.22.1"},
		"r.example.com:5000/packages/shop":          {},
		"shop:1.0":                                  {},
		"r.example.com/shop":                        {},
		"r.example.com/shop:":                       {},
	} {
		got, ok := parsePackageRef(ref)
		if ok != (want != spec.Source{}) || got != want {
			t.Errorf("%s: %+v, %v", ref, got, ok)
		}
	}
}

// A package reference takes the platform of the spec here or above, and ignores its lock.
func TestDescribeTargetReference(t *testing.T) {
	top := checkoutOf(t, map[string]string{
		"kplan.yaml":      header + "kind: KPlan\nspec:\n  platform: { type: oci, url: r.example.com/platform, version: 1.0.0 }\n",
		"apps/kplan.yaml": header + "kind: KPlan\nspec:\n  package: { type: oci, url: r.example.com/other, version: 2.0.0 }\n",
	})
	t.Chdir(filepath.Join(top, "apps"))
	opts := DescribeOptions{Target: "r.example.com/packages/shop:1.0.0", Spec: "kplan.yaml", Log: diag.New(&bytes.Buffer{}, false, false)}
	var run RunOptions
	app, specfile, _, state, err := describeTarget(opts, &run)
	if err != nil {
		t.Fatal(err)
	}
	if app.Package != (spec.Source{Type: spec.OCI, URL: "r.example.com/packages/shop", Version: "1.0.0"}) || app.Platform.URL != "r.example.com/platform" ||
		!run.NoLock || filepath.Base(filepath.Dir(state)) != "describe" || !strings.HasSuffix(specfile, filepath.Join("apps", "kplan.yaml")) {
		t.Errorf("app %+v, spec %s, state %s, run %+v", app, specfile, state, run)
	}

	// no spec, no --platform
	t.Chdir(t.TempDir())
	if _, _, _, _, err := describeTarget(opts, &run); err == nil || !strings.Contains(err.Error(), "--platform DIR") {
		t.Errorf("without a platform: %v", err)
	}
	opts.Platform = top
	if app, _, _, _, err := describeTarget(opts, &run); err != nil || app.Package.URL != "r.example.com/packages/shop" {
		t.Errorf("with --platform: %+v, %v", app, err)
	}
	opts.Target = "no such thing"
	if _, _, _, _, err := describeTarget(opts, &run); err == nil || !strings.Contains(err.Error(), "neither an application directory nor a package reference") {
		t.Errorf("bad target: %v", err)
	}
}

func TestWriteDescriptionColors(t *testing.T) {
	d := &Description{Package: DescribedPackage{Name: "shop", Version: "1.0.0", Source: "oci r/shop"},
		Handlers:      []DescribedHandler{{Name: "monitoring", Version: "0.1.0"}, {Name: "backup", Version: "1", Platform: "1.2"}},
		Configuration: "# settings\nschema ShopConfig(schema.InstanceConfig):\n    x: int", Notes: []string{"n"}}
	var plain, colored bytes.Buffer
	writeDescription(&plain, d, false)
	writeDescription(&colored, d, true)
	if strings.Contains(plain.String(), "\x1b[") {
		t.Errorf("colors without colors:\n%q", plain.String())
	}
	for _, want := range []string{"\x1b[1mPackage        \x1b[0m \x1b[32mshop\x1b[0m 1.0.0", "\x1b[33mnot on the platform: ask your platform operator\x1b[0m",
		"\x1b[32mon the platform: 1.2\x1b[0m", "\x1b[36m# settings\x1b[0m", "\x1b[1mschema ShopConfig(schema.InstanceConfig):\x1b[0m", "\x1b[33mnote:\x1b[0m n"} {
		if !strings.Contains(colored.String(), want) {
			t.Errorf("lacks %q:\n%q", want, colored.String())
		}
	}
}
