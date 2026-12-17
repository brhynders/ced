#include "doc.h"
#include "term.h"
#include <ctype.h>
#include <errno.h>
#include <fcntl.h>
#include <sys/stat.h>

#define MAX_FILE (256u << 20)
#define MAX_SYNTAX (4u << 20)

static void on_edit(void *ctx, const Edit *e) {
    Doc *d = ctx;
    if (d->syn) syn_edit(d->syn, e);
    if (d->edited) d->edited(d, e);
}

static void detect_indent(Doc *d) {
    d->tabw = 4;
    d->use_tabs = !strcmp(lang_name(d->lang), "Go") || !strcmp(lang_name(d->lang), "Makefile");
    size_t tabs = 0, spaces = 0, w2 = 0;
    for (size_t l = 0; l < d->buf.nlines && l < 2000; l++) {
        const char *s = d->buf.data + d->buf.lines[l]; // NUL terminated, so scanning is safe
        size_t n = strspn(s, " ");
        if (*s == '\t') tabs++;
        else if (n >= 2 && s[n] != '*' && s[n] != '\n') {
            spaces++;
            w2 += n % 4 == 2;
        }
    }
    if (tabs || spaces) d->use_tabs = tabs > spaces;
    if (!d->use_tabs && w2 * 4 > spaces) d->tabw = 2;
}

static void set_lang(Doc *d) {
    syn_free(d->syn);
    d->lang = lang_for_path(d->path);
    d->syn = d->buf.len <= MAX_SYNTAX ? syn_new(d->lang) : NULL;
}

// Reads a whole file, converting CRLF if every newline is one.
static char *read_file(const char *path, size_t *len, bool *crlf, struct timespec *mtime, const char **err) {
    int fd = open(path, O_RDONLY | O_CLOEXEC | O_NONBLOCK);
    struct stat st;
    if (fd < 0 || fstat(fd, &st)) {
        *err = strerror(errno);
        if (fd >= 0) close(fd);
        return NULL;
    }
    *err = !S_ISREG(st.st_mode) ? "not a regular file" : st.st_size > MAX_FILE ? "file too large" : NULL;
    if (*err) { close(fd); return NULL; }
    char *s = xrealloc(NULL, st.st_size + 1);
    size_t n = 0;
    while (n < (size_t)st.st_size) {
        ssize_t r = read(fd, s + n, st.st_size - n);
        if (r < 0 && errno == EINTR) continue;
        if (r < 0) { *err = strerror(errno); close(fd); free(s); return NULL; }
        if (!r) break;
        n += r;
    }
    close(fd);
    if (memchr(s, 0, n)) { *err = "binary file"; free(s); return NULL; }
    size_t lf = 0, cr = 0;
    for (size_t i = 0; i < n; i++)
        if (s[i] == '\n') { lf++; cr += i && s[i - 1] == '\r'; }
    *crlf = lf && lf == cr;
    if (*crlf) {
        size_t w = 0;
        for (size_t i = 0; i < n; i++)
            if (!(s[i] == '\r' && i + 1 < n && s[i + 1] == '\n')) s[w++] = s[i];
        n = w;
    }
    *len = n;
    *mtime = st.st_mtim;
    return s;
}

Doc *doc_open(const char *path, const char **err) {
    Doc *d = xrealloc(NULL, sizeof *d);
    *d = (Doc){.goal = -1, .follow = true};
    char *s = NULL;
    size_t n = 0;
    *err = NULL;
    if (path && !(s = read_file(path, &n, &d->crlf, &d->mtime, err))) {
        if (access(path, F_OK) == 0 || errno != ENOENT) { free(d); return NULL; }
        *err = NULL;
    }
    buf_init(&d->buf, s ? s : "", n);
    free(s);
    d->buf.on_edit = on_edit;
    d->buf.ctx = d;
    if (path) d->path = xstrdup(path);
    set_lang(d);
    detect_indent(d);
    return d;
}

