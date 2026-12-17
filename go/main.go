// ced is a small terminal IDE.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gdamore/tcell/v3"
)

const frameTime = 15 * time.Millisecond // redraw limit while terminals stream output

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "-h" || os.Args[1] == "--help") {
		fmt.Println("Usage: ced [folder] [file[:line]...]\n\nWith no folder, the current directory is used. Press F1 inside for keys.")
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "ced:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	cwd = absPath("/", cwd)
	root := cwd
	if len(args) > 0 {
		if st, err := os.Stat(args[0]); err == nil && st.IsDir() {
			root = absPath(cwd, args[0])
			args = args[1:]
		}
	}
	confErr := loadSettings()
	themePath := settings.Theme
	if themePath != "" && !filepath.IsAbs(themePath) {
		themePath = configPath(themePath)
	}
	theme, themeErr := loadTheme(themePath)

	// Windows Terminal shows 24-bit color but doesn't say so inside WSL.
	if os.Getenv("WT_SESSION") != "" && os.Getenv("TMUX") == "" && os.Getenv("COLORTERM") == "" {
		os.Setenv("COLORTERM", "truecolor")
	}
	tty, err := tcell.NewDevTty()
	if err != nil {
		return fmt.Errorf("needs an interactive terminal: %w", err)
	}
	scr, err := tcell.NewTerminfoScreenFromTty(keyTty{tty})
	if err != nil {
		return err
	}
	scr.SetStyle(tcell.StyleDefault.Foreground(theme.FG).Background(theme.BG))
	if err := scr.Init(); err != nil {
		return err
	}
	defer scr.Fini() // also restores the terminal after a panic
	scr.EnableMouse(plainMouse)
	scr.EnablePaste()

	a := newApp(scr, theme, root)
	defer a.closeTerminals()
	defer a.stopClients()
	for _, arg := range args {
		line := 0
		if i := strings.LastIndexByte(arg, ':'); i > 0 {
			if n, err := strconv.Atoi(arg[i+1:]); err == nil {
				if _, err := os.Stat(arg); err != nil {
					arg, line = arg[:i], n
				}
			}
		}
		if a.openPath(absPath(cwd, arg)) && line > 0 {
			a.cur().gotoLine(line)
		}
	}
	if len(a.focus.tabs) == 0 {
		a.treeFocus = a.edge() > 0
	}
	if confErr != nil {
		a.say("settings.json: %v", confErr)
	} else if p := userLangs().problems; len(p) > 0 {
		a.say("%s", firstLine(p[0]))
	} else if themeErr != nil {
		a.say("Theme: %v", themeErr)
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGHUP)
	a.loop(stop)
	return nil
}

func (a *App) closeTerminals() {
	a.eachView(func(_ *Pane, _ int, v *View) bool {
		if v.Term != nil {
			v.Term.Close()
		}
		return true
	})
}

func (a *App) loop(stop <-chan os.Signal) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	events := a.c.scr.EventQ()
	var drawn time.Time
	for !a.quit {
		var typed <-chan time.Time // when to send edits to language servers
		if wait := a.syncDocs(false); wait > 0 {
			typed = time.After(wait)
		}
		var frame <-chan time.Time
		if a.stale {
			if wait := frameTime - time.Since(drawn); wait > 0 {
				frame = time.After(wait)
			} else {
				a.draw()
				drawn = time.Now()
				if a.stale { // highlighting wants another slice; let input in first
					frame = time.After(time.Millisecond)
				}
			}
		}
		select {
		case ev, ok := <-events:
			if !ok || ev == nil {
				return // the terminal is gone
			}
			a.handle(ev)
			for more := true; more && !a.quit; { // drain before redrawing
				select {
				case ev, ok := <-events:
					if more = ok && ev != nil; more {
						a.handle(ev)
					}
				default:
					more = false
				}
			}
			drawn = time.Time{} // input is shown immediately
		case f := <-a.post:
			f()
			a.stale = true
		case <-a.wake:
			a.stale = true
		case <-frame:
		case <-typed:
		case <-tick.C:
			if a.pasting && time.Since(a.pasteAt) > 2*time.Second {
				a.finishPaste() // the end marker got lost
			}
			a.checkDisk()
			a.stale = true // terminal names may have changed too
		case <-stop:
			return
		}
	}
}
