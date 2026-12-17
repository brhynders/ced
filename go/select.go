package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// This file is about several items in the sidebar: selecting, moving.

// selection lists what the sidebar's commands act on: the marked rows, or
// else the current one. What lies in a marked folder goes along with it, and
// the project folder itself is never part of it.
func (a *App) selection() (out []string) {
	for i, n := range a.tree.Nodes { // rows that are out of sight don't count
		if i == 0 || len(a.marks) > 0 && !a.marks[n.Path] || len(a.marks) == 0 && i != a.treeSel {
			continue
		}
		if len(out) > 0 && strings.HasPrefix(n.Path, out[len(out)-1]+"/") {
			continue
		}
		out = append(out, n.Path)
	}
	return out
}

func (a *App) mark(path string, on bool) {
	if a.marks == nil {
		a.marks = map[string]bool{}
	}
	if on && path != a.root {
		a.marks[path] = true
	} else {
		delete(a.marks, path)
	}
}

func (a *App) clearMarks() { a.marks, a.markFrom = nil, "" }

// toggleMark adds row i to the selection or takes it out.
func (a *App) toggleMark(i int) {
	if len(a.marks) == 0 && a.treeFocus {
		a.mark(a.tree.Nodes[a.treeSel].Path, true)
	}
	p := a.tree.Nodes[i].Path
	a.mark(p, !a.marks[p])
	a.treeSel, a.markFrom = i, p
	a.sayMarks()
}

// markTo selects the rows from where the selection began to row i.
func (a *App) markTo(i int) {
	i = max(0, min(i, len(a.tree.Nodes)-1))
	from := a.tree.Index(a.markFrom)
	if from < 0 {
		from = a.treeSel
	}
	a.marks, a.markFrom = nil, a.tree.Nodes[from].Path
	for k := min(from, i); k <= max(from, i); k++ {
		a.mark(a.tree.Nodes[k].Path, true)
	}
	a.treeSel = i
	a.sayMarks()
}

func (a *App) sayMarks() {
	if n := len(a.marks); n > 1 {
		a.say("%d selected", n)
	}
}

func (a *App) describe(paths []string) string {
	if len(paths) == 1 {
		return a.rel(paths[0])
	}
	return plural(len(paths), "item")
}

// --- Moving -----------------------------------------------------------------

// moveFile renames or moves a file or folder. Open tabs follow, with their
// edits and undo.
func (a *App) moveFile(old, to string) error {
	was, err := os.Lstat(old)
	if err != nil {
		return reason(err)
	}
	if st, e := os.Lstat(to); e == nil && !os.SameFile(was, st) { // the same: only the case changes
		return errors.New("it already exists")
	}
	if err := os.Rename(old, to); err != nil {
		return reason(err)
	}
	for _, d := range a.docsAt(old) {
		d.setPath(to + strings.TrimPrefix(d.Path, old))
	}
	a.filesChanged(old, 3)
	a.filesChanged(to, 1)
	return nil
}

// dragged lists what is being dragged out of the sidebar.
func (a *App) dragged() []string {
	if a.marks[a.grabPath] {
		return a.selection()
	}
	return []string{a.grabPath}
}

func (a *App) draggedFiles() []string {
	return slices.DeleteFunc(a.dragged(), func(p string) bool {
		st, err := os.Stat(p)
		return err != nil || st.IsDir()
	})
}

// treeDrop is the folder that a drop at a cell would move things to, or "" if
// nothing would change.
func (a *App) treeDrop(x, y int) string {
	if a.grab != grabFile || !a.dragging || x >= a.edge() || y < 3 || y >= 3+a.treeRows() {
		return ""
	}
	to := a.root // also below the files
	if i := a.treeTop + y - 3; i < len(a.tree.Nodes) {
		n := a.tree.Nodes[i]
		to = n.Path
		if !n.IsDir {
			to = filepath.Dir(to)
		}
	}
	if len(movable(a.dragged(), to)) == 0 {
		return ""
	}
	return to
}

// movable leaves out what is in the folder already, or contains it.
func movable(paths []string, to string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
		return filepath.Dir(p) == to || strings.HasPrefix(to+"/", p+"/")
	})
}

// moveTo moves what was dragged into a folder.
func (a *App) moveTo(dir string) {
	var moved []string
	var failed error
	for _, p := range movable(a.dragged(), dir) {
		to := filepath.Join(dir, filepath.Base(p))
		if err := a.moveFile(p, to); err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", a.rel(p), err))
			continue
		}
		moved = append(moved, to)
	}
	a.clearMarks()
	a.refreshTree()
	for k := len(moved) - 1; k >= 0; k-- { // the first one ends up current
		if i := a.tree.Reveal(moved[k]); i >= 0 {
			a.treeSel = i
		}
		if len(moved) > 1 {
			a.mark(moved[k], true)
		}
	}
	a.treeShowSel()
	a.treeFocus = a.edge() > 0
	if failed != nil {
		a.say("Can't move %s", firstLine(failed.Error()))
	} else {
		a.say("Moved %s to %s", a.describe(moved), a.folderName(dir))
	}
}

func (a *App) folderName(p string) string {
	if p == a.root {
		return filepath.Base(p)
	}
	return a.rel(p)
}
