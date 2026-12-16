package kplan

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/kplan-k8s/cli/internal/layers"
	"github.com/kplan-k8s/cli/internal/spec"
)

// LocalEnv names the environment variable with the local checkouts that replace
// published modules in run, describe and package-test (see ParseLocal).
const LocalEnv = "KPLAN_LOCAL"

// localTags are the tags of KPLAN_LOCAL.
var localTags = []string{"schema", "engine", "platform", "packages", "handlers", "auto"}

// Checkouts are the local checkouts of KPLAN_LOCAL that replace published modules:
// those given with a tag come first, then those auto finds. Only modules with an oci
// or git source are replaced: a path source is local already.
type Checkouts struct {
	value string
	// module directories
	schema, engine, platform string
	// package libraries, searched in order
	packages []string
	// handler checkouts, or directories with several
	handlers []string
	// auto is searched for all of them; located when first needed
	auto    string
	located *located
}

// located are the modules auto finds, by kind.
type located struct {
	schemas, engines    []string
	platforms, handlers map[string][]string // by module name
	libraries           []string
}

// ParseLocal parses the value of KPLAN_LOCAL: <tag>:<path>[,<tag>:<path>...], tag one of
// schema, engine (the module directory, or a directory with it in schema/ or engine/),
// platform, packages (a package library; repeatable), handlers (a handler checkout, or a
// directory with several; repeatable) and auto (a directory searched for all of them,
// such as the wrapper's). An entry is split at its first ':'; a leading ~ is the home
// directory; relative paths are relative to the current directory. It returns nil for
// an empty value.
func ParseLocal(value string) (*Checkouts, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	c := &Checkouts{value: value}
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		tag, p, ok := strings.Cut(entry, ":")
		tag = strings.TrimSpace(tag)
		if !ok || strings.TrimSpace(p) == "" {
			return nil, fmt.Errorf("%s: %q: want <tag>:<path>, with a tag of %s", LocalEnv, entry, strings.Join(localTags, ", "))
		}
		if !slices.Contains(localTags, tag) {
			return nil, fmt.Errorf("%s: %q: unknown tag %q, want one of %s", LocalEnv, entry, tag, strings.Join(localTags, ", "))
		}
		dir, err := localPath(strings.TrimSpace(p))
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", LocalEnv, entry, err)
		}
		once := func(field *string, dir string, err error) error {
			if err != nil {
				return fmt.Errorf("%s: %s: %w", LocalEnv, entry, err)
			}
			if *field != "" {
				return fmt.Errorf("%s: %s given twice", LocalEnv, tag)
			}
			*field = dir
			return nil
		}
		switch tag {
		case "schema":
			d, err := moduleIn(dir, spec.ModuleSchema, isSchema)
			if err = once(&c.schema, d, err); err != nil {
				return nil, err
			}
		case "engine":
			d, err := moduleIn(dir, spec.ModuleEngine, isKind(spec.KindEngine))
			if err = once(&c.engine, d, err); err != nil {
				return nil, err
			}
		case "platform":
			var err error
			if !isKind(spec.KindPlatform)(dir) {
				err = fmt.Errorf("no platform in %s (a %s of kind %s)", dir, spec.ManifestFile, spec.KindPlatform)
			}
			if err = once(&c.platform, dir, err); err != nil {
				return nil, err
			}
		case "packages":
			c.packages = append(c.packages, dir)
		case "handlers":
			c.handlers = append(c.handlers, dir)
		case "auto":
			if err := once(&c.auto, dir, nil); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

// localPath returns the absolute directory of a path of KPLAN_LOCAL.
func localPath(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[1:])
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%s not found", abs)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory", abs)
	}
	return abs, nil
}

// moduleIn returns dir if it is the module (is), else its subdirectory sub if that is.
func moduleIn(dir, sub string, is func(string) bool) (string, error) {
	for _, d := range []string{dir, filepath.Join(dir, sub)} {
		if is(d) {
			return d, nil
		}
	}
	return "", fmt.Errorf("no %s module in %s or %s", sub, dir, filepath.Join(dir, sub))
}

// manifestKind returns the kind of the KPlan manifest in dir, "" without one.
func manifestKind(dir string) string {
	var h struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
	}
	if err := spec.ReadYAML(filepath.Join(dir, spec.ManifestFile), &h); err != nil {
		return ""
	}
	if h.APIVersion == spec.APIVersion || h.APIVersion == spec.APIVersionToolchains && h.Kind == spec.KindPlatform {
		return h.Kind
	}
	return ""
}

