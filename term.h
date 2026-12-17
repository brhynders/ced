// termbox2, configured once, plus bracketed paste and theme colors.
#pragma once
#define TB_OPT_ATTR_W 32
#define TB_OPT_EGC
#include <termbox2.h>
#include <stdbool.h>

// Synthetic keys delivered around pasted text.
#define KEY_PASTE_BEGIN 0x1000
#define KEY_PASTE_END 0x1001

bool term_init(void);
void term_shutdown(void);
int term_poll(struct tb_event *ev, int timeout_ms); // 1 event, 0 none, -1 terminal gone
uintattr_t term_rgb(uint32_t rgb);                // maps to 256 colors when truecolor is unavailable
void term_copy(const char *s, size_t n);          // system clipboard via OSC 52
int term_cpwidth(uint32_t cp, int col, int tabw); // cells used by cp at display column col
