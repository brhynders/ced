package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/clipperhouse/displaywidth"
	"github.com/gdamore/tcell/v3"
)

// Editor features built on language servers (lsp.go).

// ask sends a request about a place in a document, with its latest text.
func (a *App) ask(c *Client, d *Doc, p Pos, method string, extra map[string]any, done func(json.RawMessage, error)) bool {
	a.syncDocs(true)
	s := c.docs[d]
	if s == nil {
		return false
	}
	params := map[string]any{"textDocument": map[string]any{"uri": s.uri}, "position": toLSP(d.Buf.Lines, p)}
	for k, v := range extra {
		params[k] = v
	}
	c.request(method, params, done)
	return true
}

// clientWith finds the first server of the current document with a feature.
func (a *App) clientWith(what string, has func(*capabilities) bool) (*View, *Client) {
	v := a.cur()
	if v == nil {
		return nil, nil
	}
	starting := false
	for _, c := range v.Doc.clients {
		if c.ready && has(&c.caps) {
			return v, c
		}
		starting = starting || !c.ready
	}
	if starting {
		a.say("The language server is still starting")
	} else {
		a.say("No language server for %s here", what)
	}
	return nil, nil
}

// still reports whether an answer about a view is still wanted.
func (a *App) still(v *View, p Pos, version int) bool {
	return a.cur() == v && v.Pos == p && v.Doc.Buf.Version == version && a.mode == modeNone && !a.treeFocus
}

// --- Completion -------------------------------------------------------------

type completion struct {
	v       *View
	word    Pos // start of the word being typed
	gen     map[*Client]int
	partial map[*Client]bool // asks to be queried again as the word grows
	items   []compItem
	shown   []compItem
	sel     int
	moved   bool // the user picked an item with the arrows
	// where the list is on screen
	x, y, w, h, top int
}

type compItem struct {
	client  *Client
	label   string
	detail  string
	kind    int
	filter  string
	sortKey string
	text    string
	snippet bool
	emmet   bool
	start   Pos
	after   int // bytes beyond the cursor to replace
	extra   []textEdit
	raw     json.RawMessage
	score   int
}

func wordStart(s string, col int) int {
	return spanBack(s[:col], func(r rune) bool { return class(r) == 1 || r == '$' })
}

// complete asks every server that wants to answer. trigger is the typed
// character, or "" when the user asked.
func (a *App) complete(v *View, trigger string) {
	line := v.line(v.Pos.Line)
	word := Pos{v.Pos.Line, wordStart(line, v.Pos.Col)}
	c := a.comp
	if c == nil || c.v != v || c.word != word || trigger == "" {
		c = &completion{v: v, word: word, gen: map[*Client]int{}, partial: map[*Client]bool{}}
	}
	inWord := word.Col < v.Pos.Col
	for _, cl := range v.Doc.clients {
		p := cl.caps.CompletionProvider
		if !cl.ready || p == nil {
			continue
		}
		ctx := map[string]any{"triggerKind": 1}
		if trigger != "" {
			special := slices.Contains(p.TriggerCharacters, trigger)
			if !special && (!inWord || c.gen[cl] > 0 && !c.partial[cl]) {
				continue
			}
			if special {
				ctx = map[string]any{"triggerKind": 2, "triggerCharacter": trigger}
			}
		}
		c.gen[cl]++
		gen, at := c.gen[cl], v.Pos
		a.ask(cl, v.Doc, at, "textDocument/completion", map[string]any{"context": ctx}, func(res json.RawMessage, err error) {
			if a.comp != c || c.gen[cl] != gen || a.mode != modeNone || a.cur() != v || v.Pos.Line != at.Line || v.Pos.Col < c.word.Col {
				return
			}
			items, partial := parseCompletion(cl, v, at, c.word, res)
			c.partial[cl] = partial
			c.items = slices.DeleteFunc(c.items, func(i compItem) bool { return i.client == cl })
			c.items = append(c.items, items...)
			c.refilter()
			if trigger == "" && len(c.shown) == 0 && err == nil {
				a.say("No suggestions")
			}
		})
	}
	a.comp = nil
	if len(c.gen) > 0 {
		a.comp = c
		c.refilter()
	}
}

