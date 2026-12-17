// Embedded terminal: a shell on a pty, emulated by libvterm.
#pragma once
#include "term.h"

typedef struct Vt Vt;

Vt *vt_open(const char *cwd, int rows, int cols, const char **err);
void vt_close(Vt *t); // hangs up whatever is running
int vt_fd(const Vt *t);
bool vt_wants_write(const Vt *t);
void vt_flush(Vt *t);
bool vt_read(Vt *t); // false once the shell is gone
void vt_resize(Vt *t, int rows, int cols);

void vt_key(Vt *t, const struct tb_event *ev);
void vt_paste(Vt *t, const char *s, size_t n); // \n line ends
// Mouse at a cell. Programs that asked for the mouse get it; otherwise the
// wheel scrolls history and dragging selects. True when a selection finished.
bool vt_mouse(Vt *t, const struct tb_event *ev, int row, int col);
void vt_scroll(Vt *t, int lines); // positive = back in history
char *vt_selection(const Vt *t, size_t *n); // NULL if none

const char *vt_name(Vt *t); // foreground program
bool vt_busy(const Vt *t);  // something besides the shell is running
void vt_draw(Vt *t, int x, int y, bool focused, uintattr_t fg, uintattr_t bg, uintattr_t sel);
