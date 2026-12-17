package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v3"
)

type Mode int

const (
	modeNone Mode = iota
	// Text prompts:
	modeFind
	modeGoto
	modeSaveAs
	modeOpen
	modeRename
	modePick
	modeNewFile
	modeNewFolder
	modeRenameFile
	modeNewLanguage
	modeSearch
	// Questions:
	modeClose
	modeQuit
	modeOverwrite
	modeKill
	modeQuitBusy
	modeDelete
	modeDeleteForever
	modeMenu
	modeHelp
)

func (m Mode) isText() bool { return m >= modeFind && m <= modeSearch }

type grabKind int

const ( // what the held mouse button is doing
	grabNone grabKind = iota
	grabText
	grabTerm
	grabDivider
	grabSidebar
	grabTab
	grabFile
	grabBar
)

type App struct {
	c    *Canvas
	root string
	post chan func() // work handed back by goroutines
	wake chan struct{}

	panes, focus *Pane
	lastEdit     *Pane // where files open while a terminal has focus; may be nil
	tree         *Tree
	treeSel      int
	treeTop      int
	sidebarW     int
	sidebar      bool
	treeFocus    bool
	quit, stale  bool

	mode           Mode
	input          string
	findOrigin     Pos
	lastFind       string // for F3 after the find bar closes
	closeAfterSave bool
	pendingPath    string // save-as target awaiting overwrite confirmation

	clients    []*Client // running language servers
	lspCrashes map[string]int
	comp       *completion
	sig, pop   *popup
	jumps      []place
	menu       *menu
	search     Search
	treeSlide  slide
	replaced   []replaced // what the last project-wide replacement did
	replacing  bool
	target     string          // the file that a sidebar command is about
	targets    []string        // what to delete
	marks      map[string]bool // selected in the sidebar, if more than the current row
	markFrom   string          // where a range starts
	trashErr   error
	langStamp  string
	picked     func(int)
	curX, curY int // where the text cursor is on screen; curY is -1 if it isn't

	files  []string // quick open, or the list to pick from
	hits   []string
	hitSel int

	clip string
	msg  string

	grab       grabKind
	grabPane   *Pane // text, term, tab: the pane; divider: the split
	grabPath   string
	bar        bar
	barDiv     *Pane // the divider that the bar lies on
	barOff     int   // where the thumb is held
	dragging   bool  // tab, file: moved far enough to be a drag
	mx, my     int
	pressX     int
	pressY     int
	lastClick  time.Time
	double     bool // the last press was a double click
	button     tcell.ButtonMask
	pasting    bool
	pasteAt    time.Time
	paste      strings.Builder
	brackets   [2]Pos // matching pair at the cursor
	bracketKey bracketKey
}

type bracketKey struct {
	doc     *Doc
	version int
	pos     Pos
	ready   bool
	found   bool
}

func newApp(scr tcell.Screen, theme *Theme, root string) *App {
	a := &App{
		c:    &Canvas{scr: scr, theme: theme, lines: map[[2]int]byte{}},
		root: root, post: make(chan func(), 64), wake: make(chan struct{}, 1),
		lspCrashes: map[string]int{}, panes: &Pane{}, sidebar: true, sidebarW: 31, stale: true,
	}
	a.focus, a.lastEdit = a.panes, a.panes
	a.relayout()
	a.tree = newTree(root)
	a.langStamp = langStamp()
	return a
}

func (a *App) say(format string, args ...any) { a.msg = fmt.Sprintf(format, args...) }

func (a *App) rel(p string) string { return strings.TrimPrefix(p, strings.TrimSuffix(a.root, "/")+"/") }

func (a *App) eachView(f func(p *Pane, i int, v *View) bool) {
	for _, p := range a.panes.allLeaves() {
		for i, v := range p.tabs {
			if !f(p, i, v) {
				return
			}
		}
	}
}

// cur is the focused editor view, or nil.
func (a *App) cur() *View {
	if v := a.focus.view(); v != nil && v.Doc != nil {
		return v
	}
	return nil
}

func (a *App) curTerm() *Terminal {
	if v := a.focus.view(); v != nil {
		return v.Term
	}
	return nil
}

// --- Panes and tabs ---------------------------------------------------------

