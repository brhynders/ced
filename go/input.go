package main

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
)

var keyNames = map[tcell.Key]string{
	tcell.KeyUp: "up", tcell.KeyDown: "down", tcell.KeyLeft: "left", tcell.KeyRight: "right",
	tcell.KeyHome: "home", tcell.KeyEnd: "end", tcell.KeyPgUp: "pgup", tcell.KeyPgDn: "pgdn",
	tcell.KeyEnter: "enter", tcell.KeyEscape: "esc", tcell.KeyTab: "tab", tcell.KeyBacktab: "shift+tab",
	tcell.KeyBackspace: "backspace", tcell.KeyBackspace2: "backspace", tcell.KeyDelete: "delete", tcell.KeyInsert: "insert",
	tcell.KeyF1: "f1", tcell.KeyF2: "f2", tcell.KeyF3: "f3", tcell.KeyF4: "f4", tcell.KeyF8: "f8", tcell.KeyF9: "f9", tcell.KeyF12: "f12",
}

// keyName spells an event like "ctrl+shift+left", and returns the text it
// types, if any.
func keyName(ev *tcell.EventKey) (name, text string) {
	k, mod := ev.Key(), ev.Modifiers()
	switch {
	case k >= tcell.KeyCtrlA && k <= tcell.KeyCtrlZ:
		name = string(rune('a' + k - tcell.KeyCtrlA))
		mod |= tcell.ModCtrl
	case k == tcell.KeyRune:
		if mod&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			return "", ev.Str()
		}
		name = strings.ToLower(ev.Str())
		if mod&tcell.ModAlt != 0 && name != ev.Str() {
			mod |= tcell.ModShift
		}
	default:
		name = keyNames[k]
	}
	if name == "" {
		return "", ""
	}
	if mod&tcell.ModShift != 0 && k != tcell.KeyBacktab {
		name = "shift+" + name
	}
	if mod&tcell.ModAlt != 0 {
		name = "alt+" + name
	}
	if mod&tcell.ModCtrl != 0 {
		name = "ctrl+" + name
	}
	return name, ""
}

// Keys ced keeps even while a terminal has focus.
var paneKeys = map[string]func(*App){
	"ctrl+q":    (*App).requestQuit,
	"ctrl+t":    (*App).toggleTerm,
	"f2":        (*App).newTerm,
	"alt+left":  func(a *App) { a.focusSide(sideLeft) },
	"alt+right": func(a *App) { a.focusSide(sideRight) },
	"alt+up":    func(a *App) { a.focusSide(sideTop) },
	"alt+down":  func(a *App) { a.focusSide(sideBottom) },
	"ctrl+pgup": func(a *App) { a.cycleTab(-1) },
	"ctrl+pgdn": func(a *App) { a.cycleTab(1) },
}

// Keys for the editor and the sidebar alike.
var globalKeys = map[string]func(*App){
	"ctrl+s":  (*App).saveKey,
	"ctrl+w":  (*App).requestClose,
	"ctrl+n":  func(a *App) { a.openPath("") },
	"ctrl+p":  (*App).quickOpen,
	"ctrl+o":  (*App).nextPane,
	"ctrl+\\": func(a *App) { a.splitFocus(sideRight) },
	"ctrl+]":  func(a *App) { a.splitFocus(sideBottom) },
	"f1":      func(a *App) { a.setMode(modeHelp) },
	"ctrl+b": func(a *App) {
		a.sidebar = !a.sidebar
		a.treeFocus = a.treeFocus && a.sidebar
	},
	"ctrl+e": func(a *App) {
		a.treeFocus = !a.treeFocus
		a.sidebar = a.sidebar || a.treeFocus
		a.treeFocus = a.treeFocus && a.edge() > 0
	},
	"ctrl+f": (*App).openFind,
	"ctrl+g": func(a *App) {
		if a.cur() != nil {
			a.setMode(modeGoto)
			a.treeFocus = false
		}
	},
	"alt+f":        (*App).formatKey,
	"alt+shift+f":  (*App).formatKey,
	"ctrl+ ":       func(a *App) { a.askComplete() },
	"ctrl+k":       (*App).hover,
	"f12":          (*App).definition,
	"shift+f12":    (*App).references,
	"alt+,":        (*App).jumpBack,
	"f8":           func(a *App) { a.nextProblem(1) },
	"shift+f8":     func(a *App) { a.nextProblem(-1) },
	"alt+a":        (*App).codeActions,
	"alt+r":        (*App).startRename,
	"alt+l":        (*App).pickLanguage,
	"alt+s":        (*App).openSearch,
	"ctrl+shift+f": (*App).openSearch,
	"f4":           func(a *App) { a.nextHit(1) },
	"shift+f4":     func(a *App) { a.nextHit(-1) },
}

