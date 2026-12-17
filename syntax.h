// Tree-sitter highlighting. One Syntax per open document.
#pragma once
#include "buffer.h"

typedef enum {
    ST_NONE, ST_COMMENT, ST_KEYWORD, ST_STRING, ST_ESCAPE, ST_NUMBER, ST_CONSTANT,
    ST_FUNCTION, ST_TYPE, ST_PROPERTY, ST_KEY, ST_PARAM, ST_OPERATOR, ST_PUNCT, ST_COUNT
} Style;

typedef struct Lang Lang;
typedef struct Syntax Syntax;

const Lang *lang_for_path(const char *path); // never NULL
const char *lang_name(const Lang *l);
const char *lang_comment(const Lang *l); // line comment prefix, or NULL

Syntax *syn_new(const Lang *l); // NULL if the language has no grammar
void syn_free(Syntax *s);
void syn_edit(Syntax *s, const Edit *e);
// Reparses if needed, then writes a Style per byte of [from, to) into out.
void syn_highlight(Syntax *s, const Buffer *b, size_t from, size_t to, uint8_t *out);