func isKind(kind string) func(string) bool {
	return func(dir string) bool { return manifestKind(dir) == kind }
}

// isSchema says whether dir is the schema module: a kcl.mod named schema, with a manifest of
// kind KPlanSchema or, before schema 0.1.18, none.
func isSchema(dir string) bool {
	name, _ := kclModPackage(dir)
	kind := manifestKind(dir)
	return name == spec.ModuleSchema && (kind == "" || kind == spec.KindSchema)
}

var kclModKeyRE = regexp.MustCompile(`^\s*(name|version)\s*=\s*"([^"]*)"`)

// kclModPackage returns the name and version of the kcl.mod in dir ("" if none).
func kclModPackage(dir string) (name, version string) {
	data, err := os.ReadFile(filepath.Join(dir, "kcl.mod"))
	if err != nil {
		return "", ""
	}
	inPackage := false
	for _, line := range lineRE.Split(string(data), -1) {
		if m := tableRE.FindStringSubmatch(line); m != nil {
			inPackage = m[1] == "package"
			continue
		}
		if m := kclModKeyRE.FindStringSubmatch(line); inPackage && m != nil {
			if m[1] == "name" {
				name = m[2]
			} else {
				version = m[2]
			}
		}
	}
	return name, version
}

// moduleName returns the name of the module in dir: its kcl.mod's, else the directory's.
func moduleName(dir string) string {
	if name, _ := kclModPackage(dir); name != "" {
		return name
	}
	return filepath.Base(dir)
}

// checkoutVersion returns the version of the module in dir: its manifest's, the
// schema's from its kcl.mod; "?" if unknown.
func checkoutVersion(dir string) string {
	if v, err := spec.ManifestVersion(filepath.Join(dir, spec.ManifestFile)); err == nil && v != "" {
		return string(v)
	}
	if _, v := kclModPackage(dir); v != "" {
		return v
	}
	return "?"
}

// skipLocate says whether auto skips a directory: hidden ones, builds, test instances,
// tests, docs and examples.
func skipLocate(name string) bool {
	switch name {
	case "build", "tests", "docs", "examples", "node_modules":
		return true
	}
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "apps")
}