func (a *App) setMode(m Mode) {
	if a.mode == modeMenu && m != modeMenu {
		a.c.scr.EnableMouse(plainMouse)
	}
	a.mode, a.input = m, ""
}

func (a *App) dropGrab() { a.grab, a.grabPane, a.dragging, a.grabPath = grabNone, nil, false, "" }

// activate focuses a pane and shows its tab i.
func (a *App) activate(p *Pane, i int) {
	a.focus, a.treeFocus = p, false
	if i >= len(p.tabs) {
		i = 0
	}
	p.active = i
	v := p.view()
	if v == nil || v.Doc != nil {
		a.lastEdit = p
	}
	if v == nil || v.Doc == nil || v.Doc.Path == "" {
		return
	}
	if k := a.tree.Reveal(v.Doc.Path); k >= 0 {
		a.treeSel = k
		a.treeShowSel()
	}
}

func (a *App) focusPane(p *Pane) { a.activate(p, p.active) }

func (a *App) removePane(p *Pane) {
	if p == a.panes || !p.hidden && len(a.panes.leaves()) == 1 {
		return // something has to stay on screen
	}
	a.dropGrab()
	if a.lastEdit == p {
		a.lastEdit = nil
	}
	heir := p.remove(&a.panes)
	a.relayout()
	if a.focus == p {
		a.focusPane(heir)
	}
}

func (a *App) closeTab(p *Pane, i int) {
	a.dropGrab()
	v := p.take(i)
	if v.Doc != nil {
		v.Doc.views = slices.DeleteFunc(v.Doc.views, func(x *View) bool { return x == v })
	} else {
		v.Term.Close()
	}
	if len(p.tabs) == 0 {
		a.removePane(p)
	}
	if len(a.focus.tabs) == 0 {
		a.treeFocus = a.edge() > 0
	} else if a.focus == p {
		a.focusPane(p)
	}
}

func (a *App) addView(p *Pane, i int, v *View) {
	p.insert(i, v)
	a.activate(p, p.active)
}

func (a *App) canSplit(p *Pane, s Side) bool {
	ok := p.x1-p.x0 >= 2*minPaneW
	if s >= sideTop {
		ok = p.y1-p.y0 >= 2*minPaneH
	}
	if !ok {
		a.say("Not enough room to split")
	}
	return ok
}

// editPane is where files open: the focused pane, unless it shows a terminal.
func (a *App) editPane() *Pane {
	if a.curTerm() == nil {
		return a.focus
	}
	if a.lastEdit != nil {
		return a.lastEdit
	}
	for _, p := range a.panes.leaves() {
		if v := p.view(); v == nil || v.Doc != nil {
			return p
		}
	}
	if a.canSplit(a.focus, sideTop) {
		return a.focus.split(&a.panes, sideTop, 0.6)
	}
	return a.focus
}

func (a *App) addTerm(p *Pane) {
	t, err := startTerminal(a.root, p.cols(), p.rows(), func() {
		select {
		case a.wake <- struct{}{}:
		default:
		}
	}, func(t *Terminal) { a.post <- func() { a.termExited(t) } })
	if err != nil {
		a.say("Can't start a terminal: %v", err)
		return
	}
	a.addView(p, len(p.tabs), newView(nil, t))
}

func (a *App) termExited(t *Terminal) {
	a.eachView(func(p *Pane, i int, v *View) bool {
		if v.Term != t {
			return true
		}
		if a.mode == modeKill && a.curTerm() == t {
			a.setMode(modeNone) // it ended by itself
		}
		a.closeTab(p, i)
		return false
	})
}

func (a *App) termPane() (found *Pane) {
	for _, p := range a.panes.leaves() {
		if v := p.view(); v != nil && v.Term != nil {
			return p
		}
	}
	a.eachView(func(p *Pane, i int, v *View) bool {
		if v.Term != nil && !p.hidden {
			p.active, found = i, p
		}
		return found == nil
	})
	return found
}

// showTerms brings hidden terminal panes back where they were.
func (a *App) showTerms() (first *Pane) {
	for _, p := range a.panes.allLeaves() {
		if p.hidden {
			p.hidden = false
			if first == nil {
				first = p
			}
		}
	}
	a.relayout()
	return first
}

