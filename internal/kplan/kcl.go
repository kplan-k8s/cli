package kplan

import (
	"io"
	"os"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/runner"
)

// kclRunner returns a runner for kcl with a package cache of its own (KCL_PKG_PATH), and a
// function removing it. kplan gives kcl every module as a path dependency, so kcl needs nothing
// from a shared cache; with one, concurrent runs (an Argo CD refresh of many applications) wait
// for its lock, and kcl prints "waiting for package-cache lock..." to stdout, before the
// manifests.
func kclRunner(log *diag.Logger, debug io.Writer) (*runner.Runner, func(), error) {
	dir, err := os.MkdirTemp("", "kplan-kcl-")
	if err != nil {
		return nil, nil, err
	}
	r := &runner.Runner{Log: log, Debug: debug, Env: []string{"KCL_PKG_PATH=" + dir}}
	return r, func() { os.RemoveAll(dir) }, nil
}
