package source

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/spec"
)

// checkout returns a directory with an engine in engine/ (with hidden files and a
// .git directory), the directory a path source points to.
func checkout(t *testing.T) string {
	dir := t.TempDir()
	eng := filepath.Join(dir, "engine")
	os.MkdirAll(filepath.Join(eng, "lib"), 0o755)
	os.WriteFile(filepath.Join(eng, "kplan.yaml"), []byte("kind: KPlanEngine\n"), 0o644)
	os.WriteFile(filepath.Join(eng, "lib", "a.k"), []byte("a = 1\n"), 0o644)
	os.WriteFile(filepath.Join(eng, ".hidden"), []byte("h\n"), 0o600)
	os.MkdirAll(filepath.Join(eng, ".git"), 0o755)
	os.WriteFile(filepath.Join(eng, ".git", "HEAD"), []byte("ref\n"), 0o644)
	return dir
}

func TestCopyDir(t *testing.T) {
	src := checkout(t)
	f := newFetcher(t, nil)
	if err := f.CopyDir("engine", "engine", filepath.Join(src, "engine"), src); err != nil {
		t.Fatal(err)
	}
	if tree := listTree(t, filepath.Join(f.Root, "engine")); tree != ".hidden kplan.yaml lib/ lib/a.k" {
		t.Errorf("files = %q", tree)
	}
	if fi, err := os.Stat(filepath.Join(f.Root, "engine", ".hidden")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("permissions not kept: %v %v", fi.Mode(), err)
	}
	// A second copy replaces the first: removed files are gone, changes arrive.
	os.Remove(filepath.Join(src, "engine", ".hidden"))
	os.WriteFile(filepath.Join(src, "engine", "lib", "a.k"), []byte("a = 2\n"), 0o644)
	if err := f.CopyDir("engine", "engine", filepath.Join(src, "engine"), src); err != nil {
		t.Fatal(err)
	}
	if tree := listTree(t, filepath.Join(f.Root, "engine")); tree != "kplan.yaml lib/ lib/a.k" {
		t.Errorf("files after the second copy = %q", tree)
	}
	if data, _ := os.ReadFile(filepath.Join(f.Root, "engine", "lib", "a.k")); string(data) != "a = 2\n" {
		t.Errorf("a.k = %q", data)
	}
}

// The workspace is not copied into itself when it lies inside the source.
func TestCopyDirExcludesWorkspace(t *testing.T) {
	src := checkout(t)
	f := &Fetcher{Root: filepath.Join(src, "ws"), Log: newFetcher(t, nil).Log}
	if err := f.CopyDir("packages", "..", src, src); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.Root, "packages", "ws")); !os.IsNotExist(err) {
		t.Errorf("workspace copied into itself: %v", err)
	}
}

func TestCopyDirErrors(t *testing.T) {
	src := checkout(t)
	os.Symlink(t.TempDir(), filepath.Join(src, "engine", "escape"))
	tests := []struct{ name, dir, want string }{
		{"engine", "missing", "not found"},
		{"engine", "engine/kplan.yaml", "not a directory"},
		{"engine", "engine", "symlink points outside"},
		{"../x", "engine", "invalid module name"},
	}
	for _, tt := range tests {
		f := newFetcher(t, nil)
		err := f.CopyDir(tt.name, tt.dir, filepath.Join(src, tt.dir), src)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s from %q: error = %v, want %q", tt.name, tt.dir, err, tt.want)
		}
	}
}

func TestFetchRejectsPathAndExistingDirectory(t *testing.T) {
	f := newFetcher(t, nil)
	os.MkdirAll(filepath.Join(f.Root, "packages"), 0o755)
	if _, err := f.Fetch(context.Background(), "packages", spec.Source{Type: spec.Git, URL: "x", Version: "1"}); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("error = %v", err)
	}
	if _, err := f.Fetch(context.Background(), "engine", spec.Source{Type: spec.Path, URL: "x"}); err == nil || !strings.Contains(err.Error(), "invalid source type") {
		t.Errorf("error = %v", err)
	}
}
