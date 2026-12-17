package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"ced/fold"
)

const maxFile = 64 << 20

// Doc is an open file, shared by every view that shows it.
type Doc struct {
	Buf     *Buffer
	Path    string // absolute, "" for untitled
	Lang    *Language
	Fold    *fold.State
	hl      *Highlighter
	views   []*View
	CRLF    bool // restored on save; the buffer always holds \n
	Tabs    bool
	TabSize int
	mtime   time.Time // zero if never on disk
	size    int64

	clients  []*Client // language servers, managed by App.syncDocs
	lspKey   string
	diags    map[*Client][]Diag
	editedAt time.Time

	wide    int    // see longest
	wideFor [2]int // the version and tab size it was measured for
}

func readFile(path string) (text string, crlf bool, st fs.FileInfo, err error) {
	st, err = os.Stat(path)
	switch {
	case err != nil:
		return "", false, nil, err
	case !st.Mode().IsRegular():
		return "", false, nil, errors.New("not a regular file")
	case st.Size() > maxFile:
		return "", false, nil, errors.New("file too large")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false, nil, err
	}
	text = string(data)
	if strings.IndexByte(text, 0) >= 0 {
		return "", false, nil, errors.New("binary file")
	}
	if n := strings.Count(text, "\n"); n > 0 && n == strings.Count(text, "\r\n") {
		text, crlf = strings.ReplaceAll(text, "\r\n", "\n"), true
	}
	return text, crlf, st, nil
}

// openDoc loads a file. A missing one opens empty and is created on save.
func openDoc(path string) (*Doc, error) {
	d := &Doc{Path: path, Fold: fold.NewState()}
	text := ""
	if path != "" {
		var err error
		var st fs.FileInfo
		text, d.CRLF, st, err = readFile(path)
		if err == nil {
			d.mtime, d.size = st.ModTime(), st.Size()
		} else if !errors.Is(err, fs.ErrNotExist) {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				err = pe.Err
			}
			return nil, err
		}
	}
	d.Buf = NewBuffer(text)
	d.Buf.OnEdit = d.onEdit
	d.setPath(path)
	d.detectIndent()
	return d, nil
}

func (d *Doc) setPath(path string) {
	d.Path = path
	d.Lang = languageFor(path)
	d.hl = newHighlighter(d.Lang, d.Buf.Lines)
	d.Fold.SetPending(d.computeFolds)
}

func (d *Doc) Name() string {
	if d.Path == "" {
		return "Untitled"
	}
	return filepath.Base(d.Path)
}

func (d *Doc) computeFolds() []fold.Range {
	m := d.Lang.Folding.Markers
	if m.Start == nil || m.End == nil {
		return fold.Compute(d.Buf.Lines, d.TabSize, nil, nil)
	}
	// Markers live in comments; the cheap test avoids a regex per line.
	marker := func(r *Regex) func(string) bool {
		return func(s string) bool { return strings.Contains(s, "region") && r.Match(s) }
	}
	return fold.Compute(d.Buf.Lines, d.TabSize, marker(m.Start), marker(m.End))
}

func (d *Doc) onEdit(e Edit) {
	d.hl.edit(e, d.Buf.Lines)
	first := e.From.Line + 1
	if e.From.Col == 0 {
		first--
	}
	d.Fold.ShiftCollapsed(first, e.Old.Line-e.From.Line, e.New.Line-e.From.Line)
	d.Fold.MarkStale(d.computeFolds)
	d.editedAt = time.Now()
	for _, l := range d.diags {
		for i := range l {
			l[i].From, l[i].To = e.Map(l[i].From), e.Map(l[i].To)
		}
	}
	for _, v := range d.views {
		v.Pos, v.Anchor = e.Map(v.Pos), e.Map(v.Anchor)
		v.mapStops(e)
		for i := range v.closers {
			v.closers[i] = e.Map(v.closers[i])
		}
		if e.Old.Line <= v.Top && e.From.Line < v.Top {
			v.Top += e.New.Line - e.Old.Line
		} else if e.From.Line < v.Top {
			v.Top = e.From.Line
		}
	}
}

func (d *Doc) detectIndent() {
	d.TabSize = settings.TabSize
	d.Tabs = d.Lang.is("go", "makefile")
	if d.Lang.is("yaml") {
		d.TabSize = 2
	}
	if d.Lang.TabSize > 0 {
		d.TabSize = d.Lang.TabSize
	}
	if d.Lang.UseTabs != nil {
		d.Tabs = *d.Lang.UseTabs
	}
	tabs, spaces, two := 0, 0, 0
	for _, l := range d.Buf.Lines[:min(len(d.Buf.Lines), 2000)] {
		n := len(l) - len(strings.TrimLeft(l, " "))
		if strings.HasPrefix(l, "\t") {
			tabs++
		} else if n >= 2 && n < len(l) && l[n] != '*' {
			spaces++
			if n%4 == 2 {
				two++
			}
		}
	}
	if tabs+spaces > 0 {
		d.Tabs = tabs > spaces
	}
	if !d.Tabs && two*4 > spaces {
		d.TabSize = 2
	}
}

// unit is one level of indentation.
func (d *Doc) unit() string {
	if d.Tabs {
		return "\t"
	}
	return strings.Repeat(" ", d.TabSize)
}

func (d *Doc) changedOnDisk() bool {
	st, err := os.Stat(d.Path)
	return d.Path != "" && err == nil && !(st.ModTime().Equal(d.mtime) && st.Size() == d.size)
}

// Reload takes the version on disk, as an undoable edit.
func (d *Doc) Reload(cursor Pos) error {
	text, crlf, st, err := readFile(d.Path)
	if err != nil {
		return err
	}
	d.Buf.Update(text, cursor)
	d.Buf.MarkSaved()
	d.CRLF, d.mtime, d.size = crlf, st.ModTime(), st.Size()
	return nil
}

func (d *Doc) Save() error {
	text := d.Buf.String()
	if d.CRLF {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if err := writeFile(d.Path, text); err != nil {
		return err
	}
	if st, err := os.Stat(d.Path); err == nil {
		d.mtime, d.size = st.ModTime(), st.Size()
	}
	d.Buf.MarkSaved()
	return nil
}

// writeFile replaces a file through a temporary sibling, so a crash or full
// disk can't truncate it. Symlinks are followed; files that are hard-linked or
// owned by someone else are written in place to keep that intact.
func writeFile(path, text string) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	mode, inPlace := fs.FileMode(0o666), false
	st, err := os.Stat(path)
	exists := err == nil
	if exists {
		mode = st.Mode().Perm()
		if f, err := os.OpenFile(path, os.O_WRONLY, 0); err != nil {
			return errors.Unwrap(err)
		} else {
			f.Close()
		}
		if s, ok := st.Sys().(*syscall.Stat_t); ok {
			inPlace = s.Nlink > 1 || int(s.Uid) != os.Geteuid() || int(s.Gid) != os.Getegid()
		}
	}
	tmp := fmt.Sprintf("%s.ced-%d", path, os.Getpid())
	var f *os.File
	if !inPlace {
		// O_EXCL with the final mode, so new files respect the umask.
		f, err = os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	}
	if inPlace || err != nil {
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			return errors.Unwrap(err)
		}
		return nil
	}
	_, err = f.WriteString(text)
	if err == nil && exists {
		err = f.Chmod(mode)
	}
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
