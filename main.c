// ced: a small terminal IDE. This file is the app shell: panes, commands, input.
#include "doc.h"
#include "filetree.h"
#include "pane.h"
#include "ui.h"
#include "vt.h"
#include <ctype.h>
#include <poll.h>
#include <signal.h>
#include <stdarg.h>
#include <sys/stat.h>
#include <time.h>

#define TAB_MAX_NAME 24
#define FRAME_MS 15 // redraw limit while terminals stream output

// --- State ----------------------------------------------------------------

typedef enum {
    M_NONE, M_FIND, M_GOTO, M_SAVEAS, M_OPEN, // text prompts: M_FIND..M_OPEN
    M_CLOSE, M_QUIT, M_OVERWRITE, M_KILL, M_QUIT_BUSY, M_HELP
} Mode;

typedef struct { const char *path; int score; } Hit;

static struct {
    char *root;
    Pane *panes, *focus;
    Pane *last_edit; // where files open while a terminal has focus; may be NULL
    Tree tree;
    size_t tree_sel, tree_top;
    int sidebar_w;
    bool sidebar, tree_focus, quit;

    Mode mode;
    char input[1024];
    size_t ninput;
    size_t find_origin;
    char last_find[1024]; // for F3 after the find bar closes
    bool close_after_save;
    char *pending_path; // save-as target awaiting overwrite confirmation

    char **files; // quick open
    size_t nfiles;
    Hit *hits;
    size_t nhits, hit_sel;

    char *clip;
    size_t nclip;
    char msg[256];

    // What the held mouse button is doing:
    enum { GRAB_NONE, GRAB_TEXT, GRAB_TERM, GRAB_DIVIDER, GRAB_SIDEBAR, GRAB_TAB, GRAB_FILE } grab;
    Pane *grab_pane; // TEXT, TERM, TAB: the pane; DIVIDER: the split
    char *grab_file;
    bool dragging; // TAB, FILE: moved far enough to be a drag
    int mx, my, press_x, press_y;
    struct timespec last_click;
} app;

static volatile sig_atomic_t terminated;
static void on_signal(int s) { (void)s; terminated = 1; }

static void say(const char *fmt, ...) {
    va_list ap;
    va_start(ap, fmt);
    vsnprintf(app.msg, sizeof app.msg, fmt, ap);
    va_end(ap);
}

static const char *rel_path(const char *p) {
    size_t n = strlen(app.root);
    return !strncmp(p, app.root, n) && p[n] == '/' ? p + n + 1 : p;
}

// --- Views ----------------------------------------------------------------

#define EACH_PANE(p) for (Pane *p = pane_first(app.panes); p; p = pane_next(p))
#define EACH_VIEW(p, i) EACH_PANE(p) for (size_t i = 0; i < p->n; i++)

static View *active_view(const Pane *p) { return p->n ? p->tabs[p->active] : NULL; }

// Loads a view's cursor and scroll into its document. NULL for terminals.
static Doc *bind(View *v) {
    if (!v || !v->doc) return NULL;
    Doc *d = v->doc;
    if (d->owner != v) {
        if (d->owner) ((View *)d->owner)->st = d->st;
        d->st = v->st;
        d->owner = v;
    }
    return d;
}

static Doc *cur(void) { return bind(active_view(app.focus)); }
static Vt *cur_term(void) {
    View *v = active_view(app.focus);
    return v ? v->term : NULL;
}

// Keeps the cursors of a document's other views on the same text.
static void on_doc_edit(Doc *d, const Edit *e) {
    EACH_VIEW(p, i) {
        View *v = p->tabs[i];
        if (v->doc != d || d->owner == v) continue;
        size_t *pts[] = {&v->st.pos, &v->st.anchor};
        for (int k = 0; k < 2; k++) {
            if (*pts[k] >= e->old_end) *pts[k] += e->new_end - e->old_end;
            else if (*pts[k] > e->start) *pts[k] = e->start;
        }
        if (e->old_end_pt.row <= v->st.top) v->st.top += e->new_end_pt.row - e->old_end_pt.row;
        else if (e->start_pt.row < v->st.top) v->st.top = e->start_pt.row;
    }
}

static size_t doc_views(const Doc *d) {
    size_t n = 0;
    EACH_VIEW(p, i) n += p->tabs[i]->doc == d;
    return n;
}

static const char *view_name(const View *v) { return v->doc ? doc_name(v->doc) : vt_name(v->term); }

static View *view_new(Doc *d, Vt *t) {
    View *v = xrealloc(NULL, sizeof *v);
    *v = (View){.doc = d, .term = t};
    if (d) { v->st = d->st; d->edited = on_doc_edit; }
    return v;
}

static void view_free(View *v) { // after it has left its pane
    if (v->doc && v->doc->owner == v) v->doc->owner = NULL;
    if (v->doc && !doc_views(v->doc)) doc_free(v->doc);
    if (v->term) vt_close(v->term);
    free(v);
}

// --- Layout ---------------------------------------------------------------
// Each pane: 3 rows of tab strip, content, bottom border. The last screen row
// is the status bar. Panes side by side or stacked share a border line.

static int W(void) { return tb_width(); }
static int H(void) { return tb_height(); }
static int edge(void) { // the sidebar's right border, which is the panes' left one; 0 = hidden
    int max = W() - 24;
    return !app.sidebar || max < 12 ? 0 : app.sidebar_w < max ? app.sidebar_w : max;
}
static int tree_rows(void) { return H() - 5 > 1 ? H() - 5 : 1; }
static int rows(const Pane *p) { return p->y1 - p->y0 > 4 ? p->y1 - p->y0 - 3 : 1; }
static int cols(const Pane *p) { return p->x1 - p->x0 > 2 ? p->x1 - p->x0 - 1 : 1; }
static int gutter(const Doc *d) {
    int n = 3;
    for (size_t l = d->buf.nlines; l >= 1000; l /= 10) n++;
    return n + 2;
}
static int text_x(const Pane *p, const Doc *d) { return p->x0 + 1 + gutter(d); }
static int text_w(const Pane *p, const Doc *d) {
    int w = p->x1 - text_x(p, d);
    return w > 1 ? w : 1;
}
static void relayout(void) { pane_layout(app.panes, edge(), 0, W() - 1, H() - 2); }

// --- Drawing --------------------------------------------------------------

static int tab_width(const View *v) { // borders + " name x "
    int n = str_width(view_name(v));
    return (n < TAB_MAX_NAME ? n : TAB_MAX_NAME) + 6;
}

// Start column of tab i, or -1 when it is scrolled out of the strip.
static int tab_x(const Pane *p, size_t i) {
    if (i < p->first_tab) return -1;
    int x = p->x0 + 1;
    for (size_t k = p->first_tab; k < i; k++) x += tab_width(p->tabs[k]);
    return x + tab_width(p->tabs[i]) <= p->x1 || i == p->first_tab ? x : -1;
}

static int tab_end(const Pane *p, size_t i) { // last column
    int e = tab_x(p, i) + tab_width(p->tabs[i]) - 1;
    return e < p->x1 ? e : p->x1 - 1;
}

// Column of the "+" after a terminal pane's last tab, or -1.
static int plus_x(const Pane *p) {
    const View *v = active_view(p);
    if (!v || !v->term || tab_x(p, p->n - 1) < 0) return -1;
    int x = tab_end(p, p->n - 1) + 2;
    return x < p->x1 - 1 ? x : -1;
}

static void pane_lines(Pane *p) {
    int strip = p->y0 + 2, side = p->y0 ? p->y0 : strip; // top-row panes leave the strip open
    line_v(p->x0, side, p->y1);
    line_v(p->x1, side, p->y1);
    line_h(p->x0, p->x1, p->y1);
    if (!p->n) { line_h(p->x0, p->x1, strip); return; }
    if (p->active < p->first_tab) p->first_tab = p->active;
    while (tab_x(p, p->active) < 0) p->first_tab++;
    int a = tab_x(p, p->active), b = tab_end(p, p->active); // the active tab opens into its pane
    line_h(p->x0, a, strip);
    line_h(b, p->x1, strip);
    line_h(a, b, p->y0);
    line_v(a, p->y0, strip);
    line_v(b, p->y0, strip);
}

