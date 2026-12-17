# ced in C

The first version of ced, kept for reference. It is a small terminal IDE in C, modelled on [ttt](https://github.com/eugenioenko/ttt).

    make            # fetches pinned deps into vendor/ on first run; needs gcc 15+ or clang 19+
    ./ced [folder] [file[:line]...]
    make test       # buffer tests under ASan/UBSan
    make install    # to ~/.local/bin

Press F1 inside for keys.

| File | Role |
|---|---|
| `main.c` | App shell: commands, drawing, prompts, input, event loop |
| `pane.c` | Split tree and tabs |
| `vt.c` | Embedded terminals (libvterm on a pty) |
| `ui.c` | Theme, drawing primitives, border joining |
| `doc.c` | Open document: cursor, editing commands, load/save, search |
| `buffer.c` | Text storage, line index, undo |
| `syntax.c` | Tree-sitter parsing and highlighting, language table |
| `filetree.c` | Sidebar tree and file listing |
| `term.c` | termbox2 setup, paste, colors, clipboard |

To add a language: add its repo to `deps.sh`, its name to `GRAMMARS` (and `SCANNERS`
if it has a `scanner.c`) in the `Makefile`, and a row to `langs[]` in `syntax.c`.