var editorKeys = map[string]func(*App, *View){
	"enter":          func(_ *App, v *View) { v.Enter() },
	"backspace":      func(a *App, v *View) { v.Backspace(); a.afterDelete() },
	"ctrl+backspace": deleteWordLeft,
	"ctrl+h":         deleteWordLeft, // what many terminals send for Ctrl+Backspace
	"delete":         func(_ *App, v *View) { v.deleteTo(v.next(v.Pos)) },
	"ctrl+delete":    func(_ *App, v *View) { v.deleteTo(v.wordRight(v.Pos)) },
	"tab": func(_ *App, v *View) {
		if !v.nextStop(1) {
			v.Indent()
		}
	},
	"shift+tab": func(_ *App, v *View) {
		if !v.nextStop(-1) {
			v.Dedent()
		}
	},
	"f3":           func(a *App, _ *View) { a.findNext(false) },
	"shift+f3":     func(a *App, _ *View) { a.findNext(true) },
	"ctrl+/":       func(_ *App, v *View) { v.ToggleComment() },
	"ctrl+_":       func(_ *App, v *View) { v.ToggleComment() }, // Ctrl+/ in older terminals
	"ctrl+z":       func(_ *App, v *View) { v.Undo(false) },
	"ctrl+y":       func(_ *App, v *View) { v.Undo(true) },
	"ctrl+shift+z": func(_ *App, v *View) { v.Undo(true) },
	"ctrl+c":       func(a *App, v *View) { a.copy(v, false) },
	"ctrl+x":       func(a *App, v *View) { a.copy(v, true) },
	"ctrl+v": func(a *App, v *View) {
		if a.clip != "" {
			a.pasteText(v, a.clip)
		}
	},
	"ctrl+a": func(_ *App, v *View) { v.Anchor, v.Pos = Pos{}, v.Doc.Buf.End() },
	"esc":    func(_ *App, v *View) { v.Anchor, v.stops = v.Pos, nil },
	"f9":     func(_ *App, v *View) { v.ToggleFold(v.Pos.Line) },
	"shift+f9": func(_ *App, v *View) {
		f := v.Doc.Fold
		f.Resolve()
		if f.HasCollapsedFolds() {
			f.ExpandAll()
		} else {
			f.CollapseAll()
		}
		v.Follow = true
	},
}

func deleteWordLeft(_ *App, v *View) { v.deleteTo(v.wordLeft(v.Pos)) }

var motions = map[string]string{
	"left": "left", "right": "right", "up": "up", "down": "down", "home": "home", "end": "end", "pgup": "pgup", "pgdn": "pgdn",
	"ctrl+left": "wordleft", "ctrl+right": "wordright", "ctrl+home": "top", "ctrl+end": "bottom",
	"ctrl+up": "up", "ctrl+down": "down",
}

// ToggleFold folds or unfolds the block that starts at or contains a line.
func (v *View) ToggleFold(line int) {
	f := v.Doc.Fold
	f.Resolve()
	if r := f.FoldAt(line); r != nil {
		f.Toggle(line)
	} else if r := f.Enclosing(line); r != nil {
		f.Toggle(r.StartLine)
	}
	v.Follow = true
}

