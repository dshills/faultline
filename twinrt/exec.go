package twinrt

import (
	"errors"
	"fmt"
	"iter"
	"math"
	"slices"
	"strconv"
)

// This file is the execution engine of generated twins (SPEC.md §6–§8,
// §12.1). Generated code declares a ModelSpec — the layout of its state and
// one Go function per guard, effect, on_restart, invariant, and terminal —
// and New returns NewMachine(spec). The Machine implements Model,
// Inspector, and Abortable; generated functions evaluate IR code through an
// Exec, which carries the bindings of the current event and turns every
// runtime failure into a model error value (never a panic).
//
// Execution discipline. Every side effect (Set, Send, Choose, Fail, Return)
// is a no-op once execution has stopped — after a model error, fail,
// return, a capacity-blocked send, an empty choose domain, or an abort —
// and every fallible operation returns a well-typed placeholder (the zero
// value of the expected type) after recording its error. Generated code
// therefore needs no error checks between statements: the first error wins
// and nothing after it reaches the state.

// RuntimeMajor is the major version of the generated-code contract in this
// file. Generated code refuses to compile against another major version.
const RuntimeMajor = 1

// Model error contexts (ModelError.Context).
const (
	CtxGuard     = "guard"
	CtxEffect    = "effect"
	CtxOnRestart = "on_restart"
	CtxInvariant = "invariant"
	CtxTerminal  = "terminal"
	CtxInit      = "init"
)

// pollEvery is the abort-poll interval in bindings or loop iterations
// (§12.1 Cancellation).
const pollEvery = 1024

// ---------------------------------------------------------------------------
// Checked arithmetic (§6.3.2)

// AddChecked returns a+b, or kind ErrOverflow when the int64 sum overflows.
func AddChecked(a, b int64) (int64, string) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, ErrOverflow
	}
	return a + b, ""
}

// SubChecked returns a-b, or kind ErrOverflow.
func SubChecked(a, b int64) (int64, string) {
	if (b < 0 && a > math.MaxInt64+b) || (b > 0 && a < math.MinInt64+b) {
		return 0, ErrOverflow
	}
	return a - b, ""
}

// MulChecked returns a*b, or kind ErrOverflow.
func MulChecked(a, b int64) (int64, string) {
	if a == 0 || b == 0 {
		return 0, ""
	}
	if (a == -1 && b == math.MinInt64) || (b == -1 && a == math.MinInt64) {
		return 0, ErrOverflow
	}
	c := a * b
	if c/b != a {
		return 0, ErrOverflow
	}
	return c, ""
}

// DivChecked returns a/b truncated toward zero, or kind ErrDivZero /
// ErrOverflow (MinInt64 / -1).
func DivChecked(a, b int64) (int64, string) {
	if b == 0 {
		return 0, ErrDivZero
	}
	if a == math.MinInt64 && b == -1 {
		return 0, ErrOverflow
	}
	return a / b, ""
}

// ModChecked returns a%b with the sign of a, or kind ErrDivZero.
func ModChecked(a, b int64) (int64, string) {
	if b == 0 {
		return 0, ErrDivZero
	}
	if b == -1 {
		return 0, ""
	}
	return a % b, ""
}

// ---------------------------------------------------------------------------
// Model description

// VarSpec is a global or actor state variable. Init returns the initial
// value; nil means the type's zero value (§6.3.1).
type VarSpec struct {
	Name    string
	Type    *TypeRef
	Durable bool
	Init    func(x *Exec) Value
}

// ActorSpec is an actor kind. Crash reports whether the actor is listed in
// faults.crash_restart.actors.
type ActorSpec struct {
	Name      string
	Count     int
	State     []VarSpec
	OnRestart func(x *Exec) // nil when absent
	Crash     bool
}

// ChannelSpec is a channel. From and To are actor indexes; Faults reports
// whether message faults apply to it.
type ChannelSpec struct {
	Name     string
	From, To int
	Msg      *TypeRef
	Capacity int
	FIFO     bool
	Faults   bool
}

// ActionSpec is an action. Actor is an actor index and Receive a channel
// index (-1 for an ordinary action). Guard nil means true.
type ActionSpec struct {
	Name    string
	Actor   int
	Params  []FieldRef
	Receive int
	Guard   func(x *Exec) bool
	Effect  func(x *Exec)
	Atomic  bool
	Returns *TypeRef
	Refs    []string
}

// InvariantSpec is a named invariant.
type InvariantSpec struct {
	Name  string
	Refs  []string
	Check func(x *Exec) bool
}

// FaultSpec is the effective fault configuration (§6.10).
type FaultSpec struct {
	CrashBudget  int
	Partial      bool
	GlobalCrash  bool
	GlobalBudget int
	Drop         bool
	Duplicate    bool
	Reorder      bool
	MsgBudget    int
}

// ModelSpec describes a generated twin. Variables are laid out flat in
// Store.V: globals first, then for each actor (declaration order) each
// instance's state variables. Generated code indexes Store.V with that
// layout (x.Base for the executing instance; At for x@inst).
type ModelSpec struct {
	Name       string
	Globals    []VarSpec
	Actors     []ActorSpec
	Channels   []ChannelSpec
	Actions    []ActionSpec
	Invariants []InvariantSpec
	Terminal   func(x *Exec) bool // nil when absent (false)
	Faults     FaultSpec
	Observe    []string            // "global" or "actor.var"
	Types      map[string]*TypeRef // named types, for Schema.Types
}

// Fault budget counters (Store.Used).
const (
	BudgetCrash = iota
	BudgetGlobal
	BudgetMessages
)

// Store is the state of a generated model: variables, instance up flags,
// in-flight messages per (channel, sender, destination) queue, and the
// per-run fault counters (§8.1). A Store passed to the model is never
// modified; inner queue slices are copied on write.
type Store struct {
	V    []Value
	Up   []bool
	Q    [][]Value
	Used [3]int

	// initErr marks the placeholder initial state of a model whose
	// initializers raised a model error (see Machine.InitErr).
	initErr *ModelError
}

func (s *Store) clone() *Store {
	return &Store{V: slices.Clone(s.V), Up: slices.Clone(s.Up), Q: slices.Clone(s.Q), Used: s.Used, initErr: s.initErr}
}

// ---------------------------------------------------------------------------
// Machine

