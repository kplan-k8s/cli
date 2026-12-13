package source

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// fetchGit clones url, checks out version and returns the commit hash. The .git
// directory is removed afterwards, as in the Python implementation.
func (f *Fetcher) fetchGit(ctx context.Context, url, version, dir string) (string, error) {
	if err := validateGitURL(url); err != nil {
		return "", err
	}
	if err := validateGitVersion(version); err != nil {
		return "", err
	}
	// "--" ends the options, so neither url nor version can be read as one.
	if _, err := f.Runner.Run(ctx, "", "git", "clone", "--quiet", "--no-checkout", "--", url, dir); err != nil {
		return "", err
	}
	if _, err := f.Runner.Run(ctx, dir, "git", "checkout", "--quiet", version, "--"); err != nil {
		return "", err
	}
	digest, err := f.Runner.Run(ctx, dir, "git", "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		return "", err
	}
	return digest, nil
}

// scpLikeRE matches git's scp-like syntax: [user@]host:path.
var scpLikeRE = regexp.MustCompile(`^(?:[A-Za-z0-9._~-]+@)?[A-Za-z0-9.-]+:[^/\\]`)

// validateGitURL accepts the URL forms a module repository can reasonably use and
// rejects the rest, notably option-like values and git's "<transport>::<address>"
// remote helpers, which can run commands.
func validateGitURL(url string) error {
	switch {
	case url == "" || strings.HasPrefix(url, "-"):
		return fmt.Errorf("invalid git url %q", url)
	case strings.ContainsFunc(url, isSpaceOrControl):
		return fmt.Errorf("invalid git url %q: contains whitespace or control characters", url)
	case strings.Contains(url, "::"):
		return fmt.Errorf("invalid git url %q: remote helpers (<transport>::) are not allowed", url)
	}
	for _, scheme := range []string{"https://", "http://", "ssh://", "git://", "file://"} {
		if strings.HasPrefix(strings.ToLower(url), scheme) {
			return nil
		}
	}
	if !strings.Contains(url, "://") && scpLikeRE.MatchString(url) {
		return nil
	}
	return fmt.Errorf("invalid git url %q: use https://, http://, ssh://, git://, file:// or user@host:path", url)
}

func validateGitVersion(version string) error {
	if strings.HasPrefix(version, "-") || strings.ContainsFunc(version, isSpaceOrControl) {
		return fmt.Errorf("invalid git version %q", version)
	}
	return nil
}

func isSpaceOrControl(r rune) bool { return r <= ' ' || r == 0x7f }
