package ir

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/dshills/faultline/twinrt"
)

// withType returns the minimal IR with an extra named type U.
func withType(expr string) string {
	return strings.Replace(minimal, "  T: int[0..2]", "  T: int[0..2]\n  U: "+yamlQuote(expr), 1)
}

func yamlQuote(s string) string { return `"` + s + `"` }

func members(n int) string {
	m := make([]string, n)
	for i := range m {
		m[i] = fmt.Sprintf("m%d", i)
	}
	return "enum{" + strings.Join(m, ", ") + "}"
}

func fields(n int) string {
	f := make([]string, n)
	for i := range f {
		f[i] = fmt.Sprintf("f%d: bool", i)
	}
	return "record{" + strings.Join(f, ", ") + "}"
}

// TestLimits covers every §6.3 (and §6.6/§6.7) limit with a failing case and
// its passing boundary.
func TestLimits(t *testing.T) {
	tests := []struct {
		name string
		ok   string // passing boundary type
		bad  string // failing type
		want string
	}{
		{"int lower bound", "int[-1048576..-1048000]", "int[-1048577..-1048000]", "lower bound -1048577 outside"},
		{"int upper bound", "int[1048000..1048576]", "int[1048000..1048577]", "upper bound 1048577 outside"},
		{"int span", "int[0..1024]", "int[0..1025]", "hi - lo must be ≤ 1024"},
		{"int negative span", "int[-512..512]", "int[-513..512]", "hi - lo must be ≤ 1024"},
		{"int empty range", "int[2..2]", "int[3..2]", "empty int range"},
		{"enum members", members(64), members(65), "at most 64"},
		{"enum member pattern", "enum{a_1}", "enum{A}", "must match [a-z][a-z0-9_]*"},
		{"enum duplicate", "enum{a, b}", "enum{a, a}", "duplicate enum member"},
		{"record fields", fields(16), fields(17), "at most 16"},
		{"record duplicate field", "record{a: bool, b: bool}", "record{a: bool, a: bool}", "duplicate record field"},
		{"seq max length", "seq<bool, 32>", "seq<bool, 33>", "outside 1..32"},
		{"seq zero length", "seq<bool, 1>", "seq<bool, 0>", "outside 1..32"},
		{"set element kind", "set<ref<node>>", "set<record{a: bool}>", "set element type must be"},
		{"set of set", "set<T>", "set<set<bool>>", "set element type must be"},
		{"map key kind", "map<enum{a}, seq<bool, 2>>", "map<seq<bool, 2>, bool>", "map key type must be"},
		{"map key opt", "map<bool, opt<bool>>", "map<opt<bool>, bool>", "map key type must be"},
		{"unknown named type", "T", "Nope", `unknown type "Nope"`},
		{"unknown actor", "ref<node>", "ref<nobody>", `unknown actor "nobody"`},
		{"unknown constant", "int[0..N]", "int[0..M]", `unknown constant "M"`},
		{"constant arithmetic", "int[0..N*2-1+(N-N)]", "int[0..N*N*N*1048576]", "outside"},
		{"constant overflow", "int[0..N]", "int[0..9223372036854775807+1]", "overflow"},
		{"leading-zero literal", "int[0..10]", "int[0..010]", "plain decimal"},
		{"hex literal", "int[0..16]", "int[0..0x10]", "plain decimal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mustParse(t, withType(tt.ok))
			wantErr(t, withType(tt.bad), FormatYAML, tt.want)
		})
	}
}

func TestBoolConstantInBound(t *testing.T) {
	src := strings.Replace(withType("int[0..F]"), "  N: 2", "  N: 2\n  F: true", 1)
	wantErr(t, src, FormatYAML, `constant "F" is not an integer`)
}

