#include "vt.h"
#include "buffer.h"
#include <fcntl.h>
#include <pty.h>
#include <signal.h>
#include <sys/ioctl.h>
#include <time.h>
#include <vterm.h>

#define MAX_HISTORY 5000

typedef struct { int n; VTermScreenCell *cells; } Line;

struct Vt {
    VTerm *vt;
    VTermScreen *screen;
    int fd;
    pid_t pid;
    int rows, cols;
    char *out; // bytes waiting for the pty, so a stuck program can't block us
    size_t nout, capout;

    Line hist[MAX_HISTORY]; // ring; hist[(head + i) % MAX] for i < nhist
    int head, nhist;
    long total;  // lines ever scrolled off; screen row r is absolute line total + r
    int scroll;  // lines scrolled back

    bool cursor_visible, alt;
    int mouse;
    bool selecting, has_sel;
    long sel_row[2]; // absolute lines: anchor, head
    int sel_col[2];
    char name[32];
    struct timespec name_at;
};

static void queue(Vt *t, const char *s, size_t n) {
    if (t->nout + n > t->capout) t->out = xrealloc(t->out, t->capout = (t->nout + n) * 2);
    memcpy(t->out + t->nout, s, n);
    t->nout += n;
}

static void on_output(const char *s, size_t n, void *u) { queue(u, s, n); }

static int on_prop(VTermProp prop, VTermValue *v, void *u) {
    Vt *t = u;
    if (prop == VTERM_PROP_CURSORVISIBLE) t->cursor_visible = v->boolean;
    if (prop == VTERM_PROP_ALTSCREEN) { t->alt = v->boolean; t->scroll = 0; t->has_sel = false; }
    if (prop == VTERM_PROP_MOUSE) t->mouse = v->number;
    return 1;
}

static int on_push(int cols, const VTermScreenCell *cells, void *u) {
    Vt *t = u;
    while (cols && !cells[cols - 1].chars[0] && VTERM_COLOR_IS_DEFAULT_BG(&cells[cols - 1].bg)) cols--;
    if (t->nhist == MAX_HISTORY) {
        free(t->hist[t->head].cells);
        t->head = (t->head + 1) % MAX_HISTORY;
        t->nhist--;
    }
    Line *l = &t->hist[(t->head + t->nhist++) % MAX_HISTORY];
    l->n = cols;
    l->cells = xrealloc(NULL, cols * sizeof *cells);
    if (cols) memcpy(l->cells, cells, cols * sizeof *cells);
    t->total++;
    if (t->scroll && t->scroll < t->nhist) t->scroll++; // keep the view still
    return 1;
}

static int on_pop(int cols, VTermScreenCell *cells, void *u) {
    Vt *t = u;
    if (!t->nhist) return 0;
    Line *l = &t->hist[(t->head + --t->nhist) % MAX_HISTORY];
    for (int i = 0; i < cols; i++) {
        if (i < l->n) { cells[i] = l->cells[i]; continue; }
        cells[i] = (VTermScreenCell){.width = 1};
        vterm_state_get_default_colors(vterm_obtain_state(t->vt), &cells[i].fg, &cells[i].bg);
    }
    free(l->cells);
    t->total--;
    if (t->scroll > t->nhist) t->scroll = t->nhist;
    return 1;
}

static int on_clear(void *u) {
    Vt *t = u;
    while (t->nhist) free(t->hist[(t->head + --t->nhist) % MAX_HISTORY].cells);
    t->scroll = 0;
    return 1;
}

static const VTermScreenCallbacks callbacks = {
    .settermprop = on_prop, .sb_pushline = on_push, .sb_popline = on_pop, .sb_clear = on_clear,
};

static void clamp_size(int *rows, int *cols) {
    if (*rows < 1) *rows = 1;
    if (*cols < 2) *cols = 2;
}