// handle processes one screen event.
func (a *App) handle(ev tcell.Event) {
	a.stale = true
	switch ev := ev.(type) {
	case *tcell.EventResize:
		a.eachView(func(_ *Pane, _ int, v *View) bool { v.Follow = true; return true })
		a.relayout()
	case *tcell.EventPaste:
		if ev.Start() {
			a.pasting, a.pasteAt = true, time.Now()
			a.paste.Reset()
		} else {
			a.finishPaste()
		}
	case *tcell.EventKey:
		if !ev.Pressed() {
			return
		}
		if a.pasting {
			a.pasteAt = time.Now()
			a.pasteKey(ev)
			return
		}
		for range min(ev.Repeat(), 50) {
			a.key(ev)
		}
	case *tcell.EventMouse:
		a.mouse(ev)
	}
}

func (a *App) pasteKey(ev *tcell.EventKey) {
	switch k := ev.Key(); {
	case k == tcell.KeyRune && ev.Modifiers()&tcell.ModCtrl == 0:
		a.paste.WriteString(ev.Str())
	case k == tcell.KeyEnter:
		a.paste.WriteByte('\r')
	case k == tcell.KeyCtrlJ, k == tcell.KeyRune && ev.Str() == "j":
		a.paste.WriteByte('\n')
	case k == tcell.KeyTab:
		a.paste.WriteByte('\t')
	}
}

func (a *App) finishPaste() {
	if !a.pasting {
		return
	}
	a.pasting = false
	s := strings.ReplaceAll(strings.ReplaceAll(a.paste.String(), "\r\n", "\n"), "\r", "\n")
	switch {
	case s == "":
	case a.mode.isText():
		if a.mode == modeSearch && a.search.marked {
			a.input, a.search.marked = "", false
		}
		a.inputAdd(s)
	case a.mode != modeNone || a.treeFocus:
	case a.curTerm() != nil:
		a.curTerm().Paste(s)
	case a.cur() != nil:
		a.pasteText(a.cur(), s)
	}
}

func (a *App) key(ev *tcell.EventKey) {
	name, text := keyName(ev)
	a.msg = ""
	had := a.pop != nil || a.sig != nil && a.visibleComp() == nil
	if a.pop = nil; name == "esc" && had {
		a.sig = nil
		return
	}
	if a.compKey(name) {
		return
	}
	if text == "" && name != "backspace" {
		a.comp = nil
	}
	if a.dragging { // any key cancels a drag
		a.dropGrab()
		return
	}
	if a.mode != modeNone {
		a.promptKey(name, text)
		return
	}
	if f := paneKeys[name]; f != nil {
		f(a)
		return
	}
	if t := a.curTerm(); t != nil && !a.treeFocus {
		switch name {
		case "shift+pgup":
			t.Scroll(1 - a.focus.rows())
		case "shift+pgdn":
			t.Scroll(a.focus.rows() - 1)
		default:
			t.Key(ev)
		}
		return
	}
	if f := globalKeys[name]; f != nil {
		f(a)
		return
	}
	if a.treeFocus {
		a.treeKey(name, text)
		return
	}
	v := a.cur()
	if v == nil {
		return
	}
	if text != "" {
		v.Doc.hl.prepare(v.Pos.Line+1, 5*time.Millisecond)
		v.Type(text)
		a.afterType(v, text)
		return
	}
	if f := editorKeys[name]; f != nil {
		f(a, v)
		return
	}
	bare := strings.Replace(name, "shift+", "", 1)
	if m := motions[bare]; m != "" {
		v.Move(m, bare != name, a.focus.rows()-2)
	}
}

func (a *App) askComplete() {
	if v, _ := a.clientWith("suggestions", func(c *capabilities) bool { return c.CompletionProvider != nil }); v != nil && !a.treeFocus {
		a.complete(v, "")
	}
}

func (a *App) openFind() {
	v := a.cur()
	if v == nil {
		return
	}
	a.setMode(modeFind)
	a.treeFocus = false
	from, to := v.Sel()
	a.findOrigin = from
	if from.Line == to.Line && to.Col > from.Col && to.Col-from.Col < 200 {
		a.inputAdd(v.Doc.Buf.Text(from, to))
	}
}

// --- Prompts ----------------------------------------------------------------

func (a *App) inputAdd(s string) {
	a.input += strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, s)
	a.inputChanged()
}

