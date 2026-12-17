package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/clipperhouse/displaywidth"
	"github.com/gdamore/tcell/v3"
)

// Each pane has 3 rows of tab strip, content and a bottom border. The last
// screen row is the status bar.

const maxTabName = 24

func (a *App) w() int { w, _ := a.c.scr.Size(); return w }
func (a *App) h() int { _, h := a.c.scr.Size(); return h }

// edge is the sidebar's right border, also the panes' left one; 0 = hidden.
func (a *App) edge() int {
	most := a.w() - 24
	if !a.sidebar || most < 12 {
		return 0
	}
	return min(a.sidebarW, most)
}

func (a *App) treeRows() int { return max(1, a.h()-5) }
func (a *App) relayout()     { a.panes.layout(a.edge(), 0, a.w()-1, a.h()-2) }

func (v *View) gutter() int { // digits, fold arrow, space
	n := 3
	for l := len(v.Doc.Buf.Lines); l >= 1000; l /= 10 {
		n++
	}
	return n + 2
}

func (p *Pane) textX(v *View) int { return p.x0 + 1 + v.gutter() }
func (p *Pane) textW(v *View) int { return max(1, p.x1-p.textX(v)) }

// --- Tabs -------------------------------------------------------------------

func tabWidth(v *View) int { // borders + " name x "
	return min(displaywidth.String(v.Name()), maxTabName) + 6
}

// tabX is the start column of tab i, or -1 when scrolled out of the strip.
func (p *Pane) tabX(i int) int {
	if i < p.first || i >= len(p.tabs) {
		return -1
	}
	x := p.x0 + 1
	for _, v := range p.tabs[p.first:i] {
		x += tabWidth(v)
	}
	if x+tabWidth(p.tabs[i]) <= p.x1 || i == p.first {
		return x
	}
	return -1
}

func (p *Pane) tabEnd(i int) int { return min(p.tabX(i)+tabWidth(p.tabs[i])-1, p.x1-1) }

// plusX is the column of the "+" after a terminal pane's last tab, or -1.
func (p *Pane) plusX() int {
	v := p.view()
	if v == nil || v.Term == nil || p.tabX(len(p.tabs)-1) < 0 {
		return -1
	}
	if x := p.tabEnd(len(p.tabs)-1) + 2; x < p.x1-1 {
		return x
	}
	return -1
}

func (a *App) paneLines(p *Pane) {
	c := a.c
	strip, side := p.y0+2, p.y0
	if side == 0 {
		side = strip // top-row panes leave the strip open
	}
	c.vline(p.x0, side, p.y1)
	c.vline(p.x1, side, p.y1)
	c.hline(p.x0, p.x1, p.y1)
	if len(p.tabs) == 0 {
		c.hline(p.x0, p.x1, strip)
		return
	}
	p.first = min(p.first, p.active)
	for p.tabX(p.active) < 0 {
		p.first++
	}
	x0, x1 := p.tabX(p.active), p.tabEnd(p.active) // the active tab opens into its pane
	c.hline(p.x0, x0, strip)
	c.hline(x1, p.x1, strip)
	c.hline(x0, x1, p.y0)
	c.vline(x0, p.y0, strip)
	c.vline(x1, p.y0, strip)
}

func (a *App) paneTabs(p *Pane) {
	c, t, y := a.c, a.c.theme, p.y0+1
	dim := c.style(t.Dim, t.BG)
	for i := p.first; i < len(p.tabs); i++ {
		v, x := p.tabs[i], p.tabX(i)
		if x < 0 {
			c.put(p.x1-1, y, "»", dim)
			break
		}
		st := dim
		if i == p.active {
			st = c.style(t.FG, t.BG)
			if p == a.focus && !a.treeFocus {
				st = c.style(t.Accent, t.BG).Bold(true)
			}
		}
		c.text(x+2, y, min(p.tabEnd(i)-x-4, maxTabName), v.Name(), st)
		if v.Doc != nil && v.Doc.Buf.Dirty() {
			c.put(p.tabEnd(i)-2, y, "●", c.style(t.Warn, t.BG))
		} else {
			c.put(p.tabEnd(i)-2, y, "✕", dim)
		}
	}
	if p.first > 0 {
		c.put(p.x0, y, "«", dim)
	}
	if x := p.plusX(); x >= 0 {
		c.put(x, y, "+", dim)
	}
}

