//go:build unix

package runner

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kplan-k8s/cli/internal/diag"
)

// Without a terminal (an Argo CD plugin), cancelling a command also ends the
// programs it started.
func TestRunCancelKillsProcessGroup(t *testing.T) {
	requireSh(t)
	if hasTerminal() {
		t.Skip("has a controlling terminal: process groups are not used")
	}
	pidFile := filepath.Join(t.TempDir(), "pid")
	r := &Runner{Log: diag.New(io.Discard, false, false)}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := r.Run(ctx, "", "sh", "-c", "sleep 8 & echo $! >"+pidFile+"; wait"); err == nil {
		t.Fatal("cancelled command succeeded")
	}
	pid, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if out, _ := exec.Command("ps", "-o", "stat=", "-p", strings.TrimSpace(string(pid))).Output(); len(strings.TrimSpace(string(out))) > 0 && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
		t.Errorf("grandchild %s still running (state %s)", strings.TrimSpace(string(pid)), strings.TrimSpace(string(out)))
	}
}
