package source

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// extractArchive extracts a tar archive (gzip- or bzip2-compressed, or plain)
// into dir, replacing `tar xf archive -C dir`. Unlike tar, it refuses entries that
// would end up outside dir: absolute names, "..", links pointing outside, and
// writes through symlinks (all writes go through an os.Root). Device files and
// FIFOs are rejected.
func extractArchive(archive, dir string) error {
	fh, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer fh.Close()
	r, err := decompress(bufio.NewReader(fh))
	if err != nil {
		return fmt.Errorf("extract %s: %w", archive, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := extractTar(tar.NewReader(r), root); err != nil {
		return fmt.Errorf("extract %s: %w", archive, err)
	}
	return nil
}

func decompress(r *bufio.Reader) (io.Reader, error) {
	magic, _ := r.Peek(3)
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		return gzip.NewReader(r)
	case bytes.HasPrefix(magic, []byte("BZh")):
		return bzip2.NewReader(r), nil
	}
	return r, nil
}

// Limits for one archive, against archives that expand to fill the disk. KCL
// modules (Kubernetes manifests and code) are far smaller.
var (
	maxArchiveBytes   int64 = 100 << 20 // total size of the extracted files
	maxArchiveEntries       = 100_000
)

func extractTar(tr *tar.Reader, root *os.Root) error {
	remaining, entries := maxArchiveBytes, 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name, err := entryName(hdr.Name)
		if err != nil {
			return err
		}
		if name == "." {
			continue
		}
		if entries++; entries > maxArchiveEntries {
			return fmt.Errorf("more than %d entries", maxArchiveEntries)
		}
		if hdr.Typeflag == tar.TypeReg {
			if remaining -= hdr.Size; remaining < 0 {
				return fmt.Errorf("extracts to more than %d bytes", maxArchiveBytes)
			}
		}
		mode := hdr.FileInfo().Mode().Perm()
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, mode|0o700)
		case tar.TypeReg: // the reader reports the old TypeRegA as TypeReg
			err = writeFile(root, name, mode, tr)
		case tar.TypeSymlink:
			err = symlink(root, name, hdr.Linkname)
		case tar.TypeLink:
			var target string
			if target, err = entryName(hdr.Linkname); err == nil {
				err = replace(root, name, func() error { return root.Link(target, name) })
			}
		case tar.TypeXGlobalHeader:
			continue
		default:
			err = fmt.Errorf("unsupported entry type %q", hdr.Typeflag)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", hdr.Name, err)
		}
	}
}

// entryName cleans an archive path and rejects names outside the archive root.
// Backslashes are kept: they are ordinary characters on Unix, and on Windows the
// os.Root used for every write refuses paths that leave the directory.
func entryName(name string) (string, error) {
	n := path.Clean(name)
	if path.IsAbs(n) || n == ".." || strings.HasPrefix(n, "../") {
		return "", fmt.Errorf("unsafe path %q", name)
	}
	return n, nil
}

func writeFile(root *os.Root, name string, mode fs.FileMode, r io.Reader) error {
	return replace(root, name, func() error {
		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, r)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	})
}

// symlink creates a link whose target, resolved from the link's directory,
// stays inside the archive root.
func symlink(root *os.Root, name, target string) error {
	if path.IsAbs(target) || strings.Contains(target, `\`) {
		return fmt.Errorf("unsafe symlink target %q", target)
	}
	if t := path.Join(path.Dir(name), target); t == ".." || strings.HasPrefix(t, "../") {
		return fmt.Errorf("unsafe symlink target %q", target)
	}
	return replace(root, name, func() error { return root.Symlink(target, name) })
}

// replace creates the parent directory, removes an existing non-directory entry
// (as tar does), and calls create.
func replace(root *os.Root, name string, create func() error) error {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if fi, err := root.Lstat(name); err == nil && !fi.IsDir() {
		if err := root.Remove(name); err != nil {
			return err
		}
	}
	return create()
}
