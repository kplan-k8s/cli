package kplan

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content/file"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/ocitest"
	"github.com/kplan-k8s/cli/internal/spec"
)

// pushFile uploads a module with one file, x.k, as repo:tag.
func pushFile(t *testing.T, srv *httptest.Server, repo, tag, content string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "x.k"), []byte(content), 0o644)
	store, err := file.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	layer, err := store.Add(ctx, "x.k", "", filepath.Join(dir, "x.k"))
	if err != nil {
		t.Fatal(err)
	}
	desc, err := oras.PackManifest(ctx, store, oras.PackManifestVersion1_1, "application/vnd.kplan.test", oras.PackManifestOptions{Layers: []ocispec.Descriptor{layer}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(ctx, desc, tag); err != nil {
		t.Fatal(err)
	}
	r, err := remote.NewRepository(repo)
	if err != nil {
		t.Fatal(err)
	}
	r.Client = &auth.Client{Client: srv.Client()}
	if _, err := oras.Copy(ctx, store, tag, r, tag, oras.DefaultCopyOptions); err != nil {
		t.Fatal(err)
	}
}

// With CUSTOM_OCI, an oci module comes from <CUSTOM_OCI>/<last element of its URL>
// if that has the version; the lock entry records the URL it was named by.
func TestFetchCustomOCI(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	srv := httptest.NewUnstartedServer(ocitest.New())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "https://")
	pushFile(t, srv, host+"/official/engine", "1.0.0", "official\n")
	pushFile(t, srv, host+"/custom/engine", "1.0.0", "custom\n")
	pushFile(t, srv, host+"/official/schema", "2.0.0", "official\n")

	var notes bytes.Buffer
	m := newModules(t.TempDir(), "kplan.yaml", ".", diag.New(io.Discard, false, false), io.Discard)
	m.fetcher.HTTPClient = srv.Client()
	m.customOCI, m.notes = "oci://"+host+"/custom/", &notes
	ctx := context.Background()
	engine := spec.Source{Type: spec.OCI, URL: host + "/official/engine", Version: "1.0.0"}
	if err := m.fetch(ctx, "engine", engine, ""); err != nil {
		t.Fatal(err)
	}
	e := m.entries["engine"]
	if e.Source.URL != host+"/custom/engine" || e.Requested != engine.URL || e.RequestedSource() != engine || e.Digest == "" {
		t.Errorf("engine entry = %+v", e)
	}
	if x, _ := os.ReadFile(filepath.Join(m.fetcher.Root, "engine", "x.k")); string(x) != "custom\n" {
		t.Errorf("engine/x.k = %q", x)
	}
	if notes.String() != "note: engine 1.0.0 from "+host+"/custom/engine (CUSTOM_OCI)\n" {
		t.Errorf("notes = %q", notes.String())
	}
	// not in CUSTOM_OCI: from its URL
	schema := spec.Source{Type: spec.OCI, URL: host + "/official/schema", Version: "2.0.0"}
	if err := m.fetch(ctx, "schema", schema, ""); err != nil {
		t.Fatal(err)
	}
	if e := m.entries["schema"]; e.Source != schema || e.Requested != "" {
		t.Errorf("schema entry = %+v", e)
	}
	// in neither
	err := m.fetch(ctx, "platform", spec.Source{Type: spec.OCI, URL: host + "/official/platform", Version: "3.0.0"}, "")
	if err == nil || !strings.Contains(err.Error(), "version 3.0.0 is not in "+host+"/custom/official/platform, "+host+"/custom/platform either") {
		t.Errorf("err = %v", err)
	}

	// The lock keeps both URLs; a spec naming the official one is current with it.
	l := &lock.Lock{Entries: []lock.Entry{
		{Name: spec.ModuleSchema, Role: lock.RoleCore, Source: schema, Digest: m.entries["schema"].Digest},
		{Name: spec.ModulePackages, Role: lock.RoleCore, Source: e.Source, Digest: e.Digest, Requested: e.Requested},
		{Name: spec.ModulePlatform, Role: lock.RoleCore, Source: schema, Digest: m.entries["schema"].Digest},
		{Name: spec.ModuleEngine, Role: lock.RoleCore, Source: e.Source, Digest: e.Digest, Requested: e.Requested},
	}}
	lockPath := filepath.Join(t.TempDir(), "kplan.lock.yaml")
	if err := lock.Write(lockPath, l, diag.New(io.Discard, false, false)); err != nil {
		t.Fatal(err)
	}
	loaded, err := lock.Load(lockPath, diag.New(io.Discard, false, false))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := loaded.Get(spec.ModuleEngine); got != l.Entries[3] {
		t.Errorf("loaded engine = %+v", got)
	}
	if err := checkLockCurrent(&spec.KPlan{Package: engine, Platform: schema}, loaded, "kplan.yaml", lockPath); err != nil {
		t.Error(err)
	}
}

// A package pushed under a prefix and its category is found by the path suffixes of its
// official URL, the longest first.
func TestFetchCustomOCICategory(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	srv := httptest.NewUnstartedServer(ocitest.New())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "https://")
	pushFile(t, srv, host+"/custom/packages/messaging/mosquitto", "2.0.22", "category\n")
	pushFile(t, srv, host+"/custom/mosquitto", "2.0.22", "flat\n")

	m := newModules(t.TempDir(), "kplan.yaml", ".", diag.New(io.Discard, false, false), io.Discard)
	m.fetcher.HTTPClient = srv.Client()
	m.customOCI = host + "/custom"
	src := spec.Source{Type: spec.OCI, URL: host + "/kplan-k8s/packages/messaging/mosquitto", Version: "2.0.22"}
	if err := m.fetch(context.Background(), "packages", src, ""); err != nil {
		t.Fatal(err)
	}
	if e := m.entries["packages"]; e.Source.URL != host+"/custom/packages/messaging/mosquitto" || e.Requested != src.URL {
		t.Errorf("entry = %+v", e)
	}
	if x, _ := os.ReadFile(filepath.Join(m.fetcher.Root, "packages", "x.k")); string(x) != "category\n" {
		t.Errorf("x.k = %q", x)
	}
}
