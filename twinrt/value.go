package twinrt

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Value is an immutable model value of any IR type (SPEC.md §6.3). Every
// value carries a pointer to its TypeRef so it can be rendered without
// global state. Operations that "modify" a value return a new one; the
// receiver is never changed, which gives the IR its value semantics
// (§6.8.2).
//
// Representation by kind:
//
//	bool   i = 0|1
//	int    i = value
//	enum   i = member index
//	ref    i = instance index, -1 for none
//	record s = field values in declaration order
//	set    s = elements, sorted canonically, no duplicates
//	map    s = k0, v0, k1, v1, ... sorted by key
//	seq    s = elements in order
//	opt    i = 0 (none) | 1 (some); s = [elem] when some
type Value struct {
	t *TypeRef
	i int64
	s []Value
}

// Type returns the value's type.
func (v Value) Type() *TypeRef { return v.t }

// Kind returns the value's type kind, or "" for the zero Value.
func (v Value) Kind() string {
	if v.t == nil {
		return ""
	}
	return v.t.Kind
}

// IsValid reports whether v was constructed (not the zero Value).
func (v Value) IsValid() bool { return v.t != nil }

// Constructors.

// Bool returns a bool value.
func Bool(b bool) Value {
	if b {
		return Value{t: boolType, i: 1}
	}
	return Value{t: boolType}
}

var boolType = BoolType()

// Int returns an int value of type t. It does not range-check; use
// CheckRange when storing (§6.3.2).
func Int(t *TypeRef, n int64) Value { return Value{t: t, i: n} }

// EnumAt returns the enum member with index idx.
func EnumAt(t *TypeRef, idx int) Value { return Value{t: t, i: int64(idx)} }

// EnumNamed returns the named enum member; it panics on an unknown member,
// which indicates a codegen bug.
func EnumNamed(t *TypeRef, member string) Value {
	idx := t.EnumIndex(member)
	if idx < 0 {
		panic(fmt.Sprintf("twinrt: enum %s has no member %q", t, member))
	}
	return Value{t: t, i: int64(idx)}
}

// Ref returns a reference to instance idx; idx < 0 means none. It panics if
// idx is not below the actor's instance count.
func Ref(t *TypeRef, idx int) Value {
	if idx < 0 {
		idx = -1
	}
	if idx >= t.count {
		panic(fmt.Sprintf("twinrt: %s has no instance %d", t, idx))
	}
	return Value{t: t, i: int64(idx)}
}

// NoneRef returns the none reference of type t.
func NoneRef(t *TypeRef) Value { return Value{t: t, i: -1} }

// Record returns a record value; fields must be in declaration order.
func Record(t *TypeRef, fields ...Value) Value {
	return Value{t: t, s: append([]Value(nil), fields...)}
}

// EmptySet returns the empty set of type t.
func EmptySet(t *TypeRef) Value { return Value{t: t} }

// SetOf returns a set containing elems (duplicates removed).
func SetOf(t *TypeRef, elems ...Value) Value {
	s := append([]Value(nil), elems...)
	slices.SortFunc(s, Compare)
	s = slices.CompactFunc(s, Equal)
	if len(s) == 0 {
		s = nil
	}
	return Value{t: t, s: s}
}

// EmptyMap returns the empty map of type t.
func EmptyMap(t *TypeRef) Value { return Value{t: t} }

// EmptySeq returns the empty sequence of type t.
func EmptySeq(t *TypeRef) Value { return Value{t: t} }

// SeqOf returns a sequence of elems without checking MaxLen.
func SeqOf(t *TypeRef, elems ...Value) Value {
	return Value{t: t, s: append([]Value(nil), elems...)}
}

// None returns the none option of type t.
func None(t *TypeRef) Value { return Value{t: t} }

// Some returns some(elem) of option type t.
func Some(t *TypeRef, elem Value) Value { return Value{t: t, i: 1, s: []Value{elem}} }

