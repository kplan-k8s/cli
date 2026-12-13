package versions

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/runner"
	"github.com/kplan-k8s/cli/internal/source"
	"github.com/kplan-k8s/cli/internal/spec"
)

// Options are the inputs of Check and Update.
type Options struct {
	Dirs       []string // checkouts to search
	Components []string // the components to show or update; default: all
	Offline    bool     // compare with local modules only, do not look up published versions
	CustomOCI  string   // OCI base also searched for published versions: CUSTOM_OCI/<module name>
	Reverse    bool     // list the schema first and application specs last
	Colors     bool     // color the table
	All        bool     // list every component, not only those that are not ok
	Provenance bool     // print where each version comes from to Stderr
	DryRun     bool     // Update: only print what would change
	Log        *diag.Logger
	Stdout     io.Writer
	Stderr     io.Writer // warnings, and the output of external tools with --debug

	httpClient *http.Client // tests: a client trusting the test registry
}

// target is the version a reference should have, and where it comes from.
type target struct {
	version string
	from    string // a file, or "latest of URL"
	custom  bool   // found in CustomOCI
	err     error  // why there is no version
}

type resolver struct {
	opts    Options
	modules map[string][]Module // by kind and name
	fetcher *source.Fetcher
	tags    map[spec.Source][]string
	tagErrs map[spec.Source]error
	// repoTags are the tags of the local git repositories, by top-level directory.
	repoTags map[string][]string
}

func newResolver(opts Options, mods []Module) *resolver {
	r := &resolver{
		opts:     opts,
		modules:  map[string][]Module{},
		fetcher:  &source.Fetcher{Runner: &runner.Runner{Log: opts.Log, Debug: opts.Stderr}, Log: opts.Log, HTTPClient: opts.httpClient},
		tags:     map[spec.Source][]string{},
		tagErrs:  map[spec.Source]error{},
		repoTags: map[string][]string{},
	}
	for _, m := range mods {
		k := key(m.Kind, m.Name)
		r.modules[k] = append(r.modules[k], m)
	}
	return r
}

func key(k Kind, name string) string { return string(k) + "/" + name }

// local returns the modules checked out locally that ref refers to: of its kind and name, for
// a package also of the category its URL names before the name. A package without a category
// stands for any URL without the category of another one of its name.
func (r *resolver) local(ref Ref) []Module {
	mods := r.modules[key(ref.Kind, ref.Name)]
	if ref.Kind != Package {
		return mods
	}
	parent := path.Dir(strings.TrimPrefix(ref.Source.URL, "oci://"))
	var categorized, uncategorized []Module
	for _, m := range mods {
		switch {
		case m.Category == "":
			uncategorized = append(uncategorized, m)
		case spec.CategoryOf(parent, m.Category):
			categorized = append(categorized, m)
		}
	}
	if len(categorized) > 0 {
		return categorized
	}
	return uncategorized
}

// target finds the version a reference should have: the version of the module checked out
// locally, else (unless offline) the latest published version, at the reference's URL or,
// for OCI sources, in CustomOCI.
func (r *resolver) target(ctx context.Context, ref Ref) target {
	if mods := r.local(ref); len(mods) > 0 {
		for _, m := range mods[1:] {
			if m.Version != mods[0].Version {
				return target{err: fmt.Errorf("checked out twice with different versions: %s (%s), %s (%s)", mods[0].File, mods[0].Version, m.File, m.Version)}
			}
		}
		return target{version: mods[0].Version, from: mods[0].File}
	}
	if r.opts.Offline {
		return target{err: fmt.Errorf("not checked out (offline)")}
	}
	if ref.Source.Type != spec.OCI && ref.Source.Type != spec.Git {
		return target{err: fmt.Errorf("not checked out, and %s sources have no published versions", ref.Source.Type)}
	}
	best, err := r.latest(ctx, spec.Source{Type: ref.Source.Type, URL: ref.Source.URL})
	if urls := source.CustomURLs(r.opts.CustomOCI, ref.Source.URL); ref.Source.Type == spec.OCI && len(urls) > 0 {
		c, cerr := r.latestCustom(ctx, urls)
		switch {
		case cerr != nil && err != nil:
			return target{err: fmt.Errorf("%s; %s", err, cerr)}
		case cerr != nil:
			r.opts.provenancef("%s: %s", ref, diag.Redact(cerr.Error()))
		case err != nil:
			r.opts.provenancef("%s: %s", ref, diag.Redact(err.Error()))
			c.custom = true
			return c
		case compare(c.version, best.version) > 0:
			c.custom = true
			return c
		}
	}
	if err != nil {
		return target{err: err}
	}
	return best
}

