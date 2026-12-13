package spec

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/diag"
)

var quiet = diag.New(io.Discard, false, false)

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kplan.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const kplanDoc = `apiVersion: kplan.io/v1alpha1
kind: KPlan
spec:
  enforceLocks: true
  platform:
    type: oci
    url: oci.example.com/kplan/platform
    version: 0.0.9
  package:
    type: git
    url: https://git.example.com/repo/kplan-packages
    version: 0.0.86
`

const platformDoc = `apiVersion: kplan.io/v1alpha1
kind: KPlanPlatform
version: 0.0.9
spec:
  schema:
    version: 0.0.15
  engine:
    type: oci
    url: oci.example.com/kplan/engine
    version: 0.0.30
  handlers:
    monitoring:
      type: oci
      url: registry.com/sub/prmth
      version: 17.58.3
`

const engineDoc = `apiVersion: kplan.io/v1alpha1
kind: KPlanEngine
version: 0.0.30
spec:
  schema:
    version: 0.0.15
  dependencies:
    kubernetes:
      version: 1.30
    helm:
      version: "0.5.0"
    custom:
      type: git
      url: https://git.example.com/custom
      version: v1
    mirrored:
      url: registry.example.com/kcl/mirrored
      version: 2.0.0
`

func v(text string) Version { return Version(text) }

func TestLoadKPlan(t *testing.T) {
	var out bytes.Buffer
	k, err := LoadKPlan(writeFile(t, kplanDoc), diag.New(&out, true, false))
	if err != nil {
		t.Fatal(err)
	}
	want := KPlan{
		EnforceLocks: true,
		Package:      Source{Type: Git, URL: "https://git.example.com/repo/kplan-packages", Version: v("0.0.86")},
		Platform:     Source{Type: OCI, URL: "oci.example.com/kplan/platform", Version: v("0.0.9")},
	}
	if *k != want {
		t.Errorf("got %+v\nwant %+v", *k, want)
	}
	// Byte-identical to the Python implementation (compat/golden/resolve-verbose).
	if got := strings.SplitN(out.String(), "\n", 2)[1]; got != "        KPlanPackage '0.0.86'\n        KPlanPlatform '0.0.9'\n" {
		t.Errorf("verbose output = %q", out.String())
	}
}

func TestEnforceLocks(t *testing.T) {
	tests := []struct {
		line string
		want bool
	}{
		{"", true}, // absent means true
		{"  enforceLocks:\n", true},
		{"  enforceLocks: false\n", false},
		{"  enforceLocks: no\n", false}, // YAML 1.1, as PyYAML reads it
		{"  enforceLocks: True\n", true},
	}
	for _, tt := range tests {
		doc := strings.Replace(kplanDoc, "  enforceLocks: true\n", tt.line, 1)
		k, err := LoadKPlan(writeFile(t, doc), quiet)
		if err != nil {
			t.Errorf("%q: %v", tt.line, err)
		} else if k.EnforceLocks != tt.want {
			t.Errorf("%q: EnforceLocks = %v, want %v", tt.line, k.EnforceLocks, tt.want)
		}
	}
	doc := strings.Replace(kplanDoc, "enforceLocks: true", `enforceLocks: "false"`, 1)
	if _, err := LoadKPlan(writeFile(t, doc), quiet); err == nil || !strings.Contains(err.Error(), "cannot unmarshal !!str `false` into bool") {
		t.Errorf("quoted enforceLocks: error = %v", err)
	}
}

func TestLoadKPlanVersions(t *testing.T) {
	doc := strings.Replace(kplanDoc, "version: 0.0.86", "version: '1.30'", 1)
	k, err := LoadKPlan(writeFile(t, doc), quiet)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Version("1.30")); k.Package.Version != want {
		t.Errorf("quoted version = %+v, want %+v", k.Package.Version, want)
	}
}