// Machine implements Model, Inspector, and Abortable for a ModelSpec. Each
// NewMachine call returns an independent value (its own abort flag and
// scratch caches); the spec is shared and never modified.
type Machine struct {
	spec   *ModelSpec
	abort  *AbortFlag
	polls  int
	schema Schema

	// interrupted is set when the abort flag was observed during the
	// current Enabled, Apply, Invariants, or Terminal call.
	interrupted bool
	// initErr is the first model error raised by an initializer.
	initErr *ModelError

	nvars   int
	vbase   []int // per actor: first flat variable index
	ibase   []int // per actor: first flat instance index
	qbase   []int // per channel: first queue index
	nq      int
	durable []bool
	owner   []int // flat instance owning a variable; -1 for globals
	init    []Value
	refT    []*TypeRef // per actor
	queueT  []*TypeRef // per channel, for Inspect
	budgetT [3]*TypeRef
	actIdx  map[string]int
	actorIx map[string]int
	chanIx  map[string]int
	ninst   int
}

// NewMachine returns a model executing spec.
func NewMachine(spec *ModelSpec) *Machine {
	m := &Machine{spec: spec, actIdx: map[string]int{}, actorIx: map[string]int{}, chanIx: map[string]int{}}
	for i := range spec.Globals {
		m.durable = append(m.durable, spec.Globals[i].Durable)
		m.owner = append(m.owner, -1)
	}
	m.nvars = len(spec.Globals)
	for ai := range spec.Actors {
		a := &spec.Actors[ai]
		m.actorIx[a.Name] = ai
		m.vbase = append(m.vbase, m.nvars)
		m.ibase = append(m.ibase, m.ninst)
		m.refT = append(m.refT, RefType(a.Name, a.Count))
		for i := 0; i < a.Count; i++ {
			for j := range a.State {
				m.durable = append(m.durable, a.State[j].Durable)
				m.owner = append(m.owner, m.ninst+i)
			}
		}
		m.nvars += a.Count * len(a.State)
		m.ninst += a.Count
	}
	for ci := range spec.Channels {
		c := &spec.Channels[ci]
		m.chanIx[c.Name] = ci
		m.qbase = append(m.qbase, m.nq)
		m.nq += spec.Actors[c.From].Count * spec.Actors[c.To].Count
		m.queueT = append(m.queueT, SeqType(c.Msg, c.Capacity))
	}
	f := &spec.Faults
	m.budgetT = [3]*TypeRef{IntType(0, int64(f.CrashBudget)), IntType(0, int64(f.GlobalBudget)), IntType(0, int64(f.MsgBudget))}
	for i := range spec.Actions {
		m.actIdx[spec.Actions[i].Name] = i
	}
	m.init = make([]Value, m.nvars)
	for i := range spec.Globals {
		m.init[i] = m.initValue(&spec.Globals[i], "globals["+strconv.Itoa(i)+"].init")
	}
	for ai := range spec.Actors {
		a := &spec.Actors[ai]
		for i := 0; i < a.Count; i++ {
			for j := range a.State {
				m.init[m.vbase[ai]+i*len(a.State)+j] = m.initValue(&a.State[j], "actors["+strconv.Itoa(ai)+"].state["+strconv.Itoa(j)+"].init")
			}
		}
	}
	m.schema = m.buildSchema()
	return m
}

// initValue evaluates one initializer in a fresh Exec. A model error is
// recorded in m.initErr (the first one wins) and the variable gets its
// type's zero value.
func (m *Machine) initValue(v *VarSpec, path string) Value {
	if v.Init == nil {
		return Zero(v.Type)
	}
	x := m.exec(&Store{V: m.init}, CtxInit, v.Name, path)
	val := v.Init(x)
	if x.err != nil {
		if m.initErr == nil {
			m.initErr = x.err
		}
		return Zero(v.Type)
	}
	return val
}

// InitErr returns the model error raised while evaluating the initial
// values, or nil. Initializers are IR code and can fail at run time (for
// example an out-of-range literal expression). Such a model has no valid
// initial state: Init returns a placeholder state on which Invariants
// reports one ModelError.<kind> violation (so explorers report the error
// with an empty trace), Enabled returns no events, Terminal returns true
// (no deadlock is reported on top), and Apply rejects every event.
func (m *Machine) InitErr() *ModelError { return m.initErr }

// Interrupted reports whether the most recent Enabled, Apply, Invariants,
// or Terminal call observed the abort flag. An interrupted call never
// reports a result as real: Enabled returns nil, Apply returns ErrAborted,
// Invariants returns nil, and Terminal returns (true, nil), so no
// violation can originate from an interrupted evaluation; callers discard
// the result (twinrt/explore checks the flag after every call).
func (m *Machine) Interrupted() bool { return m.interrupted }

func (m *Machine) buildSchema() Schema {
	s := Schema{Name: m.spec.Name, Observe: append([]string(nil), m.spec.Observe...), Types: map[string]TypeRef{}}
	for name, t := range m.spec.Types {
		s.Types[name] = *t
	}
	for i := range m.spec.Actors {
		s.Actors = append(s.Actors, ActorSchema{Name: m.spec.Actors[i].Name, Count: m.spec.Actors[i].Count})
	}
	for i := range m.spec.Channels {
		s.Channels = append(s.Channels, m.spec.Channels[i].Name)
	}
	for i := range m.spec.Invariants {
		s.Invariants = append(s.Invariants, m.spec.Invariants[i].Name)
	}
	for i := range m.spec.Actions {
		a := &m.spec.Actions[i]
		as := ActionSchema{Name: a.Name, Actor: m.spec.Actors[a.Actor].Name, Params: append([]FieldRef(nil), a.Params...),
			Returns: a.Returns, Atomic: a.Atomic, Refs: append([]string(nil), a.Refs...)}
		if a.Receive >= 0 {
			as.Receive = m.spec.Channels[a.Receive].Name
		}
		s.Actions = append(s.Actions, as)
	}
	return s
}

// Name implements Model.
func (m *Machine) Name() string { return m.spec.Name }

// Describe implements Model.
func (m *Machine) Describe() Schema { return m.schema }

// SetAbort implements Abortable.
func (m *Machine) SetAbort(flag *AbortFlag) { m.abort = flag }

// tick counts one unit of work and reports whether the abort flag is set
// (checked every pollEvery units).
func (m *Machine) tick() bool {
	m.polls++
	if m.polls%pollEvery == 0 && m.abort.IsSet() {
		m.interrupted = true
	}
	return m.interrupted
}

// Init implements Model: every instance up, initial values, empty channels.
func (m *Machine) Init() State {
	s := &Store{V: slices.Clone(m.init), Up: make([]bool, m.ninst), Q: make([][]Value, m.nq)}
	for i := range s.Up {
		s.Up[i] = true
	}
	s.initErr = m.initErr
	return s
}

