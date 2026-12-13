package source

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content/file"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"

	"github.com/kplan-k8s/cli/internal/ocitest"
	"github.com/kplan-k8s/cli/internal/spec"
)

// testRegistry starts a TLS registry and isolates the Docker config.
func testRegistry(t *testing.T, reg *ocitest.Registry) (*httptest.Server, string) {
	t.Helper()
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	srv := httptest.NewUnstartedServer(reg)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // clients closing idle connections
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, strings.TrimPrefix(srv.URL, "https://")
}

// push uploads the files and directories in dir (names relative to dir) as an
// artifact tagged tag, the way `oras push` does, and returns the manifest digest.
func push(t *testing.T, srv *httptest.Server, ref, dir string, names ...string) string {
	t.Helper()
	ctx := context.Background()
	store, err := file.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.TarReproducible = true
	var layers []ocispec.Descriptor
	for _, n := range names {
		d, err := store.Add(ctx, n, "", filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		layers = append(layers, d)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.kplan.test", oras.PackManifestOptions{Layers: layers})
	if err != nil {
		t.Fatal(err)
	}
	i := strings.LastIndex(ref, ":")
	repoName, tag := ref[:i], ref[i+1:]
	if err := store.Tag(ctx, desc, tag); err != nil {
		t.Fatal(err)
	}
	repo, err := remote.NewRepository(repoName)
	if err != nil {
		t.Fatal(err)
	}
	repo.Client = &auth.Client{Client: srv.Client()}
	if _, err := oras.Copy(ctx, store, tag, repo, tag, oras.DefaultCopyOptions); err != nil {
		t.Fatal(err)
	}
	return desc.Digest.String()
}

// writeTgz writes a gzip-compressed tar with the given files.
func writeTgz(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(content))
	}
	for _, c := range []interface{ Close() error }{tw, gz, f} {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// artifact builds the shapes kplan modules come in: a plain file, a .tgz that
// must be extracted, and a directory (which oras packs and unpacks itself).
func artifact(t *testing.T) string {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "schema.k"), []byte("schema = 1\n"), 0o644)
	writeTgz(t, filepath.Join(dir, "engine.tgz"), map[string]string{"./kplan.yaml": "kind: KPlanEngine\n", "./lib/engine.k": "engine = 1\n"})
	os.MkdirAll(filepath.Join(dir, "models", "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "models", "sub", "m.k"), []byte("m = 1\n"), 0o644)
	return dir
}

func newFetcher(t *testing.T, srv *httptest.Server) *Fetcher {
	f := &Fetcher{Root: t.TempDir(), Runner: testRunner(), Log: quiet}
	if srv != nil {
		f.HTTPClient = srv.Client()
	}
	return f
}

func TestFetchOCI(t *testing.T) {
	srv, host := testRegistry(t, ocitest.New())
	want := push(t, srv, host+"/kplan/engine:1.30", artifact(t), "schema.k", "engine.tgz", "models")

	f := newFetcher(t, srv)
	got, err := f.Fetch(context.Background(), "engine", spec.Source{Type: spec.OCI, URL: host + "/kplan/engine", Version: spec.Version("1.30")})
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("digest = %s, want the manifest digest %s", got, want)
	}
	if tree := listTree(t, filepath.Join(f.Root, "engine")); tree != "kplan.yaml lib/ lib/engine.k models/ models/sub/ models/sub/m.k schema.k" {
		t.Errorf("files = %s", tree)
	}
}

func TestFetchOCISizeLimit(t *testing.T) {
	defer func(v int64) { maxArtifactBytes = v }(maxArtifactBytes)
	maxArtifactBytes = 100
	srv, host := testRegistry(t, ocitest.New())
	push(t, srv, host+"/kplan/engine:1.0", artifact(t), "schema.k", "engine.tgz", "models")
	f := newFetcher(t, srv)
	_, err := f.Fetch(context.Background(), "engine", spec.Source{Type: spec.OCI, URL: host + "/kplan/engine", Version: "1.0"})
	if err == nil || !strings.Contains(err.Error(), "artifact larger than 100 bytes") {
		t.Errorf("error = %v", err)
	}
}

func TestFetchOCIErrors(t *testing.T) {
	srv, host := testRegistry(t, ocitest.New())
	push(t, srv, host+"/kplan/engine:1.0", artifact(t), "schema.k")
	tests := []struct{ url, version, want string }{
		{host + "/kplan/engine", "9.9.9", "not found"},
		{host + "/kplan/other", "1.0", "not found"},
		{host + "/kplan/engine:1.0", "1.0", "invalid OCI url"},
		{host + "/kplan/engine@sha256:" + strings.Repeat("0", 64), "1.0", "invalid OCI url"},
		{"not a reference", "1.0", "invalid OCI url"},
		{host + "/kplan/engine", "-bad", "invalid OCI version"},
		{host + "/kplan/engine", "a/b", "invalid OCI version"},
	}
	for _, tt := range tests {
		f := newFetcher(t, srv)
		_, err := f.Fetch(context.Background(), "engine", spec.Source{Type: spec.OCI, URL: tt.url, Version: spec.Version(tt.version)})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s:%s: error = %v, want %q", tt.url, tt.version, err, tt.want)
		}
	}
}

