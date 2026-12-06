package twinrt

import (
	"fmt"
	"math/big"
	"strings"
)

// Type kinds (TypeRef.Kind).
const (
	KindBool   = "bool"
	KindInt    = "int"
	KindEnum   = "enum"
	KindRef    = "ref"
	KindRecord = "record"
	KindSet    = "set"
	KindMap    = "map"
	KindSeq    = "seq"
	KindOpt    = "opt"
)

// TypeRef describes an IR type (SPEC.md §6.3, §12.1). TypeRefs are immutable
// once built and are shared by pointer between values of that type: callers
// (generated code included) must never modify a TypeRef after constructing
// it, nor one obtained from Value.Type. Fields are exported only so that
// generated code can declare types as composite literals.
type TypeRef struct {
	Kind   string     // one of the Kind* constants
	Name   string     // named type, if any
	Lo, Hi int64      // int bounds
	Enum   []string   // enum members, declaration order
	Actor  string     // ref target actor
	Fields []FieldRef // record fields, declaration order
	Elem   *TypeRef   // set/seq/opt element, map value
	Key    *TypeRef   // map key
	MaxLen int        // seq N

	count int // ref: number of instances of Actor
}

// FieldRef is a named record field or action parameter.
type FieldRef struct {
	Name string
	Type TypeRef
}

// Type constructors. They are used by generated code and tests.

// BoolType returns the bool type.
func BoolType() *TypeRef { return &TypeRef{Kind: KindBool} }

// IntType returns int[lo..hi].
func IntType(lo, hi int64) *TypeRef { return &TypeRef{Kind: KindInt, Lo: lo, Hi: hi} }

// EnumType returns enum{members...}.
func EnumType(members ...string) *TypeRef {
	return &TypeRef{Kind: KindEnum, Enum: append([]string(nil), members...)}
}

// RefType returns ref<actor> for an actor with count instances.
func RefType(actor string, count int) *TypeRef {
	return &TypeRef{Kind: KindRef, Actor: actor, count: count}
}

// RecordType returns record{fields...}.
func RecordType(fields ...FieldRef) *TypeRef {
	return &TypeRef{Kind: KindRecord, Fields: append([]FieldRef(nil), fields...)}
}

// SetType returns set<elem>.
func SetType(elem *TypeRef) *TypeRef { return &TypeRef{Kind: KindSet, Elem: elem} }

// MapType returns map<key, val>.
func MapType(key, val *TypeRef) *TypeRef { return &TypeRef{Kind: KindMap, Key: key, Elem: val} }

// SeqType returns seq<elem, maxLen>.
func SeqType(elem *TypeRef, maxLen int) *TypeRef {
	return &TypeRef{Kind: KindSeq, Elem: elem, MaxLen: maxLen}
}

// OptType returns opt<elem>.
func OptType(elem *TypeRef) *TypeRef { return &TypeRef{Kind: KindOpt, Elem: elem} }

// Named returns a copy of t carrying a type name.
func (t *TypeRef) Named(name string) *TypeRef {
	c := *t
	c.Name = name
	return &c
}

// Count returns the number of instances of a ref type's actor.
func (t *TypeRef) Count() int { return t.count }

// FieldIndex returns the index of a record field, or -1.
func (t *TypeRef) FieldIndex(name string) int {
	for i, f := range t.Fields {
		if f.Name == name {
			return i
		}
	}
	return -1
}

// EnumIndex returns the index of an enum member, or -1.
func (t *TypeRef) EnumIndex(member string) int {
	for i, m := range t.Enum {
		if m == member {
			return i
		}
	}
	return -1
}

// String renders the type in IR syntax.
func (t *TypeRef) String() string {
	switch t.Kind {
	case KindBool:
		return "bool"
	case KindInt:
		return fmt.Sprintf("int[%d..%d]", t.Lo, t.Hi)
	case KindEnum:
		return "enum{" + strings.Join(t.Enum, ", ") + "}"
	case KindRef:
		return "ref<" + t.Actor + ">"
	case KindRecord:
		parts := make([]string, len(t.Fields))
		for i, f := range t.Fields {
			parts[i] = f.Name + ": " + f.Type.String()
		}
		return "record{" + strings.Join(parts, ", ") + "}"
	case KindSet:
		return "set<" + t.Elem.String() + ">"
	case KindMap:
		return "map<" + t.Key.String() + ", " + t.Elem.String() + ">"
	case KindSeq:
		return fmt.Sprintf("seq<%s, %d>", t.Elem.String(), t.MaxLen)
	case KindOpt:
		return "opt<" + t.Elem.String() + ">"
	}
	return "invalid"
}