func parseCompletion(cl *Client, v *View, at, word Pos, res json.RawMessage) (out []compItem, partial bool) {
	var list struct {
		IsIncomplete bool
		Items        []json.RawMessage
	}
	if json.Unmarshal(res, &list) != nil && json.Unmarshal(res, &list.Items) != nil {
		return nil, false
	}
	for _, raw := range list.Items {
		var it struct {
			Label, Detail, FilterText, SortText, InsertText string
			LabelDetails                                    struct{ Detail, Description string }
			Kind, InsertTextFormat                          int
			TextEdit                                        *textEdit
			AdditionalTextEdits                             []textEdit
		}
		if json.Unmarshal(raw, &it) != nil || it.Label == "" {
			continue
		}
		c := compItem{
			client: cl, label: firstLine(it.Label) + it.LabelDetails.Detail, detail: firstLine(cmp.Or(it.LabelDetails.Description, it.Detail)),
			kind: it.Kind, filter: cmp.Or(it.FilterText, strings.TrimSpace(it.Label)), sortKey: cmp.Or(it.SortText, it.Label),
			text: cmp.Or(it.InsertText, it.Label), snippet: it.InsertTextFormat == 2,
			emmet: it.Detail == "Emmet Abbreviation", start: word, extra: it.AdditionalTextEdits, raw: raw,
		}
		if it.TextEdit != nil {
			c.text = it.TextEdit.NewText
			from, to := fromLSP(v.Doc.Buf.Lines, it.TextEdit.Range.Start), it.TextEdit.Range.End
			if from.Line != at.Line || to.Line != at.Line || at.Less(from) {
				continue
			}
			c.start = from
			c.after = max(0, to.Character-toLSP(v.Doc.Buf.Lines, v.Pos).Character)
			if c.after > 0 {
				c.after = fromLSP(v.Doc.Buf.Lines, to).Col - v.Pos.Col
			}
		}
		out = append(out, c)
	}
	return out, list.IsIncomplete
}

// matchScore rates a suggestion for what has been typed, 0 for no match.
func matchScore(s, typed string) int {
	ls, lt := lowerASCII(s), lowerASCII(typed)
	switch {
	case strings.HasPrefix(s, typed):
		return 1000
	case strings.HasPrefix(ls, lt):
		return 900
	case strings.Contains(ls, lt):
		return 500
	}
	i := 0
	for j := 0; j < len(ls) && i < len(lt); j++ {
		if ls[j] == lt[i] {
			i++
		} else if i == 0 && class(rune(ls[j])) == 1 {
			return 0 // the first letter has to match the first letter
		}
	}
	if i < len(lt) {
		return 0
	}
	return 200
}

func (c *completion) refilter() {
	line, at := c.v.line(c.v.Pos.Line), c.v.Pos
	c.shown = c.shown[:0:0]
	for _, it := range c.items {
		if it.start.Line != at.Line || at.Less(it.start) {
			continue
		}
		typed := line[it.start.Col:at.Col]
		it.score = matchScore(it.filter, typed)
		if it.score == 0 || !it.snippet && it.text == typed && it.extra == nil {
			continue
		}
		if it.emmet && strings.IndexFunc(typed, func(r rune) bool { return class(r) != 1 }) < 0 {
			it.score -= 150 // a plain word is more likely a name than a tag
		}
		c.shown = append(c.shown, it)
	}
	slices.SortStableFunc(c.shown, func(a, b compItem) int {
		return cmp.Or(b.score-a.score, strings.Compare(a.sortKey, b.sortKey))
	})
	if !c.moved {
		c.sel = 0
	}
	c.sel = max(0, min(c.sel, len(c.shown)-1))
}

// visible returns the open suggestion list, dropping one that went stale.
func (a *App) visibleComp() *completion {
	c := a.comp
	if c == nil {
		return nil
	}
	if a.cur() != c.v || a.mode != modeNone || a.treeFocus || c.v.HasSel() || c.v.Pos.Line != c.word.Line || c.v.Pos.Less(c.word) {
		a.comp = nil
		return nil
	}
	if len(c.shown) == 0 {
		return nil
	}
	return c
}

// compKey lets an open suggestion list handle a key.
func (a *App) compKey(name string) bool {
	c := a.visibleComp()
	if c == nil {
		return false
	}
	n := len(c.shown)
	switch name {
	case "up":
		c.sel, c.moved = (c.sel+n-1)%n, true
	case "down":
		c.sel, c.moved = (c.sel+1)%n, true
	case "pgup":
		c.sel, c.moved = max(0, c.sel-c.h), true
	case "pgdn":
		c.sel, c.moved = min(n-1, c.sel+c.h), true
	case "esc":
		a.comp = nil
	case "tab":
		a.accept(c, c.sel)
	case "enter":
		if c.shown[c.sel].emmet && !c.moved {
			a.comp = nil
			return false // Enter ends lines; only Tab expands abbreviations
		}
		a.accept(c, c.sel)
	default:
		return false
	}
	return true
}

