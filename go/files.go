package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
)

// This file is the sidebar's menu: creating, renaming and deleting files.

type menu struct {
	x, y, w int
	items   []menuItem
	sel     int
}

type menuItem struct {
	label, key string
	run        func(*App)
}

const (
	plainMouse = tcell.MouseButtonEvents | tcell.MouseDragEvents
	hoverMouse = plainMouse | tcell.MouseMotionEvents
)

// openMenu shows the menu for the selected file.
func (a *App) openMenu(x, y int) {
	n := a.tree.Nodes[a.treeSel]
	a.setMode(modeMenu)
	a.target = n.Path
	if list := a.selection(); len(list) > 1 {
		a.placeMenu(x, y, []menuItem{
			{"Open the files", "", (*App).openSelection},
			{fmt.Sprintf("Delete %d items", len(list)), "d", (*App).askDelete},
		})
		return
	}
	open := menuItem{"Open", "Enter", (*App).treeActivate}
	if n.IsDir && n.Open {
		open.label = "Collapse"
	} else if n.IsDir {
		open.label = "Expand"
	}
	items := []menuItem{
		open,
		{"New file...", "n", func(a *App) { a.askName(modeNewFile) }},
		{"New folder...", "f", func(a *App) { a.askName(modeNewFolder) }},
	}
	if a.treeSel > 0 { // the project folder itself stays
		items = append(items,
			menuItem{"Rename...", "e", func(a *App) { a.askName(modeRenameFile) }},
			menuItem{"Delete", "d", (*App).askDelete})
	}
	a.placeMenu(x, y, items)
}

func (a *App) openSelection() {
	for _, p := range a.selection() {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			a.openPath(absPath(a.root, p))
		}
	}
	a.clearMarks()
}

func (a *App) placeMenu(x, y int, items []menuItem) {
	m := &menu{x: x, y: y, items: items}
	for _, it := range m.items {
		m.w = max(m.w, len(it.label)+len(it.key)+8)
	}
	m.x = max(0, min(m.x, a.w()-m.w))
	m.y = max(0, min(m.y, a.h()-len(m.items)-2))
	a.menu = m
	a.c.scr.EnableMouse(hoverMouse) // the row under the pointer lights up
}

func (m *menu) at(x, y int) int {
	if i := y - m.y - 1; x > m.x && x < m.x+m.w-1 && i >= 0 && i < len(m.items) {
		return i
	}
	return -1
}

func (a *App) menuRun(i int) {
	run := a.menu.items[i].run
	a.setMode(modeNone)
	run(a)
}

// menuKey reports whether the menu had a use for the key.
func (a *App) menuKey(name string) bool {
	m := a.menu
	switch name {
	case "up":
		m.sel = (m.sel + len(m.items) - 1) % len(m.items)
	case "down":
		m.sel = (m.sel + 1) % len(m.items)
	case "enter":
		a.menuRun(m.sel)
	default:
		return false
	}
	return true
}

func (a *App) drawMenu() {
	c, t, m := a.c, a.c.theme, a.menu
	c.box(m.x, m.y, m.w, len(m.items)+2)
	for i, it := range m.items {
		bg := t.Panel
		if i == m.sel {
			bg = t.Sel
		}
		c.fill(m.x+1, m.y+1+i, m.w-2, 1, bg)
		c.text(m.x+2, m.y+1+i, m.w-4, it.label, c.style(t.FG, bg))
		c.text(m.x+m.w-2-len(it.key), m.y+1+i, len(it.key), it.key, c.style(t.Dim, bg))
	}
}

// targetDir is the folder that new files go into.
func (a *App) targetDir() string {
	if st, err := os.Stat(a.target); err == nil && st.IsDir() {
		return a.target
	}
	return filepath.Dir(a.target)
}

func (a *App) askName(m Mode) {
	if m == modeRenameFile && len(a.marks) > 1 {
		a.say("Only one item can be renamed at a time")
		return
	}
	if m == modeRenameFile && a.target == a.root {
		return
	}
	a.setMode(m)
	if m == modeRenameFile {
		a.input = filepath.Base(a.target)
	}
}

// resolve turns a typed name into a path that stays inside the project.
func (a *App) resolve(dir, name string) (string, error) {
	p := filepath.Join(dir, name)
	if strings.TrimSpace(name) == "" || filepath.IsAbs(name) || a.rel(p) == p {
		return "", errors.New("that name is not inside the project")
	}
	return p, nil
}

func reason(err error) error { // without the path, which the message has already
	var pe *fs.PathError
	var le *os.LinkError
	if errors.As(err, &pe) {
		return pe.Err
	} else if errors.As(err, &le) {
		return le.Err
	}
	return err
}

func (a *App) create(name string, folder bool) {
	folder = folder || strings.HasSuffix(name, "/")
	p, err := a.resolve(a.targetDir(), name)
	if err == nil {
		if _, e := os.Lstat(p); e == nil {
			err = errors.New("it already exists")
		} else if folder {
			err = os.MkdirAll(p, 0o777)
		} else if err = os.MkdirAll(filepath.Dir(p), 0o777); err == nil {
			var f *os.File
			if f, err = os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666); err == nil {
				f.Close()
			}
		}
	}
	if err != nil {
		a.say("Can't create %s: %v", name, reason(err))
		return
	}
	a.filesChanged(p, 1)
	a.showFile(p)
	if !folder {
		a.openPath(absPath(a.root, p))
	}
}

