// An open document: buffer + cursor/selection + file state + editing commands.
#pragma once
#include "buffer.h"
#include "syntax.h"
#include <time.h>

// The per-view part of a Doc. Doc holds the live copy for one view at a time.
typedef struct {
    size_t pos, anchor; // selection is between them; empty when equal
    int goal;           // remembered column for vertical moves, -1 when unset
    size_t top;         // first visible line
    int left;           // first visible column
    bool follow;        // scroll to the cursor on next draw
} ViewState;

typedef struct Doc Doc;
struct Doc {
    Buffer buf;
    const Lang *lang;
    Syntax *syn;  // NULL when not highlighted
    char *path;   // absolute, NULL for untitled
    bool crlf;          // restored on save; the buffer always holds \n
    bool use_tabs;
    int tabw;
    struct timespec mtime; // zero if never on disk
    void *owner;           // the view whose state is loaded below
    void (*edited)(Doc *d, const Edit *e); // lets other views adjust
    union { ViewState st; struct { size_t pos, anchor; int goal; size_t top; int left; bool follow; }; };
};

typedef enum {
    MV_LEFT, MV_RIGHT, MV_UP, MV_DOWN, MV_WORD_LEFT, MV_WORD_RIGHT,
    MV_HOME, MV_END, MV_PGUP, MV_PGDN, MV_TOP, MV_BOTTOM
} Move;

// A missing file opens as empty and is created on save. NULL path = untitled.
// Returns NULL and sets *err on failure.
Doc *doc_open(const char *path, const char **err);
void doc_free(Doc *d);
bool doc_save(Doc *d, const char **err);
void doc_set_path(Doc *d, const char *path); // NULL = untitled
bool doc_changed_on_disk(const Doc *d);
bool doc_reload(Doc *d, const char **err); // undoable
const char *doc_name(const Doc *d);

bool doc_sel(const Doc *d, size_t *a, size_t *b); // ordered; false if empty
void doc_move(Doc *d, Move m, bool extend, int page);
void doc_goto(Doc *d, size_t pos, bool extend);
int doc_col(const Doc *d, size_t pos);                  // display column
size_t doc_pos_at(const Doc *d, size_t line, int col);  // inverse of doc_col
void doc_select_word(Doc *d);

void doc_insert(Doc *d, const char *s, size_t n); // replaces the selection
void doc_type(Doc *d, uint32_t cp);
void doc_newline(Doc *d);
void doc_delete(Doc *d, Move m); // deletes the selection, or up to where m leads
void doc_indent(Doc *d);
void doc_dedent(Doc *d);
void doc_toggle_comment(Doc *d);
void doc_undo(Doc *d, bool redo);

// Smart-case search from `from`; wraps around. SIZE_MAX if not found.
size_t doc_find(const Doc *d, const char *q, size_t from, bool back);
bool doc_match_at(const Doc *d, const char *q, size_t qn, bool icase, size_t pos);
bool smart_icase(const char *q);
