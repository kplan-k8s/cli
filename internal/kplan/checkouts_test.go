package kplan

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/spec"
)

// files writes files below dir; a value "->target" is a symbolic link.
func files(t *testing.T, dir string, contents map[string]string) {
	t.Helper()
	for name, content := range contents {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if target, ok := strings.CutPrefix(content, "->"); ok {
			err = os.Symlink(target, p)
		} else {
			err = os.WriteFile(p, []byte(content), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func manifest(kind, rest string) string {
	return header + "kind: " + kind + "\n" + rest
}

func kclMod(name, version string) string {
	return "[package]\nname = \"" + name + "\"\nversion = \"" + version + "\"\n"
}

// wrapperLayout is a directory with checkouts as the wrapper has them, with the traps
// for auto: the engine's link to the schema, a platform build, packages in the engine's
// examples and in the platform's test instances.
func wrapperLayout(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files(t, root, map[string]string{
		"schema/kcl.mod":                              kclMod("schema", "0.1.4"),
		"schema/tests/kcl.mod":                        kclMod("schema_tests", "0.0.1"),
		"engine/engine/kplan.yaml":                    manifest(spec.KindEngine, "version: 0.1.10\n"),
		"engine/engine/kcl.mod":                       kclMod("engine", "0.1.10"),
		"engine/schema":                               "->../schema",
		"engine/examples/packages/hello/kplan.yaml":   manifest(spec.KindPackage, "name: hello\n"),
		"platform/kplan.yaml":                         manifest(spec.KindPlatform, "version: 0.1.3\n"),
		"platform/kcl.mod":                            kclMod("platform", "0.1.3"),
		"platform/build/kplan.yaml":                   manifest(spec.KindPlatform, "version: 0.1.3\n"),
		"platform/build/kcl.mod":                      kclMod("platform", "0.1.3"),
		"platform/apps/testpackages/hello/kplan.yaml": manifest(spec.KindPackage, "name: hello\n"),
		"package/hello/kplan.yaml":                    manifest(spec.KindPackage, "name: hello\ncategory: demo\n"),
		"packages/media/navidrome/kplan.yaml":         manifest(spec.KindPackage, "name: navidrome\ncategory: media\n"),
		"monitoring/kplan.yaml":                       manifest(spec.KindHandler, "version: 0.2.0\n"),
		"monitoring/kcl.mod":                          kclMod("monitoring", "0.2.0"),
		"apps/web/kplan.yaml":                         manifest(spec.KindKPlan, ""),
		".hidden/engine/kplan.yaml":                   manifest(spec.KindEngine, "version: 9\n"),
	})
	return root
}

func TestParseLocal(t *testing.T) {
	root := wrapperLayout(t)
	if c, err := ParseLocal("  "); c != nil || err != nil {
		t.Errorf("empty value: %v, %v", c, err)
	}
	c, err := ParseLocal("engine:" + filepath.Join(root, "engine") + ", schema:" + filepath.Join(root, "schema") +
		",platform:" + filepath.Join(root, "platform") + ",packages:" + filepath.Join(root, "package") +
		",packages:" + filepath.Join(root, "packages") + ",handlers:" + root + ",handlers:" + filepath.Join(root, "monitoring") + ",")
	if err != nil {
		t.Fatal(err)
	}
	if c.engine != filepath.Join(root, "engine", "engine") || c.schema != filepath.Join(root, "schema") || c.platform != filepath.Join(root, "platform") ||
		len(c.packages) != 2 || len(c.handlers) != 2 || c.auto != "" {
		t.Errorf("checkouts = %+v", c)
	}

	// ~ is the home directory, also after a comma; relative paths are relative to the
	// current directory.
	t.Setenv("HOME", root)
	t.Chdir(root)
	if c, err := ParseLocal("packages:~/package,packages:packages,auto:~"); err != nil || c.packages[0] != filepath.Join(root, "package") ||
		c.packages[1] != filepath.Join(root, "packages") || c.auto != root {
		t.Errorf("checkouts = %+v, %v", c, err)
	}

	for value, want := range map[string]string{
		"engine":                         "want <tag>:<path>",
		"engine:":                        "want <tag>:<path>",
		"engin:" + root:                  `unknown tag "engin"`,
		"auto:" + root + ",auto:" + root: "auto given twice",
		"engine:" + root + "/engine,engine:" + root + "/engine/engine": "engine given twice",
		"auto:" + root + "/missing":                                    "missing not found",
		"auto:" + root + "/schema/kcl.mod":                             "is not a directory",
		"engine:" + root + "/schema":                                   "no engine module in",
		"schema:" + root + "/platform":                                 "no schema module in",
		"platform:" + root + "/package":                                "no platform in",
		`engine:C:\src\engine`:                                         `C:\src\engine not found`, // split at the first ':' only
	} {
		if _, err := ParseLocal(value); err == nil || !strings.Contains(err.Error(), want) || !strings.HasPrefix(err.Error(), LocalEnv+": ") {
			t.Errorf("%s: error = %v, want %q", value, err, want)
		}
	}
}

func TestLocate(t *testing.T) {
	root := wrapperLayout(t)
	l, err := locate(root)
	if err != nil {
		t.Fatal(err)
	}
	in := func(names ...string) []string {
		var dirs []string
		for _, n := range names {
			dirs = append(dirs, filepath.Join(root, filepath.FromSlash(n)))
		}
		return dirs
	}
	if !slices.Equal(l.schemas, in("schema")) || !slices.Equal(l.engines, in("engine/engine")) ||
		!slices.Equal(l.platforms["platform"], in("platform")) || len(l.platforms) != 1 ||
		!slices.Equal(l.handlers["monitoring"], in("monitoring")) || !slices.Equal(l.libraries, in("package", "packages")) {
		t.Errorf("located = %+v", l)
	}

	c, err := ParseLocal("auto:" + root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		what string
		get  func() (string, error)
		want string
	}{
		{"schema", c.schemaDir, "schema"},
		{"engine", c.engineDir, "engine/engine"},
		{"platform", func() (string, error) { return c.platformDir("ghcr.io/kplan-k8s/platform") }, "platform"},
		{"platform by git", func() (string, error) { return c.platformDir("https://git.example.com/ops/platform.git") }, "platform"},
		{"other platform", func() (string, error) { return c.platformDir("ghcr.io/acme/platform-acme") }, ""},
		{"handler", func() (string, error) { return c.handlerDir("monitoring") }, "monitoring"},
		{"other handler", func() (string, error) { return c.handlerDir("backup") }, ""},
		{"package", func() (string, error) { return c.packageDir("ghcr.io/kplan-k8s/packages/demo/hello") }, "package/hello"},
		{"package in category", func() (string, error) { return c.packageDir("harbor.example.com/lib/media/navidrome") }, "packages/media/navidrome"},
		{"other package", func() (string, error) { return c.packageDir("ghcr.io/x/mosquitto") }, ""},
	} {
		got, err := tc.get()
		want := ""
		if tc.want != "" {
			want = filepath.Join(root, filepath.FromSlash(tc.want))
		}
		if err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", tc.what, got, err, want)
		}
	}

	// A second engine is an error for the engine only; one given with its tag wins.
	files(t, root, map[string]string{"engine-fix/engine/kplan.yaml": manifest(spec.KindEngine, "version: 0.1.11\n")})
	c, _ = ParseLocal("auto:" + root)
	if _, err := c.engineDir(); err == nil || !strings.Contains(err.Error(), "several engines") {
		t.Errorf("two engines: error = %v", err)
	}
	if dir, err := c.schemaDir(); err != nil || dir != filepath.Join(root, "schema") {
		t.Errorf("schema = %q, %v", dir, err)
	}
	c, _ = ParseLocal("auto:" + root + ",engine:" + filepath.Join(root, "engine-fix"))
	if dir, err := c.engineDir(); err != nil || dir != filepath.Join(root, "engine-fix", "engine") {
		t.Errorf("engine = %q, %v", dir, err)
	}

	// Handlers given with their tag: a directory with several, before auto's.
	other := t.TempDir()
	files(t, other, map[string]string{"monitoring/kplan.yaml": manifest(spec.KindHandler, "version: 0.3.0\n")})
	c, _ = ParseLocal("auto:" + root + ",handlers:" + other)
	if dir, err := c.handlerDir("monitoring"); err != nil || dir != filepath.Join(other, "monitoring") {
		t.Errorf("handler = %q, %v", dir, err)
	}
}

// A path source with an absolute directory is a checkout only in a run with checkouts:
// in a lock file or a manifest, it is refused as before.
func TestCheckoutOnlyWithLocal(t *testing.T) {
	src := t.TempDir()
	files(t, src, map[string]string{"kplan.yaml": manifest(spec.KindEngine, "version: 1\n"), "kcl.mod.lock": "stale"})
	for _, checkouts := range []*Checkouts{nil, {}} {
		m := newModules(t.TempDir(), filepath.Join(t.TempDir(), "kplan.yaml"), t.TempDir(), diag.New(io.Discard, false, false), io.Discard)
		m.checkouts = checkouts
		err := m.copyLocal(spec.ModuleEngine, spec.Source{Type: spec.Path, URL: src})
		if checkouts == nil {
			if err == nil || !strings.Contains(err.Error(), "must be relative") {
				t.Errorf("without checkouts: error = %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		// copied as published: without the checkout's lock file
		if data, err := os.ReadFile(filepath.Join(m.fetcher.Root, "engine", "kcl.mod.lock")); err != nil || len(data) != 0 {
			t.Errorf("kcl.mod.lock = %q, %v", data, err)
		}
		// the spec's own modules never come from an absolute directory
		if err := m.copyLocal(spec.ModulePlatform, spec.Source{Type: spec.Path, URL: src}); err == nil {
			t.Error("platform from an absolute directory accepted")
		}
	}
}

// A schema with its manifest (0.1.18 and later) and a platform with toolchains are found too.
func TestLocateManifests(t *testing.T) {
	root := t.TempDir()
	files(t, root, map[string]string{
		"schema/kcl.mod":      kclMod("schema", "0.1.18"),
		"schema/kplan.yaml":   manifest(spec.KindSchema, "version: 0.1.18\n"),
		"platform/kplan.yaml": "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.2.0\n",
		"platform/kcl.mod":    kclMod("platform", "0.2.0"),
	})
	l, err := locate(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.schemas, []string{filepath.Join(root, "schema")}) || !slices.Equal(l.platforms["platform"], []string{filepath.Join(root, "platform")}) {
		t.Errorf("located = %+v", l)
	}
}
