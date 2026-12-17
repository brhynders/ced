package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/clipperhouse/displaywidth"
	"github.com/gdamore/tcell/v3"
)

// This file is the search through all files of the project.

const (
	maxHits       = 5000
	maxSearchFile = 16 << 20
	maxHitText    = 500 // bytes kept of a long line
)

// hit is a line with at least one match.
type hit struct {
	path     string // relative to the project
	line     int
	col, end int      // the first match
	text     string   // the line, or the part around the match if it is long
	off      int      // where text starts in the line
	at       [][2]int // matches in text
	part     bool     // text is not the whole line
}

// Search is the panel's state. It outlives the panel, for F4 and reopening.
type Search struct {
	query             string
	caseOn, word, reg bool
	err               error

	hits    []hit
	rows    []int // what the list shows: an index into hits, or -1 for a file name above the next one
	nfiles  int
	sel     int // in hits
	top     int // in rows
	follow  bool
	slide   slide
	replace bool // the next results belong to a new search
	keep    *hit // select this one when it turns up
	running bool
	more    bool // stopped at maxHits
	capped  bool // too many files to look at
	stop    context.CancelFunc
	list    func() ([]string, bool)

	marked   bool // the active field is selected: typing replaces it
	showWith bool // there is a replacement field,
	onWith   bool // and it has the cursor
	with     string
	asking   bool   // whether to replace
	note     string // shown until the next key
	m        *matcher

	x, y, w, n     int // the box, with n rows in the list
	head           int // how many fields there are
	toggleX, after int // where the toggles start and end
}

// --- Matching ---------------------------------------------------------------

type matcher struct {
	re   *regexp.Regexp // nil for plain text
	text []byte
	fold bool
	word bool
}

var escapes = regexp.MustCompile(`\\(p\{\^?\w+\}|.)`)

// newMatcher follows the find bar: a lowercase query ignores case.
func newMatcher(q string, caseOn, word, reg bool) (*matcher, error) {
	m := &matcher{text: []byte(q), word: word}
	plain := q
	if reg {
		plain = escapes.ReplaceAllString(q, "") // the S in \S isn't a capital letter
	}
	m.fold = !caseOn && plain == strings.ToLower(plain)
	if reg {
		if m.fold {
			q = "(?i)" + q
		}
		re, err := regexp.Compile(q)
		if err != nil {
			return nil, err
		}
		m.re = re
	}
	return m, nil
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// wordAt reports whether a match has no letters directly beside it that would
// make it part of a longer word.
func wordAt(s string, from, to int) bool {
	before, _ := utf8.DecodeLastRuneInString(s[:from])
	first, _ := utf8.DecodeRuneInString(s[from:])
	last, _ := utf8.DecodeLastRuneInString(s[:to])
	after, _ := utf8.DecodeRuneInString(s[to:])
	return !(from > 0 && isWord(before) && isWord(first)) && !(to < len(s) && isWord(after) && isWord(last))
}

// in returns the matches in a line; low is the line in lowercase if m.fold.
func (m *matcher) in(s string, low []byte, most int) (out [][2]int) {
	add := func(from, to int) {
		if to > from && (!m.word || wordAt(s, from, to)) {
			out = append(out, [2]int{from, to})
		}
	}
	if m.re != nil {
		for _, r := range m.re.FindAllStringIndex(s, most) {
			add(r[0], r[1])
		}
		return out
	}
	for off := 0; most < 0 || len(out) < most; {
		i := bytes.Index(low[off:], m.text)
		if i < 0 {
			break
		}
		n := len(out)
		add(off+i, off+i+len(m.text))
		if len(out) > n {
			off += i + len(m.text)
		} else {
			off += i + 1
		}
	}
	return out
}

// file returns the hits in a file's text.
func (m *matcher) file(ctx context.Context, path string, text []byte) (out []hit) {
	low := text
	if m.re == nil {
		if m.fold {
			low = lowerBytes(text)
		}
		if !bytes.Contains(low, m.text) { // most files end here
			return nil
		}
	}
	for line, start := 0, 0; start <= len(text) && len(out) < maxHits; line++ {
		if line%1024 == 0 && ctx.Err() != nil {
			return nil
		}
		end := len(text)
		if i := bytes.IndexByte(text[start:], '\n'); i >= 0 {
			end = start + i
		}
		next := end + 1
		if m.re == nil { // go straight to the next line that has it
			i := bytes.Index(low[start:], m.text)
			if i < 0 {
				break
			}
			if start+i > end {
				line += bytes.Count(text[start:start+i], []byte("\n")) - 1
				start = bytes.LastIndexByte(text[:start+i], '\n') + 1
				continue
			}
		}
		if end > start && text[end-1] == '\r' {
			end--
		}
		s := string(text[start:end])
		if at := m.in(s, low[start:end], 1000); len(at) > 0 {
			out = append(out, newHit(path, line, s, at))
		}
		start = next
	}
	return out
}

func lowerBytes[T string | []byte](s T) T {
	low := make([]byte, len(s))
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		low[i] = c
	}
	return T(low)
}