static void pane_tabs(const Pane *p) {
    int y = p->y0 + 1;
    uintattr_t bg = col[C_BG];
    for (size_t i = p->first_tab; i < p->n; i++) {
        const View *v = p->tabs[i];
        int x = tab_x(p, i);
        if (x < 0) { put(p->x1 - 1, y, 0x00bb, col[C_DIM], bg); break; }
        int max = tab_end(p, i) - x - 4;
        bool on = i == p->active, hot = on && p == app.focus && !app.tree_focus;
        bool dirty = v->doc && buf_dirty(&v->doc->buf);
        text(x + 2, y, max < TAB_MAX_NAME ? max : TAB_MAX_NAME, view_name(v),
             hot ? col[C_ACCENT] | TB_BOLD : on ? col[C_FG] : col[C_DIM], bg);
        put(tab_end(p, i) - 2, y, dirty ? 0x25cf : 0x2715, dirty ? col[C_WARN] : col[C_DIM], bg);
    }
    if (p->first_tab) put(p->x0, y, 0x00ab, col[C_DIM], bg);
    if (plus_x(p) >= 0) put(plus_x(p), y, '+', col[C_DIM], bg);
}

static void draw_tree(void) {
    int e = edge(), h = tree_rows();
    if (!e) return;
    text(2, 1, e - 3, "Explorer", app.tree_focus ? col[C_ACCENT] | TB_BOLD : col[C_FG], col[C_BG]);
    if (app.tree_sel >= app.tree.n) app.tree_sel = app.tree.n - 1;
    if (app.tree_top + h > app.tree.n) app.tree_top = app.tree.n > (size_t)h ? app.tree.n - h : 0;
    const View *v = active_view(app.focus);
    const char *open_path = v && v->doc ? v->doc->path : NULL;
    for (int y = 0; y < h && app.tree_top + y < app.tree.n; y++) {
        size_t i = app.tree_top + y;
        const Node *nd = &app.tree.nodes[i];
        bool open_doc = open_path && !strcmp(open_path, nd->path);
        uintattr_t bg = i == app.tree_sel && app.tree_focus ? col[C_SEL] : open_doc ? col[C_LINE] : col[C_BG];
        fill(1, 3 + y, e - 1, bg);
        int x = 1 + nd->depth * 2;
        if (x > e - 6) x = e - 6;
        if (nd->is_dir) put(x, 3 + y, nd->open ? 0x2304 : 0x203a, col[C_DIM], bg);
        text(x + 2, 3 + y, e - x - 2, nd->name, open_doc ? col[C_ACCENT] : nd->is_dir ? col[C_DIR] : col[C_FG], bg);
    }
}

static void tree_show_sel(void) {
    size_t h = tree_rows();
    if (app.tree_sel < app.tree_top) app.tree_top = app.tree_sel;
    if (app.tree_sel >= app.tree_top + h) app.tree_top = app.tree_sel - h + 1;
}

static void scroll_to_cursor(const Pane *p, Doc *d) {
    size_t line = buf_line_of(&d->buf, d->pos), h = rows(p);
    if (d->follow) {
        size_t m = h > 8 ? 3 : 0; // context lines kept around the cursor
        if (line < d->top + m) d->top = line > m ? line - m : 0;
        if (line + m >= d->top + h) d->top = line + m + 1 - h;
        int c = doc_col(d, d->pos), w = text_w(p, d);
        if (c < d->left) d->left = c > 8 ? c - 8 : 0;
        if (c >= d->left + w) d->left = c - w + 1 + (w > 16 ? 8 : 0);
        d->follow = false;
    }
    if (d->top >= d->buf.nlines) d->top = d->buf.nlines - 1;
}

static void draw_editor(const Pane *pn, Doc *d) {
    scroll_to_cursor(pn, d);
    const Buffer *b = &d->buf;
    int h = rows(pn), tx = text_x(pn, d), tw = text_w(pn, d), gw = gutter(d);
    size_t last = d->top + h < b->nlines ? d->top + h : b->nlines;
    size_t from = b->lines[d->top], to = buf_line_end(b, last - 1);
    size_t sa, sb, cline = buf_line_of(b, d->pos);
    bool sel = doc_sel(d, &sa, &sb);

    static uint8_t *styles;
    static size_t cap;
    if (to - from > cap) styles = xrealloc(styles, cap = to - from);
    if (to > from) {
        if (d->syn) syn_highlight(d->syn, b, from, to, styles);
        else memset(styles, ST_NONE, to - from);
    }

    const char *q = app.mode == M_FIND && pn == app.focus ? app.input : "";
    size_t qn = strlen(q);
    bool icase = smart_icase(q);

    for (size_t l = d->top; l < last; l++) {
        int y = pn->y0 + 3 + (int)(l - d->top);
        uintattr_t lbg = l == cline && !sel && pn == app.focus ? col[C_LINE] : col[C_BG];
        fill(pn->x0 + 1, y, cols(pn), lbg);
        char num[24];
        int nw = snprintf(num, sizeof num, "%zu", l + 1);
        text(pn->x0 + 1 + gw - 2 - nw, y, nw, num, l == cline ? col[C_FG] : col[C_DIM], lbg);

        size_t p = b->lines[l], end = buf_line_end(b, l), match_end = 0;
        int c = 0, prev_x = -1;
        while (p < end && c < d->left + tw) {
            uint32_t cp;
            size_t n = u8_decode(b->data + p, end - p, &cp);
            int w = term_cpwidth(cp, c, d->tabw), x = tx + c - d->left;
            if (qn && p >= match_end && doc_match_at(d, q, qn, icase, p)) match_end = p + qn;
            uintattr_t bg = sel && p >= sa && p < sb ? col[C_SEL] : p < match_end ? col[C_MATCH] : lbg;
            uintattr_t fg = syn_col[styles[p - from]];
            if (cp == '\t') {
                for (int i = 0; i < w; i++)
                    if (c + i >= d->left && x + i < tx + tw) put(x + i, y, ' ', fg, bg);
            } else if (!w) {
                if (prev_x >= 0) tb_extend_cell(prev_x, y, cp);
            } else if (c >= d->left && x + w <= tx + tw) {
                bool ctl = cp < 0x20 || (cp >= 0x7f && cp < 0xa0);
                put(x, y, ctl ? 0x00b7 : cp, ctl ? col[C_WARN] : fg, bg);
                prev_x = x;
            }
            p += n;
            c += w;
        }
        // Show that a selection includes the line break.
        if (sel && end >= sa && end < sb && p == end && c >= d->left && c < d->left + tw)
            put(tx + c - d->left, y, ' ', col[C_FG], col[C_SEL]);
    }

    int cx = doc_col(d, d->pos) - d->left;
    if (pn == app.focus && !app.tree_focus && app.mode == M_NONE && cline >= d->top && cline < last && cx >= 0 && cx < tw)
        tb_set_cursor(tx + cx, pn->y0 + 3 + (int)(cline - d->top));
}

static const char *const help[] = {
    "Ctrl+P  open file      Ctrl+S  save           Ctrl+W  close tab",
    "Ctrl+N  new file       Ctrl+Q  quit           Ctrl+B  toggle sidebar",
    "Ctrl+F  find           F3      find next      Ctrl+G  go to line",
    "Ctrl+Z  undo           Ctrl+Y  redo           Ctrl+/  toggle comment",
    "Ctrl+X  cut            Ctrl+C  copy           Ctrl+V  paste",
    "Ctrl+A  select all     Tab     indent         S-Tab   dedent",
    "Ctrl+E  focus files    Ctrl+PgUp/PgDn  switch tab",
    "Shift+arrows  select   Ctrl+arrows  by word   F1  this help",
    "",
    "Ctrl+T  terminal / back to editor             F2  new terminal",
    "Ctrl+\\  split right    Ctrl+]  split down     Ctrl+O  next pane",
    "Alt+arrows  move between panes",
    "Drag tabs or files onto a pane or its edges; drag borders to resize.",
    "In terminals only Ctrl+T, Ctrl+Q, F2, Alt+arrows, Ctrl+PgUp/PgDn and",
    "Shift+PgUp/PgDn (history) are ced's; close one with exit or its x.",
};
#define NHELP (int)(sizeof help / sizeof *help)

