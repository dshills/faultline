package twinrt

import (
	"errors"
	"math"
	"runtime"
	"strings"
	"testing"
)

func TestCheckedArithmetic(t *testing.T) {
	const maxI, minI = math.MaxInt64, math.MinInt64
	tests := []struct {
		name string
		f    func(a, b int64) (int64, string)
		a, b int64
		want int64
		kind string
	}{
		{"add", AddChecked, 2, 3, 5, ""},
		{"add max", AddChecked, maxI, 1, 0, ErrOverflow},
		{"add min", AddChecked, minI, -1, 0, ErrOverflow},
		{"add edge", AddChecked, maxI, minI, -1, ""},
		{"sub", SubChecked, 2, 5, -3, ""},
		{"sub min", SubChecked, minI, 1, 0, ErrOverflow},
		{"sub max", SubChecked, maxI, -1, 0, ErrOverflow},
		{"sub zero min", SubChecked, 0, minI, 0, ErrOverflow},
		{"mul", MulChecked, -4, 5, -20, ""},
		{"mul zero", MulChecked, 0, minI, 0, ""},
		{"mul big", MulChecked, 1 << 40, 1 << 30, 0, ErrOverflow},
		{"mul -1 min", MulChecked, -1, minI, 0, ErrOverflow},
		{"mul min -1", MulChecked, minI, -1, 0, ErrOverflow},
		{"mul edge", MulChecked, 1 << 31, 1 << 31, 1 << 62, ""},
		{"div trunc", DivChecked, -7, 2, -3, ""},
		{"div zero", DivChecked, 1, 0, 0, ErrDivZero},
		{"div min -1", DivChecked, minI, -1, 0, ErrOverflow},
		{"mod sign", ModChecked, -7, 2, -1, ""},
		{"mod neg divisor", ModChecked, 7, -2, 1, ""},
		{"mod zero", ModChecked, 1, 0, 0, ErrDivZero},
		{"mod min -1", ModChecked, minI, -1, 0, ""},
	}
	for _, tt := range tests {
		got, kind := tt.f(tt.a, tt.b)
		if got != tt.want || kind != tt.kind {
			t.Errorf("%s(%d, %d) = %d, %q; want %d, %q", tt.name, tt.a, tt.b, got, kind, tt.want, tt.kind)
		}
	}
}

// miniSpec is a hand-written ModelSpec: actor n (2 instances, crashable)
// with state v (volatile, init 1) and d (durable); a channel c from n to n
// (capacity 1); action Put(p int[0..2]) that writes d, a global g, and
// sends p to instance 0 when p == 2; action Pick choosing over an enum.
func miniSpec() *ModelSpec {
	tp := IntType(0, 2)
	te := EnumType("a", "b", "c")
	refN := RefType("n", 2)
	return &ModelSpec{
		Name:    "mini",
		Globals: []VarSpec{{Name: "g", Type: tp, Durable: true}},
		Actors: []ActorSpec{{Name: "n", Count: 2, Crash: true, State: []VarSpec{
			{Name: "v", Type: tp, Init: func(x *Exec) Value { return x.Int(tp, 1) }},
			{Name: "d", Type: tp, Durable: true},
		}}},
		Channels: []ChannelSpec{{Name: "c", From: 0, To: 0, Msg: tp, Capacity: 1, FIFO: true, Faults: true}},
		Actions: []ActionSpec{
			{Name: "Put", Actor: 0, Params: []FieldRef{{Name: "p", Type: *tp}}, Receive: -1,
				Guard: func(x *Exec) bool { return x.V[0].AsInt() == 0 },
				Effect: func(x *Exec) {
					x.Set(x.Base, x.P[0])
					x.Set(x.Base+1, x.P[0])
					x.Set(0, x.Int(tp, 1))
					if x.P[0].AsInt() == 2 {
						x.Send(0, Value{t: refN, i: 0}, x.P[0])
					}
				}},
			{Name: "Pick", Actor: 0, Receive: -1, Atomic: true,
				Guard: func(x *Exec) bool { return x.V[x.Base].AsInt() == 1 },
				Effect: func(x *Exec) {
					for _, v := range x.Choose(te, x.Type(te)) {
						x.Set(x.Base, x.Int(tp, int64(v.EnumName()[0]-'a')))
					}
				}},
		},
		Faults: FaultSpec{CrashBudget: 1, Partial: true, Drop: true, MsgBudget: 1},
	}
}

