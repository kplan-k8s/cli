package versions

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/ocitest"
)

func TestList(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	srv := httptest.NewTLSServer(ocitest.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "https://")
	tag := func(repo, version string) {
		body := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[]}`
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/v2/"+repo+"/manifests/"+version, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		resp, err := srv.Client().Do(req)
		if err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("push %s:%s: %v %v", repo, version, err, resp)
		}
		resp.Body.Close()
	}
	for _, v := range []string{"0.9.0", "0.10.0", "0.10.0.1", "latest", "1.0.0-rc.1"} {
		tag("kplan/platforms/prod", v)
	}
	tag("kplan/packages/user-apps/media/navidrome", "0.65.0")
	tag("kplan/other", "latest")

	root := t.TempDir()
	write := func(p, content string) {
		f := filepath.Join(root, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(f), 0o755)
		if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("platforms/kplan.yaml", "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\n")
	write("platforms/prod/kplan.yaml", "apiVersion: kplan.io/v1alpha2\nkind: KPlanPlatform\nversion: 0.10.0\n")
	write("lib/media/navidrome/kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlanPackage\ncategory: user-apps/media\nversion: 0.65.0\nspec:\n  schema:\n    version: 0.1.17\n")
	write("engine/kplan.yaml", "apiVersion: kplan.io/v1alpha1\nkind: KPlanEngine\nversion: 0.1.0\n")

	list := func(target, base string, latest bool) (string, error) {
		var out bytes.Buffer
		err := List(context.Background(), ListOptions{Target: target, CustomOCI: base, Latest: latest,
			Log: diag.New(io.Discard, false, false), Stdout: &out, httpClient: srv.Client()})
		return out.String(), err
	}
	base := "oci://" + host + "/kplan/"
	for _, c := range []struct {
		target, base string
		latest       bool
		want         string
	}{
		{"oci://" + host + "/kplan/platforms/prod", "", false, "0.10.0.1\n0.10.0\n0.9.0\n"},
		{host + "/kplan/platforms/prod", "", true, "0.10.0.1\n"},
		{filepath.Join(root, "platforms", "prod"), base, false, "0.10.0.1\n0.10.0\n0.9.0\n"},
		{filepath.Join(root, "platforms", "prod", "kplan.yaml"), base, true, "0.10.0.1\n"},
		{filepath.Join(root, "lib", "media", "navidrome"), base, false, "0.65.0\n"},
	} {
		got, err := list(c.target, c.base, c.latest)
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.target, got, err, c.want)
		}
	}
	for target, msg := range map[string]string{
		host + "/kplan/other":                         "no release versions",
		filepath.Join(root, "platforms"):              "a base of platforms",
		filepath.Join(root, "engine"):                 "a KPlanEngine",
		filepath.Join(root, "nowhere"):                "nor a registry URL",
		filepath.Join(root, "platforms", "prod") + "": "set CUSTOM_OCI or --oci",
	} {
		b := base
		if strings.Contains(msg, "CUSTOM_OCI") {
			b = ""
		}
		if _, err := list(target, b, false); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: %v, want %q", target, err, msg)
		}
	}
}