static void draw_quick_open(void) {
    int w = W() - 4 < 76 ? W() - 4 : 76, n = H() - 9 < 14 ? H() - 9 : 14;
    if (w < 10 || n < 1) return;
    int x = (W() - w) / 2, y = 2;
    draw_box(x, y, w, n + 4);
    int cx = text(x + 2, y + 1, w - 5, app.input, col[C_FG], col[C_PANEL]);
    if (!app.ninput) text(x + 2, y + 1, w - 5, "Type to find a file", col[C_DIM], col[C_PANEL]);
    tb_set_cursor(cx, y + 1);
    for (int i = 1; i < w - 1; i++) put(x + i, y + 2, 0x2500, col[C_BORDER], col[C_PANEL]);
    size_t top = app.hit_sel >= (size_t)n ? app.hit_sel - n + 1 : 0;
    for (int i = 0; i < n && top + i < app.nhits; i++) {
        bool on = top + i == app.hit_sel;
        uintattr_t bg = on ? col[C_SEL] : col[C_PANEL];
        fill(x + 1, y + 3 + i, w - 2, bg);
        text(x + 2, y + 3 + i, w - 4, app.hits[top + i].path, col[C_FG], bg);
    }
    if (!app.nhits) text(x + 2, y + 3, w - 4, "No matching files", col[C_DIM], col[C_PANEL]);
}

static void draw_prompt(const char *label, bool input) {
    int y = H() - 1;
    fill(0, y, W(), col[C_PANEL]);
    int x = text(1, y, W() - 2, label, col[C_WARN], col[C_PANEL]);
    if (!input) return;
    x = text(x + 1, y, W() - x - 24, app.input, col[C_FG], col[C_PANEL]);
    tb_set_cursor(x, y);
    const Doc *d = cur();
    if (app.mode != M_FIND || !app.ninput || !d) return;
    size_t total = 0, at = 0, a, b;
    bool ic = smart_icase(app.input);
    doc_sel(d, &a, &b);
    for (size_t p = 0; p + app.ninput <= d->buf.len;) {
        if (!doc_match_at(d, app.input, app.ninput, ic, p)) { p++; continue; }
        total++;
        if (p <= a) at = total;
        p += app.ninput;
    }
    char s[64];
    snprintf(s, sizeof s, total ? "%zu of %zu" : "No matches", at, total);
    text(x + 2, y, 22, s, col[C_DIM], col[C_PANEL]);
}

static void draw_status(void) {
    const Doc *d = cur();
    char s[512];
    switch (app.mode) {
    case M_FIND: draw_prompt("Find:", true); return;
    case M_GOTO: draw_prompt("Go to line:", true); return;
    case M_SAVEAS: draw_prompt("Save as:", true); return;
    case M_CLOSE:
        snprintf(s, sizeof s, "Save changes to %s?  [s]ave  [d]iscard  [Esc] cancel", doc_name(d));
        draw_prompt(s, false);
        return;
    case M_QUIT: draw_prompt("There are unsaved changes.  [s]ave all  [d]iscard all  [Esc] cancel", false); return;
    case M_OVERWRITE:
        if (app.pending_path) snprintf(s, sizeof s, "%s already exists.  [o]verwrite  [Esc] cancel", rel_path(app.pending_path));
        else snprintf(s, sizeof s, "%s changed on disk.  [o]verwrite  [r]eload  [Esc] cancel", doc_name(d));
        draw_prompt(s, false);
        return;
    case M_KILL:
        snprintf(s, sizeof s, "%s is still running.  [k]ill  [Esc] cancel", vt_name(cur_term()));
        draw_prompt(s, false);
        return;
    case M_QUIT_BUSY: draw_prompt("Programs are still running in terminals.  [q]uit anyway  [Esc] cancel", false); return;
    default: break;
    }
    int y = H() - 1, right = W() - 1;
    if (d) {
        size_t a, b, l = buf_line_of(&d->buf, d->pos);
        char sel[48] = "", ind[24];
        if (doc_sel(d, &a, &b)) snprintf(sel, sizeof sel, "%zu selected   ", b - a);
        if (d->use_tabs) snprintf(ind, sizeof ind, "Tabs");
        else snprintf(ind, sizeof ind, "Spaces: %d", d->tabw);
        snprintf(s, sizeof s, "%sLn %zu, Col %d   %s   %s   %s", sel, l + 1, doc_col(d, d->pos) + 1, ind,
                 d->crlf ? "CRLF" : "LF", lang_name(d->lang));
        right -= str_width(s);
        if (right > 0) text(right, y, W() - right, s, col[C_DIM], col[C_BG]);
    }
    const char *left = *app.msg ? app.msg : d && d->path ? rel_path(d->path) : cur_term() ? "Ctrl+T editor   Alt+arrows move" : "F1 help";
    if (right > 4) text(1, y, right - 3, left, *app.msg ? col[C_WARN] : col[C_DIM], col[C_BG]);
}

// Where a dragged tab or file would land.
typedef enum { Z_NONE, Z_TAB, Z_CENTER, Z_SPLIT } Zone;
typedef struct { Zone zone; Pane *p; size_t index; Side side; } Drop;

static Drop drop_at(int x, int y) {
    Drop r = {.p = y < H() - 1 && x >= edge() ? pane_at(app.panes, x, y) : NULL};
    Pane *p = r.p;
    if (!p) return r;
    if (y <= p->y0 + 2) {
        r.zone = Z_TAB;
        r.index = p->n;
        for (size_t i = p->first_tab; i < p->n && tab_x(p, i) >= 0; i++)
            if (x < tab_x(p, i) + tab_width(p->tabs[i]) / 2) { r.index = i; break; }
        return r;
    }
    // The nearest edge wins if the pointer is within a quarter of it.
    double w = p->x1 - p->x0, h = p->y1 - p->y0 - 2;
    double dist[] = {(x - p->x0) / w, (p->x1 - x) / w, (y - p->y0 - 2) / h, (p->y1 - y) / h}, best = 0.25;
    r.zone = Z_CENTER;
    for (int s = SIDE_LEFT; s <= SIDE_BOTTOM; s++) {
        bool fits = s <= SIDE_RIGHT ? w >= 24 : h >= 8;
        if (fits && dist[s] < best) { best = dist[s]; r.zone = Z_SPLIT; r.side = s; }
    }
    return r;
}

static void draw_drag(void) {
    Drop d = drop_at(app.mx, app.my);
    if (d.zone == Z_TAB) {
        int x = d.index < d.p->n ? tab_x(d.p, d.index) : d.p->n && tab_x(d.p, d.p->n - 1) >= 0 ? tab_end(d.p, d.p->n - 1) + 1 : d.p->x0 + 1;
        put(x < d.p->x1 ? x : d.p->x1 - 1, d.p->y0 + 1, 0x2503, col[C_ACCENT] | TB_BOLD, col[C_BG]);
    } else if (d.zone) {
        int x0 = d.p->x0 + 1, x1 = d.p->x1 - 1, y0 = d.p->y0 + 3, y1 = d.p->y1 - 1;
        if (d.zone == Z_SPLIT) {
            if (d.side == SIDE_LEFT) x1 = (x0 + x1) / 2;
            if (d.side == SIDE_RIGHT) x0 = (x0 + x1) / 2 + 1;
            if (d.side == SIDE_TOP) y1 = (y0 + y1) / 2;
            if (d.side == SIDE_BOTTOM) y0 = (y0 + y1) / 2 + 1;
        }
        tint(x0, y0, x1, y1, col[C_DROP]);
    }
    const char *name = app.grab == GRAB_TAB ? view_name(active_view(app.grab_pane)) : strrchr(app.grab_file, '/') + 1;
    char s[64];
    snprintf(s, sizeof s, " %.40s ", name);
    text(app.mx + 1, app.my + 1 < H() ? app.my + 1 : app.my, W(), s, col[C_BG], col[C_ACCENT]);
    tb_hide_cursor();
}

