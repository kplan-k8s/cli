package source

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content/file"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"oras.land/oras-go/v2/registry/remote/errcode"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// fetchOCI resolves url:version (byDigest: url@version) to its manifest digest and pulls
// the artifact's files into dir.
func (f *Fetcher) fetchOCI(ctx context.Context, url, version string, byDigest bool, dir string) (string, error) {
	repo, err := f.repository(url, version, byDigest)
	if err != nil {
		return "", err
	}
	f.Log.Debugf("OCI: resolve %s %s", url, version)
	desc, err := repo.Resolve(ctx, version)
	if err != nil {
		return "", f.authError(err) // oras-go's error names the reference
	}
	digest := desc.Digest.String()
	f.Log.Debugf("OCI: pull %s@%s to %s", url, digest, dir)

	store, err := file.New(dir)
	if err != nil {
		return "", err
	}
	// Like `oras pull`: write only layers with a file name (not the manifest or
	// config), unpack directories pushed by `oras push`, and refuse names that
	// leave dir (AllowPathTraversalOnWrite stays false).
	store.IgnoreNoName = true
	// CopyGraph rather than Copy: Copy would tag the manifest in the store, which
	// IgnoreNoName discarded. Fetched content is verified against its digest.
	opts := oras.DefaultCopyGraphOptions
	opts.PreCopy = limitSize(maxArtifactBytes)
	copyErr := oras.CopyGraph(ctx, repo, store, desc, opts)
	if err := store.Close(); err != nil && copyErr == nil {
		copyErr = err
	}
	if copyErr != nil {
		return "", fmt.Errorf("pull %s@%s: %w", url, digest, f.authError(copyErr))
	}

	archives, err := filepath.Glob(filepath.Join(dir, "*.tgz"))
	if err != nil {
		return "", err
	}
	for _, a := range archives {
		if fi, err := os.Lstat(a); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		f.Log.Debugf("OCI: extract %s", a)
		if err := extractArchive(a, dir); err != nil {
			return "", err
		}
		if err := os.Remove(a); err != nil {
			return "", err
		}
	}
	return digest, nil
}

// maxArtifactBytes limits the total size of one artifact's content.
var maxArtifactBytes int64 = 100 << 20

// limitSize returns a PreCopy hook that rejects an artifact whose blobs, as
// declared in its manifest, add up to more than limit bytes. oras-go verifies
// that each blob matches its declared size, and calls the hook concurrently.
func limitSize(limit int64) func(context.Context, ocispec.Descriptor) error {
	var total atomic.Int64
	return func(_ context.Context, d ocispec.Descriptor) error {
		if d.Size < 0 || total.Add(d.Size) > limit {
			return fmt.Errorf("artifact larger than %d bytes", limit)
		}
		return nil
	}
}

// repository validates url (a repository without tag or digest) and version (a
// tag, byDigest: a digest) and returns a client for the repository.
func (f *Fetcher) repository(url, version string, byDigest bool) (*remote.Repository, error) {
	ref, err := registry.ParseReference(url)
	if err != nil || ref.Reference != "" {
		return nil, fmt.Errorf("invalid OCI url %q: want registry/repository without tag or digest", url)
	}
	ref.Reference = version
	if byDigest {
		if err := ref.ValidateReferenceAsDigest(); err != nil {
			return nil, fmt.Errorf("invalid digest %q for %s", version, url)
		}
	} else if err := ref.ValidateReferenceAsTag(); err != nil {
		return nil, fmt.Errorf("invalid OCI version %q for %s: not a valid tag", version, url)
	}
	client, err := f.authClient()
	if err != nil {
		return nil, err
	}
	repo, err := remote.NewRepository(url)
	if err != nil {
		return nil, err
	}
	repo.Client = client
	return repo, nil
}

// authClient returns the HTTP client for registries, created on first use. It
// reads credentials from the Docker config file ($DOCKER_CONFIG/config.json or
// ~/.docker/config.json), including credential helpers configured there (see
// credential).
func (f *Fetcher) authClient() (*auth.Client, error) {
	if f.client != nil {
		return f.client, nil
	}
	store, err := credentials.NewStoreFromDocker(credentials.StoreOptions{})
	if err != nil {
		return nil, fmt.Errorf("read registry credentials: %w", err)
	}
	var base *http.Client = retry.DefaultClient
	if f.HTTPClient != nil {
		base = f.HTTPClient
	}
	f.client = &auth.Client{
		Client:     base,
		Cache:      auth.NewCache(),
		Credential: f.credential(credentials.Credential(store)),
	}
	return f.client, nil
}

// credential returns cred, but no credential where cred fails: a credential
// helper such as secretservice fails without a desktop session (over ssh), and
// public registries need none. A registry refusing access then reports the
// helper's error too (see authError).
func (f *Fetcher) credential(cred auth.CredentialFunc) auth.CredentialFunc {
	return func(ctx context.Context, host string) (auth.Credential, error) {
		c, err := cred(ctx, host)
		if err != nil {
			err = fmt.Errorf("read registry credentials for %s: %w", host, err)
			f.Log.Verbosef("%v; trying without", err)
			f.credErr.Store(&err)
			return auth.EmptyCredential, nil
		}
		return c, nil
	}
}

// authError adds the error of the credential helper, if it failed, to err, if
// the registry refused access.
func (f *Fetcher) authError(err error) error {
	credErr := f.credErr.Load()
	if credErr == nil {
		return err
	}
	var resp *errcode.ErrorResponse
	if errors.Is(err, auth.ErrBasicCredentialNotFound) ||
		errors.As(err, &resp) && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		return fmt.Errorf("%w (%v)", err, *credErr)
	}
	return err
}