func newHit(path string, line int, s string, at [][2]int) hit {
	h := hit{path: path, line: line, col: at[0][0], end: at[0][1], text: s, at: at}
	if len(s) <= maxHitText {
		return h
	}
	from := max(0, h.col-60)
	for from > 0 && !utf8.RuneStart(s[from]) {
		from--
	}
	to := min(len(s), from+maxHitText)
	for to < len(s) && !utf8.RuneStart(s[to]) {
		to--
	}
	h.part, h.off, h.text, h.at = true, from, strings.Clone(s[from:to]), nil
	for _, r := range at {
		if r[0] < to {
			h.at = append(h.at, [2]int{r[0] - from, min(r[1], to) - from})
		}
	}
	return h
}

// --- Files ------------------------------------------------------------------

// projectFiles lists the files to search, relative to root: in a Git
// repository those that aren't ignored. capped means there were too many.
func projectFiles(root string) (files []string, capped bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// fsmonitor could name a program to run, and a project isn't trusted.
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		files = listFiles(root)
		slices.Sort(files)
		return files, len(files) >= maxListed
	}
	for _, f := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if st, err := os.Lstat(filepath.Join(root, f)); err == nil && st.IsDir() { // a repository inside this one
			for _, sub := range listFiles(filepath.Join(root, f)) {
				files = append(files, filepath.Join(f, sub))
			}
		} else if err == nil && st.Mode().IsRegular() {
			files = append(files, f)
		}
	}
	slices.Sort(files)
	return slices.Compact(files), false // a file in a merge conflict is listed more than once
}

// readText returns nil for files that aren't text.
func readText(path string) []byte {
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Size() > maxSearchFile {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	head := make([]byte, 8192)
	n, err := io.ReadFull(f, head)
	if bytes.IndexByte(head[:n], 0) >= 0 {
		return nil
	}
	if err != nil {
		return head[:n]
	}
	rest, err := io.ReadAll(io.LimitReader(f, maxSearchFile))
	if err != nil || bytes.IndexByte(rest, 0) >= 0 {
		return nil
	}
	return append(head, rest...)
}

type found struct {
	hits               []hit
	done, more, capped bool
}

// searchFiles looks through files on all cores and hands over the hits in the
// order of the files, a batch at a time. unsaved has the text of edited ones.
func searchFiles(ctx context.Context, root string, files []string, unsaved map[string][]byte, m *matcher, emit func(found)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		i    int
		hits []hit
	}
	results := make(chan result, 64)
	var next atomic.Int64
	for range min(runtime.NumCPU(), 8) {
		go func() {
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(files) {
					return
				}
				text, ok := unsaved[files[i]]
				if !ok {
					text = readText(filepath.Join(root, files[i]))
				}
				select {
				case results <- result{i, m.file(ctx, files[i], text)}:
				case <-ctx.Done():
				}
			}
		}()
	}
	waiting := map[int][]hit{}
	var batch []hit
	total, last := 0, time.Now()
	for n := 0; n < len(files); {
		select {
		case r := <-results:
			waiting[r.i] = r.hits
		case <-ctx.Done():
			return
		}
		for hits, ok := waiting[n]; ok; hits, ok = waiting[n] {
			delete(waiting, n)
			n++
			batch = append(batch, hits...)
			if total+len(batch) > maxHits {
				emit(found{hits: batch[:maxHits-total], done: true, more: true})
				return
			}
		}
		if len(batch) > 0 && time.Since(last) > 50*time.Millisecond {
			emit(found{hits: batch})
			total += len(batch)
			batch, last = nil, time.Now()
		}
	}
	emit(found{hits: batch, done: true})
}

