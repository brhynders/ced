package main

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/clipperhouse/displaywidth"
	textmate "github.com/eugenioenko/textmate-go"
)

// View is one tab: a document with its own cursor and scroll, or a terminal.
type View struct {
	Doc  *Doc
	Term *Terminal

	Pos, Anchor Pos // the selection lies between them
	Goal        int // column remembered by vertical moves, -1 when unset
	Top, Left   int // first visible line and column
	Follow      bool
	slideX      slide
	slideY      slide
	drawn       bool     // has been on screen, so it can scroll from there
	stops       [][2]Pos // tab stops of the snippet being filled in
	stopAt      int
	closers     []Pos // auto-inserted closers that typing or Backspace can consume
}

func newView(d *Doc, t *Terminal) *View {
	v := &View{Doc: d, Term: t, Goal: -1, Follow: true}
	if d != nil {
		d.views = append(d.views, v)
	}
	return v
}

func (v *View) Name() string {
	if v.Term != nil {
		return v.Term.Name()
	}
	return v.Doc.Name()
}

// --- Cells ------------------------------------------------------------------

// eachCell walks a line's grapheme clusters with their display columns.
func eachCell(s string, tab int, f func(off, col, w int, cluster string) bool) {
	if isASCII(s) {
		col := 0
		for i := range len(s) {
			w := 1
			if s[i] == '\t' {
				w = tab - col%tab
			}
			if !f(i, col, w, s[i:i+1]) {
				return
			}
			col += w
		}
		return
	}
	off, col := 0, 0
	for g := displaywidth.StringGraphemes(s); g.Next(); {
		c := g.Value()
		w := max(1, min(2, g.Width()))
		if c == "\t" {
			w = tab - col%tab
		}
		if !f(off, col, w, c) {
			return
		}
		off += len(c)
		col += w
	}
}

func (v *View) line(l int) string { return v.Doc.Buf.Lines[l] }

func (v *View) col(p Pos) int { // display column
	end := 0
	eachCell(v.line(p.Line), v.Doc.TabSize, func(off, col, w int, _ string) bool {
		if off >= p.Col {
			return false
		}
		end = col + w
		return true
	})
	return end
}

func (v *View) posAt(line, target int) Pos {
	at := len(v.line(line))
	eachCell(v.line(line), v.Doc.TabSize, func(off, col, w int, _ string) bool {
		if col+w > target {
			at = off
			return false
		}
		return true
	})
	return Pos{line, at}
}

// --- Cursor -----------------------------------------------------------------

func (v *View) Sel() (a, b Pos) {
	if v.Pos.Less(v.Anchor) {
		return v.Pos, v.Anchor
	}
	return v.Anchor, v.Pos
}
func (v *View) HasSel() bool { return v.Pos != v.Anchor }

func (v *View) place(p Pos, extend bool) {
	v.Pos = p
	if !extend {
		v.Anchor = p
	}
	v.Goal, v.Follow = -1, true
	v.closers = slices.DeleteFunc(v.closers, func(c Pos) bool { return c.Line != p.Line || c.Less(p) })
	for v.Doc.Fold.IsLineHidden(p.Line) {
		v.Doc.Fold.Expand(p.Line)
	}
}

// Goto moves the cursor as a deliberate jump, which ends the undo step.
func (v *View) Goto(p Pos, extend bool) {
	v.Doc.Buf.BreakMerge()
	v.place(p, extend)
}

func (v *View) next(p Pos) Pos {
	s := v.line(p.Line)
	if p.Col >= len(s) {
		if p.Line+1 < len(v.Doc.Buf.Lines) {
			return Pos{p.Line + 1, 0}
		}
		return p
	}
	if s[p.Col] < 0x80 && (p.Col+1 == len(s) || s[p.Col+1] < 0x80) {
		return Pos{p.Line, p.Col + 1}
	}
	g := displaywidth.StringGraphemes(s[p.Col:])
	g.Next()
	return Pos{p.Line, p.Col + len(g.Value())}
}

func (v *View) prev(p Pos) Pos {
	if p.Col == 0 {
		if p.Line == 0 {
			return p
		}
		return Pos{p.Line - 1, len(v.line(p.Line - 1))}
	}
	at := 0
	eachCell(v.line(p.Line), v.Doc.TabSize, func(off, _, _ int, _ string) bool {
		if off >= p.Col {
			return false
		}
		at = off
		return true
	})
	return Pos{p.Line, at}
}