func (a *App) inputChanged() {
	switch a.mode {
	case modeOpen, modePick:
		a.filterFiles()
	case modeSearch:
		a.searchChanged()
	case modeFind:
		if a.input != "" {
			a.findFrom(a.findOrigin, false)
		} else {
			a.cur().Goto(a.findOrigin, false)
		}
	}
}

func (a *App) promptKey(name, text string) {
	if a.mode == modeSearch && a.search.asking {
		a.searchKey(name, text)
		return
	}
	if name == "esc" || name == "ctrl+c" || name == "ctrl+q" {
		a.pendingPath, a.closeAfterSave = "", false
		a.setMode(modeNone) // a found match stays selected
		return
	}
	answer := strings.ToLower(text)
	switch a.mode {
	case modeHelp:
		a.setMode(modeNone)
	case modeMenu:
		if !a.menuKey(name) {
			a.setMode(modeNone)
			a.treeKey(name, text) // the keys shown in the menu work in it too
		}
	case modeDelete:
		if answer == "y" {
			a.setMode(modeNone)
			a.deleteTargets(false)
		}
	case modeDeleteForever:
		if answer == "d" {
			a.setMode(modeNone)
			a.deleteTargets(true)
		}
	case modeClose:
		if answer == "s" {
			a.setMode(modeNone)
			a.saveFormatted(true, func(bool) {})
		} else if answer == "d" {
			a.setMode(modeNone)
			a.closeTab(a.focus, a.focus.active)
		}
	case modeQuit:
		if answer == "d" {
			a.quit = true
		} else if answer == "s" {
			a.setMode(modeNone)
			a.saveAll()
		}
	case modeKill:
		if answer == "k" {
			a.setMode(modeNone)
			a.closeTab(a.focus, a.focus.active)
		}
	case modeQuitBusy:
		a.quit = answer == "q"
	case modeOverwrite:
		if answer == "o" {
			a.setMode(modeNone)
			a.save(true)
		} else if answer == "r" && a.pendingPath == "" {
			a.setMode(modeNone)
			a.closeAfterSave = false
			if v := a.cur(); v.Doc.Reload(v.Pos) != nil {
				a.say("Reload failed")
			} else {
				a.say("Reloaded %s (undo to get your version back)", v.Name())
			}
		}
	case modeSearch:
		a.searchKey(name, text)
	default:
		a.textKey(name, text)
	}
}

func (a *App) textKey(name, text string) {
	if text != "" {
		a.inputAdd(text)
		return
	}
	switch name {
	case "backspace":
		_, n := utf8.DecodeLastRuneInString(a.input)
		a.input = a.input[:len(a.input)-n]
		a.inputChanged()
	case "ctrl+backspace", "ctrl+h", "ctrl+u", "ctrl+w":
		a.input = ""
		a.inputChanged()
	case "ctrl+v":
		a.inputAdd(a.clip)
	case "ctrl+f", "alt+s", "ctrl+shift+f":
		if a.mode == modeFind { // from this file to all of them
			a.openSearch()
		}
	case "up", "shift+f3", "shift+enter":
		if a.mode == modeFind {
			a.findNext(true)
		} else if a.mode == modeOpen || a.mode == modePick {
			a.hitSel = max(0, a.hitSel-1)
		}
	case "down", "f3":
		if a.mode == modeFind {
			a.findNext(false)
		} else if a.mode == modeOpen || a.mode == modePick {
			a.hitSel = max(0, min(a.hitSel+1, len(a.hits)-1))
		}
	case "enter":
		s := a.input
		switch a.mode {
		case modeFind:
			a.findNext(false)
		case modeOpen:
			if a.hitSel < len(a.hits) {
				path := absPath(a.root, a.hits[a.hitSel])
				a.setMode(modeNone)
				a.openPath(path)
			}
		case modePick:
			if a.hitSel < len(a.hits) {
				i := slices.Index(a.files, a.hits[a.hitSel])
				a.setMode(modeNone)
				a.picked(i)
			}
		case modeRename:
			a.setMode(modeNone)
			a.rename(s)
		case modeNewLanguage:
			a.setMode(modeNone)
			a.newLanguage(s)
		case modeNewFile, modeNewFolder:
			folder := a.mode == modeNewFolder
			a.setMode(modeNone)
			a.create(s, folder)
		case modeRenameFile:
			a.setMode(modeNone)
			a.renameFile(s)
		case modeGoto:
			a.setMode(modeNone)
			if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
				a.cur().gotoLine(n)
			}
		case modeSaveAs:
			a.setMode(modeNone)
			a.saveAs(s)
		}
	}
}

