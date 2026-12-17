package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestAllLanguageRulesCompile(t *testing.T) {
	for _, f := range []string{"a.py", "a.go", "a.ts", "a.tsx", "a.html", "a.css", "a.rs", "a.toml", "Makefile", "a.sh", "a.vue", "a.c", "a.cpp", "a.md", "a.yaml", "a.json", "Dockerfile"} {
		l := languageFor("/x/" + f)
		start := time.Now()
		h := newHighlighter(l, []string{"x"})
		t.Log(f, l.ID, l.Name, l.Scope, string(l.Comments.LineComment), l.Comments.BlockComment, len(l.OnEnterRules), h != nil, time.Since(start))
		if h == nil {
			t.Errorf("%s has no grammar", f)
		}
	}
	_ = unmarshalAll(t)
	for _, p := range badPatterns {
		t.Error("pattern does not compile:", p)
	}
}

func unmarshalAll(t *testing.T) (n int) {
	for id, raw := range rawLanguages() {
		l := &Language{}
		if err := json.Unmarshal(raw, l); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		n++
	}
	return
}