func class(r rune) int {
	switch {
	case unicode.IsSpace(r):
		return 0
	case r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
		return 1
	}
	return 2
}

func span1(s string, f func(rune) bool) int { // length of the prefix satisfying f
	for i, r := range s {
		if !f(r) {
			return i
		}
	}
	return len(s)
}

func spanBack(s string, f func(rune) bool) int { // start of the suffix satisfying f
	for len(s) > 0 {
		r, n := utf8.DecodeLastRuneInString(s)
		if !f(r) {
			break
		}
		s = s[:len(s)-n]
	}
	return len(s)
}

func (v *View) wordRight(p Pos) Pos {
	s := v.line(p.Line)[p.Col:]
	if s == "" {
		return v.next(p)
	}
	r, _ := utf8.DecodeRuneInString(s)
	n := 0
	if c := class(r); c != 0 {
		n = span1(s, func(r rune) bool { return class(r) == c })
	}
	return Pos{p.Line, p.Col + n + span1(s[n:], unicode.IsSpace)}
}

func (v *View) wordLeft(p Pos) Pos {
	if p.Col == 0 {
		return v.prev(p)
	}
	s := v.line(p.Line)[:p.Col]
	s = s[:spanBack(s, unicode.IsSpace)]
	r, _ := utf8.DecodeLastRuneInString(s)
	c := class(r)
	return Pos{p.Line, spanBack(s, func(r rune) bool { return class(r) == c })}
}

// rowsFrom moves n visible lines from line, skipping folded ones.
func (d *Doc) rowsFrom(line, n int) int {
	total := len(d.Buf.Lines)
	if !d.Fold.HasCollapsedFolds() {
		return max(0, min(total-1, line+n))
	}
	count := d.Fold.VisibleLineCount(total)
	return d.Fold.VisibleToBuffer(max(0, min(count-1, d.row(line)+n)))
}

// row is a line's index among visible lines.
func (d *Doc) row(line int) int {
	if !d.Fold.HasCollapsedFolds() {
		return line
	}
	d.Fold.VisibleLineCount(len(d.Buf.Lines))
	for line > 0 && d.Fold.BufferToVisible(line) < 0 {
		line--
	}
	return d.Fold.BufferToVisible(line)
}

func (d *Doc) rowCount() int {
	if !d.Fold.HasCollapsedFolds() {
		return len(d.Buf.Lines)
	}
	return d.Fold.VisibleLineCount(len(d.Buf.Lines))
}

// Move handles the named motion; page is the PgUp/PgDn distance.
func (v *View) Move(m string, extend bool, page int) {
	p, a, b := v.Pos, Pos{}, Pos{}
	a, b = v.Sel()
	switch m {
	case "left", "right":
		if v.HasSel() && !extend {
			p = a
			if m == "right" {
				p = b
			}
		} else if m == "left" {
			p = v.prev(p)
		} else {
			p = v.next(p)
		}
	case "wordleft":
		p = v.wordLeft(p)
	case "wordright":
		p = v.wordRight(p)
	case "home": // toggles between the first non-blank and column 0
		ind := len(leading(v.line(p.Line)))
		if p.Col == ind {
			ind = 0
		}
		p.Col = ind
	case "end":
		p.Col = len(v.line(p.Line))
	case "top":
		p = Pos{}
	case "bottom":
		p = v.Doc.Buf.End()
	case "up", "down", "pgup", "pgdn":
		n := map[string]int{"up": -1, "down": 1, "pgup": -max(1, page), "pgdn": max(1, page)}[m]
		goal := v.Goal
		if goal < 0 {
			goal = v.col(p)
		}
		to := v.Doc.rowsFrom(p.Line, n)
		if to == p.Line && n < 0 {
			p = Pos{}
		} else if to == p.Line {
			p.Col = len(v.line(p.Line))
		} else {
			p = v.posAt(to, goal)
		}
		v.Goto(p, extend)
		v.Goal = goal
		return
	}
	v.Goto(p, extend)
}

