package codegen

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/ir"
)

// Semantics suite (PLAN Phase 5 task 9). Each case is a micro-IR, a list of
// events to apply in order, and checks on the enabled sets and post-states
// along the way. All cases are generated into one temp module and driven
// by testdata/semdriver.go.txt, which also applies every enabled event at
// every visited state and verifies that Apply never changes the input
// state's encoding and never fails for an enabled event.
//
// Event strings are twinrt.Event.String (restart events also show their
// choices). State paths are Inspect keys (§12.1): globals by name,
// "<actor>#<i>.<var>", "<actor>#<i>.up", "chan.<ch>.<sender>-><dest>",
// "faults.crash_restart|global_crash|messages". Step k of a check refers to
// the state after k applied events (0 is the initial state).

// noFaults disables every fault; cases that exercise faults declare their
// own faults section.
const noFaults = `
faults:
  crash_restart: {actors: [], max_per_run: 0}
  partial_write: {enabled: false}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`

type semCase struct {
	name   string
	ir     string
	events []string
	check  func(t *testing.T, r *semResult)
}

type semStep struct {
	Enabled     []string          `json:"enabled"`
	Mutated     []string          `json:"mutated"`
	ApplyErrors []string          `json:"apply_errors"`
	Applied     string            `json:"applied"`
	Missing     string            `json:"missing"`
	State       map[string]string `json:"state"`
	Err         string            `json:"err"`
	ErrContext  string            `json:"err_context"`
	Fail        string            `json:"fail"`
	Return      string            `json:"return"`
	Choice      []string          `json:"choice"`
	Violations  []string          `json:"violations"`
}

type semResult struct {
	Init           map[string]string `json:"init"`
	InitViolations []string          `json:"init_violations"`
	Steps          []semStep         `json:"steps"`
	Terminal       string            `json:"terminal"`
	Observe        []string          `json:"observe"`

	// checked records the events (1-based) whose outcome a case asserted
	// with outcome; every other applied event must end without a model
	// error or fail.
	checked map[int]bool
}

func (r *semResult) step(t *testing.T, k int) *semStep {
	t.Helper()
	if k < 0 || k >= len(r.Steps) {
		t.Fatalf("no step %d (have %d)", k, len(r.Steps))
	}
	return &r.Steps[k]
}

// enabled checks the exact enabled set at state k.
func (r *semResult) enabled(t *testing.T, k int, want ...string) {
	t.Helper()
	got := r.step(t, k).Enabled
	if want == nil {
		want = []string{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("enabled at state %d:\n got  %q\n want %q", k, got, want)
	}
}

// state checks Inspect values at state k: pairs of path, value.
func (r *semResult) state(t *testing.T, k int, kv ...string) {
	t.Helper()
	st := r.Init
	if k > 0 {
		st = r.step(t, k-1).State
	}
	for i := 0; i+1 < len(kv); i += 2 {
		if got, ok := st[kv[i]]; !ok || got != kv[i+1] {
			t.Errorf("state %d: %s = %q, want %q", k, kv[i], got, kv[i+1])
		}
	}
}

// outcome checks the model error kind, fail, and return of event k (1-based).
func (r *semResult) outcome(t *testing.T, k int, err, fail, ret string) {
	t.Helper()
	s := r.step(t, k-1)
	if r.checked == nil {
		r.checked = map[int]bool{}
	}
	r.checked[k] = true
	if s.Err != err || s.Fail != fail || s.Return != ret {
		t.Errorf("event %d (%s): err %q fail %q return %q, want err %q fail %q return %q", k, s.Applied, s.Err, s.Fail, s.Return, err, fail, ret)
	}
}

// violations checks the invariant violations after event k (0: initial).
func (r *semResult) violations(t *testing.T, k int, want ...string) {
	t.Helper()
	got := r.InitViolations
	if k > 0 {
		got = r.step(t, k-1).Violations
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("violations at %d = %q, want %q", k, got, want)
	}
}

var semCases = []semCase{
	// ---- value semantics -------------------------------------------------
	{name: "value_record_local_copy", ir: `
globals:
  - {name: g, type: "record{a: int[0..3], b: int[0..3]}", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: g.b == 0
    effect: |
      let r = g
      r.a = 2
      g.b = r.a + 1
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "g", "{a: 0, b: 3}")
		r.enabled(t, 1)
	}},
	{name: "value_collection_local_copies", ir: `
globals:
  - {name: s, type: "set<int[0..3]>", durability: durable}
  - {name: m, type: "map<int[0..3], int[0..3]>", durability: durable}
  - {name: q, type: "seq<int[0..3], 4>", durability: durable}
  - {name: out, type: "int[0..9]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: out == 0
    effect: |
      let s2 = s
      add(s2, 1)
      let m2 = m
      m2[1] = 2
      let q2 = q
      q2 = append(q2, 3)
      let q3 = q2
      q3[0] = 1
      out = len(s2) + len(m2) + len(q2) + len(s) + len(m) + len(q) + q2[0]
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "s", "{}", "m", "{}", "q", "[]", "out", "6")
	}},
	{name: "value_path_write_map_record", ir: `
types:
  St: enum{a, b}
  Rec: "record{st: St, n: int[0..3]}"
globals:
  - {name: db, type: "map<int[0..2], Rec>", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: len(db) == 0
    effect: |
      db[1].st = b
      db[2].n = db[1].n + 2
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "db", "{1: {st: b, n: 0}, 2: {st: a, n: 2}}")
	}},
	{name: "value_at_copy_no_alias", ir: `
actors:
  - name: n
    count: 2
    state:
      - {name: x, type: "seq<int[0..3], 3>", durability: durable}
actions:
  - name: A
    actor: n
    params: [{name: o, type: "ref<n>"}]
    guard: "!isnone(o) && o != self && len(x) == 0"
    effect: |
      let v = x@o
      v = append(v, 2)
      x = v
`, events: []string{"n#0  A(o=n#1)"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  A(o=n#1)", "n#1  A(o=n#0)")
		r.state(t, 1, "n#0.x", "[2]", "n#1.x", "[]")
		r.enabled(t, 1, "n#1  A(o=n#0)")
	}},
	{name: "value_seq_path_write_and_index_error", ir: `
globals:
  - {name: q, type: "seq<int[0..3], 4>", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: Fill
    actor: n
    guard: len(q) == 0
    effect: |
      q = append(q, 1)
      q = append(q, 2)
      q[1] = 3
  - name: Bad
    actor: n
    guard: len(q) == 2
    effect: |
      q[0] = 0
      q[2] = 1
      q[1] = 0
`, events: []string{"n#0  Fill()", "n#0  Bad()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "q", "[1, 3]")
		r.enabled(t, 1, "n#0  Bad()")
		r.outcome(t, 2, "index", "", "")
		r.state(t, 2, "q", "[0, 3]")
	}},
	{name: "value_equality_absent_key_opt_coercion", ir: `
types:
  R: "record{a: int[0..3], b: bool}"
globals:
  - {name: m, type: "map<int[0..2], R>", durability: durable}
  - {name: o, type: "opt<int[0..3]>", durability: durable}
  - {name: eq, type: bool, durability: durable}
  - {name: s1, type: "set<int[0..3]>", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: isnone(o)
    effect: |
      o = 3
      eq = m[2] == R{a: 0, b: false} && s1 == {} && some(o) == 3
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "o", "some(3)", "eq", "true", "m", "{}")
	}},
	{name: "value_init_literals_and_zero", ir: `
types:
  E: enum{p, q, r}
  R: "record{a: int[0..3], e: E}"
globals:
  - {name: i, type: "int[-3..3]", durability: durable, init: -2}
  - {name: z, type: "int[-3..3]", durability: durable}
  - {name: e, type: E, durability: durable, init: q}
  - {name: rec, type: R, durability: durable, init: "R{a: 1}"}
  - {name: o, type: "opt<int[1..3]>", durability: durable, init: 2}
  - {name: b, type: bool, durability: durable, init: true}
  - {name: neg, type: "int[-5..-2]", durability: durable}
actors:
  - name: n
    count: 2
    state: [{name: x, type: "int[0..3]", durability: volatile, init: 3}]
actions:
  - name: A
    actor: n
    guard: "false"
    effect: ""
`, check: func(t *testing.T, r *semResult) {
		r.state(t, 0, "i", "-2", "z", "0", "e", "q", "rec", "{a: 1, e: p}", "o", "some(2)", "b", "true", "neg", "-5",
			"n#0.x", "3", "n#1.x", "3", "n#0.up", "true", "faults.crash_restart", "0")
		r.enabled(t, 0)
		if r.Terminal != "false" {
			t.Errorf("terminal = %q, want false (absent)", r.Terminal)
		}
	}},

	// ---- loops: snapshot domains -----------------------------------------
	{name: "loop_set_snapshot_remove", ir: `
globals:
  - {name: s, type: "set<int[0..3]>", durability: durable}
  - {name: cnt, type: "int[0..9]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: Fill
    actor: n
    guard: len(s) == 0 && cnt == 0
    effect: |
      add(s, 3)
      add(s, 0)
      add(s, 2)
  - name: Drain
    actor: n
    guard: len(s) == 3
    effect: |
      for v in s {
        remove(s, 2)
        remove(s, v)
        cnt = cnt + 1
      }
`, events: []string{"n#0  Fill()", "n#0  Drain()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "s", "{0, 2, 3}")
		r.state(t, 2, "s", "{}", "cnt", "3")
	}},
	{name: "loop_seq_snapshot_append", ir: `
globals:
  - {name: q, type: "seq<int[0..3], 4>", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: len(q) == 0
    effect: |
      q = append(q, 1)
      q = append(q, 2)
      for v in q {
        q = append(q, v)
      }
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "q", "[1, 2, 1, 2]")
	}},
	{name: "loop_type_mapkeys_instances", ir: `
types:
  K: int[0..2]
globals:
  - {name: m, type: "map<K, int[0..9]>", durability: durable}
  - {name: sum, type: "int[0..40]", durability: durable}
actors:
  - {name: n, count: 1}
  - {name: w, count: 3}
actions:
  - name: A
    actor: n
    guard: sum == 0
    effect: |
      for k in K {
        m[k] = k + 1
      }
      for k in m {
        delete(m, 0)
        sum = sum + m[k]
      }
      for i in instances(w) {
        sum = sum + 10
      }
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "m", "{1: 2, 2: 3}", "sum", "35")
	}},
	{name: "loop_bool_domain_and_quantifiers", ir: `
types:
  K: int[0..2]
globals:
  - {name: cnt, type: "int[0..9]", durability: durable}
  - {name: s, type: "set<K>", durability: durable}
  - {name: ok, type: bool, durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: all(v in s, v > 5) && !any(v in s, true) && cnt == 0
    effect: |
      for b in bool {
        if b {
          cnt = cnt + 1
        }
      }
      for b in bool {
        cnt = cnt + 2
      }
      ok = all(i in K, any(j in K, i == j)) && any(b in bool, b) && !all(b in bool, b) && !any(i in K, i > 2)
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "cnt", "5", "ok", "true")
	}},

	// ---- capacity ----------------------------------------------------------
	{name: "capacity_full_destination", ir: `
actors:
  - {name: a, count: 1}
  - {name: b, count: 1}
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 1, ordering: fifo}
actions:
  - name: S
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d)"
    effect: send(c, d, 1)
