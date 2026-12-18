package main

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const help = `Files
  Ctrl+O            open a file; Tab completes the name, name:line goes to a line
  Ctrl+S            save
  Ctrl+W            close
  Ctrl+P            list the open files, * marks unsaved changes: Enter goes
                    to one, Ctrl+S saves it, Ctrl+W closes it
  Ctrl+PgUp, PgDn   previous, next open file
  Ctrl+Q            quit

  Ctrl+T            back to the file you were in before

Finding
  Ctrl+F            find as you type; lowercase matches any case
  F3, Shift+F3      next, previous
  Ctrl+R            replace everywhere in the file
  Ctrl+G            go to a line
  Ctrl+L            line numbers on, off

Commands
  Ctrl+E            run a shell command and show what it prints: go build,
                    grep -rn word ., git diff. A lone % is this file's name.
                    Enter alone runs the last one again, Up recalls older ones.
  F4, Shift+F4      go to the next, previous file:line the command printed
  Enter             in the output: go to the place on that line
  Ctrl+\            pipe the selection, or else the file, through a command
                    and take what comes out: sort, fmt, gofmt

Editing
  Shift+arrows      select
  Ctrl+A            select everything
  Ctrl+C, X, V      copy, cut, paste; without a selection, the line
  Ctrl+Z, Ctrl+Y    undo, redo
  Tab, Shift+Tab    indent, unindent the selected lines
  Ctrl+Left, Right  by word; with Backspace or Delete, delete a word
  Ctrl+Home, End    start, end of the file

Press any key to go back.`

const (
	modeEdit = iota
	modeHelp
	modeList
)

// Ed is the editor: the open files and what is being asked at the bottom.
type Ed struct {
	w, h     int
	docs     []*Doc // never empty
	cur      int
	mode     int
	listAt   int
	prompt   *prompt
	msg      string // shown on the last row until the next key
	hint     string // shown in the status row while a prompt is open
	clip     string
	osc      string // escape codes waiting to be sent to the terminal
	lastFind string
	quit     bool

	numbers bool                // show line numbers
	last    *Doc                // the file shown before this one
	out     *Doc                // what the last command printed
	hit     int                 // line in out of the place last visited
	job     *job                // the command that is running
	results chan func()         // what to do when it has finished
	history map[string][]string // answers given before, by question
	redraw  bool
}

// prompt is a question on the last row. With yes set, it takes y or n.
type prompt struct {
	label, text string
	recall      int // how far back in the history
	yes         func(bool)
	done        func(string)
	change      func(string)
	cancel      func()
	complete    func(string) (text, hint string)
}

func newEd() *Ed {
	d, _ := loadDoc("")
	return &Ed{w: 80, h: 24, docs: []*Doc{d}, numbers: true, results: make(chan func(), 1), history: map[string][]string{}}
}

func (e *Ed) doc() *Doc                   { return e.docs[e.cur] }
func (e *Ed) say(format string, a ...any) { e.msg = fmt.Sprintf(format, a...) }

func (e *Ed) confirm(question string, yes func(bool)) {
	e.prompt = &prompt{label: question + " (y/n) ", yes: yes}
}

func (e *Ed) key(k Key) {
	if e.job != nil { // nothing else happens while a command runs
		if k.Name == "esc" || k.Name == "ctrl+c" {
			e.job.stop()
		}
		return
	}
	e.msg = ""
	e.tracked(func() {
		switch {
		case e.prompt != nil:
			e.promptKey(k)
		case e.mode == modeHelp:
			e.mode = modeEdit
		case e.mode == modeList:
			e.listKey(k)
		default:
			e.editKey(k)
		}
	})
}

// tracked runs f and remembers the file that was shown if f went elsewhere.
func (e *Ed) tracked(f func()) {
	before := e.doc()
	f()
	if e.doc() != before {
		e.last = before
	}
}

func (e *Ed) promptKey(k Key) {
	p := e.prompt
	e.hint = ""
	edit := func(text string) {
		if p.text = text; p.change != nil {
			p.change(text)
		}
	}
	switch {
	case k.Name == "esc" || k.Name == "ctrl+c" || k.Name == "ctrl+q":
		e.prompt = nil
		if p.cancel != nil {
			p.cancel()
		}
	case p.yes != nil:
		if s := strings.ToLower(k.Text); s == "y" || s == "n" {
			e.prompt = nil
			p.yes(s == "y")
		}
	case k.Name == "enter":
		e.prompt = nil
		if h := e.history[p.label]; p.text != "" && (len(h) == 0 || h[len(h)-1] != p.text) {
			e.history[p.label] = append(h, p.text)
		}
		p.done(p.text)
	case k.Name == "up" || k.Name == "down":
		h := e.history[p.label]
		p.recall = max(0, min(p.recall+map[string]int{"up": 1, "down": -1}[k.Name], len(h)))
		edit(append(h, "")[len(h)-p.recall])
	case k.Name == "ctrl+v":
		line, _, _ := strings.Cut(e.clip, "\n")
		edit(p.text + line)
	case k.Name == "backspace":
		_, n := utf8.DecodeLastRuneInString(p.text)
		edit(p.text[:len(p.text)-n])
	case k.Name == "ctrl+backspace" || k.Name == "ctrl+u":
		edit("")
	case k.Name == "tab" && p.complete != nil:
		text, hint := p.complete(p.text)
		edit(text)
		e.hint = hint
	case k.Name == "" || k.Name == "paste":
		line, _, _ := strings.Cut(k.Text, "\n")
		edit(p.text + line)
	}
}

