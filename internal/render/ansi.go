package render

import (
	"io"
	"strconv"
	"strings"
)

// ANSI is a Renderer that streams markdown to a terminal with ANSI styling.
// It is the live-render half of the port: smd.js's default renderer targets
// the DOM, so the terminal texture here is Strument's own.
//
// Layout choices: block elements are separated by one blank line (a single
// newline once inside a list), blockquotes get a "│ " prefix on every
// line, list items get bullets or ordinals with a two-space hanging indent
// per level, and tables are buffered until their last cell arrives so every
// column can be padded to the width of its widest cell and joined with " │ ".
// A table is the one block that does not stream; its words are all preserved.
// Link targets print after the label as " (url)"; bare URLs print once.
type ANSI struct {
	w     io.Writer
	color bool
	theme Theme
	width int // terminal width for full-width rules; <=0 falls back to 80

	stack      []ansiFrame
	styles     []string
	trailingNL int  // newlines at the tail of the visible output
	wrote      bool // any visible output yet

	// A table is buffered until its last cell has arrived: aligning a column
	// needs the widest cell in it, and that cell is often in a later row. The
	// surrounding prose still streams; only the table block is deferred.
	table *tableBuffer
}

type ansiFrame struct {
	tok      Token
	href     string
	checked  bool
	children int // tokens and text runs rendered into this frame
	ord      int // last ordinal for ListOrdered
}

// tableBuffer accumulates a table's rows while it streams. A cell holds its
// visible text; inline markup (bold, code, a link) has already been reduced to
// text by the parser, so recording AddText is enough to measure and render it.
// Inline *color* inside a cell is not replayed — color is cosmetic, and the
// cell's words are what the review surface has to preserve.
type tableBuffer struct {
	rows [][]string
	cur  []string
	// cell is the index of the open cell within the current row, or -1 when
	// between cells. Row 0 is the header.
	cell int
}

func newTableBuffer() *tableBuffer {
	return &tableBuffer{cell: -1}
}

func (b *tableBuffer) openRow() {
	b.cur = nil
	b.cell = -1
}

func (b *tableBuffer) openCell() {
	b.cur = append(b.cur, "")
	b.cell = len(b.cur) - 1
}

func (b *tableBuffer) addText(text string) {
	if b.cell >= 0 {
		b.cur[b.cell] += text
	}
}

func (b *tableBuffer) closeRow() {
	if b.cur != nil {
		b.rows = append(b.rows, b.cur)
	}
	b.cur = nil
	b.cell = -1
}

// Flush implements the optional interface Parser.End calls. A table left open
// at the end of the stream has no EndToken(Table) to draw it, so finish any
// open row, emit the aligned rows, and drop the leftover table frames from the
// stack so the renderer is left in a consistent state.
func (r *ANSI) Flush() {
	if !r.inTable() {
		return
	}
	// The parser leaves the final Table/TableRow/TableCell open. Close the
	// current cell's row into the buffer (openCell already appended it).
	if r.table.cur != nil {
		r.table.closeRow()
	}
	// Pop the buffered table frames (everything from Table up), since no
	// matching EndToken events will arrive for them.
	for len(r.stack) > 0 && r.stack[len(r.stack)-1].tok != Table {
		r.stack = r.stack[:len(r.stack)-1]
	}
	if len(r.stack) > 0 && r.stack[len(r.stack)-1].tok == Table {
		r.stack = r.stack[:len(r.stack)-1]
	}
	r.flushTable()
}

// flushTable draws the buffered table with each column at the width of its
// widest cell, then clears the buffer. Column alignment is only knowable once
// every row has arrived, so the table is the one block that does not stream.
//
// The separator under the header spans the rendered width instead of the old
// fixed 40 columns. A table wider than the terminal is left aligned and lets
// the terminal wrap it; no cell's text is ever shortened to make it fit.
func (r *ANSI) flushTable() {
	b := r.table
	r.table = nil
	if len(b.rows) == 0 {
		return
	}

	cols := 0
	for _, row := range b.rows {
		if len(row) > cols {
			cols = len(row)
		}
	}
	widths := make([]int, cols)
	for _, row := range b.rows {
		for i, cell := range row {
			if w := displayWidth(cell); w > widths[i] {
				widths[i] = w
			}
		}
	}

	const sep = " │ "
	rowWidth := func() int {
		w := displayWidth(sep) * (cols - 1)
		for _, cw := range widths {
			w += cw
		}
		return w
	}()

	// One leading space per row matches the cell text the parser keeps from
	// "| Name |", and gives the whole table a left margin.
	for ri, row := range b.rows {
		r.ensureNewlines(1)
		r.lineStart()
		for i := range cols {
			if i > 0 {
				r.out(sep)
			}
			cell := ""
			if i < len(row) {
				cell = row[i]
			}
			r.out(padRight(cell, widths[i]))
		}
		if ri == 0 {
			// Header underline, sized to the table rather than a fixed 40.
			r.out("\n" + r.prefix() + strings.Repeat("─", rowWidth))
		}
	}
	// A table is a block: leave the trailing blank line other blocks do.
	r.ensureNewlines(1)
}

