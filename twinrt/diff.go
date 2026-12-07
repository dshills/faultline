package twinrt

import "sort"

// Change is one differing path between two observations. A nil Before or
// After means the path is absent on that side.
type Change struct {
	Path   string
	Before *Value
	After  *Value
}

// Diff returns the paths whose values differ between before and after,
// sorted by path (§15.1 "changed state", `replay --full`).
func Diff(before, after Observation) []Change {
	paths := make([]string, 0, len(before)+len(after))
	for p := range before {
		paths = append(paths, p)
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	var out []Change
	for _, p := range paths {
		b, inB := before[p]
		a, inA := after[p]
		if inB && inA && Equal(a, b) {
			continue
		}
		c := Change{Path: p}
		if inB {
			c.Before = &b
		}
		if inA {
			c.After = &a
		}
		out = append(out, c)
	}
	return out
}
