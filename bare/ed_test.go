package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for in, want := range map[string]Key{
		"a":                        {Text: "a"},
		"é":                        {Text: "é"},
		"\x13":                     {Name: "ctrl+s"},
		"\r":                       {Name: "enter"},
		"\x7f":                     {Name: "backspace"},
		"\x08":                     {Name: "ctrl+backspace"},
		"\x1b[A":                   {Name: "up"},
		"\x1bOB":                   {Name: "down"},
		"\x1b[1;2D":                {Name: "shift+left"},
		"\x1b[1;6C":                {Name: "ctrl+shift+right"},
		"\x1b[5;5~":                {Name: "ctrl+pgup"},
		"\x1b[3~":                  {Name: "delete"},
		"\x1b[3;5~":                {Name: "ctrl+delete"},
		"\x1bOR":                   {Name: "f3"},
		"\x1b[1;2R":                {Name: "shift+f3"},
		"\x1b[13;2~":               {Name: "shift+f3"},
		"\x1b[Z":                   {Name: "shift+tab"},
		"\x1bx":                    {Name: "alt+x"},
		"\x1b[99;5u":               {Name: "ctrl+c"},
		"\x1b[200~a\r\nb\x1b[201~": {Name: "paste", Text: "a\nb"},
	} {
		if k, n := parse([]byte(in)); k != want || n != len(in) {
			t.Errorf("%q: got %+v after %d bytes, want %+v", in, k, n, want)
		}
	}
	for _, in := range []string{"\x1b", "\x1b[", "\x1b[1;", "\xc3", "\x1b[200~abc", "\x1bO"} {
		if _, n := parse([]byte(in)); n != 0 {
			t.Errorf("%q: took %d bytes of an unfinished key", in, n)
		}
	}
	if k, _ := giveUp([]byte("\x1b")); k.Name != "esc" {
		t.Errorf("a lone Esc gave %+v", k)
	}
}

// Keys split over several reads arrive whole.
func TestFeed(t *testing.T) {
	e := newEd()
	rest := feed(e, []byte("ab\x1b["), false)
	rest = feed(e, append(rest, "D!\xc3"...), false)
	rest = feed(e, append(rest, "\xa9"...), false)
	if got := e.doc().buf.String(); got != "a!éb" || len(rest) != 0 {
		t.Fatalf("%q, %d bytes left", got, len(rest))
	}
}

// press sends keys: names in one argument are separated by spaces, and an
// argument starting with a quote is typed as text.
func press(e *Ed, keys ...string) {
	for _, k := range keys {
		if text, ok := strings.CutPrefix(k, "'"); ok {
			for _, r := range text {
				e.key(Key{Text: string(r)})
			}
			continue
		}
		for _, name := range strings.Fields(k) {
			e.key(Key{Name: name})
		}
	}
}

func text(e *Ed) string { return e.doc().buf.String() }

