package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// This file is the Language Server Protocol client: processes, messages and
// keeping documents in sync. What ced does with it is in assist.go.

// Server says how to run a language server. Settings may add or override them.
type Server struct {
	Name        string
	Command     []string
	Languages   []string // VS Code language IDs
	LanguageID  string   // what it calls the language, when that differs
	Root        []string // files that mark a project folder
	InitOptions any      // sent with initialize
	Settings    any      // answers the server's configuration requests
	Disabled    bool
	group       string // only the first one installed of a group runs
}

var webLanguages = []string{"javascript", "javascriptreact", "typescript", "typescriptreact"}

// jsonSettings turns on checking, and completion for ced's language files.
var jsonSettings = map[string]any{"json": map[string]any{
	"validate": map[string]any{"enable": true},
	"schemas": []any{map[string]any{
		"fileMatch": []string{"**/ced/languages/*/language.json"}, "url": "ced://language.schema.json", "schema": json.RawMessage(languageSchema),
	}},
}}

var builtinServers = []Server{
	{Name: "gopls", Command: []string{"gopls"}, Languages: []string{"go"}, Root: []string{"go.work", "go.mod"}},
	{Name: "clangd", Command: []string{"clangd"}, Languages: []string{"c", "cpp", "objective-c", "objective-cpp", "cuda-cpp"}},
	{Name: "rust-analyzer", Command: []string{"rust-analyzer"}, Languages: []string{"rust"}, Root: []string{"Cargo.toml"}},
	{Name: "typescript", Command: []string{"typescript-language-server", "--stdio"}, Languages: webLanguages, Root: []string{"tsconfig.json", "jsconfig.json", "package.json"}},
	{Name: "basedpyright", Command: []string{"basedpyright-langserver", "--stdio"}, Languages: []string{"python"}, group: "python"},
	{Name: "pyright", Command: []string{"pyright-langserver", "--stdio"}, Languages: []string{"python"}, group: "python"},
	{Name: "pylsp", Command: []string{"pylsp"}, Languages: []string{"python"}, group: "python"},
	{Name: "ruff", Command: []string{"ruff", "server"}, Languages: []string{"python"}},
	{Name: "html", Command: []string{"vscode-html-language-server", "--stdio"}, Languages: []string{"html"}, InitOptions: map[string]any{"provideFormatter": true}},
	{Name: "css", Command: []string{"vscode-css-language-server", "--stdio"}, Languages: []string{"css", "scss", "less"}, InitOptions: map[string]any{"provideFormatter": true}},
	{Name: "json", Command: []string{"vscode-json-language-server", "--stdio"}, Languages: []string{"json", "jsonc"}, InitOptions: map[string]any{"provideFormatter": true}, Settings: jsonSettings},
	{Name: "emmet", Command: []string{"emmet-language-server", "--stdio"}, Languages: []string{"html", "css", "scss", "sass", "less", "javascriptreact", "typescriptreact", "vue", "svelte", "astro", "handlebars"}},
	{Name: "bash", Command: []string{"bash-language-server", "start"}, Languages: []string{"shellscript"}},
	{Name: "yaml", Command: []string{"yaml-language-server", "--stdio"}, Languages: []string{"yaml"}},
	{Name: "lua", Command: []string{"lua-language-server"}, Languages: []string{"lua"}},
	{Name: "svelte", Command: []string{"svelteserver", "--stdio"}, Languages: []string{"svelte"}},
	{Name: "zls", Command: []string{"zls"}, Languages: []string{"zig"}},
	{Name: "taplo", Command: []string{"taplo", "lsp", "stdio"}, Languages: []string{"toml"}},
	{Name: "terraform", Command: []string{"terraform-ls", "serve"}, Languages: []string{"terraform"}},
	{Name: "ruby", Command: []string{"ruby-lsp"}, Languages: []string{"ruby"}},
}

// override replaces what u sets.
func (s *Server) override(u Server) {
	s.Disabled = u.Disabled
	if u.Command != nil {
		s.Command, s.group = u.Command, ""
	}
	if u.Languages != nil {
		s.Languages = u.Languages
	}
	if u.LanguageID != "" {
		s.LanguageID = u.LanguageID
	}
	if u.Root != nil {
		s.Root = u.Root
	}
	if u.InitOptions != nil {
		s.InitOptions = u.InitOptions
	}
	if u.Settings != nil {
		s.Settings = u.Settings
	}
}