func eventStrings(es []Event) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.String()
	}
	return out
}

func TestMachineEnabledMaskAndOrder(t *testing.T) {
	m := NewMachine(miniSpec())
	s := m.Init()
	all := eventStrings(m.Enabled(s, Mask{}))
	want := []string{
		"n#0  Put(p=0)", "n#0  Put(p=1)", "n#0  Put(p=2)", "n#1  Put(p=0)", "n#1  Put(p=1)", "n#1  Put(p=2)",
		"n#0  Pick() choose[a]", "n#0  Pick() choose[b]", "n#0  Pick() choose[c]",
		"n#1  Pick() choose[a]", "n#1  Pick() choose[b]", "n#1  Pick() choose[c]",
		"crash n#0", "crash n#1",
		// Put does two durable writes (d, then g; v is volatile), so the
		// only partial cut is 1.
		"n#0  Put(p=0) [partial cut 1]", "n#0  Put(p=1) [partial cut 1]", "n#0  Put(p=2) [partial cut 1]",
		"n#1  Put(p=0) [partial cut 1]", "n#1  Put(p=1) [partial cut 1]", "n#1  Put(p=2) [partial cut 1]",
	}
	if len(all) != len(want) {
		t.Fatalf("enabled = %q", all)
	}
	for i := range want {
		if all[i] != want[i] {
			t.Fatalf("enabled[%d] = %q, want %q (all %q)", i, all[i], want[i], all)
		}
	}
	masked := eventStrings(m.Enabled(s, Mask{Actions: map[string]bool{"Pick": true}, Faults: map[string]bool{}}))
	if len(masked) != 6 || masked[0] != "n#0  Pick() choose[a]" {
		t.Errorf("masked = %q", masked)
	}
}

func TestMachineApplyAndImmutability(t *testing.T) {
	m := NewMachine(miniSpec())
	s := m.Init()
	before := m.Encode(s)
	for _, e := range m.Enabled(s, Mask{}) {
		outs, err := m.Apply(s, e)
		if err != nil || len(outs) != 1 {
			t.Fatalf("Apply(%s) = %v, %v", e, outs, err)
		}
		if string(m.Encode(s)) != string(before) {
			t.Fatalf("Apply(%s) mutated its input", e)
		}
	}
	ev := Event{Type: EventAction, Instance: InstanceRef{Actor: "n", Index: 1}, Action: "Put", Params: map[string]Value{"p": Int(IntType(0, 2), 2)}}
	outs, err := m.Apply(s, ev)
	if err != nil {
		t.Fatal(err)
	}
	n := m.Inspect(outs[0].State)
	for k, want := range map[string]string{"g": "1", "n#1.v": "2", "n#1.d": "2", "n#0.v": "1", "chan.c.n#1->n#0": "[2]", "chan.c.n#0->n#0": "[]"} {
		if got := n[k].String(); got != want {
			t.Errorf("%s = %s, want %s", k, got, want)
		}
	}
	// The channel to n#0 is now full, so Put(p=2) is blocked everywhere.
	for _, e := range m.Enabled(outs[0].State, Mask{}) {
		if e.Action == "Put" {
			t.Errorf("unexpected %s", e)
		}
	}
	part := ev
	part.Type, part.Cut = EventPartial, 1
	outs, err = m.Apply(s, part)
	if err != nil {
		t.Fatal(err)
	}
	n = m.Inspect(outs[0].State)
	if n["n#1.v"].String() != "1" || n["n#1.d"].String() != "2" || n["g"].String() != "0" || n["n#1.up"].String() != "false" || n["faults.crash_restart"].String() != "1" {
		t.Errorf("partial cut 1 state: %v", n)
	}
}

