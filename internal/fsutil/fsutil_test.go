package fsutil

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// The tree from compat/run.sh's make_app: hidden files and a symlink, which
// shutil.copytree copies as a regular file.
func TestCopyTreeLikeCopytree(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "apps/web/main.k"), "name = \"web\"\n", 0o644)
	write(t, filepath.Join(src, ".hidden"), "hidden\n", 0o600)
	write(t, filepath.Join(src, "bin/run.sh"), "#!/bin/sh\n", 0o755)
	os.Symlink("apps/web/main.k", filepath.Join(src, "shared.k"))
	os.Symlink("apps", filepath.Join(src, "linked-dir"))
	dst := filepath.Join(t.TempDir(), "app")
	os.MkdirAll(dst, 0o755) // copytree(dirs_exist_ok=True) copies into an existing directory

	if err := CopyTree(src, dst, CopyOptions{}); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"shared.k": "name = \"web\"\n", "linked-dir/web/main.k": "name = \"web\"\n", ".hidden": "hidden\n",
	} {
		fi, err := os.Lstat(filepath.Join(dst, path))
		if err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s: want a regular file, got %v, %v", path, fi, err)
			continue
		}
		if b, _ := os.ReadFile(filepath.Join(dst, path)); string(b) != want {
			t.Errorf("%s = %q, want %q", path, b, want)
		}
	}
	for path, mode := range map[string]os.FileMode{".hidden": 0o600, "bin/run.sh": 0o755} {
		if fi, _ := os.Stat(filepath.Join(dst, path)); fi.Mode().Perm() != mode {
			t.Errorf("%s mode = %v, want %v", path, fi.Mode().Perm(), mode)
		}
	}
}

// Compare with Python's shutil.copytree itself where Python is available.
func TestCopyTreeMatchesPython(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	src := t.TempDir()
	write(t, filepath.Join(src, "a/b.k"), "b\n", 0o644)
	write(t, filepath.Join(src, ".h/x"), "x\n", 0o640)
	os.Symlink("a", filepath.Join(src, "l"))
	os.Symlink("a/b.k", filepath.Join(src, "f"))
	py, ours := filepath.Join(t.TempDir(), "py"), filepath.Join(t.TempDir(), "go")
	cmd := exec.Command("python3", "-c", "import shutil,sys; shutil.copytree(sys.argv[1], sys.argv[2])", src, py)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("copytree: %v %s", err, out)
	}
	if err := CopyTree(src, ours, CopyOptions{}); err != nil {
		t.Fatal(err)
	}
	if a, b := listing(t, py), listing(t, ours); a != b {
		t.Errorf("differs from shutil.copytree:\n--- python\n%s\n--- go\n%s", a, b)
	}
}

func listing(t *testing.T, dir string) string {
	var lines []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, _ := os.Lstat(p)
		rel, _ := filepath.Rel(dir, p)
		b, _ := os.ReadFile(p)
		lines = append(lines, rel+" "+fi.Mode().String()+" "+string(b))
		return nil
	})
	return strings.Join(lines, "\n")
}

func TestCopyTreeErrors(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "a/b.k"), "b\n", 0o644)
	os.Symlink("..", filepath.Join(src, "a/loop"))
	if err := CopyTree(src, filepath.Join(t.TempDir(), "x"), CopyOptions{}); err == nil || !strings.Contains(err.Error(), "symlink loop") {
		t.Errorf("loop: error = %v", err)
	}

	src = t.TempDir()
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(src, "out"))
	if err := CopyTree(src, filepath.Join(t.TempDir(), "x"), CopyOptions{Confine: src}); err == nil || !strings.Contains(err.Error(), "points outside") {
		t.Errorf("confine: error = %v", err)
	}

	src = t.TempDir()
	os.Symlink("missing", filepath.Join(src, "dangling"))
	if err := CopyTree(src, filepath.Join(t.TempDir(), "x"), CopyOptions{}); err == nil {
		t.Error("dangling symlink copied without error")
	}
}

// The workspace may lie inside the application when TMPDIR is inside it.
func TestCopyTreeExclude(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "main.k"), "m\n", 0o644)
	ws := filepath.Join(src, "tmp", "kplan-1")
	dst := filepath.Join(ws, "app")
	write(t, filepath.Join(ws, "packages/p.k"), "p\n", 0o644)
	if err := CopyTree(src, dst, CopyOptions{Exclude: ws}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "main.k")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "tmp")); err != nil {
		t.Errorf("tmp itself must be copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "tmp", "kplan-1")); !os.IsNotExist(err) {
		t.Errorf("the workspace was copied into itself: %v", err)
	}
}

func TestRecursiveGlob(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.txt"), "1", 0o644)
	write(t, filepath.Join(dir, "a/b/kcl.mod"), "2", 0o644)
	write(t, filepath.Join(dir, "a/b/c/kcl.mod"), "3", 0o644)
	write(t, filepath.Join(dir, "a/d"), "ignored", 0o644)
	write(t, filepath.Join(dir, "a/b/d"), "ignored too", 0o644)
	const want = "a/b/c/kcl.mod, a/b/kcl.mod"
	lst, err := RecursiveGlob(dir, "kcl.mod")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, path := range lst {
		rel_path, err := filepath.Rel(dir, path)
		if err == nil {
			found = append(found, rel_path)
		}
	}
	got := strings.Join(found, ", ")
	if got != want {
		t.Errorf("RecursiveGlob = %v, want %s", got, want)
	}
}

// LinkTree shares the files' content; WriteFile replaces a file in the linked
// tree without changing the original.
func TestLinkTreeAndWriteFile(t *testing.T) {
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "sub"), 0o755)
	os.WriteFile(filepath.Join(src, "kcl.mod"), []byte("original\n"), 0o644)
	os.WriteFile(filepath.Join(src, "sub", "a.k"), []byte("a = 1\n"), 0o600)
	os.Symlink("sub/a.k", filepath.Join(src, "link.k"))
	dst := filepath.Join(t.TempDir(), "linked")
	if err := LinkTree(src, dst); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kcl.mod", "sub/a.k"} {
		a, _ := os.Stat(filepath.Join(src, name))
		b, err := os.Stat(filepath.Join(dst, name))
		if err != nil || !os.SameFile(a, b) {
			t.Errorf("%s not linked: %v", name, err)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dst, "sub", "a.k")); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", fi.Mode())
	}
	if target, err := os.Readlink(filepath.Join(dst, "link.k")); err != nil || target != "sub/a.k" {
		t.Errorf("symlink = %q, %v", target, err)
	}
	if err := WriteFile(filepath.Join(dst, "kcl.mod"), []byte("generated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(src, "kcl.mod")); string(data) != "original\n" {
		t.Errorf("original changed: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(dst, "kcl.mod")); string(data) != "generated\n" {
		t.Errorf("replaced file = %q", data)
	}
	if left, _ := filepath.Glob(filepath.Join(dst, ".kcl.mod.*")); len(left) > 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestFindUpStopsAtRelativeTop(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "apps", "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	// a spec above TOP must not be found
	if err := os.WriteFile(filepath.Join(root, "kplan.yaml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	if got, err := FindUp(".", "apps/web", "kplan.yaml"); err == nil {
		t.Fatalf("found %s above TOP", got)
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error %v, want fs.ErrNotExist", err)
	}

	spec := filepath.Join(repo, "apps", "kplan.yaml")
	if err := os.WriteFile(spec, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := FindUp(".", "apps/web", "kplan.yaml"); err != nil || got != spec {
		t.Fatalf("FindUp = %q, %v; want %q", got, err, spec)
	}
}
