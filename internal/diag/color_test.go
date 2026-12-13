package diag

import (
	"bytes"
	"fmt"
	"testing"
)

func TestColorMessages(t *testing.T) {
	var b bytes.Buffer
	w := ColorMessages(&b)
	fmt.Fprintln(w, "Error: boom")
	fmt.Fprint(w, "warning: x\nnote: y\nplain note: z\n")
	fmt.Fprint(w, "partial ")
	fmt.Fprintln(w, "note: not at the start")
	want := "\x1b[31mError:\x1b[0m boom\n\x1b[33mwarning:\x1b[0m x\n\x1b[36mnote:\x1b[0m y\nplain note: z\npartial note: not at the start\n"
	if b.String() != want {
		t.Errorf("got %q\nwant %q", b.String(), want)
	}
	if Paint(false, Red, "x") != "x" || Paint(true, Red, "") != "" {
		t.Error("Paint without color")
	}
}

// Writing through ColorMessages means a terminal: other output is colored too.
func TestColorsThroughColorMessages(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	if !Colors(ColorMessages(&bytes.Buffer{})) || Colors(&bytes.Buffer{}) {
		t.Error("Colors does not recognize ColorMessages")
	}
	t.Setenv("NO_COLOR", "1")
	if Colors(ColorMessages(&bytes.Buffer{})) {
		t.Error("NO_COLOR ignored")
	}
}
