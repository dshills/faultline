package expr

import (
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/ir"
)

func checkBlock(t *testing.T, action int, text string) *Block {
	t.Helper()
	res, ds := CheckSnippet(example(t), action, text, ModeBlock)
	if len(ds) > 0 {
		t.Fatalf("%q:\n%s", text, diagIDs(ds))
	}
	return res.(*Block)
}

func TestMaxDurableWrites(t *testing.T) {
	tests := []struct {
		text string
		want int64
	}{
		{"cache[m.id] = paid", 0}, // volatile
		{"wal = append(wal, m.id)", 1},
		{"add(payments, m.id)\nremove(payments, m.id)\ndelete(db_orders, m.id)", 3},
		{"if m.id == 0 { add(payments, 1) } else { add(payments, 2)\nadd(payments, 0) }", 2},
		{"if m.id == 0 { add(payments, 1) } else if m.id == 1 { wal = wal } else { cache[0] = paid }", 1},
		{"for i in OrderID { add(payments, i) }", 3},
		{"for i in instances(server) { for j in OrderID { add(payments, j) } }", 6},
		{"choose i in OrderID { add(payments, i)\nadd(payments, i) }", 2},
		{"let o = db_orders[m.id]\no.amount = 1\ndb_orders[m.id] = o", 1},
	}
	for _, tt := range tests {
		if got := MaxDurableWrites(checkBlock(t, actHandleRequest, tt.text)); got != tt.want {
			t.Errorf("%q: %d, want %d", tt.text, got, tt.want)
		}
	}
	if MaxDurableWrites(nil) != 0 {
		t.Error("nil block")
	}
}

func TestChooseBound(t *testing.T) {
	tests := []struct {
		text string
		want int64
	}{
		{"wal = wal", 1},
		{"choose i in OrderID { add(payments, i) }", 3},
		{"choose i in OrderID { choose s in instances(server) { add(payments, i) } }", 6},
		{"choose i in OrderID { add(payments, i) }\nchoose s in instances(server) { wal = wal }", 6},
		{"if m.id == 0 { choose i in OrderID { wal = wal } } else { choose s in instances(server) { wal = wal } }", 3},
		{"for k in instances(server) { choose i in OrderID { wal = wal } }", 9},
		{"choose p in payments { wal = wal }", 3},
		{"{\n choose b in instances(client) { wal = wal }\n}", 2},
	}
	for _, tt := range tests {
		if got := ChooseBound(checkBlock(t, actHandleRequest, tt.text)).Int64(); got != tt.want {
			t.Errorf("%q: %d, want %d", tt.text, got, tt.want)
		}
	}
	if ChooseBound(nil).Int64() != 1 {
		t.Error("nil block")
	}
	if satMul(countCap, 2) != countCap || satAdd(countCap, 1) != countCap || satMul(0, 5) != 0 {
		t.Error("saturation")
	}
}