// NewANSI returns an ANSI renderer writing to w. With color false it emits
// plain text with the same layout and no escape codes. theme supplies the
// palette (the assistant base color and the code color); width sets the
// horizontal-rule length (<=0 falls back to 80).
//
// The assistant base color is seeded as the permanent bottom of the style
// stack: token styles push on top and pop off, but the base is never popped,
// so reapplyStyles (reset, then re-enter open styles) always restores it and
// every line of assistant output carries the color. The caller resets the
// terminal (SGR 0) once the stream ends.
func NewANSI(w io.Writer, color bool, theme Theme, width int) *ANSI {
	r := &ANSI{w: w, color: color, theme: theme, width: width, stack: []ansiFrame{{tok: Document}}}
	if color && theme.Assistant != "" {
		r.styles = []string{theme.Assistant}
		r.esc(r.sgr(theme.Assistant))
	}
	return r
}

// ruleWidth is the horizontal-rule length: the terminal width, or 80 when
// unknown.
func (r *ANSI) ruleWidth() int {
	if r.width > 0 {
		return r.width
	}
	return 80
}

// AtLineStart reports whether the cursor is at the start of a fresh line —
// nothing written yet, or the last output ended in a newline. Callers mixing
// direct writes with the renderer use it to avoid double blank lines.
func (r *ANSI) AtLineStart() bool {
	return !r.wrote || r.trailingNL > 0
}

// out writes visible output and tracks trailing newlines for separator
// logic.
func (r *ANSI) out(s string) {
	if s == "" {
		return
	}
	_, _ = io.WriteString(r.w, s)
	r.wrote = true

	n := 0
	for n < len(s) && s[len(s)-1-n] == '\n' {
		n++
	}
	if n == len(s) {
		r.trailingNL += n // the whole write was newlines
	} else {
		r.trailingNL = n
	}
}

// esc writes escape sequences without touching the line accounting.
func (r *ANSI) esc(s string) {
	if s != "" {
		_, _ = io.WriteString(r.w, s)
	}
}

// ensureNewlines pads the output so at least n newlines end it. Before any
// output it does nothing: documents don't start with separators.
func (r *ANSI) ensureNewlines(n int) {
	if !r.wrote {
		return
	}
	for r.trailingNL < n {
		r.out("\n")
	}
}

// prefix is what every fresh line inside the current containers starts
// with: a quote bar per blockquote and a hanging indent per list level.
func (r *ANSI) prefix() string {
	var sb strings.Builder
	for _, f := range r.stack {
		switch f.tok {
		case Blockquote:
			sb.WriteString("│ ")
		case ListItem:
			sb.WriteString("  ")
		}
	}
	return sb.String()
}

// lineStart writes the container prefix if the cursor sits on a fresh line.
func (r *ANSI) lineStart() {
	if r.trailingNL > 0 || !r.wrote {
		r.out(r.prefix())
	}
}

func (r *ANSI) sgr(codes string) string {
	if !r.color || codes == "" {
		return ""
	}
	return "\x1b[" + codes + "m"
}

func (r *ANSI) styleFor(t Token) string {
	switch t {
	case Heading1, Heading2, Heading3, Heading4, Heading5, Heading6,
		StrongAst, StrongUnd:
		return "1"
	case ItalicAst, ItalicUnd:
		return "3"
	case Strike:
		return "9"
	case CodeInline, CodeBlock, CodeFence:
		// One distinct color for code — no background, no syntax
		// highlighting (deliberately excluded, per the guide's oracle).
		return r.theme.Code
	case Link, RawURL:
		return r.theme.Link
	case EquationBlock, EquationInline:
		return "2"
	default:
		return ""
	}
}

func (r *ANSI) pushStyle(codes string) {
	if codes == "" {
		return
	}
	r.styles = append(r.styles, codes)
	r.esc(r.sgr(codes))
}

func (r *ANSI) popStyle(codes string) {
	if codes == "" {
		return
	}
	r.styles = r.styles[:len(r.styles)-1]
	r.reapplyStyles()
}

// reapplyStyles resets the terminal and re-enters the still-open styles.
func (r *ANSI) reapplyStyles() {
	r.esc(r.sgr("0"))
	for _, s := range r.styles {
		r.esc(r.sgr(s))
	}
}

func isBlock(t Token) bool {
	switch t {
	case Paragraph, Heading1, Heading2, Heading3, Heading4, Heading5, Heading6,
		CodeBlock, CodeFence, Table, EquationBlock, Blockquote,
		ListUnordered, ListOrdered:
		return true
	default:
		return false
	}
}