// hideTerms puts away the panes that hold only terminals; their programs keep
// running. It reports whether there were any.
func (a *App) hideTerms() bool {
	var put []*Pane
	leaves := a.panes.leaves()
	for _, p := range leaves {
		if len(p.tabs) > 0 && !slices.ContainsFunc(p.tabs, func(v *View) bool { return v.Term == nil }) {
			put = append(put, p)
		}
	}
	if len(put) == 0 {
		return false
	}
	a.dropGrab()
	if len(put) == len(leaves) { // leave an empty pane to look at
		old := a.panes
		fresh := &Pane{}
		a.panes = &Pane{stacked: true, ratio: 0.65, kid: [2]*Pane{fresh, old}}
		fresh.parent, old.parent = a.panes, a.panes
	}
	for _, p := range put {
		p.hidden = true
	}
	a.relayout()
	if a.lastEdit != nil && a.lastEdit.hidden {
		a.lastEdit = nil
	}
	if a.focus.hidden {
		if a.lastEdit != nil {
			a.focusPane(a.lastEdit)
		} else {
			a.focusPane(a.panes.leaves()[0])
		}
	}
	return true
}

func (a *App) newTerm() {
	p := a.showTerms()
	if p == nil {
		p = a.focus
		if a.curTerm() == nil {
			p = a.termPane()
		}
	}
	if p != nil {
		a.addTerm(p)
		return
	}
	if !a.canSplit(a.focus, sideBottom) {
		a.addTerm(a.focus)
		return
	}
	q := a.focus.split(&a.panes, sideBottom, 0.35)
	a.addTerm(q)
	if len(q.tabs) == 0 {
		a.removePane(q)
	}
}

func (a *App) toggleTerm() {
	if p := a.showTerms(); p != nil {
		a.focusPane(p)
	} else if a.hideTerms() {
		return
	} else if a.curTerm() != nil { // terminals that share a pane with files can't hide
		a.focusPane(a.editPane())
	} else if p := a.termPane(); p != nil {
		a.focusPane(p)
	} else {
		a.newTerm()
	}
}

// splitFocus opens a second view of the current tab, or a new shell, beside it.
func (a *App) splitFocus(s Side) {
	v := a.focus.view()
	if v == nil || !a.canSplit(a.focus, s) {
		return
	}
	q := a.focus.split(&a.panes, s, 0.5)
	if v.Term != nil {
		a.addTerm(q)
		if len(q.tabs) == 0 {
			a.removePane(q)
		}
		return
	}
	nv := newView(v.Doc, nil)
	nv.Pos, nv.Anchor, nv.Top, nv.Left = v.Pos, v.Anchor, v.Top, v.Left
	a.addView(q, 0, nv)
}

func (a *App) focusSide(s Side) {
	p := a.focus
	if a.treeFocus {
		if s == sideRight {
			a.treeFocus = false
		}
		return
	}
	x, y := (p.x0+p.x1)/2, (p.y0+p.y1)/2
	switch s {
	case sideLeft:
		x = p.x0 - 1
	case sideRight:
		x = p.x1 + 1
	case sideTop:
		y = p.y0 - 1
	case sideBottom:
		y = p.y1 + 1
	}
	if q := a.panes.at(x, y); q != nil && x >= a.edge() {
		a.focusPane(q)
	} else if s == sideLeft && a.edge() > 0 {
		a.treeFocus = true
	}
}

func (a *App) cycleTab(step int) {
	if n := len(a.focus.tabs); n > 0 {
		a.activate(a.focus, (a.focus.active+step+n)%n)
	}
}

func (a *App) nextPane() {
	l := a.panes.leaves()
	a.focusPane(l[(slices.Index(l, a.focus)+1)%len(l)])
}

// --- Files ------------------------------------------------------------------

// findView looks for an open file, preferring the focused pane.
func (a *App) findView(path string) (fp *Pane, fi int, fv *View) {
	a.eachView(func(p *Pane, i int, v *View) bool {
		if v.Doc != nil && v.Doc.Path == path && (fv == nil || p == a.focus) {
			fp, fi, fv = p, i, v
		}
		return true
	})
	return
}

// absPath resolves a possibly nonexistent file to a canonical path.
func absPath(base, p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, rest)
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(dir, filepath.Base(p))
	}
	return filepath.Clean(p)
}