func TestLoadPlatform(t *testing.T) {
	var out bytes.Buffer
	p, err := LoadPlatform(writeFile(t, platformDoc), diag.New(&out, true, false))
	if err != nil {
		t.Fatal(err)
	}
	h := []Dependency{
		{"monitoring", Source{Type: OCI, URL: "registry.com/sub/prmth", Version: v("17.58.3")}},
	}
	if len(p.Toolchains) != 1 || p.Listed {
		t.Fatalf("toolchains = %+v, listed %v", p.Toolchains, p.Listed)
	}
	want := Toolchain{
		Engine:   Source{Type: OCI, URL: "oci.example.com/kplan/engine", Version: v("0.0.30")},
		Schema:   Source{Type: OCI, URL: constants.DefaultSchemaOCI, Version: v("0.0.15")},
		Handlers: h,
	}
	tc := p.Toolchains[0]
	if tc.Engine != want.Engine {
		t.Errorf("got %+v\nwant %+v", tc, want)
	}
	if tc.Schema != want.Schema {
		t.Errorf("got %+v\nwant %+v", tc, want)
	}
	if len(tc.Handlers) != len(want.Handlers) {
		t.Fatalf("dependencies = %+v", tc.Handlers)
	}
	for i := range want.Handlers {
		if tc.Handlers[i] != want.Handlers[i] {
			t.Errorf("dependency %d = %+v, want %+v", i, tc.Handlers[i], want.Handlers[i])
		}
	}
	if want := "        KPlanEngine '0.0.30'\n        KPlanSchema '0.0.15'\n        monitoring '17.58.3'\n"; out.String() != want {
		t.Errorf("verbose output = %q, want %q", out.String(), want)
	}
}

// The default sources can be replaced through the environment, e.g. with a mirror.
func TestDefaultSourcesFromEnvironment(t *testing.T) {
	t.Setenv(constants.SchemaOCIEnv, "mirror.example.com/kplan/schema")
	t.Setenv(constants.SchemaGitEnv, "https://git.mirror.example.com/schema")
	t.Setenv(constants.KCLOCIEnv, "mirror.example.com/kcl")
	for schema, want := range map[string]string{"{version: 1}": "mirror.example.com/kplan/schema", "{version: 1, source: git}": "https://git.mirror.example.com/schema"} {
		p, err := LoadPlatform(writeFile(t, strings.Replace(platformDoc, "  schema:\n    version: 0.0.15\n", "  schema: "+schema+"\n", 1)), quiet)
		if err != nil || p.Toolchains[0].Schema.URL != want {
			t.Errorf("%s: %v, url %q, want %q", schema, err, p.Toolchains[0].Schema.URL, want)
		}
	}
	h, err := LoadHandler(writeFile(t, handlerDoc), quiet)
	if err != nil || len(h.Dependencies) != 1 || h.Dependencies[0].Source.URL != "mirror.example.com/kcl/k8s" {
		t.Errorf("handler dependencies: %v, %+v", err, h)
	}
}

func TestSchemaSourceDefaults(t *testing.T) {
	tests := []struct {
		schema string
		want   Source
	}{
		{"{version: 1}", Source{Type: OCI, URL: constants.DefaultSchemaOCI, Version: v("1")}},
		{"{version: 1, source: git}", Source{Type: Git, URL: constants.DefaultSchemaGit, Version: v("1")}},
		{"{version: 1, source: path}", Source{Type: Path, URL: "schema", Version: v("1")}},
		{"{version: 1, type: git, url: https://h/s}", Source{Type: Git, URL: "https://h/s", Version: v("1")}},
		// A url without a type is used with the default type.
		{"{version: 1, url: oci.example.com/my/schema}", Source{Type: OCI, URL: "oci.example.com/my/schema", Version: v("1")}},
		{"{version: 1, source: git, url: https://h/s}", Source{Type: Git, URL: "https://h/s", Version: v("1")}},
	}
	for _, tt := range tests {
		doc := strings.Replace(platformDoc, "  schema:\n    version: 0.0.15\n", "  schema: "+tt.schema+"\n", 1)
		p, err := LoadPlatform(writeFile(t, doc), quiet)
		if err != nil {
			t.Errorf("%s: %v", tt.schema, err)
			continue
		}
		if p.Toolchains[0].Schema != tt.want {
			t.Errorf("%s: got %+v, want %+v", tt.schema, p.Toolchains[0].Schema, tt.want)
		}
	}
}

