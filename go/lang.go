package main

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/eugenioenko/regexp2/v2"
	textmate "github.com/eugenioenko/textmate-go"
	"github.com/eugenioenko/textmate-go/grammars"
)

// Editing rules use VS Code's language-configuration.json format. The embedded
// set comes from VS Code (see languages/gen.py); users add their own in
// folders (see userlang.go).

//go:embed languages/languages.json
var languagesJSON []byte

// Regex is a JavaScript regular expression: "pattern" or {pattern, flags}.
type Regex struct{ re *regexp2.Regexp }

func (r *Regex) UnmarshalJSON(b []byte) error {
	var v struct{ Pattern, Flags string }
	if json.Unmarshal(b, &v.Pattern) != nil {
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
	}
	if strings.Contains(v.Flags, "i") {
		v.Pattern = "(?i)" + v.Pattern
	}
	// .NET syntax reads "\w-." inside a set as a bad range; JavaScript doesn't.
	p := strings.NewReplacer(`\w-.`, `\w\-.`, `\d-.`, `\d\-.`).Replace(v.Pattern)
	re, err := regexp2.Compile(p)
	if err != nil {
		badPatterns = append(badPatterns, v.Pattern+": "+err.Error())
		return nil // one bad rule shouldn't disable the language
	}
	re.MatchTimeout = 20 * time.Millisecond
	r.re = re
	return nil
}

var badPatterns []string

func (r *Regex) Match(s string) bool {
	if r == nil || r.re == nil || len(s) > 2000 {
		return false
	}
	ok, err := r.re.MatchString(s)
	return ok && err == nil
}

// AutoPair is ["(", ")"] or {"open": "(", "close": ")", "notIn": [...]}.
type AutoPair struct {
	Open, Close string
	NotIn       []string
}

func (p *AutoPair) UnmarshalJSON(b []byte) error {
	var two [2]string
	if json.Unmarshal(b, &two) == nil {
		p.Open, p.Close = two[0], two[1]
		return nil
	}
	type plain AutoPair
	return json.Unmarshal(b, (*plain)(p))
}

// LineComment is "//" or {"comment": "//"}.
type LineComment string

func (c *LineComment) UnmarshalJSON(b []byte) error {
	var v struct{ Comment string }
	if json.Unmarshal(b, (*string)(c)) == nil {
		return nil
	}
	err := json.Unmarshal(b, &v)
	*c = LineComment(v.Comment)
	return err
}

type EnterRule struct {
	BeforeText, AfterText, PreviousLineText *Regex
	Action                                  struct {
		Indent     string // none, indent, indentOutdent, outdent
		AppendText string
		RemoveText int
	}
}

type Language struct {
	ID    string `json:"-"`
	Base  string `json:"-"` // the built-in language it extends, else the ID
	Name  string `json:"-"`
	Scope string `json:"-"`

	// From the user's language.json; unset means the built-in choice.
	Formatter commandList `json:"-"`
	Servers   *serverList `json:"-"`
	TabSize   int         `json:"-"`
	UseTabs   *bool       `json:"-"`

	Comments struct {
		LineComment  LineComment
		BlockComment [2]string
	}
	Brackets         [][2]string
	AutoClosingPairs []AutoPair
	AutoCloseBefore  *string
	SurroundingPairs []AutoPair
	Folding          struct {
		OffSide bool // indentation is the syntax
		Markers struct{ Start, End *Regex }
	}
	IndentationRules struct {
		IncreaseIndentPattern, DecreaseIndentPattern, IndentNextLinePattern *Regex
	}
	OnEnterRules []EnterRule
}

var rawLanguages = sync.OnceValue(func() map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(languagesJSON, &m); err != nil {
		panic(err)
	}
	return m
})

// Grammar catalog IDs that VS Code spells differently.
var vscodeID = map[string]string{"tsx": "typescriptreact", "jsx": "javascriptreact", "docker": "dockerfile", "make": "makefile", "bash": "shellscript"}