static void draw(void) {
    tb_set_clear_attrs(col[C_FG], col[C_BG]);
    tb_clear();
    tb_hide_cursor();
    if (W() < 24 || H() < 8) {
        text(0, 0, W(), "Window too small", col[C_FG], col[C_BG]);
        tb_present();
        return;
    }
    relayout();
    if (!edge()) app.tree_focus = false;
    EACH_PANE(p) {
        View *v = active_view(p);
        if (v && v->doc) draw_editor(p, bind(v));
        else if (v) {
            vt_resize(v->term, rows(p), cols(p));
            vt_draw(v->term, p->x0 + 1, p->y0 + 3, p == app.focus && !app.tree_focus && app.mode == M_NONE,
                    col[C_FG], col[C_BG], col[C_SEL]);
        } else {
            static const char *const lines[] = {"ced", "", "Ctrl+P  open file", "Ctrl+N  new file", "Ctrl+T  terminal", "F1      all keys", "Ctrl+Q  quit"};
            for (int i = 0; i < 7 && i < rows(p); i++)
                text((p->x0 + p->x1) / 2 - 8, p->y0 + 3 + (rows(p) > 12 ? rows(p) / 3 : 0) + i, 17, lines[i], i ? col[C_DIM] : col[C_ACCENT] | TB_BOLD, col[C_BG]);
        }
    }
    draw_tree();
    lines_begin();
    int e = edge();
    if (e) {
        line_h(0, e, 0);
        line_h(0, e, 2);
        line_h(0, e, H() - 2);
        line_v(0, 0, H() - 2);
        line_v(e, 0, H() - 2);
    }
    EACH_PANE(p) pane_lines(p);
    lines_end();
    EACH_PANE(p) {
        pane_tabs(p);
        const Doc *d = bind(active_view(p));
        int h = rows(p);
        if (!d || d->buf.nlines <= (size_t)h) continue;
        int size = (int)((size_t)h * h / d->buf.nlines); // scrollbar on the right border
        if (size < 1) size = 1;
        int at = (int)(d->top * (size_t)(h - size) / (d->buf.nlines - 1));
        for (int i = 0; i < size; i++) put(p->x1, p->y0 + 3 + at + i, 0x2503, col[C_DIM], col[C_BG]);
    }
    draw_status();
    if (app.dragging) draw_drag();
    if (app.mode == M_OPEN) draw_quick_open();
    if (app.mode == M_HELP) {
        int w = 76 < W() - 2 ? 76 : W() - 2, h = NHELP + 2 < H() - 2 ? NHELP + 2 : H() - 2, x = (W() - w) / 2, y = (H() - h) / 2;
        draw_box(x, y, w, h);
        for (int i = 0; i < h - 2; i++) text(x + 3, y + 1 + i, w - 5, help[i], col[C_FG], col[C_PANEL]);
    }
    tb_present();
}

// --- Panes and tabs -------------------------------------------------------

static void set_mode(Mode m) {
    app.mode = m;
    app.ninput = 0;
    app.input[0] = 0;
}

static void drop_grab(void) {
    app.grab = GRAB_NONE;
    app.grab_pane = NULL;
    app.dragging = false;
    free(app.grab_file);
    app.grab_file = NULL;
}

static void activate(Pane *p, size_t i) { // focuses a pane and shows its tab i
    app.focus = p;
    app.tree_focus = false;
    p->active = i < p->n ? i : 0;
    const View *v = active_view(p);
    if (!v || v->doc) app.last_edit = p;
    if (!v || !v->doc || !v->doc->path) return;
    size_t k = tree_reveal(&app.tree, v->doc->path);
    if (k != SIZE_MAX) { app.tree_sel = k; tree_show_sel(); }
}

static void focus_pane(Pane *p) { if (p) activate(p, p->active); }

static void remove_pane(Pane *p) {
    if (p == app.panes) return;
    drop_grab();
    if (app.last_edit == p) app.last_edit = NULL;
    bool focused = app.focus == p;
    Pane *heir = pane_remove(&app.panes, p);
    if (focused) focus_pane(heir);
}

static void close_tab(Pane *p, size_t i) {
    drop_grab();
    view_free(pane_take(p, i));
    if (!p->n) remove_pane(p);
    if (!app.focus->n) app.tree_focus = edge() > 0;
    else if (app.focus == p) focus_pane(p);
}

static void add_view(Pane *p, size_t i, View *v) {
    pane_insert(p, i, v);
    activate(p, p->active);
}

static bool can_split(const Pane *p, Side s) {
    bool ok = s <= SIDE_RIGHT ? p->x1 - p->x0 >= 24 : p->y1 - p->y0 >= 10;
    if (!ok) say("Not enough room to split");
    return ok;
}

// Files open in the focused pane, unless it shows a terminal.
static Pane *edit_pane(void) {
    if (!cur_term()) return app.focus;
    if (app.last_edit) return app.last_edit;
    EACH_PANE(p) {
        const View *v = active_view(p);
        if (!v || v->doc) return p;
    }
    return can_split(app.focus, SIDE_TOP) ? pane_split(&app.panes, app.focus, SIDE_TOP, 0.6) : app.focus;
}

static Vt *spawn(const Pane *p) {
    const char *err;
    Vt *t = vt_open(app.root, rows(p), cols(p), &err);
    if (!t) say("Can't start a terminal: %s", err);
    return t;
}

static void add_term(Pane *p) { // as a tab of p
    Vt *t = spawn(p);
    if (t) add_view(p, p->n, view_new(NULL, t));
}

static Pane *term_pane(void) {
    EACH_PANE(p) if (active_view(p) && active_view(p)->term) return p;
    EACH_VIEW(p, i) if (p->tabs[i]->term) { p->active = i; return p; }
    return NULL;
}

static void new_term(void) {
    Pane *p = cur_term() ? app.focus : term_pane();
    if (p) { add_term(p); return; }
    p = app.focus;
    if (!can_split(p, SIDE_BOTTOM)) { add_term(p); return; }
    Pane *q = pane_split(&app.panes, p, SIDE_BOTTOM, 0.35);
    add_term(q);
    if (!q->n) remove_pane(q);
}

static void toggle_term(void) {
    if (cur_term()) { focus_pane(edit_pane()); return; }
    Pane *p = term_pane();
    if (p) focus_pane(p);
    else new_term();
}

// Opens a second view of the current tab (or a new shell) beside it.
static void split_focus(Side s) {
    View *v = active_view(app.focus);
    if (!v || !can_split(app.focus, s)) return;
    bind(v);
    Pane *q = pane_split(&app.panes, app.focus, s, 0.5);
    if (v->term) {
        add_term(q);
        if (!q->n) remove_pane(q);
    } else add_view(q, 0, view_new(v->doc, NULL));
}

static void focus_side(Side s) {
    const Pane *p = app.focus;
    int x = (p->x0 + p->x1) / 2, y = (p->y0 + p->y1) / 2;
    if (app.tree_focus) {
        if (s == SIDE_RIGHT) app.tree_focus = false;
        return;
    }
    if (s == SIDE_LEFT) x = p->x0 - 1;
    if (s == SIDE_RIGHT) x = p->x1 + 1;
    if (s == SIDE_TOP) y = p->y0 - 1;
    if (s == SIDE_BOTTOM) y = p->y1 + 1;
    Pane *q = x >= edge() ? pane_at(app.panes, x, y) : NULL;
    if (q) focus_pane(q);
    else if (s == SIDE_LEFT && edge()) app.tree_focus = true;
}

static View *find_view(const char *path, Pane **pane, size_t *index) {
    View *found = NULL;
    EACH_VIEW(p, i) {
        View *v = p->tabs[i];
        if (!v->doc || !v->doc->path || strcmp(v->doc->path, path) || (found && p != app.focus)) continue;
        found = v;
        *pane = p;
        *index = i;
    }
    return found;
}

// Absolute path of a possibly nonexistent file, with its folder resolved.
static char *abs_path(const char *base, const char *p) {
    char *full, *real;
    if (*p == '/') full = xstrdup(p);
    else if (p[0] == '~' && p[1] == '/' && getenv("HOME")) {
        full = xrealloc(NULL, strlen(getenv("HOME")) + strlen(p));
        sprintf(full, "%s%s", getenv("HOME"), p + 1);
    } else {
        full = xrealloc(NULL, strlen(base) + strlen(p) + 2);
        sprintf(full, "%s/%s", base, p);
    }
    if ((real = realpath(full, NULL))) { free(full); return real; }
    char *slash = strrchr(full, '/');
    *slash = 0;
    real = realpath(*full ? full : "/", NULL);
    *slash = '/';
    if (!real) return full;
    char *out = xrealloc(NULL, strlen(real) + strlen(slash) + 1);
    sprintf(out, "%s%s", strcmp(real, "/") ? real : "", slash);
    free(real);
    free(full);
    return out;
}

// A view of the file for a new tab, sharing the document if it is already open.
static View *view_path(const char *path) {
    Pane *p;
    size_t i;
    const char *err;
    View *v = path ? find_view(path, &p, &i) : NULL;
    Doc *d = v ? bind(v) : doc_open(path, &err);
    if (!d) say("Can't open %s: %s", rel_path(path), err);
    return d ? view_new(d, NULL) : NULL;
}

