package kplan

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kplan-k8s/cli/internal/layers"
)

// PlatformBuildOptions are the options of PlatformBuild.
type PlatformBuildOptions struct {
	Dir    string // the platform's directory
	Out    string // the directory to write the merged platform to; must not exist or be empty
	Stdout io.Writer
}

// PlatformBuild merges the platform in opts.Dir with its bases into opts.Out (see
// layers.Platform.Build) and prints what it built.
func PlatformBuild(opts PlatformBuildOptions) error {
	p, err := layers.Find(opts.Dir)
	if err != nil {
		return err
	}
	if err := p.Build(opts.Out); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "built platform %s %s into %s (layers: %s)\n", p.Name, p.Version, opts.Out, strings.Join(relLayers(p), ", "))
	return nil
}

// relLayers returns the layers of p relative to the directory above its topmost one.
func relLayers(p *layers.Platform) []string {
	var dirs []string
	base := filepath.Dir(p.Layers[0])
	for _, d := range p.Layers {
		if rel, err := filepath.Rel(base, d); err == nil {
			d = filepath.ToSlash(rel)
		}
		dirs = append(dirs, d)
	}
	return dirs
}

// PlatformListOptions are the options of PlatformList.
type PlatformListOptions struct {
	Dir    string // the directory to search, default "."
	Stdout io.Writer
}

// PlatformAffectedOptions are the options of PlatformAffected.
type PlatformAffectedOptions struct {
	Dir    string   // the directory to search for platforms, default "."
	Files  []string // changed files, relative to the current directory
	Stdout io.Writer
}

// PlatformAffected prints the names of the platforms in opts.Dir and below that a change of
// opts.Files changes (see layers.Platform.Includes), one per line, sorted.
func PlatformAffected(opts PlatformAffectedOptions) error {
	found, err := findPlatforms(opts.Dir)
	if err != nil {
		return err
	}
	var names []string
	for _, p := range found {
		for _, f := range opts.Files {
			if f = strings.TrimSpace(f); f == "" {
				continue
			}
			ok, err := p.Includes(f)
			if err != nil {
				return err
			}
			if ok {
				names = append(names, p.Name)
				break
			}
		}
	}
	slices.Sort(names)
	for _, n := range slices.Compact(names) {
		fmt.Fprintln(opts.Stdout, n)
	}
	return nil
}

// findPlatforms returns the platforms in dir ("": ".") and below, sorted by directory.
// Hidden directories, apps/ and build/ are skipped.
func findPlatforms(dir string) ([]*layers.Platform, error) {
	if dir == "" {
		dir = "."
	}
	root, err := filepath.Abs(dir) // layers.Find returns absolute directories
	if err != nil {
		return nil, err
	}
	var found []*layers.Platform
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "apps" || d.Name() == "build") {
			return filepath.SkipDir
		}
		if !layers.IsLeaf(p) {
			return nil // no platform: nothing, a base, or another kind of module
		}
		pl, err := layers.Find(p)
		if err != nil {
			return err
		}
		found = append(found, pl)
		return filepath.SkipDir // a platform has none below it (Build checks)
	})
	return found, err
}

// PlatformList prints the platforms in opts.Dir and below, one per line: name, version and
// directory (relative to opts.Dir), sorted by directory. Hidden directories, apps/ and build/
// are skipped. It fails for an invalid platform: a name that is no registry path component, a
// name two platforms share, or a directory structure Find refuses.
func PlatformList(opts PlatformListOptions) error {
	found, err := findPlatforms(opts.Dir)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(cmp.Or(opts.Dir, "."))
	if err != nil {
		return err
	}
	names := map[string]string{}
	var problems []string
	for _, p := range found {
		rel, err := filepath.Rel(root, p.Dir)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !layers.ValidName(p.Name) {
			problems = append(problems, fmt.Sprintf("%s: platform name %q is no valid path component of a registry: lowercase letters and digits, separated by '.', '_' or '-'; set a valid name in its kplan.yaml", rel, p.Name))
		}
		if other, ok := names[p.Name]; ok {
			problems = append(problems, fmt.Sprintf("%s and %s: both platforms are named %s; set another name in one's kplan.yaml", other, rel, p.Name))
		}
		names[p.Name] = rel
		fmt.Fprintf(opts.Stdout, "%s %s %s\n", p.Name, p.Version, rel)
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}
