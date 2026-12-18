package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	reverse, plain = "\x1b[7m", "\x1b[27m"
	faint, normal  = "\x1b[2m", "\x1b[22m"
)

var wide = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x1100, 0x115f, 1}, {0x2e80, 0xa4cf, 1}, {0xac00, 0xd7a3, 1}, {0xf900, 0xfaff, 1},
		{0xfe30, 0xfe4f, 1}, {0xff00, 0xff60, 1}, {0xffe0, 0xffe6, 1},
	},
	R32: []unicode.Range32{{0x1f300, 0x1faff, 1}, {0x20000, 0x3fffd, 1}},
}

// runeWidth is how many cells a character takes: none for accents that go on
// the one before, two for East Asian ones and emoji.
func runeWidth(r rune) int {
	switch {
	case r < 0x300:
		return 1
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0
	case unicode.Is(wide, r):
		return 2
	}
	return 1
}

// glyph is what a character looks like at screen column x. Bytes that would
// confuse the terminal show as a question mark.
func glyph(r rune, x int) (string, int) {
	switch {
	case r == '\t':
		n := tabWidth - x%tabWidth
		return strings.Repeat(" ", n), n
	case r < ' ' || r >= 0x7f && r < 0xa0 || r == utf8.RuneError:
		return "?", 1
	}
	return string(r), runeWidth(r)
}

// cells is the screen column of byte col in line.
func cells(line string, col int) int {
	x := 0
	for i, r := range line {
		if i >= col {
			break
		}
		_, w := glyph(r, x)
		x += w
	}
	return x
}

// colAt is the byte in line that is shown at screen column x.
func colAt(line string, x int) int {
	at := 0
	for i, r := range line {
		_, w := glyph(r, at)
		if at+w > x && w > 0 {
			return i
		}
		at += w
	}
	return len(line)
}

// cut shortens s to w cells.
func cut(s string, w int) string { return s[:colAt(s, w)] }

// render draws the cells left..left+w of a line. The bytes from..to are
// selected, and the line break too if eol is set.
func render(line string, left, w, from, to int, eol bool) string {
	var b strings.Builder
	x, on := 0, false
	mark := func(sel bool) {
		if sel != on {
			on = sel
			b.WriteString(map[bool]string{true: reverse, false: plain}[sel])
		}
	}
	for i, r := range line {
		s, n := glyph(r, x)
		if x+n > left+w {
			return b.String()
		}
		switch {
		case x >= left && (n > 0 || b.Len() > 0):
			mark(i >= from && i < to)
			b.WriteString(s)
		case x+n > left: // cut in half by the left edge
			mark(i >= from && i < to)
			b.WriteString(strings.Repeat(" ", x+n-left))
		}
		x += n
	}
	if eol && x >= left && x < left+w {
		mark(true)
		b.WriteString(" ")
	}
	return b.String()
}

func (e *Ed) rows() int { return max(e.h-2, 1) }

// frame returns the screen, row by row, and where the cursor is.
func (e *Ed) frame() (rows []string, cx, cy int) {
	d := e.doc()
	n := e.rows()
	status := ""
	switch e.mode {
	case modeHelp:
		for _, l := range strings.Split(help, "\n") {
			rows = append(rows, cut(l, e.w))
		}
		status = "Keys"
	case modeList:
		e.listAt = max(0, min(e.listAt, len(e.docs)-1)) // a question may have closed one
		first := max(0, e.listAt-n+1)
		for i := first; i < len(e.docs); i++ {
			row := cut(e.docs[i].title(), e.w)
			if i == e.listAt {
				row = reverse + row + plain
			}
			rows = append(rows, row)
		}
		cy = e.listAt - first
		status = "Open files: Enter goes there, Ctrl+S saves, Ctrl+W closes"
	default:
		gutter := 0 // line numbers and a space
		if e.numbers {
			gutter = len(strconv.Itoa(len(d.buf.Lines))) + 1
		}
		w := max(e.w-gutter, 1)
		d.reveal(w, n)
		from, to := d.sel()
		for l := d.top; l < min(d.top+n, len(d.buf.Lines)); l++ {
			line := d.buf.Lines[l]
			a, b := 0, len(line)
			if l == from.Line {
				a = from.Col
			}
			if l == to.Line {
				b = to.Col
			}
			if l < from.Line || l > to.Line {
				b = 0
			}
			row := render(line, d.left, w, a, b, l >= from.Line && l < to.Line)
			if gutter > 0 {
				row = fmt.Sprintf("%s%*d%s %s", faint, gutter-1, l+1, normal, row)
			}
			rows = append(rows, row)
		}
		cx, cy = gutter+cells(d.line(), d.pos.Col)-d.left, d.pos.Line-d.top
		status = d.title()
		if len(e.docs) > 1 {
			status += fmt.Sprintf("  (%d of %d)", e.cur+1, len(e.docs))
		}
	}
	rows = append(rows[:min(len(rows), n)], make([]string, n-min(len(rows), n))...)

	if e.prompt != nil && e.hint != "" {
		status = e.hint
	}
	where := fmt.Sprintf("%d,%d ", d.pos.Line+1, d.pos.Col+1)
	status = cut(" "+status, max(0, e.w-len(where)-1))
	pad := strings.Repeat(" ", max(0, e.w-cells(status, len(status))-len(where)))
	rows = append(rows, reverse+cut(status+pad+where, e.w))

	last := cut(e.msg, e.w)
	if e.job != nil {
		last = cut("Running "+e.job.name+"  (Esc stops it)", e.w)
	}
	if p := e.prompt; p != nil {
		last = p.label + p.text
		for cells(last, len(last)) >= e.w && last != "" { // keep the end in view
			_, size := utf8.DecodeRuneInString(last)
			last = last[size:]
		}
		cx, cy = cells(last, len(last)), n+1
	}
	return append(rows, last), cx, cy
}

func (d *Doc) title() string {
	if d.unsaved() {
		return d.name() + "*"
	}
	return d.name()
}
