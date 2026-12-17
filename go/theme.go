package main

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/tidwall/jsonc"
)

// Style is tcell's; colors come from one Theme.
type Style = tcell.Style

type Theme struct {
	BG, FG, Dim, Border, Accent, Sel, Line, Match, Panel, Warn, Error, Dir, Drop tcell.Color

	ANSI  [16]tcell.Color
	rules []tokenRule
	cache map[string]tokenStyle
}

type tokenStyle struct {
	fg           tcell.Color // ColorDefault keeps the normal foreground
	bold, italic bool
}

func hex(s string) tcell.Color {
	v, err := strconv.ParseInt(strings.TrimPrefix(s, "#"), 16, 64)
	if err != nil {
		return tcell.ColorDefault
	}
	switch len(s) {
	case 4:
		v = v>>8*0x110000 + v>>4&15*0x1100 + v&15*0x11
	case 9:
		v >>= 8 // drop alpha
	}
	return tcell.NewHexColor(int32(v))
}

// The default theme, in the same shape as a VS Code theme file.
const defaultTheme = `{"colors": {}, "tokenColors": [
{"scope": ["comment", "punctuation.definition.comment"], "settings": {"foreground": "#7f848e", "fontStyle": "italic"}},
{"scope": ["string", "markup.inline.raw"], "settings": {"foreground": "#98c379"}},
{"scope": ["constant.character.escape", "string.regexp", "keyword.operator", "punctuation.separator.key-value"], "settings": {"foreground": "#56b6c2"}},
{"scope": ["constant.numeric", "constant.language", "constant", "variable.language", "entity.other.attribute-name"], "settings": {"foreground": "#d19a66"}},
{"scope": ["keyword", "storage", "keyword.operator.new", "keyword.operator.expression", "keyword.operator.logical.python"], "settings": {"foreground": "#c678dd"}},
{"scope": ["entity.name.function", "support.function", "meta.function-call entity.name.function"], "settings": {"foreground": "#61afef"}},
{"scope": ["entity.name.type", "entity.name.class", "entity.name.namespace", "support.type", "support.class", "entity.other.inherited-class"], "settings": {"foreground": "#e5c07b"}},
{"scope": ["storage.type.java", "storage.type.built-in", "storage.type.numeric.go", "storage.type.string.go"], "settings": {"foreground": "#c678dd"}},
{"scope": ["entity.name.tag", "variable.other.property", "variable.other.object.property", "support.type.property-name", "meta.object-literal.key", "entity.name.tag.yaml"], "settings": {"foreground": "#e06c75"}},
{"scope": ["support.type.property-name.css", "support.constant.property-value.css"], "settings": {"foreground": "#abb2bf"}},
{"scope": ["keyword.other.unit", "support.constant", "constant.other.color"], "settings": {"foreground": "#d19a66"}},
{"scope": ["variable.parameter"], "settings": {"foreground": "#d7a98c"}},
{"scope": ["entity.name.function.preprocessor"], "settings": {"foreground": "#d19a66"}},
{"scope": ["string source", "string meta.embedded", "meta.template.expression", "punctuation.definition.template-expression"], "settings": {"foreground": "#abb2bf"}},
{"scope": ["markup.heading", "entity.name.section"], "settings": {"foreground": "#e06c75", "fontStyle": "bold"}},
{"scope": "markup.bold", "settings": {"fontStyle": "bold"}},
{"scope": "markup.italic", "settings": {"fontStyle": "italic"}},
{"scope": ["markup.inserted"], "settings": {"foreground": "#98c379"}},
{"scope": ["markup.deleted", "invalid"], "settings": {"foreground": "#e06c75"}}
]}`

