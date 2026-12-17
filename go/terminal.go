package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	xterm "github.com/eugenioenko/xterm-go"
	"github.com/gdamore/tcell/v3"
	"golang.org/x/sys/unix"
)

// Terminal is a shell on a pty, emulated by xterm-go.
type Terminal struct {
	mu    sync.Mutex // guards em, which the reader goroutine writes
	em    *xterm.Terminal
	pty   *os.File
	cmd   *exec.Cmd
	input chan string
	done  chan struct{}

	cols, rows int
	top        int // first visible buffer line when scrolled back, else -1

	selecting, hasSel bool
	sel               [2]Pos // buffer line, cell; anchor and head
	name              string
	namedAt           time.Time
}

// startTerminal runs the user's shell. changed is called from another
// goroutine after output, and exited once the shell ends.
func startTerminal(dir string, cols, rows int, changed func(), exited func(*Terminal)) (*Terminal, error) {
	cols, rows = max(cols, xterm.MinimumCols), max(rows, xterm.MinimumRows)
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	t := &Terminal{
		input: make(chan string, 1024), done: make(chan struct{}), cols: cols, rows: rows, top: -1,
	}
	t.cmd = exec.Command(shell)
	t.cmd.Dir = dir
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "TMUX") {
			t.cmd.Env = append(t.cmd.Env, e)
		}
	}
	t.cmd.Env = append(t.cmd.Env, "TERM=xterm-256color", "COLORTERM=truecolor", "TERM_PROGRAM=ced")
	var err error
	t.pty, err = pty.StartWithSize(t.cmd, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
	if err != nil {
		return nil, err
	}
	t.reset()
	go func() { // writes happen here so a stuck program can't block the UI
		for {
			select {
			case s := <-t.input:
				_, _ = t.pty.WriteString(s)
			case <-t.done:
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := t.pty.Read(buf)
			if n > 0 {
				t.emulate(func() { _, _ = t.em.Write(buf[:n]) })
				changed()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		_ = t.cmd.Wait()
		close(t.done)
		exited(t)
	}()
	return t, nil
}

func (t *Terminal) reset() {
	t.em = xterm.New(xterm.WithCols(t.cols), xterm.WithRows(t.rows), xterm.WithScrollback(5000))
	t.em.OnData(t.Send)
}

// emulate runs f with the emulator locked. xterm-go v0.1.3 can panic on
// combining marks after a resize; that costs this terminal its screen, not the
// user their editor.
func (t *Terminal) emulate(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	defer func() {
		if recover() != nil {
			t.reset()
			t.em.WriteString("[ced: terminal display was reset]\r\n")
		}
	}()
	f()
}

// Send queues bytes for the program. Called with or without mu held.
func (t *Terminal) Send(s string) {
	select {
	case t.input <- s:
	default: // the program stopped reading long ago
	}
}

// foreground is the process group that has the terminal.
func (t *Terminal) foreground() int {
	rc, err := t.pty.SyscallConn()
	if err != nil {
		return 0
	}
	pgrp := 0
	_ = rc.Control(func(fd uintptr) { pgrp, _ = unix.IoctlGetInt(int(fd), unix.TIOCGPGRP) })
	return pgrp
}

// Busy reports whether something besides the shell is running.
func (t *Terminal) Busy() bool {
	fg := t.foreground()
	return fg > 0 && fg != t.cmd.Process.Pid
}

// Name is the foreground program.
func (t *Terminal) Name() string {
	if t.name == "" || time.Since(t.namedAt) > 300*time.Millisecond {
		t.namedAt = time.Now()
		comm, err := os.ReadFile("/proc/" + strconv.Itoa(t.foreground()) + "/comm")
		if err == nil {
			t.name = strings.TrimSpace(string(comm))
		} else if t.name == "" {
			t.name = "terminal"
		}
	}
	return t.name
}

// Close hangs up whatever is running, and kills a shell that ignores that.
func (t *Terminal) Close() {
	select {
	case <-t.done:
		t.pty.Close()
		return
	default:
	}
	pid := t.cmd.Process.Pid
	if fg := t.foreground(); fg > 0 && fg != pid {
		_ = syscall.Kill(-fg, syscall.SIGHUP)
	}
	_ = syscall.Kill(-pid, syscall.SIGHUP)
	t.pty.Close()
	go func() {
		select {
		case <-t.done:
		case <-time.After(time.Second):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}()
}

func (t *Terminal) Resize(cols, rows int) {
	cols, rows = max(cols, xterm.MinimumCols), max(rows, xterm.MinimumRows)
	if cols == t.cols && rows == t.rows {
		return
	}
	t.hasSel, t.selecting = false, false
	t.emulate(func() {
		t.cols, t.rows = cols, rows // reset reads these on the reader goroutine
		t.em.Resize(cols, rows)
	})
	_ = pty.Setsize(t.pty, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
}

// --- Input ------------------------------------------------------------------

func (t *Terminal) Key(ev *tcell.EventKey) {
	t.mu.Lock()
	app := t.em.DecPrivateModes().ApplicationCursorKeys
	t.mu.Unlock()
	if s := keyToVT(ev, app); s != "" {
		t.top, t.hasSel = -1, false
		t.Send(s)
	}
}

func (t *Terminal) Paste(text string) {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\x1b", ""), "\n", "\r")
	t.mu.Lock()
	if t.em.DecPrivateModes().BracketedPasteMode {
		text = "\x1b[200~" + text + "\x1b[201~"
	}
	t.mu.Unlock()
	t.top = -1
	t.Send(text)
}

// Scroll moves through history; negative goes back.
func (t *Terminal) Scroll(n int) {
	t.mu.Lock()
	base := t.em.Buffer().YBase
	t.mu.Unlock()
	if t.top < 0 {
		t.top = base
	}
	if t.top = max(0, t.top+n); t.top >= base {
		t.top = -1
	}
}

// Mouse handles the pointer at a cell. Programs that asked for the mouse get
// it; otherwise the wheel scrolls history and dragging selects. It returns
// the text when a selection is finished.
func (t *Terminal) Mouse(kind mouseKind, btn tcell.ButtonMask, mod tcell.ModMask, col, row int) string {
	col, row = max(0, min(col, t.cols-1)), max(0, min(row, t.rows-1))
	t.mu.Lock()
	defer t.mu.Unlock()
	buf := t.em.Buffer()
	if t.em.DecPrivateModes().MouseTrackingMode != "" && t.em.DecPrivateModes().MouseTrackingMode != "NONE" {
		ev := xterm.CoreMouseEvent{Col: col, Row: row, Ctrl: mod&tcell.ModCtrl != 0, Alt: mod&tcell.ModAlt != 0, Shift: mod&tcell.ModShift != 0}
		switch {
		case btn&tcell.ButtonPrimary != 0:
			ev.Button = xterm.MouseButtonLeft
		case btn&tcell.ButtonMiddle != 0:
			ev.Button = xterm.MouseButtonMiddle
		case btn&tcell.ButtonSecondary != 0:
			ev.Button = xterm.MouseButtonRight
		}
		switch kind {
		case mousePress:
			ev.Action = xterm.MouseActionDown
		case mouseDrag:
			ev.Action = xterm.MouseActionMove
		case mouseRelease:
			ev.Action = xterm.MouseActionUp
		case mouseWheel:
			ev.Button, ev.Action = xterm.MouseButtonWheel, xterm.MouseActionUp
			if btn&tcell.WheelDown != 0 {
				ev.Action = xterm.MouseActionDown
			}
		}
		t.em.TriggerMouseEvent(ev)
		return ""
	}
	top := buf.YBase
	if t.top >= 0 {
		top = t.top
	}
	at := Pos{top + row, col}
	switch kind {
	case mouseWheel:
		up := btn&tcell.WheelUp != 0
		if t.em.IsAltBufferActive() { // pagers and editors without mouse support
			seq := map[bool]string{true: "A", false: "B"}[up]
			if t.em.DecPrivateModes().ApplicationCursorKeys {
				seq = "\x1bO" + seq
			} else {
				seq = "\x1b[" + seq
			}
			t.Send(strings.Repeat(seq, 3))
			return ""
		}
		n := 3
		if up {
			n = -3
		}
		t.mu.Unlock()
		t.Scroll(n)
		t.mu.Lock()
	case mousePress:
		t.selecting, t.hasSel = btn&tcell.ButtonPrimary != 0, false
		t.sel[0] = at
	case mouseDrag:
		if t.selecting {
			t.hasSel = true
			t.sel[1] = at
		}
	case mouseRelease:
		if t.selecting && t.hasSel {
			t.selecting = false
			return t.selection(buf)
		}
		t.selecting = false
	}
	return ""
}

func (t *Terminal) selRange() (a, b Pos) {
	if t.sel[1].Less(t.sel[0]) {
		return t.sel[1], t.sel[0]
	}
	return t.sel[0], t.sel[1]
}

func (t *Terminal) selection(buf *xterm.Buffer) string {
	a, b := t.selRange()
	var out []string
	for l := a.Line; l <= b.Line && l < buf.Lines.Length(); l++ {
		from, to := 0, t.cols
		if l == a.Line {
			from = a.Col
		}
		if l == b.Line {
			to = b.Col + 1
		}
		out = append(out, strings.TrimRight(buf.Lines.Get(l).TranslateToString(false, from, to), " "))
	}
	return strings.Join(out, "\n")
}

// --- Output -----------------------------------------------------------------

func termColor(isDefault, isRGB, isPalette bool, v int, theme *Theme, def tcell.Color) tcell.Color {
	switch {
	case isDefault:
		return def
	case isRGB:
		return tcell.NewHexColor(int32(v & 0xffffff))
	case isPalette && v >= 0 && v < 16:
		return theme.ANSI[v]
	case isPalette && v < 256:
		return tcell.PaletteColor(v)
	}
	return def
}

// Draw paints the screen and returns the cursor cell, or ok = false.
func (t *Terminal) Draw(c *Canvas, x0, y0 int) (cx, cy int, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	th, buf := c.theme, t.em.Buffer()
	top := buf.YBase
	if t.top > top || t.em.IsAltBufferActive() {
		t.top = -1
	}
	if t.top >= 0 {
		top = t.top
	}
	a, b := t.selRange()
	cell := xterm.NewCellData()
	for y := 0; y < t.rows && top+y < buf.Lines.Length(); y++ {
		line := buf.Lines.Get(top + y)
		for x := 0; x < t.cols && x < line.Len; x++ {
			line.LoadCell(x, cell)
			w := cell.GetWidth()
			if w == 0 {
				continue // right half of a wide character
			}
			fg := termColor(cell.IsFgDefault(), cell.IsFgRGB(), cell.IsFgPalette(), cell.GetFgColor(), th, th.FG)
			bg := termColor(cell.IsBgDefault(), cell.IsBgRGB(), cell.IsBgPalette(), cell.GetBgColor(), th, th.BG)
			if cell.IsInverse() != 0 {
				fg, bg = bg, fg
			}
			if cell.IsInvisible() != 0 {
				fg = bg
			}
			if p := (Pos{top + y, x}); t.hasSel && !p.Less(a) && !b.Less(p) {
				bg = th.Sel
			}
			st := tcell.StyleDefault.Foreground(fg).Background(bg).Bold(cell.IsBold() != 0).
				Italic(cell.IsItalic() != 0).Dim(cell.IsDim() != 0).StrikeThrough(cell.IsStrikethrough() != 0)
			if cell.Fg&xterm.FgFlagUnderline != 0 {
				st = st.Underline(true)
			}
			s := cell.GetChars()
			if s == "" || w == 2 && x+1 >= t.cols {
				s = " "
			}
			c.put(x0+x, y0+y, s, st)
		}
	}
	return x0 + min(t.em.CursorX(), t.cols-1), y0 + t.em.CursorY(), t.top < 0 && !t.em.IsCursorHidden()
}

// --- Key encoding -------------------------------------------------------------
// Adapted from ttt's terminal_widget.go (MIT, Copyright (c) 2026 Eugene
// Yakhnenko).

func keyToVT(ev *tcell.EventKey, applicationCursor bool) string {
	mod, key := ev.Modifiers(), ev.Key()
	alt := ""
	if mod&tcell.ModAlt != 0 {
		alt = "\x1b"
	}
	if key >= tcell.KeyCtrlA && key <= tcell.KeyCtrlZ {
		return alt + string(rune(key-tcell.KeyCtrlA+1))
	}
	if key == tcell.KeyRune {
		if r := []rune(ev.Str()); mod&tcell.ModCtrl != 0 && len(r) > 0 {
			switch r := r[0]; {
			case r == ' ', r == '`', r == '@':
				return alt + "\x00"
			case r >= 'a' && r <= 'z', r >= '[' && r <= '_', r >= 'A' && r <= 'Z':
				return alt + string(r&0x1f)
			case r == '/':
				return alt + "\x1f"
			case r == '?':
				return alt + "\x7f"
			}
		}
		return alt + ev.Str()
	}
	p := 1 // xterm's modifier parameter
	for m, n := range map[tcell.ModMask]int{tcell.ModShift: 1, tcell.ModAlt: 2, tcell.ModCtrl: 4} {
		if mod&m != 0 {
			p += n
		}
	}
	switch key {
	case tcell.KeyEnter:
		if mod&(tcell.ModShift|tcell.ModAlt) != 0 {
			return "\x1b\r" // what readline reads as meta+enter
		}
		return "\r"
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		return alt + "\x7f"
	case tcell.KeyTab:
		if mod&tcell.ModShift != 0 {
			return "\x1b[Z"
		}
		return alt + "\t"
	case tcell.KeyBacktab:
		return "\x1b[Z"
	case tcell.KeyEscape:
		return "\x1b"
	}
	if final := map[tcell.Key]string{
		tcell.KeyUp: "A", tcell.KeyDown: "B", tcell.KeyRight: "C", tcell.KeyLeft: "D", tcell.KeyHome: "H", tcell.KeyEnd: "F",
		tcell.KeyF1: "P", tcell.KeyF2: "Q", tcell.KeyF3: "R", tcell.KeyF4: "S",
	}[key]; final != "" {
		if p > 1 {
			return fmt.Sprintf("\x1b[1;%d%s", p, final)
		}
		if applicationCursor || final >= "P" {
			return "\x1bO" + final
		}
		return "\x1b[" + final
	}
	if n := map[tcell.Key]int{
		tcell.KeyInsert: 2, tcell.KeyDelete: 3, tcell.KeyPgUp: 5, tcell.KeyPgDn: 6, tcell.KeyF5: 15, tcell.KeyF6: 17,
		tcell.KeyF7: 18, tcell.KeyF8: 19, tcell.KeyF9: 20, tcell.KeyF10: 21, tcell.KeyF11: 23, tcell.KeyF12: 24,
	}[key]; n != 0 {
		if p > 1 {
			return fmt.Sprintf("\x1b[%d;%d~", n, p)
		}
		return fmt.Sprintf("\x1b[%d~", n)
	}
	return ""
}

type mouseKind int

const (
	mousePress mouseKind = iota
	mouseDrag
	mouseRelease
	mouseWheel
)