// latest finds the latest released version at a source.
func (r *resolver) latest(ctx context.Context, src spec.Source) (target, error) {
	tags, done := r.tags[src]
	if !done && r.tagErrs[src] == nil {
		var err error
		tags, err = r.fetcher.Tags(ctx, src)
		r.tags[src], r.tagErrs[src] = tags, err
	}
	if err := r.tagErrs[src]; err != nil {
		return target{}, err
	}
	v := latest(tags)
	if v == "" {
		return target{}, fmt.Errorf("no released versions at %s", src.URL)
	}
	return target{version: v, from: "latest of " + src.URL}, nil
}

// latestCustom returns the latest version of a module in CustomOCI: the newest of those
// found at the candidate URLs (source.CustomURLs), or the error of the last if none has one.
func (r *resolver) latestCustom(ctx context.Context, urls []string) (target, error) {
	var best target
	var err error
	found := false
	for _, url := range urls {
		t, terr := r.latest(ctx, spec.Source{Type: spec.OCI, URL: url})
		if terr != nil {
			err = terr
			continue
		}
		if !found || compare(t.version, best.version) > 0 {
			best, found = t, true
		}
	}
	if found {
		return best, nil
	}
	return target{}, err
}

// Component is a row of the output: a module checked out, or an application spec, with
// the references in its file.
type Component struct {
	Kind   Kind
	Label  string  // its directory, as shown
	File   string  // its manifest, spec or kcl.mod
	Module *Module // nil for application specs
	Refs   []Ref
}

// kindOrder orders the components: application specs first, the schema last.
var kindOrder = map[Kind]int{App: 0, Package: 1, Platform: 2, Handler: 3, Engine: 4, Schema: 5}

// components groups the modules and references by file. Below a package module, only its
// own manifest counts: test instances and the like are left out.
func components(mods []Module, refs []Ref, kinds map[string]Kind, reverse bool) []Component {
	var pkgDirs []string
	for _, m := range mods {
		if m.Kind == Package {
			pkgDirs = append(pkgDirs, filepath.Dir(m.File)+string(filepath.Separator))
		}
	}
	inPackage := func(file string) bool {
		for _, d := range pkgDirs {
			if strings.HasPrefix(file, d) && filepath.Dir(file)+string(filepath.Separator) != d {
				return true
			}
		}
		return false
	}
	byFile := map[string]*Component{}
	var order []string
	get := func(file string) *Component {
		c, ok := byFile[file]
		if !ok {
			c = &Component{Kind: kinds[file], Label: label(file), File: file}
			if c.Kind == "" {
				c.Kind = App
			}
			byFile[file] = c
			order = append(order, file)
		}
		return c
	}
	for i := range mods {
		if !inPackage(mods[i].File) {
			get(mods[i].File).Module = &mods[i]
		}
	}
	for _, ref := range refs {
		if !inPackage(ref.File) {
			c := get(ref.File)
			c.Refs = append(c.Refs, ref)
		}
	}
	var comps []Component
	for _, f := range order {
		comps = append(comps, *byFile[f])
	}
	slices.SortStableFunc(comps, func(a, b Component) int {
		if d := kindOrder[a.Kind] - kindOrder[b.Kind]; d != 0 {
			return d
		}
		return strings.Compare(a.Label, b.Label)
	})
	if reverse {
		slices.Reverse(comps)
	}
	return comps
}

// label is the directory of a file, relative to the working directory if below it.
func label(file string) string {
	dir := filepath.Dir(file)
	if filepath.IsAbs(dir) {
		if wd, err := os.Getwd(); err == nil {
			if rel, err := filepath.Rel(wd, dir); err == nil && filepath.IsLocal(rel) {
				dir = rel
			}
		}
	}
	return filepath.ToSlash(filepath.Clean(dir))
}

