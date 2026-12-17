package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
)

func settle(t *testing.T, a *App) (frames int) {
	t.Helper()
	a.draw()
	for ; a.stale; frames++ {
		if frames > 500 {
			t.Fatal("never settles")
		}
		time.Sleep(3 * time.Millisecond)
		a.draw()
	}
	return frames
}

func TestScrolling(t *testing.T) {
	a, scr, dir := testApp(t, 100, 30)
	settings.SmoothScroll = true
	long := strings.Repeat("0123456789", 30)
	writeFiles(t, dir, "long.txt", strings.Repeat("short\n", 50)+"\t日本"+long+"END\n"+strings.Repeat("short\n", 100))
	a.openPath(filepath.Join(dir, "long.txt"))
	settle(t, a)
	v, p := a.cur(), a.focus
	wheel := func(b tcell.ButtonMask, mod tcell.ModMask) { a.handle(tcell.NewEventMouse(60, 10, b, mod)) }

	wheel(tcell.WheelDown, 0)
	a.draw()
	if v.Top != 1 {
		t.Fatal("the first step should be immediate and small", v.Top)
	}
	if settle(t, a); v.Top != 3 {
		t.Fatal(v.Top)
	}
	for range 5 { // quick turns add up, and the other way stops them
		wheel(tcell.WheelDown, 0)
	}
	if settle(t, a); v.Top != 18 {
		t.Fatal(v.Top)
	}
	wheel(tcell.WheelDown, 0)
	wheel(tcell.WheelUp, 0)
	if settle(t, a); v.Top != 15 {
		t.Fatal(v.Top)
	}
	for range 30 {
		wheel(tcell.WheelUp, 0)
	}
	if settle(t, a); v.Top != 0 {
		t.Fatal(v.Top)
	}
	// A page is animated and ends where the cursor is in view.
	press(a, tcell.KeyPgDn, "", 0)
	press(a, tcell.KeyPgDn, "", 0)
	if n := settle(t, a); n < 3 || v.Pos.Line < v.Top || v.Pos.Line >= v.Top+p.rows() {
		t.Fatal(n, v.Pos, v.Top)
	}
	ctrlEnd := func() { press(a, tcell.KeyEnd, "", tcell.ModCtrl) }
	ctrlEnd() // far jumps aren't
	a.draw()
	if v.Pos.Line >= v.Top+p.rows() {
		t.Fatal("far jump was animated")
	}

	// Sideways: 4 for the tab, 4 for the wide characters, 303 more.
	if v.Doc.longest() != 311 {
		t.Fatal(v.Doc.longest())
	}
	for range 80 {
		wheel(tcell.WheelRight, 0)
		settle(t, a)
	}
	if want := 312 - p.textW(v); v.Left != want {
		t.Fatal(v.Left, want)
	}
	v.Top = 45
	if a.draw(); !strings.Contains(scr.text(), "789END") {
		t.Fatal(scr.text())
	}
	wheel(tcell.WheelUp, tcell.ModShift)
	if settle(t, a); v.Left != 306-p.textW(v) {
		t.Fatal(v.Left)
	}

	// Dragging the bars.
	drag := func(x0, y0, x1, y1 int) {
		a.handle(tcell.NewEventMouse(x0, y0, tcell.ButtonPrimary, 0))
		a.handle(tcell.NewEventMouse(x1, y1, tcell.ButtonPrimary, 0))
		a.draw()
		a.handle(tcell.NewEventMouse(x1, y1, tcell.ButtonNone, 0))
		settle(t, a)
	}
	find := func(p *Pane, across bool) bar {
		t.Helper()
		for _, b := range p.bars() {
			if b.across == across {
				return b
			}
		}
		t.Fatal("no bar")
		return bar{}
	}
	if b := find(p, true); !strings.Contains(strings.Split(scr.text(), "\n")[p.y1], "━━") {
		t.Fatal("no bar on screen", b)
	} else if drag(b.from+b.at+1, p.y1, 0, p.y1); v.Left != 0 {
		t.Fatal(v.Left)
	}
	b := find(p, true)
	if drag(b.from+1, p.y1, 99, p.y1); v.Left != 312-p.textW(v) {
		t.Fatal(v.Left)
	}
	b = find(p, false)
	if drag(p.x1, b.from+b.at, p.x1, 0); v.Top != 0 {
		t.Fatal(v.Top)
	}
	if drag(p.x1, p.y1-1, p.x1, p.y1-1); v.Top != 151 { // a click beside the thumb
		t.Fatal(v.Top)
	}

	// With a pane below, the thumb shares the border with the divider.
	ctrl(a, "t")
	settle(t, a)
	b = find(p, true)
	y := p.y1
	if drag(b.from+b.at+1, y, b.from, y); v.Left != 0 || p.y1 != y {
		t.Fatal(v.Left, p.y1, y)
	}
	b = find(p, true)
	if drag(b.from+b.at+1, y, b.from+b.at+1, y-4); p.y1 != y-4 || v.Left != 0 {
		t.Fatal("should resize", p.y1, y, v.Left)
	}
	settings.SmoothScroll = false // the default
	v.Top = 0
	wheel(tcell.WheelDown, 0)
	if a.draw(); v.Top != 3 || a.stale {
		t.Fatal(v.Top)
	}
	wheel(tcell.WheelDown, 0) // right after
	if a.draw(); v.Top != 6 {
		t.Fatal(v.Top)
	}
}
