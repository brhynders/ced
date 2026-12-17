# Needs a C23 compiler with #embed (gcc 15+ or clang 19+).
CFLAGS ?= -O2 -g
WARN    = -Wall -Wextra -Wno-missing-field-initializers
GRAMMARS = c python javascript go json
PREFIX ?= $(HOME)/.local

CPP = -std=gnu23 -D_GNU_SOURCE -MMD -MP
TS  = vendor/tree-sitter/lib
OBJ = $(addprefix build/,main.o ui.o pane.o vt.o doc.o buffer.o syntax.o filetree.o term.o)
SCANNERS = python javascript
VT  = encoding keyboard mouse parser pen screen state unicode vterm
VOBJ = build/ts.o $(VT:%=build/vt_%.o) $(GRAMMARS:%=build/%-parser.o) $(SCANNERS:%=build/%-scanner.o)

ced: $(OBJ) $(VOBJ)
	$(CC) $(CFLAGS) $(LDFLAGS) -o $@ $^

build/%.o: %.c Makefile | vendor/.fetched build
	$(CC) $(CPP) $(WARN) $(CFLAGS) -I$(TS)/include -isystem vendor/termbox2 -isystem vendor/libvterm/include -c $< -o $@

# Third-party code: built quietly and without debug info.
build/ts.o: | vendor/.fetched build
	$(CC) -std=gnu11 -D_GNU_SOURCE -O2 -w -I$(TS)/include -I$(TS)/src -c $(TS)/src/lib.c -o $@
build/vt_%.o: | vendor/.fetched build
	$(CC) -std=gnu11 -O2 -w -Ivendor/libvterm/include -Ivendor/libvterm/src -c vendor/libvterm/src/$*.c -o $@
build/%-parser.o: | vendor/.fetched build
	$(CC) -O1 -w -Ivendor/tree-sitter-$*/src -c vendor/tree-sitter-$*/src/parser.c -o $@
build/%-scanner.o: | vendor/.fetched build
	$(CC) -O2 -w -Ivendor/tree-sitter-$*/src -c vendor/tree-sitter-$*/src/scanner.c -o $@

build:
	mkdir -p $@
vendor/.fetched: deps.sh
	sh deps.sh
	touch $@

test: build/test_buffer
	./build/test_buffer
build/test_buffer: test_buffer.c buffer.c buffer.h | build
	$(CC) -std=gnu23 $(WARN) -g -fsanitize=address,undefined -o $@ test_buffer.c buffer.c

install: ced
	install -Dm755 ced $(PREFIX)/bin/ced
clean:
	rm -rf build ced

.PHONY: test install clean
-include $(OBJ:.o=.d)
