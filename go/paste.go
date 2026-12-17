package main

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Languages where indentation is prose or follows rules of its own.
var rawPaste = strings.Fields("plaintext markdown restructuredtext makefile diff git-commit git-rebase dotenv ignore")

// Control lines whose body may follow without a bracket.
var bodyFollows = regexp.MustCompile(`^\s*(\} *)?(if|for|while|else|do|switch)\b.*[^;{},]$|^\s*else$`)

// pasteText inserts text and then moves it to the indentation of its new
// place. That is a step of its own for undo, so the raw paste is one Ctrl+Z
// away.
func (a *App) pasteText(v *View, text string) {
	d := v.Doc
	from, to := v.Sel()
	before, after := v.line(from.Line)[:from.Col], v.line(to.Line)[to.Col:]
	blank := strings.TrimSpace(before) == ""
	empty := strings.TrimSpace(strings.Join(d.Buf.Lines[:min(len(d.Buf.Lines), 50)], "")) == "" && len(d.Buf.Lines) < 50
	d.hl.prepare(from.Line+1, 5*time.Millisecond)
	inText := d.hl.category(from, v.line(from.Line)) == categoryString && (blank || after != "")
	adjust := (settings.ReindentOnPaste == nil || *settings.ReindentOnPaste) && !inText &&
		!slices.Contains(rawPaste, d.Lang.ID) && (strings.Contains(text, "\n") || before == "")

	// Whole lines pasted inside a line's indentation go above that line.
	lines := from == to && blank && strings.TrimSpace(after) != "" && strings.HasSuffix(text, "\n") && adjust
	back := from
	if lines {
		v.Goto(Pos{from.Line, 0}, false)
		from.Col, before = 0, ""
	}
	v.Paste(text)
	if empty {
		d.detectIndent()
		return // a new file takes the style of what is pasted
	}
	last := v.Pos.Line
	if strings.HasSuffix(text, "\n") {
		last--
	}
	if lines {
		v.place(Pos{v.Pos.Line, back.Col}, false)
	}
	if last < from.Line {
		return
	}
	step := d.Buf.done
	if adjust {
		v.reindentLines(from.Line, last, before)
	}
	if settings.FormatOnPaste && !inText {
		a.formatLines(d, from.Line, last, step)
	}
}

func (d *Doc) width(line string) (w int) { // of the indentation, in columns
	for _, c := range []byte(leading(line)) {
		if c == '\t' {
			w += d.TabSize - w%d.TabSize
		} else {
			w++
		}
	}
	return w
}

func (d *Doc) indentOf(width int) string {
	if d.Tabs {
		return strings.Repeat("\t", width/d.TabSize) + strings.Repeat(" ", width%d.TabSize)
	}
	return strings.Repeat(" ", width)
}

// opens reports whether the line after s belongs one level further in.
func (d *Doc) opens(s string) bool {
	s = strings.TrimRight(s, " \t")
	for _, p := range d.Lang.Brackets {
		if strings.HasSuffix(s, p[0]) {
			return true
		}
	}
	for _, r := range d.Lang.OnEnterRules {
		if r.AfterText == nil && r.PreviousLineText == nil && r.BeforeText.Match(s) {
			return r.Action.Indent == "indent"
		}
	}
	r := d.Lang.IndentationRules
	return r.IncreaseIndentPattern.Match(s) || r.IndentNextLinePattern.Match(s)
}

func (d *Doc) closes(s string) bool {
	s = strings.TrimSpace(s)
	for _, p := range d.Lang.Brackets {
		if strings.HasPrefix(s, p[1]) {
			return true
		}
	}
	return d.Lang.IndentationRules.DecreaseIndentPattern.Match(s)
}

