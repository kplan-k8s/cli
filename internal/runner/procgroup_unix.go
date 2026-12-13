//go:build unix

package runner

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcessGroup makes a cancelled command take the programs it started (git's
// remote helpers, ssh) down with it, by running it in its own process group and
// killing the group. Only without a controlling terminal, as in an Argo CD plugin:
// a process outside the terminal's foreground group cannot prompt there (ssh key
// passphrases), and on a terminal Ctrl-C already reaches every process.
func setProcessGroup(cmd *exec.Cmd) {
	if hasTerminal() {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

func hasTerminal() bool {
	f, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	f.Close()
	return true
}
