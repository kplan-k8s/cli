package source

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
)

// kclModuleMediaType is the media type `kcl mod push` gives a module: its layer, and the
// artifact type of its manifest.
const kclModuleMediaType = "application/vnd.oci.image.layer.v1.tar+gzip"

// Pushed describes a module Push published.
type Pushed struct {
	Ref    string // repository:version
	Digest string // manifest digest
}

// Push publishes the KCL module in dir (its kcl.mod names it, with its version) as
// repository:<version>, as `kcl mod push` does: one layer <name>_<version>.tgz with the files
// of dir, an empty config, the annotations org.kcllang.package.name, .version and
// .description. The archive is reproducible (sorted entries, no times or owners), so the same
// files give the same digest. Registry credentials are those of fetching (see authClient).
func (f *Fetcher) Push(ctx context.Context, dir, repository string) (Pushed, error) {
	repository = strings.TrimRight(strings.TrimPrefix(repository, "oci://"), "/")
	mod, err := readKCLMod(filepath.Join(dir, "kcl.mod"))
	if err != nil {
		return Pushed{}, err
	}
	repo, err := f.repository(repository, mod.version, false)
	if err != nil {
		return Pushed{}, err
	}
	archive, err := packModule(dir)
	if err != nil {
		return Pushed{}, err
	}
	if int64(len(archive)) > maxArtifactBytes {
		return Pushed{}, fmt.Errorf("%s: module larger than %d bytes", dir, maxArtifactBytes)
	}
	layer := content.NewDescriptorFromBytes(kclModuleMediaType, archive)
	layer.Annotations = map[string]string{ocispec.AnnotationTitle: mod.name + "_" + mod.version + ".tgz"}
	f.Log.Debugf("OCI: push %s (%d bytes) to %s", layer.Annotations[ocispec.AnnotationTitle], len(archive), repository)
	if exists, err := repo.Exists(ctx, layer); err != nil {
		return Pushed{}, fmt.Errorf("push %s:%s: %w", repository, mod.version, f.authError(err))
	} else if !exists {
		if err := repo.Push(ctx, layer, bytes.NewReader(archive)); err != nil {
			return Pushed{}, fmt.Errorf("push %s:%s: %w", repository, mod.version, f.authError(err))
		}
	}
	annotations := map[string]string{
		"org.kcllang.package.name":    mod.name,
		"org.kcllang.package.version": mod.version,
		// a fixed time keeps the manifest, and its digest, the same for the same files
		ocispec.AnnotationCreated: time.Unix(0, 0).UTC().Format(time.RFC3339),
	}
	if mod.description != "" {
		annotations["org.kcllang.package.description"] = mod.description
	}
	manifest, err := oras.PackManifest(ctx, repo, oras.PackManifestVersion1_1, kclModuleMediaType, oras.PackManifestOptions{
		Layers:              []ocispec.Descriptor{layer},
		ManifestAnnotations: annotations,
	})
	if err != nil {
		return Pushed{}, fmt.Errorf("push %s:%s: %w", repository, mod.version, f.authError(err))
	}
	if err := repo.Tag(ctx, manifest, mod.version); err != nil {
		return Pushed{}, fmt.Errorf("tag %s:%s: %w", repository, mod.version, f.authError(err))
	}
	return Pushed{Ref: repository + ":" + mod.version, Digest: manifest.Digest.String()}, nil
}

// kclMod is what Push needs of a kcl.mod.
type kclMod struct {
	name, version, description string
}

var kclModKeyRE = regexp.MustCompile(`(?m)^\s*(name|version|description)\s*=\s*"([^"]*)"`)

// readKCLMod reads name, version and description of the [package] section of a kcl.mod.
func readKCLMod(path string) (kclMod, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return kclMod{}, fmt.Errorf("module to push: %w", err)
	}
	text := string(data)
	start := strings.Index(text, "[package]")
	if start < 0 {
		return kclMod{}, fmt.Errorf("%s: no [package] section", path)
	}
	section := text[start+len("[package]"):]
	if end := strings.Index(section, "\n["); end >= 0 {
		section = section[:end]
	}
	var m kclMod
	for _, kv := range kclModKeyRE.FindAllStringSubmatch(section, -1) {
		switch kv[1] {
		case "name":
			m.name = kv[2]
		case "version":
			m.version = kv[2]
		case "description":
			m.description = kv[2]
		}
	}
	if m.name == "" || m.version == "" {
		return kclMod{}, fmt.Errorf("%s: name and version are required in [package]", path)
	}
	return m, nil
}

// packModule returns the files and directories of dir as a gzipped tar archive, entries
// relative to dir in lexical order, without times, owners or other metadata but the mode.
// Other kinds of files (symbolic links, ...) are refused.
func packModule(dir string) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h := &tar.Header{Name: filepath.ToSlash(rel), Mode: int64(info.Mode().Perm()), Format: tar.FormatPAX, ModTime: time.Unix(0, 0)}
		switch {
		case d.IsDir():
			h.Typeflag, h.Name = tar.TypeDir, h.Name+"/"
			return tw.WriteHeader(h)
		case info.Mode().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			h.Typeflag, h.Size = tar.TypeReg, int64(len(data))
			if err := tw.WriteHeader(h); err != nil {
				return err
			}
			_, err = tw.Write(data)
			return err
		}
		return fmt.Errorf("%s: not a regular file or directory; modules contain only those", p)
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