// allServers is the built-in list with the changes from settings.json.
func allServers() []Server {
	all := slices.Clone(builtinServers)
	names := make([]string, 0, len(settings.Servers))
	for name := range settings.Servers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		u := settings.Servers[name]
		if i := slices.IndexFunc(all, func(s Server) bool { return s.Name == name }); i >= 0 {
			all[i].override(u)
		} else {
			u.Name = name
			all = append(all, u)
		}
	}
	return all
}

func (s *Server) handles(l *Language) bool {
	return slices.Contains(s.Languages, l.ID) || slices.Contains(s.Languages, l.Base)
}

// languageID is what the server calls a language.
func (s *Server) languageID(l *Language) string {
	if s.LanguageID != "" {
		return s.LanguageID
	}
	if !slices.Contains(s.Languages, l.ID) && slices.Contains(s.Languages, l.Base) {
		return l.Base
	}
	return l.ID
}

// serversFor lists the installed servers to run for a language.
func serversFor(l *Language) (out []Server) {
	if settings.LSP != nil && !*settings.LSP {
		return nil
	}
	all := allServers()
	var want []Server
	if l.Servers == nil {
		for _, s := range all {
			if s.handles(l) {
				want = append(want, s)
			}
		}
	} else {
		for _, u := range *l.Servers { // the user's choice: a known server, changed perhaps, or a new one
			if i := slices.IndexFunc(all, func(s Server) bool { return s.Name == u.Name }); i >= 0 {
				s := all[i]
				s.override(u)
				s.group = ""
				want = append(want, s)
			} else {
				want = append(want, u)
			}
		}
	}
	groups := map[string]bool{}
	for _, s := range want {
		if s.Disabled || len(s.Command) == 0 || groups[s.group] {
			continue
		}
		// PATH only: opening a file must not run programs from its project.
		if p, err := exec.LookPath(s.Command[0]); err != nil || !filepath.IsAbs(p) {
			continue
		}
		if s.group != "" {
			groups[s.group] = true
		}
		out = append(out, s)
	}
	return out
}

// --- Protocol types ---------------------------------------------------------

type lspPos struct {
	Line      int `json:"line"`
	Character int `json:"character"` // UTF-16 units
}

type lspRange struct {
	Start lspPos `json:"start"`
	End   lspPos `json:"end"`
}

type textEdit struct {
	Range   lspRange `json:"range"`
	NewText string   `json:"newText"`
}

type capability bool // a provider is either a bool or an options object

func (c *capability) UnmarshalJSON(b []byte) error {
	*c = string(b) != "false" && string(b) != "null"
	return nil
}

type capabilities struct {
	TextDocumentSync   json.RawMessage
	CompletionProvider *struct {
		TriggerCharacters []string
		ResolveProvider   bool
	}
	SignatureHelpProvider *struct {
		TriggerCharacters, RetriggerCharacters []string
	}
	HoverProvider, DefinitionProvider, ReferencesProvider, RenameProvider capability
	CodeActionProvider, DocumentFormattingProvider                        capability
	DocumentRangeFormattingProvider                                       capability
}

const clientCapabilities = `{
"general": {"positionEncodings": ["utf-16"]},
"window": {"workDoneProgress": false},
"workspace": {"applyEdit": true, "configuration": true, "workspaceFolders": true, "workspaceEdit": {"documentChanges": true}},
"textDocument": {
 "synchronization": {"didSave": true},
 "publishDiagnostics": {"versionSupport": true},
 "completion": {"contextSupport": true, "insertTextMode": 2, "completionItem": {"snippetSupport": true, "documentationFormat": ["plaintext", "markdown"], "resolveSupport": {"properties": ["additionalTextEdits"]}}},
 "hover": {"contentFormat": ["markdown", "plaintext"]},
 "signatureHelp": {"signatureInformation": {"parameterInformation": {"labelOffsetSupport": true}, "activeParameterSupport": true}},
 "definition": {"linkSupport": true}, "references": {}, "rename": {}, "formatting": {}, "rangeFormatting": {},
 "codeAction": {"codeActionLiteralSupport": {"codeActionKind": {"valueSet": ["", "quickfix", "refactor", "source"]}}, "dataSupport": true, "resolveSupport": {"properties": ["edit"]}}
}}`

