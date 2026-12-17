#include "syntax.h"
#include <regex.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <tree_sitter/api.h>

const TSLanguage *tree_sitter_c(void), *tree_sitter_python(void), *tree_sitter_javascript(void),
    *tree_sitter_go(void), *tree_sitter_json(void);

// Highlight queries are compiled into the binary with C23 #embed.
static const char q_c[] = {
#embed "vendor/tree-sitter-c/queries/highlights.scm" suffix(,)
0};
static const char q_python[] = {
#embed "vendor/tree-sitter-python/queries/highlights.scm" suffix(,)
0};
static const char q_javascript[] = {
#embed "vendor/tree-sitter-javascript/queries/highlights.scm" suffix(, '\n',)
#embed "vendor/tree-sitter-javascript/queries/highlights-jsx.scm" suffix(, '\n',)
#embed "vendor/tree-sitter-javascript/queries/highlights-params.scm" suffix(,)
0};
static const char q_go[] = {
#embed "vendor/tree-sitter-go/queries/highlights.scm" suffix(,)
0};
static const char q_json[] = {
#embed "vendor/tree-sitter-json/queries/highlights.scm" suffix(,)
0};

typedef enum { P_EQ, P_MATCH, P_ANY_OF } PredOp;

typedef struct {
    uint32_t pattern, capture;
    PredOp op;
    bool negate;
    regex_t re;
    char **strs; // P_EQ / P_ANY_OF alternatives
    size_t nstrs;
    int64_t capture2; // P_EQ against another capture, else -1
} Pred;

struct Lang {
    const char *name, *comment;
    const char *match; // space separated: ".ext" or exact file names
    const TSLanguage *(*fn)(void);
    const char *query_src;
    // Filled lazily on first use:
    bool loaded;
    TSQuery *query;
    uint8_t *styles; // by capture id
    Pred *preds;
    size_t npreds;
};

static Lang langs[] = {
    {"C", "//", ".c .h", tree_sitter_c, q_c},
    {"Python", "#", ".py .pyi", tree_sitter_python, q_python},
    {"JavaScript", "//", ".js .jsx .mjs .cjs", tree_sitter_javascript, q_javascript},
    {"Go", "//", ".go", tree_sitter_go, q_go},
    {"JSON", NULL, ".json", tree_sitter_json, q_json},
    // No grammar yet, but comment toggling works:
    {"C++", "//", ".cpp .cc .cxx .hpp .hh", NULL, NULL},
    {"TypeScript", "//", ".ts .tsx", NULL, NULL},
    {"Rust", "//", ".rs", NULL, NULL},
    {"Shell", "#", ".sh .bash .zsh .bashrc .zshrc .profile", NULL, NULL},
    {"Makefile", "#", "Makefile makefile GNUmakefile .mk", NULL, NULL},
    {"Config", "#", ".toml .yaml .yml .conf .gitignore Dockerfile", NULL, NULL},
    {"Markdown", NULL, ".md", NULL, NULL},
};
static const Lang plain = {.name = "Plain Text"};

const Lang *lang_for_path(const char *path) {
    if (!path) return &plain;
    const char *base = strrchr(path, '/');
    base = base ? base + 1 : path;
    const char *ext = strrchr(base, '.');
    for (size_t i = 0; i < sizeof langs / sizeof *langs; i++) {
        for (const char *m = langs[i].match; *m;) {
            size_t n = strcspn(m, " ");
            if (strlen(base) == n && !memcmp(base, m, n)) return &langs[i];
            if (ext && strlen(ext) == n && !strncasecmp(ext, m, n)) return &langs[i];
            m += n + (m[n] == ' ');
        }
    }
    return &plain;
}

const char *lang_name(const Lang *l) { return l->name; }
const char *lang_comment(const Lang *l) { return l->comment; }

static uint8_t style_for(const char *name) {
    static const struct { const char *prefix; Style st; } map[] = {
        {"comment", ST_COMMENT}, {"keyword", ST_KEYWORD}, {"tag", ST_KEYWORD},
        {"string.special.key", ST_KEY}, {"string", ST_STRING}, {"escape", ST_ESCAPE},
        {"number", ST_NUMBER}, {"constant", ST_CONSTANT}, {"function", ST_FUNCTION},
        {"constructor", ST_TYPE}, {"type", ST_TYPE}, {"property", ST_PROPERTY},
        {"attribute", ST_PROPERTY}, {"variable.parameter", ST_PARAM},
        {"variable.builtin", ST_CONSTANT}, {"operator", ST_OPERATOR},
        {"punctuation", ST_PUNCT}, {"delimiter", ST_PUNCT},
    };
    for (size_t i = 0; i < sizeof map / sizeof *map; i++)
        if (!strncmp(name, map[i].prefix, strlen(map[i].prefix))) return map[i].st;
    return ST_NONE;
}

