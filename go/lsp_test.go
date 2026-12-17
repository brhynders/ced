package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
)

func TestMain(m *testing.M) {
	if os.Getenv("CED_FAKE_LSP") != "" {
		fakeServer()
		return
	}
	os.Exit(m.Run())
}

// fakeServer speaks enough LSP to test the client. It applies changes to its
// own copy of each document, and hover returns that copy.
func fakeServer() {
	r := bufio.NewReader(os.Stdin)
	docs := map[string][]string{}
	send := func(m map[string]any) {
		m["jsonrpc"] = "2.0"
		b, _ := json.Marshal(m)
		fmt.Printf("Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	for {
		b, err := readMessage(r)
		if err != nil {
			return
		}
		var m struct {
			ID     *int
			Method string
			Params struct {
				TextDocument struct {
					URI, Text string
					Version   int
				}
				ContentChanges []struct {
					Range lspRange
					Text  string
				}
				Position lspPos
				NewName  string
				Range    lspRange
			}
		}
		if err := json.Unmarshal(b, &m); err != nil {
			panic(err)
		}
		uri, p := m.Params.TextDocument.URI, m.Params.Position
		reply := func(v any) { send(map[string]any{"id": *m.ID, "result": v}) }
		diagnose := func() {
			list := []any{}
			for l, s := range docs[uri] {
				if i := strings.Index(s, "bad"); i >= 0 {
					from := utf16Len(s[:i])
					list = append(list, map[string]any{"range": lspRange{lspPos{l, from}, lspPos{l, from + 3}}, "severity": 1, "message": "bad word"})
				}
			}
			send(map[string]any{"method": "textDocument/publishDiagnostics", "params": map[string]any{"uri": uri, "version": m.Params.TextDocument.Version, "diagnostics": list}})
		}
		word := func() lspRange {
			s := docs[uri][p.Line]
			at := fromLSP([]string{s}, lspPos{0, p.Character}).Col
			from := wordStart(s, at)
			return lspRange{lspPos{p.Line, utf16Len(s[:from])}, p}
		}
		switch m.Method {
		case "initialize":
			trigger := map[string]any{"triggerCharacters": []string{"."}}
			sig := map[string]any{"triggerCharacters": []string{"(", ","}}
			reply(map[string]any{"capabilities": map[string]any{
				"textDocumentSync": map[string]any{"change": 2, "openClose": true}, "completionProvider": trigger, "signatureHelpProvider": sig,
				"hoverProvider": true, "definitionProvider": map[string]any{}, "referencesProvider": true, "renameProvider": true, "codeActionProvider": true,
				"documentFormattingProvider": true, "documentRangeFormattingProvider": true,
			}})
		case "textDocument/didOpen":
			docs[uri] = strings.Split(m.Params.TextDocument.Text, "\n")
			diagnose()
		case "textDocument/didChange":
			for _, c := range m.Params.ContentChanges {
				lines := docs[uri]
				from, to := fromLSP(lines, c.Range.Start), fromLSP(lines, c.Range.End)
				if toLSP(lines, from) != c.Range.Start || toLSP(lines, to) != c.Range.End {
					panic(fmt.Sprintf("range %v outside the document", c.Range))
				}
				b := NewBuffer(strings.Join(lines, "\n"))
				b.Replace(from, to, c.Text, from)
				docs[uri] = b.Lines
			}
			diagnose()
		case "textDocument/didClose":
			delete(docs, uri)
		case "textDocument/completion":
			item := func(label, text string, format int) map[string]any {
				return map[string]any{"label": label, "kind": 3, "insertTextFormat": format, "textEdit": textEdit{word(), text}}
			}
			imp := item("printf", "printf", 1)
			imp["additionalTextEdits"] = []textEdit{{Range: lspRange{}, NewText: "#include <stdio.h>\n"}}
			loop := item("ul>li", "<ul>\n\t<li>${1}</li>\n\t<li>${0}</li>\n</ul>", 2)
			loop["detail"], loop["filterText"] = "Emmet Abbreviation", "ulli"
			reply([]any{imp, item("private", "private", 1), item("forloop", "for (${1:i}) {\n\t$2\n}$0", 2), loop})
		case "textDocument/hover":
			reply(map[string]any{"contents": []any{map[string]string{"language": "x", "value": strings.Join(docs[uri], "\n")}}})
		case "textDocument/signatureHelp":
			reply(map[string]any{"signatures": []any{map[string]any{"label": "f(int a, int b)", "parameters": []any{map[string]any{"label": "int a"}, map[string]any{"label": []int{9, 14}}}}},
				"activeParameter": strings.Count(docs[uri][p.Line], ",")})
		case "textDocument/definition":
			reply(map[string]any{"uri": strings.Replace(uri, "a.c", "b.py", 1), "range": lspRange{lspPos{3, 4}, lspPos{3, 5}}})
		case "textDocument/references":
			reply([]any{map[string]any{"uri": uri, "range": lspRange{}}, map[string]any{"uri": strings.Replace(uri, "a.c", "b.py", 1), "range": lspRange{lspPos{2, 0}, lspPos{2, 1}}}})
		case "textDocument/rename":
			one := []textEdit{{Range: lspRange{lspPos{0, 0}, lspPos{0, 3}}, NewText: m.Params.NewName}}
			reply(map[string]any{"changes": map[string]any{uri: one, strings.Replace(uri, "a.c", "b.py", 1): one}})
		case "textDocument/codeAction":
			reply([]any{map[string]any{"title": "Delete first line", "edit": map[string]any{"documentChanges": []any{map[string]any{
				"textDocument": map[string]any{"uri": uri, "version": nil}, "edits": []textEdit{{Range: lspRange{lspPos{0, 0}, lspPos{1, 0}}}}}}}},
				map[string]any{"title": "Evil", "edit": map[string]any{"changes": map[string]any{"file:///etc/hostname": []textEdit{{NewText: "x"}}}}}})
		case "textDocument/formatting", "textDocument/rangeFormatting": // x;;  ->  x;
			if os.Getenv("CED_FAKE_LSP") == "stuck" {
				continue
			}
			edits := []textEdit{}
			for l, s := range docs[uri] {
				if i := strings.Index(s, ";;"); i >= 0 && (m.Params.Range.End.Line == 0 || l >= m.Params.Range.Start.Line && l <= m.Params.Range.End.Line) {
					edits = append(edits, textEdit{Range: lspRange{lspPos{l, utf16Len(s[:i])}, lspPos{l, utf16Len(s[:i]) + 1}}})
				}
			}
			if n := len(docs[uri]); n > 1 && docs[uri][n-1] == "" && m.Method == "textDocument/formatting" { // like vscode-css
				last := lspPos{n - 2, utf16Len(docs[uri][n-2])}
				edits = append(edits, textEdit{Range: lspRange{last, lspPos{n - 1, 0}}})
			}
			reply(edits)
		case "exit":
			return
		default:
			if m.ID != nil {
				reply(nil)
			}
		}
	}
}

func useFakeServer(t testing.TB, a *App) {
	on := true
	settings.LSP = &on
	settings.Servers = map[string]Server{"fake": {Command: []string{"env", "CED_FAKE_LSP=1", os.Args[0]}, Languages: []string{"c"}}}
	for _, s := range builtinServers {
		settings.Servers[s.Name] = Server{Disabled: true}
	}
	t.Cleanup(a.stopClients)
}

func lspApp(t *testing.T) (*App, *fakeScreen, string, *View) {
	a, scr, dir := testApp(t, 110, 34)
	useFakeServer(t, a)
	a.openPath(filepath.Join(dir, "a.c"))
	a.syncDocs(false)
	pump(t, a, func() bool { return len(a.clients) == 1 && a.clients[0].ready })
	return a, scr, dir, a.cur()
}

// checkServerText compares the server's copy of the current document with ours.
func checkServerText(t *testing.T, a *App) {
	t.Helper()
	pump(t, a, func() bool { a.syncDocs(true); return len(a.clients) == 1 && a.clients[0].ready })
	a.syncDocs(true)
	got, done := "", false
	a.ask(a.clients[0], a.cur().Doc, Pos{}, "textDocument/hover", nil, func(res json.RawMessage, err error) {
		var h struct{ Contents json.RawMessage }
		_ = json.Unmarshal(res, &h)
		got, done = markup(h.Contents), true
	})
	pump(t, a, func() bool { return done })
	if want := a.cur().Doc.Buf.String(); got != want {
		t.Fatalf("server has %q\nwe have %q", got, want)
	}
}

func TestCompletionAndSnippets(t *testing.T) {
	a, scr, _, v := lspApp(t)
	v.Goto(Pos{1, 0}, false)
	typeText(a, "\tpri")
	pump(t, a, func() bool { return a.visibleComp() != nil })
	if s := scr.text(); !strings.Contains(s, "printf") || !strings.Contains(s, "private") || strings.Contains(s, "forloop") {
		t.Fatal(s)
	}
	typeText(a, "n")
	if n := len(a.visibleComp().shown); n != 1 {
		t.Fatalf("%d suggestions for prin", n)
	}
	press(a, tcell.KeyEnter, "", 0)
	if v.line(0) != "#include <stdio.h>" || v.line(2) != "\tprintf\tint x = (1 + 2);" || v.Pos != (Pos{2, 7}) {
		t.Fatalf("%q %q %v", v.line(0), v.line(2), v.Pos)
	}
	checkServerText(t, a)
	v.Goto(Pos{2, 0}, false)
	typeText(a, "\tfor")
	pump(t, a, func() bool { return a.visibleComp() != nil })
	press(a, tcell.KeyTab, "", 0)
	typeText(a, "nn")
	press(a, tcell.KeyTab, "", 0)
	typeText(a, "x")
	press(a, tcell.KeyTab, "", 0)
	typeText(a, ";")
	if got := strings.Join(v.Doc.Buf.Lines[2:5], "|"); got != "\tfor (nn) {|\t\tx|\t};\tprintf\tint x = (1 + 2);" {
		t.Fatalf("%q", got)
	}
	// Emmet: Enter stays a line break, Tab expands.
	v.Goto(Pos{2, 0}, false)
	typeText(a, "ul")
	pump(t, a, func() bool { return a.visibleComp() != nil })
	press(a, tcell.KeyTab, "", 0)
	typeText(a, "1")
	press(a, tcell.KeyTab, "", 0)
	typeText(a, "2")
	if got := strings.Join(v.Doc.Buf.Lines[2:5], "|"); got != "<ul>|\t<li>1</li>|\t<li>2</li>" {
		t.Fatalf("%q", got)
	}
	checkServerText(t, a)
}

func TestParseSnippet(t *testing.T) {
	for in, want := range map[string]string{
		"a$1b$0":                "ab 1:1-1 0:2-2",
		"${2:x ${1:y}} \\$z":    "x y $z 1:2-3 2:0-3",
		"${1|one,two|}${0}":     "one 1:0-3 0:3-3",
		"${TM_FILENAME:f}$1$1}": "f} 1:1-1",
		"${1/(.*)/${1:/up}/}x":  "x 1:0-0",
		"broken ${1:":           "broken  1:7-7",
	} {
		s, stops := parseSnippet(in)
		for _, p := range stops {
			s += fmt.Sprintf(" %d:%d-%d", p.n, p.from, p.to)
		}
		if s != want {
			t.Errorf("%q gave %q, want %q", in, s, want)
		}
	}
}

func TestDiagnosticsFollowEdits(t *testing.T) {
	a, scr, _, v := lspApp(t)
	v.Goto(Pos{3, 0}, false)
	typeText(a, "日👍 bad;")
	a.syncDocs(true)
	pump(t, a, func() bool { return len(v.Doc.allDiags()) == 1 })
	if g := v.Doc.allDiags()[0]; v.Doc.Buf.Text(g.From, g.To) != "bad" {
		t.Fatalf("%+v", g)
	}
	v.Goto(Pos{}, false)
	v.Insert("\n\n")
	press(a, tcell.KeyF8, "", 0)
	a.draw()
	if v.Pos.Line != 5 || !strings.Contains(scr.text(), "✕ 1  ! 0") || !strings.Contains(scr.text(), " bad word") {
		t.Fatalf("%v\n%s", v.Pos, scr.text())
	}
}

func TestNavigationRenameAndActions(t *testing.T) {
	a, scr, dir, v := lspApp(t)
	press(a, tcell.KeyF12, "", 0)
	pump(t, a, func() bool { return a.cur() != v })
	if a.cur().Name() != "b.py" || a.cur().Pos != (Pos{3, 4}) {
		t.Fatal(a.cur().Name(), a.cur().Pos)
	}
	press(a, tcell.KeyRune, ",", tcell.ModAlt)
	if a.cur() != v {
		t.Fatal("did not jump back")
	}
	a.closeTab(a.focus, 1) // so that rename has to write b.py itself
	press(a, tcell.KeyF12, "", tcell.ModShift)
	pump(t, a, func() bool { return a.mode == modePick })
	if a.draw(); !strings.Contains(scr.text(), "b.py:3:1  return 1") {
		t.Fatal(scr.text())
	}
	press(a, tcell.KeyEscape, "", 0)

	press(a, tcell.KeyRune, "r", tcell.ModAlt)
	if a.mode != modeRename || a.input != "int" {
		t.Fatal(a.mode, a.input)
	}
	typeText(a, "64\n")
	pump(t, a, func() bool { return strings.HasPrefix(a.msg, "Changed 2 files") })
	other, _ := os.ReadFile(filepath.Join(dir, "b.py"))
	if !strings.HasPrefix(v.line(0), "int64 main") || !strings.HasPrefix(string(other), "int64 f(a):") {
		t.Fatalf("%q %.20q", v.line(0), other)
	}
	if ctrl(a, "z"); !strings.HasPrefix(v.line(0), "int main") {
		t.Fatal("rename is not undoable here")
	}

	for i, want := range []string{"Changed 1 file", "refused to change /etc/hostname"} {
		press(a, tcell.KeyRune, "a", tcell.ModAlt)
		pump(t, a, func() bool { return a.mode == modePick })
		for range i {
			press(a, tcell.KeyDown, "", 0)
		}
		press(a, tcell.KeyEnter, "", 0)
		if !strings.HasPrefix(a.msg, want) {
			t.Fatal(a.msg)
		}
	}
	checkServerText(t, a)

	v.Goto(Pos{0, 0}, false)
	typeText(a, "f(1,")
	pump(t, a, func() bool { return a.sig != nil && a.sig.to == 14 })
	if a.draw(); !strings.Contains(scr.text(), "f(int a, int b)") {
		t.Fatal(scr.text())
	}
}

func TestServerCrash(t *testing.T) {
	a, _, _, _ := lspApp(t)
	first := a.clients[0]
	_ = first.cmd.Process.Kill()
	pump(t, a, func() bool {
		a.syncDocs(false)
		return len(a.clients) == 1 && a.clients[0] != first && a.clients[0].ready
	})
	checkServerText(t, a)
}
