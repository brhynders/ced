#include "filetree.h"
#include "buffer.h"
#include <dirent.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <sys/stat.h>

#define MAX_LISTED 50000

static char *join(const char *dir, const char *name) {
    size_t n = strlen(dir);
    char *p = xrealloc(NULL, n + strlen(name) + 2);
    sprintf(p, "%s%s%s", dir, n && dir[n - 1] == '/' ? "" : "/", name);
    return p;
}

static Node make_node(char *path, int depth, bool is_dir) {
    const char *s = strrchr(path, '/');
    return (Node){path, s && s[1] ? s + 1 : path, depth, is_dir, false, {0}};
}

static int node_cmp(const void *pa, const void *pb) {
    const Node *a = pa, *b = pb;
    if (a->is_dir != b->is_dir) return b->is_dir - a->is_dir;
    int c = strcasecmp(a->name, b->name);
    return c ? c : strcmp(a->name, b->name);
}

static Node *scan(const char *dir, int depth, size_t *n) {
    Node *out = NULL;
    size_t cap = 0;
    *n = 0;
    DIR *dp = opendir(dir);
    if (!dp) return NULL;
    for (struct dirent *e; (e = readdir(dp));) {
        if (!strcmp(e->d_name, ".") || !strcmp(e->d_name, "..") || !strcmp(e->d_name, ".git")) continue;
        char *p = join(dir, e->d_name);
        bool is_dir = e->d_type == DT_DIR;
        if (e->d_type == DT_LNK || e->d_type == DT_UNKNOWN) {
            struct stat st;
            is_dir = stat(p, &st) == 0 && S_ISDIR(st.st_mode);
        }
        if (*n == cap) out = xrealloc(out, (cap = cap * 2 + 16) * sizeof *out);
        out[(*n)++] = make_node(p, depth, is_dir);
    }
    closedir(dp);
    if (*n) qsort(out, *n, sizeof *out, node_cmp);
    return out;
}

static size_t subtree_end(const Tree *t, size_t i) {
    size_t e = i + 1;
    while (e < t->n && t->nodes[e].depth > t->nodes[i].depth) e++;
    return e;
}

void tree_toggle(Tree *t, size_t i) {
    if (!t->nodes[i].is_dir) return;
    if (t->nodes[i].open) {
        size_t e = subtree_end(t, i);
        for (size_t k = i + 1; k < e; k++) free(t->nodes[k].path);
        memmove(t->nodes + i + 1, t->nodes + e, (t->n - e) * sizeof *t->nodes);
        t->n -= e - i - 1;
        t->nodes[i].open = false;
        return;
    }
    size_t n;
    struct stat st;
    if (stat(t->nodes[i].path, &st) == 0) t->nodes[i].mtime = st.st_mtim;
    Node *kids = scan(t->nodes[i].path, t->nodes[i].depth + 1, &n);
    if (t->n + n > t->cap) t->nodes = xrealloc(t->nodes, (t->cap = (t->n + n) * 2) * sizeof *t->nodes);
    memmove(t->nodes + i + 1 + n, t->nodes + i + 1, (t->n - i - 1) * sizeof *t->nodes);
    if (n) memcpy(t->nodes + i + 1, kids, n * sizeof *kids);
    free(kids);
    t->n += n;
    t->nodes[i].open = true;
}

void tree_init(Tree *t, const char *root) {
    *t = (Tree){.nodes = xrealloc(NULL, 64 * sizeof(Node)), .n = 1, .cap = 64};
    t->nodes[0] = make_node(xstrdup(root), 0, true);
    tree_toggle(t, 0);
}

void tree_free(Tree *t) {
    for (size_t i = 0; i < t->n; i++) free(t->nodes[i].path);
    free(t->nodes);
    *t = (Tree){0};
}

void tree_refresh(Tree *t) {
    Tree old = *t;
    tree_init(t, old.nodes[0].path);
    // Both lists are in display order, so one forward pass reopens everything.
    for (size_t i = 1, k = 1; i < old.n; i++) {
        if (!old.nodes[i].open) continue;
        for (size_t j = k; j < t->n; j++)
            if (!strcmp(t->nodes[j].path, old.nodes[i].path)) {
                if (t->nodes[j].is_dir) tree_toggle(t, j);
                k = j + 1;
                break;
            }
    }
    if (!old.nodes[0].open) tree_toggle(t, 0);
    tree_free(&old);
}

bool tree_changed(const Tree *t) {
    for (size_t i = 0; i < t->n; i++) {
        const Node *nd = &t->nodes[i];
        struct stat st;
        if (nd->open && (stat(nd->path, &st) || st.st_mtim.tv_sec != nd->mtime.tv_sec ||
                         st.st_mtim.tv_nsec != nd->mtime.tv_nsec)) return true;
    }
    return false;
}

size_t tree_reveal(Tree *t, const char *path) {
    for (size_t i = 0; i < t->n; i++) {
        Node *nd = &t->nodes[i];
        if (!strcmp(nd->path, path)) return i;
        size_t n = strlen(nd->path);
        bool inside = !strncmp(nd->path, path, n) && (path[n] == '/' || (n && nd->path[n - 1] == '/'));
        if (nd->is_dir && inside && !nd->open) tree_toggle(t, i);
    }
    return SIZE_MAX;
}

typedef struct { char **v; size_t n, cap; } List;

static void walk(const char *dir, const char *rel, int depth, List *l) {
    DIR *dp = depth < 32 ? opendir(dir) : NULL;
    if (!dp) return;
    for (struct dirent *e; (e = readdir(dp)) && l->n < MAX_LISTED;) {
        const char *nm = e->d_name;
        if (!strcmp(nm, ".") || !strcmp(nm, "..") || !strcmp(nm, ".git") || !strcmp(nm, "node_modules") ||
            !strcmp(nm, "__pycache__")) continue;
        char *full = join(dir, nm), *r = *rel ? join(rel, nm) : xstrdup(nm);
        int type = e->d_type;
        struct stat st;
        // Symlinked folders are not followed, which also avoids cycles.
        if ((type == DT_LNK || type == DT_UNKNOWN) && (type == DT_LNK ? stat : lstat)(full, &st) == 0)
            type = S_ISREG(st.st_mode) ? DT_REG : S_ISDIR(st.st_mode) && type == DT_UNKNOWN ? DT_DIR : DT_LNK;
        if (type == DT_DIR) walk(full, r, depth + 1, l);
        if (type == DT_REG) {
            if (l->n == l->cap) l->v = xrealloc(l->v, (l->cap = l->cap * 2 + 256) * sizeof *l->v);
            l->v[l->n++] = r;
        } else free(r);
        free(full);
    }
    closedir(dp);
}

static int str_cmp(const void *a, const void *b) { return strcmp(*(char *const *)a, *(char *const *)b); }

char **list_files(const char *root, size_t *n) {
    List l = {0};
    walk(root, "", 0, &l);
    if (l.n) qsort(l.v, l.n, sizeof *l.v, str_cmp);
    *n = l.n;
    return l.v;
}