// showFile rescans the tree and selects a file in it.
func (a *App) showFile(p string) {
	a.refreshTree()
	if i := a.tree.Reveal(p); i >= 0 {
		a.treeSel = i
		a.treeShowSel()
	}
}

// docsAt lists open documents that are a file or lie in a folder.
func (a *App) docsAt(p string) (out []*Doc) {
	a.eachView(func(_ *Pane, _ int, v *View) bool {
		if d := v.Doc; d != nil && d.Path != "" && (d.Path == p || strings.HasPrefix(d.Path, p+"/")) && !slices.Contains(out, d) {
			out = append(out, d)
		}
		return true
	})
	return out
}

func (a *App) renameFile(name string) {
	old := a.target
	p, err := a.resolve(filepath.Dir(old), name)
	if err == nil && p == old {
		return
	}
	if err == nil {
		err = a.moveFile(old, p)
	}
	if err != nil {
		a.say("Can't rename to %s: %v", name, reason(err))
		return
	}
	a.clearMarks()
	a.showFile(p)
	a.say("Renamed to %s", a.rel(p))
}

func (a *App) askDelete() {
	if list := a.selection(); len(list) > 0 {
		a.setMode(modeDelete)
		a.targets = list
	}
}

func (a *App) unsavedNote() string {
	for _, p := range a.targets {
		for _, d := range a.docsAt(p) {
			if d.Buf.Dirty() {
				return " (unsaved edits stay open)"
			}
		}
	}
	return ""
}

func (a *App) deleteTargets(forever bool) {
	focus, sel := a.treeFocus, a.tree.Index(a.targets[0])
	var failed error
	var gone, noTrash []string
	for _, p := range a.targets {
		_, err := os.Lstat(p)
		if err != nil {
			// someone else was faster
		} else if forever {
			err = os.RemoveAll(p)
		} else if err = trash(p); err != nil {
			noTrash, a.trashErr = append(noTrash, p), reason(err)
			continue
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", a.rel(p), reason(err)))
		} else {
			gone = append(gone, p)
		}
		if _, e := os.Lstat(p); e != nil {
			for _, d := range a.docsAt(p) {
				if d.Buf.Dirty() {
					d.mtime = time.Time{} // saving creates it again
					continue
				}
				for len(d.views) > 0 {
					a.closeView(d.views[0])
				}
			}
			a.filesChanged(p, 3)
		}
	}
	switch {
	case failed != nil:
		a.say("Can't delete %s", firstLine(failed.Error()))
	case len(gone) == 0:
	case forever:
		a.say("Deleted %s", a.describe(gone))
	default:
		a.say("Moved %s to the trash", a.describe(gone))
	}
	a.clearMarks()
	a.refreshTree()
	a.treeFocus = focus && a.edge() > 0
	a.treeSel = max(0, min(sel, len(a.tree.Nodes)-1)) // closing tabs may have moved it
	a.treeShowSel()
	if len(noTrash) > 0 {
		a.setMode(modeDeleteForever)
		a.targets = noTrash
	}
}

func (a *App) closeView(v *View) {
	a.eachView(func(p *Pane, i int, x *View) bool {
		if x == v {
			a.closeTab(p, i)
		}
		return x != v
	})
}

// filesChanged tells language servers about a change made here. kind is 1 for
// created, 3 for deleted.
func (a *App) filesChanged(p string, kind int) {
	for _, c := range a.clients {
		if c.ready {
			c.notify("workspace/didChangeWatchedFiles", map[string]any{"changes": []any{map[string]any{"uri": fileURI(p), "type": kind}}})
		}
	}
}

// trash moves a file to the desktop's trash can, following the freedesktop
// specification. It fails for files on another file system.
func trash(p string) error {
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		data = filepath.Join(home, ".local", "share")
	}
	dir := filepath.Join(data, "Trash")
	if strings.HasPrefix(dir+"/", p+"/") {
		return errors.New("it contains the trash")
	}
	if _, err := os.Lstat(p); err != nil {
		return err
	}
	for _, sub := range []string{"files", "info"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return err
		}
	}
	for i := 1; ; i++ {
		name := filepath.Base(p)
		if i > 1 {
			name = fmt.Sprintf("%s.%d", name, i)
		}
		if _, err := os.Lstat(filepath.Join(dir, "files", name)); err == nil {
			continue
		}
		info := filepath.Join(dir, "info", name+".trashinfo")
		f, err := os.OpenFile(info, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // claims the name
		if errors.Is(err, fs.ErrExist) {
			continue
		} else if err != nil {
			return err
		}
		_, err = fmt.Fprintf(f, "[Trash Info]\nPath=%s\nDeletionDate=%s\n", (&url.URL{Path: p}).EscapedPath(), time.Now().Format("2006-01-02T15:04:05"))
		err = errors.Join(err, f.Close())
		if err == nil {
			err = os.Rename(p, filepath.Join(dir, "files", name))
		}
		if err != nil {
			os.Remove(info)
		}
		return err
	}
}
