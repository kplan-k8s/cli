// Package diag writes verbose and debug diagnostics.
//
// Diagnostics never go to stdout: Argo CD treats everything a config management
// plugin prints on stdout as manifests, so the CLI hands a Logger its stderr.
package diag

import (
	"fmt"
	"io"
	"regexp"
)

// Logger prints messages enabled by the --verbose and --debug flags.
// The two levels are independent.
type Logger struct {
	w       io.Writer
	verbose bool
	debug   bool
}

// New returns a Logger that writes to w.
func New(w io.Writer, verbose, debug bool) *Logger {
	return &Logger{w: w, verbose: verbose, debug: debug}
}

// IsVerbose reports whether verbose messages are enabled.
func (l *Logger) IsVerbose() bool { return l.verbose }

// IsDebug reports whether debug messages are enabled.
func (l *Logger) IsDebug() bool { return l.debug }

// Verbosef prints a line if verbose messages are enabled.
func (l *Logger) Verbosef(format string, args ...any) {
	if l.verbose {
		fmt.Fprintln(l.w, Redact(fmt.Sprintf(format, args...)))
	}
}

// Debugf prints a line if debug messages are enabled.
func (l *Logger) Debugf(format string, args ...any) {
	if l.debug {
		fmt.Fprintln(l.w, Redact(fmt.Sprintf(format, args...)))
	}
}

// userinfoRE matches the credentials in http(s) URLs such as
// https://user:token@host/repo or https://token@host/repo.
var userinfoRE = regexp.MustCompile(`(?i)(https?://)[^/@\s]+@`)

// HasCredentials reports whether s contains an http(s) URL with credentials.
func HasCredentials(s string) bool { return userinfoRE.MatchString(s) }

// Redact hides credentials embedded in http(s) URLs. Everything the CLI prints
// about URLs (diagnostics, errors) goes through it, so tokens do not end up in
// Argo CD logs.
func Redact(s string) string {
	return userinfoRE.ReplaceAllString(s, "${1}xxxxx@")
}
