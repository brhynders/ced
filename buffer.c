#include "buffer.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

void *xrealloc(void *p, size_t n) {
    p = realloc(p, n ? n : 1);
    if (!p) abort();
    return p;
}

char *xstrndup(const char *s, size_t n) {
    char *r = xrealloc(NULL, n + 1);
    if (n) memcpy(r, s, n);
    r[n] = 0;
    return r;
}

char *xstrdup(const char *s) { return xstrndup(s, strlen(s)); }

static size_t count_newlines(const char *s, size_t n) {
    size_t c = 0;
    for (size_t i = 0; i < n; i++) c += s[i] == '\n';
    return c;
}

size_t buf_line_of(const Buffer *b, size_t pos) {
    size_t lo = 0, hi = b->nlines; // lines[lo] <= pos < lines[hi]
    while (hi - lo > 1) {
        size_t mid = lo + (hi - lo) / 2;
        if (b->lines[mid] <= pos) lo = mid;
        else hi = mid;
    }
    return lo;
}

size_t buf_line_end(const Buffer *b, size_t line) {
    return line + 1 < b->nlines ? b->lines[line + 1] - 1 : b->len;
}

static Point point_at(const Buffer *b, size_t pos) {
    size_t row = buf_line_of(b, pos);
    return (Point){row, pos - b->lines[row]};
}

// Edits text and line index without touching undo history.
static void apply(Buffer *b, size_t pos, size_t ndel, const char *ins, size_t nins) {
    Edit e = {.start = pos, .old_end = pos + ndel, .new_end = pos + nins};
    e.start_pt = point_at(b, pos);
    e.old_end_pt = point_at(b, pos + ndel);

    if (b->len - ndel + nins + 1 > b->cap) {
        b->cap = (b->len + nins + 1) * 3 / 2 + 64;
        b->data = xrealloc(b->data, b->cap);
    }
    memmove(b->data + pos + nins, b->data + pos + ndel, b->len - pos - ndel);
    if (nins) memcpy(b->data + pos, ins, nins);
    b->len = b->len - ndel + nins;
    b->data[b->len] = 0;

    // Line starts in (pos, pos+ndel] vanish; each inserted newline adds one.
    size_t first = e.start_pt.row + 1, old_next = e.old_end_pt.row + 1;
    size_t added = count_newlines(ins, nins);
    size_t tail = b->nlines - old_next;
    if (first + added + tail > b->caplines) {
        b->caplines = (first + added + tail) * 3 / 2 + 16;
        b->lines = xrealloc(b->lines, b->caplines * sizeof *b->lines);
    }
    memmove(b->lines + first + added, b->lines + old_next, tail * sizeof *b->lines);
    for (size_t i = 0, l = first; i < nins; i++)
        if (ins[i] == '\n') b->lines[l++] = pos + i + 1;
    b->nlines = first + added + tail;
    for (size_t l = first + added; l < b->nlines; l++) b->lines[l] += nins - ndel;

    e.new_end_pt = point_at(b, pos + nins);
    if (b->on_edit) b->on_edit(b->ctx, &e);
}

void buf_init(Buffer *b, const char *s, size_t n) {
    *b = (Buffer){0};
    b->lines = xrealloc(NULL, 16 * sizeof *b->lines);
    b->caplines = 16;
    b->lines[0] = 0;
    b->nlines = 1;
    apply(b, 0, 0, s, n);
}

static void undo_drop(Buffer *b, size_t from) {
    for (size_t i = from; i < b->nundo; i++) {
        free(b->undo[i].del);
        free(b->undo[i].ins);
    }
    b->nundo = from;
}

void buf_free(Buffer *b) {
    undo_drop(b, 0);
    free(b->undo);
    free(b->lines);
    free(b->data);
    *b = (Buffer){0};
}

// Folds consecutive typing / backspacing into the previous undo entry.
static bool try_merge(Buffer *b, size_t pos, size_t ndel, const char *ins, size_t nins) {
    if (!b->can_merge || b->group_depth || !b->undo_pos || b->saved_pos == b->undo_pos) return false;
    Undo *u = &b->undo[b->undo_pos - 1];
    if (!ndel && nins && u->nins && pos == u->pos + u->nins && !memchr(ins, '\n', nins)) {
        char prev = u->ins[u->nins - 1];
        if (prev == '\n' || (prev == ' ' && ins[0] != ' ')) return false; // one step per word
        u->ins = xrealloc(u->ins, u->nins + nins + 1);
        memcpy(u->ins + u->nins, ins, nins);
        u->nins += nins;
        return true;
    }
    if (ndel && !nins && u->ndel && !u->nins && pos + ndel == u->pos) {
        u->del = xrealloc(u->del, u->ndel + ndel + 1);
        memmove(u->del + ndel, u->del, u->ndel);
        memcpy(u->del, b->data + pos, ndel);
        u->ndel += ndel;
        u->pos = pos;
        return true;
    }
    return false;
}