// viewPath makes a view for a new tab, sharing the document if it is open.
func (a *App) viewPath(path string) *View {
	if path != "" {
		if _, _, v := a.findView(path); v != nil {
			return newView(v.Doc, nil)
		}
	}
	d, err := openDoc(path)
	if err != nil {
		a.say("Can't open %s: %v", a.rel(path), err)
		return nil
	}
	return newView(d, nil)
}

func (a *App) openPath(path string) bool { // "" = untitled
	if path != "" {
		if p, i, v := a.findView(path); v != nil {
			a.activate(p, i)
			return true
		}
	}
	v := a.viewPath(path)
	if v == nil {
		return false
	}
	p := a.editPane()
	a.addView(p, len(p.tabs), v)
	return true
}

func (a *App) requestClose() {
	v := a.focus.view()
	switch {
	case v == nil:
		a.removePane(a.focus)
	case v.Term != nil && v.Term.Busy():
		a.setMode(modeKill)
	case v.Doc != nil && v.Doc.Buf.Dirty() && len(v.Doc.views) == 1:
		a.setMode(modeClose)
	default:
		a.closeTab(a.focus, a.focus.active)
	}
}

func (a *App) requestQuit() {
	if a.replacing {
		a.say("Still replacing; try again in a moment")
		return
	}
	dirty, busy := false, false
	a.eachView(func(_ *Pane, _ int, v *View) bool {
		dirty = dirty || v.Doc != nil && v.Doc.Buf.Dirty()
		busy = busy || v.Term != nil && v.Term.Busy()
		return true
	})
	switch {
	case dirty:
		a.setMode(modeQuit)
	case busy:
		a.setMode(modeQuitBusy)
	default:
		a.quit = true
	}
}

func (a *App) refreshTree() {
	sel := a.tree.Nodes[a.treeSel].Path
	a.tree.Refresh()
	if i := a.tree.Index(sel); i >= 0 {
		a.treeSel = i
	}
	a.treeSel = min(a.treeSel, len(a.tree.Nodes)-1)
}

// save writes the active document, prompting when it needs a name or would
// clobber something. It returns false if the save did not (yet) happen.
func (a *App) save(force bool) bool {
	v := a.cur()
	if v == nil {
		return false
	}
	d := v.Doc
	if d.Path == "" && a.pendingPath == "" {
		a.setMode(modeSaveAs)
		return false
	}
	clobbers := d.changedOnDisk()
	if a.pendingPath != "" {
		_, err := os.Lstat(a.pendingPath)
		clobbers = err == nil
	}
	if clobbers && !force {
		a.setMode(modeOverwrite)
		return false
	}
	old, named := d.Path, a.pendingPath != ""
	if a.pendingPath != "" {
		d.setPath(a.pendingPath)
		a.pendingPath = ""
	}
	isNew := d.mtime.IsZero()
	if err := d.Save(); err != nil {
		a.say("Save failed: %v", err)
		if old != d.Path {
			d.setPath(old)
		}
		a.closeAfterSave = false
		return false
	}
	a.didSave(d)
	if isNew {
		a.refreshTree()
		a.focusPane(a.focus)
	}
	a.say("Saved %s", tilde(a.rel(d.Path)))
	a.watchLanguages() // it may have been part of one
	if a.closeAfterSave {
		a.closeAfterSave = false
		a.closeTab(a.focus, a.focus.active)
	} else if named && settings.FormatOnSave {
		a.saveKey() // now that the name tells the language
	}
	return true
}

func (a *App) saveAs(name string) {
	if name == "" {
		a.closeAfterSave = false
		return
	}
	p := absPath(a.root, name)
	if _, _, v := a.findView(p); v != nil && v.Doc != a.cur().Doc {
		a.say("%s is open in another tab", a.rel(p))
		a.closeAfterSave = false
		return
	}
	a.pendingPath = p
	a.save(false)
}

// saveKey is Ctrl+S: it formats first when the user's settings ask for that.
func (a *App) saveKey() { a.saveFormatted(false, func(bool) {}) }