func (v *View) gotoLine(n int) {
	v.Goto(Pos{max(0, min(n, len(v.Doc.Buf.Lines))-1), 0}, false)
}

func (a *App) treeKey(name, text string) {
	t, n, page := a.tree, a.tree.Nodes[a.treeSel], a.treeRows()
	if bare, ok := strings.CutPrefix(name, "shift+"); ok {
		if step := map[string]int{"up": -1, "down": 1, "pgup": -page, "pgdn": page, "home": -len(t.Nodes), "end": len(t.Nodes)}[bare]; step != 0 {
			a.markTo(a.treeSel + step)
			a.treeShowSel()
			return
		}
	}
	switch name {
	case "up", "down", "pgup", "pgdn", "home", "end", "left", "right":
		a.clearMarks()
	case "esc":
		if len(a.marks) > 0 {
			a.clearMarks()
			return
		}
	}
	switch name {
	case "up":
		a.treeSel--
	case "down":
		a.treeSel++
	case "pgup":
		a.treeSel -= page
	case "pgdn":
		a.treeSel += page
	case "home":
		a.treeSel = 0
	case "end":
		a.treeSel = len(t.Nodes) - 1
	case "enter":
		a.treeActivate()
	case "right":
		if n.IsDir && !n.Open {
			t.Toggle(a.treeSel)
		}
	case "left":
		if n.IsDir && n.Open {
			t.Toggle(a.treeSel)
		} else {
			for a.treeSel > 0 && t.Nodes[a.treeSel].Depth >= n.Depth {
				a.treeSel--
			}
		}
	case "esc":
		a.treeFocus = false
	case "delete", "backspace":
		a.askDelete()
	}
	switch text {
	case " ":
		a.treeActivate()
	case "r":
		a.refreshTree()
		a.say("Refreshed")
	case "d":
		a.askDelete()
	case "n", "f", "e":
		a.target = n.Path
		if l := a.selection(); text == "e" && len(a.marks) == 1 && len(l) == 1 {
			a.target = l[0]
		}
		a.askName(map[string]Mode{"n": modeNewFile, "f": modeNewFolder, "e": modeRenameFile}[text])
	case "m":
		a.openMenu(min(4+2*n.Depth, a.edge()), 4+a.treeSel-a.treeTop)
	}
	a.treeSel = max(0, min(a.treeSel, len(a.tree.Nodes)-1))
	a.treeShowSel()
}

// --- Mouse ------------------------------------------------------------------

const buttons = tcell.ButtonPrimary | tcell.ButtonMiddle | tcell.ButtonSecondary

// mouse turns tcell's button states into press, drag, release and wheel.
func (a *App) mouse(ev *tcell.EventMouse) {
	x, y := ev.Position()
	btn := ev.Buttons()
	kind, held := mousePress, btn&buttons
	if a.mode == modeMenu && btn == 0 && a.button == 0 {
		if i := a.menu.at(x, y); i >= 0 {
			a.menu.sel = i
		}
		return
	}
	switch {
	case btn&(tcell.WheelUp|tcell.WheelDown|tcell.WheelLeft|tcell.WheelRight) != 0:
		kind = mouseWheel
	case held != 0 && a.button != 0:
		kind = mouseDrag
	case held == 0 && a.button != 0:
		kind, btn = mouseRelease, a.button
	case held == 0:
		return
	}
	if kind != mouseWheel {
		a.button = held
	}
	if a.mode == modeHelp && kind == mousePress {
		a.setMode(modeNone)
	} else if a.mode == modeMenu && kind == mousePress {
		if i := a.menu.at(x, y); i >= 0 {
			a.menuRun(i)
		} else {
			a.setMode(modeNone)
		}
	} else if a.mode == modeSearch && (kind == mousePress || kind == mouseWheel) {
		a.searchMouse(kind, btn, x, y)
	} else if a.mode == modeNone {
		switch kind {
		case mouseWheel:
			a.mouseWheel(btn, ev.Modifiers(), x, y)
		case mousePress:
			a.mousePress(btn, ev.Modifiers(), x, y)
		default:
			a.mouseMove(kind, btn, ev.Modifiers(), x, y)
		}
	} else if kind == mouseRelease {
		a.dropGrab()
	}
}