func TestLoadEngine(t *testing.T) {
	var out bytes.Buffer
	e, err := LoadEngine(writeFile(t, engineDoc), diag.New(&out, true, false))
	if err != nil {
		t.Fatal(err)
	}
	want := []Dependency{
		{"kubernetes", Source{Type: OCI, URL: "ghcr.io/kcl-lang/kubernetes", Version: v("1.30")}},
		{"helm", Source{Type: OCI, URL: "ghcr.io/kcl-lang/helm", Version: Version("0.5.0")}},
		{"custom", Source{Type: Git, URL: "https://git.example.com/custom", Version: v("v1")}},
		// A url without a type: type oci with that url.
		{"mirrored", Source{Type: OCI, URL: "registry.example.com/kcl/mirrored", Version: v("2.0.0")}},
	}
	if len(e.Dependencies) != len(want) {
		t.Fatalf("dependencies = %+v", e.Dependencies)
	}
	for i := range want {
		if e.Dependencies[i] != want[i] {
			t.Errorf("dependency %d = %+v, want %+v", i, e.Dependencies[i], want[i])
		}
	}
	if want := "        kubernetes '1.30'\n        helm '0.5.0'\n        custom 'v1'\n        mirrored '2.0.0'\n"; out.String() != want {
		t.Errorf("verbose output = %q, want %q", out.String(), want)
	}
	if e.SchemaVersion != v("0.0.15") {
		t.Errorf("schema version = %q", e.SchemaVersion)
	}
	if e.HandlerAPIs != nil {
		t.Errorf("handler APIs = %v, want none", e.HandlerAPIs)
	}
	e, err = LoadEngine(writeFile(t, strings.Replace(engineDoc, "  dependencies:\n", "  handlerAPIs: [1, 2]\n  dependencies:\n", 1)), quiet)
	if err != nil || len(e.HandlerAPIs) != 2 || e.HandlerAPIs[0] != 1 || e.HandlerAPIs[1] != 2 {
		t.Errorf("handler APIs = %v, %v", e.HandlerAPIs, err)
	}
}

const handlerDoc = `apiVersion: kplan.io/v1alpha1
kind: KPlanHandler
version: 0.1.0
spec:
  schema:
    version: 0.0.15
  handlerAPI: 1
  schemas: [ServiceMonitor, PodMonitor]
  dependencies:
    k8s:
      version: "1.35"
`

func TestLoadHandler(t *testing.T) {
	h, err := LoadHandler(writeFile(t, handlerDoc), quiet)
	if err != nil {
		t.Fatal(err)
	}
	if h.Version != "0.1.0" || h.SchemaVersion != "0.0.15" || h.HandlerAPI != 1 || strings.Join(h.Schemas, ",") != "ServiceMonitor,PodMonitor" {
		t.Errorf("handler = %+v", *h)
	}
	want := Dependency{"k8s", Source{Type: OCI, URL: constants.DefaultKCLOCI + "/k8s", Version: "1.35"}}
	if len(h.Dependencies) != 1 || h.Dependencies[0] != want {
		t.Errorf("dependencies = %+v, want %+v", h.Dependencies, want)
	}
	// schemas and dependencies are optional
	h, err = LoadHandler(writeFile(t, strings.Split(handlerDoc, "  schemas:")[0]), quiet)
	if err != nil || len(h.Schemas) != 0 || len(h.Dependencies) != 0 {
		t.Errorf("minimal handler = %+v, %v", h, err)
	}
}

