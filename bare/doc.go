package main

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const maxFile = 64 << 20

// Doc is an open file with its cursor.
type Doc struct {
	buf    *Buffer
	path   string // absolute, "" for untitled
	label  string // name of a file without a path, like the output of commands
	pos    Pos    // the cursor
	anchor Pos    // the other end of the selection, pos if there is none
	top    int    // first line on screen
	left   int    // first screen column shown
	want   int    // screen column that Up and Down aim for, -1 for the cursor's
	jump   bool   // the cursor went far: center it if it left the screen
	crlf   bool   // restored on save; the buffer always holds \n
	mtime  time.Time
	size   int64
	warned bool // said that the file changed on disk
}

func readFile(path string) (text string, crlf bool, err error) {
	st, err := os.Stat(path)
	switch {
	case err != nil:
		return "", false, err
	case st.IsDir():
		return "", false, errors.New("is a directory")
	case !st.Mode().IsRegular():
		return "", false, errors.New("not a regular file")
	case st.Size() > maxFile:
		return "", false, errors.New("file too large")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	text = string(data)
	if strings.IndexByte(text, 0) >= 0 {
		return "", false, errors.New("binary file")
	}
	if n := strings.Count(text, "\n"); n > 0 && n == strings.Count(text, "\r\n") {
		text, crlf = strings.ReplaceAll(text, "\r\n", "\n"), true
	}
	return text, crlf, nil
}

// loadDoc opens a file. A missing one opens empty and is created on save.
func loadDoc(path string) (*Doc, error) {
	d := &Doc{path: path, want: -1}
	text := ""
	if path != "" {
		var err error
		text, d.crlf, err = readFile(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return nil, err
		}
		d.stamp()
	}
	d.buf = NewBuffer(text)
	return d, nil
}

// indent is one level of indentation: spaces if most indented lines start
// with them, else a tab.
func (d *Doc) indent() string {
	lines := d.buf.Lines
	tabs, spaces, width := 0, 0, 8
	for _, l := range lines[:min(len(lines), 2000)] {
		n := len(l) - len(strings.TrimLeft(l, " "))
		if strings.HasPrefix(l, "\t") {
			tabs++
		} else if n >= 2 && n < len(l) {
			spaces++
			width = min(width, n)
		}
	}
	if spaces > tabs {
		return strings.Repeat(" ", width)
	}
	return "\t"
}

func (d *Doc) name() string {
	if d.path == "" {
		return cmp.Or(d.label, "Untitled")
	}
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(cwd, d.path); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	return d.path
}

// stamp remembers what the file on disk looks like.
func (d *Doc) stamp() {
	d.mtime, d.size = time.Time{}, 0
	if st, err := os.Stat(d.path); err == nil {
		d.mtime, d.size = st.ModTime(), st.Size()
	}
}

func (d *Doc) changedOnDisk() bool {
	st, err := os.Stat(d.path)
	return d.path != "" && err == nil && !(st.ModTime().Equal(d.mtime) && st.Size() == d.size)
}

// reload takes the version on disk, as an undoable edit.
func (d *Doc) reload() error {
	text, crlf, err := readFile(d.path)
	d.stamp()
	if err != nil {
		return err
	}
	d.buf.Update(text, d.pos)
	d.buf.MarkSaved()
	d.crlf = crlf
	d.clamp()
	return nil
}

// save writes the file in place, which keeps its permissions and links.
func (d *Doc) save() error {
	if end := d.buf.End(); end.Col > 0 { // text files end with a newline
		d.buf.Replace(end, end, "\n", d.pos)
	}
	text := d.buf.String()
	if d.crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if err := os.MkdirAll(filepath.Dir(d.path), 0o777); err != nil { // folders of a new file
		return err
	}
	if err := os.WriteFile(d.path, []byte(text), 0o666); err != nil {
		return err
	}
	d.stamp()
	d.buf.MarkSaved()
	d.warned = false
	return nil
}

func (d *Doc) line() string { return d.buf.Lines[d.pos.Line] }

// sel returns the selection in order; both ends are equal if there is none.
func (d *Doc) sel() (from, to Pos) {
	if d.anchor.Less(d.pos) {
		return d.anchor, d.pos
	}
	return d.pos, d.anchor
}

// clamp brings the cursor back into the text after it changed underneath.
func (d *Doc) clamp() {
	for _, p := range []*Pos{&d.pos, &d.anchor} {
		p.Line = max(0, min(p.Line, len(d.buf.Lines)-1))
		l := d.buf.Lines[p.Line]
		p.Col = max(0, min(p.Col, len(l)))
		for p.Col > 0 && p.Col < len(l) && !utf8.RuneStart(l[p.Col]) {
			p.Col--
		}
	}
}

// to moves the cursor, and the anchor too unless the selection is extended.
func (d *Doc) to(p Pos, extend bool) {
	d.pos = p
	if !extend {
		d.anchor = p
	}
	d.want = -1
	d.buf.BreakMerge()
}

func (d *Doc) gotoLine(line, col int) {
	line = max(0, min(line-1, len(d.buf.Lines)-1))
	d.to(Pos{line, max(0, min(col-1, len(d.buf.Lines[line])))}, false)
	d.clamp()
	d.jump = true
}

func (d *Doc) prev(p Pos) Pos {
	if p.Col == 0 {
		if p.Line == 0 {
			return p
		}
		return Pos{p.Line - 1, len(d.buf.Lines[p.Line-1])}
	}
	for l := d.buf.Lines[p.Line]; p.Col > 0; { // accents go with their letter
		r, n := utf8.DecodeLastRuneInString(l[:p.Col])
		p.Col -= n
		if runeWidth(r) > 0 {
			break
		}
	}
	return p
}

func (d *Doc) next(p Pos) Pos {
	l := d.buf.Lines[p.Line]
	if p.Col == len(l) {
		if p.Line == len(d.buf.Lines)-1 {
			return p
		}
		return Pos{p.Line + 1, 0}
	}
	_, n := utf8.DecodeRuneInString(l[p.Col:])
	for p.Col += n; p.Col < len(l); p.Col += n {
		var r rune
		if r, n = utf8.DecodeRuneInString(l[p.Col:]); runeWidth(r) > 0 {
			break
		}
	}
	return p
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// wordLeft stops at the start of a word, wordRight at the end of one.
func (d *Doc) wordLeft(p Pos) Pos {
	l := d.buf.Lines[p.Line]
	if p.Col == 0 {
		return d.prev(p)
	}
	for word := false; p.Col > 0; {
		r, n := utf8.DecodeLastRuneInString(l[:p.Col])
		if !isWord(r) && word {
			break
		}
		word = isWord(r)
		p.Col -= n
	}
	return p
}

func (d *Doc) wordRight(p Pos) Pos {
	l := d.buf.Lines[p.Line]
	if p.Col == len(l) {
		return d.next(p)
	}
	for word := false; p.Col < len(l); {
		r, n := utf8.DecodeRuneInString(l[p.Col:])
		if !isWord(r) && word {
			break
		}
		word = isWord(r)
		p.Col += n
	}
	return p
}

// vertical moves n lines down and keeps the screen column.
func (d *Doc) vertical(n int, extend bool) {
	want := d.want
	if want < 0 {
		want = cells(d.line(), d.pos.Col)
	}
	l := max(0, min(d.pos.Line+n, len(d.buf.Lines)-1))
	d.to(Pos{l, colAt(d.buf.Lines[l], want)}, extend)
	d.want = want
}

// home goes to the first letter of the line, and from there to its start.
func (d *Doc) home() Pos {
	col := len(d.line()) - len(strings.TrimLeft(d.line(), " \t"))
	if d.pos.Col == col {
		col = 0
	}
	return Pos{d.pos.Line, col}
}

// replace swaps from..to for text and leaves the cursor after it.
func (d *Doc) replace(from, to Pos, text string) {
	p := d.buf.Replace(from, to, text, d.pos)
	d.pos, d.anchor, d.want = p, p, -1
}

// insert types text over the selection.
func (d *Doc) insert(text string) {
	from, to := d.sel()
	d.replace(from, to, text)
}

// enter starts a line with the indentation of the one before.
func (d *Doc) enter() {
	from, _ := d.sel()
	l := d.buf.Lines[from.Line][:from.Col]
	d.insert("\n" + l[:len(l)-len(strings.TrimLeft(l, " \t"))])
}

func (d *Doc) backspace() {
	if d.pos != d.anchor {
		d.insert("")
		return
	}
	p := d.prev(d.pos)
	// In indentation made of spaces, go back a whole level.
	if l, in := d.line()[:d.pos.Col], d.indent(); l != "" && in != "\t" && strings.Trim(l, " ") == "" {
		p.Col = (len(l) - 1) / len(in) * len(in)
	}
	d.replace(p, d.pos, "")
}

// erase deletes from the cursor to p, or the selection if there is one.
func (d *Doc) erase(p Pos) {
	if d.pos == d.anchor {
		d.anchor = p
	}
	d.insert("")
}

func (d *Doc) tab() {
	from, to := d.sel()
	switch in := d.indent(); {
	case from.Line != to.Line:
		d.shift(1)
	case in == "\t":
		d.insert(in)
	default:
		d.insert(in[:len(in)-cells(d.line(), from.Col)%len(in)])
	}
}

// shift indents the selected lines one level, or removes one if dir < 0.
func (d *Doc) shift(dir int) {
	from, to := d.sel()
	last := to.Line
	if to.Col == 0 && last > from.Line {
		last--
	}
	before, in := len(d.line()), d.indent()
	width := len(in)
	if in == "\t" {
		width = tabWidth
	}
	d.buf.Group(func() {
		for l := from.Line; l <= last; l++ {
			line := d.buf.Lines[l]
			if dir > 0 {
				if line != "" {
					d.buf.Replace(Pos{l, 0}, Pos{l, 0}, in, d.pos)
				}
				continue
			}
			n := min(width, len(line)-len(strings.TrimLeft(line, " ")))
			if strings.HasPrefix(line, "\t") {
				n = 1
			}
			d.buf.Replace(Pos{l, 0}, Pos{l, n}, "", d.pos)
		}
	})
	if from == to {
		d.pos.Col = max(0, d.pos.Col+len(d.line())-before)
		d.anchor = d.pos
	} else {
		d.anchor, d.pos = Pos{from.Line, 0}, Pos{last, len(d.buf.Lines[last])}
	}
	d.want = -1
}

func (d *Doc) undo(redo bool) {
	step := d.buf.Undo
	if redo {
		step = d.buf.Redo
	}
	if at, ok := step(); ok {
		d.pos, d.anchor, d.want, d.jump = at, at, -1, true
	}
}

// reveal scrolls so that the cursor is on a screen of w by h cells.
func (d *Doc) reveal(w, h int) {
	d.clamp()
	switch l := d.pos.Line; {
	case l >= d.top && l < d.top+h:
	case d.jump:
		d.top = l - h/2
	case l < d.top:
		d.top = l
	default:
		d.top = l - h + 1
	}
	d.jump = false
	d.top = max(0, min(d.top, len(d.buf.Lines)-1))
	switch x := cells(d.line(), d.pos.Col); {
	case x < w:
		d.left = 0
	case x < d.left:
		d.left = x
	case x >= d.left+w:
		d.left = x - w + 1
	}
}

// unsaved says whether closing the file would lose work. Output of commands
// never counts: it can be had again.
func (d *Doc) unsaved() bool { return d.buf.Dirty() && (d.path != "" || d.label == "") }
