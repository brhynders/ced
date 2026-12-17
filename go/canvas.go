package main

import (
	"github.com/clipperhouse/displaywidth"
	"github.com/gdamore/tcell/v3"
)

// Canvas wraps the screen with the theme and drawing helpers.
type Canvas struct {
	scr   tcell.Screen
	theme *Theme
	lines map[[2]int]byte // border segments collected for this frame
}

func (c *Canvas) style(fg, bg tcell.Color) Style {
	return tcell.StyleDefault.Foreground(fg).Background(bg)
}

func (c *Canvas) put(x, y int, s string, st Style) {
	if len(s) == 1 {
		c.scr.SetContent(x, y, rune(s[0]), nil, st)
	} else {
		c.scr.Put(x, y, s, st)
	}
}

// text draws at most max cells and returns the next x.
func (c *Canvas) text(x, y, max int, s string, st Style) int {
	end := x + max
	for g := displaywidth.StringGraphemes(s); g.Next(); {
		v, w := g.Value(), g.Width()
		if v[0] < ' ' || w < 1 {
			v, w = "·", 1
		}
		if x+w > end {
			break
		}
		c.put(x, y, v, st)
		x += w
	}
	return x
}

func (c *Canvas) fill(x, y, w, h int, bg tcell.Color) {
	if w > 0 && h > 0 {
		c.scr.FillArea(x, y, w, h, ' ', c.style(c.theme.FG, bg))
	}
}

// tint recolors the background of what is already drawn.
func (c *Canvas) tint(x0, y0, x1, y1 int, bg tcell.Color) {
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; {
			s, st, w := c.scr.Get(x, y)
			if s == "" {
				s = " "
			}
			c.put(x, y, s, st.Background(bg))
			x += max(1, w)
		}
	}
}

func (c *Canvas) box(x, y, w, h int) {
	t := c.theme
	st := c.style(t.Accent, t.Panel)
	c.fill(x, y, w, h, t.Panel)
	for i := 1; i < w-1; i++ {
		c.put(x+i, y, "─", st)
		c.put(x+i, y+h-1, "─", st)
	}
	for i := 1; i < h-1; i++ {
		c.put(x, y+i, "│", st)
		c.put(x+w-1, y+i, "│", st)
	}
	c.put(x, y, "╭", st)
	c.put(x+w-1, y, "╮", st)
	c.put(x, y+h-1, "╰", st)
	c.put(x+w-1, y+h-1, "╯", st)
}

// Borders are collected first and drawn together, so lines that meet get the
// right junction no matter who drew them.
const (
	up, down, left, right = 1, 2, 4, 8
	junctions             = " │││─╯╮┤─╰╭├─┴┬┼"
)

func (c *Canvas) hline(x0, x1, y int) {
	for x := x0; x < x1; x++ {
		c.lines[[2]int{x, y}] |= right
		c.lines[[2]int{x + 1, y}] |= left
	}
}

func (c *Canvas) vline(x, y0, y1 int) {
	for y := y0; y < y1; y++ {
		c.lines[[2]int{x, y}] |= down
		c.lines[[2]int{x, y + 1}] |= up
	}
}

func (c *Canvas) flushLines() {
	glyphs := []rune(junctions)
	st := c.style(c.theme.Border, c.theme.BG)
	for p, m := range c.lines {
		c.scr.SetContent(p[0], p[1], glyphs[m], nil, st)
	}
	clear(c.lines)
}
