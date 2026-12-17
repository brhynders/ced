package main

import (
	"time"
	"unicode/utf8"

	textmate "github.com/eugenioenko/textmate-go"
)

// Highlighter keeps TextMate state for one document. Lines are tokenized top
// to bottom, a slice of time per frame, so big files never block typing.
type Highlighter struct{ doc *textmate.Document }

const (
	categoryString  = textmate.TokenCategoryString
	categoryComment = textmate.TokenCategoryComment
)

type span struct {
	end   int // byte offset where the span stops
	style tokenStyle
}

func newHighlighter(l *Language, lines []string) *Highlighter {
	if l.Scope == "" {
		return nil
	}
	g, err := registry().LoadGrammar(l.Scope)
	if err != nil {
		return nil
	}
	d := textmate.NewDocument(g, textmate.DocumentOptions{
		TokenizeOptions: textmate.TokenizeOptions{TimeLimit: 100 * time.Millisecond, MaxLineBytes: 10000},
	})
	d.SetLines(lines)
	return &Highlighter{d}
}

func (h *Highlighter) edit(e Edit, lines []string) {
	if h != nil {
		_ = h.doc.ReplaceLines(e.From.Line, e.Old.Line+1, lines[e.From.Line:e.New.Line+1])
	}
}

// prepare tokenizes down to line `to`; false means it ran out of time and
// should be called again on the next frame.
func (h *Highlighter) prepare(to int, budget time.Duration) bool {
	if h == nil {
		return true
	}
	to = min(to, h.doc.Len())
	for start := time.Now(); ; {
		at := h.doc.MaterializedLines()
		if at >= to {
			return true
		}
		if time.Since(start) > budget {
			return false
		}
		h.doc.StateAt(min(at+20, to))
	}
}

// ready reports whether a line can be tokenized without catching up first. A
// line just edited counts: only the states after it are gone.
func (h *Highlighter) ready(line int) bool {
	return h != nil && line <= h.doc.MaterializedLines() && line < h.doc.Len()
}

func (h *Highlighter) spans(line int, text string, t *Theme) []span {
	if !h.ready(line) {
		return nil
	}
	res, ok := h.doc.Line(line)
	if !ok {
		return nil
	}
	out := make([]span, 0, len(res.Tokens))
	i, runes := 0, 0
	var ends []int // rune offset -> byte offset, only for non-ASCII lines
	if !isASCII(text) {
		for i = range text {
			ends = append(ends, i)
			runes++
		}
		ends = append(ends, len(text))
	}
	for _, tok := range res.Tokens {
		end := tok.End
		if ends != nil {
			end = ends[min(end, runes)]
		}
		out = append(out, span{min(end, len(text)), t.token(tok.Scopes)})
	}
	return out
}

func (h *Highlighter) tokenAt(p Pos, text string) (textmate.Token, bool) {
	if !h.ready(p.Line) {
		return textmate.Token{}, false
	}
	res, _ := h.doc.Line(p.Line)
	at := utf8.RuneCountInString(text[:p.Col])
	for _, tok := range res.Tokens {
		if at > tok.Start && at <= tok.End {
			return tok, true
		}
	}
	return textmate.Token{}, false
}

// category is the kind of token before a position, for rules like "no
// auto-close inside strings".
func (h *Highlighter) category(p Pos, text string) textmate.TokenCategory {
	if tok, ok := h.tokenAt(p, text); ok {
		return tok.Category()
	}
	return textmate.TokenCategoryPlain
}

func (h *Highlighter) scopes(p Pos, text string) []string {
	tok, _ := h.tokenAt(p, text)
	return tok.Scopes
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