// MaxCardinalityBits bounds Cardinality: a count needing more bits than
// this is saturated to 2^MaxCardinalityBits. Every bound Faultline checks is
// far below it, so saturation never changes a decision.
const MaxCardinalityBits = 4096

var cardCap = new(big.Int).Lsh(big.NewInt(1), MaxCardinalityBits)

// Cardinality returns the number of distinct values of t, computed
// arithmetically (never by enumeration). Results above 2^MaxCardinalityBits
// are saturated to that value.
func (t *TypeRef) Cardinality() *big.Int {
	n := t.cardinality()
	if n.Cmp(cardCap) > 0 {
		return new(big.Int).Set(cardCap)
	}
	return n
}

func (t *TypeRef) cardinality() *big.Int {
	switch t.Kind {
	case KindBool:
		return big.NewInt(2)
	case KindInt:
		return new(big.Int).Add(new(big.Int).Sub(big.NewInt(t.Hi), big.NewInt(t.Lo)), big.NewInt(1))
	case KindEnum:
		return big.NewInt(int64(len(t.Enum)))
	case KindRef:
		return new(big.Int).Add(big.NewInt(int64(t.count)), big.NewInt(1))
	case KindRecord:
		n := big.NewInt(1)
		for i := range t.Fields {
			n.Mul(n, t.Fields[i].Type.Cardinality())
			if n.Cmp(cardCap) > 0 {
				n.Set(cardCap) // clamp, but keep going: a later empty field makes 0
			}
		}
		return n
	case KindSet:
		e := t.Elem.Cardinality()
		if !e.IsInt64() || e.Int64() > MaxCardinalityBits {
			return new(big.Int).Set(cardCap)
		}
		return new(big.Int).Lsh(big.NewInt(1), uint(e.Int64()))
	case KindMap:
		// Each key is absent or maps to one of |V| values.
		k := t.Key.Cardinality()
		v := new(big.Int).Add(t.Elem.Cardinality(), big.NewInt(1))
		if p := boundedPowBits(v, k, MaxCardinalityBits); p != nil {
			return p
		}
		return new(big.Int).Set(cardCap)
	case KindSeq:
		// Geometric series: sum_{l=0}^{MaxLen} e^l.
		e := t.Elem.Cardinality()
		n := big.NewInt(int64(t.MaxLen))
		if e.Sign() == 0 {
			return big.NewInt(1)
		}
		if e.Cmp(big.NewInt(1)) == 0 {
			return n.Add(n, big.NewInt(1))
		}
		// The numerator e^(n+1) may exceed the cap while the quotient
		// (about e^n) does not, so allow it twice the bits.
		p := boundedPowBits(e, new(big.Int).Add(n, big.NewInt(1)), 2*MaxCardinalityBits)
		if p == nil {
			return new(big.Int).Set(cardCap)
		}
		p.Sub(p, big.NewInt(1))
		return p.Quo(p, new(big.Int).Sub(e, big.NewInt(1)))
	case KindOpt:
		return new(big.Int).Add(t.Elem.Cardinality(), big.NewInt(1))
	}
	return big.NewInt(0)
}

// boundedPowBits returns b^e, or nil when the result would need more than
// about maxBits bits (b >= 0, e >= 0).
func boundedPowBits(b, e *big.Int, maxBits int64) *big.Int {
	if e.Sign() == 0 || b.Cmp(big.NewInt(1)) <= 0 {
		return new(big.Int).Exp(b, e, nil)
	}
	// b >= 2: the result has at least e*(bitlen(b)-1)+1 bits.
	per := int64(b.BitLen() - 1)
	if per == 0 {
		per = 1
	}
	if !e.IsInt64() || e.Int64() > maxBits/per {
		return nil
	}
	return new(big.Int).Exp(b, e, nil)
}
