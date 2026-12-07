package validate

import (
	"os"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

var specData = []byte(strings.Repeat("spec line\n", 20))

func baseYAML(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/base.twin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), "SPECHASH", ir.HashBytes(specData))
}

func specDoc() *Document { return &Document{Name: "specs/SPEC.md", Data: specData} }

// run loads src and validates it; load failures become diagnostics.
func run(t *testing.T, src string, in Inputs) []Diagnostic {
	t.Helper()
	tw, err := ir.Parse([]byte(src), ir.FormatYAML)
	if err != nil {
		ds, ok := LoadDiagnostics(err)
		if !ok {
			t.Fatalf("load: %v", err)
		}
		return ds
	}
	return Validate(tw, in).Diagnostics
}

func replace(t *testing.T, src, old, repl string) string {
	t.Helper()
	if old == "" {
		return src
	}
	if strings.Count(src, old) != 1 {
		t.Fatalf("fragment %q occurs %d times in base", old, strings.Count(src, old))
	}
	return strings.Replace(src, old, repl, 1)
}

func ids(ds []Diagnostic) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.String()
	}
	return out
}

func has(ds []Diagnostic, id string) bool {
	for _, d := range ds {
		if d.ID == id {
			return true
		}
	}
	return false
}

func TestBaseIsClean(t *testing.T) {
	ds := run(t, baseYAML(t), Inputs{Spec: specDoc()})
	if len(ds) != 0 {
		t.Fatalf("base twin has diagnostics:\n%s", strings.Join(ids(ds), "\n"))
	}
}

type edit struct{ old, new string }

