// Package kclmod writes the kcl.mod files that tie the workspace's modules
// together for `kcl run`.
package kclmod

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kplan-k8s/cli/internal/constants"
	"github.com/kplan-k8s/cli/internal/fsutil"
)

// Format returns a kcl.mod for package name at version, depending on the sibling
// modules deps (as <dir>/<dep>; dir defaults to "..").
func Format(name, version, dir string, deps []string) string {
	if dir == "" {
		dir = ".."
	}
	paths := make([]Dep, len(deps))
	for i, d := range deps {
		paths[i] = Dep{Name: d, Path: filepath.Join(dir, d)}
	}
	return FormatPaths(name, version, paths)
}

// Dep is a dependency on the module in directory Path, or, with OCI or Git set,
// on the module at that oci:// or git URL with tag Tag.
type Dep struct{ Name, Path, OCI, Git, Tag string }

// FormatPaths returns a kcl.mod for package name at version with the given
// dependencies.
func FormatPaths(name, version string, deps []Dep) string {
	return FormatComment("", name, version, deps)
}

// FormatComment returns a kcl.mod as FormatPaths, starting with comment ("" for
// none), whose lines are written as TOML comments.
func FormatComment(comment, name, version string, deps []Dep) string {
	var b strings.Builder
	if comment != "" {
		for _, line := range strings.Split(comment, "\n") {
			b.WriteString(strings.TrimRight("# "+line, " ") + "\n")
		}
	}
	fmt.Fprintf(&b, "[package]\nname = %s\nedition = %s\nversion = %s\n\n[dependencies]\n", quote(name), quote("v"+constants.DefaultKCLEdition), quote(version))
	lines := make([]string, len(deps))
	for i, d := range deps {
		switch {
		case d.OCI != "":
			lines[i] = fmt.Sprintf("%s = { oci = %s, tag = %s }", key(d.Name), quote(d.OCI), quote(d.Tag))
		case d.Git != "":
			lines[i] = fmt.Sprintf("%s = { git = %s, tag = %s }", key(d.Name), quote(d.Git), quote(d.Tag))
		default:
			lines[i] = fmt.Sprintf("%s = { path = %s }", key(d.Name), quote(d.Path))
		}
	}
	b.WriteString(strings.Join(lines, "\n") + "\n")
	return b.String()
}

// Write writes dir/kcl.mod (see Format), replacing the file (see fsutil.WriteFile).
func Write(dir, name, version string, relPath string, deps []string) error {
	return fsutil.WriteFile(filepath.Join(dir, "kcl.mod"), []byte(Format(name, version, relPath, deps)), 0o644)
}

// WritePaths writes dir/kcl.mod (see FormatPaths), replacing the file.
func WritePaths(dir, name, version string, deps []Dep) error {
	return fsutil.WriteFile(filepath.Join(dir, "kcl.mod"), []byte(FormatPaths(name, version, deps)), 0o644)
}

// quote returns s as a TOML basic string.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// key returns k as a TOML key: bare if possible (module names always are).
func key(k string) string {
	if k != "" && strings.Trim(k, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") == "" {
		return k
	}
	return quote(k)
}
