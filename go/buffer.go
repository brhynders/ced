package main

import (
	"slices"
	"strings"
)

// Pos is a place in a buffer. Col counts bytes.
type Pos struct{ Line, Col int }

func (p Pos) Less(q Pos) bool { return p.Line < q.Line || p.Line == q.Line && p.Col < q.Col }

// Edit says that the text From..Old was replaced and now spans From..New.
type Edit struct{ From, Old, New Pos }

// Map moves a position so that it stays on the same text after the edit.
func (e Edit) Map(p Pos) Pos {
	switch {
	case p.Less(e.From):
		return p
	case p.Less(e.Old):
		return e.From
	case p.Line == e.Old.Line:
		return Pos{e.New.Line, e.New.Col + p.Col - e.Old.Col}
	}
	return Pos{p.Line + e.New.Line - e.Old.Line, p.Col}
}

type change struct {
	at       Pos
	del, ins string
	cursor   Pos // before the change, restored by undo
	group    int
}

// Buffer is text as lines, with undo. There is always at least one line.
type Buffer struct {
	Lines   []string
	Version int
	OnEdit  func(Edit)

	changes    []change
	done       int // changes[:done] are applied
	saved      int // value of done at the last save, -1 if unreachable
	group      int
	groupDepth int
	mergeable  bool
}

func NewBuffer(text string) *Buffer { return &Buffer{Lines: strings.Split(text, "\n")} }

func (b *Buffer) String() string { return strings.Join(b.Lines, "\n") }
func (b *Buffer) End() Pos       { l := len(b.Lines) - 1; return Pos{l, len(b.Lines[l])} }

func (b *Buffer) Text(from, to Pos) string {
	if from.Line == to.Line {
		return b.Lines[from.Line][from.Col:to.Col]
	}
	var s strings.Builder
	s.WriteString(b.Lines[from.Line][from.Col:])
	for _, l := range b.Lines[from.Line+1 : to.Line] {
		s.WriteByte('\n')
		s.WriteString(l)
	}
	s.WriteByte('\n')
	s.WriteString(b.Lines[to.Line][:to.Col])
	return s.String()
}

// advance returns the position after text inserted at p.
func advance(p Pos, text string) Pos {
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		return Pos{p.Line + strings.Count(text, "\n"), len(text) - i - 1}
	}
	return Pos{p.Line, p.Col + len(text)}
}

func (b *Buffer) apply(from, to Pos, text string) Pos {
	end := advance(from, text)
	parts := strings.Split(b.Lines[from.Line][:from.Col]+text+b.Lines[to.Line][to.Col:], "\n")
	b.Lines = slices.Replace(b.Lines, from.Line, to.Line+1, parts...)
	b.Version++
	if b.OnEdit != nil {
		b.OnEdit(Edit{from, to, end})
	}
	return end
}

// Replace swaps from..to for text and returns the end of the new text.
func (b *Buffer) Replace(from, to Pos, text string, cursor Pos) Pos {
	if from == to && text == "" {
		return from
	}
	if b.done < len(b.changes) { // a new edit drops the redo branch
		b.changes = b.changes[:b.done]
		if b.saved > b.done {
			b.saved = -1
		}
	}
	del := b.Text(from, to)
	if !b.merge(from, to, del, text) {
		if b.groupDepth == 0 {
			b.group++
		}
		b.changes = append(b.changes, change{from, del, text, cursor, b.group})
		b.done = len(b.changes)
	}
	b.mergeable = true
	return b.apply(from, to, text)
}

// merge folds consecutive typing or backspacing into the last change, one
// undo step per word.
func (b *Buffer) merge(from, to Pos, del, ins string) bool {
	if !b.mergeable || b.groupDepth > 0 || b.done == 0 || b.saved == b.done {
		return false
	}
	c := &b.changes[b.done-1]
	switch {
	case del == "" && ins != "" && c.ins != "" && advance(c.at, c.ins) == from && !strings.Contains(ins, "\n"):
		last := c.ins[len(c.ins)-1]
		if last == '\n' || last == ' ' && ins[0] != ' ' {
			return false
		}
		c.ins += ins
		return true
	case ins == "" && del != "" && c.del != "" && c.ins == "" && to == c.at:
		c.del = del + c.del
		c.at = from
		return true
	}
	return false
}

// Group makes every edit in fn one undo step.
func (b *Buffer) Group(fn func()) {
	if b.groupDepth == 0 {
		b.group++
	}
	b.groupDepth++
	fn()
	b.groupDepth--
	if b.groupDepth == 0 {
		b.mergeable = false
	}
}

func (b *Buffer) BreakMerge() { b.mergeable = false }

func (b *Buffer) Undo() (cursor Pos, ok bool) {
	for g := 0; b.done > 0 && (!ok || b.changes[b.done-1].group == g); ok = true {
		b.done--
		c := b.changes[b.done]
		g = c.group
		b.apply(c.at, advance(c.at, c.ins), c.del)
		cursor = c.cursor
	}
	b.mergeable = false
	return
}

func (b *Buffer) Redo() (cursor Pos, ok bool) {
	for g := 0; b.done < len(b.changes) && (!ok || b.changes[b.done].group == g); ok = true {
		c := b.changes[b.done]
		b.done++
		g = c.group
		cursor = b.apply(c.at, advance(c.at, c.del), c.ins)
	}
	b.mergeable = false
	return
}

func (b *Buffer) Dirty() bool { return b.done != b.saved }
func (b *Buffer) MarkSaved()  { b.saved = b.done; b.mergeable = false }

// Update turns the text into `text` by replacing only the lines that differ,
// so cursors elsewhere stay put. One undo step.
func (b *Buffer) Update(text string, cursor Pos) {
	lines := strings.Split(text, "\n")
	lo, n, m := 0, len(b.Lines), len(lines)
	for lo < n && lo < m && b.Lines[lo] == lines[lo] {
		lo++
	}
	for n > lo && m > lo && b.Lines[n-1] == lines[m-1] {
		n--
		m--
	}
	if lo == n && lo == m {
		return
	}
	mid := strings.Join(lines[lo:m], "\n")
	b.Group(func() {
		switch {
		case lo < n && lo < m:
			b.Replace(Pos{lo, 0}, Pos{n - 1, len(b.Lines[n-1])}, mid, cursor)
		case n < len(b.Lines): // whole lines added or removed before line n
			if m > lo {
				mid += "\n"
			}
			b.Replace(Pos{lo, 0}, Pos{n, 0}, mid, cursor)
		default: // at the end of the buffer, so lo > 0
			if m > lo {
				mid = "\n" + mid
			}
			b.Replace(Pos{lo - 1, len(b.Lines[lo-1])}, b.End(), mid, cursor)
		}
	})
}
