package versions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/layers"
	"github.com/kplan-k8s/cli/internal/source"
	"github.com/kplan-k8s/cli/internal/spec"
)

// ListOptions are the options of List.
type ListOptions struct {
	// Target is a package or platform directory (or its kplan.yaml), or the URL of an OCI
	// repository (registry/repository, without tag; oci:// is optional).
	Target string
	// CustomOCI is the OCI base a package or platform directory is published below: a package
	// as <base>/packages/<category>/<name>, a platform as <base>/platforms/<name>.
	CustomOCI string
	Latest    bool // print only the newest version
	Log       *diag.Logger
	Stdout    io.Writer

	httpClient *http.Client // tests: a client trusting the test registry
}

// List prints the versions published in an OCI repository, newest first, one per line: of
// opts.Target's repository, or of the repository a package or platform directory is
// published to. Tags that are no release version (latest, a digest, 1.2.0-rc.1) are left out.
func List(ctx context.Context, opts ListOptions) error {
	url, err := RepositoryOf(opts.Target, opts.CustomOCI)
	if err != nil {
		return err
	}
	opts.Log.Verbosef("Versions of %s", url)
	f := &source.Fetcher{Log: opts.Log, HTTPClient: opts.httpClient}
	tags, err := f.Tags(ctx, spec.Source{Type: spec.OCI, URL: url})
	if err != nil {
		if s := err.Error(); strings.Contains(s, "denied") || strings.Contains(s, "NAME_UNKNOWN") || strings.Contains(s, "404") {
			// ghcr.io answers 403 for a repository that does not exist
			return fmt.Errorf("%w (nothing published there yet, or no read access)", err)
		}
		return err
	}
	var releases []string
	for _, t := range tags {
		if _, ok := parse(t); ok {
			releases = append(releases, t)
		}
	}
	if len(releases) == 0 {
		return fmt.Errorf("%s: no release versions published (%d other tags)", diag.Redact(url), len(tags))
	}
	slices.SortFunc(releases, func(a, b string) int { return compare(b, a) })
	if opts.Latest {
		releases = releases[:1]
	}
	for _, v := range releases {
		fmt.Fprintln(opts.Stdout, v)
	}
	return nil
}

// RepositoryOf returns the OCI repository of target: a URL as it is (without oci://), or for
// a package or platform directory, the repository below base it is published to.
func RepositoryOf(target, base string) (string, error) {
	if target == "" {
		return "", errors.New("a package or platform directory, or a registry URL, is missing")
	}
	dir := target
	if filepath.Base(dir) == spec.ManifestFile {
		dir = filepath.Dir(dir)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		url := strings.TrimSuffix(strings.TrimPrefix(target, "oci://"), "/")
		host, _, ok := strings.Cut(url, "/")
		if !ok || !strings.ContainsAny(host, ".:") && host != "localhost" {
			return "", fmt.Errorf("%s: no such directory, nor a registry URL (registry/repository, e.g. ghcr.io/kplan-k8s/platforms/reference)", target)
		}
		return url, nil
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s: not a directory", target)
	}
	var h struct {
		Kind string `yaml:"kind"`
	}
	manifest := filepath.Join(dir, spec.ManifestFile)
	if err := spec.ReadYAML(manifest, &h); err != nil {
		return "", fmt.Errorf("%s: no package or platform: %w", target, err)
	}
	base = strings.TrimSuffix(strings.TrimPrefix(base, "oci://"), "/")
	var repo string
	switch h.Kind {
	case spec.KindPackage:
		p, err := spec.LoadPackage(manifest)
		if err != nil {
			return "", err
		}
		name := p.Name
		if name == "" {
			abs, err := filepath.Abs(dir)
			if err != nil {
				return "", err
			}
			name = filepath.Base(abs)
		}
		repo = "packages/" + name
		if p.Category != "" {
			repo = "packages/" + p.Category + "/" + name
		}
	case spec.KindPlatform:
		if !layers.IsLeaf(dir) {
			return "", fmt.Errorf("%s: a base of platforms (no version), not published itself; name one of its platforms", target)
		}
		p, err := layers.Find(dir)
		if err != nil {
			return "", err
		}
		repo = "platforms/" + p.Name
	default:
		return "", fmt.Errorf("%s: a %s; versions list takes a package or platform directory, or a registry URL", target, h.Kind)
	}
	if base == "" {
		return "", fmt.Errorf("%s is published as <oci>/%s: set CUSTOM_OCI or --oci to the registry base, or give the registry URL", target, repo)
	}
	return base + "/" + repo, nil
}
