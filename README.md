# ced

A small terminal IDE: tabs, split panes with drag and drop, real terminals,
TextMate highlighting for 124 languages, folding, language servers, Emmet,
formatters, and search and replace across the project. Modelled on
[ttt](https://github.com/eugenioenko/ttt).

    git clone https://github.com/brhynders/ced
    cd ced/go
    go build -o ced .          # needs Go 1.27 or newer
    ./ced [folder] [file[:line]...]

Press F1 inside for the keys. It is developed on Linux (WSL).

F9 folds a block, Shift+F9 all of them. Alt+F formats. Brackets, quotes and HTML
tags close themselves.

## Languages

Highlighting uses the 124 grammars in textmate-go. Comments, brackets,
auto-closing, indentation and fold markers come from VS Code's
`language-configuration.json` format; 84 are built in
(`languages/languages.json`). Users can add
to or change all of this without touching code.

### Adding or changing a language

Press Alt+L and pick a language to change, or "New language..." to start one from
working files. Each language is a folder in `~/.config/ced/languages/`:

    ~/.config/ced/languages/odin/
      language.json                  the main file
      odin.tmLanguage.json           highlighting: a TextMate grammar
      language-configuration.json    comments, brackets, indentation, folding

```jsonc
// language.json: every key is optional
{
  "name": "Odin",
  "extensions": [".odin"],
  "filenames": [],                       // whole names, like Dockerfile
  "extends": "go",                       // start from a built-in language
  "grammar": "odin.tmLanguage.json",     // or a built-in scope like "source.go"
  "configuration": "language-configuration.json", // or the object itself
  "formatter": ["odinfmt", "-stdin"],    // stdin to stdout; false for none
  "lsp": { "command": ["ols"], "root": ["ols.json"] },
  "tabSize": 4,
  "useTabs": true
}
```

A folder named like a built-in language (`c`, `python`, `typescriptreact`...)
changes that one, and only in the keys it has. Both other files are in VS Code's
formats, so they can be copied from a VS Code extension. `lsp` can also be a list,
and can name built-in servers: `["gopls", "emmet"]`. Commands starting with `./`
run from the language's folder. Changes apply on save, and mistakes are shown in
the status bar. To share a language, share its folder; since it can name programs
to run, look at `language.json` before using someone else's.

## Language servers and Emmet

Servers found in PATH start by themselves when a matching file opens; the
status bar names them. Built in: gopls, clangd, rust-analyzer, typescript,
basedpyright/pyright/pylsp, ruff, html, css, json, emmet, bash, yaml, lua,
svelte, zls, taplo, terraform, ruby (`builtinServers` in `lsp.go`).

| Key | |
|---|---|
| Ctrl+Space | suggestions; Tab or Enter accepts, then Tab walks the snippet |
| Ctrl+K | type, documentation and problems at the cursor |
| F12 or Ctrl+click, Alt+, | definition, and back |
| Shift+F12 | references |
| F8, Shift+F8 | next, previous problem |
| Alt+A | quick fixes and refactorings |
| Alt+R | rename |

Emmet abbreviations (`ul>li*3`, `m10`) expand with Tab. Enter never expands
them unless you picked one with the arrow keys. Renaming leaves open files
unsaved, so undo works, and saves the files that aren't open.

Servers read and may build the project they run in, so set `"lsp": false` when
looking at code you don't trust.

## Formatting

Alt+F pipes the file through the first formatter that is installed: prettier
(the project's own `node_modules` copy first) for web languages, JSON, YAML and
Markdown, and goimports/gofmt, clang-format, ruff/black, rustfmt, shfmt, zig,
terraform. Without one, the language server formats. The result is one undo step.

With `"formatOnSave": true` this also happens on every save, including the ones
when closing a tab or quitting. If formatting fails, the file is saved as it is.

Pasted code moves to the indentation of its new place and takes over the file's
tabs or spaces. `"formatOnPaste": true` also lets the language server format the
pasted lines. One Ctrl+Z brings back the raw paste, a second one removes it.

## Searching the project

Alt+S (or Ctrl+F twice) searches every file as you type, unsaved edits included.
Enter or a click opens a result; F4 and Shift+F4 then step through the others,
and Alt+, goes back. Alt+C matches case, Alt+W whole words, Alt+R uses regular
expressions (Go syntax, one line at a time). Without Alt+C, a lowercase search
ignores case. In a Git repository ignored files are skipped, elsewhere only
`node_modules` and `__pycache__`. Binary files, links and files over 16 MB are
skipped too, and the list stops at 5000 lines.

Tab opens a second field for replacing. The list previews each change; Delete
skips a line and Shift+Delete a whole file. Enter then asks before replacing
everything that is listed, and Ctrl+Z in the panel undoes it. Files are saved,
except those that had unsaved edits before. With Alt+R, `$1` or `${name}`
insert groups, `$&` the whole match, `\n` and `\t` a line break and a tab.

## Scrolling

Shift+wheel, Alt+wheel or a sideways wheel scroll long lines. Both scrollbars
can be dragged. Between two panes the bar lies on the border: drag it along the
border to scroll, across it to resize. `"smoothScroll": true` glides line
by line instead of jumping three lines at a time.

## Files and terminals

Ctrl+click selects several items, Alt+click a range, and so does Shift+Up/Down.
Shift+click works too, but only in terminals that pass it on; Windows Terminal
keeps it for selecting text. Delete, dragging and the menu then act on all of them. Drag files
or folders onto a folder to move them (below the files means the project folder),
or onto a pane to open them. Esc drops the selection.

Right click in the sidebar (or press M) to create, rename or delete. Click
anywhere in it, also below the files, or press Ctrl+E to use its keys:
N new file, F new folder, E rename, D or Delete. One click opens a file and stays in
the sidebar; a double click or Enter goes on to the text. Names may contain folders, as in
`sub/dir/file.go`. Open tabs follow a rename. Deleting moves to the desktop's
trash (`~/.local/share/Trash`); where that is impossible, ced asks again before
deleting for good.

Ctrl+T hides and shows the panes that hold only terminals. Their programs keep
running.

## Settings

`~/.config/ced/settings.json`, comments allowed:

    {
      "tabSize": 4,            // when a file doesn't show its own style
      "autoClose": true,
      "formatOnSave": false,   // runs the project's own prettier if it has one
      "reindentOnPaste": true,
      "formatOnPaste": false,
      "smoothScroll": false,
      "theme": "my-theme.json", // a VS Code color theme, relative to ~/.config/ced
      "lsp": true,
      "servers": {             // change a built-in server, or add one
        "gopls": { "settings": { "gopls": { "staticcheck": true } } },
        "ruff": { "disabled": true },
        "mine": { "command": ["my-ls", "--stdio"], "languages": ["foo"], "root": ["foo.toml"] }
      },
      "formatters": { "lua": ["stylua", "--stdin-filepath", "{file}", "-"] }
    }

## Code map

All of this is in `go/`:

    buffer.go      text, edits, undo           pane.go      split tree
    doc.go         open files, saving          tree.go      file sidebar
    view.go        cursor, typing rules        terminal.go  shells (xterm-go)
    userlang.go    language folders           languages/     built-in rules, schema
    lang.go        rules and grammars          app.go       commands, panes, files
    highlight.go   incremental TextMate        draw.go      everything on screen
    search.go      project search             replace.go    replacing in the project
    scroll.go      scrolling, scrollbars
    select.go      sidebar selection, moving
    files.go       sidebar menu, trash         paste.go       indentation of pasted code
    lsp.go         language server client      assist.go    completion, rename...
    theme.go       colors                      input.go     keys and mouse
    fold/          folding                     format.go    external formatters

`go test ./...` includes a run of random keys, mouse events and resizes against
a fake screen.
The folder above it holds the first version, written in C with tree-sitter. It
is no longer developed; see [C-VERSION.md](C-VERSION.md).

`bare/` is a separate, much smaller editor without colors, language servers,
file tree or mouse, built around running shell commands; see
[bare/README.md](bare/README.md).

## License

[MIT](LICENSE). Code and data from other projects are listed in
[go/THIRD_PARTY.md](go/THIRD_PARTY.md).
