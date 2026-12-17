// Random edits checked against a naive model, then undone and redone.
#include "buffer.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define CHECK(c) do { if (!(c)) { fprintf(stderr, "%s:%d: %s\n", __FILE__, __LINE__, #c); exit(1); } } while (0)

static void check_index(const Buffer *b) {
    size_t l = 1;
    CHECK(b->lines[0] == 0);
    for (size_t i = 0; i < b->len; i++)
        if (b->data[i] == '\n') { CHECK(l < b->nlines); CHECK(b->lines[l++] == i + 1); }
    CHECK(l == b->nlines);
}

int main(void) {
    for (int seed = 1; seed <= 200; seed++) {
        srand(seed);
        Buffer b;
        buf_init(&b, "one\ntwo\n\nthree", 14);
        char model[8192] = "one\ntwo\n\nthree";
        size_t n = 14, cur;
        CHECK(!buf_dirty(&b) || b.saved_pos == 0);
        for (int i = 0; i < 300; i++) {
            if (rand() % 10 == 0) buf_break_merge(&b);
            if (rand() % 12 == 0) { // undo + redo is a no-op
                if (buf_undo(&b, &cur)) CHECK(buf_redo(&b, &cur));
            }
            size_t pos = rand() % (n + 1), del = rand() % 8, k = rand() % 6;
            if (rand() % 3 == 0) { del = 0; k = 1; }
            if (del > n - pos) del = n - pos;
            char ins[8];
            for (size_t j = 0; j < k; j++) ins[j] = "ab \n"[rand() % 4];
            buf_replace(&b, pos, del, ins, k, pos);
            memmove(model + pos + k, model + pos + del, n - pos - del);
            memcpy(model + pos, ins, k);
            n = n - del + k;
            CHECK(b.len == n && !memcmp(b.data, model, n));
            check_index(&b);
        }
        while (buf_undo(&b, &cur)) check_index(&b);
        CHECK(b.len == 14 && !memcmp(b.data, "one\ntwo\n\nthree", 14));
        CHECK(!buf_dirty(&b));
        while (buf_redo(&b, &cur)) check_index(&b);
        CHECK(b.len == n && !memcmp(b.data, model, n));
        buf_free(&b);
    }

    // Typing merges into one undo step per word; saving splits steps.
    Buffer b;
    size_t cur;
    buf_init(&b, "", 0);
    for (const char *p = "ab cd"; *p; p++) buf_replace(&b, b.len, 0, p, 1, b.len);
    buf_undo(&b, &cur);
    CHECK(!strcmp(b.data, "ab ") && cur == 3);
    buf_mark_saved(&b);
    CHECK(!buf_dirty(&b));
    buf_replace(&b, 3, 0, "x", 1, 3); // drops the redo branch
    CHECK(buf_dirty(&b) && !buf_redo(&b, &cur));
    buf_undo(&b, &cur);
    CHECK(!buf_dirty(&b) && !strcmp(b.data, "ab "));
    buf_undo(&b, &cur);
    CHECK(buf_dirty(&b) && !b.len);
    buf_free(&b);

    uint32_t cp;
    CHECK(u8_decode("\xe2\x82\xac", 3, &cp) == 3 && cp == 0x20ac);
    CHECK(u8_decode("\xe2\x82", 2, &cp) == 1 && cp == 0xfffd);
    CHECK(u8_decode("\xc0\x80", 2, &cp) == 1 && cp == 0xfffd);
    puts("buffer tests passed");
}
