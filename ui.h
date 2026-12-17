// Theme and drawing primitives shared by everything on screen.
#pragma once
#include "syntax.h"
#include "term.h"

enum { C_BG, C_FG, C_DIM, C_BORDER, C_ACCENT, C_SEL, C_LINE, C_MATCH, C_PANEL, C_WARN, C_DIR, C_DROP, C_COUNT };
extern uintattr_t col[C_COUNT], syn_col[ST_COUNT];

void ui_init(void);
void put(int x, int y, uint32_t cp, uintattr_t fg, uintattr_t bg);
int text(int x, int y, int max, const char *s, uintattr_t fg, uintattr_t bg); // returns next x
int str_width(const char *s);
void fill(int x, int y, int w, uintattr_t bg);
void tint(int x0, int y0, int x1, int y1, uintattr_t bg); // recolor what is already drawn
void draw_box(int x, int y, int w, int h);

// Borders are collected first and drawn together, so lines that meet get the
// right junction no matter who drew them.
void lines_begin(void);
void line_h(int x0, int x1, int y);
void line_v(int x, int y0, int y1);
void lines_end(void);