func (a *App) accept(c *completion, i int) {
	it, v := c.shown[i], c.v
	d := v.Doc
	a.comp = nil
	line := v.line(v.Pos.Line)
	if it.start.Line != v.Pos.Line || v.Pos.Less(it.start) {
		return
	}
	to := Pos{v.Pos.Line, min(len(line), v.Pos.Col+it.after)}
	text := strings.ReplaceAll(it.text, "\r\n", "\n")
	if strings.Contains(text, "\n") {
		text = strings.ReplaceAll(text, "\n", "\n"+leading(line))
		text = strings.ReplaceAll(text, "\t", d.unit())
	}
	var stops []stop
	if it.snippet {
		text, stops = parseSnippet(text)
	}
	d.Buf.BreakMerge()
	d.Buf.Group(func() {
		end := d.Buf.Replace(it.start, to, text, v.Pos)
		v.place(end, false)
		v.startSnippet(it.start, text, stops)
		_ = d.applyEdits(it.extra)
	})
	if p := it.client.caps.CompletionProvider; it.extra == nil && p != nil && p.ResolveProvider {
		// Automatic imports often come only when asked for.
		row := it.start.Line
		it.client.request("completionItem/resolve", it.raw, func(res json.RawMessage, err error) {
			var r struct{ AdditionalTextEdits []textEdit }
			if err != nil || json.Unmarshal(res, &r) != nil || a.cur() == nil || a.cur().Doc != d {
				return
			}
			for _, e := range r.AdditionalTextEdits {
				if e.Range.End.Line >= row {
					return // our own edit moved this; only lines above are where they were
				}
			}
			_ = d.applyEdits(r.AdditionalTextEdits)
		})
	}
	if strings.HasSuffix(line[:it.start.Col]+text, "(") || len(stops) > 0 {
		a.signature(v)
	}
}

// afterType reacts to typed text: it opens, narrows or closes suggestions.
func (a *App) afterType(v *View, ch string) {
	if len(v.Doc.clients) == 0 {
		return
	}
	a.updateSignature(v, ch)
	if v.Pos.Col == 0 {
		a.comp = nil
		return
	}
	r := []rune(ch)[0]
	special := false
	for _, c := range v.Doc.clients {
		p := c.caps.CompletionProvider
		special = special || p != nil && slices.Contains(p.TriggerCharacters, ch)
	}
	line := v.line(v.Pos.Line)
	if class(r) != 1 && !special || class(r) == 1 && a.comp == nil && unicode.IsDigit([]rune(line[wordStart(line, v.Pos.Col):])[0]) {
		a.comp = nil
		return
	}
	if class(r) == 1 || ch == " " {
		if k := v.Doc.hl.category(v.Pos, line); (k == categoryString || k == categoryComment) && a.comp == nil {
			return
		}
	}
	a.complete(v, ch)
}

// afterDelete narrows or closes the list when Backspace was pressed.
func (a *App) afterDelete() {
	if c := a.comp; c != nil {
		if c.v.Pos.Line != c.word.Line || !c.word.Less(c.v.Pos) {
			a.comp = nil
			return
		}
		c.refilter()
		a.complete(c.v, string(lastRune(c.v.line(c.v.Pos.Line)[:c.v.Pos.Col])))
	}
}

func lastRune(s string) rune {
	r := []rune(s)
	return r[len(r)-1]
}

// --- Snippets ---------------------------------------------------------------

type stop struct {
	n        int
	from, to int // byte offsets in the text
}