func (v *View) SelectWord() {
	s := v.line(v.Pos.Line)
	if v.Pos.Col >= len(s) {
		return
	}
	r, _ := utf8.DecodeRuneInString(s[v.Pos.Col:])
	same := func(x rune) bool { return class(x) == class(r) }
	v.Anchor = Pos{v.Pos.Line, spanBack(s[:v.Pos.Col], same)}
	v.Pos.Col += span1(s[v.Pos.Col:], same)
}

// --- Editing ----------------------------------------------------------------

// Insert replaces the selection.
func (v *View) Insert(text string) {
	a, b := v.Sel()
	v.place(v.Doc.Buf.Replace(a, b, text, v.Pos), false)
}

// Paste inserts text as its own undo step.
func (v *View) Paste(text string) {
	v.Doc.Buf.BreakMerge()
	v.Insert(text)
	v.Doc.Buf.BreakMerge()
}

func leading(s string) string { return s[:len(s)-len(strings.TrimLeft(s, " \t"))] }

func (v *View) outdent(ind string) string {
	switch {
	case strings.HasSuffix(ind, "\t"):
		return ind[:len(ind)-1]
	case len(ind) >= v.Doc.TabSize:
		return ind[:len(ind)-v.Doc.TabSize]
	}
	return ""
}

// Type inserts typed text, applying the language's auto-close, surround and
// indentation rules.
func (v *View) Type(ch string) {
	d := v.Doc
	lang := d.Lang
	if v.HasSel() {
		for _, p := range lang.SurroundingPairs {
			if p.Open == ch && p.Close != "" {
				a, b := v.Sel()
				forward := v.Anchor == a
				d.Buf.Group(func() {
					d.Buf.Replace(b, b, p.Close, v.Pos)
					a = d.Buf.Replace(a, a, p.Open, v.Pos)
				})
				if b.Line == a.Line {
					b.Col += len(p.Open)
				}
				v.Anchor, v.Pos = a, b
				if !forward {
					v.Anchor, v.Pos = b, a
				}
				return
			}
		}
	}
	before, after := v.line(v.Pos.Line)[:v.Pos.Col], v.line(v.Pos.Line)[v.Pos.Col:]
	if i := slices.Index(v.closers, v.Pos); i >= 0 && !v.HasSel() && strings.HasPrefix(after, ch) {
		v.closers = slices.Delete(v.closers, i, i+1)
		v.place(Pos{v.Pos.Line, v.Pos.Col + len(ch)}, false)
		return
	}
	cat := d.hl.category(v.Pos, v.line(v.Pos.Line))
	old := v.line(v.Pos.Line)
	sel := v.HasSel()
	v.Insert(ch)
	if sel {
		return
	}
	if closer := lang.closerFor(before, ch, after, cat); closer != "" {
		at := v.Pos
		d.Buf.Replace(at, at, closer, at)
		v.place(at, false)
		if len(closer) == 1 && closer != " " { // others are never typed by habit
			v.closers = append(v.closers, at)
		}
	} else if ch == ">" && lang.isMarkup() {
		v.closeTag(before, after)
	}
	v.reindent(before, ch, old)
}

const closeBeforeDefault = ";:.,=}])> \n\t"

func (l *Language) closerFor(before, ch, after string, cat textmate.TokenCategory) string {
	if settings.AutoClose != nil && !*settings.AutoClose {
		return ""
	}
	ok := closeBeforeDefault
	if l.AutoCloseBefore != nil {
		ok = *l.AutoCloseBefore
	}
	var best AutoPair
	for _, p := range l.AutoClosingPairs {
		if !strings.HasSuffix(before+ch, p.Open) || len(p.Open) <= len(best.Open) {
			continue
		}
		if cat == textmate.TokenCategoryString && slices.Contains(p.NotIn, "string") ||
			cat == textmate.TokenCategoryComment && slices.Contains(p.NotIn, "comment") {
			continue
		}
		if strings.HasSuffix(p.Open, p.Close) { // quotes: not after a word or another quote
			r, _ := utf8.DecodeLastRuneInString((before + ch)[:len(before+ch)-len(p.Open)])
			if class(r) == 1 && r != utf8.RuneError || string(r) == p.Close {
				continue
			}
		}
		best = p
	}
	// "/*" was already closed when "/**" matches: only add what is missing.
	for _, p := range l.AutoClosingPairs {
		if len(p.Open) < len(best.Open) && strings.Contains(best.Open, p.Open) &&
			strings.HasSuffix(best.Close, p.Close) && strings.HasPrefix(after, p.Close) {
			after = after[len(p.Close):]
			best.Close = strings.TrimSuffix(best.Close, p.Close)
			break
		}
	}
	if after != "" && !strings.Contains(ok, after[:1]) {
		return ""
	}
	return best.Close
}