// --- Panel ------------------------------------------------------------------

// openSearch shows the panel with the selected text, or the last search.
func (a *App) openSearch() {
	s := &a.search
	query := s.query
	if v := a.cur(); a.mode == modeFind && a.input != "" {
		query = a.input
	} else if v != nil && v.HasSel() {
		if from, to := v.Sel(); from.Line == to.Line && to.Col-from.Col < 200 {
			query = v.Doc.Buf.Text(from, to)
		}
	}
	s.keep = nil
	if query == s.query && s.sel < len(s.hits) {
		h := s.hits[s.sel]
		s.keep = &h
	}
	a.setMode(modeSearch)
	root := a.root
	s.list = sync.OnceValues(func() ([]string, bool) { return projectFiles(root) })
	a.input, s.marked, s.follow = query, query != "", true
	s.query, s.onWith, s.showWith, s.asking, s.note = query, false, false, false, ""
	a.startSearch()
}

func (a *App) startSearch() {
	s := &a.search
	if s.stop != nil {
		s.stop()
	}
	s.err, s.running, s.replace, s.note = nil, false, true, ""
	m, err := newMatcher(s.query, s.caseOn, s.word, s.reg)
	s.m = m
	if s.query == "" || err != nil {
		s.err = err
		s.add(found{done: true})
		return
	}
	unsaved := map[string][]byte{}
	a.eachView(func(_ *Pane, _ int, v *View) bool {
		if v.Doc != nil && v.Doc.Path != "" && v.Doc.Buf.Dirty() {
			unsaved[a.rel(v.Doc.Path)] = []byte(v.Doc.Buf.String())
		}
		return true
	})
	ctx, cancel := context.WithCancel(context.Background())
	s.stop, s.running = cancel, true
	root, list := a.root, s.list
	go func() {
		select { // more typing may follow
		case <-time.After(60 * time.Millisecond):
		case <-ctx.Done():
			return
		}
		files, capped := list()
		searchFiles(ctx, root, files, unsaved, m, func(f found) {
			f.capped = capped
			select {
			case a.post <- func() {
				if ctx.Err() == nil {
					a.search.add(f)
				}
			}:
			case <-ctx.Done():
			}
		})
	}()
}

func (s *Search) add(f found) {
	if s.replace { // the old results stay until there is something new
		s.hits, s.rows, s.nfiles, s.sel, s.top, s.replace = nil, nil, 0, 0, 0, false
	}
	s.append(f.hits)
	s.running, s.more, s.capped = !f.done, f.more, f.capped
	if f.done {
		s.keep = nil
	}
}

func (s *Search) append(hits []hit) {
	for _, h := range hits {
		if n := len(s.hits); n == 0 || s.hits[n-1].path != h.path {
			s.rows = append(s.rows, -1)
			s.nfiles++
		}
		if k := s.keep; k != nil && h.path == k.path && h.line <= k.line {
			s.sel, s.follow = len(s.hits), true
		}
		s.rows = append(s.rows, len(s.hits))
		s.hits = append(s.hits, h)
	}
}

// editWith moves the cursor into the replacement field or back.
func (a *App) editWith(on bool) {
	s := &a.search
	s.onWith, s.showWith = on, s.showWith || on
	a.input = s.query
	if on {
		a.input = s.with
	}
	s.marked = a.input != ""
}