func TestMachineApplyMisuse(t *testing.T) {
	m := NewMachine(miniSpec())
	s := m.Init()
	p := func(v int64) map[string]Value { return map[string]Value{"p": Int(IntType(0, 2), v)} }
	n0 := InstanceRef{Actor: "n", Index: 0}
	bad := []Event{
		{Type: EventAction, Instance: n0, Action: "Nope"},
		{Type: EventAction, Instance: InstanceRef{Actor: "n", Index: 5}, Action: "Put", Params: p(0)},
		{Type: EventAction, Instance: n0, Action: "Put"},
		{Type: EventAction, Instance: n0, Action: "Put", Params: map[string]Value{"p": Int(IntType(0, 9), 7)}},
		{Type: EventAction, Instance: n0, Action: "Pick"},                                                                                           // missing choice
		{Type: EventAction, Instance: n0, Action: "Pick", Choices: []Value{EnumAt(EnumType("a", "b", "c"), 0), EnumAt(EnumType("a", "b", "c"), 1)}}, // extra choice
		{Type: EventGuardError, Instance: n0, Action: "Put", Params: p(0)},
		{Type: EventPartial, Instance: n0, Action: "Put", Params: p(0), Cut: 2},
		{Type: EventPartial, Instance: n0, Action: "Put", Params: p(0), Cut: 0},
		{Type: EventAction, Instance: n0, Action: "Put", Params: p(0), Cut: 1},
		{Type: EventRestart, Instance: n0},
		{Type: EventGlobalCrash},
		{Type: EventDrop, Message: &MessageRef{Channel: "c", Sender: n0, Dest: n0}},
		{Type: EventType("bogus")},
	}
	for _, e := range bad {
		if _, err := m.Apply(s, e); !errors.Is(err, ErrNotEnabled) {
			t.Errorf("Apply(%s) err = %v, want ErrNotEnabled", e, err)
		}
	}
	// A guard that is false is not enabled either.
	outs, _ := m.Apply(s, Event{Type: EventAction, Instance: n0, Action: "Put", Params: p(1)})
	if _, err := m.Apply(outs[0].State, Event{Type: EventAction, Instance: n0, Action: "Put", Params: p(1)}); !errors.Is(err, ErrNotEnabled) {
		t.Errorf("guard false: %v", err)
	}
}

func TestMachineRawChoicesFromTrace(t *testing.T) {
	m := NewMachine(miniSpec())
	schema := m.Describe()
	e, err := ParseEvent(&schema, []byte(`{"type":"action","instance":"n#1","action":"Pick","choices":["c"]}`))
	if err != nil {
		t.Fatal(err)
	}
	outs, err := m.Apply(m.Init(), e)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Inspect(outs[0].State)["n#1.v"].String(); got != "2" || outs[0].Choice[0].String() != "c" {
		t.Errorf("v = %s, choice %v", got, outs[0].Choice)
	}
	e, _ = ParseEvent(&schema, []byte(`{"type":"action","instance":"n#1","action":"Pick","choices":["zzz"]}`))
	if _, err := m.Apply(m.Init(), e); !errors.Is(err, ErrNotEnabled) {
		t.Errorf("bad raw choice: %v", err)
	}
}

