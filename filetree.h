// Sidebar file tree, kept as a flat list of visible rows.
#pragma once
#include <stdbool.h>
#include <stddef.h>
#include <time.h>

typedef struct {
    char *path;
    const char *name; // points into path
    int depth;
    bool is_dir, open;
    struct timespec mtime; // of open folders
} Node;

typedef struct {
    Node *nodes; // nodes[0] is the root
    size_t n, cap;
} Tree;

void tree_init(Tree *t, const char *root);
void tree_toggle(Tree *t, size_t i);
void tree_refresh(Tree *t);                       // rescan disk, keeping folders open
bool tree_changed(const Tree *t);                  // an open folder was modified
size_t tree_reveal(Tree *t, const char *path);    // open parents; SIZE_MAX if outside root
void tree_free(Tree *t);

// Every file under root, as paths relative to it. Skips VCS/dependency folders.
char **list_files(const char *root, size_t *n);