`, events: []string{"a#0  S(d=b#0)"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "a#0  S(d=b#0)")
		r.state(t, 1, "chan.c.a#0->b#0", "[1]")
		r.enabled(t, 1)
		if r.Terminal != "false" {
			t.Errorf("terminal %q", r.Terminal)
		}
	}},
	{name: "capacity_counts_own_sends", ir: `
actors:
  - {name: a, count: 1}
  - {name: b, count: 1}
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 3, ordering: fifo}
actions:
  - name: S
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d)"
    effect: |
      send(c, d, 1)
      send(c, d, 2)
`, events: []string{"a#0  S(d=b#0)"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "chan.c.a#0->b#0", "[1, 2]")
		r.enabled(t, 1)
	}},
	{name: "capacity_receive_frees_slot", ir: `
actors:
  - name: n
    count: 1
    state: [{name: f, type: bool, durability: volatile}]
channels:
  - {name: c, from: n, to: n, message: "int[0..3]", capacity: 1, ordering: fifo}
actions:
  - name: Seed
    actor: n
    guard: "!f"
    effect: |
      send(c, self, 1)
      f = true
  - name: Loop
    actor: n
    receive: {channel: c, as: m}
    effect: send(c, self, m + 1)
  - name: Loop2
    actor: n
    receive: {channel: c, as: m}
    effect: |
      send(c, self, m)
      send(c, self, m)
`, events: []string{"n#0  Seed()", "n#0  Loop() <- c from n#0 @0"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  Seed()")
		r.enabled(t, 1, "n#0  Loop() <- c from n#0 @0")
		r.state(t, 2, "chan.c.n#0->n#0", "[2]")
	}},
	{name: "capacity_per_destination_all_senders", ir: `
actors:
  - {name: a, count: 2}
  - {name: b, count: 2}
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 1, ordering: fifo}
actions:
  - name: S
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d)"
    effect: send(c, d, 1)
`, events: []string{"a#0  S(d=b#0)"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "a#0  S(d=b#0)", "a#0  S(d=b#1)", "a#1  S(d=b#0)", "a#1  S(d=b#1)")
		r.enabled(t, 1, "a#0  S(d=b#1)", "a#1  S(d=b#1)")
	}},
	{name: "capacity_error_or_fail_before_block", ir: `
actors:
  - name: a
    count: 1
    state:
      - {name: v, type: "int[0..3]", durability: volatile}
      - {name: f, type: bool, durability: volatile}
  - {name: b, count: 1}
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 1, ordering: fifo}
actions:
  - name: Fill
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && !f"
    effect: |
      send(c, d, 1)
      f = true
  - name: E
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && f"
    effect: |
      v = v + 7
      send(c, d, 1)
  - name: B
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && f"
    effect: |
      send(c, d, 1)
      v = v + 7
  - name: F
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && f"
    effect: |
      v = 2
      fail("blocked \"later\"")
`, events: []string{"a#0  Fill(d=b#0)", "a#0  E(d=b#0)", "a#0  F(d=b#0)"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "a#0  E(d=b#0)", "a#0  F(d=b#0)")
		r.outcome(t, 2, "range", "", "")
		r.state(t, 2, "a#0.v", "0", "chan.c.a#0->b#0", "[1]")
		r.outcome(t, 3, "", `F.fail: blocked "later"`, "")
		r.state(t, 3, "a#0.v", "2")
	}},

	// ---- choose ------------------------------------------------------------
	{name: "choose_enum_order", ir: `
types:
  C: enum{x, y, z}
globals: [{name: g, type: C, durability: durable}]
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: g == x
    effect: |
      choose v in C {
        g = v
      }
`, events: []string{"n#0  A() choose[z]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  A() choose[x]", "n#0  A() choose[y]", "n#0  A() choose[z]")
		r.state(t, 1, "g", "z")
		if c := r.step(t, 0).Choice; len(c) != 1 || c[0] != "z" {
			t.Errorf("outcome choice %q", c)
		}
		r.enabled(t, 1)
	}},
	{name: "choose_empty_domain", ir: `
