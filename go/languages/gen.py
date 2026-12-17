#!/usr/bin/env python3
"""Builds languages.json from VS Code's language-configuration.json files.

usage: gen.py path/to/vscode   (a checkout of github.com/microsoft/vscode)
"""
import glob, json, os, re, sys

KEEP = ["comments", "brackets", "autoClosingPairs", "autoCloseBefore", "surroundingPairs",
        "folding", "indentationRules", "onEnterRules"]


def load_jsonc(path):
    s = open(path, encoding="utf-8-sig").read()
    out, i = [], 0
    while i < len(s):  # drop comments, but not inside strings
        if s[i] == '"':
            j = i + 1
            while s[j] != '"':
                j += 2 if s[j] == "\\" else 1
            out.append(s[i:j + 1]); i = j + 1
        elif s.startswith("//", i):
            i = s.find("\n", i) if "\n" in s[i:] else len(s)
        elif s.startswith("/*", i):
            i = s.index("*/", i) + 2
        else:
            out.append(s[i]); i += 1
    parts = re.split(r'("(?:\\.|[^"\\])*")', "".join(out))
    parts[::2] = [re.sub(r",(\s*[}\]])", r"\1", p) for p in parts[::2]]  # trailing commas
    return json.loads("".join(parts))


result = {}
for pkg in sorted(glob.glob(os.path.join(sys.argv[1], "extensions/*/package.json"))):
    for lang in load_jsonc(pkg).get("contributes", {}).get("languages", []):
        if "configuration" not in lang:
            continue
        cfg = load_jsonc(os.path.join(os.path.dirname(pkg), lang["configuration"]))
        result[lang["id"]] = {k: cfg[k] for k in KEEP if k in cfg}

# Languages we have grammars for but VS Code has no configuration for.
brackets = [["{", "}"], ["[", "]"], ["(", ")"]]
for ids, line, block in [("toml nix elixir crystal nim", "#", None), ("kotlin zig scala solidity v proto prisma", "//", ["/*", "*/"])]:
    for i in ids.split():
        comments = {"lineComment": line}
        if block:
            comments["blockComment"] = block
        result.setdefault(i, {"comments": comments, "brackets": brackets, "autoClosingPairs": brackets + [['"', '"']]})
for i in ["vue", "svelte", "astro"]:
    result.setdefault(i, result["html"])

# VS Code gets these from separate language extensions.
result["python"]["indentationRules"] = {"decreaseIndentPattern": r"^\s*(?:elif\b.*|else|except\b.*|finally)\s*:\s*$"}
doc_rules = [r for r in result["javascript"]["onEnterRules"] if "*" in json.dumps(r["action"].get("appendText", "")) or "removeText" in r["action"]]
for i, cfg in result.items():
    if cfg.get("comments", {}).get("blockComment") == ["/*", "*/"] and "css" not in i:
        rules = cfg.setdefault("onEnterRules", [])
        if not any("*" in r["action"].get("appendText", "") for r in rules):
            rules[:0] = doc_rules

with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "languages.json"), "w") as f:
    json.dump(dict(sorted(result.items())), f, separators=(",", ":"), ensure_ascii=False)
print(len(result), "languages")
