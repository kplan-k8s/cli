package kplan

import (
	"strings"
	"testing"
)

func TestKclHint(t *testing.T) {
	// as kcl 0.13 prints it, with colours
	stderr := "error[E2G22]: TypeError\n \x1b[1;38;5;12m-->\x1b[0m main.k:3:15\n" +
		"\x1b[1;38;5;9mattribute 'ServiceMonitor' not found in 'module 'crs''\x1b[0m\n" +
		"attribute 'ServiceMonitor' not found in 'module 'crs''\nattribute 'Probe' not found in 'module 'crs''\n"
	got := kclHint(stderr)
	if strings.Count(got, "hint:") != 2 || !strings.Contains(got, "\nhint: the platform's handlers do not provide schema 'ServiceMonitor'; the package's metadata.customResourceHandlers") || !strings.Contains(got, "schema 'Probe'") {
		t.Errorf("hint = %q", got)
	}
	for _, other := range []string{"attribute 'X' not found in 'module 'schema''", "some other error"} {
		if got := kclHint(other); got != "" {
			t.Errorf("%q: hint = %q", other, got)
		}
	}
}

func TestTailWriter(t *testing.T) {
	w := &tailWriter{max: 5}
	w.Write([]byte("abc"))
	w.Write([]byte("defg"))
	if w.String() != "cdefg" {
		t.Errorf("tail = %q", w.String())
	}
}
