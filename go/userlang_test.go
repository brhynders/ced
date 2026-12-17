package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/jsonc"
)

// langFiles writes into the language folders and lets the app notice.
func langFiles(t *testing.T, a *App, files ...string) {
	t.Helper()
	for i := 0; i < len(files); i += 2 {
		p := configPath("languages", files[i])
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(files[i+1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a.watchLanguages()
}

func openNew(t *testing.T, a *App, p, text string) *View {
	t.Helper()
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	a.openPath(p)
	return a.cur()
}

func TestNewLanguageFromTemplate(t *testing.T) {
	a, _, dir := testApp(t, 100, 30)
	v := openNew(t, a, filepath.Join(dir, "x.zork"), "fn main() {\n\"string\n}\n")
	if v.Doc.Lang.ID != "plaintext" {
		t.Fatal(v.Doc.Lang.ID)
	}
	a.newLanguage("Zork++")
	if p := userLangs().problems; len(p) > 0 {
		t.Fatal(p)
	}
	if a.cur().Name() != "language.json" || a.cur().Doc.Lang.ID != "jsonc" {
		t.Fatal(a.cur().Name(), a.cur().Doc.Lang.ID, a.msg)
	}
	// The open file changes at once.
	if l := v.Doc.Lang; l.ID != "zorkpp" || l.Name != "Zork++" || l.Scope != "source.zorkpp" || l.Comments.LineComment != "//" {
		t.Fatalf("%+v", l)
	}
	v.Doc.hl.prepare(3, 1e9)
	if v.Doc.hl.category(Pos{1, 5}, v.line(1)) != categoryString {
		t.Fatal("not highlighted")
	}
	v.Goto(Pos{0, 11}, false)
	v.Enter()
	if v.line(1) != "    " {
		t.Fatalf("no indentation: %q", v.line(1))
	}
}

func TestChangeBuiltinLanguage(t *testing.T) {
	a, _, dir := testApp(t, 100, 30)
	was := languageByID("c")
	brackets := len(was.Brackets)
	a.editLanguage("c") // the template as written must not change anything
	a.watchLanguages()
	if p := userLangs().problems; len(p) > 0 {
		t.Fatal(p)
	}
	if l := languageByID("c"); l.Name != was.Name || l.Scope != was.Scope || len(l.Brackets) != brackets || l.Formatter != nil || l.Servers != nil {
		t.Fatalf("%+v", l)
	}
	// Uncommented, it has to be valid as well.
	b, _ := os.ReadFile(configPath("languages", "c", "language.json"))
	var out []string
	for _, s := range strings.Split(string(b), "\n") {
		if i := strings.Index(s, `  // "`); i >= 0 || strings.HasPrefix(s, "  //   ") || s == "  // }," {
			s = strings.Replace(s, "// ", "", 1)
		}
		out = append(out, s)
	}
	var d langDef
	if err := strict([]byte(strings.Join(out, "\n")), &d); err != nil || d.TabSize == 0 || len(d.Formatter) == 0 || d.LSP == nil || d.Configuration == nil {
		t.Fatal(err, d, strings.Join(out, "\n"))
	}

	langFiles(t, a, "c/language.json", `{"tabSize": 3, "useTabs": true, "extensions": ["ccc"], "formatter": ["./fmt", "{file}"],
		"configuration": {"comments": {"lineComment": ";;"}}}`)
	v := openNew(t, a, filepath.Join(dir, "y.ccc"), "x;\n")
	if l := v.Doc.Lang; l.ID != "c" || l.Comments.LineComment != ";;" || len(l.Brackets) != brackets || l.Scope != was.Scope {
		t.Fatalf("%+v", l)
	}
	if !v.Doc.Tabs || v.Doc.TabSize != 3 {
		t.Fatal(v.Doc.Tabs, v.Doc.TabSize)
	}
	// A formatter that ships in the folder.
	fmtr := configPath("languages", "c", "fmt")
	if err := os.WriteFile(fmtr, []byte("#!/bin/sh\ntr a-z A-Z\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.formatKeyForTest(t, v, "X;")
	// Removing the folder brings the built-in language back.
	if err := os.RemoveAll(configPath("languages", "c")); err != nil {
		t.Fatal(err)
	}
	a.watchLanguages()
	if v.Doc.Lang.ID != "plaintext" || languageByID("c").Comments.LineComment != "//" {
		t.Fatal("not restored")
	}
}

func (a *App) formatKeyForTest(t *testing.T, v *View, want string) {
	t.Helper()
	argv, err := formatterFor(v.Doc.Lang, v.Doc.Path)
	if err != nil {
		t.Fatal(err)
	}
	a.format(v.Doc, argv, func(err error) {
		if err != nil {
			t.Error(err)
		}
	})
	pump(t, a, func() bool { return v.line(0) == want })
}

func TestExtendsAndFilenames(t *testing.T) {
	a, _, dir := testApp(t, 100, 30)
	langFiles(t, a, "mything/language.json", `{"extends": "typescript", "extensions": [".my.thing", "ts2"], "filenames": ["Thingfile"], "formatter": false, "lsp": ["emmet"]}`)
	if p := userLangs().problems; len(p) > 0 {
		t.Fatal(p)
	}
	for f, want := range map[string]string{"a.my.thing": "mything", "b.TS2": "mything", "thingfile": "mything", "c.ts": "typescript", "d.thing": "plaintext"} {
		if l := languageFor(filepath.Join(dir, f)); l.ID != want {
			t.Errorf("%s: %s", f, l.ID)
		}
	}
	l := languageByID("mything")
	ts := languageByID("typescript")
	if l.Scope != ts.Scope || len(l.OnEnterRules) != len(ts.OnEnterRules) || !l.is("typescript") || l.Name != "mything" {
		t.Fatalf("%+v", l)
	}
	if f := formattersOf(l); len(f) != 0 {
		t.Fatal("formatter: false should turn it off", f)
	}
	if len(*l.Servers) != 1 {
		t.Fatal(*l.Servers)
	}
}

func TestLanguageMistakes(t *testing.T) {
	a, _, _ := testApp(t, 100, 30)
	for _, c := range []struct{ json, say string }{
		{`{"extention": [".x"]}`, "extention"},
		{`{"name": "X"`, "language.json"},
		{`{"extends": "nope"}`, `"nope"`},
		{`{"grammar": "gone.json"}`, "gone.json"},
		{`{"grammar": "bad.json"}`, "bad.json"},
		{`{"configuration": "gone.json"}`, "gone.json"},
		{`{"configuration": {"indentationRules": {"increaseIndentPattern": "("}}}`, "pattern"},
		{`{"lsp": "nope"}`, `"nope"`},
		{`{"lsp": {"comand": ["x"]}}`, "comand"},
		{`{"lsp": {"settings": {}}}`, "lsp"},
		{`{"formatter": []}`, "formatter"},
		{`{"formatter": "x"}`, "formatter"},
		{`{"tabSize": 99}`, "tabSize"},
		{`[]`, "language.json"},
	} {
		a.msg = ""
		langFiles(t, a, "bad/bad.json", "{]", "bad/language.json", c.json+strings.Repeat(" ", len(a.langStamp)%7))
		if !strings.Contains(a.msg, "Language bad") || !strings.Contains(a.msg, c.say) {
			t.Errorf("%s: %q", c.json, a.msg)
		}
		a.langStamp = "" // reload even when size and time are the same
		_ = languageByID("bad")
	}
	// One mistake leaves the rest working.
	langFiles(t, a, "bad/language.json", `{"name": "Half", "extensions": [".half"], "grammar": "gone.json", "tabSize": 2}`)
	if l := languageFor("/x/a.half"); l.Name != "Half" || l.TabSize != 2 {
		t.Fatalf("%+v", l)
	}
}

func TestLanguageServerInFolder(t *testing.T) {
	a, _, dir := testApp(t, 100, 30)
	useFakeServer(t, a)
	cmd := settings.Servers["fake"].Command
	settings.Servers = nil
	entry := func(args ...string) string {
		b, _ := json.Marshal(append(slices.Clone(cmd), args...))
		return `{"extensions": [".zz"], "lsp": {"name": "mine", "languageId": "zed", "command": ` + string(b) + `}}`
	}
	langFiles(t, a, "zz/language.json", entry())
	openNew(t, a, filepath.Join(dir, "a.zz"), "int x;\n")
	ready := func() bool {
		a.syncDocs(false)
		return len(a.clients) == 1 && a.clients[0].ready && len(a.cur().Doc.clients) == 1
	}
	pump(t, a, ready)
	first := a.clients[0]
	if first.server.Name != "mine" || first.server.languageID(a.cur().Doc.Lang) != "zed" {
		t.Fatalf("%+v", first.server)
	}
	// A change that has nothing to do with the server leaves it running.
	langFiles(t, a, "other/language.json", `{"extensions": [".other"]}`)
	pump(t, a, ready)
	if a.clients[0] != first {
		t.Fatal("restarted for nothing")
	}
	checkServerText(t, a)
	langFiles(t, a, "zz/language.json", entry("-test.v=false"))
	pump(t, a, func() bool { return ready() && a.clients[0] != first })
	checkServerText(t, a)
	langFiles(t, a, "zz/language.json", `{"extensions": [".zz"], "lsp": false}`)
	a.syncDocs(false)
	if len(a.clients) != 0 || len(a.cur().Doc.clients) != 0 {
		t.Fatal("still running")
	}
}

// The schema is written by hand, so check that it knows the same keys.
func TestLanguageSchemaMatches(t *testing.T) {
	var s struct {
		Properties map[string]struct{ Description string }
	}
	if err := json.Unmarshal(jsonc.ToJSON(languageSchema), &s); err != nil {
		t.Fatal(err)
	}
	for k := range s.Properties {
		if err := strict([]byte(`{"`+k+`": null}`), &langDef{}); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	if len(s.Properties) != 11 {
		t.Error("update the schema, the README and this number together:", len(s.Properties))
	}
}

func TestLanguagePicker(t *testing.T) {
	a, _, dir := testApp(t, 100, 30)
	a.openPath(filepath.Join(dir, "a.c"))
	press(a, 0, "l", 4)
	if a.mode != modePick {
		a.pickLanguage()
	}
	a.setMode(modeNone)
	a.editLanguage("python")
	if a.cur().Doc.Path != configPath("languages", "python", "language.json") {
		t.Fatal(a.cur().Doc.Path)
	}
	a.newLanguage("python") // must not overwrite
	if !strings.Contains(a.msg, "exists already") {
		t.Fatal(a.msg)
	}
	a.newLanguage("../..")
	if !strings.Contains(a.msg, "needs a name") {
		t.Fatal(a.msg)
	}
}
