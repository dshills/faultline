package expr

import (
	"testing"
)

// TestScopes is the table-driven suite for name resolution and typing.
// want is "" for an accepted snippet, otherwise the expected diagnostic ID.
func TestScopes(t *testing.T) {
	tests := []struct {
		name   string
		action int
		mode   Mode
		text   string
		want   string
	}{
		// Globals, constants, enum members, types as domains.
		{"global map read", actPay, ModeExpr, "db_orders[id].status == pending", ""},
		{"constant", actPay, ModeExpr, "id < MaxOrders", ""},
		{"bool constant missing", actPay, ModeExpr, "Missing", SafeIdent},
		{"enum member contextual", actPay, ModeExpr, "db_orders[id].status != shipped", ""},
		{"enum member wrong type", actPay, ModeExpr, "db_orders[id].status == pay", TypeCheck},
		{"type as domain", invariant, ModeExpr, "all(i in OrderID, has(payments, i) || !has(payments, i))", ""},
		{"type used as value", actPay, ModeExpr, "OrderID == 1", TypeCheck},
		{"actor used as value", actPay, ModeExpr, "server == self", TypeCheck},
		{"channel used as value", actPay, ModeExpr, "requests == 1", TypeCheck},
		// Params, self, sender, receive binding.
		{"param", actPay, ModeExpr, "has(payments, id)", ""},
		{"param in other action", actRetry, ModeExpr, "has(payments, id)", SafeIdent},
		{"self is ref", actPay, ModeExpr, "has(primaries, self)", ""},
		{"self in invariant", invariant, ModeExpr, "has(primaries, self)", TypeCheck},
		{"sender in receive", actHandleRequest, ModeExpr, "sender == m.reply_to", ""},
		{"sender outside receive", actPay, ModeExpr, "sender == self", TypeCheck},
		{"receive binding record", actHandleRequest, ModeExpr, "m.op == ship && m.id == 1", ""},
		{"receive binding scalar", actHandleReply, ModeExpr, "id == some(pending_reply)", ""},
		{"no such field", actHandleRequest, ModeExpr, "m.amount == 1", TypeCheck},
		// Actor state: own, other actor's, other instance.
		{"own state", actHandleRequest, ModeExpr, "len(wal) < 8", ""},
		{"other actor state bare", actPay, ModeExpr, "isnone(pending_reply)", TypeCheck},
		{"at other instance", actPay, ModeExpr, "len(wal@self) == len(wal)", ""},
		{"at in invariant", invariant, ModeExpr, "all(s in instances(server), len(wal@s) <= 8)", ""},
		{"at needs ref", invariant, ModeExpr, "len(wal@(1)) == 0", TypeCheck},
		{"at wrong actor", invariant, ModeExpr, "all(c in instances(client), len(wal@c) == 0)", TypeCheck},
		{"at parenthesized instance", actHandleRequest, ModeExpr, "isnone(pending_reply@(m.reply_to))", ""},
		{"bare state in invariant", invariant, ModeExpr, "len(wal) == 0", TypeCheck},
		// Quantifiers and locals.
		{"quantifier var scope", invariant, ModeExpr, "all(i in OrderID, has(payments, i)) && i == 1", SafeIdent},
		{"quantifier shadows global", invariant, ModeExpr, "all(payments in OrderID, true)", TypeNames},
		{"nested quantifiers", invariant, ModeExpr, "all(i in OrderID, any(j in payments, i == j))", ""},
		{"quantifier over map keys", invariant, ModeExpr, "all(k in db_orders, has(payments, k) || true)", ""},
		{"quantifier over seq", invariant, ModeExpr, "all(s in instances(server), all(w in wal@s, w < MaxOrders))", ""},
		{"quantifier over int", invariant, ModeExpr, "all(i in 3, true)", TypeCheck},
		{"let then use", actPay, ModeBlock, "let o = db_orders[id]\no.amount = 3\ndb_orders[id] = o\nreturn ok", ""},
		{"let out of scope", actPay, ModeBlock, "if true { let o = 1 }\nreturn o", SafeIdent},
		{"let shadows param", actPay, ModeBlock, "let id = 1\nreturn ok", TypeNames},
		{"let redeclared", actPay, ModeBlock, "let a = 1\nlet a = 2\nreturn ok", TypeNames},
		{"let arithmetic is int64", actPay, ModeBlock, "let a = id + 1\nadd(payments, a)\nreturn ok", ""},
		{"for var scope", actHandleRequest, ModeBlock, "for w in wal { cache[w] = paid }\ncache[w] = paid", SafeIdent},
		{"for over set", actHandleRequest, ModeBlock, "for p in payments { cache[p] = paid }", ""},
		{"choose binds", actSendRequest, ModeBlock, "choose s in instances(server) { send(requests, s, Request{op: pay, id: id, reply_to: self}) }", ""},
		{"choose in on_restart", invariant, ModeBlock, "choose i in OrderID { cache[i] = pending }", ""},
		// Writes.
		{"write global", actPay, ModeBlock, "add(payments, id)\nreturn ok", ""},
		{"write constant", actPay, ModeBlock, "MaxOrders = 1\nreturn ok", TypeWrite},
		{"write receive binding", actHandleRequest, ModeBlock, "m = m", TypeWrite},
		{"write other actor state", actPay, ModeBlock, "pending_reply = none\nreturn ok", TypeCheck},
		{"write quantifier-free for var", actHandleRequest, ModeBlock, "for w in wal { w = 1 }", TypeWrite},
		{"write nested field", actPay, ModeBlock, "db_orders[id].status = paid\nreturn ok", ""},
		{"write seq element", actHandleRequest, ModeBlock, "wal[0] = m.id", ""},
		{"delete map", actHandleRequest, ModeBlock, "delete(cache, m.id)", ""},
		{"delete set", actHandleRequest, ModeBlock, "delete(payments, m.id)", TypeCheck},
		{"append assign", actHandleRequest, ModeBlock, "wal = append(wal, m.id)", ""},
		{"append unused", actHandleRequest, ModeBlock, "append(wal, m.id)", TypeCheck},
		// Typing.
		{"int ordering", actPay, ModeExpr, "id + 1 > 2", ""},
		{"enum ordering", actPay, ModeExpr, "db_orders[id].status < paid", TypeCheck},
		{"bool arithmetic", actPay, ModeExpr, "true + 1 == 2", TypeCheck},
		{"structural equality", actPay, ModeExpr, "db_orders[id] == Order{status: paid, amount: 1}", ""},
		{"record literal unknown field", actPay, ModeExpr, "db_orders[id] == Order{state: paid}", TypeCheck},
		{"record literal partial", actPay, ModeExpr, "db_orders[id] == Order{amount: 1}", ""},
		{"record literal non-record type", actPay, ModeExpr, "db_orders[id] == Status{}", TypeCheck},
		{"empty with context", actPay, ModeExpr, "payments == {}", ""},
		{"empty without context", actPay, ModeExpr, "{} == {}", TypeCheck},
		{"none with context", actRetry, ModeExpr, "pending_reply == none", ""},
		{"none without context", actRetry, ModeExpr, "none == none", TypeCheck},
		{"some unwrap", actRetry, ModeExpr, "some(pending_reply) == 1", ""},
		{"some of non-opt", actRetry, ModeExpr, "some(1) == 1", TypeCheck},
		{"opt assign wraps", actSendRequest, ModeBlock, "pending_reply = id", ""},
		{"opt assign wrong", actSendRequest, ModeBlock, "pending_reply = true", TypeCheck},
		{"head and tail", actHandleRequest, ModeExpr, "len(wal) > 0 && head(wal) == head(tail(wal))", ""},
		{"count", actPay, ModeExpr, "count(server) == Replicas", ""},
		{"count non-actor", actPay, ModeExpr, "count(payments) == 1", TypeCheck},
		{"has key type", actPay, ModeExpr, "has(payments, true)", TypeCheck},
		{"int literal too large", actPay, ModeExpr, "id == 99999999999999999999", TypeCheck},
		{"min int", actPay, ModeExpr, "id != -9223372036854775808", ""},
		{"guard not bool", actPay, ModeExpr, "id", TypeCheck},
		{"if cond not bool", actHandleRequest, ModeBlock, "if m.id { wal = wal }", TypeCheck},
		{"out-of-range key is a run-time range check", actHandleRequest, ModeBlock, "cache[5] = paid", ""},
		// Placement and returns.
		{"return value type", actPay, ModeBlock, "return 1", TypeCheck},
		{"return ok", actPay, ModeBlock, "return ok", ""},
		{"return both branches", actPay, ModeBlock, "if id == 0 { return ok } else { return rejected }", ""},
		{"return one branch", actPay, ModeBlock, "if id == 0 { return ok }", TypeReturn},
		{"fail exempts return", actPay, ModeBlock, "if id == 0 { return ok } else { fail(\"bad\") }", ""},
		{"unreachable after return", actPay, ModeBlock, "return ok\nadd(payments, id)", TypeReturn},
		{"return without returns", actHandleRequest, ModeBlock, "return 1", TypeReturn},
		{"return in on_restart", invariant, ModeBlock, "return 1", TypePlacement},
		{"return in for", actPay, ModeBlock, "for i in OrderID { return ok }\nreturn ok", TypePlacement},
		{"send in guard", actSendRequest, ModeExpr, "send(requests, self, 1)", TypePlacement},
		{"fail in invariant", invariant, ModeExpr, "fail(\"x\")", TypePlacement},
		{"add in expression", actPay, ModeExpr, "add(payments, id)", TypePlacement},
		{"send wrong direction", actHandleRequest, ModeBlock, "send(requests, self, m)", TypeCheck},
		{"send wrong message", actHandleRequest, ModeBlock, "send(replies, m.reply_to, m)", TypeCheck},
		{"send dest wrong actor", actHandleRequest, ModeBlock, "send(replies, self, m.id)", TypeCheck},
	}
	tw := example(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ds := CheckSnippet(tw, tt.action, tt.text, tt.mode)
			switch {
			case tt.want == "" && len(ds) > 0:
				t.Errorf("%q: unexpected diagnostics:\n%s", tt.text, diagIDs(ds))
			case tt.want != "" && !hasID(ds, tt.want):
				t.Errorf("%q: want %s, got:\n%s", tt.text, tt.want, diagIDs(ds))
			}
		})
	}
}
