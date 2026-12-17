package main

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
)

// fakeScreen keeps cells in memory; unused methods panic through the nil
// embedded Screen.
type fakeScreen struct {
	tcell.Screen
	w, h  int
	cells map[[2]int]string
	bare  bool // something was drawn without a background of its own
}

func (s *fakeScreen) Fill(r rune, st tcell.Style) {
	s.cells = map[[2]int]string{}
	s.FillArea(0, 0, s.w, s.h, r, st)
}

func (s *fakeScreen) Size() (int, int)                { return s.w, s.h }
func (s *fakeScreen) Show()                           {}
func (s *fakeScreen) EnableMouse(...tcell.MouseFlags) {}
func (s *fakeScreen) HideCursor()                     {}
func (s *fakeScreen) ShowCursor(int, int)             {}
func (s *fakeScreen) SetClipboard([]byte)             {}
func (s *fakeScreen) set(x, y int, t string, st tcell.Style) {
	s.bare = s.bare || st.GetBackground() == tcell.ColorDefault
	if x < 0 || y < 0 || x >= s.w || y >= s.h {
		return
	}
	s.cells[[2]int{x, y}] = t
}
func (s *fakeScreen) Put(x, y int, t string, st tcell.Style) (string, int) {
	s.set(x, y, t, st)
	return "", 1
}
func (s *fakeScreen) SetContent(x, y int, r rune, _ []rune, st tcell.Style) {
	s.set(x, y, string(r), st)
}
func (s *fakeScreen) Get(x, y int) (string, tcell.Style, int) {
	return s.cells[[2]int{x, y}], tcell.StyleDefault, 1
}
func (s *fakeScreen) FillArea(x, y, w, h int, r rune, st tcell.Style) {
	for j := y; j < y+h; j++ {
		for i := x; i < x+w; i++ {
			s.set(i, j, string(r), st)
		}
	}
}

