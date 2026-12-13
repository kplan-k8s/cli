// Package fsutil copies and hashes directory trees.
package fsutil

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CopyOptions control CopyTree.
type CopyOptions struct {
	// Confine, if set, is a directory that every followed symlink must resolve into.
	Confine string
	// Skip lists file and directory names that are not copied (e.g. ".git").
	Skip []string
	// Exclude, if set, is a directory that is not copied even if it lies inside src
	// (the workspace, when the temp directory is inside the application).
	Exclude string
}

// CopyTree copies the directory src into dst, which may exist. Like Python's
// shutil.copytree, it includes hidden files, follows symlinks (copying what they
// point to) and keeps permission bits. Symlink loops are an error, as are
// sockets, devices and FIFOs.
func CopyTree(src, dst string, opts CopyOptions) error {
	if opts.Confine != "" {
		c, err := filepath.EvalSymlinks(opts.Confine)
		if err != nil {
			return err
		}
		opts.Confine = c
	}
	real, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	if opts.Confine != "" && !within(opts.Confine, real) {
		return fmt.Errorf("%s: symlink points outside %s", src, opts.Confine)
	}
	if opts.Exclude != "" {
		if opts.Exclude, err = filepath.EvalSymlinks(opts.Exclude); err != nil {
			return err
		}
	}
	return copyDir(src, real, dst, opts, nil)
}

// copyDir copies directory src, whose resolved path is real. active holds the
// resolved paths of the directories being copied, to detect loops.
func copyDir(src, real, dst string, opts CopyOptions, active []string) error {
	if slices.Contains(active, real) {
		return fmt.Errorf("symlink loop at %s", src)
	}
	active = append(active, real)
	fi, err := os.Stat(real)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, fi.Mode().Perm()|0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if slices.Contains(opts.Skip, e.Name()) {
			continue
		}
		s, d := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		r, err := filepath.EvalSymlinks(filepath.Join(real, e.Name()))
		if err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
		if opts.Confine != "" && !within(opts.Confine, r) {
			return fmt.Errorf("%s: symlink points outside %s", s, opts.Confine)
		}
		if r == opts.Exclude {
			continue
		}
		fi, err := os.Stat(r)
		if err != nil {
			return err
		}
		switch {
		case fi.IsDir():
			err = copyDir(s, r, d, opts, active)
		case fi.Mode().IsRegular():
			err = copyFile(r, d, fi.Mode().Perm())
		default:
			err = fmt.Errorf("%s: unsupported file type %s", s, fi.Mode().Type())
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// FindUp finds a named file in top/subdir or above, up to and including top.
// Returns an error, if file cannot be found.
func FindUp(top string, subdir string, fname string) (string, error) {
	top, err := filepath.Abs(top)
	if err != nil {
		return "", err
	}
	cur_dir := filepath.Join(top, subdir)
	for {
		checkPath := filepath.Join(cur_dir, fname)
		if _, err := os.Stat(checkPath); err == nil {
			return checkPath, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if cur_dir == top {
			return "", fmt.Errorf("no %s in %s or above, up to %s: %w", fname, filepath.Join(top, subdir), top, fs.ErrNotExist)
		}
		parent := filepath.Dir(cur_dir)
		if parent == cur_dir {
			// subdir leads out of top (not expected): stop at the root
			return "", fmt.Errorf("no %s above %s: %w", fname, filepath.Join(top, subdir), fs.ErrNotExist)
		}
		cur_dir = parent
	}
}

// recursiveGlob finds all files matching pattern in a directory tree
func RecursiveGlob(root, pattern string) ([]string, error) {
	var matches []string

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // Skip problematic directories
		}

		if !d.IsDir() {
			if matched, _ := filepath.Match(pattern, d.Name()); matched {
				matches = append(matches, path)
				// rel_path, err := filepath.Rel(root, path)
				// if err == nil {
				// 	matches = append(matches, rel_path)
				// }
			}
		}
		return nil
	})

	return matches, err
}

// LinkTree recreates the directory src in dst (which must not exist) with hard
// links to its files, which share their content with src without copying it;
// symbolic links are recreated as they are. Files that cannot be linked (e.g. on
// another file system) are copied. Files in dst must be replaced, never written
// in place (see WriteFile), or src changes with them.
func LinkTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		fi, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.Mkdir(target, fi.Mode().Perm()|0o700)
		case fi.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case fi.Mode().IsRegular():
			if os.Link(p, target) == nil {
				return nil
			}
			return copyFile(p, target, fi.Mode().Perm())
		default:
			return fmt.Errorf("%s: unsupported file type %s", p, fi.Mode().Type())
		}
	})
}

// WriteFile replaces the file at path with data: it writes a new file next to it
// and renames it, so a hard link to the old file (see LinkTree) keeps the old
// content.
func WriteFile(path string, data []byte, perm fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Chmod(f.Name(), perm); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}
