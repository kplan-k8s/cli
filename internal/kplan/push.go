package kplan

import (
	"context"
	"fmt"
	"io"

	"github.com/kplan-k8s/cli/internal/diag"
	"github.com/kplan-k8s/cli/internal/source"
)

// PushOptions are the options of Push.
type PushOptions struct {
	Dir        string // the module: its kcl.mod names it, with its version
	Repository string // registry/repository, without tag
	Log        *diag.Logger
	Stdout     io.Writer
}

// Push publishes the KCL module in opts.Dir as <repository>:<version> in the format of
// `kcl mod push`, with the registry credentials kplan uses for fetching, and prints the
// reference and digest.
func Push(ctx context.Context, opts PushOptions) error {
	f := &source.Fetcher{Log: opts.Log}
	p, err := f.Push(ctx, opts.Dir, opts.Repository)
	if err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "pushed %s@%s\n", diag.Redact(p.Ref), p.Digest)
	return nil
}
