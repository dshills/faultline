package expr

import (
	"math"
	"math/big"

	"github.com/dshills/faultline/internal/ir"
)

// Identical reports whether a and b are the same type structurally (type
// names are ignored; int bounds must match).
func Identical(a, b *ir.Type) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case ir.KindBool:
		return true
	case ir.KindInt:
		return a.Lo == b.Lo && a.Hi == b.Hi
	case ir.KindEnum:
		if len(a.Members) != len(b.Members) {
			return false
		}
		for i := range a.Members {
			if a.Members[i] != b.Members[i] {
				return false
			}
		}
		return true
	case ir.KindRef:
		return a.Actor == b.Actor
	case ir.KindRecord:
		if len(a.Fields) != len(b.Fields) {
			return false
		}
		for i := range a.Fields {
			if a.Fields[i].Name != b.Fields[i].Name || !Identical(a.Fields[i].Type, b.Fields[i].Type) {
				return false
			}
		}
		return true
	case ir.KindSet, ir.KindOpt:
		return Identical(a.Elem, b.Elem)
	case ir.KindMap:
		return Identical(a.Key, b.Key) && Identical(a.Elem, b.Elem)
	case ir.KindSeq:
		return a.MaxLen == b.MaxLen && Identical(a.Elem, b.Elem)
	}
	return false
}

// Comparable reports whether == and != accept operands of types a and b:
// two ints of any bounds, or identical types.
func Comparable(a, b *ir.Type) bool {
	if a == nil || b == nil {
		return false
	}
	if a.Kind == ir.KindInt && b.Kind == ir.KindInt {
		return true
	}
	return Identical(a, b)
}

// coerceTo converts x to type to for a store, inserting Coerce nodes. It
// returns nil when x is not assignable.
func coerceTo(x Expr, to *ir.Type) Expr {
	from := x.Type()
	if from == nil || to == nil {
		return nil
	}
	switch {
	case to.Kind == ir.KindInt && from.Kind == ir.KindInt:
		if from.Lo >= to.Lo && from.Hi <= to.Hi {
			return x
		}
		return &Coerce{exprBase: exprBase{T: to, P: x.Position()}, Op: CoerceRange, X: x}
	case to.Kind == ir.KindOpt && from.Kind != ir.KindOpt:
		inner := coerceTo(x, to.Elem)
		if inner == nil {
			return nil
		}
		return &Coerce{exprBase: exprBase{T: to, P: x.Position()}, Op: CoerceSome, X: inner}
	case Identical(from, to):
		return x
	}
	return nil
}

// typeString renders a type for messages.
func typeString(t *ir.Type) string {
	switch {
	case t == nil:
		return "<invalid>"
	case IsInt64(t):
		return "int"
	case t.Name != "":
		return t.Name
	}
	return t.String()
}

var maxDomain = big.NewInt(math.MaxInt32)

// cardinality returns the number of values of t, saturated at 2^31-1.
func cardinality(t *ir.Type) int64 {
	if IsInt64(t) {
		return math.MaxInt32
	}
	c := t.RuntimeType().Cardinality()
	if c.Cmp(maxDomain) > 0 {
		return math.MaxInt32
	}
	return c.Int64()
}

// maxCollectionSize returns the most elements a set, map, or seq of type t
// can hold.
func maxCollectionSize(t *ir.Type) int64 {
	switch t.Kind {
	case ir.KindSet:
		return cardinality(t.Elem)
	case ir.KindMap:
		return cardinality(t.Key)
	case ir.KindSeq:
		return int64(t.MaxLen)
	}
	return 0
}

// enumTypes collects every enum type reachable from the twin's declared
// types, in declaration order, deduplicated structurally.
func enumTypes(t *ir.Twin) []*ir.Type {
	var out []*ir.Type
	seen := map[*ir.Type]bool{}
	var walk func(*ir.Type)
	walk = func(ty *ir.Type) {
		if ty == nil || seen[ty] {
			return
		}
		seen[ty] = true
		switch ty.Kind {
		case ir.KindEnum:
			for _, o := range out {
				if Identical(o, ty) {
					return
				}
			}
			out = append(out, ty)
		case ir.KindRecord:
			for _, f := range ty.Fields {
				walk(f.Type)
			}
		case ir.KindSet, ir.KindOpt, ir.KindSeq:
			walk(ty.Elem)
		case ir.KindMap:
			walk(ty.Key)
			walk(ty.Elem)
		}
	}
	for i := range t.Types {
		walk(t.Types[i].Type)
	}
	for i := range t.Globals {
		walk(t.Globals[i].Type)
	}
	for i := range t.Actors {
		for j := range t.Actors[i].State {
			walk(t.Actors[i].State[j].Type)
		}
	}
	for i := range t.Channels {
		walk(t.Channels[i].Message)
	}
	for i := range t.Actions {
		for j := range t.Actions[i].Params {
			walk(t.Actions[i].Params[j].Type)
		}
		walk(t.Actions[i].Returns)
	}
	return out
}