// A lock's module is pulled by its digest: a tag moved since is not even fetched.
func TestFetchDigest(t *testing.T) {
	srv, host := testRegistry(t, ocitest.New())
	first := artifact(t)
	locked := push(t, srv, host+"/kplan/engine:1.0", first, "schema.k")
	moved := artifact(t)
	os.WriteFile(filepath.Join(moved, "schema.k"), []byte("schema = 2\n"), 0o644)
	push(t, srv, host+"/kplan/engine:1.0", moved, "schema.k")
	src := spec.Source{Type: spec.OCI, URL: host + "/kplan/engine", Version: spec.Version("1.0")}

	f := newFetcher(t, srv)
	if err := f.FetchDigest(context.Background(), "engine", src, locked); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(f.Root, "engine", "schema.k")); string(data) != "schema = 1\n" {
		t.Errorf("schema.k = %q, want the locked artifact", data)
	}
	if got, err := newFetcher(t, srv).Fetch(context.Background(), "engine", src); err != nil || got == locked {
		t.Errorf("by tag: %s, %v; want the moved tag's digest", got, err)
	}

	for digest, want := range map[string]string{
		"sha256:" + strings.Repeat("0", 64): "not found",
		"1.0":                               "invalid digest",
	} {
		if err := newFetcher(t, srv).FetchDigest(context.Background(), "engine", src, digest); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("digest %s: error = %v, want %q", digest, err, want)
		}
	}
}

// The CMP mounts a Docker config; credentials must come from there.
func TestFetchOCIUsesDockerConfig(t *testing.T) {
	reg := ocitest.New()
	srv, host := testRegistry(t, reg)
	reg.Username, reg.Password = "", ""
	push(t, srv, host+"/private/mod:1", artifact(t), "schema.k")
	reg.Username, reg.Password = "robot", "s3cret-pass"
	src := spec.Source{Type: spec.OCI, URL: host + "/private/mod", Version: spec.Version("1")}

	if _, err := newFetcher(t, srv).Fetch(context.Background(), "m", src); err == nil {
		t.Fatal("fetch without credentials succeeded")
	} else if !strings.Contains(err.Error(), "credential not found") {
		t.Errorf("error without credentials = %v", err)
	}

	writeDockerConfig(t, host, "robot", "wrong-pass")
	_, err := newFetcher(t, srv).Fetch(context.Background(), "m", src)
	if err == nil {
		t.Fatal("fetch with wrong credentials succeeded")
	}
	if strings.Contains(err.Error(), "wrong-pass") || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString([]byte("robot:wrong-pass"))) {
		t.Errorf("error reveals the credentials: %v", err)
	}

	writeDockerConfig(t, host, "robot", "s3cret-pass")
	if _, err := newFetcher(t, srv).Fetch(context.Background(), "m", src); err != nil {
		t.Errorf("fetch with credentials from $DOCKER_CONFIG: %v", err)
	}
}