// loadTheme reads a VS Code color theme file; "" is the built-in theme.
func loadTheme(path string) (*Theme, error) {
	t := &Theme{
		BG: hex("#1e2127"), FG: hex("#abb2bf"), Dim: hex("#636d83"), Border: hex("#4b5263"), Accent: hex("#61afef"),
		Sel: hex("#3e4f6f"), Line: hex("#282c34"), Match: hex("#6b5a2e"), Panel: hex("#2c313a"), Warn: hex("#e5c07b"), Error: hex("#e06c75"),
		Dir: hex("#8ab4d8"), Drop: hex("#2f5d8a"), cache: map[string]tokenStyle{},
	}
	for i, c := range strings.Fields("#3f4451 #e06c75 #98c379 #e5c07b #61afef #c678dd #56b6c2 #abb2bf #636d83 #ff7a85 #a9d88a #f0d197 #7cc0ff #d98cf0 #6fd0dc #e6e9ef") {
		t.ANSI[i] = hex(c)
	}
	data := []byte(defaultTheme)
	var err error
	if path != "" {
		var user []byte
		if user, err = os.ReadFile(path); err == nil {
			data = jsonc.ToJSON(user)
		}
	}
	var file struct {
		Colors      map[string]string
		TokenColors []struct {
			Scope    json.RawMessage
			Settings struct {
				Foreground string
				FontStyle  *string
			}
		}
	}
	if e := json.Unmarshal(data, &file); e != nil {
		return t, e
	}
	for key, dst := range map[string]*tcell.Color{
		"editor.background": &t.BG, "editor.foreground": &t.FG, "editorLineNumber.foreground": &t.Dim,
		"editorLineNumber.activeForeground": &t.Accent, "editor.lineHighlightBackground": &t.Line,
		"panel.border": &t.Border, "editorWidget.background": &t.Panel, "editorWarning.foreground": &t.Warn, "editorError.foreground": &t.Error,
	} {
		if c := file.Colors[key]; len(c) == 4 || len(c) == 7 { // translucent colors don't work in a cell grid
			*dst = hex(c)
		}
	}
	for i, tc := range file.TokenColors {
		var scopes []string
		var one string
		if json.Unmarshal(tc.Scope, &one) == nil {
			scopes = strings.Split(one, ",")
		} else {
			_ = json.Unmarshal(tc.Scope, &scopes)
		}
		for _, s := range scopes {
			if f := strings.Fields(s); len(f) > 0 && !strings.Contains(" "+s, " -") {
				t.rules = append(t.rules, tokenRule{f[len(f)-1], f[:len(f)-1], tc.Settings.Foreground, tc.Settings.FontStyle, i})
			}
		}
	}
	return t, err
}

// Scope matching below is adapted from ttt's highlight/token_theme.go (MIT,
// Copyright (c) 2026 Eugene Yakhnenko); it follows vscode-textmate.

type tokenRule struct {
	scope   string
	parents []string
	fg      string
	font    *string
	order   int
}

// token resolves a scope stack to a style. At each level matching rules apply
// from least to most specific; levels without a match keep the outer style.
func (t *Theme) token(scopes []string) tokenStyle {
	key := strings.Join(scopes, " ")
	if s, ok := t.cache[key]; ok {
		return s
	}
	out := tokenStyle{fg: tcell.ColorDefault}
	for level := range scopes {
		var hit []*tokenRule
		for i := range t.rules {
			if r := &t.rules[i]; scopeHas(scopes[level], r.scope) && parentsMatch(scopes[:level], r.parents) {
				hit = append(hit, r)
			}
		}
		slices.SortStableFunc(hit, func(a, b *tokenRule) int {
			if d := strings.Count(a.scope, ".") - strings.Count(b.scope, "."); d != 0 {
				return d
			}
			if d := len(a.parents) - len(b.parents); d != 0 {
				return d
			}
			return a.order - b.order
		})
		for _, r := range hit {
			if r.fg != "" {
				out.fg = hex(r.fg)
			}
			if r.font != nil {
				out.bold, out.italic = strings.Contains(*r.font, "bold"), strings.Contains(*r.font, "italic")
			}
		}
	}
	t.cache[key] = out
	return out
}

func scopeHas(scope, prefix string) bool {
	return strings.HasPrefix(scope, prefix) && (len(scope) == len(prefix) || scope[len(prefix)] == '.')
}

func parentsMatch(ancestors, parents []string) bool {
	pos := len(ancestors)
	for i := len(parents) - 1; i >= 0; i-- {
		for pos > 0 && !scopeHas(ancestors[pos-1], parents[i]) {
			pos--
		}
		if pos == 0 {
			return false
		}
		pos--
	}
	return true
}