void doc_free(Doc *d) {
    syn_free(d->syn);
    buf_free(&d->buf);
    free(d->path);
    free(d);
}

void doc_set_path(Doc *d, const char *path) {
    free(d->path);
    d->path = path ? xstrdup(path) : NULL;
    d->mtime = (struct timespec){0};
    set_lang(d);
}

const char *doc_name(const Doc *d) {
    if (!d->path) return "Untitled";
    const char *s = strrchr(d->path, '/');
    return s ? s + 1 : d->path;
}

bool doc_changed_on_disk(const Doc *d) {
    struct stat st;
    if (!d->path || stat(d->path, &st)) return false;
    return st.st_mtim.tv_sec != d->mtime.tv_sec || st.st_mtim.tv_nsec != d->mtime.tv_nsec;
}

static bool write_all(int fd, const char *s, size_t n) {
    while (n) {
        ssize_t r = write(fd, s, n);
        if (r < 0 && errno == EINTR) continue;
        if (r <= 0) return false;
        s += r;
        n -= r;
    }
    return true;
}

bool doc_save(Doc *d, const char **err) {
    const char *s = d->buf.data;
    size_t n = d->buf.len;
    char *conv = NULL;
    if (d->crlf) {
        conv = xrealloc(NULL, n + d->buf.nlines);
        size_t w = 0;
        for (size_t i = 0; i < n; i++) {
            if (s[i] == '\n') conv[w++] = '\r';
            conv[w++] = s[i];
        }
        s = conv;
        n = w;
    }

    // Write a sibling temp file and rename it over the target, so a crash or a
    // full disk can't leave a truncated file. Symlinks are resolved first.
    char *real = realpath(d->path, NULL);
    const char *target = real ? real : d->path;
    char *tmp = xrealloc(NULL, strlen(target) + 8);
    sprintf(tmp, "%s.XXXXXX", target);
    struct stat st;
    bool exists = stat(target, &st) == 0;
    bool ok = false, denied = exists && access(target, W_OK) != 0;
    // Renaming would detach hard links and lose foreign ownership: write in place.
    bool in_place = exists && (st.st_nlink > 1 || st.st_uid != geteuid() || st.st_gid != getegid());
    int fd = denied || in_place ? -1 : mkstemp(tmp);
    if (fd >= 0) {
        mode_t um = umask(0);
        umask(um);
        ok = fchmod(fd, exists ? st.st_mode & 07777 : 0666 & ~um) == 0 && write_all(fd, s, n) && fsync(fd) == 0;
        int e = errno;
        ok = close(fd) == 0 && ok;
        if (ok) ok = rename(tmp, target) == 0;
        else errno = e;
        if (!ok) { e = errno; unlink(tmp); errno = e; }
    } else if (!denied) {
        fd = open(target, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, 0666);
        if (fd >= 0) {
            ok = write_all(fd, s, n);
            ok = close(fd) == 0 && ok;
        }
    } else errno = EACCES;

    if (ok) {
        if (stat(target, &st) == 0) d->mtime = st.st_mtim;
        buf_mark_saved(&d->buf);
    } else *err = strerror(errno);
    free(tmp);
    free(real);
    free(conv);
    return ok;
}

bool doc_reload(Doc *d, const char **err) {
    size_t n;
    bool crlf;
    struct timespec mt;
    char *s = read_file(d->path, &n, &crlf, &mt, err);
    if (!s) return false;
    // Replace only the differing middle so the cursor stays put.
    Buffer *b = &d->buf;
    size_t lim = n < b->len ? n : b->len, p = 0, q = 0;
    while (p < lim && s[p] == b->data[p]) p++;
    while (q < lim - p && s[n - 1 - q] == b->data[b->len - 1 - q]) q++;
    size_t line = buf_line_of(b, d->pos);
    int col = doc_col(d, d->pos);
    buf_begin(b);
    buf_replace(b, p, b->len - p - q, s + p, n - p - q, d->pos);
    buf_end(b);
    buf_mark_saved(b);
    free(s);
    d->crlf = crlf;
    d->mtime = mt;
    d->pos = d->anchor = doc_pos_at(d, line < b->nlines ? line : b->nlines - 1, col);
    return true;
}