func (a *App) searchChanged() {
	s := &a.search
	s.asking = false
	if s.onWith {
		s.with = a.input
		return
	}
	s.query, s.keep = a.input, nil
	a.startSearch()
}

func (s *Search) move(to int) {
	s.sel = max(0, min(to, len(s.hits)-1))
	s.follow, s.keep = true, nil
}

func (a *App) searchKey(name, text string) {
	s := &a.search
	s.note = ""
	if s.asking {
		if s.asking = false; strings.ToLower(text) == "y" {
			a.replaceAll()
		}
		return
	}
	marked := s.marked
	s.marked = false
	if text != "" {
		if marked {
			a.input = ""
		}
		a.inputAdd(text)
		return
	}
	switch name {
	case "up", "shift+f4":
		s.move(s.sel - 1)
	case "down", "f4":
		s.move(s.sel + 1)
	case "pgup":
		s.move(s.sel - max(1, s.n-2))
	case "pgdn":
		s.move(s.sel + max(1, s.n-2))
	case "ctrl+home":
		s.move(0)
	case "ctrl+end":
		s.move(len(s.hits) - 1)
	case "alt+c", "alt+w", "alt+r":
		s.marked = marked
		a.toggleSearch(strings.Index("cwr", name[4:]))
	case "tab", "shift+tab":
		a.editWith(!s.onWith)
	case "enter":
		if s.onWith {
			a.askReplace()
		} else {
			a.openHit()
		}
	case "delete", "shift+delete":
		s.marked = marked
		s.dismiss(name != "delete")
	case "ctrl+z":
		s.marked = marked
		a.undoReplace()
	case "backspace", "ctrl+v":
		if marked {
			a.input = ""
			if name == "backspace" {
				a.inputChanged()
				return
			}
		}
		a.textKey(name, text)
	default:
		a.textKey(name, text)
	}
}

func (a *App) toggleSearch(i int) {
	s := &a.search
	on := []*bool{&s.caseOn, &s.word, &s.reg}[i]
	*on = !*on
	s.keep = nil
	a.startSearch()
}

// openHit goes to the selected result and selects the match.
func (a *App) openHit() {
	s := &a.search
	if s.replace || s.sel >= len(s.hits) { // what is listed belongs to an earlier query
		return
	}
	h := s.hits[s.sel]
	a.setMode(modeNone)
	path := absPath(a.root, h.path)
	if _, err := os.Stat(path); err != nil {
		if _, _, v := a.findView(path); v == nil { // opening would start a new file
			a.say("%s is gone", h.path)
			return
		}
	}
	a.jump(place{path: path})
	v := a.cur()
	if v == nil || v.Doc.Path != path {
		return
	}
	if !s.reg {
		a.lastFind = s.query // F3 goes on in this file
	}
	// Edits may have moved the line since; take the nearest one like it.
	lines := v.Doc.Buf.Lines
	line := -1
	for d := 0; d <= len(lines) && line < 0; d++ {
		if h.isLine(lines, h.line-d) {
			line = h.line - d
		} else if h.isLine(lines, h.line+d) {
			line = h.line + d
		}
	}
	if line < 0 {
		v.Goto(Pos{min(h.line, len(lines)-1), 0}, false)
		a.say("This line has changed since the search")
		return
	}
	v.Goto(Pos{line, h.col}, false)
	v.Goto(Pos{line, min(h.end, len(lines[line]))}, true)
}

// nextHit walks through the results with the panel closed.
func (a *App) nextHit(step int) {
	s := &a.search
	if s.running && s.replace {
		a.say("Still searching...")
		return
	}
	if len(s.hits) == 0 || s.replace {
		a.say("No search results; Alt+S searches the project")
		return
	}
	to := s.sel + step
	if to < 0 || to >= len(s.hits) {
		a.say("That was the %s result", map[bool]string{true: "first", false: "last"}[to < 0])
		return
	}
	s.move(to)
	a.openHit()
	if a.msg == "" {
		a.say("Result %d of %d", s.sel+1, len(s.hits))
	}
}