// A credential helper that fails (secretservice without a desktop session, over
// ssh) must not stop access to public repositories, and a repository refusing
// access reports the helper's error.
func TestFetchOCIFailingCredentialHelper(t *testing.T) {
	reg := ocitest.New()
	srv, host := testRegistry(t, reg)
	push(t, srv, host+"/public/mod:1", artifact(t), "schema.k")

	bin := t.TempDir()
	helper := "#!/bin/sh\necho 'Cannot autolaunch D-Bus without X11 $DISPLAY'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "docker-credential-kplantest"), []byte(helper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"credsStore":"kplantest"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONFIG", dir)

	f := newFetcher(t, srv)
	if _, err := f.Fetch(context.Background(), "m", spec.Source{Type: spec.OCI, URL: host + "/public/mod", Version: spec.Version("1")}); err != nil {
		t.Errorf("fetch of a public repository: %v", err)
	}
	if _, err := f.Tags(context.Background(), spec.Source{Type: spec.OCI, URL: host + "/public/mod"}); err != nil {
		t.Errorf("tags of a public repository: %v", err)
	}

	reg.Username, reg.Password = "robot", "s3cret-pass"
	_, err := newFetcher(t, srv).Fetch(context.Background(), "m2", spec.Source{Type: spec.OCI, URL: host + "/public/mod", Version: spec.Version("1")})
	if err == nil || !strings.Contains(err.Error(), "D-Bus") {
		t.Errorf("error of a private repository = %v, want the helper's error", err)
	}
}

func writeDockerConfig(t *testing.T, host, user, pass string) {
	t.Helper()
	dir := t.TempDir()
	cfg := `{"auths":{"` + host + `":{"auth":"` + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)) + `"}}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONFIG", dir)
}

// TestFetchOCIMatchesOrasCLI compares the result with what the Python
// implementation did: `oras pull` followed by `tar xf` of each *.tgz. The
// artifact is pushed with the real oras CLI. Skipped if oras is not installed.
func TestFetchOCIMatchesOrasCLI(t *testing.T) {
	for _, tool := range []string{"oras", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	srv, host := testRegistry(t, ocitest.New())
	src := artifact(t)
	os.WriteFile(filepath.Join(src, "run.sh"), []byte("#!/bin/sh\n"), 0o755)
	ref := host + "/kplan/platform:0.0.9"
	run(t, src, "oras", "push", "--insecure", ref, "schema.k", "engine.tgz", "models", "run.sh")

	// What the Python implementation did.
	digest := strings.TrimSpace(run(t, "", "oras", "resolve", "--insecure", ref))
	pyDir := t.TempDir()
	run(t, "", "oras", "pull", "--insecure", host+"/kplan/platform@"+digest, "--output", pyDir)
	run(t, "", "tar", "xf", filepath.Join(pyDir, "engine.tgz"), "-C", pyDir)
	os.Remove(filepath.Join(pyDir, "engine.tgz"))

	f := newFetcher(t, srv)
	got, err := f.Fetch(context.Background(), "platform", spec.Source{Type: spec.OCI, URL: host + "/kplan/platform", Version: spec.Version("0.0.9")})
	if err != nil {
		t.Fatal(err)
	}
	if got != digest {
		t.Errorf("digest = %s, oras resolve says %s", got, digest)
	}
	if want, have := describeTree(t, pyDir), describeTree(t, filepath.Join(f.Root, "platform")); have != want {
		t.Errorf("tree differs from oras pull + tar xf:\n--- oras\n%s\n--- kplan\n%s", want, have)
	}
}

func run(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}