func store(st State) *Store {
	s, _ := st.(*Store)
	return s
}

// Encode implements Model: variables, up flags, queues, fault counters.
func (m *Machine) Encode(st State) []byte {
	s := store(st)
	var e Encoder
	for _, v := range s.V {
		e.Value(v)
	}
	for _, u := range s.Up {
		e.Bool(u)
	}
	for _, q := range s.Q {
		e.Uint(uint64(len(q)))
		for _, v := range q {
			e.Value(v)
		}
	}
	for _, n := range s.Used {
		e.Int(int64(n))
	}
	return e.Bytes()
}

func (m *Machine) instName(a, i int) string {
	return m.spec.Actors[a].Name + "#" + strconv.Itoa(i)
}

// Observe implements Model (§12.2): the observe entries plus every
// instance's up flag.
func (m *Machine) Observe(st State) Observation {
	s := store(st)
	o := Observation{}
	for _, entry := range m.spec.Observe {
		actor, name := "", entry
		for k := 0; k < len(entry); k++ {
			if entry[k] == '.' {
				actor, name = entry[:k], entry[k+1:]
				break
			}
		}
		if actor == "" {
			for i := range m.spec.Globals {
				if m.spec.Globals[i].Name == name {
					o[name] = s.V[i]
				}
			}
			continue
		}
		ai, ok := m.actorIx[actor]
		if !ok {
			continue
		}
		a := &m.spec.Actors[ai]
		for j := range a.State {
			if a.State[j].Name == name {
				for i := 0; i < a.Count; i++ {
					o[m.instName(ai, i)+"."+name] = s.V[m.vbase[ai]+i*len(a.State)+j]
				}
			}
		}
	}
	m.observeUp(s, o)
	return o
}

func (m *Machine) observeUp(s *Store, o Observation) {
	for ai := range m.spec.Actors {
		for i := 0; i < m.spec.Actors[ai].Count; i++ {
			o[m.instName(ai, i)+".up"] = Bool(s.Up[m.ibase[ai]+i])
		}
	}
}

// Inspect implements Inspector: every global, every instance's state and up
// flag, every queue, and the fault counters.
func (m *Machine) Inspect(st State) Observation {
	s := store(st)
	o := Observation{}
	for i := range m.spec.Globals {
		o[m.spec.Globals[i].Name] = s.V[i]
	}
	for ai := range m.spec.Actors {
		a := &m.spec.Actors[ai]
		for i := 0; i < a.Count; i++ {
			for j := range a.State {
				o[m.instName(ai, i)+"."+a.State[j].Name] = s.V[m.vbase[ai]+i*len(a.State)+j]
			}
		}
	}
	m.observeUp(s, o)
	for ci := range m.spec.Channels {
		c := &m.spec.Channels[ci]
		nt := m.spec.Actors[c.To].Count
		for snd := 0; snd < m.spec.Actors[c.From].Count; snd++ {
			for d := 0; d < nt; d++ {
				key := "chan." + c.Name + "." + m.instName(c.From, snd) + "->" + m.instName(c.To, d)
				o[key] = SeqOf(m.queueT[ci], s.Q[m.qbase[ci]+snd*nt+d]...)
			}
		}
	}
	for k, name := range []string{"crash_restart", "global_crash", "messages"} {
		o["faults."+name] = Int(m.budgetT[k], int64(s.Used[k]))
	}
	return o
}

// Invariants implements Model. A model error while evaluating an invariant
// is reported as a ModelError.<kind> violation (§8.7).
func (m *Machine) Invariants(st State) []Violation {
	s := store(st)
	m.interrupted = false
	if s.initErr != nil {
		return []Violation{{Name: s.initErr.ViolationName(), Kind: ViolationModelError, Detail: s.initErr.Error()}}
	}
	var out []Violation
	for i := range m.spec.Invariants {
		inv := &m.spec.Invariants[i]
		x := m.exec(s, CtxInvariant, inv.Name, "invariants["+strconv.Itoa(i)+"].expr")
		ok := inv.Check(x)
		switch {
		case x.err != nil:
			out = append(out, Violation{Name: x.err.ViolationName(), Kind: ViolationModelError, Refs: inv.Refs, Detail: x.err.Error()})
		case !ok:
			out = append(out, Violation{Name: inv.Name, Kind: ViolationInvariant, Refs: inv.Refs, Detail: inv.Name + " is false"})
		}
	}
	if m.interrupted {
		return nil
	}
	return out
}

// Terminal implements Model.
func (m *Machine) Terminal(st State) (bool, *ModelError) {
	s := store(st)
	m.interrupted = false
	if s.initErr != nil {
		return true, nil
	}
	if m.spec.Terminal == nil {
		return false, nil
	}
	x := m.exec(s, CtxTerminal, "terminal", "terminal")
	ok := m.spec.Terminal(x)
	if m.interrupted {
		return true, nil
	}
	if x.err != nil {
		return false, x.err
	}
	return ok, nil
}

// ---------------------------------------------------------------------------
// Exec

// Exec is the execution context of one evaluation of IR code: an action's
// guard or effect for one binding, an on_restart, an invariant, terminal,
// or an init literal. Generated code reads variables from V (the scratch
// state; never write it directly) and performs side effects through Set,
// Send, Choose, Fail, and Return.
type Exec struct {
	V      []Value // variables (flat layout of ModelSpec)
	Base   int     // index in V of the executing instance's first state variable
	Me     Value   // self: the executing instance
	P      []Value // action parameters, declaration order
	M      Value   // the received message (receive actions)
	Sender Value   // the sender of the received message

	m     *Machine
	st    *Store
	ctx   string
	name  string
	path  string
	actor int // executing actor (-1 when none)
	self  int // executing instance index within its actor

	stop    bool
	err     *ModelError
	failed  bool
	failMsg string
	ret     *Value
	blocked bool
	aborted bool
	dead    bool // empty choose domain, or a choice that does not apply

	durable int    // durable writes executed (§6.8.3)
	cut     int    // partial cut k (0 = none)
	snap    *Store // state right after durable write cut

	// Choice cursor (§8.2). In enumeration mode the k-th choose takes index
	// pick[k] (0 beyond the prefix) and records its domain size; in apply
	// mode it takes the event's k-th choice.
	apply bool
	ev    *Event
	pick  []int
	idx   []int
	sizes []int
	vals  []Value
}

func (m *Machine) exec(s *Store, ctx, name, path string) *Exec {
	return &Exec{V: s.V, m: m, st: s, ctx: ctx, name: name, path: path, actor: -1}
}

