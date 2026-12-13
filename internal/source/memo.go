package source

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/kplan-k8s/cli/internal/spec"
)

// Memo keeps the modules fetched by version, and the tags listed, during one command, so
// that resolving many specs (resolve DIR) downloads each module once: the specs of a
// repository mostly name the same platform, and with it the same engine, schema and
// dependencies. A module is fetched into the workspace, then copied into the memo, before
// anything writes into it; a later Fetch of the same source copies it from there. Moved
// tags are not noticed within the command, as within one resolve.
type Memo struct {
	dir     string
	mu      sync.Mutex
	modules map[spec.Source]memoModule
	tags    map[spec.Source][]string
}

type memoModule struct{ dir, digest string }

// NewMemo returns an empty memo with its own temporary directory; Close removes it.
func NewMemo() (*Memo, error) {
	dir, err := os.MkdirTemp("", "kplan-fetch-")
	if err != nil {
		return nil, err
	}
	return &Memo{dir: dir, modules: map[spec.Source]memoModule{}, tags: map[spec.Source][]string{}}, nil
}

// Close removes the memo's directory. A nil memo is fine.
func (m *Memo) Close() error {
	if m == nil {
		return nil
	}
	return os.RemoveAll(m.dir)
}

// get copies the module of src into dir, which must exist and be empty, and returns its
// digest; false if the memo does not have it.
func (m *Memo) get(src spec.Source, dir string) (string, bool, error) {
	if m == nil {
		return "", false, nil
	}
	m.mu.Lock()
	e, ok := m.modules[src]
	m.mu.Unlock()
	if !ok {
		return "", false, nil
	}
	if err := copyModule(e.dir, dir); err != nil {
		return "", false, err
	}
	return e.digest, true, nil
}

// put keeps a copy of the module of src, just fetched into dir.
func (m *Memo) put(src spec.Source, dir, digest string) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.modules[src]; ok {
		return nil
	}
	dst := filepath.Join(m.dir, fmt.Sprint(len(m.modules)))
	if err := os.Mkdir(dst, 0o755); err != nil {
		return err
	}
	if err := copyModule(dir, dst); err != nil {
		return err
	}
	m.modules[src] = memoModule{dir: dst, digest: digest}
	return nil
}

func (m *Memo) getTags(src spec.Source) ([]string, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tags, ok := m.tags[src]
	return tags, ok
}

func (m *Memo) putTags(src spec.Source, tags []string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tags[src] = tags
}

// copyModule copies the fetched module src into the existing directory dst as it is:
// symbolic links stay links (extractArchive only creates links inside the module).
func copyModule(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.Mkdir(target, info.Mode().Perm())
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case d.Type().IsRegular():
			return copyRegular(p, target, info.Mode().Perm())
		}
		return fmt.Errorf("%s: not a file, directory or symbolic link", p)
	})
}

func copyRegular(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
