package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// foldPrefix says how many bytes at the start of s spell the lowercase q in
// any case, or -1.
func foldPrefix(s, q string) int {
	n := 0
	for _, want := range q {
		r, size := utf8.DecodeRuneInString(s[n:])
		if size == 0 || unicode.ToLower(r) != want {
			return -1
		}
		n += size
	}
	return n
}

// findIn lists where q is in line as pairs of bytes. With fold, q must be
// lowercase and matches any case.
func findIn(line, q string, fold bool) (found [][2]int) {
	for i := 0; i < len(line); {
		n := -1
		if fold {
			n = foldPrefix(line[i:], q)
		} else if j := strings.Index(line[i:], q); j >= 0 {
			i, n = i+j, len(q)
		} else {
			break
		}
		if n > 0 {
			found = append(found, [2]int{i, i + n})
			i += n
		} else {
			_, size := utf8.DecodeRuneInString(line[i:])
			i += size
		}
	}
	return found
}

// find looks for q from a position on, or backwards from before it, going
// around the ends of the file. A lowercase q matches any case.
func (d *Doc) find(q string, at Pos, back bool) (from, to Pos, ok bool) {
	fold := q == strings.ToLower(q)
	lines := d.buf.Lines
	for i := 0; q != "" && i <= len(lines); i++ {
		l := (at.Line + i) % len(lines)
		if back {
			l = ((at.Line-i)%len(lines) + len(lines)) % len(lines)
		}
		found := findIn(lines[l], q, fold)
		if back {
			for j := len(found) - 1; j >= 0; j-- {
				if m := found[j]; i > 0 || m[0] < at.Col {
					return Pos{l, m[0]}, Pos{l, m[1]}, true
				}
			}
			continue
		}
		for _, m := range found {
			if i > 0 || m[0] >= at.Col {
				return Pos{l, m[0]}, Pos{l, m[1]}, true
			}
		}
	}
	return at, at, false
}

// replaceAll swaps every q in the file for with, in one undo step, and says
// how many there were. Case always counts here.
func (d *Doc) replaceAll(q, with string) int {
	n := 0
	d.buf.Group(func() {
		for l := range d.buf.Lines {
			line := d.buf.Lines[l]
			if c := strings.Count(line, q); c > 0 {
				d.buf.Replace(Pos{l, 0}, Pos{l, len(line)}, strings.ReplaceAll(line, q, with), d.pos)
				n += c
			}
		}
	})
	d.anchor = d.pos
	d.clamp()
	return n
}
