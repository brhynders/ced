package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type Node struct {
	Path, Name  string
	Depth       int
	IsDir, Open bool
	mtime       time.Time // of open folders
}

// Tree is the sidebar's file tree as a flat list of visible rows.
type Tree struct{ Nodes []Node } // Nodes[0] is the root

func newTree(root string) *Tree {
	t := &Tree{[]Node{{Path: root, Name: filepath.Base(root), IsDir: true}}}
	t.Toggle(0)
	return t
}

func scanDir(dir string, depth int) []Node {
	entries, _ := os.ReadDir(dir)
	var out []Node
	for _, e := range entries {
		if e.Name() == ".git" {
			continue
		}
		n := Node{Path: filepath.Join(dir, e.Name()), Name: e.Name(), Depth: depth, IsDir: e.IsDir()}
		if e.Type()&fs.ModeSymlink != 0 {
			st, err := os.Stat(n.Path)
			n.IsDir = err == nil && st.IsDir()
		}
		out = append(out, n)
	}
	slices.SortStableFunc(out, func(a, b Node) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out
}

func (t *Tree) Toggle(i int) {
	n := &t.Nodes[i]
	if !n.IsDir {
		return
	}
	n.Open = !n.Open
	if !n.Open {
		end := i + 1
		for end < len(t.Nodes) && t.Nodes[end].Depth > n.Depth {
			end++
		}
		t.Nodes = slices.Delete(t.Nodes, i+1, end)
		return
	}
	if st, err := os.Stat(n.Path); err == nil {
		n.mtime = st.ModTime()
	}
	t.Nodes = slices.Insert(t.Nodes, i+1, scanDir(n.Path, n.Depth+1)...)
}

// Refresh rescans the disk, keeping folders open.
func (t *Tree) Refresh() {
	open := map[string]bool{}
	for _, n := range t.Nodes {
		open[n.Path] = n.Open
	}
	*t = *newTree(t.Nodes[0].Path)
	for i := 1; i < len(t.Nodes); i++ { // grows as folders open
		if open[t.Nodes[i].Path] {
			t.Toggle(i)
		}
	}
	if !open[t.Nodes[0].Path] {
		t.Toggle(0)
	}
}

func (t *Tree) Changed() bool {
	return slices.ContainsFunc(t.Nodes, func(n Node) bool {
		if !n.Open {
			return false
		}
		st, err := os.Stat(n.Path)
		return err != nil || !st.ModTime().Equal(n.mtime)
	})
}

func (t *Tree) Index(path string) int {
	return slices.IndexFunc(t.Nodes, func(n Node) bool { return n.Path == path })
}

// Reveal opens the folders leading to path and returns its row, or -1.
func (t *Tree) Reveal(path string) int {
	for i := 0; i < len(t.Nodes); i++ {
		n := t.Nodes[i]
		if n.Path == path {
			return i
		}
		if n.IsDir && !n.Open && strings.HasPrefix(path, strings.TrimSuffix(n.Path, "/")+"/") {
			t.Toggle(i)
		}
	}
	return -1
}

const maxListed = 50000

// listFiles returns every file under root, relative to it.
func listFiles(root string) (out []string) {
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case len(out) >= maxListed:
			return filepath.SkipAll
		case e.IsDir() && slices.Contains([]string{".git", "node_modules", "__pycache__"}, e.Name()):
			return filepath.SkipDir
		case e.IsDir():
			return nil
		}
		if e.Type()&fs.ModeSymlink != 0 { // links to folders are not followed
			if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
				return nil
			}
		} else if !e.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		out = append(out, rel)
		return nil
	})
	return out
}