func TestExecHelpersFirstErrorWins(t *testing.T) {
	m := NewMachine(miniSpec())
	s := m.Init().(*Store)
	tp := IntType(0, 2)
	seq := SeqType(tp, 1)
	x := m.exec(s.clone(), CtxEffect, "T", "test")
	if v := x.Int(tp, 1); v.AsInt() != 1 || x.Stopped() {
		t.Fatal("in-range Int failed")
	}
	full, _ := EmptySeq(seq).Append(Int(tp, 1))
	if v := x.Append(full, Int(tp, 2)); v.Len() != 1 || x.Err().Kind != ErrSeqFull {
		t.Fatalf("Append: %v %v", v, x.Err())
	}
	// Later errors and side effects are ignored.
	_ = x.Head(EmptySeq(seq))
	x.Set(0, Int(tp, 2))
	x.Fail("no")
	x.Return(Int(tp, 1))
	if x.Err().Kind != ErrSeqFull || x.V[0].AsInt() != 0 || x.failed || x.ret != nil {
		t.Errorf("side effects after stop: err %v v %v failed %v", x.Err(), x.V[0], x.failed)
	}
	checks := []struct {
		kind string
		f    func(x *Exec)
	}{
		{ErrRange, func(x *Exec) { x.Int(tp, 3) }},
		{ErrRange, func(x *Exec) { x.Rng(tp, Int(IntType(0, 9), 9)) }},
		{ErrSeqEmpty, func(x *Exec) { x.Head(EmptySeq(seq)) }},
		{ErrSeqEmpty, func(x *Exec) { x.Tail(EmptySeq(seq)) }},
		{ErrIndex, func(x *Exec) { x.Index(full, 1) }},
		{ErrIndex, func(x *Exec) { x.SeqSet(full, -1, Int(tp, 0)) }},
		{ErrNone, func(x *Exec) { x.Some(None(OptType(tp))) }},
		{ErrNoneRef, func(x *Exec) { x.At(0, 0, NoneRef(RefType("n", 2))) }},
		{ErrNoneRef, func(x *Exec) { x.Send(0, NoneRef(RefType("n", 2)), Int(tp, 0)) }},
		{ErrOverflow, func(x *Exec) { x.Neg(math.MinInt64) }},
		{ErrDivZero, func(x *Exec) { x.Div(1, 0) }},
		{ErrDivZero, func(x *Exec) { x.Mod(1, 0) }},
		{ErrOverflow, func(x *Exec) { x.Mul(math.MaxInt64, 2) }},
		{ErrOverflow, func(x *Exec) { x.Add(math.MaxInt64, 1) }},
		{ErrOverflow, func(x *Exec) { x.Sub(math.MinInt64, 1) }},
	}
	for i, c := range checks {
		x := m.exec(s.clone(), CtxEffect, "T", "test")
		c.f(x)
		if x.Err() == nil || x.Err().Kind != c.kind || x.Err().Context != CtxEffect {
			t.Errorf("check %d: err %v, want %s", i, x.Err(), c.kind)
		}
	}
}

func TestExecDomains(t *testing.T) {
	m := NewMachine(miniSpec())
	x := m.exec(m.Init().(*Store), CtxEffect, "T", "test")
	tp := IntType(0, 2)
	set := SetOf(SetType(tp), Int(tp, 2), Int(tp, 0))
	var got []int64
	for v := range x.Each(set) {
		got = append(got, v.AsInt())
	}
	mp := EmptyMap(MapType(tp, BoolType())).MapSet(Int(tp, 1), Bool(true)).MapSet(Int(tp, 0), Bool(false))
	for v := range x.Each(mp) {
		got = append(got, v.AsInt())
	}
	for v := range x.Insts(RefType("n", 2)) {
		got = append(got, v.AsInt())
	}
	sq := SeqOf(SeqType(tp, 4), Int(tp, 1), Int(tp, 1), Int(tp, 0))
	for v := range x.Distinct(x.Each(sq)) {
		got = append(got, v.AsInt())
	}
	want := []int64{0, 2, 0, 1, 0, 1, 1, 0}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if !x.All(x.Each(EmptySet(SetType(tp))), func(Value) bool { return false }) || x.Any(x.Type(tp), func(v Value) bool { return v.AsInt() > 2 }) {
		t.Error("quantifiers")
	}
	if inst := x.Instances(SetType(RefType("n", 2))); inst.String() != "{n#0, n#1}" {
		t.Errorf("instances = %s", inst)
	}
}

