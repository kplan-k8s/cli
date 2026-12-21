package kplan

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/fsutil"
	"github.com/kplan-k8s/cli/internal/lock"
	"github.com/kplan-k8s/cli/internal/spec"
	"github.com/kplan-k8s/cli/internal/workspace"
)

// DescribeOptions are the inputs of Describe.
type DescribeOptions struct {
	// Target is an application (its directory or main.k), or a package reference
	// <url>:<version> (an OCI repository), described for the platform of the application
	// spec in the current directory (or above), or of Platform.
	Target string
	// Spec, Lock, Packages, Package, Platform, Local, CustomOCI, Refresh: as for Run.
	Spec, Lock                  string
	Packages, Package, Platform string
	Local                       *Checkouts
	ColorNotes                  bool
	CustomOCI                   string
	Refresh                     bool
	// YAML prints the description as YAML instead of text.
	YAML bool
	// Colors colors the text (on a terminal).
	Colors  bool
	Log     *diag.Logger
	Stderr  io.Writer
	Stdout  io.Writer
	Version string
}

// Description is what Describe reports about a package.
type Description struct {
	Package       DescribedPackage          `yaml:"package"`
	Toolchain     string                    `yaml:"toolchain,omitempty"`
	Metadata      map[string]any            `yaml:"metadata,omitempty"`
	Images        map[string]DescribedImage `yaml:"images,omitempty"`
	Handlers      []DescribedHandler        `yaml:"customResourceHandlers,omitempty"`
	Persistence   map[string]map[string]any `yaml:"persistence,omitempty"`
	Configuration string                    `yaml:"configuration,omitempty"`
	Notes         []string                  `yaml:"notes,omitempty"`
	// WithoutPlatform: described without a platform, so whether it provides the handlers is
	// not known.
	WithoutPlatform bool `yaml:"withoutPlatform,omitempty"`
}

// DescribedPackage identifies the described package.
type DescribedPackage struct {
	Name     string `yaml:"name"`
	Category string `yaml:"category,omitempty"`
	Version  string `yaml:"version"`
	Schema   string `yaml:"schema,omitempty"`
	Source   string `yaml:"source"`
	Digest   string `yaml:"digest,omitempty"`
}

// DescribedImage is an image the package deploys (metadata.images), with the release notes
// of its version, the placeholders filled in.
type DescribedImage struct {
	Image        string `yaml:"image"`
	ReleaseNotes string `yaml:"releaseNotes,omitempty"`
}

// DescribedHandler is a custom resource handler the package was developed with, and the
// version the platform has, if any.
type DescribedHandler struct {
	Name     string `yaml:"name"`
	Version  string `yaml:"version"`
	URL      string `yaml:"url,omitempty"`
	Platform string `yaml:"platform,omitempty"`
}

// Describe prints what a service owner needs to know to configure an instance of a package:
// its identity, the metadata it declares at the top level of its module (owner, contact,
// description, the images it deploys with their release notes, storage requirements, custom
// resource handlers, compared with the platform's)
// and its configuration schemas with their comments. The modules are resolved as by Run.
func Describe(ctx context.Context, opts DescribeOptions) error {
	run := RunOptions{Spec: opts.Spec, Lock: opts.Lock, Packages: opts.Packages, Package: opts.Package,
		Platform: opts.Platform, Local: opts.Local, ColorNotes: opts.ColorNotes, CustomOCI: opts.CustomOCI, Refresh: opts.Refresh,
		Log: opts.Log, Stderr: opts.Stderr, Stdout: opts.Stdout, Version: opts.Version}
	var app *spec.KPlan
	var specfile, top, state string
	var err error
	if dir, ok := packageDirTarget(opts.Target); ok {
		if app, specfile, top, state, err = describePackageDirTarget(opts, &run, dir); err != nil {
			return err
		}
		if app == nil {
			d, err := describeWithoutPlatform(ctx, dir, opts)
			if err != nil {
				return err
			}
			return printDescription(d, opts)
		}
	} else if app, specfile, top, state, err = describeTarget(opts, &run); err != nil {
		return err
	}
	set, cleanup, err := setupRun(ctx, app, specfile, top, state, run)
	defer cleanup()
	if err != nil {
		return err
	}
	d, err := describePackage(ctx, set, opts)
	if err != nil {
		return err
	}
	return printDescription(d, opts)
}