func TestRecursiveTypes(t *testing.T) {
	src := strings.Replace(minimal, "  T: int[0..2]", "  T: int[0..2]\n  A: opt<B>\n  B: \"record{a: A}\"", 1)
	wantErr(t, src, FormatYAML, "recursive type")
	src = strings.Replace(minimal, "  T: int[0..2]", "  T: int[0..2]\n  A: opt<A>", 1)
	wantErr(t, src, FormatYAML, `recursive type "A"`)
}

func TestCountAndCapacityLimits(t *testing.T) {
	for _, c := range []string{"1", "8"} {
		mustParse(t, strings.Replace(minimal, "count: N", "count: "+c, 1))
	}
	for _, c := range []string{"0", "9", "-1"} {
		wantErr(t, strings.Replace(minimal, "count: N", "count: "+c, 1), FormatYAML, "outside 1..8")
	}
	wantErr(t, strings.Replace(minimal, "  N: 2", "  N: 9", 1), FormatYAML, "count 9 outside 1..8")
	wantErr(t, strings.Replace(minimal, "  N: 2", "  N: false", 1), FormatYAML, `constant "N" is not an integer`)

	ch := func(capacity string) string {
		return strings.Replace(minimal, "actions:", "channels:\n  - {name: c, from: node, to: node, message: T, capacity: "+capacity+", ordering: fifo}\nactions:", 1)
	}
	mustParse(t, ch("1"))
	mustParse(t, ch("16"))
	wantErr(t, ch("0"), FormatYAML, "capacity 0 outside 1..16")
	wantErr(t, ch("17"), FormatYAML, "capacity 17 outside 1..16")
}

func TestNameLimit(t *testing.T) {
	mustParse(t, strings.Replace(minimal, "name: mini", "name: "+strings.Repeat("a", 40), 1))
	wantErr(t, strings.Replace(minimal, "name: mini", "name: "+strings.Repeat("a", 41), 1), FormatYAML, "longer than 40")
}

func TestTypeExprParsePrint(t *testing.T) {
	tests := map[string]string{
		"bool":                        "bool",
		"int[ 0 .. MaxOrders - 1 ]":   "int[0..MaxOrders-1]",
		"int[-5..-(2*3)+N]":           "int[-5..-(2*3)+N]",
		"enum{a,b,}":                  "enum{a, b}",
		"ref< server >":               "ref<server>",
		"record{a:bool,b:Status,}":    "record{a: bool, b: Status}",
		"map<K,seq<opt<V>,3>>":        "map<K, seq<opt<V>, 3>>",
		"set<set<bool>>":              "set<set<bool>>",
		"Order":                       "Order",
		"seq<int[0..1], N*2>":         "seq<int[0..1], N*2>",
		"\tmap<\n bool ,\n bool\n>  ": "map<bool, bool>",
	}
	for in, want := range tests {
		e, err := ParseTypeExpr(in)
		if err != nil {
			t.Errorf("ParseTypeExpr(%q): %v", in, err)
			continue
		}
		if got := e.String(); got != want {
			t.Errorf("ParseTypeExpr(%q).String() = %q, want %q", in, got, want)
		}
		// Printing is a fixed point.
		e2, err := ParseTypeExpr(e.String())
		if err != nil || e2.String() != want {
			t.Errorf("reparse of %q: %v %v", want, e2, err)
		}
	}
	for _, bad := range []string{"", "int", "int[0..]", "enum{}", "record{}", "record{a bool}", "map<bool>", "seq<bool>", "ref<>", "set<bool", "opt<bool>>", "bool$", "int[0..1.5]", "int[0...2]"} {
		if _, err := ParseTypeExpr(bad); err == nil {
			t.Errorf("ParseTypeExpr(%q) succeeded", bad)
		}
	}
	c, err := ParseConstExpr("N - (1 + 2) * -3")
	if err != nil || c.String() != "N-(1+2)*-3" {
		t.Errorf("ParseConstExpr = %v, %v", c, err)
	}
}

