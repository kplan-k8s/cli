package source

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kplan-k8s/cli/internal/spec"
)

// gitRepo creates a repository with a commit tagged 0.0.86 and a later commit on
// the default branch, and returns its file:// URL and the tagged commit.
func gitRepo(t *testing.T) (url, commit string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) string {
		return strings.TrimSpace(run(t, dir, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...))
	}
	git("init", "--quiet")
	os.WriteFile(filepath.Join(dir, "kplan.yaml"), []byte("kind: KPlanPackage\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".hidden"), []byte("h\n"), 0o644)
	git("add", ".")
	git("commit", "--quiet", "-m", "one")
	git("tag", "0.0.86")
	commit = git("rev-parse", "HEAD")
	os.WriteFile(filepath.Join(dir, "later.k"), []byte("later = 1\n"), 0o644)
	git("add", ".")
	git("commit", "--quiet", "-m", "two")
	return "file://" + filepath.ToSlash(dir), commit
}

func TestFetchGit(t *testing.T) {
	url, commit := gitRepo(t)
	f := newFetcher(t, nil)
	got, err := f.Fetch(context.Background(), "packages", spec.Source{Type: spec.Git, URL: url, Version: spec.Version("0.0.86")})
	if err != nil {
		t.Fatal(err)
	}
	if got != commit {
		t.Errorf("digest = %s, want commit %s", got, commit)
	}
	if tree := listTree(t, filepath.Join(f.Root, "packages")); tree != ".hidden kplan.yaml" {
		t.Errorf("files = %q, want the tagged checkout without .git", tree)
	}
	// A commit hash works as a version too.
	f = newFetcher(t, nil)
	if got, err := f.Fetch(context.Background(), "packages", spec.Source{Type: spec.Git, URL: url, Version: spec.Version(commit)}); err != nil || got != commit {
		t.Errorf("checkout by commit: %s, %v", got, err)
	}
}

func TestFetchGitErrors(t *testing.T) {
	url, _ := gitRepo(t)
	tests := []struct{ url, version, want string }{
		{url, "9.9.9", "9.9.9"}, // git's own message names the version
		{url + "-missing", "1", "command failed: git clone"},
		{"--upload-pack=touch /tmp/pwned", "1", "invalid git url"},
		{"ext::sh -c touch% /tmp/pwned", "1", "invalid git url"},
		{"fd::17", "1", "remote helpers"},
		{"https://h/r\nx", "1", "whitespace or control"},
		{"/abs/path/repo", "1", "invalid git url"},
		{url, "--orphan=x", "invalid git version"},
		{url, "a b", "invalid git version"},
	}
	for _, tt := range tests {
		f := newFetcher(t, nil)
		_, err := f.Fetch(context.Background(), "packages", spec.Source{Type: spec.Git, URL: tt.url, Version: spec.Version(tt.version)})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q @ %q: error = %v, want %q", tt.url, tt.version, err, tt.want)
		}
	}
}

func TestValidateGitURL(t *testing.T) {
	for _, ok := range []string{
		"https://git.example.com/repo/kplan-packages", "http://h/r", "ssh://git@h:22/r.git", "git://h/r",
		"file:///srv/repo", "git@github.com:org/repo.git", "github.com:org/repo", "HTTPS://h/r",
	} {
		if err := validateGitURL(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "-u", "ext::x", "https://h/r::x", "relative/path", "../repo", `C:\repo`, "C:/repo", "ftp://h/r", "h:/abs",
	} {
		if err := validateGitURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