var commands = map[string]func(*Ed){
	"ctrl+q":    (*Ed).quitAll,
	"ctrl+s":    func(e *Ed) { e.save(e.doc(), nil) },
	"ctrl+o":    (*Ed).openPrompt,
	"ctrl+w":    func(e *Ed) { e.closeDoc(e.doc(), nil) },
	"ctrl+p":    func(e *Ed) { e.mode, e.listAt = modeList, e.cur },
	"ctrl+pgup": func(e *Ed) { e.cur = (e.cur + len(e.docs) - 1) % len(e.docs) },
	"ctrl+pgdn": func(e *Ed) { e.cur = (e.cur + 1) % len(e.docs) },
	"ctrl+f":    (*Ed).findPrompt,
	"f3":        func(e *Ed) { e.findNext(false) },
	"shift+f3":  func(e *Ed) { e.findNext(true) },
	"ctrl+r":    (*Ed).replacePrompt,
	"ctrl+g":    (*Ed).gotoPrompt,
	"f1":        func(e *Ed) { e.mode = modeHelp },
	"ctrl+l":    func(e *Ed) { e.numbers = !e.numbers },
	"ctrl+t": func(e *Ed) {
		if i := slices.Index(e.docs, e.last); i >= 0 {
			e.cur = i
		}
	},
	"ctrl+e":   (*Ed).runPrompt,
	"ctrl+\\":  (*Ed).pipePrompt,
	"f4":       func(e *Ed) { e.nextPlace(1) },
	"shift+f4": func(e *Ed) { e.nextPlace(-1) },

	"enter": func(e *Ed) {
		if d := e.doc(); d != e.out || !e.visit(d.pos.Line) {
			d.enter()
		}
	},
	"backspace":      func(e *Ed) { e.doc().backspace() },
	"delete":         func(e *Ed) { d := e.doc(); d.erase(d.next(d.pos)) },
	"ctrl+backspace": func(e *Ed) { d := e.doc(); d.erase(d.wordLeft(d.pos)) },
	"ctrl+delete":    func(e *Ed) { d := e.doc(); d.erase(d.wordRight(d.pos)) },
	"tab":            func(e *Ed) { e.doc().tab() },
	"shift+tab":      func(e *Ed) { e.doc().shift(-1) },
	"ctrl+z":         func(e *Ed) { e.doc().undo(false) },
	"ctrl+y":         func(e *Ed) { e.doc().undo(true) },
	"ctrl+c":         func(e *Ed) { e.copy(false) },
	"ctrl+x":         func(e *Ed) { e.copy(true) },
	"ctrl+v":         func(e *Ed) { e.paste(e.clip) },
	"ctrl+a":         func(e *Ed) { d := e.doc(); d.to(Pos{}, false); d.to(d.buf.End(), true) },
	"esc":            func(e *Ed) { d := e.doc(); d.to(d.pos, false) },
}

func (e *Ed) editKey(k Key) {
	d := e.doc()
	switch {
	case k.Name == "paste":
		e.paste(k.Text)
	case k.Name == "":
		if k.Text != "" {
			d.insert(k.Text)
		}
	case commands[k.Name] != nil:
		commands[k.Name](e)
	default:
		e.move(strings.Replace(k.Name, "shift+", "", 1), strings.Contains(k.Name, "shift+"))
	}
}

// move handles the keys that move the cursor; Shift extends the selection.
func (e *Ed) move(name string, extend bool) {
	d := e.doc()
	from, to := d.sel()
	selected := from != to && !extend
	page := e.rows()
	switch name {
	case "left":
		if !selected {
			from = d.prev(d.pos)
		}
		d.to(from, extend)
	case "right":
		if !selected {
			to = d.next(d.pos)
		}
		d.to(to, extend)
	case "up":
		d.vertical(-1, extend)
	case "down":
		d.vertical(1, extend)
	case "pgup":
		d.top = max(0, d.top-page)
		d.vertical(-page, extend)
	case "pgdn":
		d.top = min(d.top+page, max(0, len(d.buf.Lines)-page))
		d.vertical(page, extend)
	case "home":
		d.to(d.home(), extend)
	case "end":
		d.to(Pos{d.pos.Line, len(d.line())}, extend)
	case "ctrl+left":
		d.to(d.wordLeft(d.pos), extend)
	case "ctrl+right":
		d.to(d.wordRight(d.pos), extend)
	case "ctrl+home":
		d.to(Pos{}, extend)
	case "ctrl+end":
		d.to(d.buf.End(), extend)
	}
}