// reindentLines fits the pasted lines first..last to their surroundings as one
// block. before is what precedes the paste on its first line.
func (v *View) reindentLines(first, last int, before string) {
	d := v.Doc
	level := d.TabSize
	offSide := d.Lang.Folding.OffSide
	blank := func(l int) bool { return strings.TrimSpace(v.line(l)) == "" }
	for first < last && blank(first) && strings.TrimSpace(before) == "" {
		first++
		before = ""
	}

	target := d.width(before) // where the first line should start
	if before == "" && !offSide {
		// In bracket languages the code above says what belongs here. With
		// significant indentation only the cursor can.
		prev := first - 1
		for prev >= 0 && blank(prev) {
			prev--
		}
		if prev >= 0 {
			target = d.width(v.line(prev))
			if d.opens(v.line(prev)) {
				target += level
			}
			if d.closes(v.line(first)) {
				target -= level
			}
		}
	}
	target = max(0, target)

	second, least := -1, 0 // first non-blank line after the first, smallest indentation
	tabs := false
	steps := map[int]int{}
	prevW := -1
	for l := first; l <= last; l++ {
		if blank(l) {
			continue
		}
		s := v.line(l)
		if l == first {
			s = s[len(before):]
		}
		tabs = tabs || strings.HasPrefix(s, "\t")
		w := d.width(s)
		if l > first {
			if second < 0 {
				second, least = l, w
			}
			least = min(least, w)
		}
		if prevW >= 0 && w > prevW {
			steps[w-prevW]++
		}
		prevW = w
	}
	// Code indented by 2 goes into a file indented by 4, and so on.
	unit := level
	if !tabs {
		for _, n := range []int{8, 4, 2} {
			if steps[n] > steps[unit] {
				unit = n
			}
		}
	}

	head := strings.TrimSpace(before) == "" // is the first line ours to move?
	firstW := d.width(v.line(first)[len(before):])
	ref, rest := firstW, target
	if !head || firstW == 0 && least > 0 {
		// The copy began in the middle of a line, so its first line says
		// nothing about the others. Go by what should follow it.
		if !head {
			target = d.width(v.line(first))
		}
		rest = target
		if second >= 0 {
			ref = d.width(v.line(second))
			s := v.line(first)
			if (d.opens(s) || !offSide && bodyFollows.MatchString(s)) && !d.closes(v.line(second)) {
				rest += level
			}
		}
	}

	d.hl.prepare(last+1, 25*time.Millisecond)
	fixed := map[int]bool{} // lines inside a multi-line string keep their spaces
	for l := first + 1; l <= last && !offSide; l++ {
		s, up := v.line(l), v.line(l-1)
		if s == "" {
			continue
		}
		if leading(s) != "" {
			fixed[l] = d.hl.category(Pos{l, 1}, s) == categoryString
		} else if s[0] != '"' && s[0] != '\'' && s[0] != '`' && up != "" {
			fixed[l] = d.hl.category(Pos{l, len(firstRune(s))}, s) == categoryString && d.hl.category(Pos{l - 1, len(up)}, up) == categoryString
		}
	}

	d.Buf.Group(func() {
		for l := first; l <= last; l++ {
			s := v.line(l)
			old := len(leading(s))
			want := ""
			switch {
			case l == first && !head || fixed[l]:
				continue
			case old == len(s): // blank
				if l == last && v.Pos.Line == l {
					continue // the cursor is resting here
				}
			case l == first:
				want = d.indentOf(target)
			default:
				off := d.width(s) - ref
				levels, odd := off/unit, off%unit
				if odd < 0 {
					levels, odd = levels-1, odd+unit
				}
				want = d.indentOf(max(0, rest+levels*level+odd))
			}
			if want != s[:old] {
				d.Buf.Replace(Pos{l, 0}, Pos{l, old}, want, v.Pos)
			}
		}
	})
	if !v.HasSel() {
		v.place(v.Pos, false)
	}
}

func firstRune(s string) string {
	for _, r := range s {
		return string(r)
	}
	return ""
}

// joinUndo makes every change after the first `done` ones a single undo step.
func (b *Buffer) joinUndo(done int) {
	for i := done + 1; i < b.done; i++ {
		b.changes[i].group = b.changes[done].group
	}
}

// formatLines lets a language server format some lines. step is where undo
// should return to.
func (a *App) formatLines(d *Doc, first, last, step int) {
	for _, c := range d.clients {
		if !c.ready || !bool(c.caps.DocumentRangeFormattingProvider) {
			continue
		}
		version, lines := d.Buf.Version, d.Buf.Lines
		a.ask(c, d, Pos{first, 0}, "textDocument/rangeFormatting", map[string]any{
			"range":   lspRange{lspPos{first, 0}, lspPos{last, utf16Len(lines[last])}},
			"options": map[string]any{"tabSize": d.TabSize, "insertSpaces": !d.Tabs},
		}, func(res json.RawMessage, err error) {
			var edits []textEdit
			if err != nil || json.Unmarshal(res, &edits) != nil || d.Buf.Version != version {
				return
			}
			for _, e := range edits {
				if e.Range.Start.Line < first || e.Range.End.Line > last+1 || e.Range.End.Line == last+1 && e.Range.End.Character > 0 {
					return // it wants to change more than what was pasted
				}
			}
			if d.applyEdits(edits) == nil {
				d.Buf.joinUndo(step)
			}
		})
		return
	}
}