func utf16Len(s string) (n int) {
	for _, r := range s {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}

func toLSP(lines []string, p Pos) lspPos { return lspPos{p.Line, utf16Len(lines[p.Line][:p.Col])} }

// fromLSP converts a position, clamping ones that are out of range.
func fromLSP(lines []string, p lspPos) Pos {
	if p.Line < 0 {
		return Pos{}
	}
	if p.Line >= len(lines) {
		return Pos{len(lines) - 1, len(lines[len(lines)-1])}
	}
	s, n := lines[p.Line], 0
	for i, r := range s {
		if n >= p.Character {
			return Pos{p.Line, i}
		}
		n++
		if r > 0xffff {
			n++
		}
	}
	return Pos{p.Line, len(s)}
}

func fileURI(path string) string { return (&url.URL{Scheme: "file", Path: path}).String() }

func uriPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	return u.Path
}

// --- Client -----------------------------------------------------------------

// Client is one running server. Its fields belong to the UI goroutine; the
// reader and writer goroutines only touch the pipes.
type Client struct {
	app     *App
	server  Server
	root    string
	cmd     *exec.Cmd
	out     chan []byte
	exited  chan struct{}
	nextID  int
	pending map[int]func(json.RawMessage, error)
	ready   bool
	caps    capabilities
	sync    int // 0 none, 1 full, 2 incremental
	saveTxt bool
	docs    map[*Doc]*syncedDoc
}

type syncedDoc struct { // what the server knows about a document
	uri     string
	version int // LSP version
	buf     int // Buffer.Version
	lines   []string
}

func startClient(a *App, s Server, root string) (*Client, error) {
	c := &Client{app: a, server: s, root: root, out: make(chan []byte, 256), exited: make(chan struct{}),
		pending: map[int]func(json.RawMessage, error){}, docs: map[*Doc]*syncedDoc{}}
	c.cmd = exec.Command(s.Command[0], s.Command[1:]...)
	c.cmd.Dir = root
	c.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err1 := c.cmd.StdinPipe()
	out, err2 := c.cmd.StdoutPipe()
	tail := &tailWriter{}
	c.cmd.Stderr = tail
	if err := errors.Join(err1, err2); err != nil {
		return nil, err
	}
	if err := c.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		for {
			select {
			case msg := <-c.out:
				if _, err := fmt.Fprintf(in, "Content-Length: %d\r\n\r\n%s", len(msg), msg); err != nil {
					return
				}
			case <-c.exited:
				return
			}
		}
	}()
	go func() {
		r := bufio.NewReaderSize(out, 64*1024)
		for {
			msg, err := readMessage(r)
			if err != nil {
				break
			}
			a.post <- func() { c.receive(msg) }
		}
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM) // it can't talk to us any more
		_ = c.cmd.Wait()
		close(c.exited)
		a.post <- func() { a.lspExited(c, tail.last()) }
	}()

	c.request("initialize", map[string]any{
		"processId": os.Getpid(), "clientInfo": map[string]string{"name": "ced"},
		"rootUri": fileURI(root), "rootPath": root,
		"workspaceFolders":      []any{map[string]string{"uri": fileURI(root), "name": filepath.Base(root)}},
		"capabilities":          json.RawMessage(clientCapabilities),
		"initializationOptions": s.InitOptions,
	}, c.initialized)
	return c, nil
}

// tailWriter remembers the end of stderr, to explain a crash.
type tailWriter struct{ buf []byte }

func (t *tailWriter) Write(b []byte) (int, error) {
	t.buf = append(t.buf, b...)
	if n := len(t.buf) - 2000; n > 0 {
		t.buf = slices.Clone(t.buf[n:])
	}
	return len(b), nil
}

func (t *tailWriter) last() string { // only after Wait
	s := strings.TrimSpace(string(t.buf))
	return s[strings.LastIndexByte(s, '\n')+1:]
}

func readMessage(r *bufio.Reader) ([]byte, error) {
	size := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			if size >= 0 {
				break
			}
			continue
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(k, "Content-Length") {
			if size, err = strconv.Atoi(strings.TrimSpace(v)); err != nil || size < 0 || size > 256<<20 {
				return nil, errors.New("bad Content-Length")
			}
		}
	}
	msg := make([]byte, size)
	_, err := io.ReadFull(r, msg)
	return msg, err
}