var openTag = regexp.MustCompile(`<([A-Za-z][\w.:-]*)(?:\s(?:[^<>"'{]|"[^"]*"|'[^']*'|\{[^{}]*\})*)?$`)

var voidTags = strings.Fields("area base br col embed hr img input link meta param source track wbr")

// closeTag adds </name> after the > that finished <name ...>.
func (v *View) closeTag(before, after string) {
	m := openTag.FindStringSubmatchIndex(before)
	if m == nil || strings.HasSuffix(before, "/") {
		return
	}
	name := before[m[2]:m[3]]
	if slices.Contains(voidTags, strings.ToLower(name)) || strings.HasPrefix(after, "</"+name) {
		return
	}
	// The grammar tells tags apart from generics and comparisons.
	isTag := slices.ContainsFunc(v.Doc.hl.scopes(Pos{v.Pos.Line, m[3]}, v.line(v.Pos.Line)), func(s string) bool {
		return strings.HasPrefix(s, "entity.name.tag") || strings.HasPrefix(s, "meta.tag") || strings.HasPrefix(s, "support.class.component")
	})
	if at := v.Pos; isTag {
		v.Doc.Buf.Replace(at, at, "</"+name+">", at)
		v.place(at, false)
	}
}

// reindent adjusts the line when the typed text made it one that belongs
// further out: a closing bracket, "else:", "</div>" and so on.
func (v *View) reindent(before, ch, old string) {
	d := v.Doc
	l := v.Pos.Line
	line := v.line(l)
	ind := leading(line)
	want := ind
	if strings.TrimSpace(before) == "" && strings.ContainsAny(ch, "}])") {
		if open, ok := d.matchBracket(Pos{l, len(ind)}); ok && open.Line < l {
			want = leading(v.line(open.Line))
		}
	} else if dec := d.Lang.IndentationRules.DecreaseIndentPattern; dec.Match(line) && !dec.Match(old) {
		p := l - 1
		for p >= 0 && strings.TrimSpace(v.line(p)) == "" {
			p--
		}
		if p < 0 {
			return
		}
		want = leading(v.line(p))
		if !d.Lang.IndentationRules.IncreaseIndentPattern.Match(v.line(p)) {
			want = v.outdent(want)
		}
		if len(want) > len(ind) {
			return
		}
	}
	if want != ind {
		d.Buf.Replace(Pos{l, 0}, Pos{l, len(ind)}, want, v.Pos)
		v.Anchor = v.Pos
	}
}

// Enter breaks the line and indents the new one, trying the language's
// onEnterRules, then brackets, then indentationRules, as VS Code does.
func (v *View) Enter() {
	d := v.Doc
	a, b := v.Sel()
	before, after := v.line(a.Line)[:a.Col], v.line(b.Line)[b.Col:]
	prev := ""
	if a.Line > 0 {
		prev = v.line(a.Line - 1)
	}
	base, unit := leading(before), d.unit()
	ind, split := base, false
	rules := d.Lang.IndentationRules
	matched := false
	for _, r := range d.Lang.OnEnterRules {
		if !r.BeforeText.Match(before) || r.AfterText != nil && !r.AfterText.Match(after) ||
			r.PreviousLineText != nil && !r.PreviousLineText.Match(prev) {
			continue
		}
		base = base[:max(0, len(base)-r.Action.RemoveText)]
		add := strings.ReplaceAll(r.Action.AppendText, "\t", unit)
		switch r.Action.Indent {
		case "indent":
			ind = base + unit + add
		case "indentOutdent":
			if add == "" {
				add = unit
			}
			ind, split = base+add, true
		case "outdent":
			ind = v.outdent(base) + add
		default:
			ind = base + add
		}
		matched = true
		break
	}
	tail := strings.TrimLeft(after, " \t")
	if !matched {
		open := strings.TrimRight(before, " \t")
		for _, p := range d.Lang.Brackets {
			if strings.HasSuffix(open, p[0]) {
				ind, split, matched = base+unit, strings.HasPrefix(tail, p[1]), true
			}
		}
	}
	if !matched && (rules.IncreaseIndentPattern.Match(before) || rules.IndentNextLinePattern.Match(before)) {
		ind, split = base+unit, tail != "" && rules.DecreaseIndentPattern.Match(tail)
	}
	b.Col += len(after) - len(tail)
	if strings.TrimSpace(before) == "" {
		a.Col = 0 // don't leave trailing whitespace on a blank line
	}
	text := "\n" + ind
	if split {
		if strings.HasPrefix(tail, "*/") {
			base += " "
		}
		text += "\n" + base
	}
	d.Buf.BreakMerge()
	d.Buf.Replace(a, b, text, v.Pos)
	v.place(Pos{a.Line + 1, len(ind)}, false)
}