var languages = map[string]*Language{} // loaded, by ID

const genericConfig = `{"brackets":[["{","}"],["[","]"],["(",")"]],"autoClosingPairs":[["{","}"],["[","]"],["(",")"],["\"","\""]]}`

// catalogID turns a grammar catalog ID into the one VS Code uses.
func catalogID(id string) string {
	if v := vscodeID[id]; v != "" {
		return v
	}
	return id
}

// builtinLanguage finds a language that ced knows without any configuration.
func builtinLanguage(id string) (name, scope string, ok bool) {
	for _, i := range grammars.Infos() {
		if catalogID(i.ID) == id {
			return i.DisplayName, i.ScopeName, true
		}
	}
	return "", "", false
}

// languageFor picks the language for a file path, which may be empty.
func languageFor(path string) *Language {
	base := filepath.Base(path)
	if path == "" {
		return languageByID("plaintext")
	}
	if strings.HasSuffix(base, ".json") && strings.HasPrefix(path, absPath("/", configPath())+"/") {
		return languageByID("jsonc") // ced's own files may have comments
	}
	if d := userLangs().forFile(base); d != nil {
		return languageByID(d.id)
	}
	if info, ok := grammars.InfoForFilename(base); ok {
		return languageByID(catalogID(info.ID))
	}
	return languageByID("plaintext")
}

func languageByID(id string) *Language {
	if l := languages[id]; l != nil {
		return l
	}
	user := userLangs().find(id)
	base := id
	if user != nil && user.Extends != "" {
		base = user.Extends
	}
	name, scope, ok := builtinLanguage(base)
	if !ok {
		name = "Plain Text"
	}
	rules := rawLanguages()[base]
	if rules == nil {
		rules = []byte(genericConfig)
	}
	l := &Language{}
	if user != nil {
		merged := map[string]json.RawMessage{}
		_ = json.Unmarshal(rules, &merged)
		for k, v := range user.rules {
			merged[k] = v
		}
		rules, _ = json.Marshal(merged)
		if user.Extends != "" || !ok {
			name = id
		}
		name = cmp.Or(user.Name, name)
		scope = cmp.Or(user.Grammar, scope)
		l.Formatter, l.Servers, l.TabSize, l.UseTabs = user.Formatter, user.LSP, user.TabSize, user.UseTabs
	}
	_ = json.Unmarshal(rules, l)
	l.ID, l.Base, l.Name, l.Scope = id, base, name, scope
	if len(l.SurroundingPairs) == 0 {
		l.SurroundingPairs = l.AutoClosingPairs
	}
	languages[id] = l
	return l
}

// is reports whether the language is, or extends, one of these.
func (l *Language) is(ids ...string) bool {
	return slices.Contains(ids, l.ID) || slices.Contains(ids, l.Base)
}

// isMarkup reports languages whose tags close automatically.
func (l *Language) isMarkup() bool {
	return l.is("html", "xml", "vue", "svelte", "astro", "handlebars", "javascriptreact", "typescriptreact", "php")
}

// --- Grammars ---------------------------------------------------------------

var theRegistry *textmate.Registry // nil until needed

func registry() *textmate.Registry {
	if theRegistry != nil {
		return theRegistry
	}
	user := map[string]*textmate.RawGrammar{}
	for _, d := range userLangs().defs {
		if d.raw != nil {
			user[d.raw.ScopeName] = d.raw
		}
	}
	theRegistry = textmate.NewRegistry(textmate.RegistryOptions{
		LoadGrammar: func(scope string) (*textmate.RawGrammar, error) {
			if g := user[scope]; g != nil {
				return g, nil
			}
			return grammars.Load(scope)
		},
		HasGrammar: func(scope string) bool { return user[scope] != nil || grammars.Has(scope) },
	})
	return theRegistry
}

func configPath(parts ...string) string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(append([]string{dir, "ced"}, parts...)...)
}
