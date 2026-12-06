package twinrt

import "iter"

// Domain enumerates every value of t lazily, in canonical order
// (SPEC.md §6.3.3). It never materializes the whole domain; callers may stop
// early. Use Cardinality to learn the size first.
func Domain(t *TypeRef) iter.Seq[Value] {
	return func(yield func(Value) bool) {
		enumerate(t, yield)
	}
}

// enumerate yields values of t in canonical order; it returns false if the
// consumer stopped.
func enumerate(t *TypeRef, yield func(Value) bool) bool {
	switch t.Kind {
	case KindBool:
		return yield(Value{t: t}) && yield(Value{t: t, i: 1})
	case KindInt:
		for n := t.Lo; n <= t.Hi; n++ {
			if !yield(Value{t: t, i: n}) {
				return false
			}
			if n == t.Hi { // avoid wrapping past MaxInt64
				break
			}
		}
		return true
	case KindEnum:
		for k := range t.Enum {
			if !yield(Value{t: t, i: int64(k)}) {
				return false
			}
		}
		return true
	case KindRef:
		for k := -1; k < t.count; k++ {
			if !yield(Value{t: t, i: int64(k)}) {
				return false
			}
		}
		return true
	case KindOpt:
		if !yield(Value{t: t}) {
			return false
		}
		return enumerate(t.Elem, func(e Value) bool {
			return yield(Value{t: t, i: 1, s: []Value{e}})
		})
	case KindRecord:
		return enumRecord(t, 0, make([]Value, len(t.Fields)), yield)
	case KindSet:
		return enumSet(t, new([]Value), yield)
	case KindSeq:
		return enumSeq(t, new([]Value), yield)
	case KindMap:
		return enumMap(t, new([]Value), yield)
	}
	return true
}

func enumRecord(t *TypeRef, k int, cur []Value, yield func(Value) bool) bool {
	if k == len(t.Fields) {
		return yield(Value{t: t, s: append([]Value(nil), cur...)})
	}
	return enumerate(&t.Fields[k].Type, func(f Value) bool {
		cur[k] = f
		return enumRecord(t, k+1, cur, yield)
	})
}

// The collection enumerators share one path buffer per traversal, pushing
// before each recursive step and popping after it, and copy only when they
// yield, so live memory is linear in the path length.

// enumSet yields subsets in lexicographic order of their sorted element
// lists: {}, {a}, {a,b}, {a,b,c}, {a,c}, {b}, {b,c}, {c}. The element domain
// is enumerated lazily at each level, skipping elements not greater than
// the current maximum.
func enumSet(t *TypeRef, buf *[]Value, yield func(Value) bool) bool {
	if !yield(Value{t: t, s: clonePath(*buf)}) {
		return false
	}
	return enumerate(t.Elem, func(e Value) bool {
		n := len(*buf)
		if n > 0 && Compare(e, (*buf)[n-1]) <= 0 {
			return true
		}
		*buf = append(*buf, e)
		ok := enumSet(t, buf, yield)
		*buf = (*buf)[:n]
		return ok
	})
}

func enumSeq(t *TypeRef, buf *[]Value, yield func(Value) bool) bool {
	if !yield(Value{t: t, s: clonePath(*buf)}) {
		return false
	}
	if len(*buf) == t.MaxLen {
		return true
	}
	return enumerate(t.Elem, func(e Value) bool {
		n := len(*buf)
		*buf = append(*buf, e)
		ok := enumSeq(t, buf, yield)
		*buf = (*buf)[:n]
		return ok
	})
}

// enumMap yields partial maps in lexicographic order of their sorted
// (key, value) pair lists. Keys are enumerated lazily, as in enumSet.
func enumMap(t *TypeRef, buf *[]Value, yield func(Value) bool) bool {
	if !yield(Value{t: t, s: clonePath(*buf)}) {
		return false
	}
	return enumerate(t.Key, func(k Value) bool {
		if n := len(*buf); n > 0 && Compare(k, (*buf)[n-2]) <= 0 {
			return true
		}
		return enumerate(t.Elem, func(v Value) bool {
			n := len(*buf)
			*buf = append(*buf, k, v)
			ok := enumMap(t, buf, yield)
			*buf = (*buf)[:n]
			return ok
		})
	})
}

func clonePath(p []Value) []Value {
	if len(p) == 0 {
		return nil
	}
	return append([]Value(nil), p...)
}
