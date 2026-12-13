package lock

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/spec"
)

var quiet = diag.New(io.Discard, false, false)

func sampleLock() *Lock {
	l := &Lock{}
	for _, name := range Required {
		l.Entries = append(l.Entries, Entry{Name: name, Role: RoleCore, Source: spec.Source{Type: spec.Git, URL: "https://h/" + name, Version: "0.0.86"}, Digest: "55a51548885410a8533bcb57140bf69334698e13"})
	}
	return &Lock{Entries: append(l.Entries,
		Entry{Name: "kubernetes", Role: RoleDependency, Source: spec.Source{Type: spec.OCI, URL: "ghcr.io/kcl-lang/kubernetes", Version: "1.30"}, Digest: "sha256:01"},
		Entry{Name: "monitoring", Role: RoleHandler, Source: spec.Source{Type: spec.OCI, URL: "r/monitoring", Version: "0.1.0"}, Digest: "sha256:03"},
		Entry{Name: "true", Role: RoleDependency, Source: spec.Source{Type: spec.Path, URL: "packages/x", Version: "1"}, Digest: "sha256:02"},
	)}
}

func TestWriteAndLoad(t *testing.T) {
	l := sampleLock()
	path := filepath.Join(t.TempDir(), "kplan.lock.yaml")
	var log bytes.Buffer
	if err := Write(path, l, diag.New(&log, true, false)); err != nil {
		t.Fatal(err)
	}
	if want := "Writing lockfile '" + path + "'\n"; log.String() != want {
		t.Errorf("verbose output = %q, want %q", log.String(), want)
	}
	data, _ := os.ReadFile(path)
	// A readable YAML document; versions that look like numbers are quoted.
	for _, want := range []string{"apiVersion: kplan.io/v1alpha1\nkind: KPlanLock\nspec:\n  schema:\n    role: core\n    type: git\n", "  monitoring:\n    role: handler\n", `    version: "1.30"`, "\n  \"true\":\n"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("lock lacks %q:\n%s", want, data)
		}
	}
	got, err := Load(path, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != len(l.Entries) {
		t.Fatalf("read %d entries, wrote %d", len(got.Entries), len(l.Entries))
	}
	for i := range l.Entries {
		if got.Entries[i] != l.Entries[i] {
			t.Errorf("entry %d: read %+v, wrote %+v", i, got.Entries[i], l.Entries[i])
		}
	}
}

// Versions are read as written, also from hand-edited locks.
func TestLoadKeepsVersionText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kplan.lock.yaml")
	data, _ := Marshal(sampleLock())
	os.WriteFile(path, bytes.Replace(data, []byte(`"1.30"`), []byte(`1.30`), 1), 0o644)
	l, err := Load(path, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if k, _ := l.Get("kubernetes"); k.Source.Version != "1.30" {
		t.Errorf("version = %q, want 1.30", k.Source.Version)
	}
}

func TestLoadErrors(t *testing.T) {
	const header = "apiVersion: kplan.io/v1alpha1\nkind: KPlanLock\n"
	entry := func(name string) string {
		return "  " + name + ":\n    type: oci\n    url: r/" + name + "\n    version: 1\n    digest: d\n"
	}
	required := entry("schema") + entry("packages") + entry("platform") + entry("engine")
	tests := []struct {
		name, content, want string
	}{
		{"not a mapping", "- a\n", "expected a YAML mapping"},
		{"wrong kind", "apiVersion: kplan.io/v1alpha1\nkind: KPlan\nspec: {}\n", "want apiVersion kplan.io/v1alpha1 and kind KPlanLock"},
		{"no engine", header + "spec:\n" + entry("schema") + entry("packages") + entry("platform"), "no entry for 'engine'"},
		{"empty spec", header + "spec:\n", "no entry for 'schema'"},
		{"name escapes workspace", header + "spec:\n" + required + entry("../escaped"), `invalid module name "../escaped"`},
		{"locked twice", header + "spec:\n" + required + entry("engine"), "locked twice"},
		{"digest missing", header + "spec:\n" + required + "  k:\n    type: oci\n    url: u\n    version: 1\n", "module 'k': digest missing"},
		{"unknown type", header + "spec:\n" + required + "  k:\n    type: ftp\n    url: u\n    version: 1\n    digest: d\n", `invalid source type "ftp"`},
		{"entry not a mapping", header + "spec:\n" + required + "  k: x\n", "module 'k'"},
		{"unknown role", header + "spec:\n" + required + "  k:\n    role: engine\n    type: oci\n    url: u\n    version: 1\n    digest: d\n", `module 'k': invalid role "engine"`},
		{"core role for a dependency", header + "spec:\n" + required + "  k:\n    role: core\n    type: oci\n    url: u\n    version: 1\n    digest: d\n", "module 'k': role core is only for schema, packages, platform, engine"},
		{"handler role for a core module", header + "spec:\n" + strings.Replace(required, "  engine:\n", "  engine:\n    role: handler\n", 1), "module 'engine': role handler for a core module; want core"},
		{"version not a scalar", header + "spec:\n" + required + "  k:\n    type: oci\n    url: u\n    version: [1]\n    digest: d\n", "version must be a scalar"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "kplan.lock.yaml")
			if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path, quiet)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml"), quiet); err == nil || !strings.Contains(err.Error(), "file not found") {
		t.Errorf("missing file: error = %v", err)
	}
}

