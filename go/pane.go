package main

import "slices"

type Side int

const (
	sideLeft Side = iota
	sideRight
	sideTop
	sideBottom
)

const minPaneW, minPaneH = 12, 5

// Pane is a node of the split tree; leaves hold tabs. Rectangles include their
// borders, and neighbours share a border line.
type Pane struct {
	parent         *Pane
	kid            [2]*Pane // nil for leaves
	stacked        bool     // kids above each other, else side by side
	ratio          float64
	x0, y0, x1, y1 int
	tabs           []*View
	hidden         bool // a leaf of terminals put away with Ctrl+T
	active, first  int  // shown tab; first tab visible in the strip
}

func divider(lo, hi int, ratio float64, min int) int {
	if hi-lo < 2*min {
		return lo + (hi-lo)/2
	}
	d := lo + int(float64(hi-lo)*ratio+0.5)
	if d > hi-min {
		d = hi - min
	}
	if d < lo+min {
		d = lo + min
	}
	return d
}

func (p *Pane) layout(x0, y0, x1, y1 int) {
	p.x0, p.y0, p.x1, p.y1 = x0, y0, x1, y1
	switch {
	case p.kid[0] == nil:
	case !p.kid[0].shown(): // the other side gets all the space
		p.kid[1].layout(x0, y0, x1, y1)
	case !p.kid[1].shown():
		p.kid[0].layout(x0, y0, x1, y1)
	case p.stacked:
		d := divider(y0, y1, p.ratio, minPaneH)
		p.kid[0].layout(x0, y0, x1, d)
		p.kid[1].layout(x0, d, x1, y1)
	default:
		d := divider(x0, x1, p.ratio, minPaneW)
		p.kid[0].layout(x0, y0, d, y1)
		p.kid[1].layout(d, y0, x1, y1)
	}
}

func (p *Pane) view() *View {
	if len(p.tabs) == 0 {
		return nil
	}
	return p.tabs[p.active]
}

func (p *Pane) rows() int { return max(1, p.y1-p.y0-3) }
func (p *Pane) cols() int { return max(1, p.x1-p.x0-1) }

// allLeaves lists leaf panes in order, hidden ones included.
func (p *Pane) allLeaves() []*Pane {
	if p.kid[0] == nil {
		return []*Pane{p}
	}
	return append(p.kid[0].allLeaves(), p.kid[1].allLeaves()...)
}

// leaves lists the leaf panes that are on screen.
func (p *Pane) leaves() []*Pane {
	return slices.DeleteFunc(p.allLeaves(), func(l *Pane) bool { return l.hidden })
}

func (p *Pane) shown() bool { return len(p.leaves()) > 0 }

func replacePane(root **Pane, old, new *Pane) {
	new.parent = old.parent
	switch {
	case old.parent == nil:
		*root = new
	case old.parent.kid[0] == old:
		old.parent.kid[0] = new
	default:
		old.parent.kid[1] = new
	}
}

// split puts a new empty leaf beside p and gives it `share` of the space.
func (p *Pane) split(root **Pane, side Side, share float64) *Pane {
	fresh := &Pane{}
	s := &Pane{stacked: side >= sideTop, kid: [2]*Pane{p, fresh}, ratio: 1 - share}
	if side == sideLeft || side == sideTop {
		s.kid, s.ratio = [2]*Pane{fresh, p}, share
	}
	replacePane(root, p, s)
	p.parent, fresh.parent = s, s
	s.layout(p.x0, p.y0, p.x1, p.y1)
	return fresh
}

// remove drops an empty leaf and returns a visible leaf near it, or nil.
func (p *Pane) remove(root **Pane) *Pane {
	s := p.parent
	if s == nil {
		return p
	}
	sibling := s.kid[0]
	if sibling == p {
		sibling = s.kid[1]
	}
	replacePane(root, s, sibling)
	sibling.layout(s.x0, s.y0, s.x1, s.y1)
	for _, near := range []*Pane{sibling, *root} {
		if l := near.leaves(); len(l) > 0 {
			return l[0]
		}
	}
	return nil
}

func (p *Pane) at(x, y int) *Pane {
	var hit *Pane
	for _, l := range p.leaves() {
		if x < l.x0 || x > l.x1 || y < l.y0 || y > l.y1 {
			continue
		}
		// A shared horizontal border belongs to the pane below (its tab strip).
		if hit == nil || y == hit.y1 && y == l.y0 {
			hit = l
		}
	}
	return hit
}

// dividerAt finds the split whose divider is at a cell.
func (p *Pane) dividerAt(x, y int) *Pane {
	if p.kid[0] == nil || x < p.x0 || x > p.x1 || y < p.y0 || y > p.y1 {
		return nil
	}
	if !p.kid[0].shown() {
		return p.kid[1].dividerAt(x, y)
	} else if !p.kid[1].shown() {
		return p.kid[0].dividerAt(x, y)
	}
	if p.stacked && y == p.kid[1].y0 || !p.stacked && x == p.kid[1].x0 {
		return p
	}
	if d := p.kid[0].dividerAt(x, y); d != nil {
		return d
	}
	return p.kid[1].dividerAt(x, y)
}

func (p *Pane) moveDivider(x, y int) {
	lo, hi, at, least := p.x0, p.x1, x, minPaneW
	if p.stacked {
		lo, hi, at, least = p.y0, p.y1, y, minPaneH
	}
	if hi > lo {
		ratio := float64(at-lo) / float64(hi-lo)
		p.ratio = float64(divider(lo, hi, ratio, least)-lo) / float64(hi-lo)
	}
}

func (p *Pane) insert(i int, v *View) {
	i = min(i, len(p.tabs))
	p.tabs = slices.Insert(p.tabs, i, v)
	p.active = i
}

func (p *Pane) take(i int) *View {
	v := p.tabs[i]
	p.tabs = slices.Delete(p.tabs, i, i+1)
	if p.active > i || p.active == len(p.tabs) {
		p.active = max(0, p.active-1)
	}
	p.first = max(0, min(p.first, len(p.tabs)-1))
	return v
}