// printDescription prints d as text or, with opts.YAML, as YAML.
func printDescription(d *Description, opts DescribeOptions) error {
	if opts.YAML {
		data, err := yaml.Marshal(d)
		if err != nil {
			return err
		}
		_, err = opts.Stdout.Write(data)
		return err
	}
	return writeDescription(opts.Stdout, d, opts.Colors)
}

// describeTarget returns the application spec to describe the target with, its file, the
// repository and the state directory of its runs. A package reference takes the platform
// of the application spec in the current directory or above, else of --platform.
func describeTarget(opts DescribeOptions, run *RunOptions) (app *spec.KPlan, specfile, top, state string, err error) {
	if _, statErr := os.Stat(opts.Target); statErr == nil {
		path, err := filepath.Abs(opts.Target)
		if err != nil {
			return nil, "", "", "", err
		}
		appDir := path
		if info, _ := os.Stat(path); !info.IsDir() {
			appDir = filepath.Dir(path)
		}
		top = repository(appDir)
		rel, err := filepath.Rel(top, appDir)
		if err != nil {
			return nil, "", "", "", err
		}
		if specfile, err = fsutil.FindUp(top, rel, opts.Spec); err != nil {
			return nil, "", "", "", fmt.Errorf("spec file %q: %s", opts.Spec, err)
		}
		if app, err = spec.LoadKPlanIn(specfile, top, opts.Log); err != nil {
			return nil, "", "", "", fmt.Errorf("spec file %q: unable to load: %s", specfile, err)
		}
		// as run: the same resolved modules
		return app, specfile, top, filepath.Join(workspace.Root(), "run", shortHash(filepath.Dir(specfile))), nil
	}
	src, ok := parsePackageRef(opts.Target)
	if !ok {
		return nil, "", "", "", fmt.Errorf("%s: neither an application directory nor a package reference <url>:<version>", opts.Target)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, "", "", "", err
	}
	top = repository(cwd)
	rel, err := filepath.Rel(top, cwd)
	if err != nil {
		return nil, "", "", "", err
	}
	run.NoLock = true // the lock there is for another package
	if specfile, err = fsutil.FindUp(top, rel, opts.Spec); err == nil {
		if app, err = spec.LoadKPlanFor(specfile, top, src, opts.Log); err != nil && opts.Platform == "" {
			return nil, "", "", "", fmt.Errorf("%s: %w; or name the platform with --platform DIR", specfile, err)
		}
	}
	if app == nil {
		if opts.Platform == "" {
			return nil, "", "", "", fmt.Errorf("package %s: no application spec here or above to take the platform from: name it with --platform DIR", diag.Redact(opts.Target))
		}
		// --platform replaces the platform (localOverrides)
		specfile = filepath.Join(cwd, opts.Spec)
		app = &spec.KPlan{EnforceLocks: true, Package: src, Platform: spec.Source{Type: spec.Path, URL: "."}}
	}
	state = filepath.Join(workspace.Root(), "describe", shortHash(filepath.Dir(specfile)+"\n"+opts.Target))
	return app, specfile, top, state, nil
}

// parsePackageRef parses <url>:<version> (oci:// optional), as an image reference: the
// version follows the last ':' after the last '/', so that a registry port is no version.
func parsePackageRef(ref string) (spec.Source, bool) {
	ref = strings.TrimPrefix(ref, "oci://")
	slash := strings.LastIndex(ref, "/")
	i := strings.LastIndex(ref, ":")
	if slash <= 0 || i < slash || i == len(ref)-1 {
		return spec.Source{}, false
	}
	return spec.Source{Type: spec.OCI, URL: ref[:i], Version: spec.Version(ref[i+1:])}, true
}

// topLevelMetadata matches the package's metadata at the top level of a file.
var topLevelMetadata = regexp.MustCompile(`(?m)^metadata\s*(:[^=\n]*)?=`)