// Queries use Perl classes (\d \w \s), which POSIX regexes lack.
static bool compile_regex(regex_t *re, const char *p) {
    char *out = xrealloc(NULL, strlen(p) * 12 + 1), *o = out;
    bool in_set = false;
    for (; *p; p++) {
        const char *cls = NULL;
        if (*p == '\\' && p[1]) {
            cls = p[1] == 'd' ? "0-9" : p[1] == 'w' ? "A-Za-z0-9_" : p[1] == 's' ? " \t\r\n" : NULL;
            if (cls) o += sprintf(o, in_set ? "%s" : "[%s]", cls);
            else { *o++ = *p; *o++ = p[1]; }
            p++;
            continue;
        }
        if (*p == '[') in_set = true;
        else if (*p == ']') in_set = false;
        *o++ = *p;
    }
    *o = 0;
    bool ok = regcomp(re, out, REG_EXTENDED) == 0;
    free(out);
    return ok;
}

static void load_preds(Lang *l) {
    for (uint32_t pat = 0; pat < ts_query_pattern_count(l->query); pat++) {
        uint32_t n, len;
        const TSQueryPredicateStep *s = ts_query_predicates_for_pattern(l->query, pat, &n);
        for (uint32_t i = 0; i < n;) {
            uint32_t end = i;
            while (end < n && s[end].type != TSQueryPredicateStepTypeDone) end++;
            const TSQueryPredicateStep *a = s + i;
            uint32_t argc = end - i;
            i = end + 1;
            if (argc < 3 || a[0].type != TSQueryPredicateStepTypeString || a[1].type != TSQueryPredicateStepTypeCapture)
                continue; // e.g. (#is-not? local): needs scope analysis, treated as true
            const char *op = ts_query_string_value_for_id(l->query, a[0].value_id, &len);
            Pred p = {.pattern = pat, .capture = a[1].value_id, .capture2 = -1};
            if (!strncmp(op, "not-", 4)) { p.negate = true; op += 4; }
            if (!strcmp(op, "match?")) {
                p.op = P_MATCH;
                if (!compile_regex(&p.re, ts_query_string_value_for_id(l->query, a[2].value_id, &len))) continue;
            } else if (!strcmp(op, "eq?") || !strcmp(op, "any-of?")) {
                p.op = *op == 'e' ? P_EQ : P_ANY_OF;
                if (a[2].type == TSQueryPredicateStepTypeCapture) p.capture2 = a[2].value_id;
                else {
                    p.strs = xrealloc(NULL, (argc - 2) * sizeof *p.strs);
                    for (uint32_t k = 2; k < argc; k++)
                        p.strs[p.nstrs++] = (char *)ts_query_string_value_for_id(l->query, a[k].value_id, &len);
                }
            } else continue;
            l->preds = xrealloc(l->preds, (l->npreds + 1) * sizeof *l->preds);
            l->preds[l->npreds++] = p;
        }
    }
}

static bool lang_load(Lang *l) {
    if (l->loaded) return l->query;
    l->loaded = true;
    uint32_t off;
    TSQueryError err;
    l->query = ts_query_new(l->fn(), l->query_src, strlen(l->query_src), &off, &err);
    if (!l->query) return false;
    uint32_t n = ts_query_capture_count(l->query), len;
    l->styles = xrealloc(NULL, n);
    for (uint32_t i = 0; i < n; i++) l->styles[i] = style_for(ts_query_capture_name_for_id(l->query, i, &len));
    load_preds(l);
    return true;
}

struct Syntax {
    const Lang *lang;
    TSParser *parser;
    TSTree *tree;
    TSQueryCursor *cursor;
    bool stale;
};

Syntax *syn_new(const Lang *cl) {
    Lang *l = (Lang *)cl; // entries in langs[] are mutable
    if (!l->fn || !lang_load(l)) return NULL;
    Syntax *s = xrealloc(NULL, sizeof *s);
    *s = (Syntax){.lang = l, .parser = ts_parser_new(), .cursor = ts_query_cursor_new(), .stale = true};
    ts_parser_set_language(s->parser, l->fn());
    return s;
}