Vt *vt_open(const char *cwd, int rows, int cols, const char **err) {
    clamp_size(&rows, &cols);
    struct winsize ws = {.ws_row = rows, .ws_col = cols};
    int fd;
    pid_t pid = forkpty(&fd, NULL, NULL, &ws);
    if (pid < 0) { *err = strerror(errno); return NULL; }
    if (!pid) {
        close_range(3, ~0u, 0); // our tty and other terminals' ptys
        signal(SIGCHLD, SIG_DFL);
        if (chdir(cwd)) {}
        setenv("TERM", "xterm-256color", 1);
        setenv("COLORTERM", "truecolor", 1);
        setenv("TERM_PROGRAM", "ced", 1);
        unsetenv("TMUX");
        unsetenv("TMUX_PANE");
        const char *sh = getenv("SHELL");
        if (sh && *sh) execl(sh, sh, (char *)NULL);
        execl("/bin/sh", "sh", (char *)NULL);
        _exit(127);
    }
    fcntl(fd, F_SETFL, fcntl(fd, F_GETFL) | O_NONBLOCK);
    Vt *t = xrealloc(NULL, sizeof *t);
    memset(t, 0, sizeof *t);
    t->fd = fd;
    t->pid = pid;
    t->rows = rows;
    t->cols = cols;
    t->vt = vterm_new(rows, cols);
    vterm_set_utf8(t->vt, 1);
    vterm_output_set_callback(t->vt, on_output, t);
    t->screen = vterm_obtain_screen(t->vt);
    vterm_screen_set_callbacks(t->screen, &callbacks, t);
    vterm_screen_enable_altscreen(t->screen, 1);
    vterm_screen_reset(t->screen, 1);
    static const uint32_t ansi[16] = {
        0x3f4451, 0xe06c75, 0x98c379, 0xe5c07b, 0x61afef, 0xc678dd, 0x56b6c2, 0xabb2bf,
        0x636d83, 0xff7a85, 0xa9d88a, 0xf0d197, 0x7cc0ff, 0xd98cf0, 0x6fd0dc, 0xe6e9ef,
    };
    for (int i = 0; i < 16; i++) {
        VTermColor c;
        vterm_color_rgb(&c, ansi[i] >> 16, ansi[i] >> 8 & 255, ansi[i] & 255);
        vterm_state_set_palette_color(vterm_obtain_state(t->vt), i, &c);
    }
    return t;
}

void vt_close(Vt *t) {
    pid_t fg = tcgetpgrp(t->fd);
    if (fg > 0 && fg != t->pid) kill(-fg, SIGHUP);
    kill(-t->pid, SIGHUP); // reaped automatically: the app ignores SIGCHLD
    close(t->fd);
    on_clear(t);
    vterm_free(t->vt);
    free(t->out);
    free(t);
}

int vt_fd(const Vt *t) { return t->fd; }
bool vt_wants_write(const Vt *t) { return t->nout; }

void vt_flush(Vt *t) {
    while (t->nout) {
        ssize_t n = write(t->fd, t->out, t->nout);
        if (n <= 0) return; // EAGAIN waits for POLLOUT; real errors surface in vt_read
        memmove(t->out, t->out + n, t->nout -= n);
    }
}

bool vt_read(Vt *t) {
    char buf[16384];
    for (int i = 0; i < 8; i++) { // bounded so one noisy program can't starve input
        ssize_t n = read(t->fd, buf, sizeof buf);
        if (n > 0) vterm_input_write(t->vt, buf, n);
        else if (n < 0 && errno == EINTR) continue;
        else return n < 0 && errno == EAGAIN;
    }
    return true;
}

void vt_resize(Vt *t, int rows, int cols) {
    clamp_size(&rows, &cols);
    if (rows == t->rows && cols == t->cols) return;
    t->rows = rows;
    t->cols = cols;
    t->has_sel = t->selecting = false;
    vterm_set_size(t->vt, rows, cols);
    struct winsize ws = {.ws_row = rows, .ws_col = cols};
    ioctl(t->fd, TIOCSWINSZ, &ws);
}

// --- Input ----------------------------------------------------------------

static VTermModifier mods(uint8_t m) {
    return (m & TB_MOD_SHIFT ? VTERM_MOD_SHIFT : 0) | (m & TB_MOD_ALT ? VTERM_MOD_ALT : 0) |
           (m & TB_MOD_CTRL ? VTERM_MOD_CTRL : 0);
}

void vt_key(Vt *t, const struct tb_event *ev) {
    static const struct { uint16_t tb; VTermKey vk; } keys[] = {
        {TB_KEY_ARROW_UP, VTERM_KEY_UP}, {TB_KEY_ARROW_DOWN, VTERM_KEY_DOWN},
        {TB_KEY_ARROW_LEFT, VTERM_KEY_LEFT}, {TB_KEY_ARROW_RIGHT, VTERM_KEY_RIGHT},
        {TB_KEY_INSERT, VTERM_KEY_INS}, {TB_KEY_DELETE, VTERM_KEY_DEL}, {TB_KEY_HOME, VTERM_KEY_HOME},
        {TB_KEY_END, VTERM_KEY_END}, {TB_KEY_PGUP, VTERM_KEY_PAGEUP}, {TB_KEY_PGDN, VTERM_KEY_PAGEDOWN},
    };
    t->scroll = 0;
    t->has_sel = false;
    if (ev->ch) {
        char u[4];
        queue(t, u, u8_encode(ev->ch, u));
    } else if (ev->key < 0x20 || ev->key == 0x7f) { // control bytes pass through unchanged
        char c = (char)ev->key;
        queue(t, &c, 1);
    } else if (ev->key == TB_KEY_BACK_TAB) vterm_keyboard_key(t->vt, VTERM_KEY_TAB, VTERM_MOD_SHIFT);
    else if (ev->key >= TB_KEY_F12) // F-keys count down from 0xffff
        vterm_keyboard_key(t->vt, VTERM_KEY_FUNCTION(TB_KEY_F1 - ev->key + 1), mods(ev->mod));
    else for (size_t i = 0; i < sizeof keys / sizeof *keys; i++)
        if (keys[i].tb == ev->key) vterm_keyboard_key(t->vt, keys[i].vk, mods(ev->mod));
}