static bool open_path(const char *path) { // NULL = untitled
    Pane *p;
    size_t i;
    if (path && find_view(path, &p, &i)) { activate(p, i); return true; }
    View *v = view_path(path);
    if (!v) return false;
    p = edit_pane();
    add_view(p, p->n, v);
    return true;
}

static void finish_drop(void) {
    Drop d = drop_at(app.mx, app.my);
    Pane *from = app.grab == GRAB_TAB ? app.grab_pane : NULL;
    View *v = NULL;
    if (!d.zone) return;
    if (d.zone == Z_SPLIT && !can_split(d.p, d.side)) return;
    if (from == d.p && (d.zone == Z_CENTER || (d.zone == Z_SPLIT && from->n == 1))) return; // no change
    if (from) {
        if (d.zone == Z_TAB && from == d.p && d.index > from->active) d.index--;
        v = pane_take(from, from->active);
    } else if (!(v = view_path(app.grab_file))) return;
    Pane *to = d.zone == Z_SPLIT ? pane_split(&app.panes, d.p, d.side, 0.5) : d.p;
    add_view(to, d.zone == Z_TAB ? d.index : to->n, v);
    if (from && !from->n) remove_pane(from);
}

static void request_close(void) {
    const View *v = active_view(app.focus);
    if (!v) return;
    if (v->term ? vt_busy(v->term) : buf_dirty(&v->doc->buf) && doc_views(v->doc) == 1) set_mode(v->term ? M_KILL : M_CLOSE);
    else close_tab(app.focus, app.focus->active);
}

static void request_quit(void) {
    bool busy = false;
    EACH_VIEW(p, i) {
        const View *v = p->tabs[i];
        if (v->doc && buf_dirty(&v->doc->buf)) { set_mode(M_QUIT); return; }
        if (v->term && vt_busy(v->term)) busy = true;
    }
    if (busy) set_mode(M_QUIT_BUSY);
    else app.quit = true;
}

static void refresh_tree(void) {
    char *sel = xstrdup(app.tree.nodes[app.tree_sel].path);
    tree_refresh(&app.tree);
    size_t i = 0;
    while (i < app.tree.n && strcmp(app.tree.nodes[i].path, sel)) i++;
    if (i < app.tree.n) app.tree_sel = i;
    else if (app.tree_sel >= app.tree.n) app.tree_sel = app.tree.n - 1;
    free(sel);
}

// Saves the active document, prompting when it needs a name or would clobber
// something. Returns false if the save did not (yet) happen.
static bool save(bool force) {
    Doc *d = cur();
    const char *err;
    struct stat st;
    if (!d) return false;
    if (!d->path && !app.pending_path) { set_mode(M_SAVEAS); return false; }
    if (!force && (app.pending_path ? stat(app.pending_path, &st) == 0 : doc_changed_on_disk(d))) {
        set_mode(M_OVERWRITE);
        return false;
    }
    bool was_untitled = !d->path;
    if (app.pending_path) {
        doc_set_path(d, app.pending_path);
        free(app.pending_path);
        app.pending_path = NULL;
    }
    bool is_new = !d->mtime.tv_sec;
    if (!doc_save(d, &err)) {
        say("Save failed: %s", err);
        if (was_untitled) doc_set_path(d, NULL);
        app.close_after_save = false;
        return false;
    }
    if (is_new) { refresh_tree(); activate(app.focus, app.focus->active); }
    say("Saved %s", rel_path(d->path));
    if (app.close_after_save) { app.close_after_save = false; close_tab(app.focus, app.focus->active); }
    return true;
}

static void save_as(void) {
    if (!app.ninput) { app.close_after_save = false; return; }
    char *p = abs_path(app.root, app.input);
    Pane *q;
    size_t i;
    const View *v = find_view(p, &q, &i);
    if (v && v->doc != cur()) {
        say("%s is open in another tab", rel_path(p));
        app.close_after_save = false;
        free(p);
        return;
    }
    app.pending_path = p;
    save(false);
}

static void set_clip(const char *s, size_t n) {
    char *c = xstrndup(s, n);
    free(app.clip);
    app.clip = c;
    app.nclip = n;
}

static void copy(Doc *d, bool cut) {
    size_t a, b;
    if (!doc_sel(d, &a, &b)) { // no selection: whole line
        size_t l = buf_line_of(&d->buf, d->pos);
        a = d->buf.lines[l];
        b = l + 1 < d->buf.nlines ? d->buf.lines[l + 1] : d->buf.len;
        if (a == b) return;
    }
    set_clip(d->buf.data + a, b - a);
    term_copy(app.clip, app.nclip);
    if (!cut) return;
    d->anchor = a;
    d->pos = b;
    buf_break_merge(&d->buf);
    doc_delete(d, MV_LEFT);
}

static void paste(Doc *d) {
    if (!app.nclip) return;
    buf_break_merge(&d->buf);
    doc_insert(d, app.clip, app.nclip);
    buf_break_merge(&d->buf);
}

static void find_from(size_t from, bool back) {
    Doc *d = cur();
    if (app.mode == M_FIND && app.ninput) strcpy(app.last_find, app.input);
    if (!d || !*app.last_find) return;
    size_t p = doc_find(d, app.last_find, from, back);
    if (p == SIZE_MAX) { doc_goto(d, d->anchor, false); return; }
    doc_goto(d, p, false);
    doc_goto(d, p + strlen(app.last_find), true);
}

static void find_next(bool back) {
    size_t a, b;
    Doc *d = cur();
    if (!d) return;
    bool sel = doc_sel(d, &a, &b);
    find_from(back ? (a ? a - 1 : d->buf.len) : sel ? b : a, back);
}

static int hit_cmp(const void *a, const void *b) {
    const Hit *x = a, *y = b;
    if (x->score != y->score) return y->score - x->score;
    size_t lx = strlen(x->path), ly = strlen(y->path);
    return lx != ly ? (lx < ly ? -1 : 1) : strcmp(x->path, y->path);
}

// Case-insensitive subsequence match; rewards runs, word starts and the file
// name. The last query character is matched as late as possible, walking back.
static int fuzzy(const char *path, const char *q) {
    size_t pn = strlen(path), qn = strlen(q);
    const char *slash = strrchr(path, '/');
    size_t base = slash ? slash + 1 - path : 0;
    int score = 0, run = 0;
    if (!qn) return 1;
    for (size_t i = pn; i-- > 0 && qn;) {
        if (tolower((unsigned char)path[i]) != tolower((unsigned char)q[qn - 1])) { run = 0; continue; }
        qn--;
        score += 1 + run * 4 + (i >= base ? 3 : 0);
        if (i == base) score += 10;
        else if (i && strchr("/_-. ", path[i - 1])) score += 5;
        run++;
    }
    return qn ? 0 : score;
}

static void filter_files(void) {
    app.nhits = app.hit_sel = 0;
    for (size_t i = 0; i < app.nfiles; i++) {
        int s = fuzzy(app.files[i], app.input);
        if (s) app.hits[app.nhits++] = (Hit){app.files[i], s};
    }
    if (app.ninput && app.nhits) qsort(app.hits, app.nhits, sizeof *app.hits, hit_cmp);
}

static void quick_open(void) {
    for (size_t i = 0; i < app.nfiles; i++) free(app.files[i]);
    free(app.files);
    app.files = list_files(app.root, &app.nfiles);
    app.hits = xrealloc(app.hits, app.nfiles * sizeof *app.hits);
    set_mode(M_OPEN);
    filter_files();
}

static void open_hit(void) {
    if (app.hit_sel >= app.nhits) return;
    char *p = abs_path(app.root, app.hits[app.hit_sel].path);
    set_mode(M_NONE);
    open_path(p);
    free(p);
}

static void tree_activate(void) {
    const Node *nd = &app.tree.nodes[app.tree_sel];
    if (nd->is_dir) { tree_toggle(&app.tree, app.tree_sel); return; }
    char *p = realpath(nd->path, NULL);
    if (p) open_path(p);
    else say("Can't open %s: %s", nd->name, strerror(errno));
    free(p);
}

// --- Input ----------------------------------------------------------------

static void input_changed(void) {
    if (app.mode == M_OPEN) filter_files();
    if (app.mode == M_FIND) {
        Doc *d = cur();
        if (app.ninput) find_from(app.find_origin, false);
        else doc_goto(d, app.find_origin, false);
    }
}