// --- Sidebar ----------------------------------------------------------------

func (a *App) treeShowSel() {
	a.treeTop = min(a.treeTop, a.treeSel)
	a.treeTop = max(a.treeTop, a.treeSel-a.treeRows()+1)
}

func (a *App) drawTree() {
	e, h := a.edge(), a.treeRows()
	if e == 0 {
		return
	}
	c, t := a.c, a.c.theme
	st := c.style(t.FG, t.BG)
	if a.treeFocus {
		st = c.style(t.Accent, t.BG).Bold(true)
	}
	c.text(2, 1, e-3, "Explorer", st)
	nodes := a.tree.Nodes
	a.treeSel = min(a.treeSel, len(nodes)-1)
	a.treeTop = max(0, min(a.treeTop, len(nodes)-h))
	drop := a.treeDrop(a.mx, a.my)
	open := ""
	if v := a.cur(); v != nil {
		open = v.Doc.Path
	}
	for y := 0; y < h && a.treeTop+y < len(nodes); y++ {
		i := a.treeTop + y
		n := nodes[i]
		fg, bg := t.FG, t.BG
		if n.IsDir {
			fg = t.Dir
		}
		if open != "" && n.Path == open {
			fg, bg = t.Accent, t.Line
		}
		if a.marks[n.Path] && i > 0 {
			bg = t.Sel
		} else if i == a.treeSel && a.treeFocus {
			bg = t.Sel
			if len(a.marks) > 0 { // the cursor, but not selected
				bg = t.Line
			}
		}
		if drop != "" && (n.Path == drop || strings.HasPrefix(n.Path, drop+"/")) {
			bg = t.Drop
		}
		c.fill(1, 3+y, e-1, 1, bg)
		x := min(1+n.Depth*2, e-6)
		if n.IsDir {
			arrow := "›"
			if n.Open {
				arrow = "⌄"
			}
			c.put(x, 3+y, arrow, c.style(t.Dim, bg))
		}
		c.text(x+2, 3+y, e-x-2, n.Name, c.style(fg, bg))
	}
}

// --- Editor -----------------------------------------------------------------

func (p *Pane) scrollToCursor(v *View) {
	d := v.Doc
	d.Fold.Resolve()
	if d.Fold.IsLineHidden(v.Pos.Line) { // folding around the cursor moves it
		if f := d.Fold.ContainingFold(v.Pos.Line); f != nil {
			for d.Fold.IsLineHidden(f.StartLine) && d.Fold.ContainingFold(f.StartLine) != nil {
				f = d.Fold.ContainingFold(f.StartLine)
			}
			v.Pos = Pos{f.StartLine, len(v.line(f.StartLine))}
			v.Anchor = v.Pos
		}
	}
	total, h := d.rowCount(), p.rows()
	v.Top = max(0, min(v.Top, len(d.Buf.Lines)-1))
	if !v.Follow && !d.Fold.IsLineHidden(v.Top) {
		return
	}
	top, line := d.row(v.Top), d.row(v.Pos.Line)
	if v.Follow {
		m := 0 // context lines kept around the cursor
		if h > 8 {
			m = 3
		}
		top = min(top, max(0, line-m))
		top = max(top, line+m+1-h)
		col, w := v.col(v.Pos), p.textW(v)
		if col < v.Left {
			v.Left, v.slideX.left = max(0, col-8), 0
		}
		if col >= v.Left+w {
			v.Left, v.slideX.left = col-w+1, 0
			if w > 16 {
				v.Left += 8
			}
		}
		v.Follow = false
	}
	to, from := min(top, total-1), d.row(v.Top)
	v.slideY.left = 0
	if dist := abs(to - from); settings.SmoothScroll && v.drawn && dist > 2 && dist <= 2*h && !d.Fold.IsLineHidden(v.Top) {
		v.slideY.add(to - from)
		return
	}
	v.Top = d.rowsFrom(0, to)
}