// copy takes the selection, or the cursor's line if there is none.
func (e *Ed) copy(cut bool) {
	d := e.doc()
	from, to := d.sel()
	text := d.buf.Text(from, to)
	if from == to {
		l, lines := from.Line, d.buf.Lines
		text = lines[l] + "\n"
		from, to = Pos{l, 0}, Pos{l, len(lines[l])}
		if l+1 < len(lines) {
			to = Pos{l + 1, 0}
		} else if l > 0 {
			from = Pos{l - 1, len(lines[l-1])}
		}
	}
	e.clip = text
	if len(text) < 1<<20 { // also to the system clipboard, where the terminal allows
		e.osc = "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\a"
	}
	if cut {
		d.buf.BreakMerge()
		d.replace(from, to, "")
		d.buf.BreakMerge()
	}
}

func (e *Ed) paste(text string) {
	d := e.doc()
	d.buf.BreakMerge()
	d.insert(text)
	d.buf.BreakMerge()
}

// tick runs every second and picks up files that another program changed.
func (e *Ed) tick() {
	d := e.doc()
	if e.prompt != nil || e.job != nil || e.mode != modeEdit || !d.changedOnDisk() {
		return
	}
	if !d.buf.Dirty() {
		if err := d.reload(); err != nil {
			e.say("%s: %v", d.name(), err)
		} else {
			e.say("Read %s again, it changed on disk", d.name())
		}
	} else if !d.warned {
		d.warned = true
		e.say("%s changed on disk", d.name())
	}
}

func expandHome(path string) string {
	if home, err := os.UserHomeDir(); err == nil && (path == "~" || strings.HasPrefix(path, "~/")) {
		return home + path[1:]
	}
	return path
}

func absPath(path string) string {
	if abs, err := filepath.Abs(expandHome(path)); err == nil {
		return abs
	}
	return path
}

// "file:12", "file:12:5" and "file:12:" as compilers and grep print them.
var withLine = regexp.MustCompile(`^(.+?):(\d+)(?::(\d+))?:?$`)

// open shows a file, at a line if the name ends in one.
func (e *Ed) open(arg string) {
	path, line, col := arg, 0, 0
	if m := withLine.FindStringSubmatch(arg); m != nil {
		if _, err := os.Stat(expandHome(arg)); err != nil {
			path = m[1]
			line, _ = strconv.Atoi(m[2])
			col, _ = strconv.Atoi(m[3])
		}
	}
	e.openAt(path, line, col)
}

func (e *Ed) openAt(path string, line, col int) {
	path = absPath(path)
	i := slices.IndexFunc(e.docs, func(d *Doc) bool { return d.path == path })
	if i < 0 {
		d, err := loadDoc(path)
		if err != nil {
			e.say("%s: %v", path, err)
			return
		}
		if old := e.doc(); old.path == "" && old.label == "" && !old.buf.Dirty() && old.buf.String() == "" {
			i = e.cur // an untouched empty file makes way
			e.docs[i] = d
		} else {
			i = e.cur + 1
			e.docs = slices.Insert(e.docs, i, d)
		}
		if d.mtime.IsZero() {
			e.say("New file")
		}
	}
	e.cur = i
	if line > 0 {
		e.doc().gotoLine(line, col)
	}
}

func (e *Ed) openPrompt() {
	e.prompt = &prompt{label: "Open: ", complete: completePath, done: func(s string) {
		if s != "" {
			e.open(s)
		}
	}}
}

