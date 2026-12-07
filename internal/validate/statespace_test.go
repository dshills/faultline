package validate

import (
	"math/big"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

func parse(t *testing.T, src string) *ir.Twin {
	t.Helper()
	tw, err := ir.Parse([]byte(src), ir.FormatYAML)
	if err != nil {
		t.Fatal(err)
	}
	return tw
}

func TestStateSpace(t *testing.T) {
	tw := parse(t, baseYAML(t))
	// globals: map<Slot, Status> (absent or one of 2 values per key) 3^2 = 9,
	// set<Slot> 4.
	// node: (cur 2 × up 2)^2 = 16; client: (sent 2 × up 2)^1 = 4.
	// req: senders 1 × |Slot| 2 + 1 = 3, ^capacity 2 = 9, ^2 nodes = 81.
	// counters: crash 3+1, global 1+1, messages 4+1.
	want := int64(9 * 4 * 16 * 4 * 81 * 4 * 2 * 5)
	if got := StateSpace(tw); got.Cmp(big.NewInt(want)) != 0 {
		t.Fatalf("StateSpace = %s, want %d", got, want)
	}
}

func TestFormatBound(t *testing.T) {
	if s := FormatBound(big.NewInt(12345)); s != "12345" {
		t.Error(s)
	}
	if s := FormatBound(new(big.Int).Lsh(big.NewInt(1), 200)); s != "~2^200" {
		t.Error(s)
	}
	if s := FormatBound(nil); s != "unknown" {
		t.Error(s)
	}
}

func TestBindingBound(t *testing.T) {
	tw := parse(t, baseYAML(t))
	res := Validate(tw, Inputs{Spec: specDoc()})
	effect := func(i int) *expr.Block { return res.Checked.Actions[i].Effect.Block }
	tests := []struct {
		action int
		want   int64
	}{
		{0, 2 * 2}, // Work: 2 nodes × |Slot|
		{1, 2},     // Reset: 2 nodes
		{2, 1 * 2}, // Ask: 1 client × choose over 2 nodes
		{3, 2 * 2}, // Serve: 2 nodes × capacity 2 × 1 sender
	}
	for _, tt := range tests {
		b, ok := BindingBound(tw, &tw.Actions[tt.action], effect(tt.action))
		if !ok || b.Int64() != tt.want {
			t.Errorf("action %d: bound %v ok %v, want %d", tt.action, b, ok, tt.want)
		}
	}
	// Exactly 2^20 is allowed; one more doubling is not.
	src := strings.Replace(baseYAML(t), "Slot: int[0..1]", "Slot: int[0..1]\n  Big: int[0..1023]\n  Half: int[0..255]", 1)
	ok := strings.Replace(src, "params: [{ name: s, type: Slot }]", "params: [{ name: s, type: Slot }, { name: a, type: Big }, { name: b, type: Half }]", 1)
	if ds := run(t, ok, Inputs{Spec: specDoc()}); has(ds, expr.TypeBindings) {
		t.Errorf("2^20 rejected:\n%s", strings.Join(ids(ds), "\n"))
	}
	bad := strings.Replace(ok, "{ name: b, type: Half }", "{ name: b, type: Half }, { name: c, type: Slot }", 1)
	if ds := run(t, bad, Inputs{Spec: specDoc()}); !has(ds, expr.TypeBindings) {
		t.Errorf("2^21 accepted")
	}
	// choose domains multiply: 2 nodes × 2 × 1024 × 256 × 2 (choose) > 2^20.
	chooseBad := strings.Replace(ok, "add(log, s)", "choose x in Slot { add(log, x) }", 1)
	if ds := run(t, chooseBad, Inputs{Spec: specDoc()}); !has(ds, expr.TypeBindings) {
		t.Errorf("choose not counted")
	}
	if _, ok := BindingBound(tw, &ir.Action{Actor: "nobody"}, nil); ok {
		t.Error("unknown actor should not be ok")
	}
}

func TestLoadDiagnostics(t *testing.T) {
	_, err := ir.Parse([]byte("version: 1\nname: x\nbogus: 1\ntypes:\n  T: int[5..1]\n"), ir.FormatYAML)
	ds, ok := LoadDiagnostics(err)
	if !ok || len(ds) < 2 {
		t.Fatalf("%v %v", ds, ok)
	}
	if !has(ds, ir.RuleSyntax) || !has(ds, expr.TypeResolve) {
		t.Fatalf("ids: %v", ids(ds))
	}
	for _, d := range ds {
		if d.Severity != expr.Error || !d.File.IsValid() {
			t.Errorf("diagnostic %v", d)
		}
	}
	if _, ok := LoadDiagnostics(nil); ok {
		t.Error("nil error")
	}
}

// TestGeneratedSizeHook covers the V-WARN-6 hook used by codegen; its
// acceptance tests on real generated code are in Phase 5.
func TestGeneratedSizeHook(t *testing.T) {
	if d := GeneratedSize(MaxGeneratedLines); d != nil {
		t.Errorf("at limit: %v", d)
	}
	if d := GeneratedSize(MaxGeneratedLines + 1); d == nil || d.ID != expr.WarnGenSize || d.Severity != expr.Warning {
		t.Errorf("above limit: %v", d)
	}
}

// TestSpecExample validates the §6.2–6.10 example IR: no errors.
func TestSpecExample(t *testing.T) {
	tw, err := ir.Load("testdata/orderservice.twin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	lines := []byte(strings.Repeat("x\n", 200))
	res := Validate(tw, Inputs{Spec: &Document{Name: "specs/SPEC.md", Data: lines}, Plan: &Document{Name: "specs/PLAN.md", Data: lines}})
	if res.HasErrors() {
		t.Fatalf("errors:\n%s", strings.Join(ids(res.Diagnostics), "\n"))
	}
	if res.StateSpace.Sign() <= 0 || res.Checked == nil {
		t.Fatal("no state space or checked program")
	}
}

func TestDiagnosticsSorted(t *testing.T) {
	src := strings.Replace(baseYAML(t), "guard: has(log, cur)", "guard: nope1", 1)
	src = strings.Replace(src, "guard: store[s] == idle", "guard: nope0", 1)
	ds := run(t, src, Inputs{Spec: specDoc()})
	if len(ds) < 2 || ds[0].Path != "actions[0].guard" || ds[1].Path != "actions[1].guard" {
		t.Fatalf("order: %v", ids(ds))
	}
}
