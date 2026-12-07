package codegen

import (
	"testing"

	"github.com/dshills/faultline/internal/ir"
)

// TestTypeKeyUnambiguous: structural keys quote every name, so types that
// rendered identically under naive concatenation stay distinct.
func TestTypeKeyUnambiguous(t *testing.T) {
	b := &ir.Type{Kind: ir.KindBool}
	pairs := [][2]*ir.Type{
		{{Kind: ir.KindEnum, Members: []string{"a,b"}}, {Kind: ir.KindEnum, Members: []string{"a", "b"}}},
		{{Kind: ir.KindRecord, Fields: []ir.Field{{Name: "a:bool,b", Type: b}}}, {Kind: ir.KindRecord, Fields: []ir.Field{{Name: "a", Type: b}, {Name: "b", Type: b}}}},
		{{Kind: ir.KindBool, Name: "x=bool"}, {Kind: ir.KindBool, Name: "x"}},
		{{Kind: ir.KindRef, Actor: "a,1>", Count: 1}, {Kind: ir.KindRef, Actor: "a", Count: 1}},
	}
	for i, p := range pairs {
		if key(p[0]) == key(p[1]) {
			t.Errorf("pair %d: both types have key %s", i, key(p[0]))
		}
	}
	// Equal structures still share a key.
	x := &ir.Type{Kind: ir.KindSeq, Elem: &ir.Type{Kind: ir.KindInt, Lo: 0, Hi: 3}, MaxLen: 2}
	y := &ir.Type{Kind: ir.KindSeq, Elem: &ir.Type{Kind: ir.KindInt, Lo: 0, Hi: 3}, MaxLen: 2}
	if key(x) != key(y) {
		t.Errorf("equal types: %s vs %s", key(x), key(y))
	}
}