// bigSpec has an action with a 1,025-value int param and a 64-member enum
// choose: 65,600 events per Enabled call.
func bigSpec() *ModelSpec {
	members := make([]string, 64)
	for i := range members {
		members[i] = "m" + string(rune('a'+i/26)) + string(rune('a'+i%26))
	}
	te := EnumType(members...)
	tp := IntType(0, 1024)
	return &ModelSpec{
		Name:    "big",
		Globals: []VarSpec{{Name: "g", Type: te, Durable: true}},
		Actors:  []ActorSpec{{Name: "n", Count: 1}},
		Actions: []ActionSpec{{Name: "A", Actor: 0, Params: []FieldRef{{Name: "p", Type: *tp}}, Receive: -1,
			Effect: func(x *Exec) {
				for _, v := range x.Choose(te, x.Type(te)) {
					x.Set(0, v)
				}
			}}},
	}
}

func TestEnabledLargeBindingMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("large enumeration")
	}
	m := NewMachine(bigSpec())
	s := m.Init()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	es := m.Enabled(s, Mask{})
	runtime.ReadMemStats(&after)
	if len(es) != 1025*64 {
		t.Fatalf("got %d events", len(es))
	}
	runtime.KeepAlive(es)
	if live := int64(after.HeapInuse) - int64(before.HeapInuse); live > 64<<20 {
		t.Errorf("enabled set uses %d MiB of heap", live>>20)
	}
	if es[1].String() != "n#0  A(p=0) choose[mab]" {
		t.Errorf("second event %s", es[1])
	}
}

func TestAbortFlag(t *testing.T) {
	m := NewMachine(bigSpec())
	var f AbortFlag
	m.SetAbort(&f)
	f.Set()
	if es := m.Enabled(m.Init(), Mask{}); es != nil {
		t.Errorf("aborted Enabled returned %d events", len(es))
	}
	// Apply polls loop iterations: a 1,001 x 1,001 nested loop notices
	// the abort within 1,024 iterations.
	loops := &ModelSpec{Name: "loops", Actors: []ActorSpec{{Name: "n", Count: 1}}, Actions: []ActionSpec{{Name: "L", Receive: -1,
		Effect: func(x *Exec) {
			tp := IntType(0, 1000)
			for range x.Type(tp) {
				for range x.Type(tp) {
				}
			}
		}}}}
	lm := NewMachine(loops)
	lm.SetAbort(&f)
	_, err := lm.Apply(lm.Init(), Event{Type: EventAction, Instance: InstanceRef{Actor: "n"}, Action: "L"})
	if !errors.Is(err, ErrAborted) {
		t.Errorf("Apply err = %v, want ErrAborted", err)
	}
	f.Clear()
	if _, err := lm.Apply(lm.Init(), Event{Type: EventAction, Instance: InstanceRef{Actor: "n"}, Action: "L"}); err != nil {
		t.Errorf("after Clear: %v", err)
	}
}

func TestMachineObserveInspectSchema(t *testing.T) {
	spec := miniSpec()
	spec.Observe = []string{"g", "n.d"}
	spec.Types = map[string]*TypeRef{"P": IntType(0, 2).Named("P")}
	m := NewMachine(spec)
	s := m.Init()
	o := m.Observe(s)
	if len(o) != 5 || o["g"].String() != "0" || o["n#1.d"].String() != "0" || o["n#0.up"].String() != "true" {
		t.Errorf("observe = %v", o)
	}
	in := m.Inspect(s)
	for _, k := range []string{"g", "n#0.v", "n#1.d", "n#1.up", "chan.c.n#0->n#1", "faults.crash_restart", "faults.global_crash", "faults.messages"} {
		if _, ok := in[k]; !ok {
			t.Errorf("Inspect lacks %s", k)
		}
	}
	sc := m.Describe()
	if sc.Name != "mini" || len(sc.Actions) != 2 || sc.Actions[0].Actor != "n" || sc.Actions[1].Atomic != true || sc.Types["P"].Name != "P" ||
		len(sc.Actors) != 1 || sc.Actors[0].Count != 2 || sc.Channels[0] != "c" {
		t.Errorf("schema = %+v", sc)
	}
	if ok, err := m.Terminal(s); ok || err != nil {
		t.Errorf("absent terminal = %v, %v", ok, err)
	}
	if NewMachine(spec) == m {
		t.Error("NewMachine must return independent models")
	}
}