// saveFormatted saves the active document, formatting it first when the
// settings ask for that. after learns whether it was saved.
func (a *App) saveFormatted(closing bool, after func(bool)) {
	v := a.cur()
	if v == nil {
		return
	}
	d := v.Doc
	finish := func(ferr error) {
		switch {
		case len(d.views) == 0: // closed meanwhile
		case a.mode == modeNone && a.cur() == v:
			a.closeAfterSave = closing
			ok := a.save(false)
			if ok && ferr != nil {
				a.say("Saved without formatting: %v", ferr)
			}
			after(ok)
		case d.changedOnDisk():
			a.say("%s was not saved: it changed on disk", d.Name())
		default: // the user went on to something else
			if err := d.Save(); err != nil {
				a.say("Save failed: %v", err)
				return
			}
			a.didSave(d)
			a.say("Saved %s", a.rel(d.Path))
		}
	}
	if settings.FormatOnSave && d.Path != "" {
		if argv, err := formatterFor(d.Lang, d.Path); err == nil {
			a.format(d, argv, finish)
			return
		}
		if a.lspFormat(v, func(_ string, err error) { finish(err) }) {
			return
		}
	}
	finish(nil)
}

// saveAll saves what is unsaved, one file after the other, and then quits.
func (a *App) saveAll() {
	found := false
	a.eachView(func(p *Pane, i int, v *View) bool {
		if v.Doc != nil && v.Doc.Buf.Dirty() {
			found = true
			a.activate(p, i)
		}
		return !found
	})
	if !found {
		a.requestQuit()
		return
	}
	a.saveFormatted(false, func(ok bool) {
		if ok { // otherwise it needs attention; the user can quit again
			a.saveAll()
		}
	})
}

func (a *App) formatKey() {
	v := a.cur()
	if v == nil {
		return
	}
	d := v.Doc
	file := d.Path
	if file == "" {
		file = filepath.Join(a.root, "untitled")
	}
	argv, err := formatterFor(d.Lang, file)
	if err != nil {
		if !a.lspFormat(v, func(name string, err error) {
			if err != nil {
				a.say("Can't format: %v", err)
			} else {
				a.say("Formatted with %s", name)
			}
		}) {
			a.say("Can't format: %v", err)
		}
		return
	}
	a.say("Formatting with %s...", filepath.Base(argv[0]))
	a.format(d, argv, func(err error) {
		if err != nil {
			a.say("Can't format: %v", err)
		} else {
			a.say("Formatted with %s", filepath.Base(argv[0]))
		}
	})
}

// format runs a formatter in the background and applies its result as one
// undo step, unless the text changed in the meantime.
func (a *App) format(d *Doc, argv []string, done func(error)) {
	version, text, dir := d.Buf.Version, d.Buf.String(), a.root
	if d.Path != "" {
		dir = filepath.Dir(d.Path)
	}
	go func() {
		out, err := runFormatter(argv, dir, text)
		a.post <- func() {
			if err == nil && d.Buf.Version != version {
				err = errors.New("the text changed meanwhile")
			}
			if err == nil {
				d.applyFormatted(strings.ReplaceAll(out, "\r\n", "\n"))
			}
			done(err)
		}
	}()
}

// applyFormatted swaps the text and keeps each cursor on the same character,
// counted without whitespace.
func (d *Doc) applyFormatted(text string) {
	count := func(p Pos) (n int) {
		for l, s := range d.Buf.Lines[:p.Line+1] {
			if l == p.Line {
				s = s[:p.Col]
			}
			for _, r := range s {
				if !unicode.IsSpace(r) {
					n++
				}
			}
		}
		return n
	}
	type at struct{ pos, line int }
	saved := make([]at, len(d.views))
	for i, v := range d.views {
		saved[i] = at{count(v.Pos), v.Pos.Line}
	}
	var cursor Pos
	if len(d.views) > 0 {
		cursor = d.views[0].Pos
	}
	tops := make([]int, len(d.views))
	for i, v := range d.views {
		tops[i] = v.Top
	}
	if text == d.Buf.String() {
		return
	}
	d.Buf.Update(text, cursor)
	d.detectIndent()
	for i, v := range d.views {
		n, p := saved[i].pos, Pos{}
	scan:
		for l, s := range d.Buf.Lines {
			for c, r := range s {
				if unicode.IsSpace(r) {
					continue
				}
				if n == 0 {
					break scan
				}
				n--
				p = Pos{l, c + len(string(r))}
			}
		}
		if p.Line < len(d.Buf.Lines) {
			p.Col = min(p.Col, len(d.Buf.Lines[p.Line]))
		}
		v.Goto(p, false)
		v.Top = max(0, min(tops[i]+p.Line-saved[i].line, len(d.Buf.Lines)-1))
	}
}

