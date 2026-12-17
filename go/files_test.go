package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
)

func TestReindentOnPaste(t *testing.T) {
	a, _, dir := testApp(t, 100, 30)
	for i, c := range []struct{ name, file, text, paste, want string }{
		{"deeper block into function", "c", "int f() {\n    |\n}", "        if (x) {\n            y;\n        }\n", "int f() {\n    if (x) {\n        y;\n    }\n\n}"},
		{"column 0 inside braces", "c", "int f() {\n|\n}", "x;\ny;", "int f() {\n    x;\n    y;\n}"},
		{"copied from mid-line", "c", "int f() {\n    |\n}", "if (x) {\n            y;\n        }", "int f() {\n    if (x) {\n        y;\n    }\n}"},
		{"statements from mid-line", "c", "{\n    |\n}", "a;\n            b;\n            c;", "{\n    a;\n    b;\n    c;\n}"},
		{"after other text", "ts", "{\n    const x = |\n}", "foo({\n            a: 1,\n        });", "{\n    const x = foo({\n        a: 1,\n    });\n}"},
		{"tabs become spaces", "c", "{\n    |\n}", "if (x) {\n\ty;\n}", "{\n    if (x) {\n        y;\n    }\n}"},
		{"two spaces become tabs", "go", "func f() {\n\t|\n}", "if x {\n  y()\n  for {\n    z()\n  }\n}", "func f() {\n\tif x {\n\t\ty()\n\t\tfor {\n\t\t\tz()\n\t\t}\n\t}\n}"},
		{"whole line above", "c", "{\n    |a;\n    b;\n}", "        c;\n", "{\n    c;\n    a;\n    b;\n}"},
		{"closer returns", "c", "{\n    {\n        a;\n|", "    }\n}", "{\n    {\n        a;\n    }\n}"},
		{"doc comment stars", "ts", "{\n    |\n}", "/**\n * hi\n */\nf();", "{\n    /**\n     * hi\n     */\n    f();\n}"},
		{"template text stays", "ts", "{\n    |\n}", "const s = `\n  a\n b`;\nf();", "{\n    const s = `\n  a\n b`;\n    f();\n}"},
		{"python block moves whole", "py", "def f():\n    if a:\n        |", "if b:\n    c()\nelse:\n    d()", "def f():\n    if a:\n        if b:\n            c()\n        else:\n            d()"},
		{"python column 0 stays", "py", "def f():\n    pass\n\n|", "def g():\n    pass\n", "def f():\n    pass\n\ndef g():\n    pass\n"},
		{"python from mid-line", "py", "def f():\n    |", "if b:\n            c()\n        d()", "def f():\n    if b:\n        c()\n    d()"},
		{"blank lines get nothing", "c", "{\n    |\n}", "a;\n  \nb;", "{\n    a;\n\n    b;\n}"},
		{"markdown is left alone", "md", "x\n    |", "a\n  b", "x\n    a\n  b"},
		{"one word is left alone", "c", "{\n        |\n}", "word", "{\n        word\n}"},
		{"new file takes the style", "c", "|", "if (x) {\n\ty;\n}\n", "if (x) {\n\ty;\n}\n"},
		{"html", "html", "<body>\n    |\n</body>", "<ul>\n  <li>\n    a\n  </li>\n</ul>", "<body>\n    <ul>\n        <li>\n            a\n        </li>\n    </ul>\n</body>"},
	} {
		p := filepath.Join(dir, "p"+string(rune('a'+i))+"."+c.file)
		before, after, _ := strings.Cut(c.text, "|")
		_ = os.WriteFile(p, []byte(before+after), 0o644)
		a.openPath(p)
		v := a.cur()
		if !strings.Contains(c.text, "    ") && c.file != "go" {
			v.Doc.TabSize, v.Doc.Tabs = 4, false
		}
		v.Goto(advance(Pos{}, before), false)
		a.pasteText(v, c.paste)
		if got := v.Doc.Buf.String(); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		for v.Doc.Buf.Dirty() {
			v.Undo(false)
		}
		if got := v.Doc.Buf.String(); got != before+after {
			t.Errorf("%s: undo gave %q", c.name, got)
		}
	}
}