func TestLoadPackage(t *testing.T) {
	p, err := LoadPackage(writeFile(t, "apiVersion: kplan.io/v1alpha1\nversion: 0.0.86\nkind: KPlanPackage\nspec:\n  schema:\n    version: 0.0.15\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p.SchemaVersion != v("0.0.15") || p.Version != v("0.0.86") || p.Name != "" {
		t.Errorf("got %+v", *p)
	}
	p, err = LoadPackage(writeFile(t, "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nname: mosquitto\nversion: 0.1.0\nspec:\n  schema:\n    version: 0.1.1\n"))
	if err != nil || p.Name != "mosquitto" {
		t.Errorf("got %+v, %v", p, err)
	}
	for category, want := range map[string]string{"media": "", "geo-tracking": "", "a.b_c": "", "Media": "category", "home automation": "category", "media/video": "", "media//video": "category", "-x": "category"} {
		p, err := LoadPackage(writeFile(t, "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nname: navidrome\ncategory: "+category+"\nversion: 0.1.0\nspec:\n  schema:\n    version: 0.1.1\n"))
		switch {
		case want == "" && (err != nil || p.Category != category):
			t.Errorf("category %q: %+v, %v", category, p, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), "category:")):
			t.Errorf("category %q: error = %v", category, err)
		}
	}
	_, err = LoadPackage(writeFile(t, "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nname: my-app\nversion: 0.1.0\nspec:\n  schema:\n    version: 0.1.1\n"))
	if err == nil || !strings.Contains(err.Error(), "name: invalid module name") {
		t.Errorf("name my-app: %v", err)
	}
}