// bindInstance makes instance i of actor a the executing instance.
func (x *Exec) bindInstance(a, i int) {
	x.actor, x.self = a, i
	x.Base = x.m.vbase[a] + i*len(x.m.spec.Actors[a].State)
	x.Me = Value{t: x.m.refT[a], i: int64(i)}
}

// Stopped reports whether execution has stopped (error, fail, return,
// blocked send, dead choice, or abort).
func (x *Exec) Stopped() bool { return x.stop }

// Err returns the model error raised so far, or nil.
func (x *Exec) Err() *ModelError { return x.err }

func (x *Exec) raise(kind, detail string) {
	if x.stop {
		return
	}
	x.err = &ModelError{Kind: kind, Context: x.ctx, Name: x.name, Detail: x.path + ": " + detail}
	x.stop = true
}

// poll counts one loop iteration; it reports false when the loop must end
// because execution stopped or the abort flag is set.
func (x *Exec) poll() bool {
	if x.stop {
		return false
	}
	if x.m.tick() {
		x.aborted, x.stop = true, true
		return false
	}
	return true
}

// Arithmetic.

func (x *Exec) arith(r int64, kind string, op string, a, b int64) int64 {
	if kind != "" {
		x.raise(kind, fmt.Sprintf("%d %s %d", a, op, b))
	}
	return r
}

// Add returns a+b (model error overflow).
func (x *Exec) Add(a, b int64) int64 { r, k := AddChecked(a, b); return x.arith(r, k, "+", a, b) }

// Sub returns a-b (model error overflow).
func (x *Exec) Sub(a, b int64) int64 { r, k := SubChecked(a, b); return x.arith(r, k, "-", a, b) }

// Mul returns a*b (model error overflow).
func (x *Exec) Mul(a, b int64) int64 { r, k := MulChecked(a, b); return x.arith(r, k, "*", a, b) }

// Div returns a/b (model errors div_zero, overflow).
func (x *Exec) Div(a, b int64) int64 { r, k := DivChecked(a, b); return x.arith(r, k, "/", a, b) }

// Mod returns a%b (model error div_zero).
func (x *Exec) Mod(a, b int64) int64 { r, k := ModChecked(a, b); return x.arith(r, k, "%", a, b) }

// Neg returns -a (model error overflow).
func (x *Exec) Neg(a int64) int64 { r, k := SubChecked(0, a); return x.arith(r, k, "-", 0, a) }

// Int stores n into int type t: model error range when n is outside
// [t.Lo, t.Hi] (§6.3.2).
func (x *Exec) Int(t *TypeRef, n int64) Value {
	if n < t.Lo || n > t.Hi {
		x.raise(ErrRange, fmt.Sprintf("value %d is outside %s", n, t))
		return Zero(t)
	}
	return Value{t: t, i: n}
}

// Rng stores the int value v into int type t (range-checked like Int).
func (x *Exec) Rng(t *TypeRef, v Value) Value { return x.Int(t, v.i) }

// Index returns sequence element i (model error index).
func (x *Exec) Index(seq Value, i int64) Value {
	if e, ok := seq.At(i); ok {
		return e
	}
	x.raise(ErrIndex, fmt.Sprintf("index %d out of range for a sequence of length %d", i, len(seq.s)))
	return Zero(seq.t.Elem)
}

// SeqSet returns seq with element i replaced (model error index).
func (x *Exec) SeqSet(seq Value, i int64, e Value) Value {
	if r, ok := seq.WithAt(i, e); ok {
		return r
	}
	x.raise(ErrIndex, fmt.Sprintf("index %d out of range for a sequence of length %d", i, len(seq.s)))
	return seq
}

// Head returns the first element of seq (model error seq_empty).
func (x *Exec) Head(seq Value) Value {
	if e, ok := seq.Head(); ok {
		return e
	}
	x.raise(ErrSeqEmpty, "head of an empty sequence")
	return Zero(seq.t.Elem)
}

// Tail returns seq without its first element (model error seq_empty).
func (x *Exec) Tail(seq Value) Value {
	if r, ok := seq.Tail(); ok {
		return r
	}
	x.raise(ErrSeqEmpty, "tail of an empty sequence")
	return seq
}

// Append returns seq with e appended (model error seq_full).
func (x *Exec) Append(seq, e Value) Value {
	if r, ok := seq.Append(e); ok {
		return r
	}
	x.raise(ErrSeqFull, fmt.Sprintf("append to a full sequence (max %d)", seq.t.MaxLen))
	return seq
}

// Some returns the element of an option (model error none).
func (x *Exec) Some(opt Value) Value {
	if e, ok := opt.Unwrap(); ok {
		return e
	}
	x.raise(ErrNone, "some(none)")
	return Zero(opt.t.Elem)
}

// At returns the index in V of state variable j of actor a on instance
// ref (x@inst); model error none_ref when ref is none.
func (x *Exec) At(a, j int, ref Value) int {
	i := ref.i
	if i < 0 || int(i) >= x.m.spec.Actors[a].Count {
		x.raise(ErrNoneRef, "x@inst with inst = none")
		i = 0
	}
	return x.m.vbase[a] + int(i)*len(x.m.spec.Actors[a].State) + j
}

// Instances returns instances(actor) as a value of set type t (t.Elem is
// the actor's ref type).
func (x *Exec) Instances(t *TypeRef) Value {
	s := make([]Value, t.Elem.count)
	for i := range s {
		s[i] = Value{t: t.Elem, i: int64(i)}
	}
	if len(s) == 0 {
		s = nil
	}
	return Value{t: t, s: s}
}

// Domains (§6.3.3). Collections are immutable values, so iterating one
// iterates its snapshot at loop entry (§6.8.2).

// Type iterates every value of type t in value order.
func (x *Exec) Type(t *TypeRef) iter.Seq[Value] {
	return func(yield func(Value) bool) {
		for v := range Domain(t) {
			if !x.poll() || !yield(v) {
				return
			}
		}
	}
}

// Each iterates a set's elements, a map's keys, or a sequence's elements.
func (x *Exec) Each(coll Value) iter.Seq[Value] {
	step := 1
	if coll.t != nil && coll.t.Kind == KindMap {
		step = 2
	}
	return func(yield func(Value) bool) {
		for k := 0; k < len(coll.s); k += step {
			if !x.poll() || !yield(coll.s[k]) {
				return
			}
		}
	}
}

