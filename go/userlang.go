package main

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	textmate "github.com/eugenioenko/textmate-go"
	"github.com/eugenioenko/textmate-go/grammars"
	"github.com/tidwall/jsonc"
)

// Users add and change languages in folders, <config>/languages/<id>/, that
// hold a language.json and the files it names. A folder called like a built-in
// language changes that one.

//go:embed languages/language.schema.json
var languageSchema []byte

type langDef struct {
	Schema        string `json:"$schema"`
	Name          string
	Extensions    []string
	Filenames     []string
	Extends       string
	Grammar       string
	Configuration json.RawMessage
	Formatter     commandList
	LSP           *serverList
	TabSize       int
	UseTabs       *bool

	id, dir string
	raw     *textmate.RawGrammar // its own grammar, if it has one
	rules   map[string]json.RawMessage
}

// strict decodes JSON with comments and refuses keys that don't exist, since
// those are typos.
func strict(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(jsonc.ToJSON(b)))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("text after the end")
	}
	return nil
}

// commandList is ["cmd", "arg"], a list of those, or false for none. Empty
// but not nil means none.
type commandList [][]string

func (c *commandList) UnmarshalJSON(b []byte) error {
	var one []string
	switch {
	case string(b) == "null":
	case string(b) == "false":
		*c = commandList{}
	case json.Unmarshal(b, &one) == nil:
		if len(one) == 0 {
			return errors.New("formatter: the command is empty")
		}
		*c = commandList{one}
	default:
		var many [][]string
		if json.Unmarshal(b, &many) != nil || slices.ContainsFunc(many, func(x []string) bool { return len(x) == 0 }) {
			return errors.New(`formatter: use ["command", "argument"], a list of those, or false`)
		}
		*c = many
	}
	return nil
}

// serverList is a server, the name of a known one, a list of both, or false.
type serverList []Server

func (l *serverList) UnmarshalJSON(b []byte) error {
	*l = serverList{}
	if string(b) == "false" {
		return nil
	}
	items := []json.RawMessage{b}
	if b[0] == '[' {
		if err := json.Unmarshal(b, &items); err != nil {
			return err
		}
	}
	for _, it := range items {
		var s Server
		if json.Unmarshal(it, &s.Name) != nil {
			if err := strict(it, &s); err != nil {
				return fmt.Errorf("lsp: %w", err)
			}
		}
		if s.Name == "" && len(s.Command) > 0 {
			s.Name = filepath.Base(s.Command[0])
		}
		if s.Name == "" {
			return errors.New("lsp: a server needs a command or the name of a built-in one")
		}
		*l = append(*l, s)
	}
	return nil
}

// --- Loading ----------------------------------------------------------------

type userLanguages struct {
	defs     []*langDef // by ID
	problems []string
}

var loadedLangs *userLanguages // nil until needed

func userLangs() *userLanguages {
	if loadedLangs == nil {
		loadedLangs = &userLanguages{}
		dirs, _ := os.ReadDir(configPath("languages"))
		for _, e := range dirs {
			dir := configPath("languages", e.Name())
			if st, err := os.Stat(dir); err != nil || !st.IsDir() {
				continue
			}
			d, err := loadLangDef(dir)
			if err != nil {
				loadedLangs.problems = append(loadedLangs.problems, fmt.Sprintf("Language %s: %v", e.Name(), err))
			}
			if d != nil {
				loadedLangs.defs = append(loadedLangs.defs, d)
			}
		}
	}
	return loadedLangs
}

func (u *userLanguages) find(id string) *langDef {
	for _, d := range u.defs {
		if d.id == id {
			return d
		}
	}
	return nil
}