static void input_add(const char *s, size_t n) {
    for (size_t i = 0; i < n && app.ninput + 1 < sizeof app.input; i++)
        if ((unsigned char)s[i] >= 0x20) app.input[app.ninput++] = s[i];
    app.input[app.ninput] = 0;
    input_changed();
}

static void prompt_key(const struct tb_event *ev) {
    Doc *d = cur();
    const char *err;
    int c = tolower((int)(ev->ch < 128 ? ev->ch : 0));
    if (ev->key == TB_KEY_ESC || ev->key == TB_KEY_CTRL_C || ev->key == TB_KEY_CTRL_Q) {
        free(app.pending_path);
        app.pending_path = NULL;
        app.close_after_save = false;
        set_mode(M_NONE); // a found match stays selected
        return;
    }
    switch (app.mode) {
    case M_HELP: set_mode(M_NONE); return;
    case M_CLOSE:
        if (c == 's') { set_mode(M_NONE); app.close_after_save = true; save(false); }
        else if (c == 'd') { set_mode(M_NONE); close_tab(app.focus, app.focus->active); }
        return;
    case M_QUIT:
        if (c == 'd') app.quit = true;
        if (c != 's') return;
        set_mode(M_NONE);
        EACH_VIEW(p, i)
            if (p->tabs[i]->doc && buf_dirty(&p->tabs[i]->doc->buf)) {
                activate(p, i);
                if (!save(false)) return; // needs attention first; the user can quit again
            }
        request_quit();
        return;
    case M_KILL:
        if (c == 'k') { set_mode(M_NONE); close_tab(app.focus, app.focus->active); }
        return;
    case M_QUIT_BUSY:
        if (c == 'q') app.quit = true;
        return;
    case M_OVERWRITE:
        if (c == 'o') { set_mode(M_NONE); save(true); }
        else if (c == 'r' && !app.pending_path) {
            set_mode(M_NONE);
            app.close_after_save = false;
            if (doc_reload(d, &err)) say("Reloaded %s (undo to get your version back)", doc_name(d));
            else say("Reload failed: %s", err);
        }
        return;
    default: break;
    }

    // Text prompts
    if (ev->ch) {
        char u[4];
        input_add(u, u8_encode(ev->ch, u));
        return;
    }
    switch (ev->key) {
    case TB_KEY_BACKSPACE2:
        while (app.ninput && ((unsigned char)app.input[--app.ninput] & 0xc0) == 0x80) {}
        app.input[app.ninput] = 0;
        input_changed();
        break;
    case TB_KEY_BACKSPACE: case TB_KEY_CTRL_U: case TB_KEY_CTRL_W:
        app.ninput = 0;
        app.input[0] = 0;
        input_changed();
        break;
    case TB_KEY_CTRL_V: input_add(app.clip ? app.clip : "", app.nclip); break;
    case TB_KEY_ARROW_UP:
        if (app.mode == M_FIND) find_next(true);
        if (app.mode == M_OPEN && app.hit_sel) app.hit_sel--;
        break;
    case TB_KEY_ARROW_DOWN: case TB_KEY_F3:
        if (app.mode == M_FIND) find_next(false);
        if (app.mode == M_OPEN && app.hit_sel + 1 < app.nhits) app.hit_sel++;
        break;
    case TB_KEY_ENTER:
        if (app.mode == M_FIND) find_next(false);
        else if (app.mode == M_OPEN) open_hit();
        else if (app.mode == M_GOTO) {
            unsigned long n = strtoul(app.input, NULL, 10);
            if (n && d) doc_goto(d, d->buf.lines[(n < d->buf.nlines ? n : d->buf.nlines) - 1], false);
            set_mode(M_NONE);
        } else if (app.mode == M_SAVEAS) {
            app.mode = M_NONE;
            save_as();
        }
        break;
    }
}

static void tree_key(const struct tb_event *ev) {
    Tree *t = &app.tree;
    const Node *nd = &t->nodes[app.tree_sel];
    size_t page = tree_rows();
    switch (ev->key) {
    case TB_KEY_ARROW_UP: if (app.tree_sel) app.tree_sel--; break;
    case TB_KEY_ARROW_DOWN: if (app.tree_sel + 1 < t->n) app.tree_sel++; break;
    case TB_KEY_PGUP: app.tree_sel = app.tree_sel > page ? app.tree_sel - page : 0; break;
    case TB_KEY_PGDN: app.tree_sel = app.tree_sel + page < t->n ? app.tree_sel + page : t->n - 1; break;
    case TB_KEY_HOME: app.tree_sel = 0; break;
    case TB_KEY_END: app.tree_sel = t->n - 1; break;
    case TB_KEY_ENTER: tree_activate(); break;
    case TB_KEY_ARROW_RIGHT: if (nd->is_dir && !nd->open) tree_toggle(t, app.tree_sel); break;
    case TB_KEY_ARROW_LEFT:
        if (nd->is_dir && nd->open) tree_toggle(t, app.tree_sel);
        else while (app.tree_sel && t->nodes[app.tree_sel].depth >= nd->depth) {
            app.tree_sel--;
            if (t->nodes[app.tree_sel].depth < nd->depth) break;
        }
        break;
    case TB_KEY_ESC: app.tree_focus = false; break;
    default:
        if (ev->ch == ' ') tree_activate();
        if (ev->ch == 'r') { refresh_tree(); say("Refreshed"); }
    }
    if (app.tree_sel >= t->n) app.tree_sel = t->n - 1;
    tree_show_sel();
}

static bool global_key(const struct tb_event *ev) {
    switch (ev->key) {
    case TB_KEY_CTRL_S: save(false); return true;
    case TB_KEY_CTRL_W: request_close(); return true;
    case TB_KEY_CTRL_N: open_path(NULL); return true;
    case TB_KEY_CTRL_P: quick_open(); return true;
    case TB_KEY_CTRL_B:
        app.sidebar = !app.sidebar;
        if (!app.sidebar) app.tree_focus = false;
        return true;
    case TB_KEY_CTRL_E:
        app.tree_focus = !app.tree_focus;
        if (app.tree_focus) app.sidebar = true;
        if (!edge()) app.tree_focus = false;
        return true;
    case TB_KEY_CTRL_BACKSLASH: split_focus(SIDE_RIGHT); return true;
    case TB_KEY_CTRL_RSQ_BRACKET: split_focus(SIDE_BOTTOM); return true;
    case TB_KEY_CTRL_O: {
        Pane *p = pane_next(app.focus);
        focus_pane(p ? p : pane_first(app.panes));
        return true;
    }
    case TB_KEY_F1: set_mode(M_HELP); return true;
    case TB_KEY_CTRL_F: case TB_KEY_CTRL_G: {
        if (!cur()) return true;
        size_t a, b;
        bool sel = doc_sel(cur(), &a, &b);
        set_mode(ev->key == TB_KEY_CTRL_F ? M_FIND : M_GOTO);
        app.tree_focus = false;
        app.find_origin = a;
        if (app.mode == M_FIND && sel && b - a < 200 && !memchr(cur()->buf.data + a, '\n', b - a)) {
            char *s = xstrndup(cur()->buf.data + a, b - a);
            input_add(s, b - a);
            free(s);
        }
        return true;
    }
    }
    return false;
}