func (v *View) deleteTo(p Pos) {
	a, b := v.Pos, p
	if v.HasSel() {
		a, b = v.Sel()
	} else if b.Less(a) {
		a, b = b, a
	}
	v.place(v.Doc.Buf.Replace(a, b, "", v.Pos), false)
}

func (v *View) Backspace() {
	d := v.Doc
	before := v.line(v.Pos.Line)[:v.Pos.Col]
	switch {
	case v.HasSel():
		v.deleteTo(v.Pos)
	case slices.Contains(v.closers, v.Pos): // "(|)" loses both
		a, b := v.prev(v.Pos), v.next(v.Pos)
		v.closers = slices.DeleteFunc(v.closers, func(c Pos) bool { return c == v.Pos })
		v.place(d.Buf.Replace(a, b, "", v.Pos), false)
	case before != "" && strings.Trim(before, " ") == "": // one level of spaces
		v.deleteTo(Pos{v.Pos.Line, (len(before) - 1) / d.TabSize * d.TabSize})
	default:
		v.deleteTo(v.prev(v.Pos))
	}
}

// selLines is the range of lines touched by the selection.
func (v *View) selLines() (int, int) {
	a, b := v.Sel()
	if b.Line > a.Line && b.Col == 0 {
		b.Line--
	}
	return a.Line, b.Line
}

func (v *View) eachLine(f func(l int, s string)) {
	first, last := v.selLines()
	start := v.HasSel()
	a, _ := v.Sel()
	v.Doc.Buf.Group(func() {
		for l := first; l <= last; l++ {
			f(l, v.line(l))
		}
	})
	if start && a.Col == 0 { // keep whole-line selections whole
		if v.Anchor.Less(v.Pos) {
			v.Anchor.Col = 0
		} else {
			v.Pos.Col = 0
		}
	}
	v.Goal, v.Follow = -1, true
}

func (v *View) insertAt(p Pos, s string) { v.Doc.Buf.Replace(p, p, s, v.Pos) }

func (v *View) Indent() {
	if a, b := v.Sel(); a.Line != b.Line {
		v.eachLine(func(l int, s string) {
			if s != "" {
				v.insertAt(Pos{l, 0}, v.Doc.unit())
			}
		})
	} else if v.Doc.Tabs {
		v.Insert("\t")
	} else {
		v.Insert(strings.Repeat(" ", v.Doc.TabSize-v.col(a)%v.Doc.TabSize))
	}
}

func (v *View) Dedent() {
	v.eachLine(func(l int, s string) {
		n := 0
		if strings.HasPrefix(s, "\t") {
			n = 1
		} else {
			for n < len(s) && n < v.Doc.TabSize && s[n] == ' ' {
				n++
			}
		}
		v.Doc.Buf.Replace(Pos{l, 0}, Pos{l, n}, "", v.Pos)
	})
}

func (v *View) ToggleComment() {
	c := v.Doc.Lang.Comments
	mark := string(c.LineComment)
	if mark == "" {
		if c.BlockComment[0] != "" {
			v.toggleBlockComment(c.BlockComment[0], c.BlockComment[1])
		}
		return
	}
	first, last := v.selLines()
	col, all := -1, true
	for l := first; l <= last; l++ {
		s := v.line(l)
		if ind := len(leading(s)); ind < len(s) {
			if col < 0 || ind < col {
				col = ind
			}
			all = all && strings.HasPrefix(s[ind:], mark)
		}
	}
	if col < 0 {
		return
	}
	v.eachLine(func(l int, s string) {
		ind := len(leading(s))
		switch {
		case ind == len(s):
		case all:
			n := ind + len(mark)
			if strings.HasPrefix(s[n:], " ") {
				n++
			}
			v.Doc.Buf.Replace(Pos{l, ind}, Pos{l, n}, "", v.Pos)
		default:
			v.insertAt(Pos{l, col}, mark+" ")
		}
	})
}