func (a *App) searchMouse(kind mouseKind, btn tcell.ButtonMask, x, y int) {
	s := &a.search
	if kind == mouseWheel {
		_, dy := wheelAmount(btn)
		s.slide.add(dy)
		return
	}
	if x < s.x || x >= s.x+s.w || y < s.y || y >= s.y+s.n+s.head+4 {
		a.setMode(modeNone)
		return
	}
	if y == s.y+1 && x >= s.toggleX && x < s.after {
		at := s.toggleX
		for i, l := range searchToggles {
			if x < at+len(l)+3 {
				a.toggleSearch(i)
				return
			}
			at += len(l) + 3
		}
	}
	s.asking, s.note = false, ""
	if y == s.y+1 || y == s.y+2 && s.head == 2 {
		a.editWith(y == s.y+2)
		s.marked = false
		return
	}
	first := s.y + s.head + 2
	if r := s.top + y - first; y >= first && y < first+s.n && r < len(s.rows) {
		if s.rows[r] < 0 {
			r++ // a file name stands for its first result
		}
		s.move(s.rows[r])
		a.openHit()
	}
}

var searchToggles = []string{"Case", "Word", "Regex"}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	if strings.HasSuffix(what, "ch") {
		what += "e"
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func (s *Search) info() string {
	switch {
	case s.asking && s.with == "":
		return fmt.Sprintf("Delete the matches in %s in %s?  [y]es  [Esc] no", plural(len(s.hits), "line"), plural(s.nfiles, "file"))
	case s.asking:
		return fmt.Sprintf("Replace the matches in %s in %s?  [y]es  [Esc] no", plural(len(s.hits), "line"), plural(s.nfiles, "file"))
	case s.note != "":
		return s.note
	}
	switch {
	case s.err != nil:
		return strings.TrimPrefix(s.err.Error(), "error parsing regexp: ")
	case s.query == "":
		return "A lowercase search ignores case"
	case s.running && (s.replace || len(s.hits) == 0):
		return "Searching..."
	}
	out := plural(len(s.hits), "line") + " in " + plural(s.nfiles, "file")
	if len(s.hits) == 0 {
		out = "Nothing found"
	}
	if s.more {
		out = fmt.Sprintf("The first %d lines, in %s", len(s.hits), plural(s.nfiles, "file"))
	} else if s.running {
		out += "..."
	}
	if s.capped {
		out += fmt.Sprintf(" (only %d files were searched)", maxListed)
	}
	return out
}

func (a *App) drawSearch() {
	c, t, s := a.c, a.c.theme, &a.search
	s.head = 1
	if s.showWith {
		s.head = 2
	}
	s.w, s.n, s.y = min(a.w()-2, 120), a.h()-7-s.head, 1
	s.x = (a.w() - s.w) / 2
	if s.n < 1 {
		s.n = 0
		return
	}
	x, y, w := s.x, s.y, s.w
	c.box(x, y, w, s.n+4+s.head)
	list := y + s.head + 2
	dim := c.style(t.Dim, t.Panel)
	for i := 1; i < w-1; i++ {
		c.put(x+i, list-1, "─", c.style(t.Border, t.Panel))
	}

	s.after = x + w - 1
	s.toggleX = s.after
	for _, l := range searchToggles {
		s.toggleX -= len(l) + 3
	}
	if s.toggleX < x+14 { // no room; the keys still work
		s.toggleX = s.after
	} else {
		at := s.toggleX
		for i, l := range searchToggles {
			st := dim
			if []bool{s.caseOn, s.word, s.reg}[i] {
				st = c.style(t.Panel, t.Accent)
			}
			c.text(at, y+1, len(l)+2, " "+l+" ", st)
			at += len(l) + 3
		}
	}
	field := func(y int, text, hint string, active bool) {
		bg := t.Panel
		if s.marked && active {
			bg = t.Sel
		}
		room := s.toggleX - x - 4
		end := c.text(x+2, y, room, tail(text, room-1), c.style(t.FG, bg))
		if text == "" {
			c.text(x+2, y, room, hint, dim)
		}
		if active {
			c.scr.ShowCursor(end, y)
		}
	}
	field(y+1, s.query, "Search the project", !s.onWith)
	if s.showWith {
		field(y+2, s.with, "Replace with (empty deletes)", s.onWith)
	}

	row := slices.Index(s.rows, s.sel)
	if s.follow && row >= 0 {
		if row < s.top+1 {
			s.top = row
			if s.rows[max(0, row-1)] < 0 {
				s.top = row - 1 // with its file name
			}
		}
		s.top = max(s.top, row-s.n+1)
	}
	s.top = max(0, min(s.top, len(s.rows)-s.n))
	for i := 0; i < s.n && s.top+i < len(s.rows); i++ {
		r := s.rows[s.top+i]
		if r < 0 {
			p := s.hits[s.rows[s.top+i+1]].path
			at := c.text(x+2, list+i, w-4, filepath.Base(p), c.style(t.Accent, t.Panel).Bold(true))
			if dir := filepath.Dir(p); dir != "." {
				c.text(at+2, list+i, x+w-4-at, dir, dim)
			}
			continue
		}
		bg := t.Panel
		if r == s.sel {
			bg = t.Sel
		}
		c.fill(x+1, list+i, w-2, 1, bg)
		var swaps []swap
		if h := &s.hits[r]; s.showWith && s.m != nil && !s.replace {
			swaps = s.m.swaps(h.text, s.with)
		}
		c.drawHit(&s.hits[r], swaps, x+2, list+i, w-4, bg)
	}

	st := dim
	if s.asking || s.note != "" {
		st = c.style(t.Warn, t.Panel)
	} else if s.err != nil {
		st = c.style(t.Error, t.Panel)
	}
	end := c.text(x+2, list+s.n, w-4, s.info(), st)
	hint := "Tab replace  Alt+C case  Alt+W word  Alt+R regex"
	if s.onWith {
		hint = "Enter replace all  Del skip line  Shift+Del skip file"
	}
	if x+w-2-len(hint) > end+2 {
		c.text(x+w-2-len(hint), list+s.n, len(hint), hint, dim)
	}
}

// drawHit shows a line without its indentation, the first match in sight.
func (c *Canvas) drawHit(h *hit, swaps []swap, x, y, w int, bg tcell.Color) {
	t := c.theme
	num := fmt.Sprint(h.line + 1)
	c.text(x+max(0, 6-len(num)), y, w, num, c.style(t.Dim, bg))
	x, w = x+max(6, len(num))+2, w-max(6, len(num))-2
	if w < 1 {
		return
	}
	end := x + w
	from := min(len(leading(h.text)), h.at[0][0])
	cut := h.off > 0
	for displaywidth.String(h.text[from:h.at[0][0]]) > w*2/3 {
		_, n := utf8.DecodeRuneInString(h.text[from:])
		from += n
		cut = true
	}
	if cut {
		x = c.text(x, y, end-x, "…", c.style(t.Dim, bg))
	}
	draw := func(to int, st Style) {
		if to > from {
			x = c.text(x, y, end-x, strings.ReplaceAll(h.text[from:to], "\t", " "), st)
			from = to
		}
	}
	plain := c.style(t.FG, bg)
	for _, w := range swaps {
		draw(w.from, plain)
		draw(w.to, c.style(t.Error, bg).StrikeThrough(true))
		x = c.text(x, y, end-x, strings.NewReplacer("\t", " ", "\n", "⏎").Replace(w.text), c.style(t.ANSI[2], bg).Bold(true))
	}
	if swaps != nil {
		draw(len(h.text), plain)
		return
	}
	for _, r := range h.at {
		draw(r[0], plain)
		draw(r[1], c.style(t.FG, t.Match))
	}
	draw(len(h.text), plain)
}
