package runner

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kplan-k8s/cli/internal/diag"
)

func requireSh(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
}

func TestRun(t *testing.T) {
	requireSh(t)
	r := &Runner{Log: diag.New(io.Discard, false, false)}
	out, err := r.Run(context.Background(), t.TempDir(), "sh", "-c", "pwd >/dev/null; printf '  out\\n'; echo noise >&2")
	if err != nil || out != "out" {
		t.Errorf("Run = %q, %v; want \"out\"", out, err)
	}
}

// Env adds to the inherited environment, and overrides a variable set there.
func TestRunEnv(t *testing.T) {
	requireSh(t)
	t.Setenv("KPLAN_TEST_INHERITED", "kept")
	t.Setenv("KCL_PKG_PATH", "/shared")
	r := &Runner{Log: diag.New(io.Discard, false, false), Env: []string{"KCL_PKG_PATH=/private"}}
	out, err := r.Run(context.Background(), "", "sh", "-c", "echo $KPLAN_TEST_INHERITED $KCL_PKG_PATH")
	if err != nil || out != "kept /private" {
		t.Errorf("Run = %q, %v; want \"kept /private\"", out, err)
	}
}

func TestRunErrors(t *testing.T) {
	requireSh(t)
	r := &Runner{Log: diag.New(io.Discard, false, false)}
	_, err := r.Run(context.Background(), "", "kplan-no-such-tool")
	if err == nil || err.Error() != "required executable not found: kplan-no-such-tool" {
		t.Errorf("missing tool: %v", err)
	}
	_, err = r.Run(context.Background(), "", "sh", "-c", "echo 'fatal: bad ref' >&2; exit 3")
	if err == nil || !strings.Contains(err.Error(), "command failed: sh -c") || !strings.Contains(err.Error(), "exit status 3\nfatal: bad ref") {
		t.Errorf("failing tool: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = r.Run(ctx, "", "sh", "-c", "sleep 5")
	if err == nil || !strings.Contains(err.Error(), "command interrupted") {
		t.Errorf("cancelled tool: %v", err)
	}
}

// A cancelled command whose own child keeps the output pipe open (like git's
// remote helpers) must not block Run until that child exits.
func TestRunCancelDoesNotWaitForGrandchildren(t *testing.T) {
	requireSh(t)
	r := &Runner{Log: diag.New(io.Discard, false, false)}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := r.Run(ctx, "", "sh", "-c", "sleep 8 & wait")
	if err == nil {
		t.Fatal("cancelled command succeeded")
	}
	if d := time.Since(start); d > waitDelay+5*time.Second {
		t.Errorf("Run returned after %v, want about %v", d, waitDelay)
	}
}

// kcl's warnings must reach the user on success; on failure they are not repeated.
func TestRunPassStderr(t *testing.T) {
	requireSh(t)
	r := &Runner{Log: diag.New(io.Discard, false, false)}
	var shown bytes.Buffer
	out, err := r.RunPassStderr(context.Background(), "", &shown, "sh", "-c", "echo manifests; echo 'warning: x' >&2")
	if err != nil || out != "manifests" || shown.String() != "warning: x\n" {
		t.Errorf("success: out %q, err %v, stderr shown %q", out, err, shown.String())
	}
	shown.Reset()
	_, err = r.RunPassStderr(context.Background(), "", &shown, "sh", "-c", "echo 'kcl: failed' >&2; exit 1")
	if err == nil || strings.HasSuffix(err.Error(), "\nkcl: failed") || shown.String() != "kcl: failed\n" {
		t.Errorf("failure: err %v, stderr shown %q", err, shown.String())
	}
	// Without stderr, the error carries stdout, as in the Python implementation.
	_, err = r.Run(context.Background(), "", "sh", "-c", "echo 'only stdout'; exit 2")
	if err == nil || !strings.HasSuffix(err.Error(), "exit status 2\nonly stdout") {
		t.Errorf("stdout detail: %v", err)
	}
}

// RunPassOutput shows both streams while the command runs; an error does not repeat them.
func TestRunPassOutput(t *testing.T) {
	requireSh(t)
	r := &Runner{Log: diag.New(io.Discard, false, false)}
	var out, errOut bytes.Buffer
	err := r.RunPassOutput(context.Background(), "", &out, &errOut, "sh", "-c", "echo 'test_a: FAIL'; exit 1")
	if err == nil || strings.HasSuffix(err.Error(), "\ntest_a: FAIL") || out.String() != "test_a: FAIL\n" || errOut.Len() != 0 {
		t.Errorf("failure: err %v, stdout %q, stderr %q", err, out.String(), errOut.String())
	}
	out.Reset()
	if err := r.RunPassOutput(context.Background(), "", &out, &errOut, "sh", "-c", "echo ok; echo note >&2"); err != nil || out.String() != "ok\n" || errOut.String() != "note\n" {
		t.Errorf("success: err %v, stdout %q, stderr %q", err, out.String(), errOut.String())
	}
}

// Tool output that is shown is redacted too, including a last line without newline.
func TestShownOutputIsRedacted(t *testing.T) {
	requireSh(t)
	var shown bytes.Buffer
	r := &Runner{Log: diag.New(io.Discard, false, true), Debug: &shown}
	r.Run(context.Background(), "", "sh", "-c", "echo 'fatal: https://u:tok1@h/r' >&2; printf 'https://tok2@h/x'; exit 1")
	if strings.Contains(shown.String(), "tok1") || strings.Contains(shown.String(), "tok2") ||
		!strings.Contains(shown.String(), "https://xxxxx@h/r\n") || !strings.Contains(shown.String(), "https://xxxxx@h/x") {
		t.Errorf("shown output = %q", shown.String())
	}
}

// Debug output, including the tools' own output, goes to the debug writer
// (stderr in the CLI) and never to stdout.
func TestRunDebug(t *testing.T) {
	requireSh(t)
	var debug bytes.Buffer
	r := &Runner{Log: diag.New(&debug, false, true), Debug: &debug}
	dir := t.TempDir()
	out, err := r.Run(context.Background(), dir, "sh", "-c", "echo result; echo progress >&2")
	if err != nil || out != "result" {
		t.Fatalf("Run = %q, %v", out, err)
	}
	for _, want := range []string{"Run: sh -c echo result; echo progress >&2\n", "     cwd: " + dir + "\n", "result\n", "progress\n"} {
		if !strings.Contains(debug.String(), want) {
			t.Errorf("debug output lacks %q:\n%s", want, debug.String())
		}
	}
}
