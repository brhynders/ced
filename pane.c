#include "pane.h"
#include <stdlib.h>
#include <string.h>

#define MIN_W 12
#define MIN_H 5

Pane *pane_new(void) {
    Pane *p = xrealloc(NULL, sizeof *p);
    *p = (Pane){0};
    return p;
}

static int divider(int lo, int hi, double ratio, int min) {
    int d = lo + (int)((hi - lo) * ratio + 0.5);
    if (hi - lo < 2 * min) return lo + (hi - lo) / 2;
    return d < lo + min ? lo + min : d > hi - min ? hi - min : d;
}

void pane_layout(Pane *p, int x0, int y0, int x1, int y1) {
    p->x0 = x0; p->y0 = y0; p->x1 = x1; p->y1 = y1;
    if (!p->kid[0]) return;
    if (p->stacked) {
        int d = divider(y0, y1, p->ratio, MIN_H);
        pane_layout(p->kid[0], x0, y0, x1, d);
        pane_layout(p->kid[1], x0, d, x1, y1);
    } else {
        int d = divider(x0, x1, p->ratio, MIN_W);
        pane_layout(p->kid[0], x0, y0, d, y1);
        pane_layout(p->kid[1], d, y0, x1, y1);
    }
}

static void replace(Pane **root, Pane *old, Pane *new) {
    new->parent = old->parent;
    if (!old->parent) *root = new;
    else old->parent->kid[old->parent->kid[1] == old] = new;
}

Pane *pane_split(Pane **root, Pane *leaf, Side side, double share) {
    Pane *split = pane_new(), *fresh = pane_new();
    bool before = side == SIDE_LEFT || side == SIDE_TOP;
    replace(root, leaf, split);
    split->stacked = side == SIDE_TOP || side == SIDE_BOTTOM;
    split->ratio = before ? share : 1 - share;
    split->kid[!before] = fresh;
    split->kid[before] = leaf;
    fresh->parent = leaf->parent = split;
    pane_layout(split, leaf->x0, leaf->y0, leaf->x1, leaf->y1);
    return fresh;
}

Pane *pane_remove(Pane **root, Pane *leaf) {
    Pane *split = leaf->parent;
    if (!split) return leaf;
    Pane *sib = split->kid[split->kid[0] == leaf];
    replace(root, split, sib);
    pane_layout(sib, split->x0, split->y0, split->x1, split->y1);
    free(leaf->tabs);
    free(leaf);
    free(split);
    return pane_first(sib);
}

Pane *pane_first(Pane *p) {
    while (p->kid[0]) p = p->kid[0];
    return p;
}

Pane *pane_next(Pane *p) {
    while (p->parent && p->parent->kid[1] == p) p = p->parent;
    return p->parent ? pane_first(p->parent->kid[1]) : NULL;
}

Pane *pane_at(Pane *root, int x, int y) {
    for (Pane *p = pane_first(root); p; p = pane_next(p))
        if (x >= p->x0 && x <= p->x1 && y >= p->y0 && y <= p->y1) {
            // A shared horizontal border belongs to the pane below (its tab strip).
            Pane *below = y == p->y1 ? pane_at(root, x, y + 1) : NULL;
            return below ? below : p;
        }
    return NULL;
}

Pane *pane_divider_at(Pane *p, int x, int y) {
    if (!p->kid[0] || x < p->x0 || x > p->x1 || y < p->y0 || y > p->y1) return NULL;
    if (p->stacked ? y == p->kid[1]->y0 : x == p->kid[1]->x0) return p;
    Pane *r = pane_divider_at(p->kid[0], x, y);
    return r ? r : pane_divider_at(p->kid[1], x, y);
}

void pane_resize(Pane *p, int x, int y) {
    int lo = p->stacked ? p->y0 : p->x0, hi = p->stacked ? p->y1 : p->x1, at = p->stacked ? y : x;
    if (hi > lo) p->ratio = (double)(divider(lo, hi, (double)(at - lo) / (hi - lo), p->stacked ? MIN_H : MIN_W) - lo) / (hi - lo);
}

void pane_insert(Pane *p, size_t i, View *v) {
    if (i > p->n) i = p->n;
    p->tabs = xrealloc(p->tabs, (p->n + 1) * sizeof *p->tabs);
    memmove(p->tabs + i + 1, p->tabs + i, (p->n++ - i) * sizeof *p->tabs);
    p->tabs[i] = v;
    p->active = i;
}

View *pane_take(Pane *p, size_t i) {
    View *v = p->tabs[i];
    memmove(p->tabs + i, p->tabs + i + 1, (--p->n - i) * sizeof *p->tabs);
    if (p->active > i || (p->active == p->n && p->active)) p->active--;
    if (p->first_tab && p->first_tab >= p->n) p->first_tab--;
    return v;
}
