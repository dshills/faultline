package ir

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/exitcode"
)

var update = flag.Bool("update", false, "rewrite golden and generated JSON testdata files")

const examplePath = "testdata/orderservice.twin.yaml"

const minimal = `version: 1
name: mini
types:
  T: int[0..2]
constants:
  N: 2
actors:
  - name: node
    count: N
    state:
      - name: x
        type: T
        durability: durable
actions:
  - name: Step
    actor: node
    guard: x < 2
    effect: x = x + 1
    refs: ["SPEC.md:1"]
invariants:
  - name: Small
    expr: x >= 0
    refs: ["SPEC.md:2"]
`

func mustParse(t *testing.T, src string) *Twin {
	t.Helper()
	tw, err := Parse([]byte(src), FormatYAML)
	if err != nil {
		t.Fatalf("Parse: %v\n--- source ---\n%s", err, src)
	}
	return tw
}

func mustLoad(t *testing.T, path string) *Twin {
	t.Helper()
	tw, err := Load(path)
	if err != nil {
		t.Fatalf("Load(%s): %v", path, err)
	}
	return tw
}

// parseErr parses src and returns the error list, failing if it parsed.
func parseErr(t *testing.T, src string, format Format) ErrorList {
	t.Helper()
	_, err := Parse([]byte(src), format)
	if err == nil {
		t.Fatalf("Parse succeeded, want error\n--- source ---\n%s", src)
	}
	if code := exitcode.FromError(err); code != exitcode.Model {
		t.Fatalf("exit code = %d, want %d (Model); err = %v", code, exitcode.Model, err)
	}
	var list ErrorList
	if !errors.As(err, &list) || len(list) == 0 {
		t.Fatalf("error %v is not a non-empty ErrorList", err)
	}
	return list
}

func wantErr(t *testing.T, src string, format Format, substr string) {
	t.Helper()
	list := parseErr(t, src, format)
	if !strings.Contains(list.Error(), substr) {
		t.Fatalf("error %q does not mention %q", list.Error(), substr)
	}
}

func TestLoadExample(t *testing.T) {
	tw := mustLoad(t, examplePath)
	if tw.Name != "orderservice" || tw.Version != 1 {
		t.Fatalf("name/version = %q/%d", tw.Name, tw.Version)
	}
	if got := tw.TypeDecl("OrderID").Type; got.Kind != KindInt || got.Lo != 0 || got.Hi != 2 || got.Name != "OrderID" {
		t.Errorf("OrderID = %+v", got)
	}
	srv := tw.Actor("server")
	if srv.Count != 2 || srv.CountConst != "Replicas" {
		t.Errorf("server count = %d (%q)", srv.Count, srv.CountConst)
	}
	msg := tw.Channel("requests").Message
	if msg.Kind != KindRecord || msg.Name != "Request" || len(msg.Fields) != 3 {
		t.Fatalf("message type = %v", msg)
	}
	if rt := msg.Fields[msg.FieldIndex("reply_to")].Type; rt.Kind != KindRef || rt.Actor != "client" || rt.Count != 2 {
		t.Errorf("reply_to = %+v", rt)
	}
	if got := msg.String(); got != "record{op: enum{pay, ship}, id: OrderID, reply_to: ref<client>}" {
		t.Errorf("message String = %q", got)
	}
	db := tw.Global("db_orders")
	if db.Init == nil || db.Init.Text != "{}" || db.Durability != Durable {
		t.Errorf("db_orders = %+v", db)
	}
	if db.Type.Key.Name != "OrderID" || db.Type.Elem.Name != "Order" {
		t.Errorf("db_orders type = %v", db.Type)
	}
	pay := tw.Action("Pay")
	if pay.Atomic || pay.Returns == nil || pay.Returns.Kind != KindEnum || len(pay.Params) != 1 {
		t.Errorf("Pay = %+v", pay)
	}
	if !tw.Action("SendRequest").Atomic {
		t.Error("SendRequest atomic should default to true")
	}
	if hr := tw.Action("HandleRequest"); hr.Receive == nil || hr.Receive.Channel != "requests" || hr.Receive.As != "m" {
		t.Errorf("HandleRequest receive = %+v", hr.Receive)
	}
	if tw.Terminal == nil {
		t.Error("terminal missing")
	}
	f := tw.Faults
	if f.GlobalCrash.Enabled || f.Messages.Reorder || f.CrashRestart.MaxPerRun != 3 || len(f.Messages.Refs) != 1 {
		t.Errorf("faults = %+v", f)
	}
	if a, v := tw.Observe[1].Split(); a != "server" || v != "wal" {
		t.Errorf("observe split = %q %q", a, v)
	}
	if r := srv.Refs[1]; r.File != "PLAN.md" || r.Start != 110 || r.End != 118 {
		t.Errorf("ref = %+v", r)
	}
	if len(tw.Assumptions) != 1 || tw.Assumptions[0].Text != "Clients retry until they receive a reply." {
		t.Errorf("assumptions = %+v", tw.Assumptions)
	}
}