func (a *App) termMouse(p *Pane, kind mouseKind, btn tcell.ButtonMask, mod tcell.ModMask, x, y int) {
	s := p.view().Term.Mouse(kind, btn, mod, x-p.x0-1, y-p.y0-3)
	if strings.TrimSpace(s) != "" { // selecting copies, since Ctrl+C belongs to the shell
		a.setClip(s)
		a.say("Copied")
	}
}

func (a *App) mouseWheel(btn tcell.ButtonMask, mod tcell.ModMask, x, y int) {
	dx, dy := wheelAmount(btn)
	if x < a.edge() {
		a.treeSlide.add(dy)
		return
	}
	p := a.panes.at(x, y)
	if p == nil || p.view() == nil {
		return
	}
	v := p.view()
	if v.Term != nil {
		if dy != 0 {
			a.termMouse(p, mouseWheel, btn, mod, x, y)
		}
		return
	}
	if mod&(tcell.ModShift|tcell.ModAlt) != 0 && dx == 0 { // for mice with one wheel
		dx, dy = dy*2, 0
	}
	if dx != 0 {
		v.slideX.add(dx)
	} else {
		v.slideY.add(dy)
	}
	v.Follow = false
}

func (p *Pane) tabAt(x int) int {
	for i := p.first; i < len(p.tabs); i++ {
		if t := p.tabX(i); t >= 0 && x >= t && x <= p.tabEnd(i) {
			return i
		}
	}
	return -1
}

func (p *Pane) cell(v *View, x, y int) Pos {
	line := v.Doc.rowsFrom(v.Top, y-p.y0-3)
	return v.posAt(line, max(0, x-p.textX(v)+v.Left))
}

