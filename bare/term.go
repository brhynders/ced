package main

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

// Term is the terminal in raw mode. It knows nothing about colors: rows are
// drawn in the terminal's own, with reverse video for emphasis.
type Term struct {
	f    *os.File
	old  *term.State
	in   chan []byte
	prev []string // the rows on screen
}

func openTerm() (*Term, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("needs a terminal: %w", err)
	}
	old, err := term.MakeRaw(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	t := &Term{f: f, old: old, in: make(chan []byte)}
	// Alternate screen, bracketed paste, no wrapping at the right edge.
	f.WriteString("\x1b[?1049h\x1b[?2004h\x1b[?7l")
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := f.Read(buf)
			if n > 0 {
				t.in <- bytes.Clone(buf[:n])
			}
			if err != nil {
				close(t.in)
				return
			}
		}
	}()
	return t, nil
}

func (t *Term) close() {
	t.f.WriteString("\x1b[m\x1b[?7h\x1b[?2004l\x1b[?1049l\x1b[?25h")
	term.Restore(int(t.f.Fd()), t.old)
}

func (t *Term) size() (w, h int) {
	w, h, err := term.GetSize(int(t.f.Fd()))
	if err != nil || w < 1 || h < 1 {
		return 80, 24
	}
	return w, h
}

// draw writes the rows that changed and places the cursor.
func (t *Term) draw(rows []string, cx, cy int, extra string) {
	var b strings.Builder
	b.WriteString("\x1b[?2026h\x1b[?25l") // one update, where the terminal can
	for y, r := range rows {
		if y < len(t.prev) && t.prev[y] == r {
			continue
		}
		// Clearing comes first: after a full row it would eat the last cell.
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[m\x1b[K%s\x1b[m", y+1, r)
	}
	fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[?25h\x1b[?2026l%s", cy+1, cx+1, extra)
	t.prev = rows
	t.f.WriteString(b.String())
}

// Key is a named key like "ctrl+shift+left", typed text, or a "paste" with
// its text.
type Key struct{ Name, Text string }

var (
	pasteStart = []byte("\x1b[200~")
	pasteEnd   = []byte("\x1b[201~")

	letterKeys = map[byte]string{
		'A': "up", 'B': "down", 'C': "right", 'D': "left", 'H': "home", 'F': "end",
		'P': "f1", 'Q': "f2", 'R': "f3", 'S': "f4",
	}
	numberKeys = map[int]string{
		1: "home", 2: "insert", 3: "delete", 4: "end", 5: "pgup", 6: "pgdn", 7: "home", 8: "end",
		11: "f1", 12: "f2", 13: "f3", 14: "f4", 15: "f5", 17: "f6", 18: "f7", 19: "f8",
		20: "f9", 21: "f10", 23: "f11", 24: "f12",
	}
)

// parse reads one key from the front of b, which is not empty, and says how
// many bytes it took: 0 if the key is not complete yet. Keys it doesn't know
// come back without a name.
func parse(b []byte) (Key, int) {
	switch c := b[0]; {
	case c == 0x1b:
		return parseEscape(b)
	case c == '\r' || c == '\n':
		return Key{Name: "enter"}, 1
	case c == '\t':
		return Key{Name: "tab"}, 1
	case c == 0x7f:
		return Key{Name: "backspace"}, 1
	case c == 0x08: // what terminals send for Ctrl+Backspace
		return Key{Name: "ctrl+backspace"}, 1
	case c == 0:
		return Key{Name: "ctrl+space"}, 1
	case c <= 26:
		return Key{Name: "ctrl+" + string(rune('a'+c-1))}, 1
	case c < ' ':
		return Key{Name: "ctrl+" + string(`\]^_`[c-0x1c])}, 1
	}
	if !utf8.FullRune(b) {
		return Key{}, 0
	}
	_, n := utf8.DecodeRune(b)
	return Key{Text: string(b[:n])}, n
}

func parseEscape(b []byte) (Key, int) {
	if len(b) == 1 {
		return Key{}, 0
	}
	switch b[1] {
	case '[':
		i := 2
		for i < len(b) && b[i] >= 0x20 && b[i] < 0x40 {
			i++
		}
		if i == len(b) {
			return Key{}, 0
		}
		return parseCSI(b, i)
	case 'O':
		if len(b) < 3 {
			return Key{}, 0
		}
		return Key{Name: letterKeys[b[2]]}, 3
	case 0x1b:
		return Key{Name: "esc"}, 1
	}
	k, n := parse(b[1:]) // Alt sends Esc before the key
	if n == 0 {
		return k, 0
	}
	if name := cmp.Or(k.Name, k.Text); name != "" {
		return Key{Name: "alt+" + name}, n + 1
	}
	return Key{}, n + 1
}

// parseCSI reads "Esc [ numbers letter"; end is where the letter is.
func parseCSI(b []byte, end int) (Key, int) {
	var args [3]int
	for i, s := range strings.Split(string(b[2:end]), ";") {
		if i < len(args) {
			args[i], _ = strconv.Atoi(s)
		}
	}
	n := end + 1
	name := letterKeys[b[end]]
	switch b[end] {
	case '~':
		switch args[0] {
		case 200:
			size := bytes.Index(b[n:], pasteEnd)
			if size < 0 {
				return Key{}, 0
			}
			return pasteKey(b[n : n+size]), n + size + len(pasteEnd)
		case 27: // xterm's way to say a modified character
			return charKey(args[2], args[1]), n
		}
		name = numberKeys[args[0]]
	case 'u': // kitty's
		return charKey(args[0], args[1]), n
	case 'Z':
		return Key{Name: "shift+tab"}, n
	}
	if name == "" {
		return Key{}, n
	}
	return Key{Name: modifiers(args[1]) + name}, n
}

func modifiers(m int) string {
	s := ""
	if m--; m < 1 {
		return s
	}
	if m&4 != 0 {
		s += "ctrl+"
	}
	if m&2 != 0 {
		s += "alt+"
	}
	if m&1 != 0 {
		s += "shift+"
	}
	return s
}

func charKey(code, mod int) Key {
	names := map[int]string{9: "tab", 13: "enter", 27: "esc", 8: "backspace", 127: "backspace"}
	if name := names[code]; name != "" {
		return Key{Name: modifiers(mod) + name}
	}
	if code < ' ' {
		return Key{}
	}
	if mod < 3 { // at most Shift
		return Key{Text: string(rune(code))}
	}
	return Key{Name: modifiers(mod) + strings.ToLower(string(rune(code)))}
}

func pasteKey(b []byte) Key {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	return Key{Name: "paste", Text: strings.ReplaceAll(s, "\r", "\n")}
}

// giveUp reads a key from bytes that parse found incomplete and that nothing
// followed: a lone Esc is the Esc key, a paste without its end is still a
// paste, and anything else is dropped.
func giveUp(b []byte) (Key, int) {
	switch {
	case len(b) == 1 && b[0] == 0x1b:
		return Key{Name: "esc"}, 1
	case bytes.HasPrefix(b, pasteStart):
		return pasteKey(b[len(pasteStart):]), len(b)
	}
	return Key{}, len(b)
}
