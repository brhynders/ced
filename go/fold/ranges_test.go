package fold

import (
	"sort"
	"strings"
	"testing"
)

func TestCompute(t *testing.T) {
	src := "func a() {\n\tif x {\n\t\ty\n\n\t}\n}\n// #region r\nvar a\nvar b\n// #endregion\n\nend"
	has := func(s string) func(string) bool { return func(l string) bool { return strings.Contains(l, s) } }
	got := Compute(strings.Split(src, "\n"), 4, has("#region"), has("#endregion"))
	sort.Slice(got, func(i, j int) bool { return got[i].StartLine < got[j].StartLine })
	want := []Range{{0, 4}, {1, 2}, {6, 9}}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