// TestLoopsEndOnceStopped: every domain iterator ends as soon as execution
// stops (error, fail, return), so generated loop bodies never run again
// after a stop.
func TestLoopsEndOnceStopped(t *testing.T) {
	m := NewMachine(miniSpec())
	tp := IntType(0, 9)
	set := SetOf(SetType(tp), Int(tp, 1), Int(tp, 2), Int(tp, 3))
	doms := map[string]func(x *Exec) func(func(Value) bool){
		"type":     func(x *Exec) func(func(Value) bool) { return x.Type(tp) },
		"each":     func(x *Exec) func(func(Value) bool) { return x.Each(set) },
		"insts":    func(x *Exec) func(func(Value) bool) { return x.Insts(RefType("n", 2)) },
		"distinct": func(x *Exec) func(func(Value) bool) { return x.Distinct(x.Each(set)) },
	}
	stops := map[string]func(x *Exec){
		"error":  func(x *Exec) { x.Int(tp, 99) },
		"fail":   func(x *Exec) { x.Fail("f") },
		"return": func(x *Exec) { x.Return(Int(tp, 0)) },
	}
	for dn, dom := range doms {
		for sn, stop := range stops {
			x := m.exec(m.Init().(*Store).clone(), CtxEffect, "T", "test")
			n := 0
			for range dom(x) {
				n++
				stop(x)
			}
			if n != 1 {
				t.Errorf("%s/%s: body ran %d times", dn, sn, n)
			}
			// Quantifiers stop too.
			x = m.exec(m.Init().(*Store).clone(), CtxEffect, "T", "test")
			n = 0
			x.All(dom(x), func(Value) bool { n++; stop(x); return true })
			if n != 1 {
				t.Errorf("%s/%s: all body ran %d times", dn, sn, n)
			}
		}
	}
}

// TestInitError: a model error in an initializer is surfaced, not
// explored as a placeholder state.
func TestInitError(t *testing.T) {
	tp := IntType(0, 2)
	spec := &ModelSpec{
		Name: "badinit",
		Globals: []VarSpec{
			{Name: "a", Type: tp, Durable: true, Init: func(x *Exec) Value { return x.Int(tp, 7) }},
			{Name: "b", Type: tp, Durable: true, Init: func(x *Exec) Value { return x.Rng(tp, Int(IntType(0, 9), 9)) }},
			{Name: "c", Type: tp, Durable: true, Init: func(x *Exec) Value { return x.Int(tp, 2) }},
		},
		Actors:  []ActorSpec{{Name: "n", Count: 1}},
		Actions: []ActionSpec{{Name: "A", Receive: -1, Effect: func(x *Exec) { x.Set(0, x.Int(tp, 1)) }}},
	}
	m := NewMachine(spec)
	ie := m.InitErr()
	if ie == nil || ie.Kind != ErrRange || ie.Context != CtxInit || ie.Name != "a" || !strings.Contains(ie.Detail, "globals[0].init") {
		t.Fatalf("InitErr = %+v", ie)
	}
	s := m.Init()
	// Later initializers run in a fresh Exec: c is 2, not a placeholder.
	if got := m.Inspect(s)["c"].String(); got != "2" {
		t.Errorf("c = %s", got)
	}
	vs := m.Invariants(s)
	if len(vs) != 1 || vs[0].Name != "ModelError.range" || vs[0].Kind != ViolationModelError {
		t.Errorf("Invariants = %+v", vs)
	}
	if es := m.Enabled(s, Mask{}); es == nil || len(es) != 0 {
		t.Errorf("Enabled = %v, want empty", es)
	}
	if ok, err := m.Terminal(s); !ok || err != nil {
		t.Errorf("Terminal = %v, %v", ok, err)
	}
	if _, err := m.Apply(s, Event{Type: EventAction, Instance: InstanceRef{Actor: "n"}, Action: "A"}); !errors.Is(err, ErrNotEnabled) {
		t.Errorf("Apply err = %v", err)
	}
	// A valid model has no init error.
	if NewMachine(miniSpec()).InitErr() != nil {
		t.Error("miniSpec has an init error")
	}
}

