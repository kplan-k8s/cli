package kplan

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/fsutil"
	"github.com/kplan-k8s/cli/internal/generate"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/spec"
)

// generateInput collects what the generated files are built from: the locked
// digests of platform and handlers, and the handlers' schemas from their
// manifests (in the directories dirOf returns).
func generateInput(l *lock.Lock, toolVersion string, dirOf func(lock.Entry) string) (generate.Input, error) {
	platform, _ := l.Get(spec.ModulePlatform)
	in := generate.Input{ToolVersion: toolVersion, PlatformDigest: platform.Digest}
	for _, e := range l.Entries {
		if e.Role != lock.RoleHandler {
			continue
		}
		h, err := spec.LoadHandler(filepath.Join(dirOf(e), spec.ManifestFile), diag.New(io.Discard, false, false))
		if err != nil {
			return generate.Input{}, err
		}
		in.Handlers = append(in.Handlers, generate.Handler{Name: e.Name, Schemas: h.Schemas, Digest: e.Digest})
	}
	return in, nil
}

// writeGenerated writes handlers.k into the platform's settings module (the module or the
// lock's toolchain in it) and crs/crs.k into the workspace at root (after writeModuleFiles,
// which creates crs/). A handlers.k that came with the platform module is replaced; stderr
// gets a warning if its body differed.
func writeGenerated(root string, l *lock.Lock, in generate.Input, stderr io.Writer) error {
	dir, err := platformModuleDir(root, l)
	if err != nil {
		return err
	}
	handlersPath := filepath.Join(dir, generate.HandlersFile)
	handlers := generate.HandlersK(in)
	if old, err := os.ReadFile(handlersPath); err == nil && generate.Body(string(old)) != generate.Body(handlers) {
		fmt.Fprintf(stderr, "warning: %s: %s replaced by the generated one\n", spec.ModulePlatform, generate.HandlersFile)
	}
	// Replaced, not written in place: the platform may be hard-linked to the cache.
	if err := fsutil.WriteFile(handlersPath, []byte(handlers), 0o644); err != nil {
		return err
	}
	return fsutil.WriteFile(filepath.Join(root, spec.ModuleCRS, generate.CRSFile), []byte(generate.CRSK(in)), 0o644)
}