void syn_free(Syntax *s) {
    if (!s) return;
    if (s->tree) ts_tree_delete(s->tree);
    ts_query_cursor_delete(s->cursor);
    ts_parser_delete(s->parser);
    free(s);
}

void syn_edit(Syntax *s, const Edit *e) {
    s->stale = true;
    if (!s->tree) return;
#define PT(p) {(uint32_t)(p).row, (uint32_t)(p).col}
    TSInputEdit ie = {e->start, e->old_end, e->new_end, PT(e->start_pt), PT(e->old_end_pt), PT(e->new_end_pt)};
#undef PT
    ts_tree_edit(s->tree, &ie);
}

static const TSNode *find_capture(const TSQueryMatch *m, uint32_t id) {
    for (uint16_t i = 0; i < m->capture_count; i++)
        if (m->captures[i].index == id) return &m->captures[i].node;
    return NULL;
}

static bool pred_ok(const Pred *p, const TSQueryMatch *m, const char *text) {
    const TSNode *n = find_capture(m, p->capture);
    if (!n) return true;
    size_t a = ts_node_start_byte(*n), len = ts_node_end_byte(*n) - a;
    bool r = false;
    if (p->op == P_MATCH) {
        regmatch_t rm = {.rm_so = a, .rm_eo = a + len};
        // REG_STARTEND: match inside the buffer without copying (glibc, BSD).
        r = regexec(&p->re, text, 1, &rm, REG_STARTEND) == 0;
    } else if (p->capture2 >= 0) {
        const TSNode *o = find_capture(m, p->capture2);
        if (!o) return true;
        size_t oa = ts_node_start_byte(*o);
        r = ts_node_end_byte(*o) - oa == len && !memcmp(text + a, text + oa, len);
    } else {
        for (size_t i = 0; i < p->nstrs && !r; i++)
            r = strlen(p->strs[i]) == len && !memcmp(text + a, p->strs[i], len);
    }
    return r != p->negate;
}

typedef struct { uint32_t start, end, pattern; uint8_t style; } Span;

// Upstream queries disagree on whether the first or last pattern wins for the
// same node, so break those ties by how specific the style is.
static int rank(uint8_t st) { return st == ST_NONE ? 0 : st == ST_PROPERTY ? 1 : st == ST_KEY ? 3 : 2; }

static int span_cmp(const void *pa, const void *pb) {
    const Span *a = pa, *b = pb;
    if (a->start != b->start) return a->start < b->start ? -1 : 1;
    if (a->end != b->end) return a->end > b->end ? -1 : 1; // parents before children
    if (rank(a->style) != rank(b->style)) return rank(a->style) - rank(b->style);
    return a->pattern < b->pattern ? -1 : a->pattern > b->pattern;
}

void syn_highlight(Syntax *s, const Buffer *b, size_t from, size_t to, uint8_t *out) {
    memset(out, ST_NONE, to - from);
    if (s->stale) {
        TSTree *t = ts_parser_parse_string(s->parser, s->tree, b->data, b->len);
        if (s->tree) ts_tree_delete(s->tree);
        s->tree = t;
        s->stale = false;
    }
    if (!s->tree || from >= to) return;

    static Span *spans;
    static size_t cap;
    size_t n = 0;
    const Lang *l = s->lang;
    ts_query_cursor_set_byte_range(s->cursor, from, to);
    ts_query_cursor_exec(s->cursor, l->query, ts_tree_root_node(s->tree));
    TSQueryMatch m;
    while (ts_query_cursor_next_match(s->cursor, &m)) {
        bool ok = true;
        for (size_t i = 0; i < l->npreds && ok; i++)
            if (l->preds[i].pattern == m.pattern_index) ok = pred_ok(&l->preds[i], &m, b->data);
        if (!ok) continue;
        for (uint16_t i = 0; i < m.capture_count; i++) {
            uint32_t a = ts_node_start_byte(m.captures[i].node), e = ts_node_end_byte(m.captures[i].node);
            if (e <= from || a >= to) continue;
            if (n == cap) spans = xrealloc(spans, (cap = cap * 2 + 256) * sizeof *spans);
            spans[n++] = (Span){a, e, m.pattern_index, l->styles[m.captures[i].index]};
        }
    }
    if (!n) return;
    qsort(spans, n, sizeof *spans, span_cmp);
    for (size_t i = 0; i < n; i++) {
        size_t a = spans[i].start > from ? spans[i].start : from, e = spans[i].end < to ? spans[i].end : to;
        memset(out + a - from, spans[i].style, e - a);
    }
}
