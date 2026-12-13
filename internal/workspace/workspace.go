// Package workspace provides the temporary directory in which modules are
// downloaded and the application is rendered.
package workspace

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/diag"
)

// Workspace is a directory that is removed on Close unless it is kept for
// caching or debugging.
// Cached indicates if workspace was already existing.
type Workspace struct {
	Dir    string
	Cached bool
	keep   bool
}

// CacheDirEnv names the environment variable with the name of the cache directory.
const CacheDirEnv = "KPLAN_CACHEDIR"

// New creates a workspace. With debug output enabled, it is DebugDir, emptied
// first and kept afterwards so it can be inspected; otherwise it is a new kplan-*
// directory in the temp directory that Close removes.
func New(dirName string, log *diag.Logger) (*Workspace, error) {
	var dir string
	cached := false
	keep := true
	if log.IsDebug() {
		dir = filepath.Join(os.TempDir(), constants.DebugName)
		fmt.Fprintf(os.Stderr, "Workspace %q: remove first\n", dir)
		if err := os.RemoveAll(dir); err != nil {
			return nil, err
		}
		fmt.Fprintf(os.Stderr, "Workspace %q: create\n", dir)
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, err
		}
		log.Debugf("Workspace (kept): %s", dir)
	} else if dirName == "" {
		tmpdir, err := os.MkdirTemp("", "kplan-")
		if err != nil {
			return nil, fmt.Errorf("temp dir: unable to create: %s", err)
		}
		keep = false
		dir = tmpdir
	} else {
		dir = filepath.Join(cacheRoot(), dirName)
		// the use is recorded first, so that a cleanup does not remove it (see removeEntry)
		Touch(dir)
		_, err := os.Stat(dir)
		if err == nil {
			cached = true
		} else {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("cache dir: unable to create: %s", err)
			}
			Touch(dir)
			cached = false
		}
	}
	// return &Workspace{Dir: cacheDir, Cached: cached, keep: true}, nil
	return &Workspace{Dir: dir, Cached: cached, keep: keep}, nil
}

// Close removes the workspace unless it is kept.
func (w *Workspace) Close() error {
	if w.keep {
		return nil
	}
	return os.RemoveAll(w.Dir)
}

// cacheRoot returns the directory of the cached workspaces: $KPLAN_CACHEDIR, else kplan in
// $XDG_CACHE_HOME (on every system), else in the system's cache directory (~/.cache on Linux,
// ~/Library/Caches on macOS), else, without a home directory, kplan-cache in the temp directory.
func cacheRoot() string {
	if dir, ok := os.LookupEnv(CacheDirEnv); ok {
		return dir
	}
	if dir := os.Getenv("XDG_CACHE_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, constants.CacheName)
	}
	if dir, err := os.UserCacheDir(); err == nil {
		return filepath.Join(dir, constants.CacheName)
	}
	return filepath.Join(os.TempDir(), constants.TempCacheName)
}

// Root returns the cache directory (see cacheRoot).
func Root() string { return cacheRoot() }

// Lookup returns the cached workspace dirName if it exists (Cached), else nil.
// With debug output enabled there is no cache: it returns nil.
func Lookup(dirName string, log *diag.Logger) *Workspace {
	if log.IsDebug() {
		return nil
	}
	dir := filepath.Join(cacheRoot(), dirName)
	Touch(dir)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil
	}
	return &Workspace{Dir: dir, Cached: true, keep: true}
}

// NewStaging creates a workspace for modules whose cache key is not known yet: a
// new .staging-* directory in the cache directory, which Install can rename to
// the cache key (both on the same file system), or Close removes. With debug
// output enabled, it is the debug workspace, as for New.
func NewStaging(log *diag.Logger) (*Workspace, error) {
	if log.IsDebug() {
		return New("", log)
	}
	root := cacheRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("cache dir: unable to create: %s", err)
	}
	dir, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return nil, fmt.Errorf("cache dir: unable to create: %s", err)
	}
	return &Workspace{Dir: dir}, nil
}

// Install makes a staging workspace the cached workspace dirName, as New(dirName)
// would return it. If that exists already (Cached), the staging workspace is left
// for Close to remove. A debug workspace is returned as it is, not Cached.
func (w *Workspace) Install(dirName string) (*Workspace, error) {
	if w.keep {
		return &Workspace{Dir: w.Dir, keep: true}, nil
	}
	dir := filepath.Join(cacheRoot(), dirName)
	Touch(dir)
	if _, err := os.Stat(dir); err == nil {
		return &Workspace{Dir: dir, Cached: true, keep: true}, nil
	}
	Touch(w.Dir)
	if err := os.Rename(w.Dir, dir); err != nil {
		// Another run may have installed it in the meantime.
		if _, statErr := os.Stat(dir); statErr == nil {
			return &Workspace{Dir: dir, Cached: true, keep: true}, nil
		}
		return nil, fmt.Errorf("cache dir: unable to install workspace: %s", err)
	}
	w.Dir, w.keep = dir, true
	return &Workspace{Dir: dir, keep: true}, nil
}