// matchedBrackets finds the pair at the cursor, caching the last answer.
func (a *App) matchedBrackets(v *View) bool {
	key := bracketKey{doc: v.Doc, version: v.Doc.Buf.Version, pos: v.Pos, ready: v.Doc.hl.ready(v.Pos.Line)}
	if k := a.bracketKey; k.doc == key.doc && k.version == key.version && k.pos == key.pos && k.ready == key.ready {
		return k.found
	}
	for _, col := range []int{v.Pos.Col, v.Pos.Col - 1} {
		if col < 0 {
			continue
		}
		p := Pos{v.Pos.Line, col}
		if q, ok := v.Doc.matchBracket(p); ok {
			a.brackets, key.found = [2]Pos{p, q}, true
			break
		}
	}
	a.bracketKey = key
	return key.found
}

func (a *App) drawEditor(p *Pane, v *View) {
	p.scrollToCursor(v)
	v.drawn = true
	if v.slideY.left != 0 {
		a.stale = true
	}
	c, t, d := a.c, a.c.theme, v.Doc
	h, tx, tw, gw := p.rows(), p.textX(v), p.textW(v), v.gutter()
	focused := p == a.focus
	top := d.row(v.Top)
	last := d.rowsFrom(0, min(top+h, d.rowCount())-1)
	if !d.hl.prepare(last+1, 12*time.Millisecond) {
		a.stale = true // colors arrive over the next frames
	}
	from, to := v.Sel()
	sel := from != to
	var q query
	if a.mode == modeFind && focused {
		q = newQuery(a.input)
	}
	var diags []Diag
	for _, g := range d.allDiags() {
		if g.To.Line >= v.Top && g.From.Line <= last {
			diags = append(diags, g)
		}
	}
	paired := focused && !sel && a.matchedBrackets(v)

	line := v.Top
	for y := p.y0 + 3; y < p.y0+3+h; y++ {
		if line >= len(d.Buf.Lines) || y > p.y0+3 && line <= v.Top {
			break
		}
		s := d.Buf.Lines[line]
		onCursor := line == v.Pos.Line
		bg := t.BG
		if onCursor && !sel && focused {
			bg = t.Line
		}
		c.fill(p.x0+1, y, p.cols(), 1, bg)
		num := fmt.Sprint(line + 1)
		st := c.style(t.Dim, bg)
		if onCursor {
			st = c.style(t.FG, bg)
		}
		onLine := diags[:0:0]
		worst := 5
		for _, g := range diags {
			if g.From.Line <= line && line <= g.To.Line {
				onLine = append(onLine, g)
				if g.From.Line == line {
					worst = min(worst, g.Severity)
				}
			}
		}
		if worst < 4 {
			st = st.Foreground(t.diagColor(worst))
		}
		c.text(p.x0+1+gw-2-len(num), y, len(num), num, st)
		collapsed := d.Fold.IsCollapsed(line)
		if collapsed {
			c.put(p.x0+1+gw-2, y, "▸", c.style(t.Accent, bg))
		} else if d.Fold.FoldAt(line) != nil {
			c.put(p.x0+1+gw-2, y, "▾", c.style(t.Border, bg))
		}

		spans, hits := d.hl.spans(line, s, t), q.in(s)
		endCol := 0
		eachCell(s, d.TabSize, func(off, col, w int, ch string) bool {
			endCol = col + w
			if col >= v.Left+tw {
				return false
			}
			for len(spans) > 0 && off >= spans[0].end {
				spans = spans[1:]
			}
			for len(hits) > 0 && off >= hits[0]+len(q.text) {
				hits = hits[1:]
			}
			if col+w <= v.Left {
				return true
			}
			at := Pos{line, off}
			st := tcell.StyleDefault.Foreground(t.FG)
			if len(spans) > 0 {
				if f := spans[0].style.fg; f != tcell.ColorDefault {
					st = st.Foreground(f)
				}
				st = st.Bold(spans[0].style.bold).Italic(spans[0].style.italic)
			}
			cbg := bg
			switch {
			case sel && !at.Less(from) && at.Less(to):
				cbg = t.Sel
			case len(hits) > 0 && off >= hits[0]:
				cbg = t.Match
			case paired && (at == a.brackets[0] || at == a.brackets[1]):
				cbg = t.Sel
			}
			st = st.Background(cbg)
			for _, g := range onLine {
				if !at.Less(g.From) && at.Less(g.To) && g.Severity < 4 {
					st = st.Underline(tcell.UnderlineStyleCurly, t.diagColor(g.Severity))
					break
				}
			}
			x := tx + col - v.Left
			switch {
			case ch == "\t" || x < tx || x+w > tx+tw:
				for i := max(x, tx); i < min(x+w, tx+tw); i++ {
					c.put(i, y, " ", st)
				}
			case ch[0] < ' ' || ch[0] == 0x7f || displaywidth.String(ch) < 1:
				c.put(x, y, "·", st.Foreground(t.Warn))
			default:
				c.put(x, y, ch, st)
			}
			return true
		})
		x := tx + endCol - v.Left
		eol := Pos{line, len(s)}
		if sel && !eol.Less(from) && eol.Less(to) && x >= tx && x < tx+tw {
			c.put(x, y, " ", c.style(t.FG, t.Sel)) // the selection includes the line break
		}
		if collapsed && x >= tx {
			c.text(x+1, y, tx+tw-x-1, "⋯", c.style(t.Accent, bg))
		}
		if cx := v.col(v.Pos) - v.Left; onCursor && focused && !a.treeFocus && a.mode == modeNone && cx >= 0 && cx < tw {
			c.scr.ShowCursor(tx+cx, y)
			a.curX, a.curY = tx+cx, y
		}
		next := d.rowsFrom(line, 1)
		if next == line {
			break
		}
		line = next
	}
}