// Distinct iterates dom skipping values equal to an earlier one. Generated
// code uses it for choose over a sequence, whose elements may repeat: the
// enabled set holds one event per distinct binding vector (§8.2).
func (x *Exec) Distinct(dom iter.Seq[Value]) iter.Seq[Value] {
	return func(yield func(Value) bool) {
		var seen []Value
		for v := range dom {
			if slices.ContainsFunc(seen, func(s Value) bool { return Equal(s, v) }) {
				continue
			}
			seen = append(seen, v)
			if !yield(v) {
				return
			}
		}
	}
}

// Insts iterates instances(actor) for the actor's ref type t.
func (x *Exec) Insts(t *TypeRef) iter.Seq[Value] {
	return func(yield func(Value) bool) {
		for i := 0; i < t.count; i++ {
			if !x.poll() || !yield(Value{t: t, i: int64(i)}) {
				return
			}
		}
	}
}

// All evaluates all(v in dom, f(v)).
func (x *Exec) All(dom iter.Seq[Value], f func(Value) bool) bool {
	for v := range dom {
		if !f(v) {
			return false
		}
	}
	return true
}

// Any evaluates any(v in dom, f(v)).
func (x *Exec) Any(dom iter.Seq[Value], f func(Value) bool) bool {
	for v := range dom {
		if f(v) {
			return true
		}
	}
	return false
}

// Side effects.

// Set writes variable i (a durable write when the variable is durable,
// §6.8.3).
func (x *Exec) Set(i int, v Value) {
	if x.stop {
		return
	}
	x.V[i] = v
	if x.m.durable[i] {
		x.durable++
		if x.durable == x.cut {
			x.snap = x.st.clone()
		}
	}
}

// inflight returns the number of messages in flight to instance d of
// channel c's destination actor.
func (m *Machine) inflight(s *Store, c, d int) int {
	ch := &m.spec.Channels[c]
	nt := m.spec.Actors[ch.To].Count
	n := 0
	for snd := 0; snd < m.spec.Actors[ch.From].Count; snd++ {
		n += len(s.Q[m.qbase[c]+snd*nt+d])
	}
	return n
}

// Send appends msg to the (self, dest) queue of channel c. A send to a
// destination at capacity blocks the event (§6.7); a none destination is
// model error none_ref.
func (x *Exec) Send(c int, dest, msg Value) {
	if x.stop {
		return
	}
	if dest.i < 0 {
		x.raise(ErrNoneRef, "send to none")
		return
	}
	ch := &x.m.spec.Channels[c]
	d := int(dest.i)
	if x.m.inflight(x.st, c, d) >= ch.Capacity {
		x.blocked, x.stop = true, true
		return
	}
	q := x.m.qbase[c] + x.self*x.m.spec.Actors[ch.To].Count + d
	x.st.Q[q] = append(slices.Clip(x.st.Q[q]), msg)
}

// Choose binds one value of dom (§8.2); elem is the domain's element type.
// It returns a one-element slice with the chosen value, or nil when the
// domain is empty (no event exists on this path) or execution stopped.
// Generated code ranges over the result.
func (x *Exec) Choose(elem *TypeRef, dom iter.Seq[Value]) []Value {
	if x.stop {
		return nil
	}
	k := len(x.vals)
	if x.apply {
		want, ok := x.ev.ChoiceAt(k, elem)
		found := false
		if ok {
			for v := range dom {
				if Equal(v, want) {
					want, found = v, true
					break
				}
			}
		}
		if x.stop {
			return nil
		}
		if !found {
			x.dead, x.stop = true, true
			return nil
		}
		x.vals = append(x.vals, want)
		return []Value{want}
	}
	want := 0
	if k < len(x.pick) {
		want = x.pick[k]
	}
	n := 0
	var got Value
	for v := range dom {
		if n == want {
			got = v
		}
		n++
	}
	if x.stop {
		return nil
	}
	if want >= n {
		x.dead, x.stop = true, true
		return nil
	}
	x.idx = append(x.idx, want)
	x.sizes = append(x.sizes, n)
	x.vals = append(x.vals, got)
	return []Value{got}
}

// Fail executes fail(msg): execution stops with a fail violation (§6.8.2).
func (x *Exec) Fail(msg string) {
	if x.stop {
		return
	}
	x.failed, x.failMsg, x.stop = true, msg, true
}

// Return sets the action's result and stops execution.
func (x *Exec) Return(v Value) {
	if x.stop {
		return
	}
	x.ret, x.stop = &v, true
}

// ---------------------------------------------------------------------------
// Enabled

type binding struct {
	params []Value
	msg    *MessageRef
	mv     Value
	sender Value
	queue  int
	pos    int
}

// bindings calls f for every (params, message) binding of action ai on
// instance inst of the pre-state, in canonical order; f returns false to
// stop. It returns false if stopped.
func (m *Machine) bindings(s *Store, ai, inst int, f func(b *binding) bool) bool {
	a := &m.spec.Actions[ai]
	params := make([]Value, len(a.Params))
	var rec func(k int) bool
	rec = func(k int) bool {
		if k < len(a.Params) {
			for v := range Domain(&a.Params[k].Type) {
				params[k] = v
				if !rec(k + 1) {
					return false
				}
			}
			return true
		}
		if m.tick() {
			return false // every parameter binding counts, even with no message
		}
		if a.Receive < 0 {
			return f(&binding{params: slices.Clone(params), queue: -1})
		}
		c := &m.spec.Channels[a.Receive]
		nt := m.spec.Actors[c.To].Count
		for snd := 0; snd < m.spec.Actors[c.From].Count; snd++ {
			qi := m.qbase[a.Receive] + snd*nt + inst
			q := s.Q[qi]
			for pos := range q {
				if c.FIFO && pos > 0 {
					break
				}
				b := &binding{
					params: slices.Clone(params), mv: q[pos], sender: Value{t: m.refT[c.From], i: int64(snd)}, queue: qi, pos: pos,
					msg: &MessageRef{Channel: c.Name, Sender: InstanceRef{Actor: m.spec.Actors[c.From].Name, Index: snd},
						Dest: InstanceRef{Actor: m.spec.Actors[c.To].Name, Index: inst}, Position: pos},
				}
				if !f(b) {
					return false
				}
			}
		}
		return true
	}
	return rec(0)
}

func (m *Machine) bindExec(x *Exec, ai, inst int, b *binding) {
	x.bindInstance(m.spec.Actions[ai].Actor, inst)
	x.P, x.M, x.Sender = b.params, b.mv, b.sender
}

func (m *Machine) actionPath(ai int, part string) string {
	return "actions[" + strconv.Itoa(ai) + "]." + part
}

