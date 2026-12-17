package main

import (
	"bytes"
	"strconv"

	"github.com/gdamore/tcell/v3"
)

// Adapted from ttt's internal/term/win32_input.go (MIT, Copyright (c) 2026
// Eugene Yakhnenko).

// keyTty repairs Ctrl+/ from Windows Terminal, which reports the key without
// a character so that tcell drops it.
type keyTty struct{ tcell.Tty }

func (t keyTty) Read(b []byte) (int, error) {
	// A repaired report is one byte longer, so leave room for that.
	if len(b) < 64 {
		return t.Tty.Read(b)
	}
	n, err := t.Tty.Read(b[:len(b)/2])
	return copy(b, fixCtrlSlash(b[:n:n])), err
}

func fixCtrlSlash(in []byte) []byte {
	var out []byte
	last := 0
	for i := 0; i+1 < len(in); i++ {
		if in[i] != '\x1b' || in[i+1] != '[' {
			continue
		}
		end := i + 2
		for end < len(in) && (in[end] >= '0' && in[end] <= '9' || in[end] == ';') {
			end++
		}
		if end >= len(in) || in[end] != '_' {
			continue
		}
		p := bytes.Split(in[i+2:end], []byte(";")) // Vk;Sc;Uc;Kd;Cs;Rc
		if len(p) < 5 {
			continue
		}
		num := func(i int) int { n, _ := strconv.Atoi(string(p[i])); return n }
		const slash, ctrl, alt = 191, 0x0c, 0x03
		if num(0) != slash || num(2) != 0 || num(4)&ctrl == 0 || num(4)&alt != 0 {
			continue
		}
		p[2] = []byte("31")
		out = append(append(out, in[last:i+2]...), bytes.Join(p, []byte(";"))...)
		last, i = end, end
	}
	if out == nil {
		return in
	}
	return append(out, in[last:]...)
}
