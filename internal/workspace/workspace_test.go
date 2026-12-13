package workspace

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/diag"
)

func TestDebugWorkspaceIsKeptInTMPDIR(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	stale := filepath.Join(tmp, constants.DebugName, "stale")
	os.MkdirAll(stale, 0o755)
	w, err := New("", diag.New(io.Discard, false, true))
	if err != nil {
		t.Fatal(err)
	}
	if w.Dir != filepath.Join(tmp, constants.DebugName) {
		t.Errorf("debug workspace = %s, want $TMPDIR/%q", w.Dir, constants.DebugName)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("debug workspace was not emptied first")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.Dir); err != nil {
		t.Errorf("debug workspace was not kept: %v", err)
	}
}

func TestTemporaryWorkspaceIsRemoved(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	w, err := New("", diag.New(io.Discard, false, false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(w.Dir, os.TempDir()) || !strings.Contains(w.Dir, "kplan-") {
		t.Errorf("workspace %s is not a kplan-* directory in TMPDIR", w.Dir)
	}
	os.WriteFile(w.Dir+"/f", []byte("x"), 0o644)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.Dir); !os.IsNotExist(err) {
		t.Errorf("workspace still exists: %v", err)
	}
}

func TestCachedWorkspaceIsKept(t *testing.T) {
	t.Setenv("KPLAN_CACHEDIR", "")
	os.Unsetenv("KPLAN_CACHEDIR")
	xdg := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdg)
	w, err := New("abcd", diag.New(io.Discard, false, false))
	if err != nil {
		t.Fatal(err)
	}
	if w.Dir != filepath.Join(xdg, "kplan", "abcd") {
		t.Errorf("workspace %s is not in $XDG_CACHE_HOME/kplan", w.Dir)
	}
	os.WriteFile(w.Dir+"/f", []byte("x"), 0o644)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.Dir); os.IsNotExist(err) {
		t.Errorf("workspace no longer exists: %v", err)
	}
}

func TestCachedWorkspaceFromEnv(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, err := os.MkdirTemp("", "the-cache")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KPLAN_CACHEDIR", dir)
	w, err := New("abcd", diag.New(io.Discard, false, false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(w.Dir, os.TempDir()) || !strings.Contains(w.Dir, "the-cache") || !strings.Contains(w.Dir, "abcd") {
		t.Errorf("workspace %s is not a kplan cache directory in TMPDIR", w.Dir)
	}
	os.WriteFile(w.Dir+"/f", []byte("x"), 0o644)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.Dir); os.IsNotExist(err) {
		t.Errorf("workspace no longer exists: %v", err)
	}
}

func TestStagingWorkspaceIsInstalled(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("KPLAN_CACHEDIR", cache)
	log := diag.New(io.Discard, false, false)
	s, err := NewStaging(log)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(s.Dir) != cache || !strings.HasPrefix(filepath.Base(s.Dir), ".staging-") {
		t.Errorf("staging workspace %s is not a .staging-* directory in the cache", s.Dir)
	}
	os.WriteFile(filepath.Join(s.Dir, "f"), []byte("x"), 0o644)
	w, err := s.Install("abcd")
	if err != nil {
		t.Fatal(err)
	}
	if w.Dir != filepath.Join(cache, "abcd") || w.Cached {
		t.Errorf("installed workspace %+v", *w)
	}
	s.Close()
	w.Close()
	if data, _ := os.ReadFile(filepath.Join(cache, "abcd", "f")); string(data) != "x" {
		t.Error("installed workspace lost its content")
	}
	if again, _ := New("abcd", log); !again.Cached {
		t.Error("installed workspace is not cached for New")
	}
	if entries, _ := os.ReadDir(cache); len(entries) != 1 {
		t.Errorf("cache has %d entries, want only abcd", len(entries))
	}
}

func TestStagingWorkspaceForExistingCacheIsRemoved(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("KPLAN_CACHEDIR", cache)
	os.MkdirAll(filepath.Join(cache, "abcd"), 0o700)
	s, err := NewStaging(diag.New(io.Discard, false, false))
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Install("abcd")
	if err != nil {
		t.Fatal(err)
	}
	if w.Dir != filepath.Join(cache, "abcd") || !w.Cached {
		t.Errorf("installed workspace %+v, want the existing one", *w)
	}
	s.Close()
	if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
		t.Errorf("staging workspace still exists: %v", err)
	}
}
