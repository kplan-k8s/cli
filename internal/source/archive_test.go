package source

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type entry struct {
	name, body, link string
	typ              byte
	mode             int64
}

func writeTar(t testing.TB, path string, compress bool, entries ...entry) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: mode, Linkname: e.link, Size: int64(len(e.body))}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(e.body))
	}
	tw.Close()
	data := buf.Bytes()
	if compress {
		var z bytes.Buffer
		gz := gzip.NewWriter(&z)
		gz.Write(data)
		gz.Close()
		data = z.Bytes()
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

var goodArchive = []entry{
	{name: "./", typ: tar.TypeDir, mode: 0o775},
	{name: "./kplan.yaml", typ: tar.TypeReg, body: "kind: KPlanEngine\n"},
	{name: "./bin/", typ: tar.TypeDir, mode: 0o775},
	{name: "./bin/run.sh", typ: tar.TypeReg, body: "#!/bin/sh\n", mode: 0o775},
	{name: "./lib/deep/a.k", typ: tar.TypeReg, body: "a = 1\n"}, // parent directories not listed
	{name: "./lib/link.k", typ: tar.TypeSymlink, link: "deep/a.k"},
	{name: "./lib/hard.k", typ: tar.TypeLink, link: "./lib/deep/a.k"},
	{name: "./kplan.yaml", typ: tar.TypeReg, body: "kind: KPlanEngine\nversion: 2\n"}, // later entry wins
}

// The result must equal GNU tar's for an ordinary archive.
func TestExtractMatchesTar(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not installed")
	}
	for _, compress := range []bool{true, false} {
		archive := filepath.Join(t.TempDir(), "engine.tgz")
		writeTar(t, archive, compress, goodArchive...)
		viaTar, ours := t.TempDir(), t.TempDir()
		run(t, "", "tar", "xf", archive, "-C", viaTar)
		if err := extractArchive(archive, ours); err != nil {
			t.Fatal(err)
		}
		if want, got := describeTree(t, viaTar), describeTree(t, ours); got != want {
			t.Errorf("compressed=%v: differs from tar xf:\n--- tar\n%s\n--- ours\n%s", compress, want, got)
		}
	}
}

func TestExtractRejectsUnsafeArchives(t *testing.T) {
	tests := []struct {
		name    string
		entries []entry
		want    string
	}{
		{"absolute path", []entry{{name: "/tmp/evil", typ: tar.TypeReg, body: "x"}}, "unsafe path"},
		{"parent directory", []entry{{name: "../evil", typ: tar.TypeReg, body: "x"}}, "unsafe path"},
		{"nested parent", []entry{{name: "a/../../evil", typ: tar.TypeReg, body: "x"}}, "unsafe path"},
		{"absolute symlink", []entry{{name: "l", typ: tar.TypeSymlink, link: "/etc"}}, "unsafe symlink"},
		{"escaping symlink", []entry{{name: "a/l", typ: tar.TypeSymlink, link: "../../x"}}, "unsafe symlink"},
		{"hard link outside", []entry{{name: "h", typ: tar.TypeLink, link: "../x"}}, "unsafe path"},
		{"fifo", []entry{{name: "f", typ: tar.TypeFifo}}, "unsupported entry type"},
		{"device", []entry{{name: "d", typ: tar.TypeChar}}, "unsupported entry type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			archive := filepath.Join(t.TempDir(), "a.tgz")
			writeTar(t, archive, true, tt.entries...)
			dir := t.TempDir()
			err := extractArchive(archive, dir)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

// A symlink inside the directory that points outside (placed there by an
// earlier step) must not be written through.
func TestExtractDoesNotWriteThroughSymlinks(t *testing.T) {
	outside := t.TempDir()
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "lib")); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "a.tgz")
	writeTar(t, archive, true, entry{name: "lib/evil.k", typ: tar.TypeReg, body: "x"})
	if err := extractArchive(archive, dir); err == nil {
		t.Error("extraction through a symlink succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.k")); err == nil {
		t.Error("file written outside the directory")
	}
}

func TestExtractRejectsCorruptArchive(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "a.tgz")
	os.WriteFile(archive, []byte{0x1f, 0x8b, 0, 1, 2}, 0o644)
	if err := extractArchive(archive, t.TempDir()); err == nil {
		t.Error("corrupt archive extracted without error")
	}
}

func TestExtractLimits(t *testing.T) {
	defer func(b int64, e int) { maxArchiveBytes, maxArchiveEntries = b, e }(maxArchiveBytes, maxArchiveEntries)
	maxArchiveBytes, maxArchiveEntries = 10, 3
	big := filepath.Join(t.TempDir(), "big.tgz")
	writeTar(t, big, true, entry{name: "a", typ: tar.TypeReg, body: "6 byte"}, entry{name: "b", typ: tar.TypeReg, body: "6 byte"})
	if err := extractArchive(big, t.TempDir()); err == nil || !strings.Contains(err.Error(), "more than 10 bytes") {
		t.Errorf("size limit: %v", err)
	}
	many := filepath.Join(t.TempDir(), "many.tgz")
	writeTar(t, many, true, entry{name: "a/", typ: tar.TypeDir}, entry{name: "b/", typ: tar.TypeDir}, entry{name: "c/", typ: tar.TypeDir}, entry{name: "d/", typ: tar.TypeDir})
	if err := extractArchive(many, t.TempDir()); err == nil || !strings.Contains(err.Error(), "more than 3 entries") {
		t.Errorf("entry limit: %v", err)
	}
}

// FuzzExtract checks that no archive, however malformed, writes outside the
// target directory or leaves a symlink pointing out of it.
func FuzzExtract(f *testing.F) {
	for _, entries := range [][]entry{
		goodArchive,
		{{name: "../evil", typ: tar.TypeReg, body: "x"}},
		{{name: "l", typ: tar.TypeSymlink, link: "../x"}, {name: "l/f", typ: tar.TypeReg, body: "x"}},
		{{name: "h", typ: tar.TypeLink, link: "/etc/passwd"}},
	} {
		p := filepath.Join(f.TempDir(), "seed.tgz")
		writeTar(f, p, true, entries...)
		data, _ := os.ReadFile(p)
		f.Add(data)
		writeTar(f, p, false, entries...)
		data, _ = os.ReadFile(p)
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		parent := t.TempDir()
		archive := filepath.Join(parent, "a.tgz")
		dir := filepath.Join(parent, "out")
		os.WriteFile(archive, data, 0o644)
		os.Mkdir(dir, 0o775)
		_ = extractArchive(archive, dir) // errors are fine; escapes are not
		top, _ := os.ReadDir(parent)
		if len(top) != 2 {
			t.Fatalf("entries next to the target directory: %v", top)
		}
		// Check each symlink's target as written (it may dangle), relative to the
		// link's directory.
		filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.Type()&os.ModeSymlink == 0 {
				return nil
			}
			target, _ := os.Readlink(p)
			resolved := filepath.Join(filepath.Dir(p), target)
			if filepath.IsAbs(target) || (resolved != dir && !strings.HasPrefix(resolved, dir+string(filepath.Separator))) {
				t.Fatalf("symlink %s points outside: %s", p, target)
			}
			return nil
		})
	})
}