// selectComponents keeps the components named: by their directory (or one above it), the
// last element of the directory, or their module's name.
func selectComponents(comps []Component, names []string, dirs []string) ([]Component, error) {
	if len(names) == 0 {
		return comps, nil
	}
	var selected []Component
	for _, name := range names {
		name = filepath.ToSlash(filepath.Clean(name))
		found := false
		for _, c := range comps {
			if c.Label == name || strings.HasPrefix(c.Label, name+"/") || path.Base(c.Label) == name || (c.Module != nil && c.Module.Name == name) {
				found = true
				if !slices.ContainsFunc(selected, func(s Component) bool { return s.File == c.File }) {
					selected = append(selected, c)
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("no component '%s' in %s", name, strings.Join(dirs, ", "))
		}
	}
	// in the order of comps
	slices.SortStableFunc(selected, func(a, b Component) int {
		return slices.IndexFunc(comps, func(c Component) bool { return c.File == a.File }) - slices.IndexFunc(comps, func(c Component) bool { return c.File == b.File })
	})
	return selected, nil
}

func load(opts Options) ([]Component, *resolver, error) {
	mods, refs, kinds, err := scan(opts.Dirs)
	if err != nil {
		return nil, nil, err
	}
	comps, err := selectComponents(components(mods, refs, kinds, opts.Reverse), opts.Components, opts.Dirs)
	if err != nil {
		return nil, nil, err
	}
	return comps, newResolver(opts, mods), nil
}

// releaseCell describes whether a component is released. Application specs and examples
// are not released on their own, nor are modules outside git.
func (r *resolver) releaseCell(ctx context.Context, c Component) cell {
	if c.Module == nil || isExample(c.File) {
		return cell{}
	}
	s, ok := r.release(ctx, *c.Module)
	switch {
	case !ok:
		return cell{}
	case s.released():
		return cell{"released", green}
	}
	return cell{"not released: " + s.problem(), red}
}

// versionCell shows the version of a component's module; application specs have none.
func versionCell(c Component) cell {
	if c.Module == nil {
		return cell{}
	}
	return cell{c.Module.Version, plain}
}

// shown is the target version as shown: marked if found in CustomOCI.
func (t target) shown() string {
	if t.custom {
		return t.version + " (custom)"
	}
	return t.version
}

// provenancef prints where a version comes from, with Provenance.
func (o Options) provenancef(format string, args ...any) {
	if o.Provenance {
		fmt.Fprintf(o.Stderr, format+"\n", args...)
	}
}

// Check compares every reference with the version of the referenced module: the local
// checkout, else the latest published version. It prints a table with a row per component
// that is not ok (with All: per component): its version, whether it is released, and its
// references that differ from the referenced module's version, as "<name> <referenced> /
// <current>" in the order of Update ("ok" if none does). A
// component is ok if it is released (or not released on its own) and all its references are
// current. It fails if a reference is outdated.
func Check(ctx context.Context, opts Options) error {
	comps, r, err := load(opts)
	if err != nil {
		return err
	}
	var tab table
	var outdated, hidden int
	for _, c := range comps {
		release := r.releaseCell(ctx, c)
		row := []cell{{c.Label, bold}, versionCell(c), release}
		for _, ref := range c.Refs {
			t := r.target(ctx, ref)
			at := fmt.Sprintf("%s:%d: %s %s", ref.File, ref.Line, ref, ref.Source.Version)
			switch {
			case t.err != nil:
				fmt.Fprintf(opts.Stderr, "warning: %s: unknown: %s\n", at, diag.Redact(t.err.Error()))
				row = append(row, cell{fmt.Sprintf("%s %s / ?", ref.Name, ref.Source.Version), red})
			case compare(string(ref.Source.Version), t.version) == 0:
				opts.provenancef("%s: current (%s)", at, t.from)
			case ref.Minimum && compare(string(ref.Source.Version), t.version) < 0:
				opts.provenancef("%s: minimum, %s available (%s)", at, t.version, t.from)
			case compare(string(ref.Source.Version), t.version) < 0:
				outdated++
				opts.provenancef("%s: outdated, %s (%s)", at, t.version, t.from)
				row = append(row, cell{fmt.Sprintf("%s %s / %s", ref.Name, ref.Source.Version, t.shown()), yellow})
			default:
				opts.provenancef("%s: newer than %s (%s)", at, t.version, t.from)
				row = append(row, cell{fmt.Sprintf("%s %s / %s", ref.Name, ref.Source.Version, t.shown()), cyan})
			}
		}
		if len(row) == 3 {
			if release.color != red && !opts.All {
				hidden++
				continue
			}
			row = append(row, cell{"ok", green})
		}
		tab.add(row...)
	}
	if err := tab.write(opts.Stdout, opts.Colors); err != nil {
		return err
	}
	switch {
	case hidden > 0 && len(tab.rows) == 0:
		fmt.Fprintf(opts.Stdout, "all %d components ok\n", hidden)
	case hidden > 0:
		fmt.Fprintf(opts.Stdout, "%d more components ok (-v lists them)\n", hidden)
	}
	if outdated > 0 {
		return fmt.Errorf("%d outdated references; update them with 'kplan versions update [COMPONENT...]'", outdated)
	}
	return nil
}

// Update sets the references of the components to the version of the referenced module's
// local checkout, else to its latest published version. Files are edited in place: only
// the version scalars change. It prints the components with references that change (with
// All: every component), the changed ones highlighted.
func Update(ctx context.Context, opts Options) error {
	comps, r, err := load(opts)
	if err != nil {
		return err
	}
	var tab table
	var edits []edit
	var unknown int
	for _, c := range comps {
		row := []cell{{c.Label, bold}, r.releaseCell(ctx, c)}
		changed := false
		for _, ref := range c.Refs {
			t := r.target(ctx, ref)
			switch {
			case t.err != nil:
				unknown++
				fmt.Fprintf(opts.Stderr, "warning: %s:%d: %s %s: unknown, unchanged: %s\n", ref.File, ref.Line, ref, ref.Source.Version, diag.Redact(t.err.Error()))
				row = append(row, cell{fmt.Sprintf("%s %s ?", ref.Name, ref.Source.Version), red})
				changed = true
			case string(ref.Source.Version) == t.version, ref.Minimum && compare(string(ref.Source.Version), t.version) < 0:
				// a minimum is raised by the module's author, when it needs something newer
				row = append(row, cell{fmt.Sprintf("%s %s", ref.Name, ref.Source.Version), plain})
			default:
				opts.provenancef("%s:%d: %s %s -> %s (%s)", ref.File, ref.Line, ref, ref.Source.Version, t.version, t.from)
				edits = append(edits, edit{ref: ref, to: t.version})
				row = append(row, cell{fmt.Sprintf("%s %s -> %s", ref.Name, ref.Source.Version, t.shown()), yellow})
				changed = true
			}
		}
		if changed || opts.All {
			tab.add(row...)
		}
	}
	if err := tab.write(opts.Stdout, opts.Colors); err != nil {
		return err
	}
	switch {
	case len(edits) == 0:
		fmt.Fprintln(opts.Stdout, "all references current")
	case opts.DryRun:
		fmt.Fprintf(opts.Stdout, "dry run: %d references would change\n", len(edits))
	default:
		files, err := apply(edits)
		if err != nil {
			return err
		}
		fmt.Fprintf(opts.Stdout, "updated %d references in %d files\n", len(edits), files)
	}
	if unknown > 0 {
		return fmt.Errorf("%d references left unchanged: no version known", unknown)
	}
	return nil
}

// isExample says whether a file is in an examples directory.
func isExample(file string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(filepath.Clean(file)), "/"), "examples")
}