// parseSnippet turns "for ${1:i} {$0}" into plain text and its tab stops,
// in visiting order.
func parseSnippet(s string) (string, []stop) {
	var out strings.Builder
	var stops []stop
	var parse func(i int, nested bool) int
	name := func(i int) int { // end of the identifier at i
		for i < len(s) && class(rune(s[i])) == 1 {
			i++
		}
		return i
	}
	add := func(id string, from int) {
		if n, err := strconv.Atoi(id); err == nil && !slices.ContainsFunc(stops, func(t stop) bool { return t.n == n }) {
			stops = append(stops, stop{n, from, out.Len()})
		}
	}
	parse = func(i int, nested bool) int {
		for i < len(s) {
			switch {
			case s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`$}\`, s[i+1]) >= 0:
				out.WriteByte(s[i+1])
				i += 2
			case nested && s[i] == '}':
				return i + 1
			case s[i] == '$' && i+1 < len(s) && s[i+1] == '{' && name(i+2) > i+2:
				end := name(i + 2)
				id, from := s[i+2:end], out.Len()
				switch {
				case end < len(s) && s[end] == ':':
					i = parse(end+1, true)
				case end < len(s) && s[end] == '|': // a choice: take the first
					list, _, ok := strings.Cut(s[end+1:], "|}")
					first, _, _ := strings.Cut(list, ",")
					out.WriteString(first)
					i = len(s)
					if ok {
						i = end + 1 + len(list) + 2
					}
				default: // plain, or a transform that is left out
					depth := 1
					for i = end; i < len(s) && depth > 0; i++ {
						if s[i] == '{' {
							depth++
						} else if s[i] == '}' {
							depth--
						}
					}
				}
				add(id, from)
			case s[i] == '$' && name(i+1) > i+1:
				end := name(i + 1)
				if s[i+1] >= '0' && s[i+1] <= '9' {
					for end = i + 2; end < len(s) && s[end] >= '0' && s[end] <= '9'; end++ {
					}
				}
				add(s[i+1:end], out.Len())
				i = end
			default:
				out.WriteByte(s[i])
				i++
			}
		}
		return i
	}
	parse(0, false)
	slices.SortStableFunc(stops, func(a, b stop) int { // $0 comes last
		if a.n == 0 || b.n == 0 {
			return b.n - a.n
		}
		return a.n - b.n
	})
	return out.String(), stops
}

// startSnippet makes Tab walk through the stops of text inserted at a place.
func (v *View) startSnippet(at Pos, text string, stops []stop) {
	v.stops, v.stopAt = nil, 0
	if len(stops) == 0 {
		return
	}
	for _, s := range stops {
		v.stops = append(v.stops, [2]Pos{advance(at, text[:s.from]), advance(at, text[:s.to])})
	}
	v.selectStop()
}

func (v *View) selectStop() {
	s := v.stops[v.stopAt]
	v.Goto(s[0], false)
	v.Goto(s[1], true)
	if v.stopAt == len(v.stops)-1 {
		v.stops = nil // the last one needs no more Tabs
	}
}

// nextStop moves to another tab stop; false if there is no snippet here.
func (v *View) nextStop(step int) bool {
	if len(v.stops) == 0 {
		return false
	}
	if s := v.stops[v.stopAt]; v.Pos.Less(s[0]) || s[1].Less(v.Pos) {
		v.stops = nil // the user went elsewhere
		return false
	}
	v.stopAt = max(0, v.stopAt+step)
	v.selectStop()
	return true
}

func (v *View) mapStops(e Edit) {
	for i := range v.stops {
		s := &v.stops[i]
		if i == v.stopAt && s[0] == e.From && !s[1].Less(e.Old) { // typing in the current stop grows it
			s[1] = e.Map(s[1])
			continue
		}
		s[0], s[1] = e.Map(s[0]), e.Map(s[1])
	}
}

// --- Signature help and hover -----------------------------------------------

// popup is a small box of text near the cursor.
type popup struct {
	v        *View
	at       Pos
	lines    []string
	from, to int // highlighted part of the first line, in bytes
}

func (a *App) updateSignature(v *View, ch string) {
	if a.sig != nil && (a.sig.v != v || ch == ")" && a.sig.at.Line == v.Pos.Line) {
		a.sig = nil
	}
	for _, c := range v.Doc.clients {
		if p := c.caps.SignatureHelpProvider; p != nil && (a.sig != nil || slices.Contains(p.TriggerCharacters, ch) || slices.Contains(p.RetriggerCharacters, ch)) {
			a.signature(v)
			return
		}
	}
}

func (a *App) signature(v *View) {
	for _, c := range v.Doc.clients {
		if !c.ready || c.caps.SignatureHelpProvider == nil {
			continue
		}
		at, version := v.Pos, v.Doc.Buf.Version
		a.ask(c, v.Doc, at, "textDocument/signatureHelp", nil, func(res json.RawMessage, err error) {
			if !a.still(v, at, version) {
				return
			}
			a.sig = parseSignature(v, res)
		})
		return
	}
}

func parseSignature(v *View, res json.RawMessage) *popup {
	var r struct {
		Signatures []struct {
			Label           string
			Parameters      []struct{ Label json.RawMessage }
			ActiveParameter *int
		}
		ActiveSignature, ActiveParameter int
	}
	if json.Unmarshal(res, &r) != nil || len(r.Signatures) == 0 {
		return nil
	}
	s := r.Signatures[max(0, min(r.ActiveSignature, len(r.Signatures)-1))]
	p := &popup{v: v, at: v.Pos, lines: []string{strings.ReplaceAll(s.Label, "\n", " ")}}
	n := r.ActiveParameter
	if s.ActiveParameter != nil {
		n = *s.ActiveParameter
	}
	if n >= 0 && n < len(s.Parameters) {
		var span [2]int
		var name string
		if json.Unmarshal(s.Parameters[n].Label, &span) == nil {
			line := []string{s.Label}
			p.from, p.to = fromLSP(line, lspPos{0, span[0]}).Col, fromLSP(line, lspPos{0, span[1]}).Col
		} else if json.Unmarshal(s.Parameters[n].Label, &name) == nil {
			open := strings.IndexByte(s.Label, '(') + 1
			if i := strings.Index(s.Label[open:], name); i >= 0 {
				p.from, p.to = open+i, open+i+len(name)
			}
		}
	}
	return p
}

func (a *App) hover() {
	v := a.cur()
	if v == nil {
		return
	}
	at, version := v.Pos, v.Doc.Buf.Version
	var lines []string
	for _, g := range v.Doc.allDiags() {
		if !at.Less(g.From) && (at.Less(g.To) || at == g.To) {
			lines = append(lines, strings.Split(g.Message, "\n")...)
		}
	}
	show := func(more []string) {
		if len(lines) > 0 && len(more) > 0 {
			lines = append(lines, "")
		}
		if lines = append(lines, more...); len(lines) > 0 {
			a.pop = &popup{v: v, at: at, lines: lines}
		} else {
			a.say("Nothing to show here")
		}
	}
	for _, c := range v.Doc.clients {
		if c.ready && bool(c.caps.HoverProvider) && a.ask(c, v.Doc, at, "textDocument/hover", nil, func(res json.RawMessage, err error) {
			if a.still(v, at, version) {
				var h struct{ Contents json.RawMessage }
				_ = json.Unmarshal(res, &h)
				show(plainText(markup(h.Contents)))
			}
		}) {
			return
		}
	}
	show(nil)
}

// markup joins the several shapes hover contents can have.
func markup(raw json.RawMessage) string {
	var s string
	var obj struct{ Value string }
	var list []json.RawMessage
	switch {
	case json.Unmarshal(raw, &s) == nil:
		return s
	case json.Unmarshal(raw, &list) == nil:
		var parts []string
		for _, r := range list {
			parts = append(parts, markup(r))
		}
		return strings.Join(parts, "\n\n")
	case json.Unmarshal(raw, &obj) == nil:
		return obj.Value
	}
	return ""
}

// plainText drops the Markdown syntax that only matters when rendered.
func plainText(md string) (out []string) {
	code := false
	for _, l := range strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n") {
		l = strings.TrimRight(l, " \t")
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			code = !code
			continue
		}
		if l == "---" || l == "" {
			if len(out) == 0 || out[len(out)-1] == "" {
				continue
			}
			l = ""
		}
		if !code {
			l = strings.NewReplacer("**", "", "`", "", "&nbsp;", " ", "&lt;", "<", "&gt;", ">", "&amp;", "&", `\_`, "_", `\*`, "*").Replace(l)
		}
		out = append(out, strings.ReplaceAll(l, "\t", "    "))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// --- Navigation -------------------------------------------------------------

type place struct {
	path string
	at   lspPos
}

func parsePlaces(res json.RawMessage) (out []place) {
	type loc struct {
		URI                  string
		Range                lspRange
		TargetURI            string
		TargetSelectionRange lspRange
	}
	var list []loc
	if json.Unmarshal(res, &list) != nil {
		var one loc
		if json.Unmarshal(res, &one) != nil {
			return nil
		}
		list = []loc{one}
	}
	for _, l := range list {
		p := place{uriPath(l.URI), l.Range.Start}
		if l.TargetURI != "" {
			p = place{uriPath(l.TargetURI), l.TargetSelectionRange.Start}
		}
		if p.path != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// jump opens a place and remembers where the user came from.
func (a *App) jump(p place) {
	from := a.cur()
	var back place
	if from != nil && from.Doc.Path != "" {
		back = place{from.Doc.Path, toLSP(from.Doc.Buf.Lines, from.Pos)}
	}
	if !a.openPath(absPath(a.root, p.path)) {
		return
	}
	if back.path != "" {
		a.jumps = append(a.jumps, back)
	}
	v := a.cur()
	v.Goto(fromLSP(v.Doc.Buf.Lines, p.at), false)
}

func (a *App) jumpBack() {
	if n := len(a.jumps); n > 0 {
		p := a.jumps[n-1]
		a.jumps = a.jumps[:n-1]
		if a.openPath(p.path) {
			v := a.cur()
			v.Goto(fromLSP(v.Doc.Buf.Lines, p.at), false)
		}
	}
}

func (a *App) definition() {
	v, c := a.clientWith("definitions", func(c *capabilities) bool { return bool(c.DefinitionProvider) })
	if c != nil {
		a.find(v, c, "textDocument/definition", nil, "definition")
	}
}

func (a *App) references() {
	v, c := a.clientWith("references", func(c *capabilities) bool { return bool(c.ReferencesProvider) })
	if c != nil {
		a.find(v, c, "textDocument/references", map[string]any{"context": map[string]any{"includeDeclaration": true}}, "references")
	}
}

func (a *App) find(v *View, c *Client, method string, extra map[string]any, what string) {
	at, version := v.Pos, v.Doc.Buf.Version
	a.ask(c, v.Doc, at, method, extra, func(res json.RawMessage, err error) {
		if !a.still(v, at, version) {
			return
		}
		places := parsePlaces(res)
		switch {
		case err != nil:
			a.say("%v", err)
		case len(places) == 0:
			a.say("No %s found", what)
		case len(places) == 1:
			a.jump(places[0])
		default:
			a.pickPlace(places)
		}
	})
}

func (a *App) pickPlace(places []place) {
	texts := map[string][]string{}
	a.eachView(func(_ *Pane, _ int, v *View) bool {
		if v.Doc != nil && v.Doc.Path != "" {
			texts[v.Doc.Path] = v.Doc.Buf.Lines
		}
		return true
	})
	labels := make([]string, len(places))
	for i, p := range places {
		lines, ok := texts[p.path]
		if !ok {
			if st, err := os.Stat(p.path); err == nil && st.Size() < maxLSPSize {
				text, _, _, _ := readFile(p.path)
				lines = strings.Split(text, "\n")
			}
			texts[p.path] = lines
		}
		labels[i] = fmt.Sprintf("%s:%d:%d", a.rel(p.path), p.at.Line+1, p.at.Character+1)
		if p.at.Line >= 0 && p.at.Line < len(lines) {
			labels[i] += "  " + strings.TrimSpace(lines[p.at.Line])
		}
	}
	a.pick(labels, func(i int) { a.jump(places[i]) })
}

// nextProblem moves to the next error or warning, wrapping around.
func (a *App) nextProblem(step int) {
	v := a.cur()
	if v == nil {
		return
	}
	list := v.Doc.allDiags()
	if len(list) == 0 {
		a.say("No problems found")
		return
	}
	best := list[0]
	if step > 0 {
		for _, g := range list {
			if v.Pos.Less(g.From) {
				best = g
				break
			}
		}
	} else {
		best = list[len(list)-1]
		for _, g := range slices.Backward(list) {
			if g.From.Less(v.Pos) {
				best = g
				break
			}
		}
	}
	v.Goto(best.From, false)
}

// --- Rename, code actions, formatting -----------------------------------------

func (a *App) startRename() {
	v, _ := a.clientWith("renaming", func(c *capabilities) bool { return bool(c.RenameProvider) })
	if v == nil {
		return
	}
	s := v.line(v.Pos.Line)
	from := wordStart(s, v.Pos.Col)
	word := s[from : v.Pos.Col+span1(s[v.Pos.Col:], func(r rune) bool { return class(r) == 1 || r == '$' })]
	if word == "" {
		a.say("Put the cursor on a name first")
		return
	}
	a.setMode(modeRename)
	a.input = word
}

func (a *App) rename(name string) {
	v, c := a.clientWith("renaming", func(c *capabilities) bool { return bool(c.RenameProvider) })
	if c == nil || name == "" {
		return
	}
	a.say("Renaming...")
	a.ask(c, v.Doc, v.Pos, "textDocument/rename", map[string]any{"newName": name}, func(res json.RawMessage, err error) {
		a.applyAnswer(c, res, err)
	})
}

func (a *App) applyAnswer(c *Client, edit json.RawMessage, err error) {
	var w workspaceEdit
	if err == nil {
		err = json.Unmarshal(edit, &w)
	}
	if err == nil && len(w.Changes)+len(w.DocumentChanges) == 0 {
		err = errors.New("nothing to change")
	}
	msg := ""
	if err == nil {
		msg, err = c.applyEdit(w)
	}
	if err != nil {
		msg = err.Error()
	}
	a.say("%s", msg)
}

type codeAction struct {
	Title    string
	Edit     json.RawMessage
	Command  json.RawMessage
	Disabled *struct{ Reason string }
}

func (a *App) codeActions() {
	v, _ := a.clientWith("quick fixes", func(c *capabilities) bool { return bool(c.CodeActionProvider) })
	if v == nil {
		return
	}
	type found struct {
		c   *Client
		raw json.RawMessage
		act codeAction
	}
	var all []found
	waiting, at, version := 0, v.Pos, v.Doc.Buf.Version
	from, to := v.Sel()
	for _, c := range v.Doc.clients {
		if !c.ready || !bool(c.caps.CodeActionProvider) {
			continue
		}
		diags := []json.RawMessage{}
		for _, g := range v.Doc.diags[c] {
			if g.From.Line <= to.Line && g.To.Line >= from.Line {
				diags = append(diags, g.raw)
			}
		}
		lines := v.Doc.Buf.Lines
		extra := map[string]any{"range": lspRange{toLSP(lines, from), toLSP(lines, to)}, "context": map[string]any{"diagnostics": diags, "triggerKind": 1}}
		if a.ask(c, v.Doc, at, "textDocument/codeAction", extra, func(res json.RawMessage, err error) {
			waiting--
			var list []json.RawMessage
			_ = json.Unmarshal(res, &list)
			for _, raw := range list {
				f := found{c: c, raw: raw}
				if json.Unmarshal(raw, &f.act) == nil && f.act.Title != "" && f.act.Disabled == nil {
					all = append(all, f)
				}
			}
			if waiting > 0 || !a.still(v, at, version) {
				return
			}
			if len(all) == 0 {
				a.say("No quick fixes here")
				return
			}
			labels := make([]string, len(all))
			for i, f := range all {
				labels[i] = f.act.Title
			}
			a.pick(labels, func(i int) { a.runAction(all[i].c, all[i].raw, all[i].act, true) })
		}) {
			waiting++
		}
	}
}

func (a *App) runAction(c *Client, raw json.RawMessage, act codeAction, resolve bool) {
	var name string
	if json.Unmarshal(act.Command, &name) == nil && name != "" { // the action is itself a command
		c.command(raw)
		return
	}
	none := func(r json.RawMessage) bool { return len(r) == 0 || string(r) == "null" }
	if resolve && none(act.Edit) && none(act.Command) {
		c.request("codeAction/resolve", raw, func(res json.RawMessage, err error) {
			var full codeAction
			if err == nil {
				err = json.Unmarshal(res, &full)
			}
			if err != nil {
				a.say("%v", err)
				return
			}
			a.runAction(c, res, full, false)
		})
		return
	}
	if !none(act.Edit) {
		a.applyAnswer(c, act.Edit, nil)
	}
	if !none(act.Command) {
		c.command(act.Command)
	}
}

func (c *Client) command(raw json.RawMessage) {
	var cmd struct {
		Command   string          `json:"command"`
		Arguments json.RawMessage `json:"arguments,omitempty"`
	}
	if json.Unmarshal(raw, &cmd) != nil {
		return
	}
	c.app.syncDocs(true)
	c.request("workspace/executeCommand", cmd, func(_ json.RawMessage, err error) {
		if err != nil {
			c.app.say("%v", err)
		}
	})
}

// lspFormat formats with a language server; false if none can.
func (a *App) lspFormat(v *View, done func(server string, err error)) bool {
	d := v.Doc
	for _, c := range d.clients {
		if !c.ready || !bool(c.caps.DocumentFormattingProvider) {
			continue
		}
		version, over := d.Buf.Version, false
		finish := func(err error) {
			if !over {
				over = true
				done(c.server.Name, err)
			}
		}
		// A stuck server must not keep the file from being saved.
		time.AfterFunc(4*time.Second, func() { a.post <- func() { finish(errors.New(c.server.Name + " did not answer")) } })
		opts := map[string]any{"options": map[string]any{"tabSize": d.TabSize, "insertSpaces": !d.Tabs}}
		return a.ask(c, d, v.Pos, "textDocument/formatting", opts, func(res json.RawMessage, err error) {
			if over {
				return
			}
			var edits []textEdit
			if err == nil {
				err = json.Unmarshal(res, &edits)
			}
			if err == nil && d.Buf.Version != version {
				err = errors.New("the text changed meanwhile")
			}
			if err == nil {
				tmp := &Doc{Buf: NewBuffer(d.Buf.String())}
				if err = tmp.applyEdits(edits); err == nil {
					text := tmp.Buf.String()
					if strings.HasSuffix(d.Buf.String(), "\n") && !strings.HasSuffix(text, "\n") {
						text += "\n" // some servers drop the last line break
					}
					d.applyFormatted(text)
				}
			}
			finish(err)
		})
	}
	return false
}

// --- Drawing ----------------------------------------------------------------

var kindNames = [...]string{"", "text", "method", "func", "new", "field", "var", "class", "iface", "module", "prop", "unit", "value", "enum", "keyword", "snippet", "color", "file", "ref", "folder", "member", "const", "struct", "event", "op", "type"}

func (a *App) drawAssist() {
	if c := a.visibleComp(); c != nil {
		a.drawComp(c)
	}
	if s := a.sig; s != nil {
		if a.cur() != s.v || s.v.Pos.Line != s.at.Line || s.v.Pos.Less(s.at) && s.v.Pos.Line == s.at.Line || a.mode != modeNone || a.treeFocus {
			a.sig = nil
		} else {
			a.drawPopup(s, true)
		}
	}
	if p := a.pop; p != nil {
		if a.cur() != p.v || p.v.Pos != p.at || a.mode != modeNone {
			a.pop = nil
		} else {
			a.drawPopup(p, false)
		}
	}
}

func (a *App) drawComp(l *completion) {
	c, t := a.c, a.c.theme
	if a.curY < 0 {
		l.h = 0
		return
	}
	below, above := a.h()-2-a.curY, a.curY
	h := min(10, len(l.shown), max(below, above))
	if h < 1 {
		return
	}
	l.top = max(min(l.top, l.sel, len(l.shown)-h), l.sel-h+1)
	labels, details := 0, 0
	for _, it := range l.shown[l.top : l.top+h] {
		labels = max(labels, displaywidth.String(it.label))
		details = max(details, displaywidth.String(it.detail))
	}
	labels, details = min(labels, 44), min(details, 34)
	w := min(labels+details+11, a.w()-2)
	start := l.shown[l.sel].start
	x := max(1, min(a.curX-(l.v.col(l.v.Pos)-l.v.col(start))-1, a.w()-w-1))
	y := a.curY + 1
	if below < h {
		y = a.curY - h
	}
	l.x, l.y, l.w, l.h = x, y, w, h
	for i := range h {
		it, bg := l.shown[l.top+i], t.Panel
		if l.top+i == l.sel {
			bg = t.Sel
		}
		c.fill(x, y+i, w, 1, bg)
		c.text(x+1, y+i, labels, it.label, c.style(t.FG, bg))
		kind := "emmet"
		if !it.emmet {
			kind = kindNames[0]
			if it.kind > 0 && it.kind < len(kindNames) {
				kind = kindNames[it.kind]
			}
		} else if it.detail != "" {
			it.detail = ""
		}
		c.text(x+labels+2, y+i, 7, kind, c.style(t.Accent, bg))
		c.text(x+labels+10, y+i, w-labels-11, it.detail, c.style(t.Dim, bg))
	}
}

func wrap(s string, w int) (out []string) {
	for displaywidth.String(s) > w {
		cut, space := 0, 0
		eachCell(s, 1, func(off, col, cw int, ch string) bool {
			if col+cw > w {
				return false
			}
			if ch == " " && col > w/3 {
				space = off
			}
			cut = off + len(ch)
			return true
		})
		if space > 0 {
			cut = space
		}
		if cut == 0 {
			break
		}
		out = append(out, s[:cut])
		s = strings.TrimLeft(s[cut:], " ")
	}
	return append(out, s)
}

// drawPopup shows text above the cursor line, or below when there is no room.
func (a *App) drawPopup(p *popup, above bool) {
	c, t := a.c, a.c.theme
	if a.curY < 0 {
		return
	}
	room := min(a.w()-6, 76)
	if room < 10 {
		return
	}
	var lines []string
	for _, l := range p.lines {
		lines = append(lines, wrap(l, room)...)
	}
	up, down := a.curY, a.h()-2-a.curY
	space := down
	if above && up >= len(lines)+2 || !above && down < len(lines)+2 && up > down {
		space = up
	}
	n := min(len(lines), space-2, 20)
	if n < 1 {
		return
	}
	cut := len(lines) > n
	lines = slices.Clone(lines[:n])
	if cut {
		lines[n-1] = "..."
	}
	w := 0
	for _, l := range lines {
		w = max(w, displaywidth.String(l))
	}
	x, y := max(0, min(a.curX-1, a.w()-w-4)), a.curY+1
	if space == up && !(space == down && !above) {
		y = a.curY - n - 2
	}
	c.box(x, y, w+4, n+2)
	done := 0
	for i, l := range lines {
		c.text(x+2, y+1+i, w, l, c.style(t.FG, t.Panel))
		if i == 0 && p.to > p.from || done > 0 { // the current parameter
			from, to := max(0, p.from-done), min(len(l), p.to-done)
			if from < to {
				c.text(x+2+displaywidth.String(l[:from]), y+1+i, w, l[from:to], c.style(t.Accent, t.Panel).Bold(true))
			}
		}
		if p.to > 0 {
			done += len(l) + 1
		}
	}
}

// diagColor picks the theme color for a severity.
func (t *Theme) diagColor(severity int) tcell.Color {
	switch severity {
	case 1:
		return t.Error
	case 2:
		return t.Warn
	}
	return t.Accent
}

// serverNames lists the servers of a document for the status bar.
func (d *Doc) serverNames() string {
	var names []string
	for _, c := range d.clients {
		n := c.server.Name
		if !c.ready {
			n += "..."
		}
		names = append(names, n)
	}
	if names == nil {
		return ""
	}
	return " (" + strings.Join(names, ", ") + ")"
}