// loadLangDef reads one folder. With an error it may still return what was
// usable, so that one mistake doesn't turn off the whole language.
func loadLangDef(dir string) (*langDef, error) {
	d := &langDef{dir: dir, id: filepath.Base(dir)}
	b, err := os.ReadFile(filepath.Join(dir, "language.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // not a language yet
	}
	if err == nil {
		err = strict(b, d)
	}
	if err != nil {
		return nil, fmt.Errorf("language.json: %w", reason(err))
	}
	var problems []error
	bad := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }

	if d.Extends != "" {
		if _, _, ok := builtinLanguage(d.Extends); !ok {
			bad("extends: there is no built-in language %q", d.Extends)
			d.Extends = ""
		}
	}
	if d.TabSize < 0 || d.TabSize > 16 {
		bad("tabSize: must be between 1 and 16")
		d.TabSize = 0
	}

	file := d.Grammar
	if file == "" {
		if found, _ := filepath.Glob(filepath.Join(globEscape(dir), "*.tmLanguage.json")); len(found) == 1 {
			file = filepath.Base(found[0])
		} else if len(found) > 1 {
			bad("grammar: there are several .tmLanguage.json files; name one")
		}
	}
	if file != "" && !grammars.Has(file) {
		b, err := os.ReadFile(d.path(file))
		if err == nil {
			d.raw, err = textmate.ParseRawGrammar(jsonc.ToJSON(b))
		}
		if err == nil && d.raw.ScopeName == "" {
			err, d.raw = errors.New("it has no scopeName"), nil
		}
		if err != nil {
			d.raw = nil
			bad("grammar %s: %w", file, reason(err))
		} else {
			d.Grammar = d.raw.ScopeName
		}
	}

	conf, where := []byte(d.Configuration), "configuration"
	var name string
	if conf == nil {
		name = "language-configuration.json"
		if _, err := os.Stat(d.path(name)); err != nil {
			name = ""
		}
	} else if json.Unmarshal(conf, &name) == nil && name == "" {
		conf = nil
	}
	if name != "" {
		where = name
		if conf, err = os.ReadFile(d.path(name)); err != nil {
			bad("configuration %s: %w", name, reason(err))
		}
	}
	if conf != nil {
		rules := map[string]json.RawMessage{}
		badPatterns = nil
		err := json.Unmarshal(jsonc.ToJSON(conf), &rules)
		if err == nil {
			err = json.Unmarshal(jsonc.ToJSON(conf), &Language{})
		}
		if err != nil {
			bad("%s: %w", where, err)
		} else {
			d.rules = rules
			for _, p := range badPatterns {
				bad("%s: pattern %s", where, p)
			}
		}
	}

	local := func(cmd []string) {
		if len(cmd) > 0 && strings.HasPrefix(cmd[0], "./") {
			cmd[0] = filepath.Join(dir, cmd[0])
		}
	}
	for _, c := range d.Formatter {
		local(c)
	}
	if d.LSP != nil {
		for _, s := range *d.LSP {
			local(s.Command)
			if len(s.Command) == 0 && !slices.ContainsFunc(allServers(), func(x Server) bool { return x.Name == s.Name }) {
				bad("lsp: there is no built-in server %q", s.Name)
			}
		}
	}
	return d, errors.Join(problems...)
}

func globEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(s)
}

func (d *langDef) path(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(d.dir, name)
}

// userLangFor finds the folder that claims a file name. Longer extensions win.
func (u *userLanguages) forFile(base string) *langDef {
	base = strings.ToLower(base)
	var best *langDef
	size := 0
	for _, d := range u.defs {
		for _, f := range d.Filenames {
			if strings.ToLower(f) == base {
				return d
			}
		}
		for _, e := range d.Extensions {
			e = "." + strings.ToLower(strings.TrimPrefix(e, "."))
			if len(e) > max(1, size) && strings.HasSuffix(base, e) {
				best, size = d, len(e)
			}
		}
	}
	return best
}

// langStamp changes when anything in the language folders does.
func langStamp() string {
	var b strings.Builder
	files, _ := filepath.Glob(filepath.Join(globEscape(configPath("languages")), "*", "*"))
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			fmt.Fprintln(&b, f, st.Size(), st.ModTime().UnixNano())
		}
	}
	return b.String()
}

// --- Editing ----------------------------------------------------------------

// watchLanguages applies changes to the language folders, whoever made them.
func (a *App) watchLanguages() {
	stamp := langStamp()
	if stamp == a.langStamp {
		return
	}
	a.langStamp = stamp
	loadedLangs, theRegistry = nil, nil
	clear(languages)
	inUse := map[*Client]bool{}
	var docs []*Doc
	a.eachView(func(_ *Pane, _ int, v *View) bool {
		d := v.Doc
		if d == nil || slices.Contains(docs, d) {
			return true
		}
		docs = append(docs, d)
		d.setPath(d.Path)
		d.detectIndent()
		d.lspKey = "" // looks for its servers again
		for _, s := range serversFor(d.Lang) {
			for _, c := range d.clients {
				inUse[c] = inUse[c] || sameServer(c.server, s)
			}
		}
		return true
	})
	for _, c := range slices.Clone(a.clients) { // servers that were changed start anew
		known := slices.ContainsFunc(allServers(), func(s Server) bool { return sameServer(s, c.server) })
		if !known && !inUse[c] {
			a.clients = slices.DeleteFunc(a.clients, func(x *Client) bool { return x == c })
			for _, d := range docs {
				d.clients = slices.DeleteFunc(d.clients, func(x *Client) bool { return x == c })
				delete(d.diags, c)
			}
			go c.stop()
		}
	}
	clear(a.lspCrashes)
	a.comp, a.sig, a.pop = nil, nil, nil
	if p := userLangs().problems; len(p) > 0 {
		a.say("%s", firstLine(p[0]))
	} else {
		a.say("Languages reloaded")
	}
}

