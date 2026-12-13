package versions

import (
	"io"
	"strings"
	"unicode/utf8"
)

// color of a table cell, as ANSI escape code.
type color string

const (
	plain  color = ""
	bold   color = "1" // the component, first in each row
	green  color = "32"
	yellow color = "33"
	red    color = "31"
	cyan   color = "36"
)

type cell struct {
	text  string
	color color
}

// table writes rows of cells in columns as wide as their widest cell, so that the rows
// line up; with colors, the cells are colored.
type table struct {
	rows [][]cell
}

func (t *table) add(cells ...cell) { t.rows = append(t.rows, cells) }

func (t *table) write(w io.Writer, colors bool) error {
	var widths []int
	for _, row := range t.rows {
		for i, c := range row {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], utf8.RuneCountInString(c.text))
		}
	}
	var b strings.Builder
	for _, row := range t.rows {
		var line strings.Builder
		for i, c := range row {
			if i > 0 {
				line.WriteString("  ")
			}
			text := c.text
			if colors && c.color != plain {
				text = "\x1b[" + string(c.color) + "m" + text + "\x1b[0m"
			}
			line.WriteString(text)
			if i < len(row)-1 {
				line.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c.text)))
			}
		}
		b.WriteString(strings.TrimRight(line.String(), " "))
		b.WriteString("\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}