globals:
  - {name: s, type: "set<int[0..3]>", durability: durable}
  - {name: g, type: "int[0..3]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    effect: |
      choose v in s {
        g = v
      }
  - name: Fill
    actor: n
    guard: len(s) == 0
    effect: |
      add(s, 3)
      add(s, 1)
`, events: []string{"n#0  Fill()", "n#0  A() choose[3]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  Fill()")
		r.enabled(t, 1, "n#0  A() choose[1]", "n#0  A() choose[3]")
		r.state(t, 2, "g", "3")
	}},
	{name: "choose_nested_lexicographic", ir: `
types:
  B2: int[0..1]
globals:
  - {name: g, type: "int[0..9]", durability: durable}
  - {name: done, type: bool, durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: "!done"
    effect: |
      choose a in B2 {
        choose b in B2 {
          g = a * 2 + b
        }
      }
      done = true
`, events: []string{"n#0  A() choose[1, 0]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  A() choose[0, 0]", "n#0  A() choose[0, 1]", "n#0  A() choose[1, 0]", "n#0  A() choose[1, 1]")
		r.state(t, 1, "g", "2", "done", "true")
	}},
	{name: "choose_path_dependent", ir: `
types:
  B2: int[0..1]
  K: int[0..2]
globals:
  - {name: g, type: "int[0..9]", durability: durable}
  - {name: s, type: "set<K>", durability: durable}
  - {name: done, type: bool, durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: Setup
    actor: n
    guard: len(s) == 0 && !done
    effect: |
      add(s, 2)
      add(s, 1)
  - name: A
    actor: n
    guard: len(s) == 2 && !done
    effect: |
      choose a in B2 {
        if a == 1 {
          choose b in s {
            remove(s, b)
            g = b
          }
        }
      }
      done = true
`, events: []string{"n#0  Setup()", "n#0  A() choose[1, 2]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "n#0  A() choose[0]", "n#0  A() choose[1, 1]", "n#0  A() choose[1, 2]")
		r.state(t, 2, "s", "{1}", "g", "2", "done", "true")
	}},
	{name: "choose_in_loop", ir: `
types:
  B2: int[0..1]
globals:
  - {name: g, type: "int[0..9]", durability: durable}
  - {name: done, type: bool, durability: durable}
actors:
  - {name: n, count: 1}
  - {name: w, count: 2}
actions:
  - name: A
    actor: n
    guard: "!done"
    effect: |
      for i in instances(w) {
        choose v in B2 {
          g = g * 2 + v
        }
      }
      done = true
`, events: []string{"n#0  A() choose[1, 1]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  A() choose[0, 0]", "n#0  A() choose[0, 1]", "n#0  A() choose[1, 0]", "n#0  A() choose[1, 1]")
		r.state(t, 1, "g", "3")
	}},
	{name: "choose_capacity_filter", ir: `
actors:
  - name: a
    count: 1
    state: [{name: f, type: bool, durability: volatile}]
  - {name: b, count: 2}
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 1, ordering: fifo}
actions:
  - name: Fill
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && !f"
    effect: |
      send(c, d, 1)
      f = true
  - name: A
    actor: a
    guard: f
    effect: |
      choose d in instances(b) {
        send(c, d, 2)
      }
`, events: []string{"a#0  Fill(d=b#0)", "a#0  A() choose[b#1]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "a#0  A() choose[b#1]")
		r.state(t, 2, "chan.c.a#0->b#1", "[2]")
		r.enabled(t, 2)
	}},
	{name: "choose_error_not_filtered", ir: `
types:
  K: int[0..2]
globals: [{name: g, type: "int[0..1]", durability: durable}]
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    effect: |
      choose v in K {
        g = v
      }
`, events: []string{"n#0  A() choose[2]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  A() choose[0]", "n#0  A() choose[1]", "n#0  A() choose[2]")
		r.outcome(t, 1, "range", "", "")
	}},

	// ---- partial writes ----------------------------------------------------
	{name: "partial_basic_cut_and_crash", ir: `
globals:
  - {name: x, type: "int[0..3]", durability: durable}
  - {name: y, type: "int[0..3]", durability: durable}
  - {name: vg, type: "int[0..3]", durability: volatile}
actors:
  - name: n
    count: 1
    state:
      - {name: v, type: "int[0..3]", durability: volatile, init: 2}
      - {name: d, type: "int[0..3]", durability: durable}
actions:
  - name: A
    actor: n
    atomic: false
    guard: x == 0
    effect: |
      v = 1
      vg = 1
      x = 1
      d = 1
      y = 1
  - name: B
    actor: n
    guard: x == 0
    effect: |
      x = 2
      y = 2
faults:
  crash_restart: {actors: [n], max_per_run: 2}
  partial_write: {enabled: true}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"n#0  A() [partial cut 2]", "restart n#0"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  A()", "n#0  B()", "crash n#0", "n#0  A() [partial cut 1]", "n#0  A() [partial cut 2]")
		r.state(t, 1, "x", "1", "n#0.d", "1", "y", "0", "vg", "1", "n#0.v", "2", "n#0.up", "false", "faults.crash_restart", "1")
		r.enabled(t, 1, "restart n#0")
		r.state(t, 2, "n#0.up", "true", "n#0.v", "2")
		r.enabled(t, 2, "crash n#0")
	}},
	{name: "partial_branch_and_loop_counts", ir: `
types:
  K: int[0..2]
globals: [{name: m, type: "map<K, int[0..3]>", durability: durable}]
actors: [{name: n, count: 1}]
actions:
  - name: W
    actor: n
    atomic: false
    params: [{name: p, type: K}]
    guard: len(m) == 0
    effect: |
      if p == 0 {
        m[0] = 1
      } else {
        for k in K {
          if k <= p {
            m[k] = 2
          }
        }
      }
faults:
  crash_restart: {actors: [n], max_per_run: 1}
  partial_write: {enabled: true}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"n#0  W(p=2) [partial cut 2]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  W(p=0)", "n#0  W(p=1)", "n#0  W(p=2)", "crash n#0",
			"n#0  W(p=1) [partial cut 1]", "n#0  W(p=2) [partial cut 1]", "n#0  W(p=2) [partial cut 2]")
		r.state(t, 1, "m", "{0: 2, 1: 2}", "n#0.up", "false")
		r.enabled(t, 1, "restart n#0")
	}},
	{name: "partial_sends_before_cut_delivered", ir: `
globals:
  - {name: x, type: "int[0..3]", durability: durable}
  - {name: y, type: "int[0..3]", durability: durable}
  - {name: z, type: "int[0..3]", durability: durable}
actors:
  - {name: a, count: 1}
  - {name: b, count: 1}
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 4, ordering: fifo}
actions:
  - name: A
    actor: a
    atomic: false
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && x == 0"
    effect: |
      x = 1
      send(c, d, 1)
      y = 1
      send(c, d, 2)
      z = 1