func TestPasteUndoAndFormat(t *testing.T) {
	a, _, _, v := lspApp(t)
	settings.FormatOnPaste = true
	was := v.Doc.Buf.String()
	v.Goto(Pos{2, 0}, false)
	a.pasteText(v, "  y;;\n  z;;\n")
	pump(t, a, func() bool { return v.line(2) == "\ty;" && v.line(3) == "\tz;" })
	if ctrl(a, "z"); v.line(2) != "  y;;" || v.line(3) != "  z;;" {
		t.Fatalf("one undo should give the raw paste, got %q", v.line(2))
	}
	if ctrl(a, "z"); v.Doc.Buf.String() != was {
		t.Fatal("second undo should remove the paste")
	}
	checkServerText(t, a)
}

func TestFormatOnSave(t *testing.T) {
	a, _, dir, v := lspApp(t)
	settings.FormatOnSave = true
	onDisk := func(s string) func() bool {
		return func() bool {
			b, _ := os.ReadFile(filepath.Join(dir, "a.c"))
			return strings.HasPrefix(string(b), s)
		}
	}
	if clang, _ := formatterFor(v.Doc.Lang, v.Doc.Path); clang != nil {
		t.Skip("clang-format would be used instead")
	}
	typeText(a, "a;;")
	ctrl(a, "s")
	pump(t, a, onDisk("a;int"))
	if !strings.HasSuffix(v.Doc.Buf.String(), "}\n") {
		t.Fatal("formatting dropped the final line break")
	}
	if v.Doc.Buf.Dirty() {
		t.Fatal("still unsaved")
	}
	// Leaving the tab while the formatter runs must not lose the save.
	v.Goto(Pos{}, false)
	typeText(a, "b;;")
	ctrl(a, "s")
	a.openPath(filepath.Join(dir, "b.py"))
	pump(t, a, onDisk("b;a;int"))
	// Saving everything on quit formats too.
	a.openPath(filepath.Join(dir, "a.c"))
	v.Goto(Pos{}, false)
	typeText(a, "c;;")
	ctrl(a, "q")
	typeText(a, "s")
	pump(t, a, func() bool { return a.quit })
	if !onDisk("c;b;a;int")() {
		t.Fatal("not formatted on quit")
	}
}

func TestStuckFormatterStillSaves(t *testing.T) {
	a, _, dir := testApp(t, 100, 30)
	useFakeServer(t, a)
	s := settings.Servers["fake"]
	s.Command[1] = "CED_FAKE_LSP=stuck"
	settings.FormatOnSave = true
	a.openPath(filepath.Join(dir, "a.c"))
	pump(t, a, func() bool { a.syncDocs(false); return len(a.clients) == 1 && a.clients[0].ready })
	typeText(a, "q")
	ctrl(a, "s")
	pump(t, a, func() bool { return strings.HasPrefix(a.msg, "Saved without formatting") })
	if a.cur().Doc.Buf.Dirty() {
		t.Fatal("not saved")
	}
}

func TestHideAndShowTerminals(t *testing.T) {
	a, scr, dir := testApp(t, 100, 30)
	a.openPath(filepath.Join(dir, "a.c"))
	a.draw()
	ctrl(a, "t")
	a.draw()
	term, pane := a.curTerm(), a.focus
	rect := [4]int{pane.x0, pane.y0, pane.x1, pane.y1}
	typeText(a, "hello\n")
	pump(t, a, func() bool { return strings.Count(scr.text(), "hello") == 2 })
	ctrl(a, "t")
	a.draw()
	if a.curTerm() != nil || strings.Contains(scr.text(), "hello") || a.focus.y1 != scr.h-2 {
		t.Fatal("not hidden:\n" + scr.text())
	}
	ctrl(a, "t")
	a.draw()
	if a.curTerm() != term || !strings.Contains(scr.text(), "hello") || rect != [4]int{a.focus.x0, a.focus.y0, a.focus.x1, a.focus.y1} {
		t.Fatal("not back as it was:\n" + scr.text())
	}
	press(a, tcell.KeyUp, "", tcell.ModAlt) // it also hides when the editor has focus
	if ctrl(a, "t"); len(a.panes.leaves()) != 1 {
		t.Fatal("not hidden from the editor")
	}
	ctrl(a, "w") // closing the last file must not bring down the layout
	a.draw()
	press(a, tcell.KeyF2, "", 0) // a new terminal joins the hidden ones
	a.draw()
	if len(a.focus.tabs) != 2 || a.focus.hidden {
		t.Fatal("F2 should show the panel")
	}
	ctrl(a, "t")
	term.Close() // ending while hidden
	pump(t, a, func() bool { return len(pane.tabs) == 1 })
	ctrl(a, "t")
	ctrl(a, "d")
	pump(t, a, func() bool { return len(a.panes.allLeaves()) == 1 })
}