// toggleBlockComment wraps the selection, or the line's text.
func (v *View) toggleBlockComment(open, close string) {
	buf := v.Doc.Buf
	a, b := v.Sel()
	if a == b {
		s := v.line(a.Line)
		a.Col, b.Col = len(leading(s)), len(strings.TrimRight(s, " \t"))
		if b.Col <= a.Col {
			return
		}
	}
	text := buf.Text(a, b)
	if body, ok := strings.CutPrefix(text, open); ok && strings.HasSuffix(body, close) {
		body = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(body, close), " "), " ")
		text = body
	} else {
		text = open + " " + text + " " + close
	}
	buf.Group(func() { b = buf.Replace(a, b, text, v.Pos) })
	if v.HasSel() {
		v.Anchor, v.Pos = a, b
	} else {
		v.place(b, false)
	}
}

func (v *View) Undo(redo bool) {
	f := v.Doc.Buf.Undo
	if redo {
		f = v.Doc.Buf.Redo
	}
	if p, ok := f(); ok {
		v.closers = nil
		v.place(p, false)
	}
}

// matchBracket finds the partner of the bracket at p, ignoring brackets in
// strings and comments where the highlighter knows them.
func (d *Doc) matchBracket(p Pos) (Pos, bool) {
	const open, shut = "([{", ")]}"
	if p.Col >= len(d.Buf.Lines[p.Line]) {
		return p, false
	}
	c := d.Buf.Lines[p.Line][p.Col]
	step, i := 1, strings.IndexByte(open, c)
	if i < 0 {
		step, i = -1, strings.IndexByte(shut, c)
	}
	if i < 0 {
		return p, false
	}
	pair := string([]byte{open[i], shut[i]})
	depth := 0
	for l, n := p.Line, 0; l >= 0 && l < len(d.Buf.Lines) && n < 2000; l, n = l+step, n+1 {
		s := d.Buf.Lines[l]
		if len(s) > 10000 {
			return p, false
		}
		at := 0
		if step < 0 {
			at = len(s) - 1
		}
		if l == p.Line {
			at = p.Col
		}
		for ; at >= 0 && at < len(s); at += step {
			if s[at] != pair[0] && s[at] != pair[1] {
				continue
			}
			if cat := d.hl.category(Pos{l, at + 1}, s); cat == textmate.TokenCategoryString || cat == textmate.TokenCategoryComment {
				continue
			}
			if s[at] == c {
				depth++
			} else if depth--; depth == 0 {
				return Pos{l, at}, true
			}
		}
	}
	return p, false
}

// --- Search -----------------------------------------------------------------

// query is a search text; lowercase queries ignore case.
type query struct {
	text string
	fold bool
}

func newQuery(s string) query { return query{s, s == strings.ToLower(s)} }

func lowerASCII(s string) string { // keeps byte offsets, unlike strings.ToLower
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}, s)
}

// in returns the start of each match in a line.
func (q query) in(s string) (at []int) {
	if q.text == "" {
		return nil
	}
	if q.fold && utf8.ValidString(s) {
		s = lowerASCII(s)
	}
	for off := 0; ; {
		i := strings.Index(s[off:], q.text)
		if i < 0 {
			return at
		}
		at = append(at, off+i)
		off += i + len(q.text)
	}
}

// Find selects the next match at or after from (or before it), wrapping.
func (v *View) Find(q query, from Pos, back bool) bool {
	n := len(v.Doc.Buf.Lines)
	for i := 0; i <= n; i++ {
		l, step := (from.Line+i)%n, 1
		if back {
			l, step = (from.Line-i+n)%n, -1
		}
		hits := q.in(v.line(l))
		if step < 0 {
			slices.Reverse(hits)
		}
		for _, c := range hits {
			if i == 0 && (step > 0 && c < from.Col || step < 0 && c >= from.Col) {
				continue
			}
			v.Goto(Pos{l, c}, false)
			v.Goto(Pos{l, c + len(q.text)}, true)
			return true
		}
	}
	return false
}