// --- Prompts and overlays ---------------------------------------------------

var help = []string{
	"Ctrl+P  open file      Ctrl+S  save           Ctrl+W  close tab",
	"Ctrl+N  new file       Ctrl+Q  quit           Ctrl+B  toggle sidebar",
	"Ctrl+F  find           F3      find next      Ctrl+G  go to line",
	"Alt+S   search the project (or Ctrl+F twice)  F4      next result",
	"        then Tab to replace; Shift+wheel scrolls sideways",
	"Ctrl+Z  undo           Ctrl+Y  redo           Ctrl+/  toggle comment",
	"Ctrl+X  cut            Ctrl+C  copy           Ctrl+V  paste",
	"Ctrl+A  select all     Tab     indent         S-Tab   dedent",
	"Alt+F   format file    F9      fold           S-F9    fold / unfold all",
	"Ctrl+Space  suggestions: Tab or Enter accepts  Ctrl+K  describe",
	"F12     definition     S-F12   references     Alt+,   jump back",
	"F8      next problem   Alt+A   quick fixes    Alt+R   rename",
	"Alt+L   languages: change one or add your own",
	"Ctrl+E  focus files    Ctrl+PgUp/PgDn  switch tab",
	"Shift+arrows  select   Ctrl+arrows  by word   F1  this help",
	"",
	"Ctrl+T  show / hide the terminals             F2  new terminal",
	"Ctrl+\\  split right    Ctrl+]  split down     Ctrl+O  next pane",
	"Alt+arrows  move between panes",
	"In the sidebar: right click or M for a menu, N new file, F new folder,",
	"E rename, D or Delete to the trash. Ctrl+click or Shift+arrows select more;",
	"drag onto a folder to move.",
	"Drag tabs or files onto a pane or its edges; drag borders to resize.",
	"In terminals only Ctrl+T, Ctrl+Q, F2, Alt+arrows, Ctrl+PgUp/PgDn and",
	"Shift+PgUp/PgDn (history) are ced's; close one with exit or its x.",
}

func (a *App) drawQuickOpen() {
	c, t := a.c, a.c.theme
	w, n := min(a.w()-4, 76), min(a.h()-9, 14)
	if w < 10 || n < 1 {
		return
	}
	x, y := (a.w()-w)/2, 2
	c.box(x, y, w, n+4)
	dim := c.style(t.Dim, t.Panel)
	c.scr.ShowCursor(c.text(x+2, y+1, w-5, a.input, c.style(t.FG, t.Panel)), y+1)
	if a.input == "" {
		c.text(x+2, y+1, w-5, map[bool]string{true: "Type to find a file", false: "Type to narrow the list"}[a.mode == modeOpen], dim)
	}
	for i := 1; i < w-1; i++ {
		c.put(x+i, y+2, "─", c.style(t.Border, t.Panel))
	}
	top := max(0, a.hitSel-n+1)
	for i := 0; i < n && top+i < len(a.hits); i++ {
		bg := t.Panel
		if top+i == a.hitSel {
			bg = t.Sel
		}
		c.fill(x+1, y+3+i, w-2, 1, bg)
		c.text(x+2, y+3+i, w-4, a.hits[top+i], c.style(t.FG, bg))
	}
	if len(a.hits) == 0 {
		c.text(x+2, y+3, w-4, "No matches", dim)
	}
}