faults:
  crash_restart: {actors: [a], max_per_run: 3}
  partial_write: {enabled: true}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"a#0  A(d=b#0) [partial cut 2]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "a#0  A(d=b#0)", "crash a#0", "a#0  A(d=b#0) [partial cut 1]", "a#0  A(d=b#0) [partial cut 2]")
		r.state(t, 1, "x", "1", "y", "1", "z", "0", "chan.c.a#0->b#0", "[1]", "a#0.up", "false")
	}},
	{name: "partial_cut_one_has_no_sends", ir: `
globals:
  - {name: x, type: "int[0..3]", durability: durable}
  - {name: y, type: "int[0..3]", durability: durable}
actors:
  - {name: a, count: 1}
  - {name: b, count: 1}
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 4, ordering: fifo}
actions:
  - name: A
    actor: a
    atomic: false
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && x == 0"
    effect: |
      x = 1
      send(c, d, 1)
      y = 1
faults:
  crash_restart: {actors: [a], max_per_run: 3}
  partial_write: {enabled: true}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"a#0  A(d=b#0) [partial cut 1]"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "x", "1", "y", "0", "chan.c.a#0->b#0", "[]")
	}},
	{name: "partial_budget_shared_with_crash", ir: `
globals:
  - {name: x, type: "int[0..3]", durability: durable}
  - {name: y, type: "int[0..3]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    atomic: false
    effect: |
      x = 1
      y = 1
faults:
  crash_restart: {actors: [n], max_per_run: 1}
  partial_write: {enabled: true}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"crash n#0", "restart n#0"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  A()", "crash n#0", "n#0  A() [partial cut 1]")
		r.enabled(t, 1, "restart n#0")
		r.enabled(t, 2, "n#0  A()")
		r.state(t, 2, "faults.crash_restart", "1")
	}},
	{name: "partial_disabled_or_uncrashable", ir: `
globals:
  - {name: x, type: "int[0..3]", durability: durable}
  - {name: y, type: "int[0..3]", durability: durable}
actors:
  - {name: n, count: 1}
  - {name: m, count: 1}
actions:
  - name: A
    actor: m
    atomic: false
    guard: x == 0
    effect: |
      x = 1
      y = 1
faults:
  crash_restart: {actors: [n], max_per_run: 1}
  partial_write: {enabled: true}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "m#0  A()", "crash n#0")
	}},
	{name: "partial_with_choose_vectors", ir: `
types:
  B2: int[0..1]
globals:
  - {name: x, type: "int[0..3]", durability: durable}
  - {name: y, type: "int[0..3]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    atomic: false
    guard: x == 0
    effect: |
      choose v in B2 {
        x = 1
        if v == 1 {
          y = 1
        }
      }
faults:
  crash_restart: {actors: [n], max_per_run: 1}
  partial_write: {enabled: true}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"n#0  A() choose[1] [partial cut 1]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  A() choose[0]", "n#0  A() choose[1]", "crash n#0", "n#0  A() choose[1] [partial cut 1]")
		r.state(t, 1, "x", "1", "y", "0", "n#0.up", "false")
	}},

	// ---- model errors --------------------------------------------------------
	{name: "error_range_post_state", ir: `
globals:
  - {name: a, type: "int[0..3]", durability: durable}
  - {name: b, type: "int[0..3]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: a == 0
    effect: |
      a = a + 2
      b = a + 2
      a = 0
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.outcome(t, 1, "range", "", "")
		r.state(t, 1, "a", "2", "b", "0")
		if s := r.step(t, 0); s.ErrContext != "effect" {
			t.Errorf("context %q", s.ErrContext)
		}
	}},
	{name: "error_intermediates_unchecked", ir: `
globals:
  - {name: x, type: "int[0..3]", durability: durable, init: 3}
  - {name: ok, type: bool, durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: "!ok"
    effect: |
      x = x + 1 - 1
      let t = x + 100
      x = t - 100
      ok = x * 1000 > 2000
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.outcome(t, 1, "", "", "")
		r.state(t, 1, "x", "3", "ok", "true")
	}},
	{name: "error_overflow_div_mod", ir: `
types:
  Op: enum{ovf, div, mod, neg, ok}
globals:
  - {name: z, type: "int[0..3]", durability: durable}
  - {name: r, type: "int[-8..8]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    params: [{name: op, type: Op}]
    effect: |
      r = 1
      let big = 1048576
      if op == ovf {
        let t = big * big * big * big
        r = t
      }
      if op == div {
        r = 4 / z
      }
      if op == mod {
        r = 4 % z
      }
      if op == neg {
        r = -7 / 2 + 7 % -2 * 10 - -1
      }
`, events: []string{"n#0  A(op=ovf)", "n#0  A(op=div)", "n#0  A(op=mod)", "n#0  A(op=neg)"}, check: func(t *testing.T, r *semResult) {
		r.outcome(t, 1, "overflow", "", "")
		r.outcome(t, 2, "div_zero", "", "")
		r.outcome(t, 3, "div_zero", "", "")
		r.state(t, 3, "r", "1")
		r.outcome(t, 4, "", "", "")
		r.state(t, 4, "r", "8") // -3 + 1*10 + 1: Go truncation semantics
	}},
	{name: "error_kinds_seq_opt_ref", ir: `
types:
  Op: enum{empty, tl, idx, nn, at, snd, full}
globals:
  - {name: q, type: "seq<int[0..3], 1>", durability: durable}
  - {name: o, type: "opt<int[0..3]>", durability: durable}
  - {name: r, type: "int[0..3]", durability: durable}
  - {name: who, type: "ref<n>", durability: durable}
actors:
  - name: n
    count: 1
    state: [{name: s, type: "int[0..3]", durability: durable}]
channels:
  - {name: c, from: n, to: n, message: "int[0..3]", capacity: 2, ordering: fifo}
actions:
  - name: A
    actor: n
    params: [{name: op, type: Op}]
    effect: |
      r = 1
      if op == full {
        q = append(q, 1)
        q = append(q, 2)
      }
      if op == empty {
        r = head(q)
      }
      if op == tl {
        q = tail(q)
      }
      if op == idx {
        r = q[3]
      }
      if op == nn {
        r = some(o)
      }
      if op == at {
        r = s@who
      }
      if op == snd {
        send(c, who, 1)
      }
`, events: []string{"n#0  A(op=empty)", "n#0  A(op=tl)", "n#0  A(op=idx)", "n#0  A(op=nn)", "n#0  A(op=at)", "n#0  A(op=snd)", "n#0  A(op=full)"},
		check: func(t *testing.T, r *semResult) {
			r.enabled(t, 0, "n#0  A(op=empty)", "n#0  A(op=tl)", "n#0  A(op=idx)", "n#0  A(op=nn)", "n#0  A(op=at)", "n#0  A(op=snd)", "n#0  A(op=full)")
			for k, kind := range []string{"seq_empty", "seq_empty", "index", "none", "none_ref", "none_ref", "seq_full"} {
				r.outcome(t, k+1, kind, "", "")
			}
			r.state(t, 7, "q", "[1]", "r", "1")
		}},
	{name: "error_in_invariant_and_terminal", ir: `
globals:
  - {name: q, type: "seq<int[0..3], 2>", durability: durable}
  - {name: x, type: "int[0..3]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: x == 0
    effect: x = 1
invariants:
  - {name: Safe, expr: "len(q) == 0 || head(q) == 0"}
  - {name: Bad, expr: "x == 0 || head(q) == 0"}
  - {name: Zero, expr: "x == 0"}
terminal: head(q) == 0
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.violations(t, 0)
		r.violations(t, 1, "ModelError.seq_empty", "Zero")
		if r.Terminal != "error:seq_empty" {
			t.Errorf("terminal = %q", r.Terminal)
		}
	}},
	{name: "error_message_field_range", ir: `
types:
  M: "record{v: int[0..1]}"
actors:
  - {name: a, count: 1}
  - {name: b, count: 1}
channels:
  - {name: c, from: a, to: b, message: M, capacity: 2, ordering: fifo}
actions:
  - name: S
    actor: a
    params: [{name: p, type: "int[0..2]"}, {name: d, type: "ref<b>"}]
    guard: "!isnone(d)"
    effect: "send(c, d, M{v: p})"
`, events: []string{"a#0  S(d=b#0, p=2)", "a#0  S(d=b#0, p=1)"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "a#0  S(d=b#0, p=0)", "a#0  S(d=b#0, p=1)", "a#0  S(d=b#0, p=2)")
		r.outcome(t, 1, "range", "", "")
		r.state(t, 1, "chan.c.a#0->b#0", "[]")
		r.state(t, 2, "chan.c.a#0->b#0", "[{v: 1}]")
	}},

	// ---- fail and return -------------------------------------------------------
	{name: "fail_post_state", ir: `
globals:
  - {name: a, type: "int[0..3]", durability: durable}
  - {name: b, type: "int[0..3]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: a == 0
    effect: |
      a = 1
      if a == 1 {
        fail("must not \"pay\" twice\n")
      }
      b = 1
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.outcome(t, 1, "", "A.fail: must not \"pay\" twice\n", "")
		r.state(t, 1, "a", "1", "b", "0")
	}},
	{name: "fail_on_restart", ir: `
actors:
  - name: n
    count: 1
    state: [{name: v, type: "int[0..3]", durability: durable}]
    on_restart: |
      v = 2
      fail("restart failed")
actions:
  - name: A
    actor: n
    guard: "false"
    effect: ""
faults:
  crash_restart: {actors: [n], max_per_run: 1}
  partial_write: {enabled: false}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"crash n#0", "restart n#0"}, check: func(t *testing.T, r *semResult) {
		r.outcome(t, 2, "", "n.on_restart.fail: restart failed", "")
		r.state(t, 2, "n#0.up", "true", "n#0.v", "2")
	}},
	{name: "return_values", ir: `
types:
  Res: enum{ok, no}
  B2: int[0..1]
globals: [{name: x, type: "int[0..3]", durability: durable}]
actors: [{name: n, count: 1}]
actions:
  - name: Pay
    actor: n
    params: [{name: p, type: B2}]
    returns: Res
    effect: |
      if p == 0 {
        return no
      }
      x = x + 1
      return ok
  - name: Flag
    actor: n
    returns: bool
    effect: return x > 0
  - name: Pick
    actor: n
    returns: B2
    effect: |
      choose v in B2 {
        x = x
      }
      return 1
`, events: []string{"n#0  Pay(p=0)", "n#0  Flag()", "n#0  Pay(p=1)", "n#0  Flag()", "n#0  Pick() choose[1]"}, check: func(t *testing.T, r *semResult) {
		r.outcome(t, 1, "", "", "no")
		r.state(t, 1, "x", "0")
		r.outcome(t, 2, "", "", "false")
		r.outcome(t, 3, "", "", "ok")
		r.outcome(t, 4, "", "", "true")
		r.outcome(t, 5, "", "", "1")
	}},

	// ---- crash and restart ----------------------------------------------------
	{name: "crash_resets_volatile_to_init", ir: `
actors:
  - name: n
    count: 2
    state:
      - {name: v, type: "int[0..3]", durability: volatile, init: 2}
      - {name: d, type: "int[0..3]", durability: durable}
    on_restart: v = d
actions:
  - name: Set
    actor: n
    guard: d == 0
    effect: |
      v = 3
      d = 1
faults:
  crash_restart: {actors: [n], max_per_run: 1}
  partial_write: {enabled: false}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"n#0  Set()", "crash n#0", "restart n#0"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  Set()", "n#1  Set()", "crash n#0", "crash n#1")
		r.state(t, 2, "n#0.v", "2", "n#0.d", "1", "n#0.up", "false", "faults.crash_restart", "1")
		r.enabled(t, 2, "n#1  Set()", "restart n#0")
		r.state(t, 3, "n#0.v", "1", "n#0.up", "true")
		r.enabled(t, 3, "n#1  Set()")
	}},
	{name: "restart_choices", ir: `
types:
  K: int[0..2]
actors:
  - name: n
    count: 1
    state: [{name: v, type: K, durability: volatile}]
    on_restart: |
      choose k in K {
        v = k
      }
actions:
  - name: A
    actor: n
    guard: "false"
    effect: ""
faults:
  crash_restart: {actors: [n], max_per_run: 1}
  partial_write: {enabled: false}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"crash n#0", "restart n#0 choose[2]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "restart n#0 choose[0]", "restart n#0 choose[1]", "restart n#0 choose[2]")
		r.state(t, 2, "n#0.v", "2", "n#0.up", "true")
		r.enabled(t, 2)
	}},
	{name: "restart_blocked_by_capacity", ir: `
actors:
  - name: n
    count: 1
    state: [{name: f, type: bool, durability: durable}]
    on_restart: |
      choose t in instances(b) {
        send(c, t, 1)
      }
  - {name: b, count: 1}
channels:
  - {name: c, from: n, to: b, message: "int[0..3]", capacity: 1, ordering: fifo}
actions:
  - name: Fill
    actor: n
    guard: "!f"
    effect: |
      choose t in instances(b) {
        send(c, t, 2)
      }
      f = true
  - name: Recv
    actor: b
    receive: {channel: c, as: m}
    effect: ""
faults:
  crash_restart: {actors: [n], max_per_run: 1}
  partial_write: {enabled: false}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"n#0  Fill() choose[b#0]", "crash n#0", "b#0  Recv() <- c from n#0 @0", "restart n#0 choose[b#0]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 2, "b#0  Recv() <- c from n#0 @0")
		r.enabled(t, 3, "restart n#0 choose[b#0]")
		r.state(t, 4, "chan.c.n#0->b#0", "[1]", "n#0.up", "true")
	}},
	{name: "down_instance_guard_not_evaluated", ir: `
globals:
  - {name: q, type: "seq<int[0..3], 2>", durability: durable}
  - {name: armed, type: bool, durability: durable}
actors:
  - {name: n, count: 1}
  - {name: m, count: 1}
actions:
  - name: G
    actor: n
    guard: "!armed || head(q) == 0"
    effect: ""
  - name: Arm
    actor: m
    guard: "!armed"
    effect: armed = true
faults:
  crash_restart: {actors: [n], max_per_run: 1}
  partial_write: {enabled: false}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"crash n#0", "m#0  Arm()", "restart n#0", "n#0  G() [guard error]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  G()", "m#0  Arm()", "crash n#0")
		r.enabled(t, 1, "m#0  Arm()", "restart n#0")
		r.enabled(t, 2, "restart n#0")
		r.enabled(t, 3, "n#0  G() [guard error]")
		r.outcome(t, 4, "seq_empty", "", "")
		if s := r.step(t, 3); s.ErrContext != "guard" {
			t.Errorf("guard error context %q", s.ErrContext)
		}
		r.state(t, 4, "armed", "true", "n#0.up", "true")
	}},
	{name: "global_crash", ir: `
globals:
  - {name: vg, type: "int[0..3]", durability: volatile, init: 1}
  - {name: dg, type: "int[0..3]", durability: durable}
actors:
  - name: n
    count: 2
    state: [{name: v, type: "int[0..3]", durability: volatile}]
actions:
  - name: Set
    actor: n
    guard: dg == 0
    effect: |
      vg = 3
      dg = 3
      v = 3
faults:
  crash_restart: {actors: [], max_per_run: 2}
  partial_write: {enabled: true}
  global_crash: {enabled: true, max_per_run: 1}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"n#0  Set()", "global_crash", "restart n#1"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  Set()", "n#1  Set()", "global_crash")
		r.state(t, 2, "vg", "1", "dg", "3", "n#0.v", "0", "n#0.up", "false", "n#1.up", "false",
			"faults.global_crash", "1", "faults.crash_restart", "0")
		r.enabled(t, 2, "restart n#0", "restart n#1")
		r.enabled(t, 3, "restart n#0")
	}},

	// ---- guard errors ------------------------------------------------------------
	{name: "guard_error_preempts_enabled", ir: `
globals:
  - {name: q, type: "seq<int[0..3], 2>", durability: durable}
  - {name: o, type: "opt<int[0..3]>", durability: durable}
actors: [{name: n, count: 2}]
actions:
  - name: A
    actor: n
    effect: ""
  - name: B
    actor: n
    guard: head(q) == 0
    effect: ""
  - name: C
    actor: n
    guard: some(o) == 1
    effect: ""
`, events: []string{"n#0  B() [guard error]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  B() [guard error]")
		r.outcome(t, 1, "seq_empty", "", "")
	}},
	{name: "guard_error_first_failing_param", ir: `
types:
  K: int[0..2]
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    params: [{name: p, type: K}]
    guard: 10 / (1 - p) > 0
    effect: ""
`, events: []string{"n#0  A(p=1) [guard error]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  A(p=1) [guard error]")
		r.outcome(t, 1, "div_zero", "", "")
	}},
	{name: "guard_error_in_receive_guard", ir: `
actors:
  - name: a
    count: 1
    state: [{name: f, type: bool, durability: volatile}]
  - {name: b, count: 1}
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 2, ordering: fifo}
actions:
  - name: S
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && !f"
    effect: |
      send(c, d, 0)
      f = true
  - name: R
    actor: b
    receive: {channel: c, as: m}
    guard: 1 / m == 1
    effect: ""
`, events: []string{"a#0  S(d=b#0)"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "b#0  R() <- c from a#0 @0 [guard error]")
	}},

	// ---- messages ------------------------------------------------------------------
	{name: "receive_fifo_vs_unordered", ir: `
actors:
  - name: a
    count: 1
    state: [{name: sent, type: bool, durability: volatile}]
  - name: b
    count: 1
    state: [{name: got, type: "int[0..3]", durability: volatile}]
channels:
  - {name: f, from: a, to: b, message: "int[0..3]", capacity: 4, ordering: fifo}
  - {name: u, from: a, to: b, message: "int[0..3]", capacity: 4, ordering: unordered}
actions:
  - name: Send
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && !sent"
    effect: |
      send(f, d, 1)
      send(f, d, 2)
      send(u, d, 1)
      send(u, d, 2)
      sent = true
  - name: RF
    actor: b
    receive: {channel: f, as: m}
    effect: got = m
  - name: RU
    actor: b
    receive: {channel: u, as: m}
    effect: got = m
`, events: []string{"a#0  Send(d=b#0)", "b#0  RU() <- u from a#0 @1"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "b#0  RF() <- f from a#0 @0", "b#0  RU() <- u from a#0 @0", "b#0  RU() <- u from a#0 @1")
		r.state(t, 2, "chan.u.a#0->b#0", "[1]", "chan.f.a#0->b#0", "[1, 2]", "b#0.got", "2")
	}},
	{name: "receive_binds_sender", ir: `
actors:
  - name: a
    count: 2
    state: [{name: sent, type: bool, durability: volatile}]
  - name: b
    count: 1
    state: [{name: last, type: "ref<a>", durability: volatile}]
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 4, ordering: fifo}
actions:
  - name: Send
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && !sent"
    effect: |
      send(c, d, 1)
      sent = true
  - name: R
    actor: b
    receive: {channel: c, as: m}
    effect: last = sender
`, events: []string{"a#1  Send(d=b#0)", "a#0  Send(d=b#0)", "b#0  R() <- c from a#1 @0"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 0, "b#0.last", "none")
		r.enabled(t, 2, "b#0  R() <- c from a#0 @0", "b#0  R() <- c from a#1 @0")
		r.state(t, 3, "b#0.last", "a#1", "chan.c.a#0->b#0", "[1]", "chan.c.a#1->b#0", "[]")
	}},
	{name: "message_faults_drop_duplicate_reorder", ir: `
actors:
  - name: a
    count: 1
    state: [{name: sent, type: bool, durability: volatile}]
  - name: b
    count: 1
    state: [{name: got, type: "int[0..3]", durability: volatile}]
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 3, ordering: fifo}
actions:
  - name: Send
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && !sent"
    effect: |
      send(c, d, 1)
      send(c, d, 2)
      sent = true
  - name: R
    actor: b
    receive: {channel: c, as: m}
    effect: got = m
faults:
  crash_restart: {actors: [], max_per_run: 0}
  partial_write: {enabled: false}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: true, duplicate: true, reorder: true, max_per_run: 2}
`, events: []string{"a#0  Send(d=b#0)", "reorder c a#0->b#0 @1", "duplicate c a#0->b#0 @1", "b#0  R() <- c from a#0 @0"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "b#0  R() <- c from a#0 @0",
			"drop c a#0->b#0 @0", "drop c a#0->b#0 @1",
			"duplicate c a#0->b#0 @0", "duplicate c a#0->b#0 @1",
			"reorder c a#0->b#0 @1")
		r.state(t, 2, "chan.c.a#0->b#0", "[2, 1]", "faults.messages", "1")
		r.state(t, 3, "chan.c.a#0->b#0", "[2, 1, 1]", "faults.messages", "2")
		r.enabled(t, 3, "b#0  R() <- c from a#0 @0")
		r.state(t, 4, "b#0.got", "2", "chan.c.a#0->b#0", "[1, 1]")
	}},
	{name: "message_faults_unordered_full_and_channel_list", ir: `
actors:
  - name: a
    count: 1
    state: [{name: sent, type: bool, durability: volatile}]
  - {name: b, count: 1}
channels:
  - {name: u, from: a, to: b, message: "int[0..3]", capacity: 2, ordering: unordered}
  - {name: x, from: a, to: b, message: "int[0..3]", capacity: 2, ordering: fifo}
actions:
  - name: Send
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && !sent"
    effect: |
      send(u, d, 1)
      send(u, d, 2)
      send(x, d, 3)
      send(x, d, 3)
      sent = true
faults:
  crash_restart: {actors: [], max_per_run: 0}
  partial_write: {enabled: false}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: true, duplicate: true, reorder: true, channels: [u], max_per_run: 4}
`, events: []string{"a#0  Send(d=b#0)", "drop u a#0->b#0 @0"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "drop u a#0->b#0 @0", "drop u a#0->b#0 @1")
		r.state(t, 2, "chan.u.a#0->b#0", "[2]")
		r.enabled(t, 2, "drop u a#0->b#0 @0", "duplicate u a#0->b#0 @0")
	}},
	{name: "down_instance_keeps_messages", ir: `
actors:
  - name: a
    count: 1
    state: [{name: sent, type: bool, durability: volatile}]
  - {name: b, count: 1}
channels:
  - {name: c, from: a, to: b, message: "int[0..3]", capacity: 2, ordering: fifo}
actions:
  - name: Send
    actor: a
    params: [{name: d, type: "ref<b>"}]
    guard: "!isnone(d) && !sent"
    effect: |
      send(c, d, 1)
      sent = true
  - name: R
    actor: b
    receive: {channel: c, as: m}
    effect: ""
faults:
  crash_restart: {actors: [b], max_per_run: 1}
  partial_write: {enabled: false}
  global_crash: {enabled: false, max_per_run: 0}
  messages: {drop: true, duplicate: false, reorder: false, max_per_run: 1}
`, events: []string{"a#0  Send(d=b#0)", "crash b#0", "restart b#0"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "b#0  R() <- c from a#0 @0", "crash b#0", "drop c a#0->b#0 @0")
		r.enabled(t, 2, "restart b#0", "drop c a#0->b#0 @0")
		r.state(t, 2, "chan.c.a#0->b#0", "[1]")
		r.enabled(t, 3, "b#0  R() <- c from a#0 @0", "drop c a#0->b#0 @0")
	}},

	// ---- order, observation, terminal ------------------------------------------
	{name: "order_actions_instances_params", ir: `
types:
  E: enum{x, y}
actors:
  - {name: m, count: 1}
  - {name: n, count: 2}
actions:
  - name: B
    actor: n
    effect: ""
  - name: A
    actor: m
    params: [{name: b, type: bool}, {name: a, type: E}]
    effect: ""
`, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "n#0  B()", "n#1  B()",
			"m#0  A(a=x, b=false)", "m#0  A(a=y, b=false)", "m#0  A(a=x, b=true)", "m#0  A(a=y, b=true)")
	}},
	{name: "observe_and_terminal", ir: `
globals:
  - {name: g, type: "int[0..3]", durability: durable}
  - {name: hidden, type: "int[0..3]", durability: durable}
actors:
  - name: n
    count: 2
    state: [{name: x, type: "int[0..3]", durability: durable}, {name: y, type: bool, durability: volatile}]
actions:
  - name: A
    actor: n
    guard: g == 0
    effect: |
      g = 1
      x = 2
invariants:
  - {name: Small, expr: "all(i in instances(n), x@i <= 2)"}
terminal: g == 1
observe: [g, n.x]
`, events: []string{"n#1  A()"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1)
		if r.Terminal != "true" {
			t.Errorf("terminal = %q", r.Terminal)
		}
		want := []string{"g=1", "n#0.up=true", "n#0.x=0", "n#1.up=true", "n#1.x=2"}
		if !reflect.DeepEqual(r.Observe, want) {
			t.Errorf("observe = %q, want %q", r.Observe, want)
		}
	}},
	{name: "invariant_at_other_instance", ir: `
actors:
  - name: n
    count: 2
    state: [{name: x, type: "int[0..3]", durability: durable}]
actions:
  - name: Inc
    actor: n
    guard: x < 3
    effect: x = x + 1
invariants:
  - {name: Small, expr: "all(i in instances(n), x@i <= 1)"}
  - {name: Order, expr: "any(i in instances(n), x@i == 0) || count(n) == 2"}
`, events: []string{"n#0  Inc()", "n#0  Inc()"}, check: func(t *testing.T, r *semResult) {
		r.violations(t, 1)
		r.violations(t, 2, "Small")
	}},
	{name: "constants_and_count", ir: `
constants:
  Max: 2
  On: true
globals: [{name: g, type: "int[0..9]", durability: durable}]
actors: [{name: n, count: Max}]
actions:
  - name: A
    actor: n
    guard: On && g < Max * count(n)
    effect: g = g + Max
`, events: []string{"n#1  A()", "n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 2, "g", "4")
		r.enabled(t, 2)
	}},
	{name: "instances_value_and_self", ir: `
globals:
  - {name: s, type: "set<ref<n>>", durability: durable}
  - {name: all_in, type: bool, durability: durable}
actors: [{name: n, count: 3}]
actions:
  - name: Join
    actor: n
    guard: "!has(s, self)"
    effect: |
      add(s, self)
      all_in = s == instances(n)
`, events: []string{"n#2  Join()", "n#0  Join()", "n#1  Join()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 2, "s", "{n#0, n#2}", "all_in", "false")
		r.state(t, 3, "all_in", "true")
	}},
	{name: "map_delete_and_has", ir: `
types:
  K: int[0..2]
globals:
  - {name: m, type: "map<K, bool>", durability: durable}
  - {name: seen, type: "int[0..9]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: Put
    actor: n
    params: [{name: k, type: K}]
    guard: "!has(m, k) && seen == 0"
    effect: |
      m[k] = true
      m[k + 1 - 1] = !m[k]
  - name: Del
    actor: n
    params: [{name: k, type: K}]
    guard: has(m, k)
    effect: |
      delete(m, k)
      seen = seen + 1
`, events: []string{"n#0  Put(k=1)", "n#0  Del(k=1)"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "m", "{1: false}")
		r.enabled(t, 1, "n#0  Put(k=0)", "n#0  Put(k=2)", "n#0  Del(k=1)")
		r.state(t, 2, "m", "{}", "seen", "1")
		r.enabled(t, 2)
	}},
	{name: "opt_and_ref_none_handling", ir: `
globals:
  - {name: o, type: "opt<ref<n>>", durability: durable}
  - {name: r, type: "ref<n>", durability: durable}
  - {name: b, type: bool, durability: durable}
actors: [{name: n, count: 2}]
actions:
  - name: A
    actor: n
    guard: isnone(o)
    effect: |
      o = r
      r = self
      b = isnone(some(o)) && o != none && r != none
`, events: []string{"n#1  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "o", "some(none)", "r", "n#1", "b", "true")
	}},
	{name: "tail_head_seq_ops", ir: `
globals:
  - {name: q, type: "seq<int[0..3], 3>", durability: durable}
  - {name: h, type: "int[0..3]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: len(q) == 0 && h == 0
    effect: |
      q = append(q, 1)
      q = append(q, 2)
      q = append(q, 3)
      q = tail(q)
      h = head(q) + q[1] - 2
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "q", "[2, 3]", "h", "3")
	}},
	{name: "choose_seq_distinct_values_and_map_keys", ir: `
globals:
  - {name: q, type: "seq<int[0..3], 4>", durability: durable}
  - {name: m, type: "map<int[0..3], bool>", durability: durable}
  - {name: g, type: "int[0..3]", durability: durable}
  - {name: done, type: bool, durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: Fill
    actor: n
    guard: len(q) == 0
    effect: |
      q = append(q, 2)
      q = append(q, 1)
      q = append(q, 2)
      m[3] = true
      m[0] = false
  - name: FromSeq
    actor: n
    guard: len(q) > 0 && !done
    effect: |
      choose v in q {
        g = v
      }
      done = true
  - name: FromMap
    actor: n
    guard: len(m) > 0 && !done
    effect: |
      choose k in m {
        g = k
      }
      done = true
`, events: []string{"n#0  Fill()", "n#0  FromMap() choose[3]"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 1, "n#0  FromSeq() choose[2]", "n#0  FromSeq() choose[1]", "n#0  FromMap() choose[0]", "n#0  FromMap() choose[3]")
		r.state(t, 2, "g", "3")
	}},
	{name: "return_declared_fail_path", ir: `
types:
  Res: enum{ok, no}
globals: [{name: x, type: "int[0..3]", durability: durable}]
actors: [{name: n, count: 1}]
actions:
  - name: Pay
    actor: n
    params: [{name: p, type: bool}]
    returns: Res
    guard: x == 0
    effect: |
      x = 1
      if p {
        fail("refused")
      }
      return ok
`, events: []string{"n#0  Pay(p=true)"}, check: func(t *testing.T, r *semResult) {
		r.outcome(t, 1, "", "Pay.fail: refused", "")
		r.state(t, 1, "x", "1")
	}},
	{name: "invariant_checked_in_initial_state", ir: `
globals: [{name: x, type: "int[0..3]", durability: durable, init: 1}]
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: x > 0
    effect: x = x - 1
invariants:
  - {name: IsZero, expr: "x == 0"}
  - {name: Fine, expr: "x <= 1"}
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		r.violations(t, 0, "IsZero")
		r.violations(t, 1)
		r.enabled(t, 1)
	}},
	{name: "crash_restart_multi_actor_order", ir: `
actors:
  - {name: a, count: 2}
  - {name: b, count: 1}
actions:
  - name: A
    actor: a
    guard: "false"
    effect: ""
faults:
  crash_restart: {actors: [b, a], max_per_run: 3}
  partial_write: {enabled: false}
  global_crash: {enabled: true, max_per_run: 1}
  messages: {drop: false, duplicate: false, reorder: false, max_per_run: 0}
`, events: []string{"crash b#0", "crash a#1"}, check: func(t *testing.T, r *semResult) {
		r.enabled(t, 0, "crash a#0", "crash a#1", "crash b#0", "global_crash")
		r.enabled(t, 2, "crash a#0", "restart a#1", "restart b#0", "global_crash")
	}},
	{name: "nested_blocks_and_else_if", ir: `
types:
  K: int[0..3]
globals: [{name: g, type: "int[0..9]", durability: durable}]
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    params: [{name: p, type: K}]
    guard: g == 0
    effect: |
      if p == 0 {
        g = 1
      } else if p == 1 {
        g = 2
      } else {
        if p == 2 {
          g = 3
        } else {
          g = 4
        }
      }
`, events: []string{"n#0  A(p=3)"}, check: func(t *testing.T, r *semResult) {
		r.state(t, 1, "g", "4")
	}},

	// ---- short-circuit evaluation (§6.8.2) ---------------------------------
	// The right operand of && / || is evaluated only when the left does not
	// decide the result, and quantifiers stop at the first deciding element
	// in domain order, so model errors past the decision never fire.
	{name: "short_circuit_and_or_quantifiers", ir: `
types:
  D: int[0..3]
  Op: enum{and_f, or_t, all_stop, any_stop, and_t, or_f, all_reach, any_reach}
globals:
  - {name: o, type: "opt<int[0..3]>", durability: durable}
  - {name: f, type: bool, durability: durable}
  - {name: t, type: bool, durability: durable, init: true}
  - {name: r, type: "int[0..9]", durability: durable}
  - {name: b, type: bool, durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    params: [{name: op, type: Op}]
    effect: |
      r = 1
      if op == and_f {
        b = f && some(o) == 1
      }
      if op == or_t {
        b = t || some(o) == 1
      }
      if op == all_stop {
        b = all(v in D, 10 / (v - 1) > 100)
      }
      if op == any_stop {
        b = !any(v in D, 10 / (v - 1) < 0)
      }
      if op == and_t {
        b = t && some(o) == 1
      }
      if op == or_f {
        b = f || some(o) == 1
      }
      if op == all_reach {
        b = all(v in D, 10 / (v - 1) < 0)
      }
      if op == any_reach {
        b = any(v in D, 10 / (v - 1) > 100)
      }
      r = 2
`, events: []string{"n#0  A(op=and_f)", "n#0  A(op=or_t)", "n#0  A(op=all_stop)", "n#0  A(op=any_stop)",
		"n#0  A(op=and_t)", "n#0  A(op=or_f)", "n#0  A(op=all_reach)", "n#0  A(op=any_reach)"},
		check: func(t *testing.T, r *semResult) {
			// false && <error> is false; true || <error> is true.
			r.outcome(t, 1, "", "", "")
			r.state(t, 1, "b", "false", "r", "2")
			r.outcome(t, 2, "", "", "")
			r.state(t, 2, "b", "true", "r", "2")
			// all stops at v=0 (false) before v=1 divides by zero; any
			// stops at v=0 (true) likewise.
			r.outcome(t, 3, "", "", "")
			r.state(t, 3, "b", "false", "r", "2")
			r.outcome(t, 4, "", "", "")
			r.state(t, 4, "b", "false", "r", "2")
			// Controls: when the left operand or the elements before v=1 do
			// not decide the result, the error fires.
			for k := 5; k <= 8; k++ {
				want := "none"
				if k >= 7 {
					want = "div_zero"
				}
				r.outcome(t, k, want, "", "")
				r.state(t, k, "r", "1")
			}
		}},
	{name: "short_circuit_guards", ir: `
types:
  D: int[0..3]
globals:
  - {name: o, type: "opt<int[0..3]>", durability: durable}
  - {name: g, type: "int[0..3]", durability: durable}
actors: [{name: n, count: 1}]
actions:
  - name: A
    actor: n
    guard: isnone(o) || some(o) == 1
    effect: g = 1
  - name: B
    actor: n
    guard: g == 0 && !all(v in D, 10 / (v - 1) > 100)
    effect: g = 2
  - name: C
    actor: n
    guard: g == 9 && some(o) == 1
    effect: g = 3
`, events: []string{"n#0  A()"}, check: func(t *testing.T, r *semResult) {
		// A's guard never raises none (o is none), B's all stops at v=0
		// before dividing by zero at v=1, and C's && never reaches some(o):
		// no guard_error event anywhere.
		r.enabled(t, 0, "n#0  A()", "n#0  B()")
		r.state(t, 1, "g", "1")
		r.enabled(t, 1, "n#0  A()")
	}},
}

