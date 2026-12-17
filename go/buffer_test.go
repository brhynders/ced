package main

import (
	"math/rand"
	"strings"
	"testing"
)

func offset(b *Buffer, p Pos) int {
	n := p.Col
	for _, l := range b.Lines[:p.Line] {
		n += len(l) + 1
	}
	return n
}

func TestBufferAgainstString(t *testing.T) {
	const start = "one\ntwo\n\nthree"
	for seed := range int64(200) {
		r := rand.New(rand.NewSource(seed))
		b, model := NewBuffer(start), start
		pick := func() Pos { l := r.Intn(len(b.Lines)); return Pos{l, r.Intn(len(b.Lines[l]) + 1)} }
		for range 200 {
			if r.Intn(12) == 0 {
				if _, ok := b.Undo(); ok {
					b.Redo()
				}
			}
			from, to := pick(), pick()
			if to.Less(from) || r.Intn(3) == 0 {
				to = from
			}
			ins := strings.Repeat(string("ab \n"[r.Intn(4)]), r.Intn(4))
			i, j := offset(b, from), offset(b, to)
			model = model[:i] + ins + model[j:]
			end := b.Replace(from, to, ins, from)
			if b.String() != model || offset(b, end) != i+len(ins) {
				t.Fatalf("seed %d: buffer differs from model", seed)
			}
		}
		for ok := true; ok; _, ok = b.Undo() {
		}
		if b.String() != start || b.Dirty() {
			t.Fatalf("seed %d: undo did not restore the start", seed)
		}
		for ok := true; ok; _, ok = b.Redo() {
		}
		if b.String() != model {
			t.Fatalf("seed %d: redo did not restore the end", seed)
		}
	}
}

func TestUndoGranularity(t *testing.T) {
	b := NewBuffer("")
	for _, c := range "ab cd" {
		b.Replace(b.End(), b.End(), string(c), b.End())
	}
	if cur, _ := b.Undo(); b.String() != "ab " || cur != (Pos{0, 3}) {
		t.Fatalf("%q %v", b.String(), cur)
	}
	b.MarkSaved()
	b.Replace(Pos{0, 3}, Pos{0, 3}, "x", Pos{0, 3})
	if _, ok := b.Redo(); ok || !b.Dirty() {
		t.Fatal("redo branch should be gone")
	}
	if b.Undo(); b.Dirty() {
		t.Fatal("undo back to the save point should be clean")
	}
}

func TestUpdate(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	text := func() string {
		var l []string
		for range 1 + r.Intn(6) {
			l = append(l, string("abc"[r.Intn(3)]))
		}
		return strings.Join(l, "\n")
	}
	for range 5000 {
		a, z := text(), text()
		b := NewBuffer(a)
		if b.Update(z, Pos{}); b.String() != z {
			t.Fatalf("%q -> %q gave %q", a, z, b.String())
		}
		if b.Undo(); b.String() != a {
			t.Fatalf("undo of %q -> %q gave %q", a, z, b.String())
		}
	}
}