void vt_paste(Vt *t, const char *s, size_t n) {
    t->scroll = 0;
    vterm_keyboard_start_paste(t->vt);
    for (size_t i = 0; i < n; i++)
        if (s[i] != 0x1b) queue(t, s[i] == '\n' ? "\r" : s + i, 1); // no escaping out of a bracketed paste
    vterm_keyboard_end_paste(t->vt);
}

void vt_scroll(Vt *t, int lines) {
    t->scroll += lines;
    if (t->scroll > t->nhist) t->scroll = t->nhist;
    if (t->scroll < 0) t->scroll = 0;
}

bool vt_mouse(Vt *t, const struct tb_event *ev, int row, int col) {
    row = row < 0 ? 0 : row >= t->rows ? t->rows - 1 : row;
    col = col < 0 ? 0 : col >= t->cols ? t->cols - 1 : col;
    bool motion = ev->mod & TB_MOD_MOTION;
    int wheel = ev->key == TB_KEY_MOUSE_WHEEL_UP ? 1 : ev->key == TB_KEY_MOUSE_WHEEL_DOWN ? -1 : 0;
    if (t->mouse != VTERM_PROP_MOUSE_NONE) {
        VTermModifier m = mods(ev->mod);
        vterm_mouse_move(t->vt, row, col, m);
        if (wheel) vterm_mouse_button(t->vt, wheel > 0 ? 4 : 5, true, m);
        else if (ev->key == TB_KEY_MOUSE_RELEASE) for (int b = 1; b <= 3; b++) vterm_mouse_button(t->vt, b, false, m);
        else if (!motion) vterm_mouse_button(t->vt, ev->key == TB_KEY_MOUSE_LEFT ? 1 : ev->key == TB_KEY_MOUSE_MIDDLE ? 2 : 3, true, m);
        return false;
    }
    if (wheel && t->alt) { // pagers and editors without mouse support
        for (int i = 0; i < 3; i++) vterm_keyboard_key(t->vt, wheel > 0 ? VTERM_KEY_UP : VTERM_KEY_DOWN, VTERM_MOD_NONE);
        return false;
    }
    if (wheel) { vt_scroll(t, wheel * 3); return false; }
    if (ev->key == TB_KEY_MOUSE_RELEASE) {
        bool done = t->selecting && t->has_sel;
        t->selecting = false;
        return done;
    }
    if (ev->key != TB_KEY_MOUSE_LEFT) return false;
    long line = t->total - t->scroll + row;
    if (!motion) {
        t->selecting = true;
        t->has_sel = false;
        t->sel_row[0] = line;
        t->sel_col[0] = col;
    } else if (t->selecting) {
        t->has_sel = true;
        t->sel_row[1] = line;
        t->sel_col[1] = col;
    }
    return false;
}

// --- Output ---------------------------------------------------------------

static bool get_cell(const Vt *t, long line, int col, VTermScreenCell *c) {
    if (line >= t->total) return vterm_screen_get_cell(t->screen, (VTermPos){line - t->total, col}, c);
    long i = line - (t->total - t->nhist);
    if (i < 0) return false;
    const Line *l = &t->hist[(t->head + i) % MAX_HISTORY];
    if (col >= l->n) return false;
    *c = l->cells[col];
    return true;
}

static bool in_sel(const Vt *t, long line, int col) {
    if (!t->has_sel) return false;
    int a = t->sel_row[0] < t->sel_row[1] || (t->sel_row[0] == t->sel_row[1] && t->sel_col[0] <= t->sel_col[1]) ? 0 : 1;
    long r0 = t->sel_row[a], r1 = t->sel_row[!a];
    return (line > r0 || (line == r0 && col >= t->sel_col[a])) && (line < r1 || (line == r1 && col <= t->sel_col[!a]));
}

