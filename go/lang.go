package main

import (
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
	"github.com/tidwall/jsonc"
)

// Editing rules use VS Code's language-configuration.json format. The embedded
// set comes from VS Code (see languages/gen.py); users add or override them in
// <config>/languages/<id>.json and add grammars in <config>/grammars/.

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
	Name  string `json:"-"`
	Scope string `json:"-"`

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

// languageFor picks the language for a file path, which may be empty.
func languageFor(path string) *Language {
	id, name, scope := "plaintext", "Plain Text", ""
	if info, ok := grammars.InfoForFilename(filepath.Base(path)); ok && path != "" {
		id, name, scope = info.ID, info.DisplayName, info.ScopeName
	}
	if g := userGrammarFor(path); g != nil {
		scope = g.ScopeName
		name = g.Name
		if name == "" {
			name = scope
		}
		id = strings.ToLower(scope[strings.LastIndexByte(scope, '.')+1:])
	}
	if v := vscodeID[id]; v != "" {
		id = v
	}
	if l := languages[id]; l != nil {
		return l
	}
	l := &Language{}
	raw := rawLanguages()[id]
	if raw == nil {
		raw = []byte(genericConfig)
	}
	_ = json.Unmarshal(raw, l)
	if user, err := os.ReadFile(configPath("languages", id+".json")); err == nil {
		_ = json.Unmarshal(jsonc.ToJSON(user), l)
	}
	l.ID, l.Name, l.Scope = id, name, scope
	if len(l.SurroundingPairs) == 0 {
		l.SurroundingPairs = l.AutoClosingPairs
	}
	languages[id] = l
	return l
}

// isMarkup reports languages whose tags close automatically.
func (l *Language) isMarkup() bool {
	return slices.Contains([]string{"html", "xml", "vue", "svelte", "astro", "handlebars", "javascriptreact", "typescriptreact", "php"}, l.ID)
}

// --- Grammars ---------------------------------------------------------------

var userGrammars = sync.OnceValue(func() []*textmate.RawGrammar {
	var out []*textmate.RawGrammar
	files, _ := filepath.Glob(configPath("grammars", "*.json"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if g, err := textmate.ParseRawGrammar(data); err == nil && g.ScopeName != "" {
			if len(g.FileTypes) == 0 { // foo.tmLanguage.json handles .foo
				ext, _, _ := strings.Cut(filepath.Base(f), ".")
				g.FileTypes = []string{ext}
			}
			out = append(out, g)
		}
	}
	return out
})

func userGrammarFor(path string) *textmate.RawGrammar {
	base := strings.ToLower(filepath.Base(path))
	for _, g := range userGrammars() {
		for _, t := range g.FileTypes {
			t = strings.ToLower(strings.TrimPrefix(t, "."))
			if path != "" && (base == t || strings.HasSuffix(base, "."+t)) {
				return g
			}
		}
	}
	return nil
}

var registry = sync.OnceValue(func() *textmate.Registry {
	user := func(scope string) *textmate.RawGrammar {
		for _, g := range userGrammars() {
			if g.ScopeName == scope {
				return g
			}
		}
		return nil
	}
	return textmate.NewRegistry(textmate.RegistryOptions{
		LoadGrammar: func(scope string) (*textmate.RawGrammar, error) {
			if g := user(scope); g != nil {
				return g, nil
			}
			return grammars.Load(scope)
		},
		HasGrammar: func(scope string) bool { return user(scope) != nil || grammars.Has(scope) },
	})
})

func configPath(parts ...string) string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(append([]string{dir, "ced"}, parts...)...)
}
