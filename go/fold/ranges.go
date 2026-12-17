package fold

import "strings"

// Compute finds foldable ranges: indented blocks, plus regions between start
// and end marker lines. The marker functions may be nil.
func Compute(lines []string, tabSize int, start, end func(string) bool) []Range {
	type open struct{ line, indent int }
	var stack []open
	var markers []int
	byStart := map[int]int{}
	last := -1 // last non-blank line
	add := func(from, to int) {
		if to > from && to > byStart[from] {
			byStart[from] = to
		}
	}
	closeTo := func(indent int) {
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			add(stack[len(stack)-1].line, last)
			stack = stack[:len(stack)-1]
		}
	}
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := 0
		for _, c := range []byte(line) {
			if c == '\t' {
				indent += tabSize - indent%tabSize
			} else if c == ' ' {
				indent++
			} else {
				break
			}
		}
		closeTo(indent)
		stack = append(stack, open{i, indent})
		last = i
		if start != nil && start(line) {
			markers = append(markers, i)
		} else if end != nil && len(markers) > 0 && end(line) {
			add(markers[len(markers)-1], i)
			markers = markers[:len(markers)-1]
		}
	}
	closeTo(-1)
	ranges := make([]Range, 0, len(byStart))
	for s, e := range byStart {
		ranges = append(ranges, Range{StartLine: s, EndLine: e})
	}
	return ranges
}

// Enclosing returns the innermost open range around a line.
func (s *State) Enclosing(line int) (best *Range) {
	for i := range s.ranges {
		r := &s.ranges[i]
		if line > r.StartLine && line <= r.EndLine && !s.collapsed[r.StartLine] && (best == nil || r.StartLine > best.StartLine) {
			best = r
		}
	}
	return best
}