// guard evaluates action ai's guard for a binding on s.
func (m *Machine) guard(s *Store, ai, inst int, b *binding) (bool, *Exec) {
	a := &m.spec.Actions[ai]
	x := m.exec(s, CtxGuard, a.Name, m.actionPath(ai, "guard"))
	m.bindExec(x, ai, inst, b)
	if a.Guard == nil {
		return true, x
	}
	ok := a.Guard(x)
	return ok && !x.stop, x
}

// runEffect executes action ai's effect for a binding on a scratch copy of
// s, with the receive removed first (§6.8.1).
func (m *Machine) runEffect(s *Store, ai, inst int, b *binding, setup func(x *Exec)) *Exec {
	a := &m.spec.Actions[ai]
	sc := s.clone()
	if b.queue >= 0 {
		q := sc.Q[b.queue]
		nq := make([]Value, 0, len(q)-1)
		nq = append(append(nq, q[:b.pos]...), q[b.pos+1:]...)
		sc.Q[b.queue] = nq
	}
	x := m.exec(sc, CtxEffect, a.Name, m.actionPath(ai, "effect"))
	m.bindExec(x, ai, inst, b)
	setup(x)
	a.Effect(x)
	return x
}

// runRestart executes on_restart of instance inst of actor ai on a scratch
// copy of s with the instance marked up.
func (m *Machine) runRestart(s *Store, ai, inst int, setup func(x *Exec)) *Exec {
	a := &m.spec.Actors[ai]
	sc := s.clone()
	sc.Up[m.ibase[ai]+inst] = true
	x := m.exec(sc, CtxOnRestart, a.Name, "actors["+strconv.Itoa(ai)+"].on_restart")
	x.bindInstance(ai, inst)
	setup(x)
	if a.OnRestart != nil {
		a.OnRestart(x)
	}
	return x
}

// enumChoices runs run once per choice vector, depth-first in lexicographic
// value order (§8.2), calling f with each finished execution. It returns
// false if aborted.
func enumChoices(run func(pick []int) *Exec, f func(x *Exec)) bool {
	var pick []int
	for {
		x := run(pick)
		if x.aborted {
			return false
		}
		f(x)
		j := len(x.sizes) - 1
		for j >= 0 && x.idx[j]+1 >= x.sizes[j] {
			j--
		}
		if j < 0 {
			return true
		}
		pick = append(slices.Clone(x.idx[:j]), x.idx[j]+1)
	}
}

func (m *Machine) inst(a, i int) InstanceRef {
	return InstanceRef{Actor: m.spec.Actors[a].Name, Index: i}
}

func (m *Machine) partialOK(a *ActionSpec, s *Store) bool {
	return m.spec.Faults.Partial && !a.Atomic && m.spec.Actors[a.Actor].Crash && s.Used[BudgetCrash] < m.spec.Faults.CrashBudget
}

func paramMap(a *ActionSpec, params []Value) map[string]Value {
	if len(params) == 0 {
		return nil
	}
	pm := make(map[string]Value, len(params))
	for k, v := range params {
		pm[a.Params[k].Name] = v
	}
	return pm
}

// Enabled implements Model (§8.1, §6.3.3 canonical order, §12.1
// guard-error convention). The mask is honored, but guards are evaluated
// for every candidate before it is applied.
func (m *Machine) Enabled(st State, mask Mask) []Event {
	s := store(st)
	m.interrupted = false
	if s.initErr != nil {
		return []Event{}
	}
	var out, partials []Event
	var ge *Event
	aborted := false
	for ai := range m.spec.Actions {
		a := &m.spec.Actions[ai]
		on := mask.ActionOn(a.Name)
		part := on && mask.FaultOn(EventPartial) && m.partialOK(a, s)
		for inst := 0; inst < m.spec.Actors[a.Actor].Count; inst++ {
			if !s.Up[m.ibase[a.Actor]+inst] {
				continue // down instances perform no actions
			}
			ok := m.bindings(s, ai, inst, func(b *binding) bool {
				if m.tick() {
					aborted = true
					return false
				}
				base := Event{Type: EventAction, Instance: m.inst(a.Actor, inst), Action: a.Name, Params: paramMap(a, b.params), Message: b.msg}
				enabled, gx := m.guard(s, ai, inst, b)
				switch {
				case gx.aborted:
					aborted = true
					return false
				case gx.err != nil:
					base.Type = EventGuardError
					ge = &base
					return false
				case !enabled || (!on && !part):
					return true
				}
				done := enumChoices(func(pick []int) *Exec {
					return m.runEffect(s, ai, inst, b, func(x *Exec) { x.pick = pick })
				}, func(x *Exec) {
					if x.dead || x.blocked {
						return
					}
					ev := base
					ev.Choices = slices.Clone(x.vals)
					if on {
						out = append(out, ev)
					}
					if part {
						for k := 1; k < x.durable; k++ {
							pe := ev
							pe.Type, pe.Cut = EventPartial, k
							partials = append(partials, pe)
						}
					}
				})
				if !done {
					aborted = true
				}
				return done
			})
			if !ok {
				break
			}
		}
		if aborted || ge != nil {
			break
		}
	}
	switch {
	case aborted || m.interrupted:
		return nil
	case ge != nil:
		return []Event{*ge}
	}
	out = m.faultEvents(s, mask, out)
	if out == nil || m.interrupted {
		return nil
	}
	slices.SortStableFunc(partials, func(a, b Event) int { return CompareEvents(&m.schema, a, b) })
	// Insert partials after crash and restart events.
	k := len(out)
	for k > 0 && eventRank(out[k-1].Type) > eventRank(EventPartial) {
		k--
	}
	if len(partials) > 0 {
		out = slices.Insert(out, k, partials...)
	}
	return out
}

