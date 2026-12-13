// Package ocitest is an in-memory OCI registry for tests. It implements the parts
// of the distribution API that oras-go and the oras CLI use to push and pull
// artifacts, with optional HTTP basic authentication.
package ocitest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Registry is an http.Handler serving the OCI distribution API from memory.
type Registry struct {
	// Username and Password, if set, are required with HTTP basic auth.
	Username, Password string

	mu        sync.Mutex
	blobs     map[string][]byte            // digest -> content
	manifests map[string]map[string]string // repository -> tag or digest -> digest
	mediaType map[string]string            // manifest digest -> media type
	uploads   map[string][]byte            // upload id -> content so far
	nextID    int
	requests  []string
}

// New returns an empty registry.
func New() *Registry {
	return &Registry{
		blobs:     map[string][]byte{},
		manifests: map[string]map[string]string{},
		mediaType: map[string]string{},
		uploads:   map[string][]byte{},
	}
}

// Requests returns "METHOD path" for every request served so far.
func (r *Registry) Requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.requests...)
}

var (
	manifestRE = regexp.MustCompile(`^/v2/(.+)/manifests/([^/]+)$`)
	blobRE     = regexp.MustCompile(`^/v2/(.+)/blobs/(sha256:[0-9a-f]{64})$`)
	uploadRE   = regexp.MustCompile(`^/v2/(.+)/blobs/uploads/([0-9]*)$`)
	tagsRE     = regexp.MustCompile(`^/v2/(.+)/tags/list$`)
)

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (r *Registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, req.Method+" "+req.URL.Path)
	if r.Username != "" {
		if u, p, ok := req.BasicAuth(); !ok || u != r.Username || p != r.Password {
			w.Header().Set("WWW-Authenticate", `Basic realm="ocitest"`)
			http.Error(w, `{"errors":[{"code":"UNAUTHORIZED"}]}`, http.StatusUnauthorized)
			return
		}
	}
	p := req.URL.Path
	switch {
	case p == "/v2/" || p == "/v2":
		w.WriteHeader(http.StatusOK)
	case uploadRE.MatchString(p):
		m := uploadRE.FindStringSubmatch(p)
		r.upload(w, req, m[1], m[2])
	case blobRE.MatchString(p):
		m := blobRE.FindStringSubmatch(p)
		b, ok := r.blobs[m[2]]
		if !ok || (req.Method != http.MethodGet && req.Method != http.MethodHead) {
			notFound(w, "BLOB_UNKNOWN")
			return
		}
		serve(w, req, "application/octet-stream", m[2], b)
	case tagsRE.MatchString(p):
		r.tags(w, tagsRE.FindStringSubmatch(p)[1])
	case manifestRE.MatchString(p):
		m := manifestRE.FindStringSubmatch(p)
		r.manifest(w, req, m[1], m[2])
	default:
		notFound(w, "NAME_UNKNOWN")
	}
}

func (r *Registry) upload(w http.ResponseWriter, req *http.Request, repo, id string) {
	switch req.Method {
	case http.MethodPost:
		r.nextID++
		id = strconv.Itoa(r.nextID)
		r.uploads[id] = nil
		w.Header().Set("Location", fmt.Sprintf("/v2/%s/blobs/uploads/%s", repo, id))
		w.Header().Set("Range", "0-0")
		w.WriteHeader(http.StatusAccepted)
	case http.MethodPatch, http.MethodPut:
		data, ok := r.uploads[id]
		if !ok {
			notFound(w, "BLOB_UPLOAD_UNKNOWN")
			return
		}
		body, _ := io.ReadAll(req.Body)
		data = append(data, body...)
		if req.Method == http.MethodPatch {
			r.uploads[id] = data
			w.Header().Set("Location", req.URL.Path)
			w.Header().Set("Range", fmt.Sprintf("0-%d", len(data)-1))
			w.WriteHeader(http.StatusAccepted)
			return
		}
		d := req.URL.Query().Get("digest")
		if digestOf(data) != d {
			http.Error(w, `{"errors":[{"code":"DIGEST_INVALID"}]}`, http.StatusBadRequest)
			return
		}
		delete(r.uploads, id)
		r.blobs[d] = data
		w.Header().Set("Location", fmt.Sprintf("/v2/%s/blobs/%s", repo, d))
		w.Header().Set("Docker-Content-Digest", d)
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (r *Registry) manifest(w http.ResponseWriter, req *http.Request, repo, ref string) {
	switch req.Method {
	case http.MethodGet, http.MethodHead:
		d, ok := r.manifests[repo][ref]
		if !ok {
			notFound(w, "MANIFEST_UNKNOWN")
			return
		}
		serve(w, req, r.mediaType[d], d, r.blobs[d])
	case http.MethodPut:
		body, _ := io.ReadAll(req.Body)
		d := digestOf(body)
		var m struct {
			MediaType string `json:"mediaType"`
		}
		_ = json.Unmarshal(body, &m)
		mt := req.Header.Get("Content-Type")
		if mt == "" {
			mt = m.MediaType
		}
		r.blobs[d], r.mediaType[d] = body, mt
		if r.manifests[repo] == nil {
			r.manifests[repo] = map[string]string{}
		}
		r.manifests[repo][d] = d
		r.manifests[repo][ref] = d
		w.Header().Set("Docker-Content-Digest", d)
		w.Header().Set("Location", fmt.Sprintf("/v2/%s/manifests/%s", repo, d))
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// tags lists the tags of a repository (not the digests manifests are also stored under), sorted.
func (r *Registry) tags(w http.ResponseWriter, repo string) {
	refs, ok := r.manifests[repo]
	if !ok {
		notFound(w, "NAME_UNKNOWN")
		return
	}
	tags := []string{}
	for ref := range refs {
		if !strings.HasPrefix(ref, "sha256:") {
			tags = append(tags, ref)
		}
	}
	sort.Strings(tags)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": tags})
}

func serve(w http.ResponseWriter, req *http.Request, mediaType, digest string, b []byte) {
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	if req.Method == http.MethodGet {
		_, _ = w.Write(b)
	}
}

func notFound(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprintf(w, `{"errors":[{"code":%q}]}`, code)
}