// Zero returns the zero value of t (§6.3.1).
func Zero(t *TypeRef) Value {
	switch t.Kind {
	case KindBool:
		return Value{t: t}
	case KindInt:
		switch {
		case t.Lo >= 0:
			return Value{t: t, i: t.Lo}
		case t.Hi >= 0:
			return Value{t: t, i: 0}
		default:
			return Value{t: t, i: t.Lo}
		}
	case KindEnum:
		return Value{t: t}
	case KindRef:
		return Value{t: t, i: -1}
	case KindRecord:
		fs := make([]Value, len(t.Fields))
		for i := range t.Fields {
			fs[i] = Zero(&t.Fields[i].Type)
		}
		return Value{t: t, s: fs}
	default: // set, map, seq, opt
		return Value{t: t}
	}
}

// Accessors.

// AsBool returns a bool value.
func (v Value) AsBool() bool { return v.i != 0 }

// AsInt returns an int value (also the enum index or ref index).
func (v Value) AsInt() int64 { return v.i }

// EnumName returns the member name of an enum value.
func (v Value) EnumName() string {
	if v.i < 0 || int(v.i) >= len(v.t.Enum) {
		return "?"
	}
	return v.t.Enum[v.i]
}

// IsNone reports whether a ref or option is none.
func (v Value) IsNone() bool {
	if v.t != nil && v.t.Kind == KindRef {
		return v.i < 0
	}
	return v.i == 0
}

// RefIndex returns the instance index of a ref (-1 for none).
func (v Value) RefIndex() int { return int(v.i) }

// Field returns record field i.
func (v Value) Field(i int) Value { return v.s[i] }

// WithField returns a copy of record v with field i replaced.
func (v Value) WithField(i int, f Value) Value {
	s := append([]Value(nil), v.s...)
	s[i] = f
	return Value{t: v.t, i: v.i, s: s}
}

// Len returns the number of elements of a set, map (entries), or sequence.
func (v Value) Len() int {
	if v.t != nil && v.t.Kind == KindMap {
		return len(v.s) / 2
	}
	return len(v.s)
}

// Elems returns the elements of a set or sequence, or the keys of a map, in
// canonical/sequence order. The returned slice is a copy.
func (v Value) Elems() []Value {
	if v.t != nil && v.t.Kind == KindMap {
		ks := make([]Value, 0, len(v.s)/2)
		for i := 0; i < len(v.s); i += 2 {
			ks = append(ks, v.s[i])
		}
		return ks
	}
	return append([]Value(nil), v.s...)
}

// At returns sequence element i; ok is false when out of range.
func (v Value) At(i int64) (Value, bool) {
	if i < 0 || i >= int64(len(v.s)) {
		return Value{}, false
	}
	return v.s[i], true
}

// WithAt returns a copy of sequence v with element i replaced; ok is false
// when out of range.
func (v Value) WithAt(i int64, e Value) (Value, bool) {
	if i < 0 || i >= int64(len(v.s)) {
		return Value{}, false
	}
	s := append([]Value(nil), v.s...)
	s[i] = e
	return Value{t: v.t, s: s}, true
}

// Append returns sequence v with e appended; ok is false if that would
// exceed MaxLen.
func (v Value) Append(e Value) (Value, bool) {
	if len(v.s) >= v.t.MaxLen {
		return Value{}, false
	}
	s := make([]Value, len(v.s), len(v.s)+1)
	copy(s, v.s)
	return Value{t: v.t, s: append(s, e)}, true
}

// Head returns the first sequence element; ok is false when empty.
func (v Value) Head() (Value, bool) {
	if len(v.s) == 0 {
		return Value{}, false
	}
	return v.s[0], true
}

// Tail returns the sequence without its first element; ok is false when empty.
func (v Value) Tail() (Value, bool) {
	if len(v.s) == 0 {
		return Value{}, false
	}
	return Value{t: v.t, s: append([]Value(nil), v.s[1:]...)}, true
}

// Unwrap returns the element of some(x); ok is false for none.
func (v Value) Unwrap() (Value, bool) {
	if v.i == 0 || len(v.s) == 0 {
		return Value{}, false
	}
	return v.s[0], true
}

// Set operations.