func (a *App) drawStatus() {
	c, t, y, v := a.c, a.c.theme, a.h()-1, a.cur()
	label := ""
	switch a.mode {
	case modeFind:
		label = "Find:"
	case modeGoto:
		label = "Go to line:"
	case modeRename:
		label = "Rename to:"
	case modePick:
		label = "Choose:"
	case modeNewLanguage:
		label = "Name of the new language:"
	case modeNewFile:
		label = fmt.Sprintf("New file in %s:", filepath.Base(a.targetDir()))
	case modeNewFolder:
		label = fmt.Sprintf("New folder in %s:", filepath.Base(a.targetDir()))
	case modeRenameFile:
		label = fmt.Sprintf("Rename %s to:", filepath.Base(a.target))
	case modeDelete:
		label = fmt.Sprintf("Move %s to the trash?%s  [y]es  [Esc] cancel", a.describe(a.targets), a.unsavedNote())
	case modeDeleteForever:
		label = fmt.Sprintf("No trash for %s (%v).  [d]elete permanently  [Esc] cancel", a.describe(a.targets), a.trashErr)
	case modeSaveAs:
		label = "Save as:"
	case modeClose:
		label = fmt.Sprintf("Save changes to %s?  [s]ave  [d]iscard  [Esc] cancel", v.Name())
	case modeQuit:
		label = "There are unsaved changes.  [s]ave all  [d]iscard all  [Esc] cancel"
	case modeOverwrite:
		label = fmt.Sprintf("%s changed on disk.  [o]verwrite  [r]eload  [Esc] cancel", v.Name())
		if a.pendingPath != "" {
			label = fmt.Sprintf("%s already exists.  [o]verwrite  [Esc] cancel", a.rel(a.pendingPath))
		}
	case modeKill:
		label = fmt.Sprintf("%s is still running.  [k]ill  [Esc] cancel", a.focus.view().Name())
	case modeQuitBusy:
		label = "Programs are still running in terminals.  [q]uit anyway  [Esc] cancel"
	}
	if label != "" {
		c.fill(0, y, a.w(), 1, t.Panel)
		x := c.text(1, y, a.w()-2, label, c.style(t.Warn, t.Panel))
		if !a.mode.isText() {
			return
		}
		x = c.text(x+1, y, a.w()-x-24, a.input, c.style(t.FG, t.Panel))
		c.scr.ShowCursor(x, y)
		if a.mode == modeFind && a.input != "" && v != nil {
			c.text(x+2, y, 22, v.countMatches(newQuery(a.input)), c.style(t.Dim, t.Panel))
		}
		return
	}
	right := a.w() - 1
	dim := c.style(t.Dim, t.BG)
	left := "F1 help"
	if v != nil {
		d, s := v.Doc, ""
		if from, to := v.Sel(); from != to {
			s = fmt.Sprintf("%d selected   ", len([]rune(d.Buf.Text(from, to))))
		}
		indent, eol := "Tabs", "LF"
		if !d.Tabs {
			indent = fmt.Sprintf("Spaces: %d", d.TabSize)
		}
		if d.CRLF {
			eol = "CRLF"
		}
		s += fmt.Sprintf("Ln %d, Col %d   %s   %s   %s", v.Pos.Line+1, v.col(v.Pos)+1, indent, eol, d.Lang.Name+d.serverNames())
		if n, w := d.problemCounts(); n+w > 0 {
			s = fmt.Sprintf("✕ %d  ! %d   ", n, w) + s
		}
		right -= displaywidth.String(s)
		if right > 0 {
			c.text(right, y, a.w()-right, s, dim)
		}
		if d.Path != "" {
			left = tilde(a.rel(d.Path))
		}
	} else if a.curTerm() != nil {
		left = "Ctrl+T hide   Alt+arrows move"
	}
	if v != nil {
		for _, g := range v.Doc.allDiags() {
			if g.From.Line <= v.Pos.Line && v.Pos.Line <= g.To.Line && g.Severity < 4 {
				left, dim = firstLine(g.Message), c.style(t.diagColor(g.Severity), t.BG)
				if !v.Pos.Less(g.From) && v.Pos.Less(g.To) {
					break // the one under the cursor wins
				}
			}
		}
	}
	if a.msg != "" {
		left, dim = a.msg, c.style(t.Warn, t.BG)
	}
	if right > 4 {
		c.text(1, y, right-3, left, dim)
	}
}

