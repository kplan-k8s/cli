package kplan

import (
	"bytes"
	"fmt"
	"regexp"
	"sync"

	"github.com/kplan-k8s/cli/internal/spec"
)

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if len(w.buf) > w.max {
		w.buf = w.buf[len(w.buf)-w.max:]
	}
	return len(p), nil
}

func (w *tailWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.buf)
}

var (
	ansiRE          = regexp.MustCompile("\x1b\\[[0-9;]*m")
	missingSchemaRE = regexp.MustCompile(`attribute '(\w+)' not found in 'module '` + regexp.QuoteMeta(spec.ModuleCRS) + `''`)
)

// kclHint explains kcl errors kplan knows the cause of: a package using a
// handler schema the platform's handlers do not provide. "" if none applies.
func kclHint(kclStderr string) string {
	var schemas []string
	seen := map[string]bool{}
	for _, m := range missingSchemaRE.FindAllStringSubmatch(ansiRE.ReplaceAllString(kclStderr, ""), -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			schemas = append(schemas, m[1])
		}
	}
	var b bytes.Buffer
	for _, s := range schemas {
		fmt.Fprintf(&b, "\nhint: the platform's handlers do not provide schema '%s'; the package's metadata.customResourceHandlers names the handlers it was developed with", s)
	}
	return b.String()
}