func TestNames(t *testing.T) {
	l := sampleLock()
	if got := strings.Join(l.Names(RoleDependency), ","); got != "kubernetes,true" {
		t.Errorf("dependencies = %s", got)
	}
	if got := strings.Join(l.Names(RoleHandler), ","); got != "monitoring" {
		t.Errorf("handlers = %s", got)
	}
}

// Locks written before roles existed are read: core modules by name, everything
// else as dependency.
func TestLoadWithoutRoles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kplan.lock.yaml")
	data, _ := Marshal(sampleLock())
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "    role: ") {
			lines = append(lines, line)
		}
	}
	os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
	l, err := Load(path, quiet)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Entries {
		want := RoleDependency
		if slices.Contains(Required, e.Name) {
			want = RoleCore
		}
		if e.Role != want {
			t.Errorf("%s: role %s, want %s", e.Name, e.Role, want)
		}
	}
}

// Path sources have neither version nor digest; nothing empty is written.
func TestPathEntries(t *testing.T) {
	l := &Lock{Entries: []Entry{
		{Name: "schema", Role: RoleCore, Source: spec.Source{Type: spec.OCI, URL: "r/schema", Version: "1"}, Digest: "d"},
		{Name: "packages", Role: RoleCore, Source: spec.Source{Type: spec.Path, URL: ".."}},
		{Name: "platform", Role: RoleCore, Source: spec.Source{Type: spec.OCI, URL: "r/platform", Version: "1"}, Digest: "d"},
		{Name: "engine", Role: RoleCore, Source: spec.Source{Type: spec.Path, URL: "packages/engine", Version: "0.0.30"}},
	}}
	path := filepath.Join(t.TempDir(), "kplan.lock.yaml")
	if err := Write(path, l, quiet); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "  packages:\n    role: core\n    type: path\n    url: ..\n  platform:") {
		t.Errorf("lock file:\n%s", data)
	}
	got, err := Load(path, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := got.Get("engine"); e.Source.Version != "0.0.30" || e.Digest != "" {
		t.Errorf("engine = %+v", e)
	}
}

// The hash leaves the package out: locks differing only in it share the cached workspace.
func TestHashWithoutPackage(t *testing.T) {
	hash := func(l *Lock) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "kplan.lock.yaml")
		if err := Write(path, l, quiet); err != nil {
			t.Fatal(err)
		}
		got, err := Load(path, quiet)
		if err != nil {
			t.Fatal(err)
		}
		return got.Hash
	}
	a, b, c := sampleLock(), sampleLock(), sampleLock()
	i := slices.IndexFunc(b.Entries, func(e Entry) bool { return e.Name == spec.ModulePackages })
	b.Entries[i].Source.URL, b.Entries[i].Digest = "https://h/other", "0123"
	c.Entries[0].Digest = "0123" // the schema
	if hash(a) == "" || hash(a) != hash(b) {
		t.Errorf("another package changed the hash: %s, %s", hash(a), hash(b))
	}
	if hash(a) == hash(c) {
		t.Error("another schema did not change the hash")
	}
}
