package twinrt

// Compare orders two values of the same type canonically (SPEC.md §6.3.3):
// false < true; ints numerically; enums by declaration order; refs by index
// with none first; records, sets, maps, and sequences lexicographically by
// their canonical element lists; options with none first. It returns -1, 0,
// or +1.
func Compare(a, b Value) int {
	if a.i != b.i {
		if a.i < b.i {
			return -1
		}
		return 1
	}
	return compareLists(a.s, b.s)
}

func compareLists(a, b []Value) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for k := 0; k < n; k++ {
		if c := Compare(a[k], b[k]); c != 0 {
			return c
		}
	}
	switch {
	case len(a) < len(b):
		return -1
	case len(a) > len(b):
		return 1
	}
	return 0
}

// Equal reports structural equality of two values of the same type.
func Equal(a, b Value) bool { return Compare(a, b) == 0 }