func check(t *testing.T, e *Ed, want string) {
	t.Helper()
	if got := text(e); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTyping(t *testing.T) {
	e := newEd()
	press(e, "'if x {", "enter tab", "'y()", "enter", "'}")
	check(t, e, "if x {\n\ty()\n\t}")
	press(e, "home shift+tab")
	check(t, e, "if x {\n\ty()\n}")
	press(e, "ctrl+z")
	check(t, e, "if x {\n\ty()\n\t}")
	press(e, "ctrl+y ctrl+a tab")
	check(t, e, "\tif x {\n\t\ty()\n\t}")
	press(e, "shift+tab esc ctrl+home ctrl+right ctrl+right ctrl+backspace")
	check(t, e, "if  {\n\ty()\n}")
	press(e, "ctrl+a", "'é", "left delete backspace")
	check(t, e, "")
}

func TestSpaces(t *testing.T) {
	e := newEd()
	e.doc().buf = NewBuffer("def f():\n    pass")
	press(e, "ctrl+end enter", "'x", "enter tab backspace backspace", "'y")
	check(t, e, "def f():\n    pass\n    x\ny")
	press(e, "up end", "'é", "tab", "'z")
	check(t, e, "def f():\n    pass\n    xé  z\ny")
}

func TestSelectCopyPaste(t *testing.T) {
	e := newEd()
	press(e, "'one two", "enter", "'three", "ctrl+home shift+end ctrl+c end ctrl+v")
	check(t, e, "one twoone two\nthree")
	press(e, "ctrl+x") // no selection: the line
	check(t, e, "three")
	if e.clip != "one twoone two\n" || !strings.HasPrefix(e.osc, "\x1b]52;c;") {
		t.Fatalf("clip %q, osc %q", e.clip, e.osc)
	}
	press(e, "ctrl+v ctrl+v ctrl+z")
	check(t, e, "one twoone two\nthree")
	e.key(Key{Name: "paste", Text: "a\nb"})
	check(t, e, "one twoone two\na\nbthree")
	press(e, "shift+up shift+up left", "'X")
	check(t, e, "oXne twoone two\na\nbthree")
}

func TestFindReplace(t *testing.T) {
	e := newEd()
	e.doc().buf = NewBuffer("Foo foo\nbar FOO\nİ foo")
	press(e, "ctrl+f", "'foo")
	d := e.doc()
	if a, b := d.sel(); a != (Pos{0, 0}) || b != (Pos{0, 3}) {
		t.Fatalf("selected %v..%v", a, b)
	}
	press(e, "enter f3 f3 f3")
	if a, _ := d.sel(); a != (Pos{2, 3}) {
		t.Fatalf("third f3 at %v", a)
	}
	press(e, "f3 shift+f3 shift+f3")
	if a, _ := d.sel(); a != (Pos{1, 4}) {
		t.Fatalf("back at %v", a)
	}
	press(e, "ctrl+f ctrl+backspace", "'Fooo")
	if e.hint != "Not found" {
		t.Fatalf("hint %q", e.hint)
	}
	press(e, "backspace")
	if a, _ := d.sel(); a != (Pos{0, 0}) { // case counts now; wraps around
		t.Fatalf("Foo at %v", a)
	}
	press(e, "esc")
	if a, _ := d.sel(); a != (Pos{1, 4}) {
		t.Fatalf("Esc went to %v", a)
	}
	press(e, "ctrl+r ctrl+backspace", "'foo", "enter", "'x", "enter")
	check(t, e, "Foo x\nbar FOO\nİ x")
	if e.msg != "Replaced 2" {
		t.Fatal(e.msg)
	}
	press(e, "ctrl+z")
	check(t, e, "Foo foo\nbar FOO\nİ foo")
	press(e, "ctrl+g", "'2", "enter")
	if d.pos != (Pos{1, 0}) {
		t.Fatalf("line 2 is %v", d.pos)
	}
}

func TestFiles(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	os.WriteFile("main.go", []byte("package main\r\n\r\nfunc main() {}\r\n"), 0o640)
	os.WriteFile("make.sh", []byte("#!/bin/sh\n"), 0o755)
	e := newEd()
	e.open("main.go:3:6")
	if d := e.doc(); len(e.docs) != 1 || d.pos != (Pos{2, 5}) || !d.crlf || d.name() != "main.go" {
		t.Fatalf("%d files, at %v", len(e.docs), e.doc().pos)
	}
	press(e, "'X", "ctrl+s")
	if got, _ := os.ReadFile("main.go"); string(got) != "package main\r\n\r\nfunc Xmain() {}\r\n" {
		t.Fatalf("%q, %s", got, e.msg)
	}
	if st, _ := os.Stat("main.go"); st.Mode().Perm() != 0o640 {
		t.Fatalf("mode became %v", st.Mode())
	}

	// Tab completes; a second file opens beside the first.
	press(e, "ctrl+o", "'ma", "tab")
	if e.prompt.text != "ma" || e.hint != "main.go  make.sh" {
		t.Fatalf("%q, %q", e.prompt.text, e.hint)
	}
	press(e, "'k", "tab enter")
	if len(e.docs) != 2 || e.doc().name() != "make.sh" {
		t.Fatalf("%d files, %s", len(e.docs), e.doc().name())
	}
	press(e, "ctrl+pgdn")
	if e.doc().name() != "main.go" {
		t.Fatal("did not go around")
	}

	// Another program rewrites the file: unchanged text follows it.
	os.WriteFile("main.go", []byte("package main\n\nfunc main() {\n}\n"), 0o640)
	e.tick()
	check(t, e, "package main\n\nfunc main() {\n}\n")
	// Changed text does not, and saving asks first.
	press(e, "'Y")
	os.WriteFile("main.go", []byte("gone"), 0o640)
	e.tick()
	if !strings.Contains(e.msg, "changed on disk") {
		t.Fatal(e.msg)
	}
	press(e, "ctrl+s", "'n")
	if got, _ := os.ReadFile("main.go"); string(got) != "gone" {
		t.Fatalf("overwrote without asking: %q", got)
	}

	// Quitting asks about each changed file; a new one needs a name.
	press(e, "ctrl+o", "'sub/dir/new.txt", "enter", "'hi") // saving makes the folders
	press(e, "ctrl+q", "'y", "'y")                         // save main.go, over the change on disk
	if e.quit || e.prompt == nil {
		t.Fatal("quit with a changed file")
	}
	press(e, "'y")
	if got, _ := os.ReadFile(filepath.Join("sub", "dir", "new.txt")); string(got) != "hi\n" || !e.quit {
		t.Fatalf("%q, quit %v, %s", got, e.quit, e.msg)
	}
	if got, _ := os.ReadFile("main.go"); !strings.Contains(string(got), "func mYain") {
		t.Fatalf("%q", got)
	}
}

func TestSaveAs(t *testing.T) {
	t.Chdir(t.TempDir())
	os.WriteFile("old", []byte("old\n"), 0o666)
	e := newEd()
	press(e, "'new", "ctrl+w", "'y", "'old", "enter", "'n")
	if got, _ := os.ReadFile("old"); string(got) != "old\n" || len(e.docs) != 1 || text(e) != "new" {
		t.Fatalf("%q", got)
	}
	press(e, "ctrl+w", "'y", "'fresh", "enter")
	if got, _ := os.ReadFile("fresh"); string(got) != "new\n" || text(e) != "" {
		t.Fatalf("%q, %q", got, text(e))
	}
	press(e, "'x", "ctrl+w", "'n")
	check(t, e, "")
}

func TestFrame(t *testing.T) {
	e := newEd()
	e.w, e.h, e.numbers = 12, 5, false
	e.doc().buf = NewBuffer("\tab\n日本語 text that is long\nx\ny\nz")
	rows, cx, cy := e.frame()
	if len(rows) != 5 || rows[0] != "    ab" || rows[1] != "日本語 text " || cx != 0 || cy != 0 {
		t.Fatalf("%q at %d,%d", rows, cx, cy)
	}
	if rows[3] != reverse+" Untitl 1,1 " || rows[4] != "" {
		t.Fatalf("%q", rows[3:])
	}
	press(e, "right shift+down")
	rows, cx, cy = e.frame()
	if rows[0] != "    "+reverse+"ab " || rows[1] != reverse+"日本"+plain+"語 text " || cx != 4 || cy != 1 {
		t.Fatalf("%q at %d,%d", rows, cx, cy)
	}
	press(e, "end")
	rows, cx, _ = e.frame()
	if rows[1] != "hat is long" || rows[0] != "" || cx != 11 {
		t.Fatalf("%q at %d", rows, cx)
	}
	press(e, "pgdn pgdn")
	if rows, _, cy = e.frame(); rows[0] != "x" || cy != 2 {
		t.Fatalf("%q at %d", rows, cy)
	}
	press(e, "f1")
	if rows, _, _ = e.frame(); rows[0] != "Files" {
		t.Fatalf("%q", rows)
	}
	press(e, "esc ctrl+g", "'12345678901234")
	if rows, cx, cy = e.frame(); rows[4] != "45678901234" || cx != 11 || cy != 4 {
		t.Fatalf("%q at %d,%d", rows[4], cx, cy)
	}
}

func TestNumbers(t *testing.T) {
	e := newEd()
	e.w, e.h = 12, 5
	e.doc().buf = NewBuffer(strings.Repeat("abcdefghijkl\n", 11))
	press(e, "down end")
	rows, cx, cy := e.frame()
	if rows[1] != faint+" 2"+normal+" efghijkl" || cx != 11 || cy != 1 {
		t.Fatalf("%q at %d,%d", rows, cx, cy)
	}
	press(e, "ctrl+l")
	if rows, _, _ = e.frame(); rows[1] != "efghijkl" {
		t.Fatalf("%q", rows)
	}
}

// wait lets the running command finish, as the event loop would.
func wait(e *Ed) { e.tracked(<-e.results) }

func TestRun(t *testing.T) {
	t.Chdir(t.TempDir())
	os.WriteFile("a.go", []byte("package a\n\nvar needle = 1\n"), 0o666)
	os.WriteFile("b.go", []byte("package a\n// needle\n\tneedle++\n"), 0o666)
	e := newEd()
	e.open("a.go")
	press(e, "f4") // nothing was run yet
	press(e, "ctrl+e", "'grep -n needle a.go b.go; echo a.go; echo ./b.go:3:2: oops; exit 3", "enter")
	if e.job == nil {
		t.Fatal(e.msg)
	}
	press(e, "'ignored while it runs")
	wait(e)
	want := "$ grep -n needle a.go b.go; echo a.go; echo ./b.go:3:2: oops; exit 3\n" +
		"a.go:3:var needle = 1\nb.go:2:// needle\nb.go:3:\tneedle++\na.go\n./b.go:3:2: oops\n[exit status 3]\n"
	if e.doc() != e.out || e.doc().name() != "[output]" || text(e) != want || e.doc().buf.Dirty() {
		t.Fatalf("%s: %q", e.doc().name(), text(e))
	}
	at := func(name string, pos Pos) {
		t.Helper()
		if d := e.doc(); d.name() != name || d.pos != pos {
			t.Fatalf("at %s %v, want %s %v (%s)", d.name(), d.pos, name, pos, e.msg)
		}
	}
	press(e, "f4")
	at("a.go", Pos{2, 0})
	press(e, "f4 f4")
	at("b.go", Pos{2, 0})
	press(e, "f4") // a name without a line number opens the file where it was
	at("a.go", Pos{2, 0})
	press(e, "f4")
	at("b.go", Pos{2, 1})
	if e.msg != "./b.go:3:2: oops" {
		t.Fatal(e.msg)
	}
	press(e, "f4")
	at("b.go", Pos{2, 1})
	press(e, "shift+f4 shift+f4 shift+f4")
	at("b.go", Pos{1, 0})
	press(e, "ctrl+t")
	at("a.go", Pos{2, 0})
	press(e, "ctrl+t")
	at("b.go", Pos{1, 0})

	// Enter in the output goes to that line's place.
	press(e, "ctrl+p down down enter ctrl+home down enter")
	at("a.go", Pos{2, 0})

	// % is the file's name; Enter alone runs the last command again.
	press(e, "ctrl+e", "'wc -l < %", "enter")
	wait(e)
	if got := strings.TrimSpace(strings.Join(e.out.buf.Lines[1:], "")); got != "3" || len(e.docs) != 3 {
		t.Fatalf("%q, %d files", text(e), len(e.docs))
	}
	press(e, "ctrl+t ctrl+e up up")
	if !strings.HasPrefix(e.prompt.text, "grep") {
		t.Fatal(e.prompt.text)
	}
	press(e, "down down enter")
	wait(e)
	if e.out.buf.Lines[0] != "$ wc -l < a.go" {
		t.Fatal(e.out.buf.Lines[0])
	}

	// Even a single place is only shown; F4 goes there.
	press(e, "ctrl+e", "'grep -n ++ *.go", "enter")
	wait(e)
	if e.doc() != e.out || !strings.HasPrefix(e.msg, "1 to go to") {
		t.Fatalf("%s, %s", e.doc().name(), e.msg)
	}
	press(e, "f4")
	at("b.go", Pos{2, 0})
	press(e, "ctrl+o", "'a.go", "enter ctrl+p down down enter")

	// The output can be edited, here to drop places, and is never asked about.
	press(e, "ctrl+\\", "'grep -v b.go", "enter")
	wait(e)
	if press(e, "ctrl+q"); !e.quit {
		t.Fatalf("asked about %q", text(e))
	}
	e.quit = false

	// Nothing printed: only a message. Esc stops a command.
	press(e, "ctrl+t ctrl+e", "'true", "enter")
	wait(e)
	if e.doc().name() != "a.go" || e.msg != "true: done, printed nothing" {
		t.Fatalf("%s, %s", e.doc().name(), e.msg)
	}
	press(e, "ctrl+e", "'sleep 30", "enter esc")
	wait(e)
	if e.msg != "sleep 30: signal: terminated" {
		t.Fatal(e.msg)
	}
}

func TestPipe(t *testing.T) {
	e := newEd()
	e.doc().buf = NewBuffer("head\nc\nb\na\ntail")
	press(e, "down shift+down shift+down shift+down ctrl+\\", "'sort", "enter")
	wait(e)
	check(t, e, "head\na\nb\nc\ntail")
	press(e, "esc ctrl+\\", "'tr a-z A-Z", "enter")
	wait(e)
	check(t, e, "HEAD\nA\nB\nC\nTAIL")
	press(e, "ctrl+\\", "'echo broken >&2; exit 1", "enter")
	wait(e)
	if check(t, e, "HEAD\nA\nB\nC\nTAIL"); !strings.HasSuffix(e.msg, ": broken") {
		t.Fatal(e.msg)
	}
	press(e, "ctrl+z ctrl+z")
	check(t, e, "head\nc\nb\na\ntail")
}

func TestList(t *testing.T) {
	t.Chdir(t.TempDir())
	e := newEd()
	e.w, e.h = 30, 6
	for _, f := range []string{"a", "b", "c"} {
		os.WriteFile(f, []byte(f+"\n"), 0o666)
		e.open(f)
		press(e, "'x")
	}
	press(e, "ctrl+p up")
	rows, _, cy := e.frame()
	if rows[0] != "a*" || rows[1] != reverse+"b*"+plain || rows[2] != "c*" || cy != 1 {
		t.Fatalf("%q at %d", rows, cy)
	}
	press(e, "ctrl+s")
	if got, _ := os.ReadFile("b"); string(got) != "xb\n" || e.mode != modeList {
		t.Fatalf("%q", got)
	}
	if rows, _, _ = e.frame(); rows[1] != reverse+"b"+plain {
		t.Fatalf("%q", rows)
	}
	press(e, "ctrl+w") // b is saved: gone at once, and c stays the current file
	if len(e.docs) != 2 || e.doc().name() != "c" || e.listAt != 1 {
		t.Fatalf("%d files, in %s, list at %d", len(e.docs), e.doc().name(), e.listAt)
	}
	press(e, "ctrl+w") // c has changes: asks, Esc keeps it
	if e.prompt == nil {
		t.Fatal("closed changes without asking")
	}
	press(e, "esc ctrl+w", "'n")
	if len(e.docs) != 1 || e.doc().name() != "a" || e.mode != modeList {
		t.Fatalf("%d files, in %s", len(e.docs), e.doc().name())
	}
	if got, _ := os.ReadFile("c"); string(got) != "c\n" {
		t.Fatalf("%q", got)
	}
	press(e, "ctrl+w", "'y") // the last one: saved, and an empty file takes its place
	if got, _ := os.ReadFile("a"); string(got) != "xa\n" || len(e.docs) != 1 || e.doc().name() != "Untitled" {
		t.Fatalf("%q, %s", got, e.doc().name())
	}
	press(e, "esc")
	if e.mode != modeEdit {
		t.Fatal("still in the list")
	}
}