func (v *View) countMatches(q query) string {
	total, at := 0, 0
	from, _ := v.Sel()
	for l, s := range v.Doc.Buf.Lines {
		for _, c := range q.in(s) {
			total++
			if !from.Less(Pos{l, c}) {
				at = total
			}
		}
	}
	if total == 0 {
		return "No matches"
	}
	return fmt.Sprintf("%d of %d", at, total)
}

// --- Drag and drop ----------------------------------------------------------

type zone int

const (
	zoneNone zone = iota
	zoneTab
	zoneCenter
	zoneSplit
)

// Drop is where a dragged tab or file would land.
type Drop struct {
	zone  zone
	p     *Pane
	index int
	side  Side
}

func (a *App) dropAt(x, y int) (r Drop) {
	if y >= a.h()-1 || x < a.edge() {
		return
	}
	p := a.panes.at(x, y)
	if p == nil {
		return
	}
	r.p = p
	if y <= p.y0+2 {
		r.zone, r.index = zoneTab, len(p.tabs)
		for i := p.first; i < len(p.tabs) && p.tabX(i) >= 0; i++ {
			if x < p.tabX(i)+tabWidth(p.tabs[i])/2 {
				r.index = i
				break
			}
		}
		return
	}
	// The nearest edge wins if the pointer is within a quarter of it.
	w, h := float64(p.x1-p.x0), float64(p.y1-p.y0-2)
	fx, fy := float64(x-p.x0)/w, float64(y-p.y0-2)/h
	r.zone = zoneCenter
	best := 0.25
	for s, dist := range []float64{fx, 1 - fx, fy, 1 - fy} {
		side := Side(s)
		fits := w >= 2*minPaneW
		if side >= sideTop {
			fits = h >= 2*minPaneH-2
		}
		if fits && dist < best {
			best, r.zone, r.side = dist, zoneSplit, side
		}
	}
	return
}

func (a *App) drawDrag() {
	c, t, d := a.c, a.c.theme, a.dropAt(a.mx, a.my)
	if a.grab == grabFile && len(a.draggedFiles()) == 0 {
		d.zone = zoneNone // folders can only go to other folders
	}
	switch d.zone {
	case zoneTab:
		p, x := d.p, d.p.x0+1
		if at := p.tabX(d.index); at >= 0 {
			x = at
		} else if n := len(p.tabs); n > 0 && p.tabX(n-1) >= 0 {
			x = p.tabEnd(n-1) + 1
		}
		c.put(min(x, p.x1-1), p.y0+1, "┃", c.style(t.Accent, t.BG).Bold(true))
	case zoneCenter, zoneSplit:
		x0, x1, y0, y1 := d.p.x0+1, d.p.x1-1, d.p.y0+3, d.p.y1-1
		if d.zone == zoneSplit {
			switch d.side {
			case sideLeft:
				x1 = (x0 + x1) / 2
			case sideRight:
				x0 = (x0+x1)/2 + 1
			case sideTop:
				y1 = (y0 + y1) / 2
			case sideBottom:
				y0 = (y0+y1)/2 + 1
			}
		}
		c.tint(x0, y0, x1, y1, t.Drop)
	}
	name := filepath.Base(a.grabPath)
	if n := len(a.dragged()); a.grab == grabFile && n > 1 {
		name = plural(n, "item")
	}
	if a.grab == grabTab {
		name = a.grabPane.view().Name()
	}
	y := a.my
	if y+1 < a.h() {
		y++
	}
	c.text(a.mx+1, y, 42, " "+name+" ", c.style(t.BG, t.Accent))
	c.scr.HideCursor()
}

