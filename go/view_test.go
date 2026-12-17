package main

import (
	"strings"
	"testing"
)

// edit opens a document with the cursor at "|", types keys and returns the
// text with the cursor marked. In keys, \n is Enter and \b is Backspace.
func edit(t *testing.T, file, text, keys string) string {
	t.Helper()
	settings = Settings{TabSize: 4}
	d, err := openDoc("")
	if err != nil {
		t.Fatal(err)
	}
	before, after, _ := strings.Cut(text, "|")
	d.Buf = NewBuffer(before + after)
	d.Buf.OnEdit = d.onEdit
	d.setPath("/nonexistent/" + file)
	d.detectIndent()
	v := newView(d, nil)
	v.place(advance(Pos{}, before), false)
	d.hl.prepare(len(d.Buf.Lines), 1e9)
	for _, k := range keys {
		switch k {
		case '\n':
			v.Enter()
		case '\b':
			v.Backspace()
		default:
			v.Type(string(k))
		}
		d.hl.prepare(len(d.Buf.Lines), 1e9)
	}
	at := offset(d.Buf, v.Pos)
	s := d.Buf.String()
	return s[:at] + "|" + s[at:]
}

func TestTyping(t *testing.T) {
	for _, c := range []struct{ name, file, text, keys, want string }{
		{"c block", "a.c", "int f() |", "{\nx;", "int f() {\n    x;|\n}"},
		{"c closer dedents", "a.c", "{\n    if (x) {\n        y;\n        |", "}", "{\n    if (x) {\n        y;\n    }|"},
		{"go tabs", "a.go", "func f() |", "{\nx", "func f() {\n\tx|\n}"},
		{"go case", "a.go", "\tswitch x {\n\tcase 1:|", "\ny", "\tswitch x {\n\tcase 1:\n\t\ty|"},
		{"python colon", "a.py", "def f():|", "\nreturn 1", "def f():\n    return 1|"},
		{"python else", "a.py", "if x:\n    y\n|", "    else:", "if x:\n    y\nelse:|"},
		{"doc comment", "a.ts", "|", "/**\nhi\nyo", "/**\n * hi\n * yo|\n */"},
		{"c doc comment", "a.c", "|", "/**\nhi", "/**\n * hi|\n */"},
		{"html tag", "a.html", "|", "<div>\n<p>hi", "<div>\n    <p>hi|</p>\n</div>"},
		{"html void", "a.html", "|", "<br>\nx", "<br>\nx|"},
		{"html attrs", "a.html", "|", "<a href=\"x\">", "<a href=\"x\">|</a>"},
		{"tsx generic", "a.tsx", "const x = useState|", "<string>", "const x = useState<string>|"},
		{"tsx element", "a.tsx", "const x = |", "<b>", "const x = <b>|</b>"},
		{"css block", "a.css", "a |", "{\ncolor: red;", "a {\n    color: red;|\n}"},
		{"css in html", "a.html", "<style>\n  a |\n</style>", "{\nb", "<style>\n  a {\n    b|\n  }\n</style>"},
		{"overtype", "a.c", "f|", "(x)", "f(x)|"},
		{"pair backspace", "a.c", "f|", "(\b", "f|"},
		{"no close before word", "a.c", "|x", "(", "(|x"},
		{"apostrophe in comment", "a.c", "// don|", "'t", "// don't|"},
		{"quote in string", "a.py", "x = 'a|'", "\"", "x = 'a\"|'"},
		{"python fstring", "a.py", "x = |", "f\"a\"", "x = f\"a\"|"},
		{"blank line keeps no spaces", "a.c", "    |", "\nx", "\n    x|"},
		{"yaml list", "a.yaml", "a:|", "\nb", "a:\n  b|"},
		{"plain", "a.txt", "  hi|", "\nx", "  hi\n  x|"},
	} {
		if got := edit(t, c.file, c.text, c.keys); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestComments(t *testing.T) {
	for _, c := range []struct{ file, text, want string }{
		{"a.c", "  a\n\n    b", "  // a\n\n  //   b"},
		{"a.py", "a\nb", "# a\n# b"},
		{"a.css", "a: b;", "/* a: b; */"},
		{"a.html", "<p>x</p>", "<!-- <p>x</p> -->"},
	} {
		d, _ := openDoc("/nonexistent/" + c.file)
		v := newView(d, nil)
		v.Insert(c.text)
		v.Anchor = Pos{}
		if v.ToggleComment(); d.Buf.String() != c.want {
			t.Errorf("%s: comment gave %q", c.file, d.Buf.String())
		}
		if v.ToggleComment(); d.Buf.String() != c.text {
			t.Errorf("%s: uncomment gave %q", c.file, d.Buf.String())
		}
	}
}

func TestFoldsFollowEdits(t *testing.T) {
	d, _ := openDoc("/nonexistent/a.c")
	v := newView(d, nil)
	v.Insert("a {\n    b\n    c\n}\nd {\n    e\n}")
	d.Fold.Resolve()
	d.Fold.Collapse(5)
	if d.rowCount() != 6 || d.rowsFrom(4, 1) != 6 {
		t.Fatalf("rows %d, after fold %d", d.rowCount(), d.rowsFrom(4, 1))
	}
	v.Goto(Pos{1, 0}, false)
	v.Insert("x\ny\n")
	d.Fold.Resolve()
	if !d.Fold.IsCollapsed(6) || d.rowCount() != 8 {
		t.Fatal("fold did not move with its text")
	}
	if v.Goto(Pos{7, 0}, false); d.Fold.HasCollapsedFolds() {
		t.Fatal("moving into a fold should open it")
	}
}