func sameServer(a, b Server) bool {
	return a.Name == b.Name && a.LanguageID == b.LanguageID && slices.Equal(a.Command, b.Command) &&
		reflect.DeepEqual(a.Settings, b.Settings) && reflect.DeepEqual(a.InitOptions, b.InitOptions)
}

// pickLanguage offers every language for editing, the current one first.
func (a *App) pickLanguage() {
	const fresh = "New language..."
	labels, ids := []string{}, []string{}
	add := func(id, name, note string) {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
			labels = append(labels, fmt.Sprintf("%s  [%s]%s", name, id, note))
		}
	}
	if v := a.cur(); v != nil && v.Doc.Lang.ID != "plaintext" {
		add(v.Doc.Lang.ID, v.Doc.Lang.Name, "  this file")
	}
	labels, ids = append(labels, fresh), append(ids, "")
	for _, d := range userLangs().defs {
		add(d.id, languageByID(d.id).Name, "  in your config")
	}
	infos := grammars.Infos()
	slices.SortFunc(infos, func(x, y grammars.GrammarInfo) int {
		return strings.Compare(strings.ToLower(x.DisplayName), strings.ToLower(y.DisplayName))
	})
	for _, i := range infos {
		add(catalogID(i.ID), i.DisplayName, "")
	}
	a.pick(labels, func(i int) {
		if ids[i] == "" {
			a.setMode(modeNewLanguage)
		} else {
			a.editLanguage(ids[i])
		}
	})
}

// editLanguage opens a language's folder, creating it when there is none.
func (a *App) editLanguage(id string) {
	main := configPath("languages", id, "language.json")
	if _, err := os.Lstat(main); err != nil {
		if err := writeNew(main, overrideTemplate(languageByID(id))); err != nil {
			a.say("Can't create %s: %v", main, reason(err))
			return
		}
	}
	a.openPath(absPath("/", main))
}

func languageID(name string) string {
	s := strings.NewReplacer("+", "p", "#", "sharp", " ", "-", "_", "-").Replace(strings.ToLower(strings.TrimSpace(name)))
	return strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return -1
	}, s), "-")
}

// newLanguage writes a folder with files that already work, to start from.
func (a *App) newLanguage(name string) {
	name, id := strings.TrimSpace(name), languageID(name)
	if id == "" {
		a.say("A language needs a name with letters or digits")
		return
	}
	_, _, builtin := builtinLanguage(id)
	if _, err := os.Lstat(configPath("languages", id, "language.json")); err == nil || builtin {
		a.editLanguage(id)
		a.say("%s exists already; this changes it", name)
		return
	}
	ext := "." + id
	if v := a.cur(); v != nil && v.Doc.Lang.ID == "plaintext" { // most likely about the file at hand
		if e := filepath.Ext(v.Doc.Path); len(e) > 1 && e != ".txt" {
			ext = e
		}
	}
	quoted := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	fill := strings.NewReplacer("@NAME@", quoted(name), "@EXT@", quoted(ext), "@ID@", id)
	files := [][2]string{
		{"language-configuration.json", starterRules}, {id + ".tmLanguage.json", starterGrammar}, {"language.json", starterLanguage},
	}
	for _, f := range files {
		p := configPath("languages", id, f[0])
		if err := writeNew(p, fill.Replace(f[1])); err != nil && !errors.Is(err, fs.ErrExist) {
			a.say("Can't create %s: %v", p, reason(err))
			return
		}
	}
	for _, f := range files { // language.json comes last and so ends up in front
		a.openPath(absPath("/", configPath("languages", id, f[0])))
	}
	a.watchLanguages()
	a.say("%s files now use %s", ext, name)
}

// tilde shortens paths in the home folder for display.
func tilde(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "/" && strings.HasPrefix(p, home+"/") {
		return "~" + p[len(home):]
	}
	return p
}

func writeNew(p, text string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}

