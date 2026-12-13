package source

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/ocitest"
	"github.com/kplan-k8s/cli/internal/spec"
)

func TestTagsOCI(t *testing.T) {
	srv, host := testRegistry(t, ocitest.New())
	for _, tag := range []string{"0.0.9", "0.0.10", "latest"} {
		push(t, srv, host+"/kplan/engine:"+tag, artifact(t), "schema.k")
	}
	tags, err := newFetcher(t, srv).Tags(context.Background(), spec.Source{Type: spec.OCI, URL: host + "/kplan/engine"})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(tags)
	if strings.Join(tags, " ") != "0.0.10 0.0.9 latest" {
		t.Errorf("tags = %v", tags)
	}
	if _, err := newFetcher(t, srv).Tags(context.Background(), spec.Source{Type: spec.OCI, URL: host + "/kplan/none"}); err == nil {
		t.Error("tags of a missing repository: no error")
	}
}

func TestTagsGit(t *testing.T) {
	url, _ := gitRepo(t)
	tags, err := newFetcher(t, nil).Tags(context.Background(), spec.Source{Type: spec.Git, URL: url})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tags, " ") != "0.0.86" {
		t.Errorf("tags = %v", tags)
	}
}

func TestTagsInvalid(t *testing.T) {
	f := newFetcher(t, nil)
	for _, src := range []spec.Source{
		{Type: spec.Path, URL: "packages/x"},
		{Type: spec.Git, URL: "--upload-pack=x"},
		{Type: spec.OCI, URL: "reg.example.com/r:1.0"},
	} {
		if _, err := f.Tags(context.Background(), src); err == nil {
			t.Errorf("%+v: no error", src)
		}
	}
}

func TestCustomURLs(t *testing.T) {
	for _, tt := range []struct {
		custom, url string
		want        []string
	}{
		{"oci://r.example.com/test/", "ghcr.io/kplan-k8s/packages/messaging/mosquitto",
			[]string{"r.example.com/test/kplan-k8s/packages/messaging/mosquitto", "r.example.com/test/packages/messaging/mosquitto", "r.example.com/test/messaging/mosquitto", "r.example.com/test/mosquitto"}},
		{"r.example.com/test", "oci://ghcr.io/kplan-k8s/engine", []string{"r.example.com/test/kplan-k8s/engine", "r.example.com/test/engine"}},
		{"r.example.com/test", "r.example.com/test/engine", nil}, // the url itself
		{"", "ghcr.io/kplan-k8s/engine", nil},
	} {
		if got := CustomURLs(tt.custom, tt.url); strings.Join(got, " ") != strings.Join(tt.want, " ") {
			t.Errorf("CustomURLs(%q, %q) = %q, want %q", tt.custom, tt.url, got, tt.want)
		}
	}
}
