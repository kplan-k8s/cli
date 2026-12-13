package source

import (
	"context"
	"fmt"
	"path"
	"strings"

	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote"

	"github.com/kplan-k8s/cli/internal/spec"
)

// Tags lists the versions a module source offers: the tags of its OCI repository or
// of its git repository. Path sources have none.
func (f *Fetcher) Tags(ctx context.Context, src spec.Source) ([]string, error) {
	key := spec.Source{Type: src.Type, URL: src.URL}
	if tags, ok := f.Memo.getTags(key); ok {
		return tags, nil
	}
	var tags []string
	var err error
	switch src.Type {
	case spec.OCI:
		tags, err = f.ociTags(ctx, src.URL)
	case spec.Git:
		tags, err = f.gitTags(ctx, src.URL)
	default:
		return nil, fmt.Errorf("%s sources have no published versions", src.Type)
	}
	if err == nil {
		f.Memo.putTags(key, tags)
	}
	return tags, err
}

func (f *Fetcher) ociTags(ctx context.Context, url string) ([]string, error) {
	ref, err := registry.ParseReference(url)
	if err != nil || ref.Reference != "" {
		return nil, fmt.Errorf("invalid OCI url %q: want registry/repository without tag or digest", url)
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
	f.Log.Debugf("OCI: list tags of %s", url)
	var tags []string
	err = repo.Tags(ctx, "", func(page []string) error {
		tags = append(tags, page...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list tags of %s: %w", url, f.authError(err))
	}
	return tags, nil
}

func (f *Fetcher) gitTags(ctx context.Context, url string) ([]string, error) {
	if err := validateGitURL(url); err != nil {
		return nil, err
	}
	out, err := f.Runner.Run(ctx, "", "git", "ls-remote", "--tags", "--refs", "--", url)
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, line := range strings.Split(out, "\n") {
		if _, ref, ok := strings.Cut(line, "\t"); ok {
			if tag, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
				tags = append(tags, tag)
			}
		}
	}
	return tags, nil
}

// CustomURLs returns where the module at url is looked for in the OCI base custom
// (CUSTOM_OCI), in this order: custom/<path of url without the registry>, then without its
// first element, and so on, down to custom/<last element of url>. For
// ghcr.io/kplan-k8s/packages/messaging/mosquitto: custom/kplan-k8s/packages/messaging/mosquitto,
// custom/packages/messaging/mosquitto, custom/messaging/mosquitto, custom/mosquitto. None if
// custom is empty or url is in it already.
func CustomURLs(custom, url string) []string {
	custom = strings.TrimRight(strings.TrimPrefix(custom, "oci://"), "/")
	url = strings.TrimRight(strings.TrimPrefix(url, "oci://"), "/")
	if custom == "" || url == "" || strings.HasPrefix(url+"/", custom+"/") {
		return nil // no CUSTOM_OCI, or url is in it already
	}
	elems := strings.Split(url, "/")
	if len(elems) > 1 {
		elems = elems[1:] // the registry
	}
	var urls []string
	for i := range elems {
		if u := custom + "/" + path.Join(elems[i:]...); u != url {
			urls = append(urls, u)
		}
	}
	return urls
}