char *vt_selection(const Vt *t, size_t *n) {
    *n = 0;
    if (!t->has_sel) return NULL;
    long r0 = t->sel_row[0] < t->sel_row[1] ? t->sel_row[0] : t->sel_row[1], r1 = t->sel_row[0] + t->sel_row[1] - r0;
    char *s = NULL;
    size_t cap = 0;
    for (long r = r0; r <= r1; r++) {
        size_t end = *n; // after the last non-blank cell
        for (int c = 0; c < t->cols; c++) {
            VTermScreenCell cell = {0};
            if (!in_sel(t, r, c)) continue;
            get_cell(t, r, c, &cell);
            if (cell.chars[0] == (uint32_t)-1) continue; // right half of a wide character
            if (*n + 4 * VTERM_MAX_CHARS_PER_CELL + 2 > cap) s = xrealloc(s, cap = cap * 2 + 256);
            if (!cell.chars[0]) { s[(*n)++] = ' '; continue; }
            for (int i = 0; i < VTERM_MAX_CHARS_PER_CELL && cell.chars[i]; i++) *n += u8_encode(cell.chars[i], s + *n);
            if (cell.chars[0] != ' ') end = *n;
        }
        *n = end;
        if (r < r1) {
            if (*n + 2 > cap) s = xrealloc(s, cap = cap * 2 + 256);
            s[(*n)++] = '\n';
        }
    }
    return s;
}

const char *vt_name(Vt *t) {
    struct timespec now;
    clock_gettime(CLOCK_MONOTONIC, &now);
    if (*t->name && now.tv_sec == t->name_at.tv_sec && now.tv_nsec - t->name_at.tv_nsec < 300000000) return t->name;
    t->name_at = now;
    char path[64];
    pid_t fg = tcgetpgrp(t->fd);
    snprintf(path, sizeof path, "/proc/%d/comm", fg > 0 ? fg : t->pid);
    FILE *f = fopen(path, "r");
    if (f) {
        if (fgets(t->name, sizeof t->name, f)) t->name[strcspn(t->name, "\n")] = 0;
        fclose(f);
    }
    if (!*t->name) strcpy(t->name, "terminal");
    return t->name;
}

bool vt_busy(const Vt *t) {
    pid_t fg = tcgetpgrp(t->fd);
    return fg > 0 && fg != t->pid;
}

static uintattr_t color(const Vt *t, VTermColor c, uintattr_t dflt) {
    if (VTERM_COLOR_IS_DEFAULT_FG(&c) || VTERM_COLOR_IS_DEFAULT_BG(&c)) return dflt;
    vterm_screen_convert_color_to_rgb(t->screen, &c);
    return term_rgb((uint32_t)c.rgb.red << 16 | c.rgb.green << 8 | c.rgb.blue);
}

void vt_draw(Vt *t, int x, int y, bool focused, uintattr_t fg, uintattr_t bg, uintattr_t sel) {
    for (int r = 0; r < t->rows; r++) {
        long line = t->total - t->scroll + r;
        for (int c = 0; c < t->cols; c++) {
            VTermScreenCell cell;
            uintattr_t f = fg, b = bg;
            uint32_t ch = ' ';
            bool have = get_cell(t, line, c, &cell);
            if (have) {
                if (cell.chars[0] == (uint32_t)-1) continue;
                f = color(t, cell.fg, fg);
                b = color(t, cell.bg, bg);
                if (cell.attrs.reverse) { uintattr_t s = f; f = b; b = s; }
                if (cell.attrs.conceal) f = b;
                f |= (cell.attrs.bold ? TB_BOLD : 0) | (cell.attrs.italic ? TB_ITALIC : 0) |
                     (cell.attrs.underline ? TB_UNDERLINE : 0);
                if (cell.chars[0]) ch = cell.chars[0];
                if (cell.width == 2 && c + 1 >= t->cols) ch = ' ';
            }
            if (in_sel(t, line, c)) b = sel;
            tb_set_cell(x + c, y + r, ch, f, b);
            if (have && cell.chars[0])
                for (int i = 1; i < VTERM_MAX_CHARS_PER_CELL && cell.chars[i]; i++) tb_extend_cell(x + c, y + r, cell.chars[i]);
        }
    }
    if (!focused || !t->cursor_visible || t->scroll) return;
    VTermPos p;
    vterm_state_get_cursorpos(vterm_obtain_state(t->vt), &p);
    tb_set_cursor(x + (p.col < t->cols ? p.col : t->cols - 1), y + p.row);
}
