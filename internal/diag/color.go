package diag

import (
	"bytes"
	"io"
	"os"
)

// ANSI colors of the output.
const (
	Bold   = "1"
	Red    = "31"
	Green  = "32"
	Yellow = "33"
	Cyan   = "36"
)

// Colors says whether output to w is colored: on a terminal, unless NO_COLOR is set.
func Colors(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if _, ok := w.(*messageWriter); ok {
		return true // ColorMessages: on a terminal
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// Paint returns s in color (an ANSI code, e.g. Red), or s itself if on is false.
func Paint(on bool, color, s string) string {
	if !on || color == "" || s == "" {
		return s
	}
	return "\x1b[" + color + "m" + s + "\x1b[0m"
}

// messagePrefixes are the starts of lines ColorMessages colors.
var messagePrefixes = []struct {
	prefix []byte
	color  string
}{
	{[]byte("Error:"), Red},
	{[]byte("warning:"), Yellow},
	{[]byte("note:"), Cyan},
}

// ColorMessages returns a writer coloring the prefixes Error:, warning: and note: of the
// lines written to w; other output passes unchanged. Writes are expected to start a line
// with its prefix (as fmt.Fprintf of a whole message does).
func ColorMessages(w io.Writer) io.Writer {
	return &messageWriter{w: w, lineStart: true}
}

type messageWriter struct {
	w         io.Writer
	lineStart bool
}

func (m *messageWriter) Write(p []byte) (int, error) {
	var out bytes.Buffer
	rest := p
	for len(rest) > 0 {
		if m.lineStart {
			for _, mp := range messagePrefixes {
				if bytes.HasPrefix(rest, mp.prefix) {
					out.WriteString(Paint(true, mp.color, string(mp.prefix)))
					rest = rest[len(mp.prefix):]
					break
				}
			}
		}
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			out.Write(rest)
			m.lineStart = false
			break
		}
		out.Write(rest[:i+1])
		rest = rest[i+1:]
		m.lineStart = true
	}
	if _, err := m.w.Write(out.Bytes()); err != nil {
		return 0, err
	}
	return len(p), nil
}