type edit struct {
	ref Ref
	to  string
}

// apply replaces the version scalars, file by file, keeping everything else (comments,
// layout, quoting). A file whose content no longer matches the scan is left unchanged.
func apply(edits []edit) (int, error) {
	byFile := map[string][]edit{}
	var order []string
	for _, e := range edits {
		if byFile[e.ref.File] == nil {
			order = append(order, e.ref.File)
		}
		byFile[e.ref.File] = append(byFile[e.ref.File], e)
	}
	for _, file := range order {
		info, err := os.Stat(file)
		if err != nil {
			return 0, err
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return 0, err
		}
		lines := strings.SplitAfter(string(data), "\n")
		for _, e := range byFile[file] {
			if lines, err = replace(lines, e); err != nil {
				return 0, fmt.Errorf("%s:%d: %w", file, e.ref.Line, err)
			}
		}
		if err := os.WriteFile(file, []byte(strings.Join(lines, "")), info.Mode().Perm()); err != nil {
			return 0, err
		}
	}
	return len(order), nil
}

// replace swaps the version scalar of e.ref in its line for e.to, in the same style.
func replace(lines []string, e edit) ([]string, error) {
	if e.ref.Line < 1 || e.ref.Line > len(lines) {
		return nil, errNotFound
	}
	line := []rune(lines[e.ref.Line-1])
	col := e.ref.Column - 1
	old, repl := token(e.ref.style, string(e.ref.Source.Version)), token(e.ref.style, e.to)
	if col < 0 || col > len(line) || !strings.HasPrefix(string(line[col:]), old) {
		return nil, errNotFound
	}
	rest := string(line[col:])[len(old):]
	lines[e.ref.Line-1] = string(line[:col]) + repl + rest
	return lines, nil
}

// token writes a version as a YAML scalar of the given style.
func token(style yaml.Style, v string) string {
	switch {
	case style&yaml.DoubleQuotedStyle != 0:
		return strconv.Quote(v)
	case style&yaml.SingleQuotedStyle != 0:
		return "'" + strings.ReplaceAll(v, "'", "''") + "'"
	}
	return v
}