// completePath extends a file name as far as it is certain, and lists the
// candidates if there are several.
func completePath(s string) (text, hint string) {
	dir, base := filepath.Split(s)
	look := cmp.Or(expandHome(dir), ".")
	entries, err := os.ReadDir(look)
	if err != nil {
		return s, "No such folder"
	}
	var names []string
	for _, en := range entries {
		name := en.Name()
		if !strings.HasPrefix(name, base) || base == "" && name[0] == '.' {
			continue
		}
		if st, err := os.Stat(filepath.Join(look, name)); err == nil && st.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	switch len(names) {
	case 0:
		return s, "No match"
	case 1:
		return dir + names[0], ""
	}
	common := names[0]
	for _, n := range names {
		for !strings.HasPrefix(n, common) {
			_, size := utf8.DecodeLastRuneInString(common)
			common = common[:len(common)-size]
		}
	}
	return dir + common, strings.Join(names, "  ")
}

// save writes a file, asking for a name or for permission where needed, and
// then calls then.
func (e *Ed) save(d *Doc, then func()) {
	write := func() {
		if err := d.save(); err != nil {
			e.say("%v", err)
			return
		}
		e.say("Wrote %s", d.name())
		if then != nil {
			then()
		}
	}
	switch {
	case d.path == "":
		e.prompt = &prompt{label: "Save as: ", complete: completePath, done: func(s string) {
			path := absPath(s)
			switch _, err := os.Stat(path); {
			case s == "":
			case slices.ContainsFunc(e.docs, func(o *Doc) bool { return o.path == path }):
				e.say("%s is open already", s)
			case err == nil:
				e.confirm(s+" exists. Overwrite?", func(yes bool) {
					if yes {
						d.path = path
						write()
					}
				})
			default:
				d.path = path
				write()
			}
		}}
	case d.changedOnDisk():
		e.confirm(d.name()+" changed on disk. Overwrite?", func(yes bool) {
			if yes {
				write()
			}
		})
	default:
		write()
	}
}

// closeDoc closes a file, offering to save it, and then calls then.
func (e *Ed) closeDoc(d *Doc, then func()) {
	drop := func() {
		i := slices.Index(e.docs, d)
		if e.docs = slices.Delete(e.docs, i, i+1); len(e.docs) == 0 {
			e.docs = newEd().docs
		}
		if i < e.cur || e.cur == len(e.docs) {
			e.cur--
		}
		if then != nil {
			then()
		}
	}
	if !d.unsaved() {
		drop()
		return
	}
	e.confirm("Save "+d.name()+"?", func(yes bool) {
		if yes {
			e.save(d, drop)
		} else {
			drop()
		}
	})
}

// quitAll closes the files with changes one by one, then leaves.
func (e *Ed) quitAll() {
	for i, d := range e.docs {
		if d.unsaved() {
			e.cur, e.mode = i, modeEdit
			e.closeDoc(d, e.quitAll)
			return
		}
	}
	e.quit = true
}

// listKey handles the list of open files.
func (e *Ed) listKey(k Key) {
	e.listAt = max(0, min(e.listAt, len(e.docs)-1)) // a question may have closed one
	d := e.docs[e.listAt]
	switch k.Name {
	case "up":
		e.listAt--
	case "down":
		e.listAt++
	case "enter":
		e.cur, e.mode = e.listAt, modeEdit
	case "ctrl+s":
		e.save(d, nil)
	case "ctrl+w":
		e.closeDoc(d, nil)
	case "ctrl+q":
		e.quitAll()
	case "esc", "ctrl+p":
		e.mode = modeEdit
	}
	e.listAt = max(0, min(e.listAt, len(e.docs)-1))
}

func (e *Ed) gotoPrompt() {
	e.prompt = &prompt{label: "Line: ", done: func(s string) {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			e.doc().gotoLine(n, 0)
		}
	}}
}

// show selects what was found.
func (d *Doc) show(from, to Pos) {
	d.to(from, false)
	d.to(to, true)
	d.jump = true
}

// findPrompt searches while the text is typed. Esc goes back to the start.
func (e *Ed) findPrompt() {
	d := e.doc()
	pos, anchor, top := d.pos, d.anchor, d.top
	start, end := d.sel()
	back := func() { d.pos, d.anchor, d.top = pos, anchor, top }
	p := &prompt{label: "Find: ", cancel: back}
	if start.Line == end.Line {
		p.text = d.buf.Text(start, end)
	}
	p.change = func(s string) {
		if from, to, ok := d.find(s, start, false); ok {
			d.show(from, to)
		} else if back(); s != "" {
			e.hint = "Not found"
		}
	}
	p.done = func(s string) {
		if s == "" {
			e.findNext(false) // Enter alone repeats the last search
		} else if e.lastFind = s; d.pos == d.anchor {
			e.say("Not found: %s", s)
		}
	}
	e.prompt = p
}

func (e *Ed) findNext(back bool) {
	d := e.doc()
	at, end := d.sel()
	if !back {
		at = end
	}
	if from, to, ok := d.find(e.lastFind, at, back); ok {
		d.show(from, to)
	} else if e.lastFind != "" {
		e.say("Not found: %s", e.lastFind)
	}
}

func (e *Ed) replacePrompt() {
	d := e.doc()
	e.prompt = &prompt{label: "Replace: ", text: e.lastFind, done: func(q string) {
		if q == "" {
			return
		}
		e.prompt = &prompt{label: "Replace " + q + " with: ", done: func(with string) {
			e.say("Replaced %d", d.replaceAll(q, with))
		}}
	}}
}
