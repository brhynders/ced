// Text storage: one contiguous byte array + a line-start index + undo history.
// Contiguous text keeps tree-sitter and search trivial; a gap buffer or piece
// table could replace it behind this API if huge files ever matter.
#pragma once
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef struct { size_t row, col; } Point; // col in bytes

typedef struct {
    size_t start, old_end, new_end;
    Point start_pt, old_end_pt, new_end_pt;
} Edit;

typedef struct {
    size_t pos, ndel, nins;
    char *del, *ins;
    size_t cursor; // cursor before the edit, restored on undo
    unsigned group;
} Undo;

typedef struct {
    char *data;
    size_t len, cap;
    size_t *lines; // byte offset of each line start; lines[0] == 0
    size_t nlines, caplines;

    Undo *undo;
    size_t nundo, capundo, undo_pos; // entries [0, undo_pos) are applied
    size_t saved_pos;                // undo_pos at last save, SIZE_MAX if unreachable
    unsigned group;
    int group_depth;
    bool can_merge;

    void (*on_edit)(void *ctx, const Edit *e);
    void *ctx;
} Buffer;

void buf_init(Buffer *b, const char *s, size_t n);
void buf_free(Buffer *b);

// Replace `ndel` bytes at `pos` with `ins`. Recorded for undo.
void buf_replace(Buffer *b, size_t pos, size_t ndel, const char *ins, size_t nins, size_t cursor);
void buf_begin(Buffer *b); // edits between begin/end undo as one step
void buf_end(Buffer *b);
void buf_break_merge(Buffer *b); // next keystroke starts a new undo step
bool buf_undo(Buffer *b, size_t *cursor);
bool buf_redo(Buffer *b, size_t *cursor);
bool buf_dirty(const Buffer *b);
void buf_mark_saved(Buffer *b);

size_t buf_line_of(const Buffer *b, size_t pos);
size_t buf_line_end(const Buffer *b, size_t line); // excludes the newline

// Decodes one code point, returning its byte length (>= 1 when n > 0).
// Invalid bytes decode as U+FFFD, length 1.
size_t u8_decode(const char *s, size_t n, uint32_t *cp);
size_t u8_encode(uint32_t cp, char out[4]);

void *xrealloc(void *p, size_t n); // aborts on OOM
char *xstrndup(const char *s, size_t n);
char *xstrdup(const char *s);