func (c *Client) send(msg map[string]any) bool {
	msg["jsonrpc"] = "2.0"
	b, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	select {
	case c.out <- b:
		return true
	default: // it stopped reading; waiting would freeze the editor
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
		return false
	}
}

func (c *Client) notify(method string, params any) {
	c.send(map[string]any{"method": method, "params": params})
}

func (c *Client) request(method string, params any, done func(json.RawMessage, error)) {
	c.nextID++
	c.pending[c.nextID] = done
	c.send(map[string]any{"id": c.nextID, "method": method, "params": params})
}

func (c *Client) initialized(res json.RawMessage, err error) {
	a := c.app
	var v struct{ Capabilities capabilities }
	if err == nil {
		err = json.Unmarshal(res, &v)
	}
	if err != nil {
		a.say("%s: %v", c.server.Name, err)
		return
	}
	c.caps = v.Capabilities
	var opts struct {
		Change int
		Save   json.RawMessage
	}
	if json.Unmarshal(c.caps.TextDocumentSync, &c.sync) != nil && json.Unmarshal(c.caps.TextDocumentSync, &opts) == nil {
		c.sync = opts.Change
		c.saveTxt = strings.Contains(strings.ReplaceAll(string(opts.Save), " ", ""), `"includeText":true`)
	}
	c.ready = true
	c.notify("initialized", struct{}{})
	conf := c.server.Settings
	if conf == nil {
		conf = struct{}{}
	}
	c.notify("workspace/didChangeConfiguration", map[string]any{"settings": conf})
}

func (c *Client) receive(b []byte) {
	var m struct {
		ID     json.RawMessage
		Method string
		Params json.RawMessage
		Result json.RawMessage
		Error  *struct{ Message string }
	}
	if json.Unmarshal(b, &m) != nil {
		return
	}
	switch {
	case m.Method != "" && m.ID != nil:
		result, ok := c.serve(m.Method, m.Params)
		reply := map[string]any{"id": m.ID, "result": result}
		if !ok {
			reply = map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "not supported"}}
		}
		c.send(reply)
	case m.Method == "textDocument/publishDiagnostics":
		c.gotDiagnostics(m.Params)
	case m.Method == "window/showMessage":
		var p struct {
			Type    int
			Message string
		}
		if json.Unmarshal(m.Params, &p) == nil && p.Type == 1 {
			c.app.say("%s: %s", c.server.Name, firstLine(p.Message))
		}
	case m.ID != nil:
		id, err := strconv.Atoi(string(m.ID))
		done := c.pending[id]
		if err != nil || done == nil {
			return
		}
		delete(c.pending, id)
		if m.Error != nil {
			done(nil, errors.New(firstLine(m.Error.Message)))
		} else {
			done(m.Result, nil)
		}
	}
}

func firstLine(s string) string { s, _, _ = strings.Cut(strings.TrimSpace(s), "\n"); return s }

// serve answers a request from the server.
func (c *Client) serve(method string, params json.RawMessage) (any, bool) {
	switch method {
	case "workspace/configuration":
		var p struct{ Items []struct{ Section string } }
		_ = json.Unmarshal(params, &p)
		out := make([]any, len(p.Items))
		for i, it := range p.Items {
			v := c.server.Settings
			for _, key := range strings.Split(it.Section, ".") {
				if m, ok := v.(map[string]any); ok && key != "" {
					v = m[key]
				}
			}
			out[i] = v
		}
		return out, true
	case "workspace/workspaceFolders":
		return []any{map[string]string{"uri": fileURI(c.root), "name": filepath.Base(c.root)}}, true
	case "workspace/applyEdit":
		var p struct{ Edit workspaceEdit }
		err := json.Unmarshal(params, &p)
		if err == nil {
			_, err = c.applyEdit(p.Edit)
		}
		if err != nil {
			c.app.say("%s: %v", c.server.Name, err)
			return map[string]any{"applied": false, "failureReason": err.Error()}, true
		}
		return map[string]any{"applied": true}, true
	case "client/registerCapability", "client/unregisterCapability", "window/workDoneProgress/create", "window/showMessageRequest",
		"workspace/semanticTokens/refresh", "workspace/diagnostic/refresh", "workspace/inlayHint/refresh", "workspace/codeLens/refresh":
		return nil, true
	}
	return nil, false
}