func TestExpressionPositions(t *testing.T) {
	data, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	payLine := 0
	for i, l := range lines {
		if strings.Contains(l, "name: Pay") {
			payLine = i
		}
	}
	// find locates substr at or after the Pay action.
	find := func(substr string) Pos {
		for i := payLine; i < len(lines); i++ {
			l := lines[i]
			if c := strings.Index(l, substr); c >= 0 {
				return Pos{Line: i + 1, Col: c + 1}
			}
		}
		t.Fatalf("%q not in example", substr)
		return Pos{}
	}
	tw := mustLoad(t, examplePath)
	pay := tw.Action("Pay")

	// Block scalar: first character, and a position on the third line.
	if want := find("let o = db_orders[id]"); pay.Effect.Pos != want {
		t.Errorf("effect pos = %+v, want %+v", pay.Effect.Pos, want)
	}
	if got, want := pay.Effect.PosAt(3, 5), find("db_orders[id] = o"); got.Line != want.Line || got.Col != want.Col+4 {
		t.Errorf("PosAt(3,5) = %+v, want line %d col %d", got, want.Line, want.Col+4)
	}
	// Plain scalar.
	if want := find("db_orders[id].status == pending"); pay.Guard.Pos != want {
		t.Errorf("guard pos = %+v, want %+v", pay.Guard.Pos, want)
	}
	if got := pay.Guard.PosAt(1, 11); got != (Pos{Line: pay.Guard.Pos.Line, Col: pay.Guard.Pos.Col + 10}) {
		t.Errorf("guard PosAt = %+v", got)
	}
	// Quoted scalar: position is after the quote.
	want := find(`SPEC.md:44-49`)
	if got := pay.Refs[0].Pos; got != want {
		t.Errorf("ref pos = %+v, want %+v", got, want)
	}
	if !strings.HasSuffix(pay.Effect.Text, "return ok") {
		t.Errorf("effect text not right-trimmed: %q", pay.Effect.Text)
	}
}

func TestTypeErrorPosition(t *testing.T) {
	src := strings.Replace(minimal, "T: int[0..2]", "T: map<int[0..2], NoSuch>", 1)
	e := parseErr(t, src, FormatYAML)[0]
	if !strings.Contains(e.Msg, `unknown type "NoSuch"`) {
		t.Fatalf("error = %v", e)
	}
	// "  T: map<int[0..2], NoSuch>": NoSuch starts at column 21 of line 4.
	if e.Pos != (Pos{Line: 4, Col: 21}) || e.Path != "types.T" || e.Rule != RuleType {
		t.Errorf("error = %+v", e)
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); exitcode.FromError(err) != exitcode.Usage || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: code %d, err %v", exitcode.FromError(err), err)
	}
	p := filepath.Join(t.TempDir(), "twin.yaml")
	if err := os.WriteFile(p, []byte(minimal+"bogus: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(p)
	var list ErrorList
	if !errors.As(err, &list) || exitcode.FromError(err) != exitcode.Model {
		t.Fatalf("err = %v", err)
	}
	if list[0].File != p || !strings.HasPrefix(list[0].Error(), p+":24:1: bogus: unknown key") {
		t.Errorf("error = %q", list[0].Error())
	}
}

func TestStructuralErrors(t *testing.T) {
	tests := []struct {
		name, src, want string
	}{
		{"unknown top key", minimal + "extra: true\n", `extra: unknown key "extra"`},
		{"unknown nested key", strings.Replace(minimal, "    guard: x < 2", "    guards: x < 2", 1), `actions[0].guards: unknown key "guards"`},
		{"unknown state key", strings.Replace(minimal, "durability: durable", "durability: durable\n        persist: true", 1), `actors[0].state[0].persist: unknown key`},
		{"missing version", strings.Replace(minimal, "version: 1\n", "", 1), `missing required key "version"`},
		{"bad version", strings.Replace(minimal, "version: 1", "version: 2", 1), "unsupported IR version 2"},
		{"bad name", strings.Replace(minimal, "name: mini", "name: Mini", 1), `name "Mini" must match`},
		{"long name", strings.Replace(minimal, "name: mini", "name: "+strings.Repeat("a", 41), 1), "longer than 40"},
		{"missing durability", strings.Replace(minimal, "        durability: durable\n", "", 1), `missing required key "durability"`},
		{"bad durability", strings.Replace(minimal, "durability: durable", "durability: forever", 1), "durability must be durable or volatile"},
		{"top not mapping", "- 1\n", "expected a mapping"},
		{"empty document", "", "empty document"},
		{"multiple documents", minimal + "---\nversion: 1\n", "multiple documents"},
		{"non-string key", minimal + "1: x\n", "must be a string"},
		{"malformed ref", strings.Replace(minimal, `"SPEC.md:1"`, `"SPEC.md"`, 1), "malformed reference"},
		{"ref zero line", strings.Replace(minimal, `"SPEC.md:1"`, `"SPEC.md:0"`, 1), "out of range"},
		{"ref backwards", strings.Replace(minimal, `"SPEC.md:1"`, `"SPEC.md:9-3"`, 1), "end line 3 before start line 9"},
		{"bad sha", minimal + "sources:\n  spec: {path: specs/SPEC.md, sha256: ABC}\n", "64 lowercase hex"},
		{"empty sha", minimal + "sources:\n  spec: {path: specs/SPEC.md, sha256: \"\"}\n", "64 lowercase hex"},
		{"description not string", minimal + "description: 5\n", "expected a string, found integer 5"},
		{"assumption not string", minimal + "assumptions: [{text: true}]\n", "expected a string, found boolean true"},
		{"init list", strings.Replace(minimal, "durability: durable", "durability: durable\n        init: [1]", 1), "init must be a literal"},
		{"init null", strings.Replace(minimal, "durability: durable", "durability: durable\n        init: null", 1), "omit init"},
		{"type keyword name", strings.Replace(minimal, "  T: int[0..2]", "  T: int[0..2]\n  set: bool", 1), "reserved type keyword"},
		{"count not constant", strings.Replace(minimal, "count: N", "count: M", 1), `count "M" is not a constant`},
		{"bad ordering", strings.Replace(minimal, "actions:", "channels:\n  - {name: c, from: node, to: node, message: bool, capacity: 1, ordering: lifo}\nactions:", 1), "ordering must be fifo or unordered"},
		{"atomic not bool", strings.Replace(minimal, "effect: x = x + 1", "effect: x = x + 1\n    atomic: yes", 1), `expected true or false, found string "yes"`},
		{"type syntax", strings.Replace(minimal, "T: int[0..2]", "T: int[0..2", 1), `expected "]"`},
		{"int without bounds", strings.Replace(minimal, "T: int[0..2]", "T: int", 1), `expected "["`},
		{"trailing junk", strings.Replace(minimal, "T: int[0..2]", "T: bool bool", 1), "after type"},
		{"invalid JSON", `{"version": 1,}`, "invalid JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			format := FormatYAML
			if strings.HasPrefix(tt.src, "{") {
				format = FormatJSON
			}
			wantErr(t, tt.src, format, tt.want)
		})
	}
}