static void editor_key(Doc *d, const struct tb_event *ev) {
    bool ctrl = ev->mod & TB_MOD_CTRL, shift = ev->mod & TB_MOD_SHIFT;
    if (ev->ch) { doc_type(d, ev->ch); return; }
    switch (ev->key) {
    case TB_KEY_ARROW_LEFT: doc_move(d, ctrl ? MV_WORD_LEFT : MV_LEFT, shift, 0); break;
    case TB_KEY_ARROW_RIGHT: doc_move(d, ctrl ? MV_WORD_RIGHT : MV_RIGHT, shift, 0); break;
    case TB_KEY_ARROW_UP: doc_move(d, MV_UP, shift, 0); break;
    case TB_KEY_ARROW_DOWN: doc_move(d, MV_DOWN, shift, 0); break;
    case TB_KEY_HOME: doc_move(d, ctrl ? MV_TOP : MV_HOME, shift, 0); break;
    case TB_KEY_END: doc_move(d, ctrl ? MV_BOTTOM : MV_END, shift, 0); break;
    case TB_KEY_PGUP: doc_move(d, MV_PGUP, shift, rows(app.focus) - 2); break;
    case TB_KEY_PGDN: doc_move(d, MV_PGDN, shift, rows(app.focus) - 2); break;
    case TB_KEY_ENTER: doc_newline(d); break;
    case TB_KEY_BACKSPACE2: doc_delete(d, MV_LEFT); break;
    case TB_KEY_BACKSPACE: doc_delete(d, MV_WORD_LEFT); break; // Ctrl+Backspace
    case TB_KEY_DELETE: doc_delete(d, ctrl ? MV_WORD_RIGHT : MV_RIGHT); break;
    case TB_KEY_TAB: doc_indent(d); break;
    case TB_KEY_BACK_TAB: doc_dedent(d); break;
    case TB_KEY_F3: find_next(shift); break;
    case TB_KEY_CTRL_SLASH: doc_toggle_comment(d); break;
    case TB_KEY_CTRL_Z: doc_undo(d, false); break;
    case TB_KEY_CTRL_Y: doc_undo(d, true); break;
    case TB_KEY_CTRL_C: copy(d, false); break;
    case TB_KEY_CTRL_X: copy(d, true); break;
    case TB_KEY_CTRL_V: paste(d); break;
    case TB_KEY_CTRL_A:
        d->anchor = 0;
        d->pos = d->buf.len;
        break;
    case TB_KEY_ESC: d->anchor = d->pos; break;
    }
}

// Collects everything up to the end marker so a paste is one literal insert.
static void bracketed_paste(void) {
    char *s = NULL;
    size_t n = 0, cap = 0;
    struct tb_event ev;
    bool last_cr = false;
    int rv, idle = 0;
    while (!terminated && (rv = term_poll(&ev, 500)) >= 0 && idle < 4) {
        if (!rv) { idle++; continue; } // timeout, or a resize interrupted the wait
        idle = 0;
        if (ev.type != TB_EVENT_KEY) continue;
        if (ev.key == KEY_PASTE_END) break;
        uint32_t cp = ev.ch ? ev.ch : ev.key;
        bool cr = !ev.ch && cp == '\r';
        if (!ev.ch && cp == '\n' && last_cr) { last_cr = false; continue; } // CRLF
        last_cr = cr;
        if (cr) cp = '\n';
        if (!ev.ch && cp != '\n' && cp != '\t') continue;
        if (n + 4 > cap) s = xrealloc(s, cap = cap * 2 + 256);
        n += u8_encode(cp, s + n);
    }
    if (n) {
        if (app.mode >= M_FIND && app.mode <= M_OPEN) input_add(s, n);
        else if (app.mode == M_NONE && cur_term() && !app.tree_focus) vt_paste(cur_term(), s, n);
        else if (app.mode == M_NONE && cur() && !app.tree_focus) {
            buf_break_merge(&cur()->buf);
            doc_insert(cur(), s, n);
            buf_break_merge(&cur()->buf);
        }
    }
    free(s);
}

static size_t tab_at(const Pane *p, int x) {
    for (size_t i = p->first_tab; i < p->n; i++) {
        int t = tab_x(p, i);
        if (t >= 0 && x >= t && x <= tab_end(p, i)) return i;
    }
    return SIZE_MAX;
}

static size_t doc_cell(const Pane *p, const Doc *d, int x, int y) {
    long line = (long)d->top + y - p->y0 - 3, max = (long)d->buf.nlines - 1;
    int c = x - text_x(p, d) + d->left;
    return doc_pos_at(d, line < 0 ? 0 : line > max ? max : line, c > 0 ? c : 0);
}

static void term_mouse(Pane *p, const struct tb_event *ev) {
    Vt *t = active_view(p)->term;
    if (!vt_mouse(t, ev, ev->y - p->y0 - 3, ev->x - p->x0 - 1)) return;
    size_t n;
    char *s = vt_selection(t, &n);
    if (n) { // selecting in a terminal copies, since Ctrl+C belongs to the shell
        set_clip(s, n);
        term_copy(s, n);
        say("Copied");
    }
    free(s);
}

static void mouse_wheel(const struct tb_event *ev) {
    bool up = ev->key == TB_KEY_MOUSE_WHEEL_UP, in_tree = ev->x < edge();
    Pane *p = in_tree ? NULL : pane_at(app.panes, ev->x, ev->y);
    View *v = p ? active_view(p) : NULL;
    if (v && v->term) { term_mouse(p, ev); return; }
    if (!in_tree && !v) return;
    Doc *d = bind(v);
    size_t *top = in_tree ? &app.tree_top : &d->top;
    size_t max = in_tree ? app.tree.n : d->buf.nlines; // draw_tree clamps further
    if (up) *top = *top > 3 ? *top - 3 : 0;
    else *top = *top + 3 < max ? *top + 3 : max - 1;
}

static void mouse_press(const struct tb_event *ev) {
    int x = ev->x, y = ev->y, e = edge();
    bool left = ev->key == TB_KEY_MOUSE_LEFT;
    struct timespec now;
    clock_gettime(CLOCK_MONOTONIC, &now);
    long ms = (now.tv_sec - app.last_click.tv_sec) * 1000 + (now.tv_nsec - app.last_click.tv_nsec) / 1000000;
    bool dbl = left && ms < 400 && x == app.press_x && y == app.press_y;
    app.last_click = dbl ? (struct timespec){0} : now;
    app.press_x = app.mx = x;
    app.press_y = app.my = y;
    drop_grab();
    if (y >= H() - 1) return;

    Pane *div = pane_divider_at(app.panes, x, y);
    if (left && e && x == e) { app.grab = GRAB_SIDEBAR; return; }
    if (left && div) { app.grab = GRAB_DIVIDER; app.grab_pane = div; return; }
    if (x < e) {
        size_t i = app.tree_top + y - 3;
        if (!left || x < 1 || y < 3 || y >= 3 + tree_rows() || i >= app.tree.n) return;
        app.tree_focus = true;
        app.tree_sel = i;
        app.grab = GRAB_FILE; // opens on release, unless dragged into a pane
        app.grab_file = xstrdup(app.tree.nodes[i].path);
        return;
    }

    Pane *p = pane_at(app.panes, x, y);
    if (!p) return;
    if (y <= p->y0 + 2) {
        size_t i = y <= p->y0 + 1 ? tab_at(p, x) : SIZE_MAX;
        if (left && y == p->y0 + 1 && x == plus_x(p)) { add_term(p); return; }
        if (i == SIZE_MAX) { focus_pane(p); return; }
        bool on_x = left && y == p->y0 + 1 && x >= tab_end(p, i) - 3;
        activate(p, i);
        if (on_x || ev->key == TB_KEY_MOUSE_MIDDLE) request_close();
        else if (left) { app.grab = GRAB_TAB; app.grab_pane = p; }
        return;
    }
    if (x <= p->x0 || x >= p->x1 || y >= p->y1) return;
    focus_pane(p);
    View *v = active_view(p);
    if (v && v->term) {
        app.grab = GRAB_TERM;
        app.grab_pane = p;
        term_mouse(p, ev);
    } else if (v && left) {
        Doc *d = bind(v);
        doc_goto(d, doc_cell(p, d, x, y), false);
        d->follow = false; // a click never scrolls
        if (dbl) doc_select_word(d);
        else { app.grab = GRAB_TEXT; app.grab_pane = p; }
    }
}

static void mouse(const struct tb_event *ev) {
    if (ev->key == TB_KEY_MOUSE_WHEEL_UP || ev->key == TB_KEY_MOUSE_WHEEL_DOWN) { mouse_wheel(ev); return; }
    bool release = ev->key == TB_KEY_MOUSE_RELEASE;
    if (!release && !(ev->mod & TB_MOD_MOTION)) { mouse_press(ev); return; }
    app.mx = ev->x;
    app.my = ev->y;
    Doc *d;
    switch (app.grab) {
    case GRAB_TEXT:
        if (!release && (d = bind(active_view(app.grab_pane)))) doc_goto(d, doc_cell(app.grab_pane, d, ev->x, ev->y), true);
        break;
    case GRAB_TERM:
        if (active_view(app.grab_pane) && active_view(app.grab_pane)->term) term_mouse(app.grab_pane, ev);
        break;
    case GRAB_DIVIDER:
        pane_resize(app.grab_pane, ev->x, ev->y);
        relayout();
        break;
    case GRAB_SIDEBAR:
        app.sidebar_w = ev->x < 14 ? 14 : ev->x;
        relayout();
        break;
    case GRAB_TAB: case GRAB_FILE:
        if (abs(ev->x - app.press_x) > 1 || ev->y != app.press_y)
            app.dragging = app.grab == GRAB_TAB || !app.tree.nodes[app.tree_sel].is_dir;
        if (!release) break;
        if (app.dragging) finish_drop();
        else if (app.grab == GRAB_FILE && ev->x == app.press_x && ev->y == app.press_y) tree_activate();
        break;
    default: break;
    }
    if (release) drop_grab();
}