// TestDiagnosticIDs has, for every diagnostic ID except V-WARN-6, a
// positive case (a near variant that must not report the ID) and a
// negative case (which must).
func TestDiagnosticIDs(t *testing.T) {
	plan := &Document{Name: "specs/PLAN.md", Data: []byte("a\nb\n")}
	tests := []struct {
		id        string
		name      string
		good, bad []edit
		goodIn    *Inputs
		badIn     *Inputs
	}{
		{id: expr.SafeParse, name: "syntax",
			good: []edit{{"guard: store[s] == idle", "guard: (store[s] == idle)"}},
			bad:  []edit{{"guard: store[s] == idle", "guard: (store[s] == idle"}}},
		{id: expr.SafeNode, name: "pointer",
			good: []edit{{"guard: has(log, cur)", "guard: has(log, cur) && cur == 1"}},
			bad:  []edit{{"guard: has(log, cur)", "guard: has(log, cur) && *cur == 1"}}},
		{id: expr.SafeCall, name: "non-builtin call",
			good: []edit{{"guard: has(log, cur)", "guard: len(log) == 1"}},
			bad:  []edit{{"guard: has(log, cur)", "guard: max(cur, 1) == 1"}}},
		{id: expr.SafeIdent, name: "predeclared identifier",
			good: []edit{{"guard: has(log, cur)", "guard: has(log, cur) == true"}},
			bad:  []edit{{"guard: has(log, cur)", "guard: has(log, cur) == nil"}}},
		{id: expr.TypeNames, name: "duplicate action",
			good: []edit{{"name: Reset", "name: Reset2"}},
			bad:  []edit{{"name: Reset", "name: Work"}}},
		{id: expr.TypeNames, name: "invariant pattern",
			good: []edit{{"name: Consistent", "name: Consistent2"}},
			bad:  []edit{{"name: Consistent", "name: consistent_2"}}},
		{id: expr.TypeNames, name: "param shadows global",
			good: []edit{{"params: [{ name: s, type: Slot }]", "params: [{ name: s, type: Slot }]"}},
			bad: []edit{
				{"params: [{ name: s, type: Slot }]", "params: [{ name: log, type: Slot }]"},
			}},
		{id: expr.TypeNames, name: "state shadows global",
			good: []edit{{"- name: sent", "- name: sent2"}, {`guard: "!sent"`, `guard: "!sent2"`}, {"sent = true", "sent2 = true"}},
			bad:  []edit{{"- name: sent", "- name: store"}}},
		{id: expr.TypeNames, name: "global collides with enum member",
			good: []edit{{"- name: log\n", "- name: log\n"}},
			bad:  []edit{{"Status: enum{idle, busy}", "Status: enum{idle, busy, log}"}}},
		{id: expr.TypeNames, name: "let shadows",
			good: []edit{{"cur = m", "|\n      let v = m\n      cur = v"}},
			bad:  []edit{{"cur = m", "|\n      let cur = m\n      cur = m"}}},
		{id: expr.TypeResolve, name: "unknown type",
			good: []edit{{"message: Slot", "message: Status"}, {"send(req, n, 1)", "send(req, n, busy)"}, {"effect: cur = m", "effect: cur = 1"}},
			bad:  []edit{{"message: Slot", "message: Slots"}}},
		{id: expr.TypeResolve, name: "unknown action actor",
			good: []edit{{"actor: node\n    guard: has", "actor: node\n    guard: has"}},
			bad:  []edit{{"actor: node\n    guard: has", "actor: nodes\n    guard: has"}}},
		{id: expr.TypeResolve, name: "receive on channel to another actor",
			good: []edit{{"to: node", "to: node"}},
			bad:  []edit{{"to: node", "to: client"}}},
		{id: expr.TypeCheck, name: "guard not bool",
			good: []edit{{"guard: has(log, cur)", "guard: cur == 1"}},
			bad:  []edit{{"guard: has(log, cur)", "guard: cur + 1"}}},
		{id: expr.TypeCheck, name: "assignment type",
			good: []edit{{"store[s] = busy", "store[s] = idle"}},
			bad:  []edit{{"store[s] = busy", "store[s] = 1"}}},
		{id: expr.TypeCheck, name: "init out of range",
			good: []edit{{"type: Slot\n        durability: volatile", "type: Slot\n        durability: volatile\n        init: 1"}},
			bad:  []edit{{"type: Slot\n        durability: volatile", "type: Slot\n        durability: volatile\n        init: 2"}}},
		{id: expr.TypeWrite, name: "write another instance",
			good: []edit{{"effect: cur = m", "effect: cur = cur@self"}},
			bad:  []edit{{"effect: cur = m", "effect: cur@self = m"}}},
		{id: expr.TypeWrite, name: "write param",
			good: []edit{{"add(log, s)", "add(log, s)"}},
			bad:  []edit{{"add(log, s)", "s = 1"}}},
		{id: expr.TypePlacement, name: "send in guard",
			good: []edit{{"guard: has(log, cur)", "guard: has(log, cur)"}},
			bad:  []edit{{"guard: has(log, cur)", "guard: send(req, self, 1)"}}},
		{id: expr.TypePlacement, name: "return in loop",
			good: []edit{{"atomic: false", "atomic: false\n    returns: Slot"}, {"add(log, s)", "add(log, s)\n      for x in log { add(log, x) }\n      return s"}},
			bad:  []edit{{"atomic: false", "atomic: false\n    returns: Slot"}, {"add(log, s)", "add(log, s)\n      for x in log { return x }\n      return s"}}},
		{id: expr.TypeReturn, name: "missing return",
			good: []edit{{"atomic: false", "atomic: false\n    returns: Slot"}, {"add(log, s)", "add(log, s)\n      return s"}},
			bad:  []edit{{"atomic: false", "atomic: false\n    returns: Slot"}}},
		{id: expr.TypeReturn, name: "return without returns",
			good: []edit{{"add(log, s)", "add(log, s)"}},
			bad:  []edit{{"add(log, s)", "add(log, s)\n      return s"}}},
		{id: expr.TypeFaults, name: "unknown crash actor",
			good: []edit{{"observe:", "faults:\n  crash_restart: { actors: [node, client] }\nobserve:"}},
			bad:  []edit{{"observe:", "faults:\n  crash_restart: { actors: [node, server] }\nobserve:"}}},
		{id: expr.TypeFaults, name: "unknown message channel",
			good: []edit{{"observe:", "faults:\n  messages: { channels: [req] }\nobserve:"}},
			bad:  []edit{{"observe:", "faults:\n  messages: { channels: [reqs] }\nobserve:"}}},
		{id: expr.TypeObserve, name: "unknown observed variable",
			good: []edit{{"  - node.cur", "  - client.sent"}},
			bad:  []edit{{"  - node.cur", "  - node.sent"}}},
		{id: expr.TypeBindings, name: "binding bound",
			good: []edit{{"Slot: int[0..1]", "Slot: int[0..1]\n  Big: int[0..1023]"}, {"params: [{ name: s, type: Slot }]", "params: [{ name: s, type: Slot }, { name: a, type: Big }]"}},
			bad:  []edit{{"Slot: int[0..1]", "Slot: int[0..1]\n  Big: int[0..1023]"}, {"params: [{ name: s, type: Slot }]", "params: [{ name: s, type: Slot }, { name: a, type: Big }, { name: b, type: Big }]"}}},
		{id: expr.RefMissing, name: "action without refs",
			good: []edit{{`refs: ["SPEC.md:3"]`, `refs: ["SPEC.md:7"]`}},
			bad:  []edit{{`refs: ["SPEC.md:3"]`, `refs: []`}}},
		{id: expr.RefMissing, name: "invariant without refs",
			good: []edit{{`refs: ["SPEC.md:6"]`, `refs: ["SPEC.md:6-8"]`}},
			bad:  []edit{{`    refs: ["SPEC.md:6"]`, ``}}},
		{id: expr.RefRange, name: "beyond end",
			good: []edit{{`refs: ["SPEC.md:6"]`, `refs: ["SPEC.md:20"]`}},
			bad:  []edit{{`refs: ["SPEC.md:6"]`, `refs: ["SPEC.md:21"]`}}},
		{id: expr.RefRange, name: "unknown file",
			good: []edit{{`refs: ["SPEC.md:6"]`, `refs: ["specs/SPEC.md:6"]`}},
			bad:  []edit{{`refs: ["SPEC.md:6"]`, `refs: ["DESIGN.md:6"]`}}},
		{id: expr.RefRange, name: "plan ref without plan",
			good:   []edit{{`refs: ["SPEC.md:6"]`, `refs: ["PLAN.md:2"]`}},
			bad:    []edit{{`refs: ["SPEC.md:6"]`, `refs: ["PLAN.md:2"]`}},
			goodIn: &Inputs{Spec: specDoc(), Plan: plan}},
		{id: expr.RefRange, name: "malformed",
			good: []edit{{`refs: ["SPEC.md:6"]`, `refs: ["SPEC.md:5-6"]`}},
			bad:  []edit{{`refs: ["SPEC.md:6"]`, `refs: ["SPEC.md:6-5"]`}}},
		{id: expr.RefSources, name: "missing sha256",
			good: []edit{{"sources:", "sources:"}},
			bad:  []edit{{`, sha256: "` + ir.HashBytes(specData) + `"`, ""}}},
		{id: expr.WarnPartial, name: "atomic false with one durable write",
			good: []edit{{"add(log, s)", "add(log, s)"}},
			bad:  []edit{{"      add(log, s)\n", ""}, {"store[s] == idle", "store[s] == idle && !has(log, s)"}}},
		{id: expr.WarnUnread, name: "unread variable",
			good: []edit{{"guard: has(log, cur)", "guard: has(log, cur)"}},
			bad:  []edit{{`guard: "!sent"`, `guard: "true"`}}},
		{id: expr.WarnUnwritten, name: "unwritten variable",
			good: []edit{{"sent = true", "sent = true"}},
			bad:  []edit{{"      sent = true\n", ""}}},
		{id: expr.WarnConstInv, name: "invariant reads nothing written",
			good: []edit{{"expr: all(x in Slot", "expr: all(x in Slot"}},
			bad:  []edit{{"expr: all(x in Slot, store[x] == busy || !has(log, x))", "expr: Max == 2"}}},
		{id: expr.WarnStale, name: "spec changed",
			good:  []edit{{"sources:", "sources:"}},
			badIn: &Inputs{Spec: &Document{Name: "specs/SPEC.md", Data: append([]byte("changed\n"), specData...)}}},
		{id: expr.WarnFaultsRefs, name: "disabled fault without refs",
			good: []edit{{"observe:", "faults:\n  partial_write: { enabled: false, refs: [\"SPEC.md:9\"] }\nobserve:"}},
			bad:  []edit{{"observe:", "faults:\n  partial_write: { enabled: false }\nobserve:"}}},
		{id: expr.WarnFaultsRefs, name: "crash limited to some actors",
			good: []edit{{"observe:", "faults:\n  crash_restart: { actors: [node], refs: [\"SPEC.md:9\"] }\nobserve:"}},
			bad:  []edit{{"observe:", "faults:\n  crash_restart: { actors: [node] }\nobserve:"}}},
	}
	for _, tt := range tests {
		t.Run(tt.id+"/"+tt.name, func(t *testing.T) {
			apply := func(edits []edit) string {
				src := baseYAML(t)
				for _, e := range edits {
					src = replace(t, src, e.old, e.new)
				}
				return src
			}
			in := func(p *Inputs) Inputs {
				if p != nil {
					return *p
				}
				return Inputs{Spec: specDoc()}
			}
			if ds := run(t, apply(tt.good), in(tt.goodIn)); has(ds, tt.id) {
				t.Errorf("positive case reports %s:\n%s", tt.id, strings.Join(ids(ds), "\n"))
			} else if expr.HasErrors(ds) && !strings.HasPrefix(tt.id, "V-WARN") {
				t.Errorf("positive case for %s has other errors:\n%s", tt.id, strings.Join(ids(ds), "\n"))
			}
			ds := run(t, apply(tt.bad), in(tt.badIn))
			if !has(ds, tt.id) {
				t.Errorf("negative case does not report %s:\n%s", tt.id, strings.Join(ids(ds), "\n"))
			}
		})
	}
}