// checkDisk picks up changes made by other programs (git, agents, builds).
func (a *App) checkDisk() {
	if a.mode != modeNone || a.grab != grabNone {
		return
	}
	for _, p := range a.panes.leaves() {
		v := p.view()
		if v == nil || v.Doc == nil || !v.Doc.changedOnDisk() {
			continue
		}
		if v.Doc.Buf.Dirty() {
			if a.msg == "" {
				a.say("%s changed on disk; you have unsaved edits", v.Doc.Name())
			}
		} else if v.Doc.Reload(v.Pos) == nil {
			a.say("Reloaded %s from disk", v.Doc.Name())
		}
	}
	a.watchLanguages()
	if a.tree.Changed() {
		a.refreshTree()
	}
}

// --- Clipboard and search -----------------------------------------------------

func (a *App) setClip(s string) {
	a.clip = s
	a.c.scr.SetClipboard([]byte(s)) // OSC 52: reaches the desktop, even over ssh
}

func (a *App) copy(v *View, cut bool) {
	from, to := v.Sel()
	if from == to { // no selection: the whole line
		from = Pos{v.Pos.Line, 0}
		to = Pos{v.Pos.Line + 1, 0}
		if to.Line == len(v.Doc.Buf.Lines) {
			to = v.Doc.Buf.End()
		}
		if from == to {
			return
		}
	}
	a.setClip(v.Doc.Buf.Text(from, to))
	if cut {
		v.Goto(from, false)
		v.Goto(to, true)
		v.Insert("")
	}
}

func (a *App) findFrom(from Pos, back bool) {
	v := a.cur()
	if a.mode == modeFind && a.input != "" {
		a.lastFind = a.input
	}
	if v != nil && a.lastFind != "" && !v.Find(newQuery(a.lastFind), from, back) {
		v.Goto(v.Anchor, false)
	}
}

func (a *App) findNext(back bool) {
	if v := a.cur(); v != nil {
		from, to := v.Sel()
		if back {
			to = from
		}
		a.findFrom(to, back)
	}
}

// fuzzy scores a case-insensitive subsequence match, 0 for none. It rewards
// runs, word starts and the file name, matching from the end.
func fuzzy(path, q string) int {
	if q == "" {
		return 1
	}
	base := strings.LastIndexByte(path, '/') + 1
	score, run, n := 0, 0, len(q)
	for i := len(path) - 1; i >= 0 && n > 0; i-- {
		if path[i]|0x20 != q[n-1]|0x20 {
			run = 0
			continue
		}
		n--
		score += 1 + run*4
		if i >= base {
			score += 3
		}
		if i == base {
			score += 10
		} else if i > 0 && strings.IndexByte("/_-. ", path[i-1]) >= 0 {
			score += 5
		}
		run++
	}
	if n > 0 {
		return 0
	}
	return score
}

func (a *App) filterFiles() {
	a.hits, a.hitSel = nil, 0
	scores := map[string]int{}
	for _, f := range a.files {
		if s := fuzzy(f, a.input); s > 0 {
			scores[f] = s
			a.hits = append(a.hits, f)
		}
	}
	if a.input != "" {
		slices.SortFunc(a.hits, func(x, y string) int {
			return cmp.Or(scores[y]-scores[x], len(x)-len(y), strings.Compare(x, y))
		})
	}
}

// pick lets the user choose from a list.
func (a *App) pick(labels []string, f func(int)) {
	a.setMode(modePick)
	a.files, a.picked = labels, f
	a.filterFiles()
}

func (a *App) quickOpen() {
	a.files = listFiles(a.root)
	a.setMode(modeOpen)
	a.filterFiles()
}

func (a *App) treeActivate() {
	n := a.tree.Nodes[a.treeSel]
	if n.IsDir {
		a.tree.Toggle(a.treeSel)
		return
	}
	p, err := filepath.EvalSymlinks(n.Path)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		a.say("Can't open %s: %v", n.Name, err)
		return
	}
	a.openPath(p)
}
