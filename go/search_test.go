package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
)

func writeFiles(t testing.TB, dir string, files ...string) {
	t.Helper()
	for i := 0; i < len(files); i += 2 {
		p := filepath.Join(dir, files[i])
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(files[i+1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func (s *Search) idle() bool { return !s.running && !s.replace }

func found1(s *Search) (out []string) {
	for _, h := range s.hits {
		out = append(out, fmt.Sprintf("%s:%d:%d", h.path, h.line+1, h.col+1))
	}
	return out
}

func TestMatcher(t *testing.T) {
	text := "Foo foo_bar\nfoo.bar\r\n\nxfoo FOO\nno\nÉfoo é\nfoo"
	for _, c := range []struct {
		q               string
		caseOn, word, r bool
		want            string
	}{
		{"foo", false, false, false, "1:0,4 2:0 4:1,5 6:2 7:0"},
		{"foo", true, false, false, "1:4 2:0 4:1 6:2 7:0"},
		{"Foo", false, false, false, "1:0"},
		{"foo", false, true, false, "1:0 2:0 4:5 7:0"},
		{".bar", false, true, false, "2:3"},
		{"foo.bar", false, false, true, "1:4 2:0"},
		{"foo$", false, false, true, "4:5 7:0"},
		{"bar$", false, false, true, "1:8 2:4"},
		{"^foo", true, false, true, "2:0 7:0"},
		{`\Afoo\b`, false, false, true, "1:0 2:0 7:0"},
		{`\S+`, false, true, true, "1:0,4 2:0 4:0,5 5:0 6:0,6 7:0"},
		{"x*", false, false, true, "4:0"},
		{`f\w+_`, false, false, true, "1:4"},
		{"é", false, false, false, "6:6"},
		{"o\r", false, false, false, ""},
	} {
		m, err := newMatcher(c.q, c.caseOn, c.word, c.r)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range m.file(context.Background(), "f", []byte(text)) {
			var at []string
			for _, r := range h.at {
				at = append(at, fmt.Sprint(r[0]))
			}
			got = append(got, fmt.Sprintf("%d:%s", h.line+1, strings.Join(at, ",")))
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%q %v %v %v: got %s, want %s", c.q, c.caseOn, c.word, c.r, s, c.want)
		}
	}
	// Plain text takes shortcuts, so compare with the regex path.
	big := strings.Repeat("abc\n\nxabcabc\nAbC\r\nnothing here\n", 50)
	for _, q := range []string{"abc", "c", "nothing", "zzz", "AbC"} {
		plain, _ := newMatcher(q, false, false, false)
		re, _ := newMatcher(regexp.QuoteMeta(q), false, false, true)
		x, y := plain.file(context.Background(), "f", []byte(big)), re.file(context.Background(), "f", []byte(big))
		if fmt.Sprint(x) != fmt.Sprint(y) {
			t.Errorf("%s: %d and %d hits", q, len(x), len(y))
		}
	}
	long := strings.Repeat("é", 5000) + "needle" + strings.Repeat("日", 5000)
	m, _ := newMatcher("needle", false, false, false)
	if h := m.file(context.Background(), "f", []byte(long)); len(h) != 1 || h[0].col != 10000 || h[0].text[h[0].at[0][0]:h[0].at[0][1]] != "needle" || len(h[0].text) > maxHitText {
		t.Fatalf("%+v", h)
	}
}

func TestSearchPanel(t *testing.T) {
	a, scr, dir := testApp(t, 110, 34)
	writeFiles(t, dir, "src/one.go", "package one\n\n\tvar Needle = 1 // needle\n", "src/two.txt", "a\nneedle\nb\nneedle 2\n",
		"bin.dat", "needle\x00", "late.dat", strings.Repeat("x", 9000)+"needle\x00")
	_ = os.Symlink(filepath.Join(dir, "src/two.txt"), filepath.Join(dir, "link.txt"))
	a.openPath(filepath.Join(dir, "a.c"))
	press(a, tcell.KeyRune, "s", tcell.ModAlt)
	typeText(a, "needle")
	pump(t, a, a.search.idle)
	want := []string{"src/one.go:3:6", "src/two.txt:2:1", "src/two.txt:4:1"}
	if got := found1(&a.search); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	for _, s := range []string{"one.go  src", "3  var Needle = 1 // needle", "3 lines in 2 files"} {
		if !strings.Contains(scr.text(), s) {
			t.Fatalf("no %q:\n%s", s, scr.text())
		}
	}
	press(a, tcell.KeyDown, "", 0)
	press(a, tcell.KeyEnter, "", 0)
	v := a.cur()
	if from, to := v.Sel(); v.Name() != "two.txt" || from != (Pos{1, 0}) || to != (Pos{1, 6}) {
		t.Fatal(v.Name(), from, to)
	}
	// Lines that moved are still found, then the walk goes on and stops.
	v.Goto(Pos{}, false)
	typeText(a, "new\nnew\n")
	press(a, tcell.KeyF4, "", 0)
	if from, _ := a.cur().Sel(); from != (Pos{5, 0}) {
		t.Fatal(from, a.msg)
	}
	if press(a, tcell.KeyF4, "", 0); !strings.Contains(a.msg, "last") {
		t.Fatal(a.msg)
	}
	press(a, tcell.KeyF4, "", tcell.ModShift)
	if from, _ := a.cur().Sel(); from != (Pos{3, 0}) {
		t.Fatal(from, a.msg)
	}
	press(a, tcell.KeyRune, ",", tcell.ModAlt)
	// Unsaved text is what gets searched; reopening keeps the place.
	a.cur().Goto(Pos{0, 0}, false)
	typeText(a, "needle!")
	press(a, tcell.KeyRune, "s", tcell.ModAlt)
	pump(t, a, a.search.idle)
	if got := found1(&a.search); len(got) != 4 || got[1] != "src/two.txt:1:1" || a.search.sel == 0 {
		t.Fatal(got, a.search.sel)
	}
	// The old query is selected, so typing starts over.
	typeText(a, "return")
	if a.input != "return" {
		t.Fatal(a.input)
	}
	pump(t, a, a.search.idle)
	if n := len(a.search.hits); n != 3 {
		t.Fatal(found1(&a.search))
	}
	press(a, tcell.KeyRune, "r", tcell.ModAlt)
	typeText(a, "(")
	if a.search.err == nil || len(a.search.hits) != 0 {
		t.Fatal("bad regex")
	}
	a.draw()
	if !strings.Contains(scr.text(), "missing closing") {
		t.Fatal(scr.text())
	}
	typeText(a, `\w+`)
	press(a, tcell.KeyBackspace, "", tcell.ModCtrl)
	typeText(a, `ret\w+ \d$`)
	pump(t, a, a.search.idle)
	if got := found1(&a.search); !slices.Equal(got, []string{"b.py:3:9", "b.py:4:5"}) {
		t.Fatal(got)
	}
	// Mouse: toggles, a result, outside.
	click := func(x, y int) {
		a.handle(tcell.NewEventMouse(x, y, tcell.ButtonPrimary, 0))
		a.handle(tcell.NewEventMouse(x, y, tcell.ButtonNone, 0))
		a.draw()
	}
	if click(a.search.after-3, a.search.y+1); a.search.reg {
		t.Fatal("the toggle wasn't clicked")
	}
	press(a, tcell.KeyBackspace, "", tcell.ModCtrl)
	typeText(a, "return")
	pump(t, a, a.search.idle)
	if click(20, a.search.y+3); a.mode != modeNone || a.cur().Name() != "a.c" {
		t.Fatal("click on a file name", a.mode)
	}
	press(a, tcell.KeyRune, "s", tcell.ModAlt)
	a.draw()
	if click(0, 33); a.mode != modeNone {
		t.Fatal("click outside")
	}
	if press(a, tcell.KeyF4, "", 0); !strings.Contains(a.msg, "Still") {
		t.Fatal(a.msg)
	}
	pump(t, a, a.search.idle)
	// A deleted file must not come back as a new one.
	_ = os.Remove(filepath.Join(dir, "b.py"))
	if press(a, tcell.KeyF4, "", 0); !strings.Contains(a.msg, "gone") {
		t.Fatal(a.msg)
	}
	// Twice Ctrl+F: from the file to the project.
	ctrl(a, "f")
	a.input = ""
	typeText(a, "color")
	ctrl(a, "f")
	pump(t, a, a.search.idle)
	if a.mode != modeSearch || len(a.search.hits) != 1 {
		t.Fatal(a.mode, found1(&a.search))
	}
}

func TestSearchFilesAndOrder(t *testing.T) {
	a, _, dir := testApp(t, 110, 34)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skip(string(out))
		}
	}
	git("init", "-q")
	writeFiles(t, dir, ".gitignore", "out/\n*.log\n", "out/x.txt", "zz", "x.log", "zz", "kept.txt", "zz", ".hidden", "zz", "日 本.txt", "zz", "gone.txt", "zz",
		"inner/in.txt", "zz")
	git("add", "kept.txt", "gone.txt")
	_ = os.Remove(filepath.Join(dir, "gone.txt"))
	// A project's config must not get to run programs.
	git("config", "core.fsmonitor", "touch "+filepath.Join(dir, "ran"))
	cmd := exec.Command("git", "init", "-q", filepath.Join(dir, "inner"))
	_ = cmd.Run()
	files, _ := projectFiles(dir)
	for f, want := range map[string]bool{"out/x.txt": false, "x.log": false, "kept.txt": true, ".hidden": true, "日 本.txt": true, "gone.txt": false, "inner/in.txt": true, ".git/HEAD": false, "ran": false} {
		if slices.Contains(files, f) != want {
			t.Errorf("%s: want %v in %q", f, want, files)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Fatal("ran the fsmonitor program")
	}
	// Opening an ignored folder by itself still searches it.
	if files, _ := projectFiles(filepath.Join(dir, "out")); !slices.Equal(files, []string{"x.txt"}) {
		t.Fatal(files)
	}

	var many []string
	for i := range 400 {
		many = append(many, fmt.Sprintf("many/%03d.txt", i), strings.Repeat("hay\nstraw\n", 1+i%20))
	}
	writeFiles(t, dir, many...)
	press(a, tcell.KeyRune, "s", tcell.ModAlt)
	for _, c := range "hay" { // each key restarts the search
		typeText(a, string(c))
		pump(t, a, func() bool { return true })
	}
	pump(t, a, a.search.idle)
	s := &a.search
	if len(s.hits) != 4200 || s.nfiles != 400 || s.more || !slices.IsSortedFunc(s.hits, func(x, y hit) int { return strings.Compare(x.path, y.path) }) {
		t.Fatal(len(s.hits), s.nfiles, s.more)
	}
	writeFiles(t, dir, "many/zzz.txt", strings.Repeat("hay\n", 3000))
	a.setMode(modeNone)
	a.openSearch()
	pump(t, a, s.idle)
	if len(s.hits) != maxHits || !s.more {
		t.Fatal(len(s.hits), s.more)
	}
}