// faultEvents appends crash, restart, global_crash, and message fault
// events in canonical order. It returns nil if aborted.
func (m *Machine) faultEvents(s *Store, mask Mask, out []Event) []Event {
	f := &m.spec.Faults
	if mask.FaultOn(EventCrash) && s.Used[BudgetCrash] < f.CrashBudget {
		for ai := range m.spec.Actors {
			if !m.spec.Actors[ai].Crash {
				continue
			}
			for i := 0; i < m.spec.Actors[ai].Count; i++ {
				if s.Up[m.ibase[ai]+i] {
					out = append(out, Event{Type: EventCrash, Instance: m.inst(ai, i)})
				}
			}
		}
	}
	for ai := range m.spec.Actors {
		for i := 0; i < m.spec.Actors[ai].Count; i++ {
			// FaultOn(EventRestart) is always true (§8.3: restart is never
			// masked, or a crashed instance could never come back); it is
			// asked for consistency with the other fault kinds.
			if s.Up[m.ibase[ai]+i] || !mask.FaultOn(EventRestart) {
				continue
			}
			ok := enumChoices(func(pick []int) *Exec {
				return m.runRestart(s, ai, i, func(x *Exec) { x.pick = pick })
			}, func(x *Exec) {
				if !x.dead && !x.blocked {
					out = append(out, Event{Type: EventRestart, Instance: m.inst(ai, i), Choices: slices.Clone(x.vals)})
				}
			})
			if !ok {
				return nil
			}
		}
	}
	if f.GlobalCrash && mask.FaultOn(EventGlobalCrash) && s.Used[BudgetGlobal] < f.GlobalBudget {
		out = append(out, Event{Type: EventGlobalCrash})
	}
	if s.Used[BudgetMessages] >= f.MsgBudget {
		return nonNil(out)
	}
	for _, kind := range []EventType{EventDrop, EventDuplicate, EventReorder} {
		if !mask.FaultOn(kind) || (kind == EventDrop && !f.Drop) || (kind == EventDuplicate && !f.Duplicate) || (kind == EventReorder && !f.Reorder) {
			continue
		}
		m.eachMessage(s, func(ci, snd, d, pos int) {
			c := &m.spec.Channels[ci]
			if (kind == EventDuplicate && m.inflight(s, ci, d) >= c.Capacity) || (kind == EventReorder && (!c.FIFO || pos == 0)) {
				return
			}
			out = append(out, Event{Type: kind, Message: m.msgRef(ci, snd, d, pos)})
		})
	}
	return nonNil(out)
}

func nonNil(out []Event) []Event {
	if out == nil {
		return []Event{}
	}
	return out
}

// eachMessage calls f for every in-flight message of a channel subject to
// message faults, in (channel, sender, dest, position) order.
func (m *Machine) eachMessage(s *Store, f func(ci, snd, d, pos int)) {
	for ci := range m.spec.Channels {
		c := &m.spec.Channels[ci]
		if !c.Faults {
			continue
		}
		nt := m.spec.Actors[c.To].Count
		for snd := 0; snd < m.spec.Actors[c.From].Count; snd++ {
			for d := 0; d < nt; d++ {
				for pos := range s.Q[m.qbase[ci]+snd*nt+d] {
					f(ci, snd, d, pos)
				}
			}
		}
	}
}

func (m *Machine) msgRef(ci, snd, d, pos int) *MessageRef {
	c := &m.spec.Channels[ci]
	return &MessageRef{Channel: c.Name, Sender: m.inst(c.From, snd), Dest: m.inst(c.To, d), Position: pos}
}

// ---------------------------------------------------------------------------
// Apply

// ErrNotEnabled is wrapped by Apply errors for malformed events or events
// not enabled in the given state (§12.1).
var ErrNotEnabled = errors.New("twinrt: event not enabled")

func notEnabled(e Event, why string) error {
	return fmt.Errorf("%w: %s (%s)", ErrNotEnabled, e.String(), why)
}

// resolveInst returns the actor index and instance index of r.
func (m *Machine) resolveInst(r InstanceRef) (int, int, bool) {
	ai, ok := m.actorIx[r.Actor]
	if !ok || r.Index < 0 || r.Index >= m.spec.Actors[ai].Count {
		return 0, 0, false
	}
	return ai, r.Index, true
}

// resolveMsg returns the channel index, queue index, sender, and
// destination of a message reference that exists in s.
func (m *Machine) resolveMsg(s *Store, r *MessageRef) (ci, qi, snd, d int, ok bool) {
	if r == nil {
		return 0, 0, 0, 0, false
	}
	ci, ok = m.chanIx[r.Channel]
	if !ok {
		return 0, 0, 0, 0, false
	}
	c := &m.spec.Channels[ci]
	sa, snd, ok1 := m.resolveInst(r.Sender)
	da, d, ok2 := m.resolveInst(r.Dest)
	if !ok1 || !ok2 || sa != c.From || da != c.To {
		return 0, 0, 0, 0, false
	}
	qi = m.qbase[ci] + snd*m.spec.Actors[c.To].Count + d
	if r.Position < 0 || r.Position >= len(s.Q[qi]) {
		return 0, 0, 0, 0, false
	}
	return ci, qi, snd, d, true
}

// actionBinding reconstructs and validates the binding of an action-like
// event.
func (m *Machine) actionBinding(s *Store, e Event) (int, int, *binding, error) {
	ai, ok := m.actIdx[e.Action]
	if !ok {
		return 0, 0, nil, notEnabled(e, "unknown action")
	}
	a := &m.spec.Actions[ai]
	actor, inst, ok := m.resolveInst(e.Instance)
	if !ok || actor != a.Actor {
		return 0, 0, nil, notEnabled(e, "bad instance")
	}
	if !s.Up[m.ibase[actor]+inst] {
		return 0, 0, nil, notEnabled(e, "instance down")
	}
	if len(e.Params) != len(a.Params) {
		return 0, 0, nil, notEnabled(e, "wrong params")
	}
	b := &binding{params: make([]Value, len(a.Params)), queue: -1, msg: e.Message}
	for k := range a.Params {
		v, ok := e.Params[a.Params[k].Name]
		if !ok || !Conforms(v, &a.Params[k].Type) {
			return 0, 0, nil, notEnabled(e, "bad param "+a.Params[k].Name)
		}
		b.params[k] = v
	}
	switch {
	case a.Receive < 0 && e.Message != nil:
		return 0, 0, nil, notEnabled(e, "unexpected message")
	case a.Receive >= 0:
		ci, qi, snd, d, ok := m.resolveMsg(s, e.Message)
		c := &m.spec.Channels[a.Receive]
		if !ok || ci != a.Receive || d != inst || (c.FIFO && e.Message.Position != 0) {
			return 0, 0, nil, notEnabled(e, "message not deliverable")
		}
		b.queue, b.pos = qi, e.Message.Position
		b.mv, b.sender = s.Q[qi][b.pos], Value{t: m.refT[c.From], i: int64(snd)}
	}
	return ai, inst, b, nil
}

// Apply implements Model. It returns exactly one outcome; its error is
// reserved for events that are malformed or not enabled in s, and for
// ErrAborted (§12.1).
func (m *Machine) Apply(st State, e Event) ([]Outcome, error) {
	s := store(st)
	if s == nil {
		return nil, errors.New("twinrt: Apply on a foreign state")
	}
	m.interrupted = false
	if s.initErr != nil {
		return nil, notEnabled(e, "the initial state is invalid: "+s.initErr.Error())
	}
	o, err := m.apply(s, e)
	if m.interrupted {
		return nil, ErrAborted
	}
	if err != nil {
		return nil, err
	}
	return []Outcome{o}, nil
}

