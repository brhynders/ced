# bare

A plain text editor for programming, the way it was done before IDEs: no syntax
colors, no language servers, no file tree, no built-in terminal, no mouse, no
settings file. It opens files by name, runs shell commands and goes to the
places they print. The shell's tools do the rest.

    cd bare
    go build -o bare .          # needs Go 1.27 or newer
    ./bare [-t width] [folder] [file[:line]...]

With a folder, bare works from there: commands run in it and file names start
from it. Without one, that is the folder bare was started in.

The screen is the text with line numbers, one status row (name, line,column) and
one row for questions and messages. Everything is drawn in the terminal's own
two colors, with reverse video for the selection and the status row.

## The workflow

There is one idea: **programs print places as `file:line`, and the editor goes
to them.** Compilers, `grep -n`, `go vet`, test failures and stack traces all
print that form. So the editor needs no knowledge of Go or of your project; it
only has to run a command and read what comes out. vi called this `:make` and
`:grep` with `:cn`, Emacs `M-x compile` with `next-error`.

Ctrl+E asks for a command, runs it with `sh` in that folder,
and shows what it printed as one more open file, `[output]`. F4 and Shift+F4
then walk through the places in it from wherever you are; Enter on a line of the
output goes to that one. Ctrl+T goes back to the file you came from. A command that prints nothing
only reports how it ended, so a clean build doesn't take you anywhere.

In the command, a lone `%` is the current file's name, Tab completes file names,
Up recalls earlier commands, and Enter alone runs the last one again. Esc stops
a command that is running.

| Instead of | Ctrl+E and |
|---|---|
| error squiggles | `go build ./...` or `go vet ./...`, then F4 through the errors |
| search in project | `grep -rn word .` or `git grep -n word` |
| go to definition | `git grep -n "func Name"`, or `git grep -nE "^(func\|type) .*Name"` |
| find references | `git grep -nw Name` (`-w`: whole words only) |
| fuzzy file finder | `rg --files \| fzf -f part` or `git ls-files \| grep part`, then Enter on a name |
| file tree | `ls`, `ls internal/`, `git ls-files` |
| test panel | `go test ./...`, `go test -run TestName .` |
| source control panel | `git status -s` (Enter opens a changed file), `git diff %`, `git log -5 %`, `git blame %` |
| documentation popup | `go doc strings.Cut` |

The edit loop is: change the code, Ctrl+S, Ctrl+E Enter (the build again), F4,
fix, F4, fix. Line numbers in the output go stale as you add and remove lines,
so run the command again when they stop fitting, or fix from the last error up.

Ctrl+\ is the other half: instead of the editor having a feature for everything,
text is sent through a program (vi's `!`). Select lines and pipe them through
`sort`, `sort -u`, `fmt -w 72` (rewrap a comment), `column -t` (align a table),
`tac`, `tr a-z A-Z`, `sed 's/old/new/'` (replace in the selection only), `jq .`,
or a script of your own that reads stdin and writes stdout. Without a selection
the whole file goes through, which makes `gofmt` the formatter. If the command
fails, nothing changes and its complaint is shown. One Ctrl+Z undoes it.

Left out on purpose: splits (Ctrl+T flips between two files) and a terminal.
Anything long-running or interactive, such as a server, a debugger or
`git commit`, belongs in another terminal tab.

When another program rewrites an open file (`gofmt -w`, `git checkout`), bare
reads it again within a second; Ctrl+Z brings the old text back. If the file has
unsaved changes it is left alone, and saving asks before overwriting.

`bare main.go:42` and Ctrl+O take `file:line` and `file:line:column` too, so a
place printed in the other tab can be pasted in.

## Keys

F1 shows this list inside.

| Key | |
|---|---|
| Ctrl+O | open a file; Tab completes the name |
| Ctrl+S | save |
| Ctrl+W | close |
| Ctrl+P | list the open files, `*` marks unsaved changes: Enter goes to one, Ctrl+S saves it, Ctrl+W closes it |
| Ctrl+PgUp, Ctrl+PgDn | previous, next open file |
| Ctrl+T | back to the file you were in before |
| Ctrl+Q | quit |
| Ctrl+E | run a shell command and show what it prints |
| F4, Shift+F4 | go to the next, previous `file:line` the command printed |
| Enter | in the output: go to the place on that line |
| Ctrl+\ | pipe the selection, or else the file, through a command |
| Ctrl+F | find as you type; lowercase matches any case |
| F3, Shift+F3 | next, previous |
| Ctrl+R | replace everywhere in the file; case always counts |
| Ctrl+G | go to a line |
| Ctrl+L | line numbers on, off |
| Shift+arrows | select |
| Ctrl+A | select everything |
| Ctrl+C, Ctrl+X, Ctrl+V | copy, cut, paste; without a selection, the line |
| Ctrl+Z, Ctrl+Y | undo, redo |
| Tab, Shift+Tab | indent, unindent the selected lines |
| Ctrl+Left, Ctrl+Right | by word; with Backspace or Delete, delete a word |
| Ctrl+Home, Ctrl+End | start, end of the file |

In the questions at the bottom, Up and Down recall earlier answers, Ctrl+V
pastes what was copied, and Esc cancels.

## What it does to files

Enter keeps the indentation of the line before. Tab types a tab, or spaces if
that is what most of the file uses. Windows line endings are kept. Saving makes
the folders of a new file if they are missing, adds the newline at the end of the
file if it is missing, and writes in place, so
permissions and links stay as they are.

Since the mouse is not used, the terminal's own selection and paste work as
anywhere else. Copying also goes to the system clipboard in terminals that
allow it (OSC 52).

## Code

    term.go    raw mode, reading keys, writing rows
    buffer.go  text and undo
    doc.go     an open file: cursor, typing, loading, saving
    find.go    find and replace
    run.go     shell commands, the places in their output, piping
    draw.go    the screen
    ed.go      commands and questions
    main.go    event loop

The only dependency is `golang.org/x/term`. `go test` covers key parsing,
editing, files, commands and drawing.