// Keys ced keeps even while a terminal has focus.
static bool pane_key(const struct tb_event *ev) {
    bool alt = ev->mod & TB_MOD_ALT, ctrl = ev->mod & TB_MOD_CTRL;
    switch (ev->key) {
    case TB_KEY_CTRL_Q: request_quit(); return true;
    case TB_KEY_CTRL_T: toggle_term(); return true;
    case TB_KEY_F2: new_term(); return true;
    case TB_KEY_ARROW_LEFT: if (alt) focus_side(SIDE_LEFT); return alt;
    case TB_KEY_ARROW_RIGHT: if (alt) focus_side(SIDE_RIGHT); return alt;
    case TB_KEY_ARROW_UP: if (alt) focus_side(SIDE_TOP); return alt;
    case TB_KEY_ARROW_DOWN: if (alt) focus_side(SIDE_BOTTOM); return alt;
    case TB_KEY_PGUP: case TB_KEY_PGDN: {
        Pane *p = app.focus;
        if (ctrl && p->n) activate(p, (p->active + (ev->key == TB_KEY_PGUP ? p->n - 1 : 1)) % p->n);
        return ctrl;
    }
    }
    return false;
}

static void handle(const struct tb_event *ev) {
    if (ev->type == TB_EVENT_RESIZE) {
        EACH_PANE(p) if (active_view(p) && active_view(p)->doc) bind(active_view(p))->follow = true;
        relayout();
        return;
    }
    if (ev->type == TB_EVENT_MOUSE) {
        if (app.mode == M_HELP && ev->key == TB_KEY_MOUSE_LEFT) set_mode(M_NONE);
        else if (app.mode == M_NONE) mouse(ev);
        return;
    }
    if (ev->key == KEY_PASTE_BEGIN) { bracketed_paste(); return; }
    if (ev->key == KEY_PASTE_END) return;
    app.msg[0] = 0;
    if (app.dragging) { // any key cancels a drag
        drop_grab();
        return;
    }
    if (app.mode != M_NONE) { prompt_key(ev); return; }
    if (!ev->ch && pane_key(ev)) return;
    Vt *t = app.tree_focus ? NULL : cur_term();
    if (t) {
        bool page = ev->key == TB_KEY_PGUP || ev->key == TB_KEY_PGDN;
        if (page && ev->mod & TB_MOD_SHIFT) vt_scroll(t, (ev->key == TB_KEY_PGUP ? 1 : -1) * (rows(app.focus) - 1));
        else vt_key(t, ev);
        return;
    }
    if (!ev->ch && global_key(ev)) return;
    if (app.tree_focus && edge()) tree_key(ev);
    else if (cur()) editor_key(cur(), ev);
}

// Picks up changes made by other programs (git, formatters, agents).
static void check_disk(void) {
    const char *err;
    if (app.mode != M_NONE || app.grab != GRAB_NONE) return;
    EACH_PANE(p) {
        Doc *d = bind(active_view(p));
        if (!d || !doc_changed_on_disk(d)) continue;
        if (buf_dirty(&d->buf)) { if (!*app.msg) say("%s changed on disk; you have unsaved edits", doc_name(d)); }
        else if (doc_reload(d, &err)) say("Reloaded %s from disk", doc_name(d));
    }
    if (tree_changed(&app.tree)) refresh_tree();
}

static long now_ms(void) {
    struct timespec t;
    clock_gettime(CLOCK_MONOTONIC, &t);
    return t.tv_sec * 1000 + t.tv_nsec / 1000000;
}

// Moves bytes between terminals and their programs; closes finished ones.
// Returns true if anything on screen may have changed.
static bool pump_terms(void) {
    bool changed = false;
again:
    EACH_VIEW(p, i) {
        Vt *t = p->tabs[i]->term;
        if (!t) continue;
        struct pollfd f = {.fd = vt_fd(t), .events = POLLIN};
        if (poll(&f, 1, 0) > 0) {
            changed = true;
            if (!vt_read(t)) {
                if (app.mode == M_KILL) set_mode(M_NONE); // it ended by itself
                close_tab(p, i);
                goto again; // the pane tree changed under us
            }
        }
        vt_flush(t);
    }
    return changed;
}

static void run(int *status) {
    struct pollfd *fds = NULL;
    long drawn = 0, checked = now_ms();
    bool stale = true;
    int tty, resize;
    tb_get_fds(&tty, &resize);
    while (!app.quit && !terminated) {
        long now = now_ms();
        if (stale && now - drawn >= FRAME_MS) {
            draw();
            drawn = now_ms();
            stale = false;
        }
        size_t n = 2;
        EACH_VIEW(p, i) n += p->tabs[i]->term != NULL;
        fds = xrealloc(fds, n * sizeof *fds);
        fds[0] = (struct pollfd){.fd = tty, .events = POLLIN};
        fds[1] = (struct pollfd){.fd = resize, .events = POLLIN};
        n = 2;
        EACH_VIEW(p, i) {
            Vt *t = p->tabs[i]->term;
            if (t) fds[n++] = (struct pollfd){.fd = vt_fd(t), .events = POLLIN | (vt_wants_write(t) ? POLLOUT : 0)};
        }
        poll(fds, n, stale ? FRAME_MS : 500);

        struct tb_event ev;
        int rv;
        while ((rv = term_poll(&ev, 0)) > 0 && !app.quit) { // drain before redrawing
            handle(&ev);
            stale = true;
            drawn = 0; // input is shown immediately
        }
        if (rv < 0) { *status = 1; break; } // terminal is gone
        if (pump_terms()) stale = true;
        if (now_ms() - checked >= 1000) {
            check_disk();
            checked = now_ms();
            stale = true; // terminal names may have changed too
        }
    }
    free(fds);
}

static void usage(void) {
    puts("Usage: ced [folder] [file[:line]...]\n\nWith no folder, the current directory is used. Press F1 inside for keys.");
}

int main(int argc, char **argv) {
    char *cwd = realpath(".", NULL);
    if (!cwd) { perror("ced"); return 1; }
    int first = 1;
    struct stat st;
    if (argc > 1 && (!strcmp(argv[1], "-h") || !strcmp(argv[1], "--help"))) { usage(); return 0; }
    if (argc > 1 && stat(argv[1], &st) == 0 && S_ISDIR(st.st_mode)) {
        app.root = realpath(argv[1], NULL);
        first = 2;
    } else app.root = xstrdup(cwd);
    if (!app.root) { perror(argv[1]); return 1; }

    struct sigaction sa = {.sa_handler = on_signal};
    sigaction(SIGTERM, &sa, NULL);
    sigaction(SIGHUP, &sa, NULL);
    signal(SIGCHLD, SIG_IGN); // shells are reaped automatically

    if (!term_init()) { fprintf(stderr, "ced: needs an interactive terminal\n"); return 1; }
    ui_init();
    app.sidebar = true;
    app.sidebar_w = 31;
    app.panes = app.focus = app.last_edit = pane_new();
    relayout();
    tree_init(&app.tree, app.root);

    for (int i = first; i < argc; i++) {
        char *arg = argv[i], *colon = strrchr(arg, ':');
        unsigned long line = 0;
        if (colon && colon[1] && strspn(colon + 1, "0123456789") == strlen(colon + 1) && stat(arg, &st)) {
            line = strtoul(colon + 1, NULL, 10);
            *colon = 0;
        }
        char *p = abs_path(cwd, arg);
        Doc *d = open_path(p) ? cur() : NULL;
        if (d && line) doc_goto(d, d->buf.lines[(line < d->buf.nlines ? line : d->buf.nlines) - 1], false);
        free(p);
    }
    free(cwd);
    if (!app.focus->n) app.tree_focus = edge() > 0;

    int status = 0;
    run(&status);
    EACH_VIEW(p, i) if (p->tabs[i]->term) vt_close(p->tabs[i]->term);
    term_shutdown();
    return status;
}