// locate finds the modules in root and up to two levels below it, without following
// symbolic links. Package libraries are the directories just below root with packages
// one or two levels down; root itself if there is none.
func locate(root string) (*located, error) {
	l := &located{platforms: map[string][]string{}, handlers: map[string][]string{}}
	var visit func(dir string, depth int) error
	visit = func(dir string, depth int) error {
		switch manifestKind(dir) {
		case spec.KindEngine:
			l.engines = append(l.engines, dir)
		case spec.KindPlatform:
			// A base of platforms (no version) is none itself. A platform is found by its
			// name (platforms/<name>) and by its module's (…/platform before layers).
			if layers.IsLeaf(dir) {
				names := []string{moduleName(dir)}
				if p, err := layers.Find(dir); err == nil && p.Name != names[0] {
					names = append(names, p.Name)
				}
				for _, name := range names {
					l.platforms[name] = append(l.platforms[name], dir)
				}
			}
		case spec.KindHandler:
			name := moduleName(dir)
			l.handlers[name] = append(l.handlers[name], dir)
		case "", spec.KindSchema:
			if isSchema(dir) {
				l.schemas = append(l.schemas, dir)
			} else if depth == 1 && hasPackages(dir) {
				l.libraries = append(l.libraries, dir)
			}
		}
		if depth == 2 {
			return nil
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.IsDir() && !skipLocate(e.Name()) { // a symbolic link is no directory here
				if err := visit(filepath.Join(dir, e.Name()), depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(root, 0); err != nil {
		return nil, fmt.Errorf("%s: auto: %w", LocalEnv, err)
	}
	if len(l.libraries) == 0 && manifestKind(root) == "" && hasPackages(root) {
		l.libraries = []string{root}
	}
	return l, nil
}

// hasPackages says whether dir has packages one or two levels below it.
func hasPackages(dir string) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.IsDir() || skipLocate(e.Name()) {
			continue
		}
		sub := filepath.Join(dir, e.Name())
		if manifestKind(sub) == spec.KindPackage {
			return true
		}
		inner, _ := os.ReadDir(sub)
		for _, f := range inner {
			if f.IsDir() && !skipLocate(f.Name()) && manifestKind(filepath.Join(sub, f.Name())) == spec.KindPackage {
				return true
			}
		}
	}
	return false
}

// autoLocated returns what auto finds, nil without auto.
func (c *Checkouts) autoLocated() (*located, error) {
	if c.auto == "" {
		return nil, nil
	}
	if c.located == nil {
		l, err := locate(c.auto)
		if err != nil {
			return nil, err
		}
		c.located = l
	}
	return c.located, nil
}

// one returns the only directory auto found for a module, "" for none; several are an error.
func one(found []string, what, root string) (string, error) {
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("%s: auto finds several %s in %s: %s; name one with its tag", LocalEnv, what, root, strings.Join(found, ", "))
}

// schemaDir returns the schema's checkout, "" for none.
func (c *Checkouts) schemaDir() (string, error) {
	if c.schema != "" {
		return c.schema, nil
	}
	l, err := c.autoLocated()
	if l == nil || err != nil {
		return "", err
	}
	return one(l.schemas, "schema modules", c.auto)
}

// engineDir returns the engine's checkout, "" for none.
func (c *Checkouts) engineDir() (string, error) {
	if c.engine != "" {
		return c.engine, nil
	}
	l, err := c.autoLocated()
	if l == nil || err != nil {
		return "", err
	}
	return one(l.engines, "engines", c.auto)
}

// platformDir returns the checkout of the platform at url: the one given (whatever its
// name), else the one auto finds with its name; "" for none.
func (c *Checkouts) platformDir(url string) (string, error) {
	if c.platform != "" {
		return c.platform, nil
	}
	l, err := c.autoLocated()
	if l == nil || err != nil {
		return "", err
	}
	name := urlName(url)
	return one(l.platforms[name], "platforms named "+name, c.auto)
}

// handlerDir returns the checkout of handler name: the first of those given (a
// checkout, or a directory with several) with its name, else the one auto finds; ""
// for none.
func (c *Checkouts) handlerDir(name string) (string, error) {
	for _, dir := range c.handlers {
		candidates := []string{dir}
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
					candidates = append(candidates, filepath.Join(dir, e.Name()))
				}
			}
		}
		for _, d := range candidates {
			if manifestKind(d) == spec.KindHandler && moduleName(d) == name {
				return d, nil
			}
		}
	}
	l, err := c.autoLocated()
	if l == nil || err != nil {
		return "", err
	}
	return one(l.handlers[name], "handlers named "+name, c.auto)
}

// packageDir returns the checkout of the package at url: from the first library given
// that has it, else from the library auto finds with it; "" for none.
func (c *Checkouts) packageDir(url string) (string, error) {
	for _, lib := range c.packages {
		dir, err := findPackage(lib, url, LocalEnv)
		if dir != "" || err != nil {
			return dir, err
		}
	}
	l, err := c.autoLocated()
	if l == nil || err != nil {
		return "", err
	}
	var found []string
	for _, lib := range l.libraries {
		dir, err := findPackage(lib, url, LocalEnv)
		if err != nil {
			return "", err
		}
		if dir != "" {
			found = append(found, dir)
		}
	}
	return one(found, "packages for "+url, c.auto)
}

// urlName returns the module name at the end of a module URL.
func urlName(url string) string {
	url = strings.TrimSuffix(strings.TrimRight(url, "/"), ".git")
	return url[strings.LastIndexAny(url, "/:")+1:]
}

// fingerprint writes what the modules a run resolves depend on: the value and the
// manifests of the checkouts (their .k files are copied for each run anyway).
func (c *Checkouts) fingerprint(w io.Writer) {
	fmt.Fprintf(w, "%s %s\n", LocalEnv, c.value)
	dirs := []string{c.schema, c.engine, c.platform}
	dirs = append(dirs, c.handlers...)
	if l, _ := c.autoLocated(); l != nil {
		dirs = append(dirs, l.schemas...)
		dirs = append(dirs, l.engines...)
		for _, list := range []map[string][]string{l.platforms, l.handlers} {
			for _, d := range list {
				dirs = append(dirs, d...)
			}
		}
	}
	slices.Sort(dirs)
	for _, dir := range slices.Compact(dirs) {
		if dir == "" {
			continue
		}
		for _, f := range append(manifestsOf(dir), filepath.Join(dir, "kcl.mod")) {
			data, _ := os.ReadFile(f)
			fmt.Fprintf(w, "%s\n%s\n", f, data)
		}
	}
}