// stop asks the server to leave and makes sure it does.
func (c *Client) stop() {
	if c.ready {
		c.request("shutdown", nil, func(json.RawMessage, error) {})
		c.notify("exit", nil)
	}
	wait := 300 * time.Millisecond
	if !c.ready {
		wait = 0
	}
	select {
	case <-c.exited:
	case <-time.After(wait):
	}
	_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL) // and whatever it started
}

// --- Documents --------------------------------------------------------------

const (
	syncDelay  = 150 * time.Millisecond // how long typing must pause
	maxLSPSize = 4 << 20
)

// clientsFor starts or finds the servers for a document.
func (a *App) clientsFor(d *Doc) (out []*Client) {
	if d.Path == "" || d.size > maxLSPSize {
		return nil
	}
	outside := a.rel(d.Path) == d.Path
	for _, s := range serversFor(d.Lang) {
		root := a.root
		if outside {
			root = filepath.Dir(d.Path)
		}
		if r := findUp(filepath.Dir(d.Path), s.Root); r != "" {
			root = r
		}
		i := slices.IndexFunc(a.clients, func(c *Client) bool { return sameServer(c.server, s) && c.root == root })
		if i < 0 && outside { // a library opened by "go to definition" belongs to the server that led there
			i = slices.IndexFunc(a.clients, func(c *Client) bool { return sameServer(c.server, s) })
		}
		if i >= 0 {
			out = append(out, a.clients[i])
			continue
		}
		if a.lspCrashes[s.Name] >= 3 {
			continue
		}
		c, err := startClient(a, s, root)
		if err != nil {
			a.lspCrashes[s.Name] = 3
			a.say("Can't start %s: %v", s.Name, err)
			continue
		}
		a.clients = append(a.clients, c)
		out = append(out, c)
	}
	return out
}

func findUp(dir string, markers []string) string {
	for len(markers) > 0 {
		for _, m := range markers {
			if _, err := os.Stat(filepath.Join(dir, m)); err == nil {
				return dir
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			break
		}
		dir = up
	}
	return ""
}

func (a *App) lspExited(c *Client, why string) {
	i := slices.Index(a.clients, c)
	if i < 0 {
		return
	}
	a.clients = slices.Delete(a.clients, i, i+1)
	a.lspCrashes[c.server.Name]++
	if !c.ready {
		a.lspCrashes[c.server.Name] = 3 // it never worked; don't keep trying
	}
	a.say("%s stopped. %s", c.server.Name, why)
	a.eachView(func(_ *Pane, _ int, v *View) bool {
		if d := v.Doc; d != nil && slices.Contains(d.clients, c) {
			d.clients, d.lspKey = nil, "" // finds its servers again
			delete(d.diags, c)
		}
		return true
	})
	if a.comp != nil {
		a.comp = nil
	}
}

func (a *App) stopClients() {
	done := make(chan struct{})
	for _, c := range a.clients {
		go func() { c.stop(); done <- struct{}{} }()
	}
	for range a.clients {
		<-done
	}
	a.clients = nil
}

// syncDocs tells servers about opened, changed and closed documents. Changes
// wait for a pause in typing unless now is set; it returns how long to wait.
func (a *App) syncDocs(now bool) (wait time.Duration) {
	open := map[*Doc]bool{}
	a.eachView(func(_ *Pane, _ int, v *View) bool {
		d := v.Doc
		if d == nil || open[d] {
			return true
		}
		open[d] = true
		if key := d.Path + "\x00" + d.Lang.ID; d.lspKey != key {
			for _, c := range d.clients {
				c.close(d)
			}
			d.lspKey, d.diags = key, nil
			d.clients = a.clientsFor(d)
		}
		for _, c := range d.clients {
			if !c.ready {
				continue
			}
			s := c.docs[d]
			if s == nil {
				s = &syncedDoc{uri: fileURI(d.Path), version: 1, buf: d.Buf.Version, lines: slices.Clone(d.Buf.Lines)}
				c.docs[d] = s
				c.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
					"uri": s.uri, "languageId": c.server.languageID(d.Lang), "version": 1, "text": d.Buf.String(),
				}})
			} else if s.buf != d.Buf.Version {
				if left := syncDelay - time.Since(d.editedAt); !now && left > 0 {
					if wait == 0 || left < wait {
						wait = left
					}
					continue
				}
				c.change(d, s)
			}
		}
		return true
	})
	for _, c := range a.clients {
		for d := range c.docs {
			if !open[d] {
				c.close(d)
			}
		}
	}
	return wait
}