func TestZeroLiteralAndRuntimeType(t *testing.T) {
	tw := mustLoad(t, examplePath)
	tests := []struct {
		typ  *Type
		zero string
	}{
		{tw.TypeDecl("OrderID").Type, "0"},
		{tw.TypeDecl("Status").Type, "pending"},
		{tw.TypeDecl("Order").Type, "Order{status: pending, amount: 0}"},
		{tw.Global("db_orders").Type, "{}"},
		{tw.Actor("client").StateVar("pending_reply").Type, "none"},
		{tw.Channel("requests").Message, "Request{op: pay, id: 0, reply_to: none}"},
		{&Type{Kind: KindInt, Lo: -3, Hi: 3}, "0"},
		{&Type{Kind: KindInt, Lo: -3, Hi: -1}, "-3"},
		{&Type{Kind: KindBool}, "false"},
		{&Type{Kind: KindRecord, Fields: []Field{{Name: "a", Type: &Type{Kind: KindBool}}}}, "{a: false}"},
	}
	for _, tt := range tests {
		if got := tt.typ.ZeroLiteral(); got != tt.zero {
			t.Errorf("ZeroLiteral(%v) = %q, want %q", tt.typ, got, tt.zero)
		}
	}

	rt := tw.Global("db_orders").Type.RuntimeType()
	if rt.Kind != twinrt.KindMap || rt.Key.Name != "OrderID" || rt.Key.Hi != 2 || rt.Elem.Kind != twinrt.KindRecord || rt.Elem.Name != "Order" {
		t.Fatalf("runtime type = %+v", rt)
	}
	ref := tw.Channel("requests").Message.RuntimeType()
	if f := ref.Fields[ref.FieldIndex("reply_to")].Type; f.Kind != twinrt.KindRef || f.Actor != "client" || f.Count() != 2 {
		t.Errorf("reply_to runtime = %+v", f)
	}
	if got := twinrt.Zero(tw.TypeDecl("Order").Type.RuntimeType()).String(); got == "" {
		t.Error("runtime zero value is empty")
	}
}

func TestConstExprMinInt(t *testing.T) {
	c, err := ParseConstExpr("-9223372036854775808")
	if err != nil || c.Op != ConstLit || c.Value != math.MinInt64 || c.String() != "-9223372036854775808" {
		t.Fatalf("ParseConstExpr = %+v, %v", c, err)
	}
	if c2, err := ParseConstExpr(c.String()); err != nil || c2.Value != math.MinInt64 {
		t.Errorf("reparse = %+v, %v", c2, err)
	}
	if _, err := ParseConstExpr("9223372036854775808"); err == nil {
		t.Error("positive 2^63 accepted")
	}
	// The minimum literal participates in in-range arithmetic.
	mustParse(t, withType("int[-9223372036854775808+9223372036854775807+1..2]"))
	wantErr(t, withType("int[0..-(-9223372036854775808)]"), FormatYAML, "overflow")
	wantErr(t, withType("int[0..-9223372036854775808-1]"), FormatYAML, "overflow")
}

func TestParseDepthBounded(t *testing.T) {
	ok := strings.Repeat("opt<", MaxNesting-1) + "bool" + strings.Repeat(">", MaxNesting-1)
	if _, err := ParseTypeExpr(ok); err != nil {
		t.Errorf("depth %d rejected: %v", MaxNesting-1, err)
	}
	for name, s := range map[string]string{
		"types":  strings.Repeat("opt<", 100000) + "bool" + strings.Repeat(">", 100000),
		"parens": "int[0.." + strings.Repeat("(", 100000) + "1" + strings.Repeat(")", 100000) + "]",
		"minus":  "int[0.." + strings.Repeat("-", 100000) + "1]",
		"chain":  "int[0.." + strings.Repeat("1+", 100000) + "1]",
	} {
		_, err := ParseTypeExpr(s)
		if err == nil || (!strings.Contains(err.Error(), "nested deeper") && !strings.Contains(err.Error(), "operators")) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	mustParse(t, withType("int[0.."+strings.Repeat("1+", 200)+"1]"))
}