// --- Cursor ---------------------------------------------------------------

bool doc_sel(const Doc *d, size_t *a, size_t *b) {
    *a = d->pos < d->anchor ? d->pos : d->anchor;
    *b = d->pos < d->anchor ? d->anchor : d->pos;
    return *a != *b;
}

// Steps treat zero-width code points as part of the preceding character.
static size_t next_char(const Buffer *b, size_t p) {
    uint32_t cp;
    if (p >= b->len) return b->len;
    p += u8_decode(b->data + p, b->len - p, &cp);
    while (p < b->len && (unsigned char)b->data[p] >= 0x80) {
        size_t n = u8_decode(b->data + p, b->len - p, &cp);
        if (term_cpwidth(cp, 0, 1)) break;
        p += n;
    }
    return p;
}

static size_t prev_char(const Buffer *b, size_t p) {
    while (p) {
        size_t q = p - 1;
        while (q && p - q < 4 && ((unsigned char)b->data[q] & 0xc0) == 0x80) q--;
        uint32_t cp;
        if (q + u8_decode(b->data + q, p - q, &cp) != p) { q = p - 1; cp = 0xfffd; }
        p = q;
        if (cp < 0x80 || term_cpwidth(cp, 0, 1)) break;
    }
    return p;
}

static int char_class(char c) {
    if (isspace((unsigned char)c)) return 0;
    return isalnum((unsigned char)c) || c == '_' || (c & 0x80) ? 1 : 2;
}

static size_t word_right(const Buffer *b, size_t p) {
    const char *s = b->data;
    if (p < b->len && s[p] == '\n') return p + 1;
    int c = p < b->len ? char_class(s[p]) : 0;
    while (c && p < b->len && char_class(s[p]) == c) p++;
    while (p < b->len && s[p] != '\n' && !char_class(s[p])) p++;
    return p;
}

static size_t word_left(const Buffer *b, size_t p) {
    const char *s = b->data;
    if (p && s[p - 1] == '\n') return p - 1;
    while (p && s[p - 1] != '\n' && !char_class(s[p - 1])) p--;
    int c = p ? char_class(s[p - 1]) : 0;
    while (c && p && char_class(s[p - 1]) == c) p--;
    return p;
}

int doc_col(const Doc *d, size_t pos) {
    size_t p = d->buf.lines[buf_line_of(&d->buf, pos)];
    int col = 0;
    while (p < pos) {
        uint32_t cp;
        p += u8_decode(d->buf.data + p, d->buf.len - p, &cp);
        col += term_cpwidth(cp, col, d->tabw);
    }
    return col;
}

size_t doc_pos_at(const Doc *d, size_t line, int target) {
    size_t p = d->buf.lines[line], end = buf_line_end(&d->buf, line);
    int col = 0;
    while (p < end) {
        uint32_t cp;
        size_t n = u8_decode(d->buf.data + p, end - p, &cp);
        int w = term_cpwidth(cp, col, d->tabw);
        if (w && col + w > target) break;
        p += n;
        col += w;
    }
    return p;
}

void doc_goto(Doc *d, size_t pos, bool extend) {
    d->pos = pos < d->buf.len ? pos : d->buf.len;
    if (!extend) d->anchor = d->pos;
    d->goal = -1;
    d->follow = true;
    buf_break_merge(&d->buf);
}