func (a *App) finishDrop() {
	if to := a.treeDrop(a.mx, a.my); to != "" {
		a.moveTo(to)
		return
	}
	d := a.dropAt(a.mx, a.my)
	var from *Pane
	var files []string
	if a.grab == grabFile {
		if files = a.draggedFiles(); len(files) == 0 {
			return
		}
	}
	if a.grab == grabTab {
		from = a.grabPane
	}
	if d.zone == zoneNone || d.zone == zoneSplit && !a.canSplit(d.p, d.side) {
		return
	}
	if from == d.p && (d.zone == zoneCenter || d.zone == zoneSplit && len(from.tabs) == 1) {
		return // no change
	}
	var v *View
	if from != nil {
		if d.zone == zoneTab && from == d.p && d.index > from.active {
			d.index--
		}
		v = from.take(from.active)
	} else if v = a.viewPath(absPath(a.root, files[0])); v == nil {
		return
	}
	to, i := d.p, len(d.p.tabs)
	if d.zone == zoneSplit {
		to, i = d.p.split(&a.panes, d.side, 0.5), 0
	} else if d.zone == zoneTab {
		i = d.index
	}
	a.addView(to, i, v)
	if len(files) > 1 {
		for k, f := range files[1:] {
			if v := a.viewPath(absPath(a.root, f)); v != nil {
				a.addView(to, i+1+k, v)
			}
		}
	}
	if from != nil && len(from.tabs) == 0 {
		a.removePane(from)
	}
}

// --- Frame ------------------------------------------------------------------

var welcome = strings.Split("ced\n\nCtrl+P  open file\nCtrl+N  new file\nCtrl+T  terminal\nF1      all keys\nCtrl+Q  quit", "\n")

func (a *App) draw() {
	c, t := a.c, a.c.theme
	a.stale = false
	// Not Clear: that leaves cells in tcell's "default" style, which it has
	// already painted in the terminal's own colors and won't paint again.
	c.scr.Fill(' ', c.style(t.FG, t.BG))
	c.scr.HideCursor()
	defer c.scr.Show()
	w, h := a.w(), a.h()
	if w < 24 || h < 8 {
		c.text(0, 0, w, "Window too small", c.style(t.FG, t.BG))
		return
	}
	a.curY = -1
	a.relayout()
	a.slideAll()
	e := a.edge()
	if e == 0 {
		a.treeFocus = false
	}
	leaves := a.panes.leaves()
	for _, p := range leaves {
		switch v := p.view(); {
		case v == nil:
			y := p.y0 + 3
			if p.rows() > 12 {
				y += p.rows() / 3
			}
			for i, s := range welcome[:min(len(welcome), p.rows())] {
				st := c.style(t.Dim, t.BG)
				if i == 0 {
					st = c.style(t.Accent, t.BG).Bold(true)
				}
				c.text((p.x0+p.x1)/2-8, y+i, 17, s, st)
			}
		case v.Doc != nil:
			a.drawEditor(p, v)
		default:
			v.Term.Resize(p.cols(), p.rows())
			x, y, ok := v.Term.Draw(c, p.x0+1, p.y0+3)
			if ok && p == a.focus && !a.treeFocus && a.mode == modeNone {
				c.scr.ShowCursor(x, y)
			}
		}
	}
	a.drawTree()
	if e > 0 {
		c.hline(0, e, 0)
		c.hline(0, e, 2)
		c.hline(0, e, h-2)
		c.vline(0, 0, h-2)
		c.vline(e, 0, h-2)
	}
	for _, p := range leaves {
		a.paneLines(p)
	}
	c.flushLines()
	for _, p := range leaves {
		a.paneTabs(p)
	}
	for _, p := range leaves { // after the tabs, which share borders
		a.drawBars(p)
	}
	a.drawStatus()
	a.drawAssist()
	if a.dragging {
		a.drawDrag()
	}
	switch a.mode {
	case modeOpen, modePick:
		a.drawQuickOpen()
	case modeSearch:
		a.drawSearch()
	case modeMenu:
		a.drawMenu()
	case modeHelp:
		bw, bh := min(76, w-2), min(len(help)+2, h-2)
		x, y := (w-bw)/2, (h-bh)/2
		c.box(x, y, bw, bh)
		for i, s := range help[:bh-2] {
			c.text(x+3, y+1+i, bw-5, s, c.style(t.FG, t.Panel))
		}
	}
}

func (d *Doc) problemCounts() (errors, warnings int) {
	for _, l := range d.diags {
		for _, g := range l {
			if g.Severity == 1 {
				errors++
			} else if g.Severity == 2 {
				warnings++
			}
		}
	}
	return
}