func TestErrorsAreCollectedAndSorted(t *testing.T) {
	src := strings.Replace(minimal, "durability: durable", "durability: forever", 1) + "extra: 1\nmore: 2\n"
	list := parseErr(t, src, FormatYAML)
	if len(list) != 3 {
		t.Fatalf("got %d errors, want 3: %v", len(list), list)
	}
	for i := 1; i < len(list); i++ {
		if list[i].Pos.Line < list[i-1].Pos.Line {
			t.Errorf("errors not sorted: %v", list)
		}
	}
}

func TestRefs(t *testing.T) {
	good := map[string]Ref{
		"SPEC.md:5":         {File: "SPEC.md", Start: 5, End: 5},
		"PLAN.md:10-12":     {File: "PLAN.md", Start: 10, End: 12},
		"design.md:7-7":     {File: "design.md", Start: 7, End: 7},
		"specs/SPEC.md:12":  {File: "specs/SPEC.md", Start: 12, End: 12},
		"docs/a_b/x.md:1-2": {File: "docs/a_b/x.md", Start: 1, End: 2},
	}
	for s, want := range good {
		got, err := ParseRef(s)
		if err != nil || got != want {
			t.Errorf("ParseRef(%q) = %+v, %v; want %+v", s, got, err, want)
		}
	}
	if got := (Ref{File: "SPEC.md", Start: 7, End: 7}).String(); got != "SPEC.md:7" {
		t.Errorf("String = %q", got)
	}
	if got := good["PLAN.md:10-12"].String(); got != "PLAN.md:10-12" {
		t.Errorf("String = %q", got)
	}
	for _, s := range []string{"", "SPEC.md", ":5", "SPEC.md:", "SPEC.md:0", "SPEC.md:05", "SPEC.md:a", "SPEC.md:3-", "SPEC.md:3-2", "/abs/SPEC.md:3", "../SPEC.md:3", "specs//SPEC.md:3", "./SPEC.md:3", "specs\\SPEC.md:3", "my spec.md:3", "SPEC.md:1-2-3", "SPEC.md:+1"} {
		if _, err := ParseRef(s); err == nil {
			t.Errorf("ParseRef(%q) succeeded", s)
		}
	}
}
