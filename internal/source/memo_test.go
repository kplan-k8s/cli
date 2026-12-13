package source

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/kplan-k8s/cli/internal/ocitest"
	"github.com/kplan-k8s/cli/internal/spec"
)

// The second fetch of a module, by another fetcher sharing the memo, needs no registry
// and gets the module as fetched, not as the first workspace changed it.
func TestMemo(t *testing.T) {
	srv, host := testRegistry(t, ocitest.New())
	want := push(t, srv, host+"/kplan/engine:1.30", artifact(t), "schema.k", "engine.tgz", "models")
	src := spec.Source{Type: spec.OCI, URL: host + "/kplan/engine", Version: spec.Version("1.30")}
	memo, err := NewMemo()
	if err != nil {
		t.Fatal(err)
	}
	f := newFetcher(t, srv)
	f.Memo = memo
	if got, err := f.Fetch(context.Background(), "engine", src); err != nil || got != want {
		t.Fatalf("first fetch: %s, %v", got, err)
	}
	if tags, err := f.Tags(context.Background(), src); err != nil || len(tags) != 1 {
		t.Fatalf("tags: %v, %v", tags, err)
	}
	os.WriteFile(filepath.Join(f.Root, "engine", "kcl.mod"), []byte("written\n"), 0o644)
	srv.Close()

	g := newFetcher(t, nil)
	g.Memo = memo
	if got, err := g.Fetch(context.Background(), "engine", src); err != nil || got != want {
		t.Fatalf("second fetch: %s, %v", got, err)
	}
	if tree := listTree(t, filepath.Join(g.Root, "engine")); tree != "kplan.yaml lib/ lib/engine.k models/ models/sub/ models/sub/m.k schema.k" {
		t.Errorf("files = %s", tree)
	}
	if tags, err := g.Tags(context.Background(), spec.Source{Type: spec.OCI, URL: src.URL}); err != nil || len(tags) != 1 {
		t.Errorf("tags from the memo: %v, %v", tags, err)
	}
	if _, err := g.Fetch(context.Background(), "other", spec.Source{Type: spec.OCI, URL: src.URL, Version: "1.31"}); err == nil {
		t.Error("a version not in the memo was fetched without a registry")
	}
	dir := memo.dir
	if err := memo.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("memo directory left: %v", err)
	}
}

func TestCopyModuleKeepsLinks(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(src, "lib"), 0o755)
	os.WriteFile(filepath.Join(src, "lib", "a.k"), []byte("a = 1\n"), 0o640)
	os.Symlink("lib/a.k", filepath.Join(src, "b.k"))
	if err := copyModule(src, dst); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(filepath.Join(dst, "b.k")); err != nil || link != "lib/a.k" {
		t.Errorf("link = %q, %v", link, err)
	}
	if fi, err := os.Stat(filepath.Join(dst, "lib", "a.k")); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("a.k: %v, %v", fi, err)
	}
}
