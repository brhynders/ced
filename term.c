#define TB_IMPL
#include "term.h"
#include "buffer.h"

static bool truecolor;

// termbox hook: turns the paste markers into key events.
static int paste_hook(struct tb_event *ev, size_t *consumed) {
    static const char pre[] = "\x1b[20";
    const struct bytebuf *in = &global.in;
    size_t n = in->len < 6 ? in->len : 6;
    if (memcmp(in->buf, pre, n < 4 ? n : 4)) return TB_ERR;
    if (n > 4 && in->buf[4] != '0' && in->buf[4] != '1') return TB_ERR;
    if (n > 5 && in->buf[5] != '~') return TB_ERR;
    if (n < 6) return TB_ERR_NEED_MORE;
    ev->type = TB_EVENT_KEY;
    ev->key = in->buf[4] == '0' ? KEY_PASTE_BEGIN : KEY_PASTE_END;
    ev->ch = 0;
    *consumed = 6;
    return TB_OK;
}

bool term_init(void) {
    if (tb_init() != TB_OK) return false;
    const char *ct = getenv("COLORTERM");
    // WT_SESSION: Windows Terminal supports truecolor but WSL doesn't set COLORTERM.
    truecolor = (ct && (strstr(ct, "truecolor") || strstr(ct, "24bit"))) || (getenv("WT_SESSION") && !getenv("TMUX"));
    tb_set_output_mode(truecolor ? TB_OUTPUT_TRUECOLOR : TB_OUTPUT_256);
    tb_set_input_mode(TB_INPUT_ESC | TB_INPUT_MOUSE);
    global.fn_extract_esc_pre = paste_hook; // internal field; termbox2 is pinned in deps.sh
    tb_sendf("\x1b[?2004h");
    return true;
}

void term_shutdown(void) {
    tb_sendf("\x1b[?2004l");
    tb_present();
    tb_shutdown();
}

int term_poll(struct tb_event *ev, int timeout_ms) {
    // tb_peek_event fails when a read ends mid-sequence or mid-character; the
    // rest is usually already queued, so try again. The retry cap catches a
    // hung-up tty, which reads as endless EOF.
    for (int i = 0; i < 100; i++) {
        int rv = tb_peek_event(ev, timeout_ms);
        if (rv == TB_OK) return 1;
        if (rv == TB_ERR_NO_EVENT) return 0;
        if (rv == TB_ERR_POLL && tb_last_errno() == EINTR) return 0; // signal or resize
        if (rv != TB_ERR && rv != TB_ERR_NEED_MORE) return -1;
    }
    return -1;
}

uintattr_t term_rgb(uint32_t rgb) {
    if (truecolor) return rgb ? rgb : TB_HI_BLACK;
    int c[3] = {rgb >> 16 & 255, rgb >> 8 & 255, rgb & 255}, q[3], dc = 0, dg = 0;
    int gray = ((c[0] + c[1] + c[2]) / 3 - 3) / 10;
    gray = gray < 0 ? 0 : gray > 23 ? 23 : gray;
    for (int i = 0; i < 3; i++) {
        q[i] = c[i] < 48 ? 0 : c[i] < 115 ? 1 : (c[i] - 35) / 40;
        int v = q[i] ? 55 + q[i] * 40 : 0;
        dc += (v - c[i]) * (v - c[i]);
        dg += (8 + gray * 10 - c[i]) * (8 + gray * 10 - c[i]);
    }
    return dg < dc ? 232 + gray : 16 + 36 * q[0] + 6 * q[1] + q[2];
}

void term_copy(const char *s, size_t n) {
    static const char tbl[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    if (n > 1 << 20) return; // terminals cap OSC 52; the internal clipboard still has it
    char *out = xrealloc(NULL, n / 3 * 4 + 16), *o = out;
    o += sprintf(o, "\x1b]52;c;");
    for (size_t i = 0; i < n; i += 3) {
        uint32_t v = (uint8_t)s[i] << 16 | (i + 1 < n ? (uint8_t)s[i + 1] << 8 : 0) | (i + 2 < n ? (uint8_t)s[i + 2] : 0);
        *o++ = tbl[v >> 18];
        *o++ = tbl[v >> 12 & 63];
        *o++ = i + 1 < n ? tbl[v >> 6 & 63] : '=';
        *o++ = i + 2 < n ? tbl[v & 63] : '=';
    }
    *o++ = '\a';
    tb_send(out, o - out);
    free(out);
}

int term_cpwidth(uint32_t cp, int col, int tabw) {
    if (cp == '\t') return tabw - col % tabw;
    if (cp < 0x7f) return 1;
    int w = tb_wcwidth(cp);
    return w < 0 ? 1 : w;
}