// TestSemantics generates every case, builds them into one temp module,
// runs the driver, and applies each case's checks.
func TestSemantics(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a temp module")
	}
	dir := tempModule(t)
	driver, err := os.ReadFile(filepath.Join("testdata", "semdriver.go.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var imports, entries strings.Builder
	in := map[string][]string{}
	for i, c := range semCases {
		src := "version: 1\nname: sem\n" + strings.TrimLeft(c.ir, "\n")
		if !strings.Contains(c.ir, "\nfaults:") {
			src += noFaults
		}
		tw, err := ir.Parse([]byte(src), ir.FormatYAML)
		if err != nil {
			t.Fatalf("%s: parse: %v", c.name, err)
		}
		r := generateTwin(t, tw)
		checkSource(t, c.name, r.Source)
		rel := fmt.Sprintf("cases/c%d", i)
		writePackage(t, dir, rel, r)
		fmt.Fprintf(&imports, "\tc%d \"codegentest/%s\"\n", i, rel)
		fmt.Fprintf(&entries, "\t%q: c%d.New,\n", c.name, i)
		if _, dup := in[c.name]; dup {
			t.Fatalf("duplicate case %s", c.name)
		}
		in[c.name] = append([]string{}, c.events...)
	}
	src := strings.Replace(string(driver), "//IMPORTS\n", imports.String(), 1)
	src = strings.Replace(src, "//ENTRIES\n", entries.String(), 1)
	writeFile(t, filepath.Join(dir, "cmd", "semdriver", "main.go"), []byte(src))
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	inFile := filepath.Join(dir, "events.json")
	writeFile(t, inFile, data)
	goTool(t, dir, "vet", "./...")
	out := goTool(t, dir, "run", "./cmd/semdriver", inFile)
	var results map[string]*semResult
	if err := json.Unmarshal(out, &results); err != nil {
		t.Fatalf("driver output: %v\n%s", err, out)
	}
	for _, c := range semCases {
		t.Run(c.name, func(t *testing.T) {
			r := results[c.name]
			if r == nil {
				t.Fatal("no result")
			}
			for k, s := range r.Steps {
				if s.Missing != "" {
					t.Fatalf("event %d %q not enabled; enabled: %q", k+1, s.Missing, s.Enabled)
				}
				for _, m := range s.Mutated {
					t.Errorf("state %d: Apply(%s) changed the input state", k, m)
				}
				for _, e := range s.ApplyErrors {
					t.Errorf("state %d: Apply of an enabled event failed: %s", k, e)
				}
			}
			if len(r.Steps) != len(c.events)+1 {
				t.Fatalf("driver stopped after %d steps", len(r.Steps))
			}
			c.check(t, r)
			// Events whose outcome the case did not assert must succeed, so
			// a state-only check cannot pass on an errored or failed run.
			for k := 1; k <= len(c.events); k++ {
				if s := r.Steps[k-1]; !r.checked[k] && (s.Err != "" || s.Fail != "") {
					t.Errorf("event %d (%s): unexpected err %q fail %q (assert it with outcome)", k, s.Applied, s.Err, s.Fail)
				}
			}
		})
	}
}