func (c *Client) close(d *Doc) {
	if s := c.docs[d]; s != nil {
		c.notify("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": s.uri}})
		delete(c.docs, d)
	}
}

// change sends the lines that differ from what the server has.
func (c *Client) change(d *Doc, s *syncedDoc) {
	s.version++
	s.buf = d.Buf.Version
	old, lines := s.lines, d.Buf.Lines
	s.lines = slices.Clone(lines)
	var ev any
	switch c.sync {
	case 0:
		return
	case 1:
		ev = map[string]any{"text": d.Buf.String()}
	default:
		top := 0
		for top < min(len(old), len(lines)) && old[top] == lines[top] {
			top++
		}
		end, oldEnd := len(lines), len(old)
		for end > top && oldEnd > top && old[oldEnd-1] == lines[end-1] {
			end--
			oldEnd--
		}
		if top == end && top == oldEnd {
			return
		}
		// Whole lines from..to, with the break before or after them.
		text := strings.Join(lines[top:end], "\n")
		r := lspRange{lspPos{top, 0}, lspPos{oldEnd, 0}}
		if oldEnd < len(old) {
			if end > top {
				text += "\n"
			}
		} else {
			last := len(old) - 1
			r.End = lspPos{last, utf16Len(old[last])}
			if top > 0 {
				r.Start = lspPos{top - 1, utf16Len(old[top-1])}
				if end > top {
					text = "\n" + text
				}
			}
		}
		ev = map[string]any{"range": r, "text": text}
	}
	c.notify("textDocument/didChange", map[string]any{
		"textDocument": map[string]any{"uri": s.uri, "version": s.version}, "contentChanges": []any{ev},
	})
}

func (a *App) didSave(d *Doc) {
	a.syncDocs(true)
	for _, c := range d.clients {
		s := c.docs[d]
		if s == nil {
			continue
		}
		p := map[string]any{"textDocument": map[string]any{"uri": s.uri}}
		if c.saveTxt {
			p["text"] = d.Buf.String()
		}
		c.notify("textDocument/didSave", p)
	}
}

// --- Edits ------------------------------------------------------------------

type workspaceEdit struct {
	Changes         map[string][]textEdit
	DocumentChanges []struct {
		Kind         string // create, rename, delete
		TextDocument struct {
			URI     string
			Version *int
		}
		Edits []textEdit
	}
}

// applyEdits changes a document as one undo step. Positions refer to the text
// before any of the edits.
func (d *Doc) applyEdits(edits []textEdit) error {
	type edit struct {
		from, to Pos
		text     string
	}
	list := make([]edit, len(edits))
	for i, e := range edits {
		list[i] = edit{fromLSP(d.Buf.Lines, e.Range.Start), fromLSP(d.Buf.Lines, e.Range.End), strings.ReplaceAll(e.NewText, "\r\n", "\n")}
	}
	slices.SortStableFunc(list, func(a, b edit) int {
		if a.from.Less(b.from) {
			return -1
		} else if b.from.Less(a.from) {
			return 1
		}
		return 0
	})
	for i, e := range list {
		if e.to.Less(e.from) || i > 0 && e.from.Less(list[i-1].to) {
			return errors.New("the server sent overlapping edits")
		}
	}
	cursor := Pos{}
	if len(d.views) > 0 {
		cursor = d.views[0].Pos
	}
	d.Buf.Group(func() {
		for _, e := range slices.Backward(list) {
			if d.Buf.Text(e.from, e.to) != e.text {
				d.Buf.Replace(e.from, e.to, e.text, cursor)
			}
		}
	})
	return nil
}