func TestFileMenu(t *testing.T) {
	a, scr, dir := testApp(t, 110, 34)
	has := func(p string) bool { _, err := os.Lstat(filepath.Join(dir, p)); return err == nil }
	row := func(name string) int { return 3 + a.tree.Index(filepath.Join(dir, name)) - a.treeTop }
	click := func(x, y int, b tcell.ButtonMask) {
		a.handle(tcell.NewEventMouse(x, y, b, 0))
		a.handle(tcell.NewEventMouse(x, y, tcell.ButtonNone, 0))
		a.draw()
	}
	choose := func(label string) {
		t.Helper()
		for i, it := range a.menu.items {
			if strings.HasPrefix(it.label, label) {
				a.handle(tcell.NewEventMouse(a.menu.x+3, a.menu.y+1+i, tcell.ButtonNone, 0))
				if a.menu.sel != i {
					t.Fatal("no hover")
				}
				click(a.menu.x+3, a.menu.y+1+i, tcell.ButtonPrimary)
				return
			}
		}
		t.Fatal("no item " + label)
	}
	click(5, row("sub"), tcell.ButtonSecondary)
	if !strings.Contains(scr.text(), "New folder...") {
		t.Fatal(scr.text())
	}
	choose("New file")
	typeText(a, "deep/new.c\n")
	if !has("sub/deep/new.c") || a.cur() == nil || a.cur().Name() != "new.c" {
		t.Fatal(a.msg)
	}
	typeText(a, "edit")
	// Renaming a folder carries its open files along, unsaved edits included.
	a.draw()
	click(5, row("sub"), tcell.ButtonSecondary)
	choose("Rename")
	press(a, tcell.KeyBackspace, "", 0)
	typeText(a, "n\n")
	v := a.cur()
	if !has("sun/deep/new.c") || has("sub") || v.Doc.Path != filepath.Join(dir, "sun/deep/new.c") || !v.Doc.Buf.Dirty() {
		t.Fatal(a.msg, v.Doc.Path)
	}
	if a.save(false); v.Doc.Buf.Dirty() {
		t.Fatal(a.msg)
	}
	for _, bad := range []string{"b.py", "../x", "/tmp/x", ""} {
		a.target = filepath.Join(dir, "a.c")
		a.renameFile(bad)
		if !has("a.c") || !strings.HasPrefix(a.msg, "Can't rename") {
			t.Fatalf("%q: %s", bad, a.msg)
		}
	}
	a.target = dir
	if a.create("a.c", false); !strings.Contains(a.msg, "already exists") {
		t.Fatal(a.msg)
	}
	// Delete asks, then uses the trash and closes the tab.
	a.draw()
	click(5, row("sun"), tcell.ButtonSecondary)
	choose("Delete")
	if press(a, tcell.KeyEnter, "", 0); !has("sun") {
		t.Fatal("Enter must not delete")
	}
	typeText(a, "y")
	in := filepath.Join(os.Getenv("XDG_DATA_HOME"), "Trash")
	b, err := os.ReadFile(filepath.Join(in, "files/sun/deep/new.c"))
	info, _ := os.ReadFile(filepath.Join(in, "info/sun.trashinfo"))
	if has("sun") || err != nil || string(b) != "edit" || !strings.Contains(string(info), "Path="+dir+"/sun\n") || a.cur() != nil {
		t.Fatal(a.msg, err, string(info))
	}
	// The same name again, and a trash that cannot be used.
	_ = os.Mkdir(filepath.Join(dir, "sun"), 0o755)
	a.target = filepath.Join(dir, "sun")
	a.targets = []string{a.target}
	a.deleteTargets(false)
	if _, err := os.Stat(filepath.Join(in, "files/sun.2")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", "/proc")
	a.target = filepath.Join(dir, "a.c")
	a.targets = []string{a.target}
	a.deleteTargets(false)
	if a.mode != modeDeleteForever || !has("a.c") {
		t.Fatal(a.mode, a.msg)
	}
	if typeText(a, "d"); has("a.c") {
		t.Fatal(a.msg)
	}
	// A click below the files focuses the sidebar and keeps the selection.
	a.openPath(filepath.Join(dir, "b.py"))
	a.draw()
	click(5, 25, tcell.ButtonPrimary)
	if !a.treeFocus || a.tree.Nodes[a.treeSel].Name != "b.py" {
		t.Fatal("not focused", a.treeSel)
	}
	if typeText(a, "e"); a.mode != modeRenameFile || a.input != "b.py" {
		t.Fatal(a.mode, a.input)
	}
	press(a, tcell.KeyEscape, "", 0)
	click(5, 25, tcell.ButtonSecondary) // below the files: the project itself
	if len(a.menu.items) != 3 {
		t.Fatal("the project folder must not be deletable")
	}
	press(a, tcell.KeyDown, "", 0)
	if a.mode != modeMenu || a.menu.sel != 1 {
		t.Fatal("arrow keys")
	}
}

func TestClickThenDelete(t *testing.T) {
	a, _, dir := testApp(t, 110, 34)
	a.openPath(filepath.Join(dir, "crlf.txt"))
	click := func(name string) {
		y := 3 + a.tree.Index(filepath.Join(dir, name)) - a.treeTop
		a.handle(tcell.NewEventMouse(5, y, tcell.ButtonPrimary, 0))
		a.handle(tcell.NewEventMouse(5, y, tcell.ButtonNone, 0))
		a.draw()
	}
	click("a.c")
	text := a.cur().Doc.Buf.String()
	if a.cur().Name() != "a.c" || !a.treeFocus {
		t.Fatal("a click should open the file and stay in the sidebar")
	}
	sel := a.treeSel
	typeText(a, "d")
	if a.mode != modeDelete {
		t.Fatal("d should delete too")
	}
	press(a, tcell.KeyEscape, "", 0)
	press(a, tcell.KeyDelete, "", 0)
	if a.mode != modeDelete || a.targets[0] != filepath.Join(dir, "a.c") || a.cur().Doc.Buf.String() != text {
		t.Fatal(a.mode, a.target)
	}
	typeText(a, "y")
	if _, err := os.Stat(filepath.Join(dir, "a.c")); err == nil || a.cur().Name() != "crlf.txt" || a.treeSel != sel || !a.treeFocus {
		t.Fatal(a.msg, a.cur().Name(), a.treeSel, sel)
	}
	a.lastClick = time.Time{} // b.py took the row of a.c
	click("b.py")
	if !a.treeFocus {
		t.Fatal("not a double click yet")
	}
	click("b.py") // twice: on to the text
	if a.treeFocus {
		t.Fatal("a double click should go to the editor")
	}
	typeText(a, "e")
	if a.mode != modeNone || !a.cur().Doc.Buf.Dirty() {
		t.Fatal("typing should edit")
	}
}

func TestSelectAndMove(t *testing.T) {
	a, scr, dir := testApp(t, 110, 34)
	writeFiles(t, dir, "one.txt", "1", "two.txt", "2", "three.txt", "3", "into/two.txt", "other", "dir/in.txt", "in")
	a.refreshTree()
	a.draw()
	at := func(name string) int { return 3 + a.tree.Index(filepath.Join(dir, name)) - a.treeTop }
	has := func(p string) bool { _, err := os.Lstat(filepath.Join(dir, p)); return err == nil }
	click := func(name string, mod tcell.ModMask) {
		a.lastClick = time.Time{}
		a.handle(tcell.NewEventMouse(5, at(name), tcell.ButtonPrimary, mod))
		a.handle(tcell.NewEventMouse(5, at(name), tcell.ButtonNone, 0))
		a.draw()
	}
	drag := func(from string, x, y int) {
		a.handle(tcell.NewEventMouse(5, at(from), tcell.ButtonPrimary, 0))
		a.handle(tcell.NewEventMouse(x, y, tcell.ButtonPrimary, 0))
		a.draw()
		a.handle(tcell.NewEventMouse(x, y, tcell.ButtonNone, 0))
		a.draw()
	}
	names := func() string {
		var out []string
		for _, p := range a.selection() {
			out = append(out, a.rel(p))
		}
		return strings.Join(out, " ")
	}

	click("one.txt", 0)
	typeText(a, "e") // not typed into the file
	press(a, tcell.KeyEscape, "", 0)
	click("two.txt", tcell.ModCtrl)
	click("three.txt", tcell.ModCtrl)
	if names() != "one.txt three.txt two.txt" || a.cur().Name() != "one.txt" {
		t.Fatal(names())
	}
	if click("three.txt", tcell.ModCtrl); names() != "one.txt two.txt" {
		t.Fatal(names())
	}
	if typeText(a, "e"); a.mode != modeNone {
		t.Fatal("renaming two files")
	}
	// Dragging one of them takes both along; a name that exists stays.
	drag("one.txt", 5, at("into"))
	b, _ := os.ReadFile(filepath.Join(dir, "into/two.txt"))
	if !has("into/one.txt") || has("one.txt") || !has("two.txt") || string(b) != "other" || !strings.Contains(a.msg, "two.txt: it already exists") {
		t.Fatal(a.msg)
	}
	if a.cur().Doc.Path != filepath.Join(dir, "into/one.txt") {
		t.Fatal("the tab should follow", a.cur().Doc.Path)
	}
	// Onto a file means its folder, and below everything the project.
	drag("three.txt", 5, at("into/one.txt"))
	if !has("into/three.txt") {
		t.Fatal(a.msg)
	}
	a.draw()
	drag("into/three.txt", 5, 28)
	if !has("three.txt") || has("into/three.txt") {
		t.Fatal(a.msg)
	}
	a.draw()
	// Nothing to do: the same folder, or a folder into itself.
	drag("three.txt", 5, at("two.txt"))
	drag("into", 5, at("into/two.txt"))
	if a.mode != modeNone || !has("into/two.txt") {
		t.Fatal(a.mode)
	}
	// A folder moves with all it has, but doesn't open in a pane.
	drag("dir", 5, at("into"))
	if !has("into/dir/in.txt") || has("dir") {
		t.Fatal(a.msg)
	}
	a.draw()
	tabs := len(a.focus.tabs)
	drag("into", 70, 12)
	if len(a.focus.tabs) != tabs || a.mode != modeNone {
		t.Fatal("a folder was opened")
	}
	// Several files open together.
	click("two.txt", 0)
	tabs = len(a.focus.tabs)
	click("three.txt", tcell.ModCtrl)
	click("crlf.txt", tcell.ModCtrl)
	drag("two.txt", 70, 15)
	if len(a.focus.tabs) != tabs+3 {
		t.Fatal(tabs, len(a.focus.tabs))
	}
	// A range with the keyboard or Alt+click; a folder covers its contents.
	a.clearMarks()
	click("three.txt", 0)
	press(a, tcell.KeyDown, "", tcell.ModShift)
	if names() != "three.txt two.txt" {
		t.Fatal(names())
	}
	press(a, tcell.KeyUp, "", tcell.ModShift)
	if names() != "three.txt" {
		t.Fatal(names())
	}
	click("into", 0) // closes it
	click("into", 0)
	click("into/two.txt", tcell.ModAlt)
	if names() != "into" {
		t.Fatal(names())
	}
	click("into", 0)
	click("into", 0)
	click("into/two.txt", tcell.ModShift) // the same, where the terminal sends it
	if names() != "into" {
		t.Fatal(names())
	}
	click("three.txt", tcell.ModCtrl)
	press(a, tcell.KeyDelete, "", 0)
	a.draw()
	if !strings.Contains(scr.text(), "Move 2 items to the trash?") {
		t.Fatal(scr.text())
	}
	typeText(a, "y")
	if has("into") || has("three.txt") || !has("two.txt") || len(a.marks) != 0 || !strings.Contains(a.msg, "Moved 2 items") {
		t.Fatal(a.msg)
	}
	// Esc drops the selection first.
	click("two.txt", 0)
	press(a, tcell.KeyUp, "", tcell.ModShift)
	if press(a, tcell.KeyEscape, "", 0); len(a.marks) != 0 || !a.treeFocus {
		t.Fatal("Esc")
	}
}
