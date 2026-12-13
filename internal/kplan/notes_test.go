package kplan

import (
	"path/filepath"
	"testing"

	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/spec"
)

// The notes of run: version and source green where they are the lock file's, else yellow.
func TestRunNotesColors(t *testing.T) {
	specDir := t.TempDir()
	l := &lock.Lock{Entries: []lock.Entry{
		{Name: "packages", Source: spec.Source{Type: spec.Path, URL: ".."}},
		{Name: "platform", Source: spec.Source{Type: spec.OCI, URL: "ghcr.io/kplan-k8s/platform", Version: "0.1.4"}},
		{Name: "engine", Source: spec.Source{Type: spec.OCI, URL: "harbor.example.com/test/engine", Version: "0.1.11"}, Requested: "ghcr.io/kplan-k8s/engine"},
	}}
	n := &runNotes{colors: true, lock: l, specDir: specDir}
	const g, y, off = "\x1b[32m", "\x1b[33m", "\x1b[0m"
	for _, tc := range []struct {
		note sourceNote
		want string
	}{
		{sourceNote{Name: "engine", Label: "engine", Version: "0.1.12", Source: "/src/engine/engine", Via: "KPLAN_LOCAL", Named: "0.1.11", NamedBy: "the platform names"},
			"note: engine " + y + "0.1.12" + off + " from " + y + "/src/engine/engine" + off + " (KPLAN_LOCAL), the platform names 0.1.11"},
		{sourceNote{Name: "engine", Label: "engine", Version: "0.1.11", Source: "harbor.example.com/test/engine", Via: "CUSTOM_OCI"},
			"note: engine " + g + "0.1.11" + off + " from " + g + "harbor.example.com/test/engine" + off + " (CUSTOM_OCI)"},
		{sourceNote{Name: "platform", Label: "platform", Version: "0.1.4", Source: "/src/platform", Named: "0.1.4", NamedBy: "the spec has"},
			"note: platform " + g + "0.1.4" + off + " from " + y + "/src/platform" + off},
		// a path source of the lock, relative to the spec; no version there: the one named
		{sourceNote{Name: "packages", Label: "package shop", Version: "0.2.0", Source: filepath.Dir(specDir), Named: "0.1.0", NamedBy: "the spec has"},
			"note: package shop " + y + "0.2.0" + off + " from " + g + filepath.Dir(specDir) + off + ", the spec has 0.1.0"},
		// not in the lock: nothing named, no color for the version
		{sourceNote{Name: "schema", Label: "schema", Version: "0.1.4", Source: "/src/schema", Via: "KPLAN_LOCAL"},
			"note: schema 0.1.4 from " + y + "/src/schema" + off + " (KPLAN_LOCAL)"},
	} {
		if got := n.text(tc.note); got != tc.want {
			t.Errorf("got  %q\nwant %q", got, tc.want)
		}
	}
	// Without a lock file, the version is compared with the one named; without colors, plain.
	n = &runNotes{colors: true, specDir: specDir}
	if got, want := n.text(sourceNote{Name: "engine", Label: "engine", Version: "0.1.11", Source: "/e", Named: "0.1.11", NamedBy: "the platform names"}),
		"note: engine "+g+"0.1.11"+off+" from "+y+"/e"+off; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	n.colors = false
	if got := n.text(sourceNote{Name: "engine", Label: "engine", Version: "0.1.12", Source: "/e", Via: "KPLAN_LOCAL", Named: "0.1.11", NamedBy: "the platform names"}); got != "note: engine 0.1.12 from /e (KPLAN_LOCAL), the platform names 0.1.11" {
		t.Errorf("plain: %q", got)
	}
}
