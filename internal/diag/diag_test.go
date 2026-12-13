package diag

import (
	"bytes"
	"strings"
	"testing"
)

func TestLevelsAreIndependent(t *testing.T) {
	tests := []struct {
		verbose, debug bool
		want           string
	}{
		{false, false, ""},
		{true, false, "v 1\n"},
		{false, true, "d 2\n"},
		{true, true, "v 1\nd 2\n"},
	}
	for _, tt := range tests {
		var buf bytes.Buffer
		l := New(&buf, tt.verbose, tt.debug)
		l.Verbosef("v %d", 1)
		l.Debugf("d %d", 2)
		if buf.String() != tt.want {
			t.Errorf("verbose=%v debug=%v: got %q, want %q", tt.verbose, tt.debug, buf.String(), tt.want)
		}
	}
}

func TestRedact(t *testing.T) {
	tests := []struct{ in, want string }{
		{"git clone -- https://user:ghp_secret@github.com/o/r.git /tmp/x", "git clone -- https://xxxxx@github.com/o/r.git /tmp/x"},
		{"fatal: 'HTTPS://ghp_token@host/r' not found", "fatal: 'HTTPS://xxxxx@host/r' not found"},
		{"a http://u:p@h/x and https://v:q@i/y", "a http://xxxxx@h/x and https://xxxxx@i/y"},
		{"git@github.com:org/repo.git ssh://git@host/r", "git@github.com:org/repo.git ssh://git@host/r"}, // no secrets
		{"https://host/path@v1", "https://host/path@v1"},
	}
	for _, tt := range tests {
		if got := Redact(tt.in); got != tt.want {
			t.Errorf("Redact(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	var buf bytes.Buffer
	New(&buf, true, true).Debugf("Run: git clone %s", "https://u:secret@h/r")
	if strings.Contains(buf.String(), "secret") {
		t.Errorf("debug output leaks the token: %q", buf.String())
	}
}
