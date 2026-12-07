package expr

import (
	"testing"

	"github.com/dshills/faultline/internal/ir"
)

// TestSpecExamples checks that the §6.2–6.10 example IR (including the
// §6.8 action and §6.9 invariants) type-checks without errors and that the
// typed AST carries resolved identifiers, types, and builtins.
func TestSpecExamples(t *testing.T) {
	tw := example(t)
	c, ds := Check(tw)
	if HasErrors(ds) {
		t.Fatalf("example IR has errors:\n%s", diagIDs(ds))
	}

	// Pay guard: db_orders[id].status == pending
	pay := c.Actions[actPay]
	eq, ok := pay.Guard.(*Binary)
	if !ok || eq.Op != Eq || eq.Type().Kind != ir.KindBool {
		t.Fatalf("Pay guard = %#v", pay.Guard)
	}
	f, ok := eq.X.(*Field)
	if !ok || f.Name != "status" || f.Index != 0 {
		t.Fatalf("guard lhs = %#v", eq.X)
	}
	idx, ok := f.X.(*Index)
	if !ok {
		t.Fatalf("field base = %#v", f.X)
	}
	if v, ok := idx.X.(*Var); !ok || v.Kind != VarGlobal || v.Global != tw.Global("db_orders") {
		t.Fatalf("index base = %#v", idx.X)
	}
	if v, ok := idx.Key.(*Var); !ok || v.Kind != VarParam || v.Param != &tw.Actions[actPay].Params[0] {
		t.Fatalf("index key = %#v", idx.Key)
	}
	if e, ok := eq.Y.(*EnumLit); !ok || e.Name != "pending" || e.Index != 0 {
		t.Fatalf("guard rhs = %#v", eq.Y)
	}

	// Pay effect: let, field assign, global assign, add, return.
	stmts := pay.Effect.Block.Stmts
	if len(stmts) != 5 {
		t.Fatalf("Pay effect has %d statements", len(stmts))
	}
	let, ok := stmts[0].(*Let)
	if !ok || let.Var.Name != "o" || let.Var.Type.Name != "Order" || pay.Effect.Locals != 1 {
		t.Fatalf("let = %#v", stmts[0])
	}
	as, ok := stmts[1].(*Assign)
	if !ok || as.Target.Root.Kind != VarLocal || len(as.Target.Path) != 1 || as.Target.Path[0].Name != "status" || as.Target.Durable {
		t.Fatalf("o.status = paid: %#v", stmts[1])
	}
	as, ok = stmts[2].(*Assign)
	if !ok || as.Target.Root.Kind != VarGlobal || !as.Target.Durable || as.Target.Path[0].Key == nil {
		t.Fatalf("db_orders[id] = o: %#v", stmts[2])
	}
	if m, ok := stmts[3].(*Mutate); !ok || m.Op != OpAdd || !m.Target.Durable {
		t.Fatalf("add = %#v", stmts[3])
	}
	if r, ok := stmts[4].(*Return); !ok || r.Value.(*EnumLit).Name != "ok" {
		t.Fatalf("return = %#v", stmts[4])
	}
	if n := MaxDurableWrites(pay.Effect.Block); n != 2 {
		t.Errorf("Pay durable writes = %d, want 2", n)
	}

	// SendRequest: choose over instances, send with a record literal and
	// an opt store.
	sr := c.Actions[actSendRequest].Effect.Block.Stmts
	ch, ok := sr[0].(*Choose)
	if !ok || ch.Domain.Kind != DomInstances || ch.Domain.Actor != tw.Actor("server") || ch.Domain.MaxSize != 2 {
		t.Fatalf("choose = %#v", sr[0])
	}
	send, ok := ch.Body.Stmts[0].(*Send)
	if !ok || send.Channel != tw.Channel("requests") {
		t.Fatalf("send = %#v", ch.Body.Stmts[0])
	}
	if rl, ok := send.Msg.(*RecordLit); !ok || len(rl.Fields) != 3 {
		t.Fatalf("message = %#v", send.Msg)
	} else if v, ok := rl.Fields[2].(*Var); !ok || v.Kind != VarSelf {
		t.Fatalf("reply_to = %#v", rl.Fields[2])
	}
	if ChooseBound(c.Actions[actSendRequest].Effect.Block).Int64() != 2 {
		t.Errorf("choose bound")
	}
	as, ok = sr[1].(*Assign)
	if !ok {
		t.Fatalf("pending_reply = id: %#v", sr[1])
	}
	if co, ok := as.Value.(*Coerce); !ok || co.Op != CoerceSome || co.Type().Kind != ir.KindOpt {
		t.Fatalf("opt store = %#v", as.Value)
	}

	// HandleRequest: receive binding and own state.
	hr := c.Actions[actHandleRequest]
	if b, ok := hr.Guard.(*Binary); !ok {
		t.Fatalf("HandleRequest guard = %#v", hr.Guard)
	} else if v := b.X.(*Field).X.(*Var); v.Kind != VarMessage {
		t.Fatalf("m kind = %v", v.Kind)
	}
	last := hr.Effect.Block.Stmts[len(hr.Effect.Block.Stmts)-2].(*Assign)
	if last.Target.Root.Kind != VarState || last.Target.Root.Actor != tw.Actor("server") {
		t.Fatalf("wal = append(...): %#v", last.Target.Root)
	}
	if call, ok := last.Value.(*Call); !ok || call.Builtin != BAppend {
		t.Fatalf("append = %#v", last.Value)
	}

	// Invariants and terminal.
	q, ok := c.Invariants[0].(*Quant)
	if !ok || !q.All || q.Domain.Kind != DomType || q.Domain.MaxSize != 3 || q.Var.Name != "id" {
		t.Fatalf("invariant 0 = %#v", c.Invariants[0])
	}
	if b, ok := c.Invariants[1].(*Binary); !ok || b.Op != Le {
		t.Fatalf("invariant 1 = %#v", c.Invariants[1])
	} else if call := b.X.(*Call); call.Builtin != BLen || !IsInt64(call.Type()) {
		t.Fatalf("len = %#v", b.X)
	}
	if c.Terminal == nil {
		t.Fatal("terminal not checked")
	}

	// on_restart of server: for over its own wal.
	or := c.OnRestart[0]
	if or == nil {
		t.Fatal("on_restart not checked")
	}
	if fo, ok := or.Block.Stmts[0].(*For); !ok || fo.Domain.Kind != DomSeq {
		t.Fatalf("on_restart = %#v", or.Block.Stmts[0])
	}

	// Inits: db_orders init {} is an EmptyLit of its map type.
	if e, ok := c.GlobalInits[0].(*EmptyLit); !ok || e.Type() != tw.Globals[0].Type {
		t.Fatalf("db_orders init = %#v", c.GlobalInits[0])
	}

	// Usage.
	if !c.Usage.Written[VarRef{Actor: "server", Name: "wal"}] || !c.Usage.Read[VarRef{Name: "payments"}] {
		t.Errorf("usage = %+v", c.Usage)
	}
}

// TestSpecSnippets checks the remaining statement forms shown in §6.8.2.
func TestSpecSnippets(t *testing.T) {
	tw := example(t)
	for _, s := range []struct {
		action int
		text   string
	}{
		{actPay, "db_orders[id].status = paid\nreturn ok"},
		{actHandleRequest, "if db_orders[m.id].status == pending {\n  cache[m.id] = paid\n} else {\n  delete(cache, m.id)\n}"},
		{actHandleRequest, "for id in payments { cache[id] = paid }"},
		{actHandleRequest, "add(payments, m.id)\nremove(payments, m.id)\nwal = append(wal, m.id)"},
		{actHandleRequest, "fail(\"request handled twice\")"},
		{actHandleRequest, "# comment line\nlet n = len(wal) + 1 # trailing\nif n > 8 { fail(\"wal # full\") }"},
	} {
		if _, ds := CheckSnippet(tw, s.action, s.text, ModeBlock); len(ds) > 0 {
			t.Errorf("%q:\n%s", s.text, diagIDs(ds))
		}
	}
}