// applyEdit changes files: open ones stay unsaved so they can be undone,
// others are written to disk. Only files of the project may change.
func (c *Client) applyEdit(w workspaceEdit) (string, error) {
	byPath := map[string][]textEdit{}
	for uri, e := range w.Changes {
		byPath[uriPath(uri)] = append(byPath[uriPath(uri)], e...)
	}
	a := c.app
	open := map[string]*Doc{}
	a.eachView(func(_ *Pane, _ int, v *View) bool {
		if v.Doc != nil && v.Doc.Path != "" {
			open[v.Doc.Path] = v.Doc
		}
		return true
	})
	for _, dc := range w.DocumentChanges {
		if dc.Kind != "" {
			return "", errors.New("creating or moving files is not supported")
		}
		p := uriPath(dc.TextDocument.URI)
		if d := open[p]; d != nil && dc.TextDocument.Version != nil && c.docs[d] != nil && *dc.TextDocument.Version != c.docs[d].version {
			return "", errors.New("the text changed meanwhile")
		}
		byPath[p] = append(byPath[p], dc.Edits...)
	}
	closed := map[string]*Doc{}
	for p := range byPath { // check everything before changing anything
		if d := open[p]; d != nil {
			if s := c.docs[d]; s != nil && s.buf != d.Buf.Version {
				return "", errors.New("the text changed meanwhile")
			}
			continue
		}
		in := func(dir string) bool { return strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/") }
		if !in(a.root) && !in(c.root) || absPath("/", p) != p {
			return "", fmt.Errorf("refused to change %s outside the project", p)
		}
		d, err := openDoc(p)
		if err != nil {
			return "", err
		}
		closed[p] = d
	}
	var saved []any
	for p, edits := range byPath {
		d := open[p]
		if d == nil {
			d = closed[p]
		}
		if err := d.applyEdits(edits); err != nil {
			return "", err
		}
		if closed[p] != nil {
			if err := d.Save(); err != nil {
				return "", fmt.Errorf("%s: %w", a.rel(p), err)
			}
			saved = append(saved, map[string]any{"uri": fileURI(p), "type": 2})
		}
	}
	if saved != nil {
		c.notify("workspace/didChangeWatchedFiles", map[string]any{"changes": saved})
	}
	msg := fmt.Sprintf("Changed %d file", len(byPath))
	if len(byPath) != 1 {
		msg += "s"
	}
	if len(saved) > 0 {
		msg += fmt.Sprintf(" (%d not open here, saved to disk)", len(saved))
	}
	return msg, nil
}

// --- Diagnostics ------------------------------------------------------------

type Diag struct {
	From, To Pos
	Severity int // 1 error, 2 warning, 3 info, 4 hint
	Message  string
	raw      json.RawMessage
}

func (c *Client) gotDiagnostics(params json.RawMessage) {
	var p struct {
		URI         string
		Version     *int
		Diagnostics []json.RawMessage
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	path := uriPath(p.URI)
	for d, s := range c.docs {
		if d.Path != path || p.Version != nil && *p.Version < s.version {
			continue
		}
		var list []Diag
		for _, raw := range p.Diagnostics {
			var v struct {
				Range    lspRange
				Severity int
				Source   string
				Message  string
			}
			if json.Unmarshal(raw, &v) != nil {
				continue
			}
			if v.Severity == 0 {
				v.Severity = 1
			}
			g := Diag{fromLSP(s.lines, v.Range.Start), fromLSP(s.lines, v.Range.End), v.Severity, strings.TrimSpace(v.Message), raw}
			g.From, g.To = d.clamp(g.From), d.clamp(g.To)
			if !g.From.Less(g.To) { // make empty ranges visible
				g.To = g.From
				_, n := utf8.DecodeRuneInString(d.Buf.Lines[g.From.Line][g.From.Col:])
				g.To.Col += n
			}
			list = append(list, g)
		}
		if d.diags == nil {
			d.diags = map[*Client][]Diag{}
		}
		d.diags[c] = list
	}
}

func (d *Doc) clamp(p Pos) Pos {
	p.Line = max(0, min(p.Line, len(d.Buf.Lines)-1))
	p.Col = max(0, min(p.Col, len(d.Buf.Lines[p.Line])))
	return p
}

// allDiags lists problems in order of position.
func (d *Doc) allDiags() (out []Diag) {
	for _, l := range d.diags {
		out = append(out, l...)
	}
	slices.SortStableFunc(out, func(a, b Diag) int {
		if a.From != b.From {
			if a.From.Less(b.From) {
				return -1
			}
			return 1
		}
		return a.Severity - b.Severity
	})
	return out
}