func (m *Machine) apply(s *Store, e Event) (Outcome, error) {
	switch e.Type {
	case EventAction, EventPartial, EventGuardError:
		return m.applyAction(s, e)
	case EventCrash:
		ai, inst, ok := m.resolveInst(e.Instance)
		if !ok || !m.spec.Actors[ai].Crash || !s.Up[m.ibase[ai]+inst] || s.Used[BudgetCrash] >= m.spec.Faults.CrashBudget {
			return Outcome{}, notEnabled(e, "crash not enabled")
		}
		n := s.clone()
		n.Used[BudgetCrash]++
		m.crash(n, m.ibase[ai]+inst)
		return Outcome{State: n}, nil
	case EventRestart:
		ai, inst, ok := m.resolveInst(e.Instance)
		if !ok || s.Up[m.ibase[ai]+inst] {
			return Outcome{}, notEnabled(e, "instance is up")
		}
		x := m.runRestart(s, ai, inst, func(x *Exec) { x.apply, x.ev = true, &e })
		if err := m.checkRun(x, e); err != nil {
			return Outcome{}, err
		}
		o := Outcome{State: x.st, Choice: x.vals, Err: x.err}
		if x.failed {
			o.Fail = &Violation{Name: m.spec.Actors[ai].Name + ".on_restart.fail", Kind: ViolationFail, Detail: x.failMsg}
		}
		return o, nil
	case EventGlobalCrash:
		if !m.spec.Faults.GlobalCrash || s.Used[BudgetGlobal] >= m.spec.Faults.GlobalBudget {
			return Outcome{}, notEnabled(e, "global_crash not enabled")
		}
		n := s.clone()
		n.Used[BudgetGlobal]++
		for g := 0; g < m.ninst; g++ {
			m.crash(n, g)
		}
		for i := range m.spec.Globals {
			if !m.durable[i] {
				n.V[i] = m.init[i]
			}
		}
		return Outcome{State: n}, nil
	case EventDrop, EventDuplicate, EventReorder:
		return m.applyMessageFault(s, e)
	}
	return Outcome{}, notEnabled(e, "unknown event type")
}

// checkRun turns an execution that did not follow the event into an error.
func (m *Machine) checkRun(x *Exec, e Event) error {
	switch {
	case x.aborted:
		return ErrAborted
	case x.dead:
		return notEnabled(e, "choices do not apply")
	case x.blocked:
		return notEnabled(e, "channel at capacity")
	case len(x.vals) != e.NumChoices():
		return notEnabled(e, "wrong number of choices")
	}
	return nil
}

func (m *Machine) applyAction(s *Store, e Event) (Outcome, error) {
	ai, inst, b, err := m.actionBinding(s, e)
	if err != nil {
		return Outcome{}, err
	}
	a := &m.spec.Actions[ai]
	enabled, gx := m.guard(s, ai, inst, b)
	switch {
	case gx.aborted:
		return Outcome{}, ErrAborted
	case e.Type == EventGuardError && gx.err != nil:
		return Outcome{State: s, Err: gx.err}, nil
	case e.Type == EventGuardError:
		return Outcome{}, notEnabled(e, "guard does not fail")
	case !enabled:
		return Outcome{}, notEnabled(e, "guard is false")
	}
	cut := 0
	if e.Type == EventPartial {
		if !m.partialOK(a, s) || e.Cut < 1 {
			return Outcome{}, notEnabled(e, "partial fault not enabled")
		}
		cut = e.Cut
	} else if e.Cut != 0 {
		return Outcome{}, notEnabled(e, "cut on a non-partial event")
	}
	x := m.runEffect(s, ai, inst, b, func(x *Exec) { x.apply, x.ev, x.cut = true, &e, cut })
	if err := m.checkRun(x, e); err != nil {
		return Outcome{}, err
	}
	if e.Type == EventPartial {
		if x.durable <= cut || x.snap == nil {
			return Outcome{}, notEnabled(e, "cut beyond the effect's durable writes")
		}
		n := x.snap
		n.Used[BudgetCrash]++
		m.crash(n, m.ibase[a.Actor]+inst)
		return Outcome{State: n, Choice: x.vals}, nil
	}
	o := Outcome{State: x.st, Choice: x.vals, Err: x.err}
	if x.failed {
		o.Fail = &Violation{Name: a.Name + ".fail", Kind: ViolationFail, Refs: a.Refs, Detail: x.failMsg}
	}
	if x.ret != nil && x.err == nil && !x.failed {
		o.Return = x.ret
	}
	return o, nil
}

// crash marks flat instance g down and resets its volatile state to the
// initial values (§6.10).
func (m *Machine) crash(n *Store, g int) {
	n.Up[g] = false
	for i, owner := range m.owner {
		if owner == g && !m.durable[i] {
			n.V[i] = m.init[i]
		}
	}
}

func (m *Machine) applyMessageFault(s *Store, e Event) (Outcome, error) {
	ci, qi, _, d, ok := m.resolveMsg(s, e.Message)
	f := &m.spec.Faults
	if !ok || !e.Instance.IsNone() || !m.spec.Channels[ci].Faults || s.Used[BudgetMessages] >= f.MsgBudget {
		return Outcome{}, notEnabled(e, "message fault not enabled")
	}
	c := &m.spec.Channels[ci]
	pos := e.Message.Position
	q := s.Q[qi]
	var nq []Value
	switch e.Type {
	case EventDrop:
		if !f.Drop {
			return Outcome{}, notEnabled(e, "drop disabled")
		}
		nq = append(append(make([]Value, 0, len(q)-1), q[:pos]...), q[pos+1:]...)
	case EventDuplicate:
		if !f.Duplicate || m.inflight(s, ci, d) >= c.Capacity {
			return Outcome{}, notEnabled(e, "duplicate not enabled")
		}
		nq = append(slices.Clip(q), q[pos])
	default:
		if !f.Reorder || !c.FIFO || pos == 0 {
			return Outcome{}, notEnabled(e, "reorder not enabled")
		}
		nq = make([]Value, 0, len(q))
		nq = append(append(append(nq, q[pos]), q[:pos]...), q[pos+1:]...)
	}
	n := s.clone()
	n.Used[BudgetMessages]++
	n.Q[qi] = nq
	return Outcome{State: n}, nil
}
