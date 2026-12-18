package main

import (
	"bytes"
	"cmp"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// job is a shell command that is running.
type job struct {
	name string
	cmd  *exec.Cmd
}

// stop ends the command and whatever it started.
func (j *job) stop() { syscall.Kill(-j.cmd.Process.Pid, syscall.SIGTERM) }

// capped keeps the first few megabytes of what is written to it.
type capped struct{ bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	c.Buffer.Write(p[:max(0, min(len(p), 4<<20-c.Len()))])
	return len(p), nil
}

func (c *capped) text() string {
	s := strings.ReplaceAll(c.String(), "\r\n", "\n")
	return strings.ReplaceAll(s, "\x00", "")
}

// start runs a shell command in the background and calls done from the event
// loop when it has finished. With merge, errOut is part of out, in the order
// it was printed.
func (e *Ed) start(command, stdin string, merge bool, done func(out, errOut string, err error)) {
	cmd := exec.Command("sh", "-c", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // so that stop reaches its children
	cmd.WaitDelay = time.Second
	out, errOut := &capped{}, &capped{}
	if merge {
		errOut = out
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), out, errOut
	if err := cmd.Start(); err != nil {
		e.say("%v", err)
		return
	}
	e.job = &job{command, cmd}
	go func() {
		err := cmd.Wait()
		e.results <- func() {
			e.job, e.redraw = nil, true
			done(out.text(), errOut.text(), err)
		}
	}()
}

// expand puts the current file's name where the command has a lone %.
func (e *Ed) expand(command string) string {
	name := e.doc().name()
	if strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./-") != "" {
		name = "'" + strings.ReplaceAll(name, "'", `'\''`) + "'"
	}
	words := strings.Split(command, " ")
	for i, w := range words {
		if w == "%" && e.doc().path != "" {
			words[i] = name
		}
	}
	return strings.Join(words, " ")
}

// completeWord completes the file name at the end of a command.
func completeWord(s string) (text, hint string) {
	i := strings.LastIndexByte(s, ' ') + 1
	text, hint = completePath(s[i:])
	return s[:i] + text, hint
}

const runLabel = "Run: "

func (e *Ed) runPrompt() {
	e.prompt = &prompt{label: runLabel, complete: completeWord, done: func(s string) {
		if h := e.history[runLabel]; s == "" && len(h) > 0 {
			s = h[len(h)-1] // Enter alone runs the last command again
		}
		if s != "" {
			e.run(s)
		}
	}}
}

// run shows what a command prints as a file of its own. A command that
// prints nothing only reports how it ended.
func (e *Ed) run(command string) {
	command = e.expand(command)
	e.start(command, "", true, func(out, _ string, err error) {
		if out == "" {
			e.say("%s: %v", command, cmp.Or(err, error(silent{})))
			return
		}
		text := "$ " + command + "\n" + out
		if err != nil {
			text = strings.TrimSuffix(text, "\n") + "\n[" + err.Error() + "]\n"
		}
		if !slices.Contains(e.docs, e.out) || e.out.path != "" {
			e.out, _ = loadDoc("")
			e.out.label = "[output]"
			e.docs = append(e.docs, e.out)
		}
		d := e.out
		d.buf = NewBuffer(text)
		d.pos, d.anchor, d.top, d.left, d.want = Pos{}, Pos{}, 0, 0, -1
		e.cur, e.hit = slices.Index(e.docs, d), 0
		places := 0
		for _, l := range d.buf.Lines[1:] {
			if _, _, _, ok := locate(l); ok {
				places++
			}
		}
		if places > 0 {
			e.say("%d to go to: F4 for the next, Enter for the one on the cursor's line", places)
		}
	})
}

type silent struct{}

func (silent) Error() string { return "done, printed nothing" }

// "file:12" or "file:12:5" at the start of a line, as compilers and grep -n
// print it.
var place = regexp.MustCompile(`^\s*(\S+?):(\d+)(?::(\d+))?`)

// locate finds the file a line of output is about: one with a line number,
// or else a file name alone or at the end of the line.
func locate(text string) (path string, line, col int, ok bool) {
	isFile := func(p string) bool {
		st, err := os.Stat(expandHome(p))
		return err == nil && st.Mode().IsRegular()
	}
	if m := place.FindStringSubmatch(text); m != nil && isFile(m[1]) {
		line, _ = strconv.Atoi(m[2])
		col, _ = strconv.Atoi(m[3])
		return m[1], line, col, true
	}
	if f := strings.Fields(text); len(f) > 0 && isFile(f[len(f)-1]) {
		return f[len(f)-1], 0, 0, true
	}
	return "", 0, 0, false
}

// visit goes to the place that line l of the output names, if it names one.
func (e *Ed) visit(l int) bool {
	out := e.out
	path, line, col, ok := locate(out.buf.Lines[l])
	if !ok {
		return false
	}
	e.hit = l
	out.to(Pos{l, 0}, false)
	out.jump = true
	e.openAt(path, line, col)
	e.say("%s", strings.TrimSpace(out.buf.Lines[l]))
	return true
}

// nextPlace goes to the next place in the output after the last one visited.
func (e *Ed) nextPlace(dir int) {
	if !slices.Contains(e.docs, e.out) {
		e.say("No output to go through: Ctrl+E runs a command")
		return
	}
	for l := e.hit + dir; l > 0 && l < len(e.out.buf.Lines); l += dir {
		if e.visit(l) {
			return
		}
	}
	e.say("No more places in the output")
}

// pipePrompt sends the selection, or the whole file without one, through a
// command and replaces it with what the command prints.
func (e *Ed) pipePrompt() {
	d := e.doc()
	e.prompt = &prompt{label: "Pipe through: ", complete: completeWord, done: func(s string) {
		if s == "" {
			return
		}
		from, to := d.sel()
		whole := from == to
		if whole {
			from, to = Pos{}, d.buf.End()
		}
		in := d.buf.Text(from, to)
		ended := strings.HasSuffix(in, "\n")
		if !ended { // commands expect whole lines
			in += "\n"
		}
		e.start(e.expand(s), in, false, func(out, errOut string, err error) {
			if err != nil {
				first, _, _ := strings.Cut(strings.TrimSpace(errOut), "\n")
				e.say("%s: %s", s, cmp.Or(first, err.Error()))
				return
			}
			if !ended {
				out = strings.TrimSuffix(out, "\n")
			}
			if whole {
				d.buf.Update(out, d.pos)
				d.anchor = d.pos
				d.clamp()
				return
			}
			d.buf.BreakMerge()
			d.replace(from, to, out)
			d.anchor = from
			d.buf.BreakMerge()
		})
	}}
}