// nested reports whether the renderer is inside a list item: nested blocks
// separate with a single newline instead of a blank line.
func (r *ANSI) nested() bool {
	for _, f := range r.stack {
		if f.tok == ListItem {
			return true
		}
	}
	return false
}

// inTable reports whether a table is currently being buffered. While it is,
// every event belongs to the table until EndToken(Table) flushes it.
func (r *ANSI) inTable() bool { return r.table != nil }

// AddToken implements Renderer.
func (r *ANSI) AddToken(t Token) {
	// While a table is buffered, tokens never reach the terminal: rows and
	// cells open slots in the buffer, and inline tokens (bold, code, link) are
	// recorded as frames but emit no styling. The table is drawn once, aligned,
	// when its EndToken arrives.
	if r.inTable() {
		switch t {
		case TableRow:
			r.table.openRow()
		case TableCell:
			r.table.openCell()
		}
		r.stack = append(r.stack, ansiFrame{tok: t})
		return
	}

	parent := &r.stack[len(r.stack)-1]

	if isBlock(t) {
		switch {
		case parent.children == 0:
			// First child of a fresh container: no blank separator, just a
			// clean line.
			r.ensureNewlines(1)
		case r.nested():
			r.ensureNewlines(1)
		default:
			r.ensureNewlines(2)
		}
	}
	parent.children++

	switch t {
	case Table:
		// Begin buffering. isBlock above already left the blank line before
		// the table; the rows and the trailing blank line are written at
		// flush, once every column's width is known.
		r.table = newTableBuffer()
	case LineBreak:
		r.out("\n")
	case Rule:
		r.lineStart()
		// Dashed hyphens: aider renders markdown through Rich, whose thematic
		// break is Rule(characters="-"). (The REPL's prompt separator is a
		// solid "─" instead — that comes from Rich's console.rule, not markdown.)
		r.out(strings.Repeat("-", r.ruleWidth()))
	case ListItem:
		r.ensureNewlines(1)
		r.lineStart()
		// parent is the list; the marker takes the item's own two columns.
		if parent.tok == ListOrdered {
			parent.ord++
			r.out(strconv.Itoa(parent.ord) + ". ")
		} else {
			r.out("• ")
		}
	case Heading1, Heading2, Heading3, Heading4, Heading5, Heading6:
		r.lineStart()
		if n := int(t) - int(Heading1) + 1; n <= 3 {
			r.out(strings.Repeat("#", n) + " ")
		}
	default:
	}

	r.stack = append(r.stack, ansiFrame{tok: t})
	r.pushStyle(r.styleFor(t))
}

// EndToken implements Renderer.
func (r *ANSI) EndToken() {
	f := r.stack[len(r.stack)-1]
	r.stack = r.stack[:len(r.stack)-1]

	if r.inTable() {
		switch f.tok {
		case Link, Image:
			// ANSI prints a link's target after its label; keep it in the cell.
			if f.href != "" {
				r.table.addText(" (" + f.href + ")")
			}
		case TableRow:
			r.table.closeRow()
		case Table:
			r.flushTable()
		}
		return // no style was pushed while buffering
	}

	r.popStyle(r.styleFor(f.tok))

	switch f.tok {
	case Checkbox:
		// The space after the checkbox arrives as regular text.
		if f.checked {
			r.out("[x]")
		} else {
			r.out("[ ]")
		}
	case Link, Image:
		if f.href != "" {
			r.esc(r.sgr("2"))
			r.out(" (" + f.href + ")")
			r.reapplyStyles()
		}
	case Rule, Paragraph, Heading1, Heading2, Heading3, Heading4, Heading5, Heading6,
		CodeBlock, CodeFence, EquationBlock:
		r.ensureNewlines(1)
	default:
	}
}

// AddText implements Renderer.
func (r *ANSI) AddText(text string) {
	if r.inTable() {
		r.table.addText(text)
		return
	}
	r.stack[len(r.stack)-1].children++
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			r.out("\n")
		}
		if line == "" {
			continue
		}
		r.lineStart()
		r.out(line)
	}
}

// SetAttr implements Renderer.
func (r *ANSI) SetAttr(a Attr, value string) {
	f := &r.stack[len(r.stack)-1]
	switch a {
	case AttrHref:
		if f.tok != RawURL {
			// A raw URL's text is the URL; don't print it twice.
			f.href = value
		}
	case AttrSrc:
		f.href = value
	case AttrChecked:
		f.checked = true
	case AttrLang:
		// Syntax highlighting is deliberately not v1; the fence body
		// renders in the code style regardless of language.
	case AttrStart:
		if n, err := strconv.Atoi(value); err == nil {
			f.ord = n - 1
		}
	}
}