func (a *App) mousePress(btn tcell.ButtonMask, mod tcell.ModMask, x, y int) {
	e, left := a.edge(), btn&tcell.ButtonPrimary != 0
	double := left && time.Since(a.lastClick) < 400*time.Millisecond && x == a.pressX && y == a.pressY
	a.lastClick, a.double = time.Now(), double
	if double {
		a.lastClick = time.Time{}
	}
	a.pressX, a.pressY, a.mx, a.my = x, y, x, y
	a.dropGrab()
	a.msg = ""
	list := a.visibleComp()
	a.comp, a.pop, a.sig = nil, nil, nil
	if list != nil && left && x >= list.x && x < list.x+list.w && y >= list.y && y < list.y+list.h {
		a.accept(list, list.top+y-list.y)
		return
	}
	if y >= a.h()-1 {
		return
	}
	if left && e > 0 && x == e {
		a.grab = grabSidebar
		return
	}
	if left && a.barPress(x, y) {
		return
	}
	if div := a.panes.dividerAt(x, y); left && div != nil {
		a.grab, a.grabPane = grabDivider, div
		return
	}
	if x < e {
		i := a.treeTop + y - 3
		if btn&tcell.ButtonSecondary != 0 && y >= 3 {
			a.treeFocus, a.treeSel = true, 0 // below the files, the project folder is meant
			if i < len(a.tree.Nodes) {
				a.treeSel = i
			}
			if !a.marks[a.tree.Nodes[a.treeSel].Path] {
				a.clearMarks()
			}
			a.openMenu(x+1, y)
			return
		}
		if !left {
			return
		}
		if x < 1 || y < 3 || y >= 3+a.treeRows() || i >= len(a.tree.Nodes) {
			a.clearMarks()
			a.treeFocus = true // beside the files: the keys now act on the selected one
			a.treeShowSel()
			return
		}
		if mod&tcell.ModCtrl != 0 {
			a.toggleMark(i)
			a.treeFocus = true
			return
		} else if mod&(tcell.ModAlt|tcell.ModShift) != 0 { // many terminals keep Shift+click
			a.markTo(i)
			a.treeFocus = true
			return
		}
		if !a.marks[a.tree.Nodes[i].Path] { // else they may all be dragged
			a.clearMarks()
		}
		a.treeFocus, a.treeSel = true, i
		a.grab, a.grabPath = grabFile, a.tree.Nodes[i].Path // opens on release, unless dragged
		return
	}
	p := a.panes.at(x, y)
	if p == nil {
		return
	}
	if y <= p.y0+2 {
		if left && y == p.y0+1 && x == p.plusX() {
			a.addTerm(p)
			return
		}
		i := -1
		if y <= p.y0+1 {
			i = p.tabAt(x)
		}
		if i < 0 {
			a.focusPane(p)
			return
		}
		onX := left && y == p.y0+1 && x >= p.tabEnd(i)-3
		a.activate(p, i)
		if onX || btn&tcell.ButtonMiddle != 0 {
			a.requestClose()
		} else if left {
			a.grab, a.grabPane = grabTab, p
		}
		return
	}
	if x <= p.x0 || x >= p.x1 || y >= p.y1 {
		return
	}
	a.focusPane(p)
	v := p.view()
	switch {
	case v == nil:
	case v.Term != nil:
		a.grab, a.grabPane = grabTerm, p
		a.termMouse(p, mousePress, btn, mod, x, y)
	case left && x < p.textX(v):
		if line := v.Doc.rowsFrom(v.Top, y-p.y0-3); v.Doc.Fold.FoldAt(line) != nil {
			v.Doc.Fold.Toggle(line)
		}
	case left:
		v.Goto(p.cell(v, x, y), mod&tcell.ModShift != 0)
		v.Follow = false // a click never scrolls
		if mod&tcell.ModCtrl != 0 {
			a.definition()
			return
		}
		if double {
			v.SelectWord()
		} else {
			a.grab, a.grabPane = grabText, p
		}
	}
}

func abs(n int) int { return max(n, -n) }

func (a *App) mouseMove(kind mouseKind, btn tcell.ButtonMask, mod tcell.ModMask, x, y int) {
	a.mx, a.my = x, y
	release := kind == mouseRelease
	switch a.grab {
	case grabText:
		if v := a.grabPane.view(); !release && v != nil && v.Doc != nil {
			v.Goto(a.grabPane.cell(v, x, y), true)
		}
	case grabTerm:
		if v := a.grabPane.view(); v != nil && v.Term != nil {
			a.termMouse(a.grabPane, kind, btn, mod, x, y)
		}
	case grabDivider:
		a.grabPane.moveDivider(x, y)
		a.relayout()
	case grabBar:
		a.barMove(x, y)
	case grabSidebar:
		a.sidebarW = max(14, x)
		a.relayout()
	case grabTab, grabFile:
		if abs(x-a.pressX) > 1 || y != a.pressY {
			i := a.tree.Index(a.grabPath)
			a.dragging = a.grab == grabTab || i > 0 // not the project folder
			if a.grab == grabFile && x < a.edge() { // scroll at the ends
				if y <= 3 {
					a.treeSlide.add(-1)
				} else if y >= 2+a.treeRows() {
					a.treeSlide.add(1)
				}
			}
		}
		if !release {
			return
		}
		if a.dragging {
			a.finishDrop()
		} else if a.grab == grabFile && x == a.pressX && y == a.pressY && a.tree.Nodes[a.treeSel].Path == a.grabPath {
			a.clearMarks()
			a.treeActivate()
			// One click shows the file but stays here, so that Delete and the
			// other keys act on it. Two clicks or Enter go to the text.
			a.treeFocus = !a.double && a.edge() > 0
		}
	}
	if release {
		a.dropGrab()
	}
}