static size_t move_target(Doc *d, Move m, int page) {
    const Buffer *b = &d->buf;
    size_t p = d->pos, line = buf_line_of(b, p);
    switch (m) {
    case MV_LEFT: return prev_char(b, p);
    case MV_RIGHT: return next_char(b, p);
    case MV_WORD_LEFT: return word_left(b, p);
    case MV_WORD_RIGHT: return word_right(b, p);
    case MV_TOP: return 0;
    case MV_BOTTOM: return b->len;
    case MV_END: return buf_line_end(b, line);
    case MV_HOME: { // toggles between first non-blank and column 0
        size_t s = b->lines[line], e = buf_line_end(b, line), i = s;
        while (i < e && (b->data[i] == ' ' || b->data[i] == '\t')) i++;
        return p == i ? s : i;
    }
    default: break;
    }
    size_t step = m == MV_PGUP || m == MV_PGDN ? (size_t)(page > 1 ? page : 1) : 1;
    if (m == MV_UP || m == MV_PGUP) {
        if (!line) return 0;
        line = line > step ? line - step : 0;
    } else {
        if (line + 1 == b->nlines) return b->len;
        line = line + step < b->nlines ? line + step : b->nlines - 1;
    }
    return doc_pos_at(d, line, d->goal);
}

void doc_move(Doc *d, Move m, bool extend, int page) {
    size_t a, b;
    bool vertical = m == MV_UP || m == MV_DOWN || m == MV_PGUP || m == MV_PGDN;
    if (!extend && (m == MV_LEFT || m == MV_RIGHT) && doc_sel(d, &a, &b)) {
        doc_goto(d, m == MV_LEFT ? a : b, false);
        return;
    }
    if (vertical && d->goal < 0) d->goal = doc_col(d, d->pos);
    int goal = d->goal;
    doc_goto(d, move_target(d, m, page), extend);
    if (vertical) d->goal = goal;
}

void doc_select_word(Doc *d) {
    const Buffer *b = &d->buf;
    size_t s = d->pos, e = d->pos;
    if (s == b->len || b->data[s] == '\n') return;
    int c = char_class(b->data[s]);
    while (s && b->data[s - 1] != '\n' && char_class(b->data[s - 1]) == c) s--;
    while (e < b->len && b->data[e] != '\n' && char_class(b->data[e]) == c) e++;
    d->anchor = s;
    d->pos = e;
}

// --- Editing --------------------------------------------------------------

void doc_insert(Doc *d, const char *s, size_t n) {
    size_t a, b;
    doc_sel(d, &a, &b);
    buf_replace(&d->buf, a, b - a, s, n, d->pos);
    d->pos = d->anchor = a + n;
    d->goal = -1;
    d->follow = true;
}

static size_t blank_prefix(const Buffer *b, size_t from, size_t to) {
    size_t i = from;
    while (i < to && (b->data[i] == ' ' || b->data[i] == '\t')) i++;
    return i - from;
}

// Bytes of leading whitespace forming one indent level.
static size_t indent_len(const Doc *d, size_t start, size_t end) {
    const char *s = d->buf.data + start;
    size_t n = 0;
    if (start < end && *s == '\t') return 1;
    while (start + n < end && n < (size_t)d->tabw && s[n] == ' ') n++;
    return n;
}

void doc_type(Doc *d, uint32_t cp) {
    char u[4];
    size_t a, b;
    if ((cp == '}' || cp == ')' || cp == ']') && !doc_sel(d, &a, &b)) {
        // A closer typed on a blank line drops one indent level.
        size_t s = d->buf.lines[buf_line_of(&d->buf, d->pos)];
        size_t n = indent_len(d, s, d->pos);
        if (n && blank_prefix(&d->buf, s, d->pos) == d->pos - s) {
            char c = (char)cp;
            buf_begin(&d->buf);
            size_t cur = d->pos;
            buf_replace(&d->buf, s, n, "", 0, cur);
            d->pos = d->anchor = cur - n;
            doc_insert(d, &c, 1);
            buf_end(&d->buf);
            return;
        }
    }
    doc_insert(d, u, u8_encode(cp, u));
}

