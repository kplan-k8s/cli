// Package source downloads modules (oci, git) into the workspace and returns the
// digest that pins them in the lock file, and copies the directories of path
// sources.
package source

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"

	"oras.land/oras-go/v2/registry/remote/auth"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/fsutil"
	"github.com/kplan-k8s/cli/internal/runner"
	"github.com/kplan-k8s/cli/internal/spec"
)

// Fetcher downloads modules into Root/<module name>. It is not safe for
// concurrent use.
type Fetcher struct {
	// Root is the workspace directory. Modules are materialised as its
	// subdirectories.
	Root   string
	Runner *runner.Runner
	Log    *diag.Logger
	// HTTPClient is the base client for registries; nil means oras-go's
	// default client with retries. Tests use it to trust a test server.
	HTTPClient *http.Client
	// Memo, if set, keeps the modules fetched by version and the tags listed, for the
	// other Fetchers sharing it (see Memo).
	Memo *Memo

	client  *auth.Client
	credErr atomic.Pointer[error] // the last failure of the credential helper
}

// Fetch downloads module name from an oci or git source into Root/name and
// returns its digest: the manifest digest for oci, the commit hash for git. The
// directory must not exist yet. Path sources are copied with CopyDir.
func (f *Fetcher) Fetch(ctx context.Context, name string, src spec.Source) (string, error) {
	dir, err := f.moduleDir(name)
	if err != nil {
		return "", err
	}
	if digest, ok, err := f.Memo.get(src, dir); ok || err != nil {
		if err != nil {
			return "", fmt.Errorf("module '%s': %w", name, err)
		}
		f.Log.Debugf("Fetch: %s %s from the memo", src.URL, src.Version)
		return digest, nil
	}
	var digest string
	switch src.Type {
	case spec.OCI:
		digest, err = f.fetchOCI(ctx, src.URL, string(src.Version), false, dir)
	case spec.Git:
		digest, err = f.fetchGit(ctx, src.URL, string(src.Version), dir)
	default:
		err = fmt.Errorf("invalid source type %q", src.Type)
	}
	if err != nil {
		return "", fmt.Errorf("module '%s': %w", name, err)
	}
	if err := f.Memo.put(src, dir, digest); err != nil {
		return "", fmt.Errorf("module '%s': %w", name, err)
	}
	return digest, nil
}

// FetchDigest downloads the oci module name by its manifest digest, as a lock records it,
// into Root/name, so that a tag moved since is not even fetched. The directory must not
// exist yet.
func (f *Fetcher) FetchDigest(ctx context.Context, name string, src spec.Source, digest string) error {
	if src.Type != spec.OCI {
		return fmt.Errorf("module '%s': only oci modules are fetched by digest", name)
	}
	dir, err := f.moduleDir(name)
	if err != nil {
		return err
	}
	if _, err := f.fetchOCI(ctx, src.URL, digest, true, dir); err != nil {
		return fmt.Errorf("module '%s' %s: %w", name, src.Version, err)
	}
	return nil
}

// moduleDir creates the directory Root/name of a module; it must not exist yet.
func (f *Fetcher) moduleDir(name string) (string, error) {
	if err := spec.ValidateModuleName(name); err != nil {
		return "", err
	}
	if err := os.MkdirAll(f.Root, 0o755); err != nil {
		return "", err
	}
	dir := filepath.Join(f.Root, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", fmt.Errorf("module '%s': %w", name, err)
	}
	return dir, nil
}

// CopyDir copies the directory src into Root/name, for a path source; url is the
// source as written, for messages. An existing copy is replaced. Symbolic links
// must resolve into confine, and Root itself is not copied if it lies inside src.
func (f *Fetcher) CopyDir(name, url, src, confine string) error {
	if err := spec.ValidateModuleName(name); err != nil {
		return err
	}
	fi, err := os.Stat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("module '%s': path source %q: %s not found", name, url, src)
	}
	if err != nil {
		return fmt.Errorf("module '%s': %w", name, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("module '%s': path source %q is not a directory", name, url)
	}
	dir := filepath.Join(f.Root, name)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("module '%s': %w", name, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("module '%s': %w", name, err)
	}
	f.Log.Debugf("Copy: %s to %s", src, dir)
	if err := fsutil.CopyTree(src, dir, fsutil.CopyOptions{Confine: confine, Skip: []string{".git"}, Exclude: f.Root}); err != nil {
		return fmt.Errorf("module '%s': path source %q: %w", name, url, err)
	}
	return nil
}
