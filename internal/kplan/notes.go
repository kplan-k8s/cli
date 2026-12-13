package kplan

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/spec"
)

// sourceNote is a note of run about a module it takes from elsewhere than the spec or a
// manifest names: a local checkout (an option, KPLAN_LOCAL) or CUSTOM_OCI. As text:
// "note: <label> <version> from <source> (<via>), <named by> <named>".
type sourceNote struct {
	Name    string `json:"name"`            // the module, as in the lock
	Label   string `json:"label"`           // e.g. "package retail/shop", "engine"
	Version string `json:"version"`         // the version taken
	Source  string `json:"source"`          // where from: a directory or a URL
	Via     string `json:"via,omitempty"`   // e.g. KPLAN_LOCAL, CUSTOM_OCI
	Named   string `json:"named,omitempty"` // the version the spec or manifest names
	NamedBy string `json:"namedBy,omitempty"`
}

// runNotes prints the notes of a run to w, on a terminal with the version and the
// source green where they are those of the lock file next to the spec, else yellow.
type runNotes struct {
	w       io.Writer
	colors  bool
	lock    *lock.Lock // the lock file, also one not current; nil without
	specDir string
}

// newRunNotes returns the printer of the notes of a run of the spec in specDir with the
// lock file lockfile (which need not exist).
func newRunNotes(w io.Writer, colors bool, specDir, lockfile string) *runNotes {
	n := &runNotes{w: w, colors: colors, specDir: specDir}
	if _, err := os.Stat(lockfile); err == nil {
		n.lock, _ = lock.Load(lockfile, diag.New(io.Discard, false, false))
	}
	return n
}

func (n *runNotes) print(note sourceNote) {
	if n == nil || n.w == nil {
		return
	}
	fmt.Fprintln(n.w, n.text(note))
}

// text returns the note as printed.
func (n *runNotes) text(note sourceNote) string {
	versionColor, sourceColor := n.compare(note)
	s := fmt.Sprintf("note: %s %s from %s", note.Label,
		diag.Paint(n.colors, versionColor, note.Version), diag.Paint(n.colors, sourceColor, diag.Redact(note.Source)))
	if note.Via != "" {
		s += " (" + note.Via + ")"
	}
	if note.Named != "" && note.Named != note.Version {
		s += fmt.Sprintf(", %s %s", note.NamedBy, note.Named)
	}
	return s
}

// compare returns the colors of the version and the source of a note: green where they
// are the lock entry's, yellow where they differ. Without a lock entry, the version is
// compared with the one named (none: no color), and the source is yellow.
func (n *runNotes) compare(note sourceNote) (version, source string) {
	color := func(same bool) string {
		if same {
			return diag.Green
		}
		return diag.Yellow
	}
	var e lock.Entry
	found := false
	if n.lock != nil {
		e, found = n.lock.Get(note.Name)
	}
	switch {
	case found && e.Source.Version != "":
		version = color(string(e.Source.Version) == note.Version)
	case note.Named != "":
		version = color(note.Named == note.Version)
	}
	if !found {
		return version, diag.Yellow
	}
	locked := e.Source.URL
	if e.Source.Type == spec.Path && namedBySpec(e.Name) && !filepath.IsAbs(locked) {
		locked = filepath.Join(n.specDir, filepath.FromSlash(locked))
	}
	return version, color(filepath.Clean(locked) == filepath.Clean(note.Source) || locked == note.Source)
}

// The notes of a resolve of run, kept in its state directory for the runs that reuse it.
func writeNotes(path string, notes []sourceNote) error {
	data, err := json.Marshal(notes)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func readNotes(path string) []sourceNote {
	var notes []sourceNote
	if data, err := os.ReadFile(path); err == nil {
		json.Unmarshal(data, &notes)
	}
	return notes
}
