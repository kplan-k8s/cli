package source

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"

	"github.com/kplan-k8s/cli/internal/ocitest"
	"github.com/kplan-k8s/cli/internal/spec"
)

func module(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"kcl.mod":    "[package]\nname = \"kubectl\"\nedition = \"v0.13.1\"\nversion = \"1.31.0\"\ndescription = \"kubectl in a job\"\n\n[dependencies]\nschema = { oci = \"oci://r.example.com/schema\", tag = \"0.1.1\" }\n",
		"kplan.yaml": "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nname: kubectl\nversion: 1.31.0\n",
		"kubectl.k":  "x = 1\n",
		"sub/b.k":    "y = 2\n",
	}
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A pushed module is fetched with its files, in the format of `kcl mod push`; the same files
// give the same digest.
func TestPush(t *testing.T) {
	srv, host := testRegistry(t, ocitest.New())
	dir := module(t)
	repo := host + "/kplan/administration/kubectl"

	pushed, err := newFetcher(t, srv).Push(context.Background(), dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	if pushed.Ref != repo+":1.31.0" || !strings.HasPrefix(pushed.Digest, "sha256:") {
		t.Errorf("pushed = %+v", pushed)
	}
	again, err := newFetcher(t, srv).Push(context.Background(), dir, "oci://"+repo+"/")
	if err != nil || again.Digest != pushed.Digest {
		t.Errorf("second push: %+v, %v; want digest %s", again, err, pushed.Digest)
	}

	f := newFetcher(t, srv)
	digest, err := f.Fetch(context.Background(), "packages", spec.Source{Type: spec.OCI, URL: repo, Version: "1.31.0"})
	if err != nil || digest != pushed.Digest {
		t.Fatalf("fetch: %s, %v", digest, err)
	}
	for name, want := range map[string]string{"kubectl.k": "x = 1\n", "sub/b.k": "y = 2\n", "kplan.yaml": "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\nname: kubectl\nversion: 1.31.0\n"} {
		if got, err := os.ReadFile(filepath.Join(f.Root, "packages", filepath.FromSlash(name))); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}

	// the manifest as kcl mod push writes it
	r, err := remote.NewRepository(repo)
	if err != nil {
		t.Fatal(err)
	}
	r.Client = srv.Client()
	desc, rc, err := r.FetchReference(context.Background(), "1.31.0")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := content.ReadAll(rc, desc)
	rc.Close()
	var m ocispec.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m.ArtifactType != kclModuleMediaType || len(m.Layers) != 1 || m.Layers[0].MediaType != kclModuleMediaType ||
		m.Layers[0].Annotations[ocispec.AnnotationTitle] != "kubectl_1.31.0.tgz" ||
		m.Annotations["org.kcllang.package.name"] != "kubectl" || m.Annotations["org.kcllang.package.version"] != "1.31.0" ||
		m.Annotations["org.kcllang.package.description"] != "kubectl in a job" {
		t.Errorf("manifest = %s", data)
	}
}

func TestPushErrors(t *testing.T) {
	srv, host := testRegistry(t, ocitest.New())
	f := newFetcher(t, srv)

	if _, err := f.Push(context.Background(), t.TempDir(), host+"/m"); err == nil || !strings.Contains(err.Error(), "kcl.mod") {
		t.Errorf("no kcl.mod: %v", err)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "kcl.mod"), []byte("[package]\nname = \"m\"\n\n[dependencies]\nversion = \"1.0\"\n"), 0o644)
	if _, err := f.Push(context.Background(), dir, host+"/m"); err == nil || !strings.Contains(err.Error(), "name and version are required") {
		t.Errorf("version only in [dependencies]: %v", err)
	}
	dir = module(t)
	if err := os.Symlink("kubectl.k", filepath.Join(dir, "link.k")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Push(context.Background(), dir, host+"/m"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("symbolic link: %v", err)
	}
	if _, err := f.Push(context.Background(), module(t), host+"/m:1.0"); err == nil || !strings.Contains(err.Error(), "without tag") {
		t.Errorf("repository with tag: %v", err)
	}
}