// describePackage collects the description from the workspace of set.
func describePackage(ctx context.Context, set *runSetup, opts DescribeOptions) (*Description, error) {
	dir, err := packageFiles(set.pkgRoot)
	if err != nil {
		return nil, err
	}
	e, _ := set.lock.Get(spec.ModulePackages)
	d := &Description{Package: DescribedPackage{Name: filepath.Base(dir), Version: string(e.Source.Version),
		Source: describeSource(e.Source), Digest: e.Digest}}
	if p, err := spec.LoadPackage(filepath.Join(dir, spec.ManifestFile)); err == nil {
		d.Package.Category, d.Package.Schema = p.Category, string(p.SchemaVersion)
		if p.Version != "" {
			d.Package.Version = string(p.Version)
		}
	}
	d.Toolchain = describeToolchain(set.wsDir, set.lock)
	files, err := packageSources(dir)
	if err != nil {
		return nil, err
	}
	d.Configuration = configurationSchemas(files)

	hasMetadata := false
	for _, f := range files {
		if topLevelMetadata.Match(f.data) {
			hasMetadata = true
		}
	}
	if !hasMetadata {
		d.Notes = append(d.Notes, "the package declares no metadata at the top level of its module (metadata = schema.Metadata {...}): owner, storage requirements and handlers are not known")
		return d, nil
	}
	meta, err := evalMetadata(ctx, set, filepath.Base(dir), opts)
	if err != nil {
		return nil, err
	}
	platform := map[string]string{}
	for _, h := range set.lock.Entries {
		if h.Role == lock.RoleHandler {
			platform[h.Name] = string(h.Source.Version)
		}
	}
	applyMetadata(d, meta, platform)
	return d, nil
}

// applyMetadata takes the package's evaluated metadata into d: handlers (with the versions
// the platform has, by name), storage requirements, images, and the remaining fields.
func applyMetadata(d *Description, meta map[string]any, platform map[string]string) {
	if handlers, ok := meta["customResourceHandlers"].(map[string]any); ok {
		for name, v := range handlers {
			hs, _ := v.(map[string]any)
			h := DescribedHandler{Name: name, Version: fmt.Sprint(hs["version"]), Platform: platform[name]}
			if u, ok := hs["url"].(string); ok {
				h.URL = u
			}
			d.Handlers = append(d.Handlers, h)
		}
		sort.Slice(d.Handlers, func(i, j int) bool { return d.Handlers[i].Name < d.Handlers[j].Name })
	}
	if p, ok := meta["persistence"].(map[string]any); ok {
		d.Persistence = map[string]map[string]any{}
		for name, v := range p {
			if m, ok := v.(map[string]any); ok {
				d.Persistence[name] = m
			}
		}
	}
	if images, ok := meta["images"].(map[string]any); ok {
		d.Images = map[string]DescribedImage{}
		for name, v := range images {
			im, _ := v.(map[string]any)
			repo, _ := im["repository"].(string)
			tag := fmt.Sprint(im["tag"])
			di := DescribedImage{Image: repo + ":" + tag}
			if rn, ok := im["releaseNotes"].(string); ok {
				di.ReleaseNotes = releaseNotes(rn, tag)
			}
			d.Images[name] = di
		}
	}
	delete(meta, "images")
	delete(meta, "customResourceHandlers")
	delete(meta, "persistence")
	delete(meta, "config")
	d.Metadata = meta
}

// tagVersion matches the version in an image tag: its number, after an optional prefix of
// letters ("v", "release-") and before an optional suffix after '-', '_' or '+' (as the
// package template's make version).
var tagVersion = regexp.MustCompile(`^(?:[A-Za-z]+[-_]?)?([0-9]+(?:\.[0-9]+)*)(?:[-_+].*)?$`)

// releaseNotes fills in the placeholders of an image's release notes: {version}, the version
// in its tag (else the tag), and {tag}.
func releaseNotes(url, tag string) string {
	version := tag
	if m := tagVersion.FindStringSubmatch(tag); m != nil {
		version = m[1]
	}
	return strings.NewReplacer("{version}", version, "{tag}", tag).Replace(url)
}

// describeSource shows a source: type, URL (credentials masked).
func describeSource(s spec.Source) string {
	return fmt.Sprintf("%s %s", s.Type, diag.Redact(s.URL))
}

