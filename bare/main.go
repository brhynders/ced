// bare is a plain text editor for programming: no colors, no file tree, no
// language servers, no mouse.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

var tabWidth = 4

func main() {
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: bare [-t width] [folder] [file[:line]...]\n\nCommands run in the folder, or else in the current one. Press F1 inside for the keys.")
		flag.PrintDefaults()
	}
	flag.IntVar(&tabWidth, "t", tabWidth, "how wide a tab is shown")
	flag.Parse()
	if tabWidth < 1 || tabWidth > 16 {
		tabWidth = 4
	}
	if err := run(flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "bare:", err)
		os.Exit(1)
	}
}

// A folder among the arguments is where commands run and names start from.
// The files are named from where bare was started, so they are found first.
func chdir(args []string) (files []string, root string, err error) {
	for _, a := range args {
		if st, err := os.Stat(a); err == nil && st.IsDir() {
			root = absPath(a)
		} else {
			files = append(files, absPath(a))
		}
	}
	if root != "" {
		err = os.Chdir(root)
	}
	return files, root, err
}

func run(args []string) error {
	files, root, err := chdir(args)
	if err != nil {
		return err
	}
	t, err := openTerm()
	if err != nil {
		return err
	}
	defer t.close() // also restores the terminal after a panic

	e := newEd()
	e.w, e.h = t.size()
	for _, f := range files {
		e.open(f)
	}
	if root != "" {
		e.say("In %s", root)
	}
	e.cur = 0

	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGHUP)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	var pending []byte // input that is not a whole key yet
	var arrived time.Time
	for !e.quit {
		if e.redraw { // a command may have written on the screen
			t.prev, e.redraw = nil, false
		}
		rows, cx, cy := e.frame()
		t.draw(rows, cx, cy, e.osc)
		e.osc = ""
		var late <-chan time.Time
		if len(pending) > 0 {
			late = time.After(50 * time.Millisecond)
		}
		select {
		case b, ok := <-t.in:
			if !ok {
				return nil // the terminal is gone
			}
			pending, arrived = feed(e, append(pending, b...), false), time.Now()
		case <-late:
			// A long paste comes in pieces, so it gets more patience.
			if !bytes.HasPrefix(pending, pasteStart) || time.Since(arrived) > 2*time.Second {
				pending = feed(e, pending, true)
			}
		case done := <-e.results:
			e.tracked(done)
		case <-resized:
			e.w, e.h = t.size()
			t.prev = nil
		case <-tick.C:
			e.tick()
		case <-stop:
			return nil
		}
	}
	return nil
}

// feed hands the keys in b to the editor and returns what is left over.
func feed(e *Ed, b []byte, last bool) []byte {
	for len(b) > 0 && !e.quit {
		k, n := parse(b)
		if n == 0 {
			if !last {
				break
			}
			k, n = giveUp(b)
		}
		b = b[n:]
		e.key(k)
	}
	return b
}