func (v Value) setFind(e Value) (int, bool) {
	lo, hi := 0, len(v.s)
	for lo < hi {
		m := (lo + hi) / 2
		c := Compare(v.s[m], e)
		if c == 0 {
			return m, true
		}
		if c < 0 {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return lo, false
}

// SetHas reports whether set v contains e.
func (v Value) SetHas(e Value) bool {
	_, ok := v.setFind(e)
	return ok
}

// SetAdd returns set v with e added.
func (v Value) SetAdd(e Value) Value {
	i, ok := v.setFind(e)
	if ok {
		return v
	}
	s := make([]Value, 0, len(v.s)+1)
	s = append(s, v.s[:i]...)
	s = append(s, e)
	s = append(s, v.s[i:]...)
	return Value{t: v.t, s: s}
}

// SetRemove returns set v without e.
func (v Value) SetRemove(e Value) Value {
	i, ok := v.setFind(e)
	if !ok {
		return v
	}
	s := make([]Value, 0, len(v.s)-1)
	s = append(s, v.s[:i]...)
	s = append(s, v.s[i+1:]...)
	return Value{t: v.t, s: s}
}

// Map operations.

func (v Value) mapFind(k Value) (int, bool) {
	lo, hi := 0, len(v.s)/2
	for lo < hi {
		m := (lo + hi) / 2
		c := Compare(v.s[2*m], k)
		if c == 0 {
			return m, true
		}
		if c < 0 {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return lo, false
}

// MapHas reports whether map v has key k.
func (v Value) MapHas(k Value) bool {
	_, ok := v.mapFind(k)
	return ok
}

// MapGet returns m[k], or the value type's zero value when k is absent.
func (v Value) MapGet(k Value) Value {
	if i, ok := v.mapFind(k); ok {
		return v.s[2*i+1]
	}
	return Zero(v.t.Elem)
}

// MapSet returns map v with k bound to val.
func (v Value) MapSet(k, val Value) Value {
	i, ok := v.mapFind(k)
	if ok {
		s := append([]Value(nil), v.s...)
		s[2*i+1] = val
		return Value{t: v.t, s: s}
	}
	s := make([]Value, 0, len(v.s)+2)
	s = append(s, v.s[:2*i]...)
	s = append(s, k, val)
	s = append(s, v.s[2*i:]...)
	return Value{t: v.t, s: s}
}

// MapDelete returns map v without key k.
func (v Value) MapDelete(k Value) Value {
	i, ok := v.mapFind(k)
	if !ok {
		return v
	}
	s := make([]Value, 0, len(v.s)-2)
	s = append(s, v.s[:2*i]...)
	s = append(s, v.s[2*i+2:]...)
	return Value{t: v.t, s: s}
}

// MapEntry returns the i-th (key, value) pair in canonical order.
func (v Value) MapEntry(i int) (Value, Value) { return v.s[2*i], v.s[2*i+1] }

// InRange reports whether an int value fits its type's bounds.
func (v Value) InRange() bool {
	if v.t == nil || v.t.Kind != KindInt {
		return true
	}
	return v.i >= v.t.Lo && v.i <= v.t.Hi
}

// String renders v for humans: ints as numbers, enums by name, refs as
// actor#i or none, collections in braces/brackets.
func (v Value) String() string {
	var b strings.Builder
	v.write(&b)
	return b.String()
}

func (v Value) write(b *strings.Builder) {
	if v.t == nil {
		b.WriteString("<invalid>")
		return
	}
	switch v.t.Kind {
	case KindBool:
		b.WriteString(strconv.FormatBool(v.i != 0))
	case KindInt:
		b.WriteString(strconv.FormatInt(v.i, 10))
	case KindEnum:
		b.WriteString(v.EnumName())
	case KindRef:
		if v.i < 0 {
			b.WriteString("none")
		} else {
			b.WriteString(v.t.Actor + "#" + strconv.FormatInt(v.i, 10))
		}
	case KindRecord:
		b.WriteByte('{')
		for i, f := range v.s {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(v.t.Fields[i].Name + ": ")
			f.write(b)
		}
		b.WriteByte('}')
	case KindSet:
		b.WriteByte('{')
		for i, e := range v.s {
			if i > 0 {
				b.WriteString(", ")
			}
			e.write(b)
		}
		b.WriteByte('}')
	case KindMap:
		b.WriteByte('{')
		for i := 0; i < len(v.s); i += 2 {
			if i > 0 {
				b.WriteString(", ")
			}
			v.s[i].write(b)
			b.WriteString(": ")
			v.s[i+1].write(b)
		}
		b.WriteByte('}')
	case KindSeq:
		b.WriteByte('[')
		for i, e := range v.s {
			if i > 0 {
				b.WriteString(", ")
			}
			e.write(b)
		}
		b.WriteByte(']')
	case KindOpt:
		if v.i == 0 {
			b.WriteString("none")
		} else {
			b.WriteString("some(")
			v.s[0].write(b)
			b.WriteByte(')')
		}
	}
}

// Conforms reports whether v is a valid value of type t: same structure,
// integers in range, enum and instance indexes valid, collection limits
// respected. It is the in-memory counterpart of ParseValue's validation.
func Conforms(v Value, t *TypeRef) bool {
	if v.t == nil || t == nil || v.t.Kind != t.Kind {
		return false
	}
	switch t.Kind {
	case KindBool:
		return v.i == 0 || v.i == 1
	case KindInt:
		return v.i >= t.Lo && v.i <= t.Hi
	case KindEnum:
		return v.i >= 0 && v.i < int64(len(t.Enum)) && v.i < int64(len(v.t.Enum)) && v.t.Enum[v.i] == t.Enum[v.i]
	case KindRef:
		return v.t.Actor == t.Actor && v.i >= -1 && v.i < int64(t.count)
	case KindRecord:
		if len(v.s) != len(t.Fields) {
			return false
		}
		for i := range t.Fields {
			if !Conforms(v.s[i], &t.Fields[i].Type) {
				return false
			}
		}
		return true
	case KindOpt:
		return v.i == 0 || (v.i == 1 && len(v.s) == 1 && Conforms(v.s[0], t.Elem))
	case KindSeq:
		if len(v.s) > t.MaxLen {
			return false
		}
		for _, e := range v.s {
			if !Conforms(e, t.Elem) {
				return false
			}
		}
		return true
	case KindSet:
		for i, e := range v.s {
			if !Conforms(e, t.Elem) || (i > 0 && Compare(v.s[i-1], e) >= 0) {
				return false
			}
		}
		return true
	case KindMap:
		if len(v.s)%2 != 0 {
			return false
		}
		for i := 0; i < len(v.s); i += 2 {
			if !Conforms(v.s[i], t.Key) || !Conforms(v.s[i+1], t.Elem) {
				return false
			}
			if i > 0 && Compare(v.s[i-2], v.s[i]) >= 0 {
				return false
			}
		}
		return true
	}
	return false
}

// RelabelRefs returns v with every instance reference of the actor's
// instances renamed by f(actor, index); none references are kept. Sets and
// maps are re-sorted so the result stays canonical. Used by the shrinker's
// instance renaming (§9 step 4).
func RelabelRefs(v Value, f func(actor string, idx int) int) Value {
	if v.t == nil {
		return v
	}
	switch v.t.Kind {
	case KindRef:
		if v.i < 0 {
			return v
		}
		return Value{t: v.t, i: int64(f(v.t.Actor, int(v.i)))}
	case KindRecord, KindSeq, KindOpt:
		if len(v.s) == 0 {
			return v
		}
		s := make([]Value, len(v.s))
		for i, e := range v.s {
			s[i] = RelabelRefs(e, f)
		}
		return Value{t: v.t, i: v.i, s: s}
	case KindSet:
		s := make([]Value, len(v.s))
		for i, e := range v.s {
			s[i] = RelabelRefs(e, f)
		}
		return SetOf(v.t, s...)
	case KindMap:
		out := Value{t: v.t}
		for i := 0; i+1 < len(v.s); i += 2 {
			out = out.MapSet(RelabelRefs(v.s[i], f), RelabelRefs(v.s[i+1], f))
		}
		return out
	}
	return v
}
