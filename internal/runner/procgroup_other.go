//go:build !unix

package runner

import "os/exec"

// setProcessGroup does nothing here: a cancelled command is killed, and programs
// it started may outlive it briefly (WaitDelay bounds the wait for them).
func setProcessGroup(*exec.Cmd) {}
