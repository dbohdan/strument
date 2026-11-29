package render

import (
	"unicode"

	"golang.org/x/text/width"
)

// displayWidth is the number of terminal columns a string occupies.
//
// A cell's alignment has to be measured in cells, not runes or bytes: CJK and
// emoji take two columns, combining marks and zero-width joiners take none.
// rune count would push every column after a wide character one to the left.
// The rules are the same ones internal/readline uses for its redraw, but that
// helper lives under a vendored internal/ package this one cannot import, so
// the small function is here rather than shared with it.
func displayWidth(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			n++ // a control inside a cell is one column, as on screen
		case unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) ||
			r == '\u200b' || r == '\u200d' || r == '\ufeff':
			// Combining marks, zero-width space/joiner, BOM.
			continue
		default:
			switch width.LookupRune(r).Kind() {
			case width.EastAsianWide, width.EastAsianFullwidth:
				n += 2
			default:
				n++
			}
		}
	}
	return n
}

// padRight appends spaces so s occupies w terminal columns. A string already
// wider than w is returned unchanged: an overflowing column lets the row wrap
// rather than silently losing the cell's text.
func padRight(s string, w int) string {
	if d := w - displayWidth(s); d > 0 {
		return s + spaces(d)
	}
	return s
}

func spaces(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = ' '
	}
	return string(b)
}