// TestInits checks init literals (§6.5: literals only, statically range
// checked).
func TestInits(t *testing.T) {
	tests := []struct {
		typ, init string
		want      string
	}{
		{"Small", "-2", ""},
		{"Small", "2", ""},
		{"Small", "3", TypeCheck},
		{"Small", "-3", TypeCheck},
		{"Small", "Two", ""},
		{"Small", "Three", TypeCheck},
		{"Small", "(1)", ""},
		{"bool", "Yes", ""},
		{"bool", "true", ""},
		{"bool", "1", TypeCheck},
		{"Status", "paid", ""},
		{"Status", "shipped", SafeIdent},
		{"opt<Small>", "none", ""},
		{"opt<Small>", "1", ""},
		{"ref<node>", "none", ""},
		{"set<Small>", "'{}'", ""},
		{"R", "'R{s: paid, n: -1}'", ""},
		{"R", "'R{s: paid, n: 5}'", TypeCheck},
		{"Small", "1 + 1", TypeCheck},
		{"Small", "len(1)", TypeCheck},
		{"Small", "-Two", TypeCheck},
		{"Small", "v", TypeCheck},
	}
	for _, tt := range tests {
		src := strings.NewReplacer("INIT_TYPE", tt.typ, "INIT", tt.init).Replace(`version: 1
name: inits
types:
  Status: enum{pending, paid}
  Small: int[-2..2]
  R: "record{s: Status, n: Small, b: bool}"
constants:
  Two: 2
  Three: 3
  Yes: true
actors:
  - name: node
    count: 1
    state:
      - { name: v, type: "INIT_TYPE", durability: durable, init: INIT }
`)
		tw, err := ir.Parse([]byte(src), ir.FormatYAML)
		if err != nil {
			if tt.want == "" {
				t.Errorf("%s = %s: load: %v", tt.typ, tt.init, err)
			}
			continue
		}
		c, ds := Check(tw)
		switch {
		case tt.want == "" && len(ds) > 0:
			t.Errorf("%s = %s:\n%s", tt.typ, tt.init, diagIDs(ds))
		case tt.want != "" && !hasID(ds, tt.want):
			t.Errorf("%s = %s: want %s, got\n%s", tt.typ, tt.init, tt.want, diagIDs(ds))
		case tt.want == "" && c.StateInits[0][0] == nil:
			t.Errorf("%s = %s: no typed init", tt.typ, tt.init)
		}
	}
}

func TestSortDiagnostics(t *testing.T) {
	ds := []Diagnostic{
		{ID: "B", Path: "actions[10].guard"},
		{ID: "A", Path: "actions[2].effect", Line: 2},
		{ID: "A", Path: "actions[2].effect", Line: 1, Col: 5},
		{ID: "A", Path: "actions[2].effect", Line: 1, Col: 2},
		{ID: "C", Path: "globals[0]"},
		{ID: "D", Path: "actions"},
	}
	SortDiagnostics(ds)
	var got []string
	for _, d := range ds {
		got = append(got, d.String())
	}
	want := []string{
		" D actions: ",
		" A actions[2].effect:1:2: ",
		" A actions[2].effect:1:5: ",
		" A actions[2].effect:2:0: ",
		" B actions[10].guard: ",
		" C globals[0]: ",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("order:\n%s", strings.Join(got, "\n"))
	}
	if HasErrors(ds) || !HasErrors([]Diagnostic{{Severity: Error}}) {
		t.Error("HasErrors")
	}
}

func TestIdentical(t *testing.T) {
	tw := example(t)
	db := tw.Global("db_orders").Type
	if !Identical(db, db) || Identical(db, tw.Global("payments").Type) || Identical(nil, db) {
		t.Error("Identical")
	}
	a := &ir.Type{Kind: ir.KindInt, Lo: 0, Hi: 2}
	b := &ir.Type{Kind: ir.KindInt, Lo: 0, Hi: 3}
	if Identical(a, b) || !Identical(a, &ir.Type{Kind: ir.KindInt, Lo: 0, Hi: 2}) {
		t.Error("int bounds")
	}
	if typeString(Int64) == "" || typeString(nil) == "" {
		t.Error("typeString")
	}
}

func TestStrings(t *testing.T) {
	if VarGlobal.String() != "global" || VarKind(0).String() != "unknown" || Add.String() != "+" || BHas.String() != "has" {
		t.Error("enum strings")
	}
	if (VarRef{Actor: "a", Name: "x"}).String() != "a.x" || (VarRef{Name: "g"}).String() != "g" {
		t.Error("VarRef")
	}
	d := Diagnostic{ID: TypeCheck, Severity: Error, Path: "p", Line: 1, Col: 2, File: ir.Pos{Line: 3, Col: 4}, Msg: "m"}
	if d.String() != "error V-TYPE-3 p:1:2 (line 3 col 4): m" {
		t.Error(d.String())
	}
}
