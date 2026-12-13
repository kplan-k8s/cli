package kclmod

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kplan-k8s/cli/internal/constants"
)

// The engine's kcl.mod, under common parent.
const engineModCommon = `[package]
name = "engine"
edition = "v` + constants.DefaultKCLEdition + `"
version = "0.0.30"

[dependencies]
schema = { path = "../schema" }
kubernetes = { path = "../kubernetes" }
helm = { path = "../helm" }
`

// The engine's kcl.mod, with cachedir.
const engineModCache = `[package]
name = "engine"
edition = "v` + constants.DefaultKCLEdition + `"
version = "0.0.30"

[dependencies]
schema = { path = "../../tmp/cache/abcd/schema" }
kubernetes = { path = "../../tmp/cache/abcd/kubernetes" }
helm = { path = "../../tmp/cache/abcd/helm" }
`

func TestFormatBasic(t *testing.T) {
	if got := Format("engine", "0.0.30", "", []string{"schema", "kubernetes", "helm"}); got != engineModCommon {
		t.Errorf("got:\n%s\nwant:\n%s", got, engineModCommon)
	}
}

func TestFormatCachedPath(t *testing.T) {
	if got := Format("engine", "0.0.30", "../../tmp/cache/abcd", []string{"schema", "kubernetes", "helm"}); got != engineModCache {
		t.Errorf("got:\n%s\nwant:\n%s", got, engineModCache)
	}
}

func TestFormatEscapes(t *testing.T) {
	got := Format("x", "1\"\n[evil]\\", "", []string{"a.b"})
	want := "[package]\nname = \"x\"\nedition = \"v" + constants.DefaultKCLEdition + "\"\nversion = \"1\\\"\\n[evil]\\\\\"\n\n[dependencies]\n\"a.b\" = { path = \"../a.b\" }\n"
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, "engine", "0.0.30", "", []string{"schema", "kubernetes", "helm"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "kcl.mod")); string(b) != engineModCommon {
		t.Errorf("file content:\n%s", b)
	}
}

func TestFormatComment(t *testing.T) {
	got := FormatComment("Generated.\n\nEdit kplan.yaml.", "mosquitto", "0.1.0", []Dep{
		{Name: "engine", OCI: "oci://ghcr.io/kplan-k8s/engine", Tag: "0.1.1"},
		{Name: "schema", Git: "https://github.com/kplan-k8s/schema", Tag: "0.1.1"},
		{Name: "crs", Path: "apps/crs"},
	})
	want := `# Generated.
#
# Edit kplan.yaml.
[package]
name = "mosquitto"
edition = "v` + constants.DefaultKCLEdition + `"
version = "0.1.0"

[dependencies]
engine = { oci = "oci://ghcr.io/kplan-k8s/engine", tag = "0.1.1" }
schema = { git = "https://github.com/kplan-k8s/schema", tag = "0.1.1" }
crs = { path = "apps/crs" }
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
