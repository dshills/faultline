package ir

import (
	"fmt"
	"math"
	"math/bits"
	"regexp"
	"strconv"
	"strings"

	"github.com/dshills/faultline/twinrt"
)

// Limits from SPEC.md §6.2–6.7.
const (
	MaxIntMagnitude = 1 << 20 // -2^20 ≤ lo ≤ hi ≤ 2^20
	MaxIntSpan      = 1024    // hi - lo ≤ 1024
	MaxEnumMembers  = 64
	MaxRecordFields = 16
	MaxSeqLen       = 32
	MinCapacity     = 1
	MaxCapacity     = 16
	MinCount        = 1
	MaxCount        = 8
	MaxNameLen      = 40
)

var (
	twinNameRE  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	enumIdentRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	identRE     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Type is a resolved type: named references are replaced by the declared
// type (sharing the declaration's *Type), constants are evaluated, and §6.3
// limits hold. Resolved types are immutable.
type Type struct {
	Kind    TypeKind // never KindNamed
	Name    string   // declared type name, if this is a named type
	Lo, Hi  int64    // KindInt
	Members []string // KindEnum
	Actor   string   // KindRef
	Count   int      // KindRef: instance count of Actor
	Fields  []Field  // KindRecord
	Elem    *Type    // set/seq/opt element, map value
	Key     *Type    // map key
	MaxLen  int      // KindSeq
}

// Field is a resolved record field.
type Field struct {
	Name string
	Type *Type
}

// String renders the structure of t, using declared names for nested named
// types.
func (t *Type) String() string {
	var b strings.Builder
	t.write(&b, true)
	return b.String()
}

func (t *Type) write(b *strings.Builder, top bool) {
	if t.Name != "" && !top {
		b.WriteString(t.Name)
		return
	}
	switch t.Kind {
	case KindBool:
		b.WriteString("bool")
	case KindInt:
		fmt.Fprintf(b, "int[%d..%d]", t.Lo, t.Hi)
	case KindEnum:
		b.WriteString("enum{" + strings.Join(t.Members, ", ") + "}")
	case KindRef:
		b.WriteString("ref<" + t.Actor + ">")
	case KindRecord:
		b.WriteString("record{")
		for i, f := range t.Fields {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(f.Name + ": ")
			f.Type.write(b, false)
		}
		b.WriteByte('}')
	case KindSet, KindOpt:
		b.WriteString(string(t.Kind) + "<")
		t.Elem.write(b, false)
		b.WriteByte('>')
	case KindMap:
		b.WriteString("map<")
		t.Key.write(b, false)
		b.WriteString(", ")
		t.Elem.write(b, false)
		b.WriteByte('>')
	case KindSeq:
		b.WriteString("seq<")
		t.Elem.write(b, false)
		fmt.Fprintf(b, ", %d>", t.MaxLen)
	}
}

// FieldIndex returns the index of a record field, or -1.
func (t *Type) FieldIndex(name string) int {
	for i, f := range t.Fields {
		if f.Name == name {
			return i
		}
	}
	return -1
}

// IsElementType reports whether t may be a set element or map key (§6.3).
func (t *Type) IsElementType() bool {
	switch t.Kind {
	case KindBool, KindInt, KindEnum, KindRef:
		return true
	}
	return false
}

// ZeroInt returns the zero value of an int[lo..hi] type (§6.3.1).
func (t *Type) ZeroInt() int64 {
	switch {
	case t.Lo >= 0:
		return t.Lo
	case t.Hi >= 0:
		return 0
	default:
		return t.Lo
	}
}

// ZeroLiteral renders the zero value of t (§6.3.1) in the expression literal
// syntax. Anonymous records render as "{f: v, ...}" (there is no literal for
// them in the expression language; the form is used only for hashing).
//
// Only the outermost record is expanded; a named record nested inside it
// renders as "Name{}" (its zero is determined by its declaration, which is
// hashed separately), so the literal cannot grow exponentially with
// records of records.
func (t *Type) ZeroLiteral() string { return t.zeroLiteral(true) }

func (t *Type) zeroLiteral(top bool) string {
	switch t.Kind {
	case KindBool:
		return "false"
	case KindInt:
		return strconv.FormatInt(t.ZeroInt(), 10)
	case KindEnum:
		return t.Members[0]
	case KindRef, KindOpt:
		return "none"
	case KindSet, KindMap, KindSeq:
		return "{}"
	case KindRecord:
		if t.Name != "" && !top {
			return t.Name + "{}"
		}
		var b strings.Builder
		b.WriteString(t.Name + "{")
		for i, f := range t.Fields {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(f.Name + ": " + f.Type.zeroLiteral(false))
		}
		b.WriteByte('}')
		return b.String()
	}
	return ""
}

// RuntimeType converts t to the runtime representation used by twinrt and
// generated code.
func (t *Type) RuntimeType() *twinrt.TypeRef {
	return t.runtime(map[*Type]*twinrt.TypeRef{})
}

func (t *Type) runtime(memo map[*Type]*twinrt.TypeRef) *twinrt.TypeRef {
	if r, ok := memo[t]; ok {
		return r
	}
	var r *twinrt.TypeRef
	switch t.Kind {
	case KindBool:
		r = twinrt.BoolType()
	case KindInt:
		r = twinrt.IntType(t.Lo, t.Hi)
	case KindEnum:
		r = twinrt.EnumType(t.Members...)
	case KindRef:
		r = twinrt.RefType(t.Actor, t.Count)
	case KindRecord:
		fields := make([]twinrt.FieldRef, len(t.Fields))
		for i, f := range t.Fields {
			fields[i] = twinrt.FieldRef{Name: f.Name, Type: *f.Type.runtime(memo)}
		}
		r = twinrt.RecordType(fields...)
	case KindSet:
		r = twinrt.SetType(t.Elem.runtime(memo))
	case KindMap:
		r = twinrt.MapType(t.Key.runtime(memo), t.Elem.runtime(memo))
	case KindSeq:
		r = twinrt.SeqType(t.Elem.runtime(memo), t.MaxLen)
	case KindOpt:
		r = twinrt.OptType(t.Elem.runtime(memo))
	}
	if t.Name != "" {
		r = r.Named(t.Name)
	}
	memo[t] = r
	return r
}

type reportFunc func(off int, rule, format string, args ...any)

// resolver resolves type expressions against declared types, constants, and
// actors.
type resolver struct {
	consts  map[string]*Constant
	actors  map[string]int // actor name -> count (0 if invalid)
	decls   map[string]int // type name -> index
	twin    *Twin
	state   []int // 0 unvisited, 1 visiting, 2 done
	resolve func(i int)
}

const (
	unvisited = iota
	visiting
	done
)

func (r *resolver) evalConst(c *ConstExpr, report reportFunc) (int64, bool) {
	switch c.Op {
	case ConstLit:
		return c.Value, true
	case ConstName:
		k, ok := r.consts[c.Name]
		if !ok {
			report(c.Offset, RuleType, "unknown constant %q", c.Name)
			return 0, false
		}
		if k.Kind != ConstInt {
			report(c.Offset, RuleType, "constant %q is not an integer", c.Name)
			return 0, false
		}
		return k.Int, true
	case ConstParen:
		return r.evalConst(c.X, report)
	case ConstNeg:
		x, ok := r.evalConst(c.X, report)
		if !ok {
			return 0, false
		}
		if x == math.MinInt64 {
			report(c.Offset, RuleType, "integer overflow in constant expression")
			return 0, false
		}
		return -x, true
	}
	x, okx := r.evalConst(c.X, report)
	y, oky := r.evalConst(c.Y, report)
	if !okx || !oky {
		return 0, false
	}
	var v int64
	var overflow bool
	switch c.Op {
	case ConstAdd:
		v = x + y
		overflow = (x > 0 && y > 0 && v < 0) || (x < 0 && y < 0 && v >= 0)
	case ConstSub:
		v = x - y
		overflow = (x >= 0 && y < 0 && v < 0) || (x < 0 && y > 0 && v >= 0)
	case ConstMul:
		v, overflow = mulOverflow(x, y)
	}
	if overflow {
		report(c.Offset, RuleType, "integer overflow in constant expression")
		return 0, false
	}
	return v, true
}

func mulOverflow(x, y int64) (int64, bool) {
	if x == 0 || y == 0 {
		return 0, false
	}
	neg := (x < 0) != (y < 0)
	ux, uy := absU(x), absU(y)
	hi, lo := bits.Mul64(ux, uy)
	if hi != 0 {
		return 0, true
	}
	if neg {
		if lo > 1<<63 {
			return 0, true
		}
		return int64(-lo), false
	}
	if lo > math.MaxInt64 {
		return 0, true
	}
	return int64(lo), false
}

func absU(x int64) uint64 {
	if x < 0 {
		return uint64(-(x + 1)) + 1
	}
	return uint64(x)
}

// typeOf resolves e. It returns nil if e has errors (all reported).
func (r *resolver) typeOf(e *TypeExpr, report reportFunc) *Type {
	if e == nil {
		return nil
	}
	switch e.Kind {
	case KindNamed:
		i, ok := r.decls[e.Name]
		if !ok {
			report(e.Offset, RuleType, "unknown type %q", e.Name)
			return nil
		}
		switch r.state[i] {
		case visiting:
			report(e.Offset, RuleType, "recursive type %q", e.Name)
			return nil
		case unvisited:
			r.resolve(i)
		}
		return r.twin.Types[i].Type
	case KindBool:
		return &Type{Kind: KindBool}
	case KindInt:
		lo, okl := r.evalConst(e.Lo, report)
		hi, okh := r.evalConst(e.Hi, report)
		if !okl || !okh {
			return nil
		}
		bad := false
		if lo < -MaxIntMagnitude || lo > MaxIntMagnitude {
			report(e.Lo.Offset, RuleType, "lower bound %d outside [-2^20, 2^20]", lo)
			bad = true
		}
		if hi < -MaxIntMagnitude || hi > MaxIntMagnitude {
			report(e.Hi.Offset, RuleType, "upper bound %d outside [-2^20, 2^20]", hi)
			bad = true
		}
		if bad {
			return nil
		}
		if lo > hi {
			report(e.Offset, RuleType, "empty int range: lower bound %d > upper bound %d", lo, hi)
			return nil
		}
		if hi-lo > MaxIntSpan {
			report(e.Offset, RuleType, "int range %d..%d spans %d values; hi - lo must be ≤ %d", lo, hi, hi-lo+1, MaxIntSpan)
			return nil
		}
		return &Type{Kind: KindInt, Lo: lo, Hi: hi}
	case KindEnum:
		if len(e.Members) > MaxEnumMembers {
			report(e.Offset, RuleType, "enum has %d members; at most %d allowed", len(e.Members), MaxEnumMembers)
			return nil
		}
		seen := map[string]bool{}
		t := &Type{Kind: KindEnum}
		ok := true
		for _, m := range e.Members {
			if !enumIdentRE.MatchString(m.Name) {
				report(m.Offset, RuleName, "enum member %q must match [a-z][a-z0-9_]*", m.Name)
				ok = false
			}
			if seen[m.Name] {
				report(m.Offset, RuleName, "duplicate enum member %q", m.Name)
				ok = false
			}
			seen[m.Name] = true
			t.Members = append(t.Members, m.Name)
		}
		if !ok {
			return nil
		}
		return t
	case KindRef:
		n, ok := r.actors[e.Actor]
		if !ok {
			report(e.Offset, RuleType, "ref to unknown actor %q", e.Actor)
			return nil
		}
		return &Type{Kind: KindRef, Actor: e.Actor, Count: n}
	case KindRecord:
		if len(e.Fields) > MaxRecordFields {
			report(e.Offset, RuleType, "record has %d fields; at most %d allowed", len(e.Fields), MaxRecordFields)
			return nil
		}
		seen := map[string]bool{}
		t := &Type{Kind: KindRecord}
		ok := true
		for _, f := range e.Fields {
			if seen[f.Name] {
				report(f.Offset, RuleName, "duplicate record field %q", f.Name)
				ok = false
			}
			seen[f.Name] = true
			ft := r.typeOf(f.Type, report)
			if ft == nil {
				ok = false
				continue
			}
			t.Fields = append(t.Fields, Field{Name: f.Name, Type: ft})
		}
		if !ok {
			return nil
		}
		return t
	case KindSet, KindOpt:
		el := r.typeOf(e.Elem, report)
		if el == nil {
			return nil
		}
		if e.Kind == KindSet && !el.IsElementType() {
			report(e.Elem.Offset, RuleType, "set element type must be bool, int, enum, or ref; found %s", el.Kind)
			return nil
		}
		return &Type{Kind: e.Kind, Elem: el}
	case KindMap:
		k := r.typeOf(e.Key, report)
		v := r.typeOf(e.Elem, report)
		if k == nil || v == nil {
			return nil
		}
		if !k.IsElementType() {
			report(e.Key.Offset, RuleType, "map key type must be bool, int, enum, or ref; found %s", k.Kind)
			return nil
		}
		return &Type{Kind: KindMap, Key: k, Elem: v}
	case KindSeq:
		el := r.typeOf(e.Elem, report)
		n, ok := r.evalConst(e.Size, report)
		if el == nil || !ok {
			return nil
		}
		if n < 1 || n > MaxSeqLen {
			report(e.Size.Offset, RuleType, "sequence length %d outside 1..%d", n, MaxSeqLen)
			return nil
		}
		return &Type{Kind: KindSeq, Elem: el, MaxLen: int(n)}
	}
	report(e.Offset, RuleType, "unsupported type")
	return nil
}