void doc_newline(Doc *d) {
    const Buffer *b = &d->buf;
    size_t a, e;
    doc_sel(d, &a, &e);
    size_t ls = b->lines[buf_line_of(b, a)], ind = blank_prefix(b, ls, a);
    char prev = a > ls ? b->data[a - 1] : 0, next = e < b->len ? b->data[e] : 0;
    bool open = prev && strchr("{([", prev);
    bool deeper = open || (prev == ':' && !strcmp(lang_name(d->lang), "Python"));
    bool split = open && next && strchr("})]", next); // {|} puts the closer on its own line
    size_t unit = deeper ? (d->use_tabs ? 1 : d->tabw) : 0;
    char *s = xrealloc(NULL, 2 * ind + unit + 2);
    size_t n = 0;
    s[n++] = '\n';
    memcpy(s + n, b->data + ls, ind);
    n += ind;
    memset(s + n, d->use_tabs ? '\t' : ' ', unit);
    n += unit;
    size_t cursor = n;
    if (split) {
        s[n++] = '\n';
        memcpy(s + n, b->data + ls, ind);
        n += ind;
    }
    buf_break_merge(&d->buf);
    doc_insert(d, s, n);
    d->pos = d->anchor = a + cursor;
    free(s);
}

void doc_delete(Doc *d, Move m) {
    size_t a, b;
    if (!doc_sel(d, &a, &b)) {
        size_t t = move_target(d, m, 0);
        size_t ls = d->buf.lines[buf_line_of(&d->buf, d->pos)];
        // Backspace inside space indentation removes one level.
        if (m == MV_LEFT && !d->use_tabs && d->pos > ls && blank_prefix(&d->buf, ls, d->pos) == d->pos - ls &&
            !memchr(d->buf.data + ls, '\t', d->pos - ls))
            t = d->pos - ((d->pos - ls - 1) % d->tabw + 1);
        a = t < d->pos ? t : d->pos;
        b = t < d->pos ? d->pos : t;
    }
    buf_replace(&d->buf, a, b - a, "", 0, d->pos);
    d->pos = d->anchor = a;
    d->goal = -1;
    d->follow = true;
}

// Runs an edit on every line touched by the selection, keeping it selected.
// fn returns the byte delta it applied at position *at.
typedef long (*LineFn)(Doc *d, size_t line, size_t *at, void *arg);

static void each_line(Doc *d, LineFn fn, void *arg) {
    size_t a, b;
    bool sel = doc_sel(d, &a, &b);
    size_t l0 = buf_line_of(&d->buf, a), l1 = buf_line_of(&d->buf, b);
    if (sel && l1 > l0 && d->buf.lines[l1] == b) l1--; // selection ending at column 0
    buf_begin(&d->buf);
    for (size_t l = l0; l <= l1; l++) {
        size_t at = 0;
        long delta = fn(d, l, &at, arg);
        size_t *ends[] = {&d->pos, &d->anchor};
        for (int i = 0; i < 2; i++) {
            if (delta > 0 && *ends[i] >= at && !(sel && *ends[i] == a && at == a)) *ends[i] += delta;
            else if (delta < 0 && *ends[i] > at) *ends[i] -= *ends[i] - at < (size_t)-delta ? *ends[i] - at : (size_t)-delta;
        }
    }
    buf_end(&d->buf);
    d->goal = -1;
    d->follow = true;
}

static long indent_line(Doc *d, size_t l, size_t *at, void *arg) {
    (void)arg;
    *at = d->buf.lines[l];
    if (*at == buf_line_end(&d->buf, l)) return 0;
    char s[16];
    size_t n = d->use_tabs ? 1 : d->tabw;
    memset(s, d->use_tabs ? '\t' : ' ', n);
    buf_replace(&d->buf, *at, 0, s, n, d->pos);
    return n;
}

