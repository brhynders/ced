package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
)

func TestReplaceText(t *testing.T) {
	for _, c := range []struct {
		q, with, text, want string
		word, reg           bool
	}{
		{"foo", "bar", "foo xfoo FOO\r\nno\r\nfoo", "bar xbar bar\r\nno\r\nbar", false, false},
		{"foo", "$1\\n", "foo", "$1\\n", false, false},
		{"foo", "", "a foo b\n", "a  b\n", true, false},
		{"foo", "x", "foo foobar", "x foobar", true, false},
		{"a", "aa", "aaa", "aaaaaa", false, false},
		{`(\w+)=(\w+)`, "$2_x=$1$$", "a=b c=d", "b_x=a$ d_x=c$", false, true},
		{`\d+`, "<$&>", "12 a 3", "<12> a <3>", false, true},
		{`(b)`, "$1x", "abc", "abxc", false, true},
		{`,\s*`, ",\\n\\t", "a, b\r\nx\r\n", "a,\r\n\tb\r\nx\r\n", false, true},
		{`^`, "x", "a", "a", false, true},
		{"é", "e", "éé\xff", "ee\xff", false, false},
		{"x", "y", strings.Repeat("x", 3000), strings.Repeat("y", 3000), false, false},
	} {
		m, err := newMatcher(c.q, false, c.word, c.reg)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := m.replaceText(c.text, m.file(t.Context(), "f", []byte(c.text)), c.with)
		if err != nil || got != c.want {
			t.Errorf("%q -> %q: got %.60q, want %.60q (%v)", c.q, c.with, got, c.want, err)
		}
	}
}

func TestReplaceInProject(t *testing.T) {
	a, scr, dir := testApp(t, 120, 34)
	orig := map[string]string{
		"p/closed.txt": "old one\r\nkeep\r\nold two old\r\n", "p/mixed.txt": "old\r\nold\nend", "p/clean.txt": "x old\n",
		"p/dirty.txt": "old\n", "p/skip.txt": "old\nold\n", "p/moved.txt": "old\n", "p/run.sh": "old\n",
	}
	for f, s := range orig {
		writeFiles(t, dir, f, s)
	}
	_ = os.Chmod(filepath.Join(dir, "p/run.sh"), 0o755)
	disk := func(f string) string {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		return string(b)
	}
	a.openPath(filepath.Join(dir, "p/dirty.txt"))
	typeText(a, "mine ")
	a.openPath(filepath.Join(dir, "p/clean.txt"))
	clean := a.cur()

	press(a, tcell.KeyRune, "s", tcell.ModAlt)
	typeText(a, "old")
	pump(t, a, a.search.idle)
	press(a, tcell.KeyTab, "", 0)
	typeText(a, "new")
	a.draw()
	if !strings.Contains(scr.text(), "oldnew two oldnew") {
		t.Fatal("no preview:\n" + scr.text())
	}
	for i, h := range a.search.hits { // leave out a file
		if h.path == "p/skip.txt" {
			a.search.move(i)
		}
	}
	press(a, tcell.KeyDelete, "", tcell.ModShift)
	writeFiles(t, dir, "p/moved.txt", "something else\nold\n") // since the search
	press(a, tcell.KeyEnter, "", 0)
	a.draw()
	if !strings.Contains(scr.text(), "Replace the matches in 8 lines in 6 files?") || disk("p/closed.txt") != orig["p/closed.txt"] {
		t.Fatal(scr.text())
	}
	typeText(a, "n")
	if a.search.asking || a.replacing || a.input != "new" {
		t.Fatal("n should only cancel")
	}
	press(a, tcell.KeyEnter, "", 0)
	typeText(a, "y")
	pump(t, a, func() bool { return !a.replacing && a.search.idle() })
	for f, want := range map[string]string{
		"p/closed.txt": "new one\r\nkeep\r\nnew two new\r\n", "p/mixed.txt": "new\r\nnew\nend", "p/clean.txt": "x new\n",
		"p/dirty.txt": "old\n", "p/skip.txt": "old\nold\n", "p/moved.txt": "something else\nold\n", "p/run.sh": "new\n",
	} {
		if got := disk(f); got != want {
			t.Errorf("%s: %q", f, got)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, "p/run.sh")); st.Mode().Perm() != 0o755 {
		t.Error("lost the file mode")
	}
	_, _, dirty := a.findView(filepath.Join(dir, "p/dirty.txt"))
	if s := dirty.Doc.Buf.String(); s != "mine new\n" || !dirty.Doc.Buf.Dirty() || clean.Doc.Buf.Dirty() {
		t.Errorf("%q %v", s, clean.Doc.Buf.Dirty())
	}
	for _, s := range []string{"Replaced 8 matches in 5 files", "1 with unsaved edits not saved", "1 left alone (p/moved.txt: changed since"} {
		if !strings.Contains(a.search.note, s) {
			t.Errorf("%q lacks %q", a.search.note, s)
		}
	}

	// Undo restores all but what was changed after that.
	writeFiles(t, dir, "p/run.sh", "new and edited\n")
	ctrl(a, "z")
	pump(t, a, a.search.idle)
	for f, want := range orig {
		if f == "p/run.sh" {
			want = "new and edited\n"
		} else if f == "p/moved.txt" {
			want = "something else\nold\n"
		}
		if got := disk(f); got != want {
			t.Errorf("after undo, %s: %q", f, got)
		}
	}
	if s := dirty.Doc.Buf.String(); s != "mine old\n" {
		t.Errorf("%q", s)
	}
	if !strings.Contains(a.search.note, "in 4 files; 1 changed since") {
		t.Error(a.search.note)
	}
	// In an open file the editor's own undo works as well.
	if clean.Doc.Buf.String() != "x old\n" {
		t.Error(clean.Doc.Buf.String())
	}
	// Single lines can be left out too, and a second Ctrl+Z does nothing.
	ctrl(a, "z")
	a.search.move(0)
	n := len(a.search.hits)
	if press(a, tcell.KeyDelete, "", 0); len(a.search.hits) != n-1 || a.search.hits[0].path != "p/clean.txt" && a.search.hits[0].path != "p/closed.txt" {
		t.Error(found1(&a.search))
	}
}
