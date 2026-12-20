// Package runner runs external programs (git, kcl) directly, never through a shell.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/kplan-k8s/cli/internal/diag"
)

// Runner runs commands. With --debug, it prints each command and passes the
// command's output through to the debug writer (stderr), never to stdout.
type Runner struct {
	Log *diag.Logger
	// Debug receives the commands' stdout and stderr when debug output is enabled.
	Debug io.Writer
	// Env holds environment variables ("NAME=value") set for the commands in addition to, or
	// instead of, the inherited ones.
	Env []string
}

// waitDelay bounds how long Run waits for a killed command's output to close.
const waitDelay = 2 * time.Second

// Run runs name with args in dir ("" for the current directory) and returns its
// standard output with surrounding whitespace removed.
func (r *Runner) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	return r.run(ctx, dir, nil, nil, name, args)
}

// RunPassStderr is Run, but the command's stderr is also copied to w while it
// runs, so warnings reach the user even when the command succeeds.
func (r *Runner) RunPassStderr(ctx context.Context, dir string, w io.Writer, name string, args ...string) (string, error) {
	return r.run(ctx, dir, nil, w, name, args)
}

// RunPassOutput runs name with args in dir like Run, copying its stdout to stdout and its
// stderr to stderr while it runs (both redacted), e.g. for test results; errors do not repeat
// them.
func (r *Runner) RunPassOutput(ctx context.Context, dir string, stdout, stderr io.Writer, name string, args ...string) error {
	_, err := r.run(ctx, dir, stdout, stderr, name, args)
	return err
}

func (r *Runner) run(ctx context.Context, dir string, passStdout, passStderr io.Writer, name string, args []string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	r.Log.Debugf("Run: %s", line)
	if dir != "" {
		r.Log.Debugf("     cwd: %s", dir)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if len(r.Env) > 0 {
		cmd.Env = append(os.Environ(), r.Env...)
	}
	// When ctx is cancelled the command is killed, but programs it started (git's
	// remote helpers, ssh) may keep its output pipes open; stop waiting for them.
	cmd.WaitDelay = waitDelay
	setProcessGroup(cmd)
	var stdout, stderr bytes.Buffer
	stdoutW, stderrW := io.Writer(&stdout), io.Writer(&stderr)
	var debug io.Writer
	if r.Log.IsDebug() && r.Debug != nil {
		debug = r.Debug
	}
	// Whether stderr is shown while the command runs; then errors need not repeat it.
	stderrShown := debug != nil || passStderr != nil
	stdoutShown := passStdout != nil
	// What is shown is redacted line by line (git may repeat a URL with its
	// credentials). The command's stdout and stderr are copied concurrently.
	var shown []*redactingWriter
	if stderrShown {
		mu := &sync.Mutex{}
		show := func(w io.Writer) io.Writer {
			r := &redactingWriter{w: &lockedWriter{mu: mu, w: w}}
			shown = append(shown, r)
			return r
		}
		if passStdout != nil {
			stdoutW = io.MultiWriter(&stdout, show(passStdout))
		} else if debug != nil {
			stdoutW = io.MultiWriter(&stdout, show(debug))
		}
		if passStderr == nil {
			passStderr = debug
		}
		stderrW = io.MultiWriter(&stderr, show(passStderr))
	}
	cmd.Stdout, cmd.Stderr = stdoutW, stderrW
	err := cmd.Run()
	for _, r := range shown {
		r.flush()
	}
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return "", fmt.Errorf("required executable not found: %s", name)
	case err != nil && ctx.Err() != nil:
		return "", fmt.Errorf("command interrupted: %s: %w", name, ctx.Err())
	case err != nil:
		msg := fmt.Sprintf("command failed: %s: %v", line, err)
		// Like the Python implementation, add the command's stderr, or its stdout if
		// stderr is empty; but do not repeat stderr that was already shown.
		detail := strings.TrimSpace(stderr.String())
		switch {
		case stderrShown && (detail != "" || stdoutShown):
			detail = ""
		case detail == "":
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			msg += "\n" + detail
		}
		return "", errors.New(diag.Redact(msg))
	}
	return strings.TrimSpace(stdout.String()), nil
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// redactingWriter passes complete lines to w with credentials in URLs hidden.
type redactingWriter struct {
	w   io.Writer
	buf []byte
}

func (r *redactingWriter) Write(p []byte) (int, error) {
	r.buf = append(r.buf, p...)
	for {
		i := bytes.IndexByte(r.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		if _, err := io.WriteString(r.w, diag.Redact(string(r.buf[:i+1]))); err != nil {
			return 0, err
		}
		r.buf = r.buf[i+1:]
	}
}

// flush writes a last line without a newline.
func (r *redactingWriter) flush() {
	if len(r.buf) > 0 {
		io.WriteString(r.w, diag.Redact(string(r.buf)))
		r.buf = nil
	}
}