func (s *fakeScreen) text() string {
	var b strings.Builder
	for y := range s.h {
		for x := range s.w {
			if c := s.cells[[2]int{x, y}]; c != "" {
				b.WriteString(c)
			} else {
				b.WriteByte(' ')
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func testApp(t testing.TB, w, h int) (*App, *fakeScreen, string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir()) // the trash
	t.Setenv("SHELL", "/bin/cat")          // echoes, so random typing runs nothing
	off := false
	settings = Settings{TabSize: 4, LSP: &off}
	dir := absPath("/", t.TempDir())
	for name, text := range map[string]string{
		"a.c":        "int main(void) {\n\tint x = (1 + 2);\n\tif (x) {\n\t\treturn \"日本 é\"[0];\n\t}\n}\n",
		"b.py":       "def f(a):\n    if a:\n        return 1\n    return 2\n" + strings.Repeat("x = 1\n", 80),
		"sub/c.html": "<div>\n  <style>\n    a { color: red; }\n  </style>\n</div>\n",
		"crlf.txt":   "one\r\ntwo\r\n",
		"日本.md":      "# title\n\n- item 👨‍👩‍👧 x\n",
	} {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	scr := &fakeScreen{w: w, h: h}
	theme, err := loadTheme("")
	if err != nil {
		t.Fatal(err)
	}
	loadedLangs, theRegistry = nil, nil
	clear(languages)
	a := newApp(scr, theme, dir)
	t.Cleanup(a.closeTerminals)
	a.draw()
	return a, scr, dir
}

func press(a *App, k tcell.Key, s string, mod tcell.ModMask) { a.handle(tcell.NewEventKey(k, s, mod)) }

func ctrl(a *App, s string) { press(a, tcell.KeyRune, s, tcell.ModCtrl) }

func typeText(a *App, s string) {
	for _, r := range s {
		if r == '\n' {
			press(a, tcell.KeyEnter, "", 0)
		} else {
			press(a, tcell.KeyRune, string(r), 0)
		}
	}
}

// pump runs posted work until ok holds.
func pump(t *testing.T, a *App, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); {
		select {
		case f := <-a.post:
			f()
		case <-a.wake:
		case <-time.After(10 * time.Millisecond):
		}
		a.draw()
		if time.Now().After(end) {
			t.Fatalf("timed out; screen:\n%s", a.c.scr.(*fakeScreen).text())
		}
	}
}

func TestOpenEditSave(t *testing.T) {
	a, scr, dir := testApp(t, 100, 30)
	ctrl(a, "p")
	typeText(a, "crlf\n")
	typeText(a, "zero\n")
	ctrl(a, "s")
	a.draw()
	got, _ := os.ReadFile(filepath.Join(dir, "crlf.txt"))
	if string(got) != "zero\r\none\r\ntwo\r\n" {
		t.Fatalf("saved %q", got)
	}
	if !strings.Contains(scr.text(), "Saved crlf.txt") {
		t.Fatal(scr.text())
	}
	// Someone else changes the file: saving must ask first.
	typeText(a, "x")
	_ = os.WriteFile(filepath.Join(dir, "crlf.txt"), []byte("other\n"), 0o644)
	if ctrl(a, "s"); a.mode != modeOverwrite {
		t.Fatal("no overwrite prompt")
	}
	if typeText(a, "r"); a.cur().Doc.Buf.String() != "other\n" {
		t.Fatalf("reload gave %q", a.cur().Doc.Buf.String())
	}
	if ctrl(a, "z"); a.cur().Doc.Buf.String() != "zero\nxone\ntwo\n" {
		t.Fatalf("undo after reload gave %q", a.cur().Doc.Buf.String())
	}
	if ctrl(a, "w"); a.mode != modeClose {
		t.Fatal("closing unsaved work must ask")
	}
}

func TestSharedViewsAndDrag(t *testing.T) {
	a, scr, dir := testApp(t, 120, 40)
	a.openPath(filepath.Join(dir, "a.c"))
	a.openPath(filepath.Join(dir, "b.py"))
	ctrl(a, "\\")
	a.draw()
	if n := len(a.panes.leaves()); n != 2 {
		t.Fatalf("%d panes", n)
	}
	typeText(a, "q")
	if v := a.panes.leaves()[0].view(); v.Doc.Buf.Lines[0] != "qdef f(a):" || v.Pos.Col != 1 {
		t.Fatalf("other view has %q, cursor %v", v.Doc.Buf.Lines[0], v.Pos)
	}
	// Drag a.c's tab to the bottom of the right pane.
	left, right := a.panes.leaves()[0], a.panes.leaves()[1]
	x, y := left.tabX(0)+3, left.y0+1
	a.handle(tcell.NewEventMouse(x, y, tcell.ButtonPrimary, 0))
	a.handle(tcell.NewEventMouse((right.x0+right.x1)/2, right.y1-2, tcell.ButtonPrimary, 0))
	a.draw()
	if !a.dragging || !strings.Contains(scr.text(), " a.c ") {
		t.Fatal("not dragging")
	}
	a.handle(tcell.NewEventMouse((right.x0+right.x1)/2, right.y1-2, tcell.ButtonNone, 0))
	a.draw()
	l := a.panes.leaves()
	if len(l) != 3 || l[2].view().Name() != "a.c" || a.focus != l[2] {
		t.Fatalf("after drop: %d panes\n%s", len(l), scr.text())
	}
}

func TestFoldByClickAndKey(t *testing.T) {
	a, scr, dir := testApp(t, 100, 30)
	a.openPath(filepath.Join(dir, "a.c"))
	a.draw()
	p := a.focus
	a.handle(tcell.NewEventMouse(p.x0+4, p.y0+3, tcell.ButtonPrimary, 0))
	a.handle(tcell.NewEventMouse(p.x0+4, p.y0+3, tcell.ButtonNone, 0))
	a.draw()
	if s := scr.text(); strings.Contains(s, "return") || !strings.Contains(s, "⋯") {
		t.Fatal("click did not fold:\n" + s)
	}
	press(a, tcell.KeyF9, "", 0)
	a.draw()
	if !strings.Contains(scr.text(), "return") {
		t.Fatal("F9 did not unfold")
	}
	a.cur().Goto(Pos{3, 4}, false) // inside the if
	press(a, tcell.KeyF9, "", 0)
	a.draw()
	if s := scr.text(); strings.Contains(s, "return") || !strings.Contains(s, "int x") || a.cur().Pos.Line != 2 {
		t.Fatal("F9 did not fold the block around the cursor:\n" + s)
	}
}

func TestTerminal(t *testing.T) {
	a, scr, _ := testApp(t, 100, 30)
	ctrl(a, "t")
	if a.curTerm() == nil {
		t.Fatal(a.msg)
	}
	typeText(a, "hello 日本\n")
	pump(t, a, func() bool { return strings.Count(scr.text(), "hello 日") == 2 })
	ctrl(a, "d") // cat ends, and its tab and pane with it
	pump(t, a, func() bool { return a.curTerm() == nil })
	if len(a.panes.leaves()) != 1 {
		t.Fatal("terminal pane is still there")
	}
}

func TestEmulatorCrashIsContained(t *testing.T) {
	term := &Terminal{cols: 40, rows: 5, input: make(chan string, 8)}
	term.reset()
	for _, s := range []string{"\u0301", "é"} {
		term.emulate(func() { term.em.WriteString(s) })
	}
	term.emulate(func() { panic("library bug") })
	term.emulate(func() { term.em.WriteString("ok") })
	if s := term.em.Buffer().Lines.Get(1).TranslateToString(true, 0, 40); s != "ok" {
		t.Fatalf("%q", s)
	}
}

func TestFormat(t *testing.T) {
	a, _, dir := testApp(t, 100, 30)
	a.openPath(filepath.Join(dir, "a.c"))
	settings.Formatters = map[string][]string{"c": {"sed", "s/  *= */ = /; s/^\\t/    /"}}
	v := a.cur()
	v.Goto(Pos{1, 8}, false) // after "int x ="
	a.formatKey()
	pump(t, a, func() bool { return strings.HasPrefix(a.msg, "Formatted") })
	if v.line(1) != "    int x = (1 + 2);" || v.Pos != (Pos{1, 11}) {
		t.Fatalf("%q, cursor %v", v.line(1), v.Pos)
	}
	ctrl(a, "z")
	if v.line(1) != "\tint x = (1 + 2);" {
		t.Fatal("formatting is not one undo step")
	}
	settings.Formatters = map[string][]string{"c": {"false"}}
	before := v.Doc.Buf.String()
	a.formatKey()
	pump(t, a, func() bool { return strings.HasPrefix(a.msg, "Can't format") })
	if v.Doc.Buf.String() != before {
		t.Fatal("a failing formatter changed the text")
	}
}

func check(a *App) error {
	leaves := a.panes.leaves()
	for _, p := range a.panes.allLeaves() {
		if p.hidden && slices.ContainsFunc(p.tabs, func(v *View) bool { return v.Term == nil }) || p.hidden && len(p.tabs) == 0 {
			return fmt.Errorf("hidden pane without terminals")
		}
	}
	if !slices.Contains(leaves, a.focus) || a.lastEdit != nil && !slices.Contains(leaves, a.lastEdit) {
		return fmt.Errorf("focus is not in the pane tree")
	}
	if s := &a.search; s.sel < 0 || len(s.hits) > 0 && s.sel >= len(s.hits) {
		return fmt.Errorf("search result %d of %d", s.sel, len(s.hits))
	}
	for _, p := range leaves {
		if len(p.tabs) > 0 && (p.active < 0 || p.active >= len(p.tabs)) {
			return fmt.Errorf("active tab %d of %d", p.active, len(p.tabs))
		}
		for _, v := range p.tabs {
			if v.Doc == nil {
				continue
			}
			for _, q := range []Pos{v.Pos, v.Anchor} {
				if q.Line < 0 || q.Line >= len(v.Doc.Buf.Lines) || q.Col < 0 || q.Col > len(v.line(q.Line)) {
					return fmt.Errorf("cursor %v outside %s", q, v.Name())
				}
			}
			if n := v.Doc.hl; n != nil && n.doc.Len() != len(v.Doc.Buf.Lines) {
				return fmt.Errorf("highlighter has %d lines, buffer %d", n.doc.Len(), len(v.Doc.Buf.Lines))
			}
			if !slices.Contains(v.Doc.views, v) {
				return fmt.Errorf("view missing from its document")
			}
		}
	}
	return nil
}

func TestRandomInput(t *testing.T) {
	rounds, steps := 12, 2500
	if testing.Short() {
		rounds = 2
	}
	keys := []tcell.Key{
		tcell.KeyUp, tcell.KeyDown, tcell.KeyLeft, tcell.KeyRight, tcell.KeyHome, tcell.KeyEnd, tcell.KeyPgUp, tcell.KeyPgDn,
		tcell.KeyEnter, tcell.KeyEscape, tcell.KeyTab, tcell.KeyBacktab, tcell.KeyBackspace, tcell.KeyDelete, tcell.KeyF1, tcell.KeyF2, tcell.KeyF3, tcell.KeyF4, tcell.KeyF8, tcell.KeyF9, tcell.KeyF12,
	}
	mods := []tcell.ModMask{0, 0, 0, tcell.ModShift, tcell.ModCtrl, tcell.ModAlt, tcell.ModCtrl | tcell.ModShift}
	const ctrls = "abcefghijklmnopqrstuvwxyz\\]/_  " // no Ctrl+D, which ends cat too often
	chars := []rune("ab {}()[]\"'<>;:*#=日é👍\u0301sdokrqynefm")
	for round := range rounds {
		seed := time.Now().UnixNano() + int64(round)
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewSource(seed))
			a, scr, dir := testApp(t, 110, 34)
			useFakeServer(t, a)
			settings.SmoothScroll = r.Intn(2) == 0
			a.openPath(filepath.Join(dir, "a.c"))
			step := 0
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("seed %d step %d", seed, step)
					panic(p)
				}
			}()
			for ; step < steps; step++ {
				switch n := r.Intn(100); {
				case n < 35:
					press(a, tcell.KeyRune, string(chars[r.Intn(len(chars))]), 0)
				case n < 60:
					press(a, keys[r.Intn(len(keys))], "", mods[r.Intn(len(mods))])
				case n < 75:
					ctrl(a, string(ctrls[r.Intn(len(ctrls))]))
				case n < 96:
					btn := []tcell.ButtonMask{tcell.ButtonPrimary, tcell.ButtonPrimary, tcell.ButtonPrimary, tcell.ButtonNone, tcell.ButtonNone, tcell.ButtonMiddle, tcell.WheelUp, tcell.WheelDown, tcell.ButtonSecondary, tcell.WheelRight}[r.Intn(10)]
					a.handle(tcell.NewEventMouse(r.Intn(scr.w), r.Intn(scr.h), btn, mods[r.Intn(len(mods))]))
				case n < 97:
					scr.w, scr.h = 5+r.Intn(130), 3+r.Intn(40)
					a.handle(tcell.NewEventResize(scr.w, scr.h))
				case n < 98:
					a.handle(tcell.NewEventPaste(true))
					typeText(a, "p{\n\tq日\n}\n")
					a.handle(tcell.NewEventPaste(false))
				default:
					a.checkDisk()
				}
				for more := true; more; {
					select {
					case f := <-a.post:
						f()
					default:
						more = false
					}
				}
				a.quit = false
				a.syncDocs(false)
				if r.Intn(3) == 0 {
					a.draw()
				}
				if scr.bare {
					t.Fatalf("seed %d step %d: cell without a theme background", seed, step)
				}
				if err := check(a); err != nil {
					t.Fatalf("seed %d step %d: %v", seed, step, err)
				}
			}
			a.setMode(modeNone)
			a.openPath(filepath.Join(dir, "a.c"))
			a.syncDocs(true)
			checkServerText(t, a)
		})
	}
}