func TestErrors(t *testing.T) {
	r := strings.Replace
	tests := []struct {
		name string
		load func(string) error
		doc  string
		want string
	}{
		{"kplan wrong kind", loadKPlan, r(kplanDoc, "kind: KPlan", "kind: Wrong", 1), "want apiVersion kplan.io/v1alpha1 and kind KPlan"},
		{"kplan wrong apiVersion", loadKPlan, r(kplanDoc, "v1alpha1", "v1", 1), "want apiVersion"},
		{"kplan not a mapping", loadKPlan, "- a\n", "expected a YAML mapping"},
		{"kplan empty", loadKPlan, "", "want apiVersion"},
		{"platform type invalid", loadKPlan, r(kplanDoc, "type: oci", "type: ftp", 1), `platform: invalid source type "ftp"`},
		{"platform url missing", loadKPlan, r(kplanDoc, "    url: oci.example.com/kplan/platform\n", "", 1), "url missing for platform"},
		{"platform version missing", loadKPlan, r(kplanDoc, "version: 0.0.9", "version:", 1), "version missing for platform"},
		{"package type missing", loadKPlan, r(kplanDoc, "    type: git\n", "", 1), "package: source type missing"},
		{"package section missing", loadKPlan, r(kplanDoc, "  package:\n", "  other:\n", 1), "missing spec for package"},
		{"version is a mapping", loadKPlan, r(kplanDoc, "version: 0.0.86", "version: {a: 1}", 1), "version must be a scalar"},
		{"missing schema version", loadPlatform, r(platformDoc, "    version: 0.0.15\n", "", 1), "schema version missing"},
		{"missing manifest version", loadPlatform, r(platformDoc, "version: 0.0.9\n", "", 1), "version missing"},
		{"engine without type", loadPlatform, r(platformDoc, "    type: oci\n", "", 1), "engine: source type missing"},
		{"engine section missing", loadPlatform, r(platformDoc, "  engine:\n", "  x:\n", 1), "missing spec for engine"},
		{"schema source invalid", loadPlatform, r(platformDoc, "    version: 0.0.15\n", "    version: 0.0.15\n    source: ftp\n", 1), `schema: invalid source type "ftp"`},
		{"engine schema version missing", loadEngine, r(engineDoc, "  schema:\n    version: 0.0.15\n", "", 1), "schema version missing"},
		{"reserved dependency", loadEngine, r(engineDoc, "    helm:", "    schema:", 1), "reserved name used for dependency 'schema'"},
		{"reserved crs", loadEngine, r(engineDoc, "    helm:", "    crs:", 1), "reserved name used for dependency 'crs'"},
		{"reserved handler name", loadPlatform, r(platformDoc, "    monitoring:", "    crs:", 1), "reserved name used for dependency 'crs'"},
		{"reserved app", loadEngine, r(engineDoc, "    helm:", "    app:", 1), "reserved name used for dependency 'app'"},
		{"dependency escapes workspace", loadEngine, r(engineDoc, "    helm:", "    ../x:", 1), `invalid module name "../x"`},
		{"dependency without spec", loadEngine, r(engineDoc, "    helm:\n      version: \"0.5.0\"\n", "    helm:\n", 1), "missing spec for helm"},
		{"handlers not a mapping", loadPlatform, r(platformDoc, "  handlers:\n", "  handlers: [a]\n  x:\n", 1), "handlers must be a mapping"},
		{"handler url missing", loadPlatform, r(platformDoc, "      url: registry.com/sub/prmth\n", "", 1), "url missing for monitoring"},
		{"handler version missing", loadPlatform, r(platformDoc, "      version: 17.58.3\n", "", 1), "version missing for monitoring"},
		{"handler twice", loadPlatform, platformDoc + "    monitoring:\n      url: x\n      version: 1\n", "dependency 'monitoring' defined twice"},
		{"handler name not importable", loadPlatform, r(platformDoc, "    monitoring:", "    kube-mon:", 1), `invalid module name "kube-mon": use letters, digits and '_'`},
		{"handler name a keyword", loadPlatform, r(platformDoc, "    monitoring:", "    lambda:", 1), `invalid handler name "lambda": a KCL keyword`},
		{"handler wrong kind", loadHandler, r(handlerDoc, "KPlanHandler", "KPlanEngine", 1), "kind KPlanHandler"},
		{"handler schema version missing", loadHandler, r(handlerDoc, "  schema:\n    version: 0.0.15\n", "", 1), "schema version missing"},
		{"handlerAPI missing", loadHandler, r(handlerDoc, "  handlerAPI: 1\n", "", 1), "handlerAPI missing"},
		{"handlerAPI zero", loadHandler, r(handlerDoc, "handlerAPI: 1", "handlerAPI: 0", 1), "handlerAPI must be a positive integer, got 0"},
		{"handlerAPI not a number", loadHandler, r(handlerDoc, "handlerAPI: 1", "handlerAPI: one", 1), "cannot unmarshal"},
		{"schema name invalid", loadHandler, r(handlerDoc, "[ServiceMonitor, PodMonitor]", "[Service-Monitor]", 1), `invalid schema name "Service-Monitor"`},
		{"schema twice", loadHandler, r(handlerDoc, "[ServiceMonitor, PodMonitor]", "[ServiceMonitor, ServiceMonitor]", 1), "schema 'ServiceMonitor' listed twice"},
		{"handler dependency reserved", loadHandler, r(handlerDoc, "    k8s:", "    engine:", 1), "reserved name used for dependency 'engine'"},
		{"handlerAPIs zero", loadEngine, r(engineDoc, "  dependencies:\n", "  handlerAPIs: [0]\n  dependencies:\n", 1), "handlerAPIs must be positive integers, got 0"},
		{"handlerAPIs not a list", loadEngine, r(engineDoc, "  dependencies:\n", "  handlerAPIs: 1\n  dependencies:\n", 1), "cannot unmarshal"},
		{"dependencies not a mapping", loadEngine, r(engineDoc, "  dependencies:\n", "  dependencies: [a]\n  x:\n", 1), "dependencies must be a mapping"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.load(writeFile(t, tt.doc))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
	if _, err := LoadKPlan(filepath.Join(t.TempDir(), "kplan.yaml"), quiet); err == nil || !strings.Contains(err.Error(), "file not found") {
		t.Errorf("missing file: error = %v", err)
	}
}

func loadKPlan(p string) error    { _, err := LoadKPlan(p, quiet); return err }
func loadPlatform(p string) error { _, err := LoadPlatform(p, quiet); return err }
func loadEngine(p string) error   { _, err := LoadEngine(p, quiet); return err }
func loadHandler(p string) error  { _, err := LoadHandler(p, quiet); return err }

func TestValidateModuleName(t *testing.T) {
	for _, ok := range []string{"kubernetes", "k8s", "my_mod", "_x", "A1", strings.Repeat("a", 63)} {
		if err := ValidateModuleName(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "../x", "a/b", `a\b`, "-x", "my-mod", "1a", "a.b", "a b", "a\"b", "ü", strings.Repeat("a", 64)} {
		if err := ValidateModuleName(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCheckHandlerNames(t *testing.T) {
	deps := []Dependency{{Name: "k8s"}, {Name: "helm"}}
	if err := CheckHandlerNames("p", []Dependency{{Name: "monitoring"}}, deps); err != nil {
		t.Errorf("unexpected error %v", err)
	}
	err := CheckHandlerNames("p", []Dependency{{Name: "monitoring"}, {Name: "helm"}}, deps)
	if err == nil || err.Error() != "p: handler 'helm' has the name of an engine dependency; rename the handler" {
		t.Errorf("error = %v", err)
	}
}

func TestLoadKPlanOverlay(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("kplan.yaml", `apiVersion: kplan.io/v1alpha1
kind: KPlan
spec:
  enforceLocks: false
  package: { type: oci, url: oci.example.com/team/packages, version: 1.4.0 }
  platform: { type: path, url: platform }
`)
	vendor := write("apps/vendor-x/kplan.yaml", `apiVersion: kplan.io/v1alpha1
kind: KPlan
spec:
  package: { type: oci, url: oci.vendor-x.com/packages, version: 0.3.0 }
`)
	k, err := LoadKPlanIn(vendor, root, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if k.Package.URL != "oci.vendor-x.com/packages" || k.Package.Version != "0.3.0" {
		t.Errorf("package = %+v", k.Package)
	}
	// inherited: the path source rebased onto the overlay's directory
	if k.Platform != (Source{Type: Path, URL: "../../platform"}) || k.EnforceLocks {
		t.Errorf("inherited: %+v", k)
	}
	// the same, with the overlay's path relative to the working directory
	t.Chdir(root)
	if k, err := LoadKPlanIn(filepath.Join("apps", "vendor-x", "kplan.yaml"), root, quiet); err != nil || k.Platform != (Source{Type: Path, URL: "../../platform"}) {
		t.Errorf("relative overlay: %+v, %v", k, err)
	}
	// on its own, the overlay is incomplete
	if _, err := LoadKPlan(vendor, quiet); err == nil || !strings.Contains(err.Error(), "missing spec for platform") {
		t.Errorf("without top: err = %v", err)
	}
	// top limits the specs above
	if _, err := LoadKPlanIn(vendor, filepath.Join(root, "apps"), quiet); err == nil || !strings.Contains(err.Error(), "missing spec for platform") {
		t.Errorf("top apps: err = %v", err)
	}

	// a manifest of another kind ends the specs above: test instances of a module
	write("pkg/kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nversion: 0.1.0\nspec: { schema: { version: 0.1.0 } }\n")
	test := write("pkg/apps/kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  package: { type: path, url: .. }\n")
	if _, err := LoadKPlanIn(test, root, quiet); err == nil || !strings.Contains(err.Error(), "missing spec for platform") {
		t.Errorf("below a module: err = %v", err)
	}
	// nothing in between: the missing setting is named with the specs searched
	write("apps/kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec: {}\n")
	empty := write("other/kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec: {}\n")
	os.Remove(filepath.Join(root, "kplan.yaml"))
	if _, err := LoadKPlanIn(empty, root, quiet); err == nil || !strings.Contains(err.Error(), "missing spec for package") {
		t.Errorf("nothing: err = %v", err)
	}
	if _, err := LoadKPlanIn(vendor, root, quiet); err == nil || !strings.Contains(err.Error(), "missing spec for platform (nor in "+filepath.Join(root, "apps", "kplan.yaml")+")") {
		t.Errorf("chain in message: err = %v", err)
	}
}

// An application spec has no version, neither itself nor a spec above it.
func TestKPlanVersion(t *testing.T) {
	root := t.TempDir()
	top := writeFileAt(t, root, "kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nversion: 1.0.0\nspec:\n  platform: { type: oci, url: oci.example.com/platform, version: 1.0.0 }\n")
	app := writeFileAt(t, root, "app/kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  package: { type: oci, url: oci.example.com/packages/app, version: 1.0.0 }\n")
	if _, err := LoadKPlanIn(app, root, quiet); err == nil || !strings.Contains(err.Error(), top+": version: an application spec has none") {
		t.Errorf("err = %v", err)
	}
}

// A spec without a package, nor one above, is a base for the specs below.
func TestIsBase(t *testing.T) {
	root := t.TempDir()
	top := writeFileAt(t, root, "kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  platform: { type: oci, url: oci.example.com/platform, version: 1.0.0 }\n")
	team := writeFileAt(t, root, "team/kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  platform: { type: oci, url: oci.example.com/platform-b, version: 1.0.0 }\n")
	app := writeFileAt(t, root, "team/app/kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  package: { type: oci, url: oci.example.com/packages/app, version: 1.0.0 }\n")
	for path, want := range map[string]bool{top: true, team: true, app: false} {
		if got, err := IsBase(path, root); err != nil || got != want {
			t.Errorf("IsBase(%s) = %v, %v; want %v", path, got, err, want)
		}
	}
	// a package above: an overlay, not a base
	writeFileAt(t, root, "kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n  package: { type: oci, url: oci.example.com/packages/app, version: 1.0.0 }\n")
	if got, err := IsBase(team, root); err != nil || got {
		t.Errorf("IsBase(team) below a package = %v, %v", got, err)
	}
}

func TestRenovateWarnings(t *testing.T) {
	tests := []struct {
		spec string
		want []string // parts of the warnings, one per warning
	}{
		{"  package: { type: oci, url: r.example.com/packages/app, version: 1.0.0 }\n  platform: { type: oci, url: r.example.com/platform, version: 2.0 }\n", nil},
		{"  package: { type: path, url: .. }\n", nil},
		{"  package: { type: git, url: https://git.example.com/app, version: 1.0.0 }\n", nil},
		{"  package: { url: r.example.com/packages/app, type: oci, version: 1.0.0 }\n", []string{"package: Renovate does not find this version"}},
		{"  package: { type: oci, url: r.example.com/packages/app, version: \"1.0.0\" }\n", []string{"package:"}},
		{"  package:\n    type: oci\n    url: r.example.com/packages/app\n    version: 1.0.0\n  platform:\n    type: oci\n    url: r.example.com/platform\n    version: 2.0\n",
			[]string{"package:", "platform: Renovate does not find this version; write it on one line as { type: oci, url: r.example.com/platform, version: 2.0 }"}},
	}
	for _, tt := range tests {
		path := writeFile(t, "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec:\n"+tt.spec)
		got, err := RenovateWarnings(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(tt.want) {
			t.Errorf("%q: warnings %q, want %d", tt.spec, got, len(tt.want))
			continue
		}
		for i, w := range tt.want {
			if !strings.Contains(got[i], w) {
				t.Errorf("%q: warning %q lacks %q", tt.spec, got[i], w)
			}
		}
	}
}

func writeFileAt(t *testing.T, root, name, content string) string {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadSchema(t *testing.T) {
	if _, ok, err := LoadSchema(filepath.Join(t.TempDir(), "kplan.yaml")); ok || err != nil {
		t.Errorf("no manifest: ok %v, error %v", ok, err)
	}
	doc := "apiVersion: kplan.io/v1alpha1\nkind: KPlanSchema\nversion: 0.2.3\nspec:\n  compatible:\n    packages: 0.1.0\n    settings: 0.2.0\n"
	s, ok, err := LoadSchema(writeFile(t, doc))
	if err != nil || !ok || *s != (Schema{Version: "0.2.3", Packages: "0.1.0", Settings: "0.2.0"}) {
		t.Errorf("got %+v, %v, %v", s, ok, err)
	}
	for _, tt := range []struct{ from, to, want string }{
		{"    settings: 0.2.0\n", "    settings: 0.2.4\n", "compatible.settings 0.2.4 is newer than the schema (0.2.3)"},
		{"    packages: 0.1.0\n", "", "compatible.packages missing"},
		{"kind: KPlanSchema", "kind: KPlanEngine", "want apiVersion kplan.io/v1alpha1 and kind KPlanSchema"},
	} {
		if _, _, err := LoadSchema(writeFile(t, strings.Replace(doc, tt.from, tt.to, 1))); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: error = %v, want %q", tt.to, err, tt.want)
		}
	}
}

func TestLoadPlatformToolchains(t *testing.T) {
	doc := "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.3.0\nspec:\n  toolchains:\n" +
		"    - engine: { type: oci, url: example.com/engine, version: 0.2.0 }\n      schema: { version: 0.2.0 }\n      path: ./settings/new/\n" +
		"      handlers:\n        monitoring: { type: oci, url: example.com/monitoring, version: 0.1.0 }\n" +
		"      dependencies:\n        shared: { url: lib/shared }\n" +
		"    - engine: { type: oci, url: example.com/engine, version: 0.1.24 }\n      schema: { version: 0.1.17 }\n      path: .\n"
	p, err := LoadPlatform(writeFile(t, doc), quiet)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Listed || p.Version != "0.3.0" || len(p.Toolchains) != 2 {
		t.Fatalf("got %+v", p)
	}
	tc := p.Toolchains[0]
	if tc.Path != "settings/new" || tc.Schema.URL != constants.SchemaOCI() || len(tc.Handlers) != 1 ||
		len(tc.Dependencies) != 1 || tc.Dependencies[0] != (Dependency{"shared", Source{Type: Path, URL: "lib/shared"}}) {
		t.Errorf("toolchain 1 = %+v", tc)
	}
	if p.Toolchains[1].Path != "" {
		t.Errorf("toolchain 2: path %q, want the platform's directory", p.Toolchains[1].Path)
	}
	for _, tt := range []struct{ from, to, want string }{
		{"  toolchains:\n", "  toolchains: []\n  x:\n", "toolchains missing"},
		{"      path: .\n", "      path: /etc\n", "toolchain 2: path \"/etc\" must be a directory inside the platform"},
		{"      path: .\n", "", "toolchain 2: path missing"},
		{"shared: { url: lib/shared }", "shared: { type: git, url: x, version: 1 }", "only modules inside the platform (type path) are allowed, not git"},
		{"shared: { url: lib/shared }", "monitoring: { url: lib/shared }", "dependency 'monitoring' has the name of a handler"},
		{"shared: { url: lib/shared }", "engine: { url: lib/shared }", "reserved name used for dependency 'engine'"},
		{"      schema: { version: 0.1.17 }\n", "", "toolchain 2: schema version missing"},
	} {
		if _, err := LoadPlatform(writeFile(t, strings.Replace(doc, tt.from, tt.to, 1)), quiet); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: error = %v, want %q", tt.to, err, tt.want)
		}
	}
	// v1alpha1: one toolchain, without path and dependencies
	if _, err := LoadPlatform(writeFile(t, strings.Replace(platformDoc, "spec:\n", "spec:\n  path: x\n", 1)), quiet); err == nil || !strings.Contains(err.Error(), "path and dependencies are for toolchains") {
		t.Errorf("v1alpha1 with path: error = %v", err)
	}
}

func TestCompareVersions(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
	}{{"0.1.17", "0.1.9", 1}, {"0.2", "0.2.0", 0}, {"v1.0.0", "0.9", 1}, {"0.1.0", "latest", -1}} {
		if got := CompareVersions(tt.a, tt.b); got != tt.want {
			t.Errorf("CompareVersions(%s, %s) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestPackageCategory(t *testing.T) {
	for category, ok := range map[string]bool{
		"media": true, "user-apps/content-management": true, "a.b_c": true,
		"Media": false, "/media": false, "media/": false, "a//b": false, "a/-b": false,
	} {
		_, err := LoadPackage(writeFile(t, "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\ncategory: "+category+"\nversion: 1\nspec:\n  schema:\n    version: 0.1.18\n"))
		if (err == nil) != ok {
			t.Errorf("category %q: error %v", category, err)
		}
	}
	for _, tt := range []struct {
		parent, category string
		want             bool
	}{
		{"ghcr.io/kplan-k8s/packages/user-apps/media", "user-apps/media", true},
		{"ghcr.io/kplan-k8s/packages/user-apps/media", "media", true},
		{"ghcr.io/kplan-k8s/packages/infrastructure/media", "user-apps/media", false},
		{"ghcr.io/kplan-k8s/packages/multimedia", "media", false},
	} {
		if got := CategoryOf(tt.parent, tt.category); got != tt.want {
			t.Errorf("CategoryOf(%s, %s) = %v", tt.parent, tt.category, got)
		}
	}
}
