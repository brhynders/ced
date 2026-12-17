#!/bin/sh
# Fetches pinned third-party sources into vendor/. Run by `make` when vendor/ is missing.
set -eu
cd "$(dirname "$0")"

fetch() { # name url ref
    [ -e "vendor/$1" ] && return 0
    echo "fetching $1 ($3)"
    tmp="vendor/.$1.tmp"
    rm -rf "$tmp"
    mkdir -p "$tmp"
    git -C "$tmp" init -q
    git -C "$tmp" fetch -q --depth 1 "$2" "$3"
    git -C "$tmp" -c advice.detachedHead=false checkout -q FETCH_HEAD
    rm -rf "$tmp/.git"
    mv "$tmp" "vendor/$1"
}

GH=https://github.com
TS=$GH/tree-sitter
fetch termbox2 $GH/termbox/termbox2 3a955d360f13f53a6c549d3a3ca3109fc9e8ae7f
fetch tree-sitter $TS/tree-sitter refs/tags/v0.27.3
fetch tree-sitter-c $TS/tree-sitter-c b780e47fc780ddc8da13afa35a3f4ed5c157823d
fetch tree-sitter-python $TS/tree-sitter-python 26855eabccb19c6abf499fbc5b8dc7cc9ab8bc64
fetch tree-sitter-javascript $TS/tree-sitter-javascript 58404d8cf191d69f2674a8fd507bd5776f46cb11
fetch tree-sitter-go $TS/tree-sitter-go 2346a3ab1bb3857b48b29d779a1ef9799a248cd7
fetch tree-sitter-json $TS/tree-sitter-json 254c42a6476413b776221e03982ac8ae159eeb72
fetch libvterm $GH/neovim/libvterm 934bc2fbf21800ac3458a499df8820ca5fb45fd3