static long dedent_line(Doc *d, size_t l, size_t *at, void *arg) {
    (void)arg;
    *at = d->buf.lines[l];
    size_t n = indent_len(d, *at, buf_line_end(&d->buf, l));
    buf_replace(&d->buf, *at, n, "", 0, d->pos);
    return -(long)n;
}

void doc_indent(Doc *d) {
    size_t a, b;
    if (doc_sel(d, &a, &b) && buf_line_of(&d->buf, a) != buf_line_of(&d->buf, b)) {
        each_line(d, indent_line, NULL);
        return;
    }
    if (d->use_tabs) { doc_insert(d, "\t", 1); return; }
    char s[16];
    size_t n = d->tabw - doc_col(d, a) % d->tabw;
    memset(s, ' ', n);
    doc_insert(d, s, n);
}

void doc_dedent(Doc *d) { each_line(d, dedent_line, NULL); }

typedef struct { const char *mark; bool remove, all; size_t col; } Comment;

static long comment_line(Doc *d, size_t l, size_t *at, void *arg) {
    Comment *c = arg;
    Buffer *b = &d->buf;
    size_t s = b->lines[l], e = buf_line_end(b, l), n = strlen(c->mark);
    size_t ind = blank_prefix(b, s, e);
    *at = s + ind;
    if (s + ind == e) return 0;
    if (c->remove) {
        if (b->data[*at + n] == ' ') n++;
        buf_replace(b, *at, n, "", 0, d->pos);
        return -(long)n;
    }
    *at = s + c->col;
    char m[8];
    int len = snprintf(m, sizeof m, "%s ", c->mark);
    buf_replace(b, *at, 0, m, len, d->pos);
    return len;
}

void doc_toggle_comment(Doc *d) {
    Comment c = {.mark = lang_comment(d->lang), .remove = true, .col = SIZE_MAX};
    if (!c.mark) return;
    const Buffer *b = &d->buf;
    size_t a, e;
    bool sel = doc_sel(d, &a, &e);
    size_t l0 = buf_line_of(b, a), l1 = buf_line_of(b, e);
    if (sel && l1 > l0 && b->lines[l1] == e) l1--;
    for (size_t l = l0; l <= l1; l++) {
        size_t s = b->lines[l], end = buf_line_end(b, l), ind = blank_prefix(b, s, end);
        if (s + ind == end) continue;
        if (ind < c.col) c.col = ind;
        if (strncmp(b->data + s + ind, c.mark, strlen(c.mark))) c.remove = false;
    }
    if (c.col != SIZE_MAX) each_line(d, comment_line, &c);
}

void doc_undo(Doc *d, bool redo) {
    if (!(redo ? buf_redo : buf_undo)(&d->buf, &d->pos)) return;
    d->anchor = d->pos;
    d->goal = -1;
    d->follow = true;
}

// --- Search ---------------------------------------------------------------

bool smart_icase(const char *q) {
    for (; *q; q++)
        if (isupper((unsigned char)*q)) return false;
    return true;
}

bool doc_match_at(const Doc *d, const char *q, size_t qn, bool icase, size_t pos) {
    if (!qn || pos + qn > d->buf.len) return false;
    const char *s = d->buf.data + pos;
    if (!icase) return !memcmp(s, q, qn);
    for (size_t i = 0; i < qn; i++)
        if (tolower((unsigned char)s[i]) != (unsigned char)q[i]) return false;
    return true;
}

size_t doc_find(const Doc *d, const char *q, size_t from, bool back) {
    size_t n = d->buf.len + 1, qn = strlen(q);
    bool icase = smart_icase(q);
    for (size_t i = 0; i < n; i++) {
        size_t p = back ? (from + n - i) % n : (from + i) % n;
        if (doc_match_at(d, q, qn, icase, p)) return p;
    }
    return SIZE_MAX;
}