void buf_replace(Buffer *b, size_t pos, size_t ndel, const char *ins, size_t nins, size_t cursor) {
    if (!ndel && !nins) return;
    if (b->undo_pos < b->nundo) { // a new edit discards the redo branch
        undo_drop(b, b->undo_pos);
        if (b->saved_pos != SIZE_MAX && b->saved_pos > b->undo_pos) b->saved_pos = SIZE_MAX;
    }
    if (!try_merge(b, pos, ndel, ins, nins)) {
        if (b->nundo == b->capundo) {
            b->capundo = b->capundo * 2 + 32;
            b->undo = xrealloc(b->undo, b->capundo * sizeof *b->undo);
        }
        if (!b->group_depth) b->group++;
        b->undo[b->nundo++] = (Undo){
            .pos = pos, .ndel = ndel, .nins = nins,
            .del = xstrndup(b->data + pos, ndel), .ins = xstrndup(ins, nins),
            .cursor = cursor, .group = b->group,
        };
        b->undo_pos = b->nundo;
    }
    b->can_merge = true;
    apply(b, pos, ndel, ins, nins);
}

void buf_begin(Buffer *b) {
    if (!b->group_depth++) b->group++;
}

void buf_end(Buffer *b) {
    if (!--b->group_depth) b->can_merge = false;
}

void buf_break_merge(Buffer *b) { b->can_merge = false; }

bool buf_undo(Buffer *b, size_t *cursor) {
    if (!b->undo_pos) return false;
    unsigned g = b->undo[b->undo_pos - 1].group;
    while (b->undo_pos && b->undo[b->undo_pos - 1].group == g) {
        Undo *u = &b->undo[--b->undo_pos];
        apply(b, u->pos, u->nins, u->del, u->ndel);
        *cursor = u->cursor;
    }
    b->can_merge = false;
    return true;
}

bool buf_redo(Buffer *b, size_t *cursor) {
    if (b->undo_pos == b->nundo) return false;
    unsigned g = b->undo[b->undo_pos].group;
    while (b->undo_pos < b->nundo && b->undo[b->undo_pos].group == g) {
        Undo *u = &b->undo[b->undo_pos++];
        apply(b, u->pos, u->ndel, u->ins, u->nins);
        *cursor = u->pos + u->nins;
    }
    b->can_merge = false;
    return true;
}

bool buf_dirty(const Buffer *b) { return b->undo_pos != b->saved_pos; }

void buf_mark_saved(Buffer *b) {
    b->saved_pos = b->undo_pos;
    b->can_merge = false;
}

size_t u8_decode(const char *str, size_t n, uint32_t *cp) {
    const unsigned char *s = (const unsigned char *)str;
    static const uint32_t min[] = {0, 0, 0x80, 0x800, 0x10000};
    size_t len = s[0] < 0x80 ? 1 : (s[0] & 0xe0) == 0xc0 ? 2 : (s[0] & 0xf0) == 0xe0 ? 3 : (s[0] & 0xf8) == 0xf0 ? 4 : 0;
    if (len == 1) { *cp = s[0]; return 1; }
    if (len && len <= n) {
        uint32_t c = s[0] & (0x7f >> len);
        size_t i = 1;
        for (; i < len && (s[i] & 0xc0) == 0x80; i++) c = c << 6 | (s[i] & 0x3f);
        if (i == len && c >= min[len] && c <= 0x10ffff && (c < 0xd800 || c > 0xdfff)) { *cp = c; return len; }
    }
    *cp = 0xfffd;
    return 1;
}

size_t u8_encode(uint32_t c, char o[4]) {
    if (c < 0x80) { o[0] = c; return 1; }
    if (c < 0x800) { o[0] = 0xc0 | c >> 6; o[1] = 0x80 | (c & 0x3f); return 2; }
    if (c < 0x10000) { o[0] = 0xe0 | c >> 12; o[1] = 0x80 | (c >> 6 & 0x3f); o[2] = 0x80 | (c & 0x3f); return 3; }
    o[0] = 0xf0 | c >> 18; o[1] = 0x80 | (c >> 12 & 0x3f); o[2] = 0x80 | (c >> 6 & 0x3f); o[3] = 0x80 | (c & 0x3f);
    return 4;
}
