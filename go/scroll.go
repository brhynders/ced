package main

import (
	"strings"
	"time"

	"github.com/clipperhouse/displaywidth"
	"github.com/gdamore/tcell/v3"
)

// slide is scrolling that is still to happen. A terminal can't move text by
// less than a cell, so larger moves are spread over a few frames instead.
type slide struct {
	left int
	last time.Time
}

func (s *slide) add(n int) {
	if s.left > 0 != (n > 0) {
		s.left = 0 // turning around takes effect at once
	}
	s.left = max(-300, min(s.left+n, 300))
}

func smooth() bool { return settings.SmoothScroll == nil || *settings.SmoothScroll }

// step returns how far to move now: fast at first, then slowing down.
func (s *slide) step(now time.Time) int {
	n := s.left
	if n == 0 || now.Sub(s.last) < 10*time.Millisecond {
		return 0
	}
	if smooth() {
		if n/3 != 0 {
			n /= 3
		} else {
			n /= abs(n)
		}
	}
	s.left -= n
	s.last = now
	return n
}

// slideAll moves everything that is scrolling by one step.
func (a *App) slideAll() {
	now, moving := time.Now(), false
	for _, p := range a.panes.leaves() {
		switch v := p.view(); {
		case v == nil:
		case v.Term != nil:
			if n := v.Term.slide.step(now); n != 0 {
				v.Term.Scroll(n)
				if v.Term.top < 0 && n > 0 {
					v.Term.slide.left = 0
				}
			}
			moving = moving || v.Term.slide.left != 0
		default:
			if n := v.slideY.step(now); n != 0 {
				top := v.Doc.rowsFrom(v.Top, n)
				if top == v.Top {
					v.slideY.left = 0
				}
				v.Top, v.Follow = top, false
			}
			if n := v.slideX.step(now); n != 0 {
				left := max(0, min(v.Left+n, max(v.Left, v.Doc.longest()+1-p.textW(v))))
				if left == v.Left {
					v.slideX.left = 0
				}
				v.Left, v.Follow = left, false
			}
			moving = moving || v.slideY.left != 0 || v.slideX.left != 0
		}
	}
	if n := a.treeSlide.step(now); n != 0 {
		a.treeTop = max(0, a.treeTop+n) // drawTree clamps the other end
	}
	if n := a.search.slide.step(now); n != 0 {
		a.search.top = max(0, a.search.top+n)
		a.search.follow = false
	}
	if moving || a.treeSlide.left != 0 || a.search.slide.left != 0 {
		a.stale = true
	}
}

// longest is the display width of the longest line.
func (d *Doc) longest() int {
	if d.wideFor != [2]int{d.Buf.Version + 1, d.TabSize} {
		d.wide, d.wideFor = 0, [2]int{d.Buf.Version + 1, d.TabSize}
		for _, s := range d.Buf.Lines {
			most := len(s)
			if strings.IndexByte(s, '\t') >= 0 {
				most += strings.Count(s, "\t") * (d.TabSize - 1)
			}
			if most <= d.wide { // can't be longer, whatever it contains
				continue
			}
			if len(s) < 10000 { // otherwise the estimate will do
				most = 0
				eachCell(s, d.TabSize, func(_, col, w int, _ string) bool {
					most = col + w
					return true
				})
			}
			d.wide = max(d.wide, most)
		}
	}
	return d.wide
}

// --- Scrollbars ---------------------------------------------------------------

// bar is a scrollbar on a pane's border.
type bar struct {
	p          *Pane
	across     bool // along the bottom
	from, size int  // the track: its first cell and length
	at, thumb  int  // the thumb, relative to the track
	most       int  // scroll position with the thumb at the end
}

func (p *Pane) bars() (out []bar) {
	v := p.view()
	if v == nil || v.Doc == nil {
		return nil
	}
	if total, rows := v.Doc.rowCount(), p.rows(); total > rows {
		b := bar{p: p, from: p.y0 + 3, size: rows, thumb: max(1, rows*rows/total), most: total - 1}
		b.at = v.Doc.row(v.Top) * (rows - b.thumb) / b.most
		out = append(out, b)
	}
	w, cols := p.textW(v), p.cols()
	if total := max(v.Doc.longest()+1, v.Left+w); total > w && cols > 2 {
		b := bar{p: p, across: true, from: p.x0 + 1, size: cols, thumb: max(2, cols*w/total), most: total - w}
		b.at = v.Left * (cols - b.thumb) / b.most
		out = append(out, b)
	}
	return out
}

func (a *App) drawBars(p *Pane) {
	c, t := a.c, a.c.theme
	for _, b := range p.bars() {
		st := c.style(t.Dim, t.BG)
		if a.grab == grabBar && a.grabPane == p && a.bar.across == b.across {
			st = c.style(t.Accent, t.BG)
		}
		for i := b.from + b.at; i < b.from+b.at+b.thumb; i++ {
			if !b.across {
				c.put(p.x1, i, "┃", st)
			} else if s, _, _ := c.scr.Get(i, p.y1); s == "─" { // not over the tabs of a pane below
				c.put(i, p.y1, "━", st)
			}
		}
	}
}

// barPress starts dragging a scrollbar. Where the border also divides two
// panes only the thumb counts, and dragging it the other way resizes them.
func (a *App) barPress(x, y int) bool {
	if a.edge() > 0 && x <= a.edge() {
		return false
	}
	div := a.panes.dividerAt(x, y)
	for _, p := range a.panes.leaves() {
		for _, b := range p.bars() {
			at, on := y-b.from, x == p.x1
			if b.across {
				at, on = x-b.from, y == p.y1
			}
			if !on || at < 0 || at >= b.size {
				continue
			}
			inThumb := at >= b.at && at < b.at+b.thumb
			if !inThumb && div != nil {
				continue
			}
			a.grab, a.grabPane, a.bar, a.barDiv, a.barOff = grabBar, p, b, div, at-b.at
			if !inThumb {
				a.barOff = b.thumb / 2
				a.barMove(x, y)
			}
			return true
		}
	}
	return false
}

func (a *App) barMove(x, y int) {
	v := a.grabPane.view()
	if v == nil || v.Doc == nil {
		return
	}
	dx, dy := abs(x-a.pressX), abs(y-a.pressY)
	if a.barDiv != nil && dx+dy > 0 {
		if a.bar.across == (dy > dx) {
			a.grab, a.grabPane = grabDivider, a.barDiv
			a.grabPane.moveDivider(x, y)
			a.relayout()
			return
		}
		a.barDiv = nil
	}
	at := y
	if a.bar.across {
		at = x
	}
	room := max(1, a.bar.size-a.bar.thumb)
	to := (max(0, min(at-a.bar.from-a.barOff, room))*a.bar.most + room/2) / room
	v.Follow = false
	if a.bar.across {
		v.Left, v.slideX.left = to, 0
	} else {
		v.Top, v.slideY.left = v.Doc.rowsFrom(0, to), 0
	}
}

func wheelAmount(btn tcell.ButtonMask) (dx, dy int) {
	switch {
	case btn&tcell.WheelUp != 0:
		return 0, -3
	case btn&tcell.WheelDown != 0:
		return 0, 3
	case btn&tcell.WheelLeft != 0:
		return -6, 0
	case btn&tcell.WheelRight != 0:
		return 6, 0
	}
	return 0, 0
}

// tail cuts s from the left until it fits into w cells.
func tail(s string, w int) string {
	for len(s) > 0 && displaywidth.String(s) > w {
		s = s[len(firstRune(s)):]
	}
	return s
}