// slowSpec has an invariant and a terminal that iterate 1,001 x 1,001
// values and are false, and an action receiving from an always-empty
// channel with a 1,001 x 1,001 parameter space.
func slowSpec() *ModelSpec {
	tp := IntType(0, 1000)
	slow := func(x *Exec) bool {
		return x.All(x.Type(tp), func(Value) bool { return x.All(x.Type(tp), func(Value) bool { return true }) }) && false
	}
	return &ModelSpec{
		Name:       "slow",
		Actors:     []ActorSpec{{Name: "n", Count: 1}},
		Channels:   []ChannelSpec{{Name: "c", Msg: tp, Capacity: 1, FIFO: true}},
		Actions:    []ActionSpec{{Name: "R", Receive: 0, Params: []FieldRef{{Name: "p", Type: *tp}, {Name: "q", Type: *tp}}, Effect: func(*Exec) {}}},
		Invariants: []InvariantSpec{{Name: "Slow", Check: slow}},
		Terminal:   slow,
	}
}

// TestInterruptedEvaluations: an abort during Invariants, Terminal, or
// parameter enumeration never yields a result that looks real.
func TestInterruptedEvaluations(t *testing.T) {
	m := NewMachine(slowSpec())
	s := m.Init()
	if vs := m.Invariants(s); len(vs) != 1 || m.Interrupted() {
		t.Fatalf("uninterrupted Invariants = %v", vs)
	}
	if ok, err := m.Terminal(s); ok || err != nil || m.Interrupted() {
		t.Fatalf("uninterrupted Terminal = %v, %v", ok, err)
	}
	var f AbortFlag
	m.SetAbort(&f)
	f.Set()
	if vs := m.Invariants(s); vs != nil || !m.Interrupted() {
		t.Errorf("interrupted Invariants = %v (interrupted %v)", vs, m.Interrupted())
	}
	if ok, err := m.Terminal(s); !ok || err != nil || !m.Interrupted() {
		t.Errorf("interrupted Terminal = %v, %v (interrupted %v)", ok, err, m.Interrupted())
	}
	// Parameter bindings count toward abort polling even when no message
	// is waiting, so a huge parameter space with nothing to receive still
	// notices the abort.
	if es := m.Enabled(s, Mask{}); es != nil || !m.Interrupted() {
		t.Errorf("interrupted Enabled = %v (interrupted %v)", es, m.Interrupted())
	}
	f.Clear()
	if es := m.Enabled(s, Mask{}); es == nil || len(es) != 0 || m.Interrupted() {
		t.Errorf("Enabled after Clear = %v", es)
	}
}

// TestRestartNotMasked: restart events are produced under any fault mask
// (§8.3), consistently with Mask.FaultOn.
func TestRestartNotMasked(t *testing.T) {
	m := NewMachine(miniSpec())
	outs, err := m.Apply(m.Init(), Event{Type: EventCrash, Instance: InstanceRef{Actor: "n", Index: 1}})
	if err != nil {
		t.Fatal(err)
	}
	got := eventStrings(m.Enabled(outs[0].State, Mask{Actions: map[string]bool{}, Faults: map[string]bool{}}))
	if len(got) != 1 || got[0] != "restart n#1" {
		t.Errorf("enabled under an empty mask = %q", got)
	}
}