// evalMetadata evaluates the package's top-level metadata with kcl, in a temporary
// application that imports the package from the workspace of set.
func evalMetadata(ctx context.Context, set *runSetup, name string, opts DescribeOptions) (map[string]any, error) {
	tmp, err := os.MkdirTemp("", "kplan-describe-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if err := writeAppMod(tmp, set.wsDir, set.pkgRoot, set.lock, ""); err != nil {
		return nil, err
	}
	main := fmt.Sprintf("import packages.%s as pkg\n\nmetadata = pkg.metadata\n", name)
	if err := os.WriteFile(filepath.Join(tmp, "main.k"), []byte(main), 0o644); err != nil {
		return nil, err
	}
	r, done, err := kclRunner(opts.Log, opts.Stderr)
	if err != nil {
		return nil, err
	}
	defer done()
	out, err := r.Run(ctx, tmp, "kcl", "run", filepath.Join(tmp, "main.k"), "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("package %s: evaluating its metadata: %w", name, err)
	}
	var doc struct {
		Metadata map[string]any `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return nil, fmt.Errorf("package %s: the metadata kcl printed: %w", name, err)
	}
	if doc.Metadata == nil {
		doc.Metadata = map[string]any{}
	}
	return doc.Metadata, nil
}

// sourceFile is a KCL file of a package.
type sourceFile struct {
	name string
	data []byte
}

// packageSources returns the KCL files at the top of a package directory, without its
// tests, by name.
func packageSources(dir string) ([]sourceFile, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*.k"))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	var files []sourceFile
	for _, m := range matches {
		if strings.HasSuffix(m, "_test.k") {
			continue
		}
		data, err := os.ReadFile(m)
		if err != nil {
			return nil, err
		}
		files = append(files, sourceFile{name: filepath.Base(m), data: data})
	}
	return files, nil
}

// schemaStart matches the first line of a public schema.
var schemaStart = regexp.MustCompile(`^schema ([A-Za-z][A-Za-z0-9_]*)\b(\(([^)]*)\))?`)

// configurationSchemas returns the public schemas of the package's files with the comments
// above them, as written: the instance configuration (a schema extending
// schema.InstanceConfig) first, then the others in file order.
func configurationSchemas(files []sourceFile) string {
	var config, others []string
	for _, f := range files {
		var comments, block []string
		inSchema, isConfig := false, false
		flush := func() {
			if inSchema {
				text := strings.TrimRight(strings.Join(append(comments, block...), "\n"), "\n")
				if isConfig {
					config = append(config, text)
				} else {
					others = append(others, text)
				}
			}
			comments, block, inSchema, isConfig = nil, nil, false, false
		}
		sc := bufio.NewScanner(strings.NewReader(string(f.data)))
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			switch {
			case inSchema && (line == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
				block = append(block, line)
			case strings.HasPrefix(line, "#"):
				if inSchema {
					flush()
				}
				comments = append(comments, line)
			default:
				if inSchema {
					flush()
				}
				if m := schemaStart.FindStringSubmatch(line); m != nil {
					inSchema, isConfig = true, strings.Contains(m[3], "InstanceConfig")
					block = []string{line}
					continue
				}
				comments = nil
			}
		}
		flush()
	}
	return strings.Join(append(config, others...), "\n\n")
}

// writeDescription prints the description as text, in colors with colors.
func writeDescription(w io.Writer, d *Description, colors bool) error {
	var b strings.Builder
	paint := func(color, s string) string { return diag.Paint(colors, color, s) }
	field := func(label, value string) {
		fmt.Fprintf(&b, "%s %s\n", paint(diag.Bold, fmt.Sprintf("%-15s", label)), value)
	}
	heading := func(s string) { b.WriteString("\n" + paint(diag.Bold, s) + "\n") }
	p := d.Package
	id := p.Name
	if p.Category != "" {
		id = p.Category + "/" + p.Name
	}
	field("Package", paint(diag.Green, id)+" "+p.Version)
	field("Source", p.Source)
	if p.Digest != "" {
		field("Digest", p.Digest)
	}
	if p.Schema != "" {
		field("Schema", p.Schema)
	}
	if d.Toolchain != "" {
		field("Rendered with", d.Toolchain)
	}
	for _, f := range []struct{ key, label string }{
		{"owner", "Owner"}, {"contact", "Contact"}, {"description", "Description"}, {"releaseNotes", "Release notes"},
		{"developmentStatus", "Status"}, {"intendedStage", "Intended stage"},
	} {
		if v, ok := d.Metadata[f.key]; ok && fmt.Sprint(v) != "" {
			field(f.label, fmt.Sprint(v))
		}
	}
	if tags, ok := d.Metadata["tags"].(map[string]any); ok && len(tags) > 0 {
		var kv []string
		for k, v := range tags {
			kv = append(kv, fmt.Sprintf("%s=%v", k, v))
		}
		sort.Strings(kv)
		field("Tags", strings.Join(kv, ", "))
	}
	if len(d.Images) > 0 {
		heading("Images")
		var names []string
		for name := range d.Images {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			im := d.Images[name]
			fmt.Fprintf(&b, "  %s %s\n", paint(diag.Green, fmt.Sprintf("%-12s", name)), im.Image)
			if im.ReleaseNotes != "" {
				fmt.Fprintf(&b, "  %-12s release notes %s\n", "", im.ReleaseNotes)
			}
		}
	}
	if len(d.Persistence) > 0 {
		heading("Storage requirements (bind each in the instance's persistence)")
		var names []string
		for name := range d.Persistence {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fmt.Fprintf(&b, "  %s %s\n", paint(diag.Green, fmt.Sprintf("%-12s", name)), persistenceSummary(d.Persistence[name]))
		}
	}
	if len(d.Handlers) > 0 {
		heading("Custom resource handlers")
		for _, h := range d.Handlers {
			state := paint(diag.Yellow, "not on the platform: ask your platform operator")
			if d.WithoutPlatform {
				state = "the platform decides (described without one)"
			} else if h.Platform != "" {
				state = paint(diag.Green, "on the platform: "+h.Platform)
			}
			url := ""
			if h.URL != "" {
				url = " (" + h.URL + ")"
			}
			fmt.Fprintf(&b, "  %s %s%s, %s\n", paint(diag.Green, fmt.Sprintf("%-12s", h.Name)), h.Version, url, state)
		}
	}
	if d.Configuration != "" {
		heading("Configuration")
		b.WriteString("\n")
		for _, line := range strings.Split(d.Configuration, "\n") {
			switch t := strings.TrimSpace(line); {
			case strings.HasPrefix(t, "#"):
				line = paint(diag.Cyan, line)
			case strings.HasPrefix(line, "schema "):
				line = paint(diag.Bold, line)
			}
			b.WriteString(line + "\n")
		}
	}
	for _, n := range d.Notes {
		fmt.Fprintf(&b, "\n%s %s\n", paint(diag.Yellow, "note:"), n)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// persistenceSummary shows a storage requirement on one line.
func persistenceSummary(p map[string]any) string {
	var parts []string
	if v, ok := p["multiple"].(bool); ok && v {
		parts = append(parts, "several volumes (VolumeSet)")
	}
	if v, ok := p["optional"].(bool); ok && v {
		parts = append(parts, "optional")
	}
	for _, k := range []string{"size", "minSize", "pattern", "subpath"} {
		if v, ok := p[k]; ok && v != nil && fmt.Sprint(v) != "" {
			parts = append(parts, fmt.Sprintf("%s %v", k, v))
		}
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

// describeToolchain describes the platform's toolchain that renders the package, e.g.
// "toolchain 2 of platform 0.3.0: engine 0.1.24, schema 0.1.17 (packages for 0.1.0 – 0.1.17)";
// "" if the workspace lacks a manifest.
func describeToolchain(wsDir string, l *lock.Lock) string {
	p, _, err := lockedToolchain(wsDir, l)
	if err != nil {
		return ""
	}
	engine, err := spec.LoadEngine(filepath.Join(wsDir, spec.ModuleEngine, spec.ManifestFile), discardLog())
	if err != nil {
		return ""
	}
	compat, err := compatibility(filepath.Join(wsDir, spec.ModuleSchema), engine.SchemaVersion)
	if err != nil {
		return ""
	}
	name := "platform " + string(p.Version)
	if p.Listed {
		name = fmt.Sprintf("toolchain %d of %s", l.Toolchain()+1, name)
	}
	return fmt.Sprintf("%s: engine %s, schema %s (packages for %s)", name, engine.Version, engine.SchemaVersion, versionRange(compat.Packages, engine.SchemaVersion))
}
