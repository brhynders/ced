// Editor area: a binary tree of splits whose leaves hold tabs.
#pragma once
#include "doc.h"
#include "vt.h"

typedef struct {
    Doc *doc; // exactly one of doc / term is set; a doc may have several views
    Vt *term;
    ViewState st; // this view's cursor and scroll while another view owns the doc
} View;

typedef enum { SIDE_LEFT, SIDE_RIGHT, SIDE_TOP, SIDE_BOTTOM } Side;

// Rectangles include their borders, and neighbours share a border line.
typedef struct Pane {
    struct Pane *parent, *kid[2]; // kid[0] == NULL for leaves
    bool stacked;                 // split: kids above each other, else side by side
    double ratio;
    int x0, y0, x1, y1;
    View **tabs; // leaf
    size_t n, active, first_tab;
} Pane;

Pane *pane_new(void);
void pane_layout(Pane *p, int x0, int y0, int x1, int y1);
Pane *pane_split(Pane **root, Pane *leaf, Side side, double share); // new empty leaf at `side`
Pane *pane_remove(Pane **root, Pane *leaf); // frees an empty leaf; returns a leaf that took its space
Pane *pane_first(Pane *root);
Pane *pane_next(Pane *leaf); // next leaf in order, NULL at the end
Pane *pane_at(Pane *root, int x, int y);
Pane *pane_divider_at(Pane *root, int x, int y); // split whose divider is there
void pane_resize(Pane *split, int x, int y);     // move its divider
void pane_insert(Pane *leaf, size_t i, View *v); // and make it active
View *pane_take(Pane *leaf, size_t i);
