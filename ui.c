#include "ui.h"

static const uint32_t theme[C_COUNT] = {
    [C_BG] = 0x1e2127, [C_FG] = 0xabb2bf, [C_DIM] = 0x636d83, [C_BORDER] = 0x4b5263, [C_ACCENT] = 0x61afef,
    [C_SEL] = 0x3e4f6f, [C_LINE] = 0x282c34, [C_MATCH] = 0x6b5a2e, [C_PANEL] = 0x2c313a, [C_WARN] = 0xe5c07b,
    [C_DIR] = 0x8ab4d8, [C_DROP] = 0x2f5d8a,
};
static const uint32_t syntax_rgb[ST_COUNT] = {
    [ST_NONE] = 0xabb2bf, [ST_COMMENT] = 0x7f848e, [ST_KEYWORD] = 0xc678dd, [ST_STRING] = 0x98c379,
    [ST_ESCAPE] = 0x56b6c2, [ST_NUMBER] = 0xd19a66, [ST_CONSTANT] = 0xd19a66, [ST_FUNCTION] = 0x61afef,
    [ST_TYPE] = 0xe5c07b, [ST_PROPERTY] = 0xe06c75, [ST_KEY] = 0xe06c75, [ST_PARAM] = 0xd7a98c,
    [ST_OPERATOR] = 0x56b6c2, [ST_PUNCT] = 0xabb2bf,
};
uintattr_t col[C_COUNT], syn_col[ST_COUNT];

void ui_init(void) {
    for (int i = 0; i < C_COUNT; i++) col[i] = term_rgb(theme[i]);
    for (int i = 0; i < ST_COUNT; i++) syn_col[i] = term_rgb(syntax_rgb[i]);
}

void put(int x, int y, uint32_t cp, uintattr_t fg, uintattr_t bg) { tb_set_cell(x, y, cp, fg, bg); }

int text(int x, int y, int max, const char *s, uintattr_t fg, uintattr_t bg) {
    int end = x + max;
    for (size_t n = strlen(s); n;) {
        uint32_t cp;
        size_t k = u8_decode(s, n, &cp);
        if (cp < 0x20 || cp == 0x7f) cp = '?';
        int w = term_cpwidth(cp, 0, 1);
        if (x + w > end) break;
        if (w) put(x, y, cp, fg, bg);
        x += w;
        s += k;
        n -= k;
    }
    return x;
}

int str_width(const char *s) {
    int w = 0;
    for (size_t n = strlen(s); n;) {
        uint32_t cp;
        size_t k = u8_decode(s, n, &cp);
        w += term_cpwidth(cp, 0, 1);
        s += k;
        n -= k;
    }
    return w;
}

void fill(int x, int y, int w, uintattr_t bg) {
    for (int i = 0; i < w; i++) put(x + i, y, ' ', col[C_FG], bg);
}

void draw_box(int x, int y, int w, int h) {
    uintattr_t b = col[C_ACCENT], bg = col[C_PANEL];
    for (int i = 0; i < h; i++) {
        fill(x, y + i, w, bg);
        put(x, y + i, 0x2502, b, bg);
        put(x + w - 1, y + i, 0x2502, b, bg);
    }
    for (int i = 1; i < w - 1; i++) { put(x + i, y, 0x2500, b, bg); put(x + i, y + h - 1, 0x2500, b, bg); }
    put(x, y, 0x256d, b, bg);
    put(x + w - 1, y, 0x256e, b, bg);
    put(x, y + h - 1, 0x2570, b, bg);
    put(x + w - 1, y + h - 1, 0x256f, b, bg);
}

void tint(int x0, int y0, int x1, int y1, uintattr_t bg) {
    for (int y = y0; y <= y1; y++)
        for (int x = x0; x <= x1; x++) {
            struct tb_cell *c;
            if (tb_get_cell(x, y, 1, &c) == TB_OK) c->bg = bg;
        }
}

enum { UP = 1, DOWN = 2, LEFT = 4, RIGHT = 8 };
static uint8_t *mask;
static int mw, mh;

void lines_begin(void) {
    mw = tb_width();
    mh = tb_height();
    mask = xrealloc(mask, (size_t)mw * mh);
    memset(mask, 0, (size_t)mw * mh);
}

static void mark(int x, int y, int bits) {
    if (x >= 0 && y >= 0 && x < mw && y < mh) mask[y * mw + x] |= bits;
}

void line_h(int x0, int x1, int y) {
    for (int x = x0; x < x1; x++) { mark(x, y, RIGHT); mark(x + 1, y, LEFT); }
}

void line_v(int x, int y0, int y1) {
    for (int y = y0; y < y1; y++) { mark(x, y, DOWN); mark(x, y + 1, UP); }
}

void lines_end(void) {
    static const uint16_t glyph[16] = {
        ' ', 0x2502, 0x2502, 0x2502, 0x2500, 0x256f, 0x256e, 0x2524,
        0x2500, 0x2570, 0x256d, 0x251c, 0x2500, 0x2534, 0x252c, 0x253c,
    };
    for (int i = 0; i < mw * mh; i++)
        if (mask[i]) put(i % mw, i / mw, glyph[mask[i]], col[C_BORDER], col[C_BG]);
}
