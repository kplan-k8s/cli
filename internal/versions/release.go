package versions

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// releaseState says whether a module checked out in git is released: its version is
// tagged, nothing in its directory changed since, and (online) the tag is pushed.
type releaseState struct {
	tag       string // tag of the module's version; "" if there is none
	commits   int    // commits changing the module's directory since the tag
	dirty     bool   // uncommitted changes in the module's directory
	notPushed string // remote the tag is missing from
}

func (s releaseState) released() bool {
	return s.tag != "" && s.commits == 0 && !s.dirty && s.notPushed == ""
}

// problem describes what is missing for a release.
func (s releaseState) problem() string {
	if s.tag == "" {
		if s.dirty {
			return "version not tagged, uncommitted changes"
		}
		return "version not tagged"
	}
	var changes []string
	if s.commits == 1 {
		changes = append(changes, "1 commit")
	} else if s.commits > 1 {
		changes = append(changes, strconv.Itoa(s.commits)+" commits")
	}
	if s.dirty {
		changes = append(changes, "uncommitted changes")
	}
	if len(changes) > 0 {
		return strings.Join(changes, " and ") + " since tag " + s.tag
	}
	return "tag " + s.tag + " not pushed to " + s.notPushed
}

// tagCandidates are the tags a module's version may have: prefixed with the module's category
// and name or its name (for repositories with several modules) or not, with or without "v".
func tagCandidates(category, name, version string) []string {
	tags := []string{name + "/" + version, name + "/v" + version, name + "-" + version, name + "-v" + version, version, "v" + version}
	if category != "" {
		tags = append([]string{category + "/" + name + "/" + version, category + "/" + name + "/v" + version}, tags...)
	}
	return tags
}

// release finds the release state of a module; ok is false if it is not in a git
// repository.
func (r *resolver) release(ctx context.Context, m Module) (releaseState, bool) {
	dir := filepath.Dir(m.File)
	git := func(args ...string) (string, error) {
		return r.fetcher.Runner.Run(ctx, dir, "git", args...)
	}
	top, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return releaseState{}, false
	}
	tags, ok := r.repoTags[top]
	if !ok {
		out, err := git("tag", "--list")
		if err != nil {
			return releaseState{}, false
		}
		tags = strings.Fields(out)
		r.repoTags[top] = tags
	}
	var s releaseState
	for _, t := range tagCandidates(m.Category, m.Name, m.Version) {
		if s.tag == "" && slices.Contains(tags, t) {
			s.tag = t
		}
	}
	// "." is the module's directory: changes elsewhere in the repository do not count.
	if out, err := git("status", "--porcelain", "--", "."); err == nil && out != "" {
		s.dirty = true
	}
	if s.tag == "" {
		return s, true
	}
	if out, err := git("rev-list", "--count", s.tag+"..HEAD", "--", "."); err == nil {
		s.commits, _ = strconv.Atoi(out)
	}
	if !r.opts.Offline {
		if out, err := git("remote"); err == nil && out != "" {
			remote := strings.Fields(out)[0]
			if slices.Contains(strings.Fields(out), "origin") {
				remote = "origin"
			}
			if out, err := git("ls-remote", "--tags", remote, "refs/tags/"+s.tag); err == nil && out == "" {
				s.notPushed = remote
			} else if err != nil {
				fmt.Fprintf(r.opts.Stderr, "warning: %s: %s: cannot check whether tag %s is pushed: %v\n", m.File, describe(m.Kind, m.Name), s.tag, err)
			}
		}
	}
	return s, true
}
