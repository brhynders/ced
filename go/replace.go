package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
)

// This file replaces what the project search found.

var errChanged = errors.New("changed since the search")

// replaced remembers a file for undo, with the bytes as they are on disk.
type replaced struct {
	path          string
	before, after string
}

var groupRef = regexp.MustCompile(`\$(\$|&|\d+)`)

// template turns what the user typed into what regexp.Expand wants: $1x means
// group 1 and then an x, and $& is the whole match.
func template(s string) string {
	s = groupRef.ReplaceAllStringFunc(s, func(m string) string {
		switch m {
		case "$$":
			return m
		case "$&":
			return "${0}"
		}
		return "${" + m[1:] + "}"
	})
	return strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\t`, "\t").Replace(s)
}

// swap is one replacement in a line.
type swap struct {
	from, to int
	text     string
}

func (m *matcher) swaps(line, with string) (out []swap) {
	if m.re == nil {
		low := line
		if m.fold {
			low = lowerBytes(line)
		}
		for _, r := range m.in(line, []byte(low), -1) {
			out = append(out, swap{r[0], r[1], with})
		}
		return out
	}
	with = template(with)
	for _, r := range m.re.FindAllStringSubmatchIndex(line, -1) {
		if r[1] > r[0] && (!m.word || wordAt(line, r[0], r[1])) {
			out = append(out, swap{r[0], r[1], string(m.re.ExpandString(nil, with, line, r))})
		}
	}
	return out
}

// swapsIn works out the replacements for the hits of one file, by line.
func (m *matcher) swapsIn(lines []string, hits []hit, with string) (map[int][]swap, int, error) {
	out, n := map[int][]swap{}, 0
	for _, h := range hits {
		if !h.isLine(lines, h.line) {
			return nil, 0, errChanged
		}
		s := m.swaps(strings.TrimSuffix(lines[h.line], "\r"), with)
		out[h.line] = s
		n += len(s)
	}
	return out, n, nil
}

func (h *hit) isLine(lines []string, l int) bool {
	if l < 0 || l >= len(lines) || len(lines[l]) < h.off {
		return false
	}
	return strings.TrimSuffix(lines[l], "\r") == h.text || h.part && strings.HasPrefix(lines[l][h.off:], h.text)
}

// replaceText returns a file's text, as it is on disk, with the matches in
// the lines of hits replaced. Line endings stay as they are.
func (m *matcher) replaceText(text string, hits []hit, with string) (string, int, error) {
	lines := strings.Split(text, "\n")
	swaps, n, err := m.swapsIn(lines, hits, with)
	if err != nil {
		return "", 0, err
	}
	for l, list := range swaps {
		s := lines[l]
		var b strings.Builder
		at := 0
		for _, w := range list {
			b.WriteString(s[at:w.from])
			if strings.HasSuffix(s, "\r") {
				w.text = strings.ReplaceAll(w.text, "\n", "\r\n")
			}
			b.WriteString(w.text)
			at = w.to
		}
		b.WriteString(s[at:])
		lines[l] = b.String()
	}
	return strings.Join(lines, "\n"), n, nil
}

func (d *Doc) diskText() string {
	if d.CRLF {
		return strings.ReplaceAll(d.Buf.String(), "\n", "\r\n")
	}
	return d.Buf.String()
}

// askReplace checks that everything is known before asking.
func (a *App) askReplace() {
	s := &a.search
	switch {
	case a.replacing:
		s.note = "Still working on the last one"
	case s.err != nil || s.query == "":
	case s.running || s.replace:
		s.note = "Still searching..."
	case s.more:
		s.note = fmt.Sprintf("More than %d lines match; narrow the search to replace", maxHits)
	case len(s.hits) > 0:
		s.asking = true
	}
}

// replaceAll replaces the matches in the listed lines. Open files change in
// their tabs and can be undone there; they are saved unless they had unsaved
// edits before. The others are written to disk.
func (a *App) replaceAll() {
	s := &a.search
	m, with := s.m, s.with
	var files [][]hit
	for i, h := range s.hits {
		if i == 0 || s.hits[i-1].path != h.path {
			files = append(files, nil)
		}
		files[len(files)-1] = append(files[len(files)-1], h)
	}
	var undo []replaced
	var closed [][]hit
	count, failed, unsaved, first := 0, 0, 0, error(nil)
	fail := func(path string, err error) {
		if failed++; first == nil {
			first = fmt.Errorf("%s: %w", path, reason(err))
		}
	}
	for _, hits := range files {
		path := absPath(a.root, hits[0].path)
		_, _, v := a.findView(path)
		if v == nil {
			closed = append(closed, hits)
			continue
		}
		d := v.Doc
		clean, before := !d.Buf.Dirty(), d.diskText()
		swaps, n, err := m.swapsIn(d.Buf.Lines, hits, with)
		if err == nil && clean && d.changedOnDisk() {
			err = errChanged
		}
		if err != nil {
			fail(hits[0].path, err)
			continue
		}
		d.Buf.Group(func() {
			for i := len(hits) - 1; i >= 0; i-- {
				l, list := hits[i].line, swaps[hits[i].line]
				for k := len(list) - 1; k >= 0; k-- {
					d.Buf.Replace(Pos{l, list[k].from}, Pos{l, list[k].to}, list[k].text, v.Pos)
				}
			}
		})
		count += n
		if !clean {
			unsaved++
		} else if err := d.Save(); err != nil {
			fail(hits[0].path, err)
		} else {
			a.didSave(d)
		}
		undo = append(undo, replaced{path, before, d.diskText()})
	}

	s.note, a.replacing = "Replacing...", true
	root := a.root
	go func() {
		var mu sync.Mutex
		var wg sync.WaitGroup
		slots := make(chan struct{}, 8)
		var written []string
		for _, hits := range closed {
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots; wg.Done() }()
				path := absPath(root, hits[0].path)
				before, err := os.ReadFile(path)
				var after string
				n := 0
				if err == nil {
					after, n, err = m.replaceText(string(before), hits, with)
				}
				if err == nil && after != string(before) {
					err = writeFile(path, after)
				}
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					fail(hits[0].path, err)
					return
				}
				count += n
				written = append(written, path)
				undo = append(undo, replaced{path, string(before), after})
			}()
		}
		wg.Wait()
		a.post <- func() {
			a.replacing, a.replaced = false, undo
			for _, p := range written {
				a.filesChanged(p, 2)
			}
			note := fmt.Sprintf("Replaced %s in %s", plural(count, "match"), plural(len(undo), "file"))
			if unsaved > 0 {
				note += fmt.Sprintf("; %d with unsaved edits not saved", unsaved)
			}
			if failed > 0 {
				note += fmt.Sprintf("; %d left alone (%v)", failed, first)
			}
			a.replaceDone(note)
		}
	}()
}

func (a *App) replaceDone(note string) {
	if a.mode == modeSearch {
		a.startSearch()
	} else {
		a.say("%s", note)
	}
	a.search.note = note
	if len(a.replaced) > 0 {
		a.search.note += ".  Ctrl+Z undoes it"
	}
	a.checkDisk()
}

// undoReplace puts back every file that hasn't changed since.
func (a *App) undoReplace() {
	if a.replacing || len(a.replaced) == 0 {
		return
	}
	n, left := 0, 0
	for _, r := range a.replaced {
		var err error
		if _, _, v := a.findView(r.path); v != nil {
			d := v.Doc
			if d.diskText() != r.after {
				left++
				continue
			}
			clean := !d.Buf.Dirty() && !d.changedOnDisk()
			text := r.before
			if d.CRLF {
				text = strings.ReplaceAll(text, "\r\n", "\n")
			}
			d.Buf.Update(text, v.Pos)
			d.Buf.BreakMerge()
			if clean {
				if err = d.Save(); err == nil {
					a.didSave(d)
				}
			}
		} else if now, e := os.ReadFile(r.path); e != nil || string(now) != r.after {
			left++
			continue
		} else if err = writeFile(r.path, r.before); err == nil {
			a.filesChanged(r.path, 2)
		}
		if err != nil {
			left++
		} else {
			n++
		}
	}
	a.replaced = nil
	note := "Undid the replacement in " + plural(n, "file")
	if left > 0 {
		note += fmt.Sprintf("; %d changed since and left alone", left)
	}
	a.replaceDone(note)
}

// dismiss takes the selected line, or its whole file, off the list, so that
// it isn't replaced.
func (s *Search) dismiss(file bool) {
	if s.running || s.replace || s.sel >= len(s.hits) {
		return
	}
	sel, path := s.sel, s.hits[s.sel].path
	var keep []hit
	at := len(s.hits)
	for i, h := range s.hits {
		if i == sel || file && h.path == path {
			at = min(at, len(keep))
			continue
		}
		keep = append(keep, h)
	}
	top := s.top
	s.hits, s.rows, s.nfiles = nil, nil, 0
	s.append(keep)
	s.top = top
	s.move(at)
}