// overrideTemplate shows what a built-in language does now, commented out.
func overrideTemplate(l *Language) string {
	show := func(v any) string {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		_ = e.Encode(v)
		return strings.TrimSpace(b.String())
	}
	var formatter any = []string{"my-formatter", "{file}"}
	if f := formattersOf(l); len(f) == 1 {
		formatter = f[0]
	} else if len(f) > 1 {
		formatter = f
	}
	var servers []string
	for _, s := range allServers() {
		if s.handles(l) {
			servers = append(servers, s.Name)
		}
	}
	if servers == nil {
		servers = []string{"emmet"}
	}
	tab, tabs := l.TabSize, l.UseTabs != nil && *l.UseTabs
	if tab == 0 {
		tab = settings.TabSize
	}
	return fmt.Sprintf(`// Changes to %s. Uncomment what you want different; the rest stays built in.
// Changes apply when you save.
{
  // More files that belong to this language:
  // "extensions": [".example"],
  // "filenames": ["Examplefile"],

  // Reads the file on stdin, writes the result to stdout:
  // "formatter": %s,

  // Names of built-in servers, or your own:
  // { "name": "mine", "command": ["my-server", "--stdio"], "settings": {} }
  // "lsp": %s,

  // For files that don't show their own style:
  // "tabSize": %d,
  // "useTabs": %v,

  // Editing rules in VS Code's format. Each key given here replaces the
  // built-in one. A file name works too.
  // "configuration": {
  //   "comments": { "lineComment": %s }
  // },

  // A TextMate grammar in this folder, to replace the highlighting:
  // "grammar": "my.tmLanguage.json"
}
`, l.Name, show(formatter), show(servers), tab, tabs, show(cmp.Or(string(l.Comments.LineComment), "//")))
}

const starterLanguage = `// Everything is optional. Changes apply when you save.
{
  "name": @NAME@,
  "extensions": [@EXT@],
  // "filenames": ["Examplefile"],

  // Start from a built-in language instead of from scratch. Delete the two
  // other files in this folder, or the lines below, to inherit those parts:
  // "extends": "c",

  // Highlighting: a TextMate grammar. VS Code extensions for a language
  // usually contain one. A built-in one works too, such as "source.c".
  "grammar": "@ID@.tmLanguage.json",

  // Comments, brackets, indentation and folding, in VS Code's format:
  "configuration": "language-configuration.json",

  // Reads the file on stdin, writes the result to stdout:
  // "formatter": ["my-formatter", "--stdin", "{file}"],

  // Language server, started when it is installed:
  // "lsp": { "command": ["my-language-server", "--stdio"], "root": ["project.file"] },

  "tabSize": 4,
  "useTabs": false
}
`

const starterRules = `{
  "comments": { "lineComment": "//", "blockComment": ["/*", "*/"] },
  "brackets": [["{", "}"], ["[", "]"], ["(", ")"]],
  "autoClosingPairs": [
    ["{", "}"], ["[", "]"], ["(", ")"],
    { "open": "\"", "close": "\"", "notIn": ["string", "comment"] }
  ],
  // Regular expressions tested against a line. The line after a match goes in,
  // a line that matches the second one goes out.
  "indentationRules": {
    "increaseIndentPattern": "^.*[{\\[(]\\s*$",
    "decreaseIndentPattern": "^\\s*[}\\])]"
  },
  "folding": { "markers": { "start": "^\\s*//\\s*#?region\\b", "end": "^\\s*//\\s*#?endregion\\b" } }
}
`

const starterGrammar = `{
  "name": @NAME@,
  "scopeName": "source.@ID@",
  // Themes give colors to these names: comment, string, constant.numeric,
  // keyword, storage.type, entity.name.function, entity.name.type, variable...
  "patterns": [
    { "name": "comment.line.double-slash.@ID@", "match": "//.*$" },
    { "name": "comment.block.@ID@", "begin": "/\\*", "end": "\\*/" },
    {
      "name": "string.quoted.double.@ID@", "begin": "\"", "end": "\"|$",
      "patterns": [{ "name": "constant.character.escape.@ID@", "match": "\\\\." }]
    },
    { "name": "constant.numeric.@ID@", "match": "\\b\\d[\\w.]*\\b" },
    { "name": "constant.language.@ID@", "match": "\\b(true|false|null|nil)\\b" },
    { "name": "keyword.control.@ID@", "match": "\\b(if|else|for|while|return|break|continue|import)\\b" },
    { "name": "storage.type.@ID@", "match": "\\b(fn|func|function|let|var|const|struct|enum|type)\\b" },
    { "name": "entity.name.function.@ID@", "match": "\\b[A-Za-z_]\\w*(?=\\s*\\()" },
    { "name": "entity.name.type.@ID@", "match": "\\b[A-Z]\\w*\\b" }
  ]
}
`
