// Package fakemodel provides hand-written twinrt.Model implementations for
// explorer (and later shrinker) tests, standing in for generated twins.
//
// A Spec describes a small model over integer variables with up/down
// instances, crash/restart/partial/global_crash faults with per-run budgets,
// and at most one FIFO channel between two instances with drop, duplicate,
// and reorder faults. Model implements twinrt.Model and twinrt.Abortable
// with the semantics the explorer depends on: canonical event order, the
// guard-error convention, budgets, capacity, and immutable states.
package fakemodel

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dshills/faultline/twinrt"
)

// Write is one step of an effect: a variable assignment or a channel send.
// Every assignment counts as a durable write (§6.8.3).
type Write struct {
	Var  int
	Val  int64
	Send bool // send Val on the channel instead of assigning
}

// Result is an effect's outcome: the writes it performs in order, then
// optionally a model error kind or a fail message (§8.7).
type Result struct {
	Writes []Write
	Err    string
	Fail   string
}

// Action is one action kind.
type Action struct {
	Name    string
	Actor   string
	Params  int  // domain size of the single int param "v" (0 = no param)
	Receive bool // receives the channel head; p is the message value
	Atomic  bool
	// Guard reports whether the event is enabled; a non-empty kind is a guard
	// model error. nil means always true.
	Guard  func(s *State, inst int, p int64) (ok bool, errKind string)
	Effect func(s *State, inst int, p int64) Result
}

// Invariant is a named state predicate. Err, if set and non-empty for a
// state, reports a model error while evaluating it.
type Invariant struct {
	Name  string
	Check func(s *State) bool
	Err   func(s *State) string
}

// Channel is a single FIFO channel from instance 0 of From to instance 0 of
// To.
type Channel struct {
	Name      string
	From, To  string
	Capacity  int
	Drop      bool
	Duplicate bool
	Reorder   bool
	Budget    int
}

// Spec describes a fake model.
type Spec struct {
	Name       string
	Actors     []twinrt.ActorSchema
	Init       []int64
	Volatile   map[int]int // var index -> owning flat instance index; reset on crash
	Actions    []Action
	Invariants []Invariant
	// Terminal returns (terminal, model error kind). nil means (false, "").
	Terminal func(s *State) (bool, string)

	CrashActors []string // actors that may crash
	CrashBudget int      // shared by crash and partial
	Partial     bool     // partial_write enabled
	GlobalCrash int      // global_crash budget; 0 disables
	Channel     *Channel
	// OnRestart runs when an instance restarts (atomic, no sends).
	OnRestart func(s *State, inst int) []Write

	// Cost knobs for timeout and abort tests.
	EnabledBindings int           // extra bindings enumerated per Enabled call
	BindingWork     int           // work units per extra binding
	ApplyLoops      int           // nested loop iterations per Apply
	ApplySleep      time.Duration // sleep per Apply
	// Pad appends this many constant bytes to every encoding.
	Pad int
	// Record makes each model instance remember every state it produces
	// together with its encoding at production time.
	Record bool
}

// State is an immutable fake state. Apply never mutates its input.
type State struct {
	V          []int64
	Up         []bool
	Q          []int64
	CrashLeft  int
	GlobalLeft int
	MsgLeft    int
}

func (s *State) clone() *State {
	c := *s
	c.V = append([]int64(nil), s.V...)
	c.Up = append([]bool(nil), s.Up...)
	c.Q = append([]int64(nil), s.Q...)
	return &c
}

// Model is a twinrt.Model over a Spec.
type Model struct {
	spec   *Spec
	abort  *twinrt.AbortFlag
	schema twinrt.Schema
	insts  []twinrt.InstanceRef
	actorO map[string]int // first flat instance index per actor
	paramT []*twinrt.TypeRef

	// Recorded states (Spec.Record).
	mu       sync.Mutex
	recorded []Recorded
}

// Recorded is a state produced by Apply and its encoding at that time.
type Recorded struct {
	State twinrt.State
	Enc   []byte
}

// New returns a fresh model for spec.
func New(spec *Spec) *Model {
	m := &Model{spec: spec, actorO: map[string]int{}}
	for _, a := range spec.Actors {
		m.actorO[a.Name] = len(m.insts)
		for i := 0; i < a.Count; i++ {
			m.insts = append(m.insts, twinrt.InstanceRef{Actor: a.Name, Index: i})
		}
	}
	m.schema = twinrt.Schema{Name: spec.Name, Actors: spec.Actors}
	for _, a := range spec.Actions {
		as := twinrt.ActionSchema{Name: a.Name, Actor: a.Actor, Atomic: a.Atomic, Refs: []string{"SPEC.md:1"}}
		var pt *twinrt.TypeRef
		if a.Params > 0 {
			pt = twinrt.IntType(0, int64(a.Params-1))
			as.Params = []twinrt.FieldRef{{Name: "v", Type: *pt}}
		}
		if a.Receive {
			as.Receive = spec.Channel.Name
		}
		m.paramT = append(m.paramT, pt)
		m.schema.Actions = append(m.schema.Actions, as)
	}
	for _, inv := range spec.Invariants {
		m.schema.Invariants = append(m.schema.Invariants, inv.Name)
	}
	if spec.Channel != nil {
		m.schema.Channels = []string{spec.Channel.Name}
	}
	return m
}

// Factory returns a model factory for spec.
func Factory(spec *Spec) func() twinrt.Model {
	return func() twinrt.Model { return New(spec) }
}

// Name implements twinrt.Model.
func (m *Model) Name() string { return m.spec.Name }

// Describe implements twinrt.Model.
func (m *Model) Describe() twinrt.Schema { return m.schema }

// SetAbort implements twinrt.Abortable.
func (m *Model) SetAbort(f *twinrt.AbortFlag) { m.abort = f }

// Recorded returns the states recorded so far (Spec.Record).
func (m *Model) Recorded() []Recorded {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Recorded(nil), m.recorded...)
}

// Init implements twinrt.Model.
func (m *Model) Init() twinrt.State {
	s := &State{
		V:          append([]int64(nil), m.spec.Init...),
		Up:         make([]bool, len(m.insts)),
		CrashLeft:  m.spec.CrashBudget,
		GlobalLeft: m.spec.GlobalCrash,
	}
	for i := range s.Up {
		s.Up[i] = true
	}
	if m.spec.Channel != nil {
		s.MsgLeft = m.spec.Channel.Budget
	}
	return s
}

// Encode implements twinrt.Model.
func (m *Model) Encode(st twinrt.State) []byte {
	s := st.(*State)
	b := make([]byte, 0, 8*(len(s.V)+len(s.Q))+len(s.Up)+8)
	for _, v := range s.V {
		b = binary.AppendVarint(b, v)
	}
	for _, u := range s.Up {
		if u {
			b = append(b, 1)
		} else {
			b = append(b, 0)
		}
	}
	b = binary.AppendUvarint(b, uint64(len(s.Q)))
	for _, q := range s.Q {
		b = binary.AppendVarint(b, q)
	}
	b = binary.AppendVarint(b, int64(s.CrashLeft))
	b = binary.AppendVarint(b, int64(s.GlobalLeft))
	b = binary.AppendVarint(b, int64(s.MsgLeft))
	for i := 0; i < m.spec.Pad; i++ {
		b = append(b, 0xa5)
	}
	return b
}

// Observe implements twinrt.Model (unused by the explorer).
func (m *Model) Observe(twinrt.State) twinrt.Observation { return twinrt.Observation{} }

func (m *Model) aborted() bool { return m.abort.IsSet() }

func (m *Model) crashable(inst int) bool {
	for _, a := range m.spec.CrashActors {
		if m.insts[inst].Actor == a {
			return true
		}
	}
	return false
}

func (m *Model) instance(ref twinrt.InstanceRef) int {
	o, ok := m.actorO[ref.Actor]
	if !ok || ref.Index < 0 || o+ref.Index >= len(m.insts) || m.insts[o+ref.Index].Actor != ref.Actor {
		return -1
	}
	return o + ref.Index
}

// candidates calls f for every (action, instance, param) candidate in
// canonical order; f returns false to stop.
func (m *Model) candidates(s *State, f func(ai, inst int, p int64) bool) {
	for ai, a := range m.spec.Actions {
		o, n := m.actorO[a.Actor], 0
		for _, as := range m.spec.Actors {
			if as.Name == a.Actor {
				n = as.Count
			}
		}
		for inst := o; inst < o+n; inst++ {
			switch {
			case a.Receive:
				if len(s.Q) == 0 || m.instance(twinrt.InstanceRef{Actor: m.spec.Channel.To}) != inst {
					continue
				}
				if !f(ai, inst, s.Q[0]) {
					return
				}
			case a.Params > 0:
				for p := 0; p < a.Params; p++ {
					if !f(ai, inst, int64(p)) {
						return
					}
				}
			default:
				if !f(ai, inst, 0) {
					return
				}
			}
		}
	}
}

// fits reports whether r's sends fit the channel capacity from s (after a
// receive removed the head when receive is true).
func (m *Model) fits(s *State, r Result, receive bool) bool {
	if m.spec.Channel == nil {
		return true
	}
	n := len(s.Q)
	if receive {
		n--
	}
	for _, w := range r.Writes {
		if w.Send {
			n++
			if n > m.spec.Channel.Capacity {
				return false
			}
		}
	}
	return true
}

func countWrites(r Result) int {
	n := 0
	for _, w := range r.Writes {
		if !w.Send {
			n++
		}
	}
	return n
}

func (m *Model) msgRef(pos int) *twinrt.MessageRef {
	c := m.spec.Channel
	return &twinrt.MessageRef{
		Channel: c.Name, Sender: twinrt.InstanceRef{Actor: c.From}, Dest: twinrt.InstanceRef{Actor: c.To}, Position: pos,
	}
}

func (m *Model) event(ai, inst int, p int64) twinrt.Event {
	a := &m.spec.Actions[ai]
	e := twinrt.Event{Type: twinrt.EventAction, Instance: m.insts[inst], Action: a.Name}
	if a.Params > 0 {
		e.Params = map[string]twinrt.Value{"v": twinrt.Int(m.paramT[ai], p)}
	}
	if a.Receive {
		e.Message = m.msgRef(0)
	}
	return e
}

// Enabled implements twinrt.Model.
func (m *Model) Enabled(st twinrt.State, mask twinrt.Mask) []twinrt.Event {
	s := st.(*State)
	if !m.spin() {
		return nil
	}
	var out []twinrt.Event
	var ge *twinrt.Event
	var partials []twinrt.Event
	polled, aborted := 0, false
	m.candidates(s, func(ai, inst int, p int64) bool {
		if polled++; polled%1024 == 0 && m.aborted() {
			aborted = true
			return false
		}
		a := &m.spec.Actions[ai]
		if !s.Up[inst] {
			return true // down instances take no actions; their guards are not evaluated
		}
		if a.Guard != nil {
			ok, kind := a.Guard(s, inst, p)
			if kind != "" {
				e := m.event(ai, inst, p)
				e.Type = twinrt.EventGuardError
				ge = &e
				return false
			}
			if !ok {
				return true
			}
		}
		r := a.Effect(s, inst, p)
		if r.Err == "" && r.Fail == "" && !m.fits(s, r, a.Receive) {
			return true
		}
		if mask.ActionOn(a.Name) {
			out = append(out, m.event(ai, inst, p))
		}
		if m.spec.Partial && !a.Atomic && m.crashable(inst) && s.CrashLeft > 0 && mask.FaultOn(twinrt.EventPartial) && mask.ActionOn(a.Name) {
			n := countWrites(r)
			for k := 1; k < n; k++ {
				e := m.event(ai, inst, p)
				e.Type, e.Cut = twinrt.EventPartial, k
				partials = append(partials, e)
			}
		}
		return true
	})
	if aborted {
		return nil // incomplete; the caller discards it
	}
	if ge != nil {
		return []twinrt.Event{*ge}
	}
	if mask.FaultOn(twinrt.EventCrash) && s.CrashLeft > 0 {
		for inst := range m.insts {
			if s.Up[inst] && m.crashable(inst) {
				out = append(out, twinrt.Event{Type: twinrt.EventCrash, Instance: m.insts[inst]})
			}
		}
	}
	for inst := range m.insts {
		if !s.Up[inst] {
			out = append(out, twinrt.Event{Type: twinrt.EventRestart, Instance: m.insts[inst]})
		}
	}
	slices.SortStableFunc(partials, func(a, b twinrt.Event) int { return twinrt.CompareEvents(&m.schema, a, b) })
	out = append(out, partials...)
	if mask.FaultOn(twinrt.EventGlobalCrash) && s.GlobalLeft > 0 {
		out = append(out, twinrt.Event{Type: twinrt.EventGlobalCrash})
	}
	if c := m.spec.Channel; c != nil && s.MsgLeft > 0 {
		if c.Drop && mask.FaultOn(twinrt.EventDrop) {
			for pos := range s.Q {
				out = append(out, twinrt.Event{Type: twinrt.EventDrop, Message: m.msgRef(pos)})
			}
		}
		if c.Duplicate && mask.FaultOn(twinrt.EventDuplicate) && len(s.Q) < c.Capacity {
			for pos := range s.Q {
				out = append(out, twinrt.Event{Type: twinrt.EventDuplicate, Message: m.msgRef(pos)})
			}
		}
		if c.Reorder && mask.FaultOn(twinrt.EventReorder) {
			for pos := 1; pos < len(s.Q); pos++ {
				out = append(out, twinrt.Event{Type: twinrt.EventReorder, Message: m.msgRef(pos)})
			}
		}
	}
	return out
}

// spin enumerates Spec.EnabledBindings extra bindings, polling the abort
// flag every 1,024; it returns false if aborted.
func (m *Model) spin() bool {
	x := uint64(88172645463325252)
	for i := 0; i < m.spec.EnabledBindings; i++ {
		if i%1024 == 0 && m.aborted() {
			return false
		}
		for j := 0; j < m.spec.BindingWork; j++ {
			x ^= x << 13
			x ^= x >> 7
			x ^= x << 17
		}
	}
	sink.Store(x)
	return true
}

// sink keeps the busy loops from being optimized away.
var sink atomic.Uint64

// errNotEnabled reports Apply misuse.
var errNotEnabled = errors.New("event not enabled")

// Apply implements twinrt.Model.
func (m *Model) Apply(st twinrt.State, e twinrt.Event) ([]twinrt.Outcome, error) {
	s := st.(*State)
	if m.spec.ApplySleep > 0 {
		time.Sleep(m.spec.ApplySleep)
	}
	x := uint64(1)
	for i := 0; i < m.spec.ApplyLoops; i++ {
		if i%1024 == 0 && m.aborted() {
			return nil, twinrt.ErrAborted
		}
		x = x*6364136223846793005 + 1442695040888963407
	}
	sink.Store(x)
	out, err := m.apply(s, e)
	if err != nil {
		return nil, err
	}
	if m.spec.Record {
		m.mu.Lock()
		m.recorded = append(m.recorded, Recorded{State: out.State, Enc: m.Encode(out.State)})
		m.mu.Unlock()
	}
	return []twinrt.Outcome{out}, nil
}

func (m *Model) actionIndex(name string) int {
	for i := range m.spec.Actions {
		if m.spec.Actions[i].Name == name {
			return i
		}
	}
	return -1
}

func (m *Model) apply(s *State, e twinrt.Event) (twinrt.Outcome, error) {
	switch e.Type {
	case twinrt.EventAction, twinrt.EventPartial, twinrt.EventGuardError:
		ai := m.actionIndex(e.Action)
		inst := m.instance(e.Instance)
		if ai < 0 || inst < 0 || inst >= len(m.insts) {
			return twinrt.Outcome{}, fmt.Errorf("%w: unknown action or instance in %s", errNotEnabled, e.String())
		}
		a := &m.spec.Actions[ai]
		var p int64
		switch {
		case a.Receive:
			if len(s.Q) == 0 {
				return twinrt.Outcome{}, fmt.Errorf("%w: %s (empty channel)", errNotEnabled, e.String())
			}
			p = s.Q[0]
		case a.Params > 0:
			p = e.Params["v"].AsInt()
		}
		if a.Guard != nil {
			ok, kind := a.Guard(s, inst, p)
			if e.Type == twinrt.EventGuardError {
				if kind == "" {
					return twinrt.Outcome{}, fmt.Errorf("%w: guard of %s does not fail", errNotEnabled, e.String())
				}
				return twinrt.Outcome{State: s, Err: &twinrt.ModelError{Kind: kind, Context: "guard", Name: a.Name, Detail: "fake guard error"}}, nil
			}
			if kind != "" || !ok {
				return twinrt.Outcome{}, fmt.Errorf("%w: %s", errNotEnabled, e.String())
			}
		} else if e.Type == twinrt.EventGuardError {
			return twinrt.Outcome{}, fmt.Errorf("%w: %s has no guard", errNotEnabled, e.String())
		}
		if !s.Up[inst] {
			return twinrt.Outcome{}, fmt.Errorf("%w: %s (instance down)", errNotEnabled, e.String())
		}
		r := a.Effect(s, inst, p)
		if e.Type == twinrt.EventPartial {
			if !m.spec.Partial || a.Atomic || !m.crashable(inst) || s.CrashLeft <= 0 || e.Cut < 1 || e.Cut >= countWrites(r) {
				return twinrt.Outcome{}, fmt.Errorf("%w: %s (partial fault not enabled)", errNotEnabled, e.String())
			}
		} else if r.Err == "" && r.Fail == "" && !m.fits(s, r, a.Receive) {
			return twinrt.Outcome{}, fmt.Errorf("%w: %s (channel at capacity)", errNotEnabled, e.String())
		}
		n := s.clone()
		if a.Receive {
			n.Q = n.Q[1:]
		}
		writes := 0
		for _, w := range r.Writes {
			if w.Send {
				n.Q = append(n.Q, w.Val)
				continue
			}
			n.V[w.Var] = w.Val
			writes++
			if e.Type == twinrt.EventPartial && writes == e.Cut {
				break
			}
		}
		if e.Type == twinrt.EventPartial {
			n.CrashLeft--
			m.crash(n, inst)
			return twinrt.Outcome{State: n}, nil
		}
		o := twinrt.Outcome{State: n}
		if r.Err != "" {
			o.Err = &twinrt.ModelError{Kind: r.Err, Context: "effect", Name: a.Name, Detail: "fake effect error"}
		}
		if r.Fail != "" {
			o.Fail = &twinrt.Violation{Name: a.Name + ".fail", Kind: twinrt.ViolationFail, Detail: r.Fail}
		}
		return o, nil
	case twinrt.EventCrash:
		inst := m.instance(e.Instance)
		if inst < 0 || !s.Up[inst] || !m.crashable(inst) || s.CrashLeft <= 0 {
			return twinrt.Outcome{}, fmt.Errorf("%w: %s", errNotEnabled, e.String())
		}
		n := s.clone()
		n.CrashLeft--
		m.crash(n, inst)
		return twinrt.Outcome{State: n}, nil
	case twinrt.EventRestart:
		inst := m.instance(e.Instance)
		if inst < 0 || s.Up[inst] {
			return twinrt.Outcome{}, fmt.Errorf("%w: %s", errNotEnabled, e.String())
		}
		n := s.clone()
		n.Up[inst] = true
		if m.spec.OnRestart != nil {
			for _, w := range m.spec.OnRestart(n, inst) {
				n.V[w.Var] = w.Val
			}
		}
		return twinrt.Outcome{State: n}, nil
	case twinrt.EventGlobalCrash:
		if s.GlobalLeft <= 0 {
			return twinrt.Outcome{}, fmt.Errorf("%w: %s", errNotEnabled, e.String())
		}
		n := s.clone()
		n.GlobalLeft--
		for inst := range m.insts {
			m.crash(n, inst)
		}
		return twinrt.Outcome{State: n}, nil
	case twinrt.EventDrop, twinrt.EventDuplicate, twinrt.EventReorder:
		if m.spec.Channel == nil || e.Message == nil || s.MsgLeft <= 0 || e.Message.Position < 0 || e.Message.Position >= len(s.Q) {
			return twinrt.Outcome{}, fmt.Errorf("%w: %s", errNotEnabled, e.String())
		}
		c, pos := m.spec.Channel, e.Message.Position
		if (e.Type == twinrt.EventDrop && !c.Drop) ||
			(e.Type == twinrt.EventDuplicate && (!c.Duplicate || len(s.Q) >= c.Capacity)) ||
			(e.Type == twinrt.EventReorder && (!c.Reorder || pos == 0)) {
			return twinrt.Outcome{}, fmt.Errorf("%w: %s", errNotEnabled, e.String())
		}
		n := s.clone()
		n.MsgLeft--
		switch e.Type {
		case twinrt.EventDrop:
			n.Q = append(n.Q[:pos], n.Q[pos+1:]...)
		case twinrt.EventDuplicate:
			n.Q = append(n.Q, n.Q[pos])
		default:
			v := n.Q[pos]
			copy(n.Q[1:pos+1], n.Q[:pos])
			n.Q[0] = v
		}
		return twinrt.Outcome{State: n}, nil
	}
	return twinrt.Outcome{}, fmt.Errorf("%w: unsupported event %s", errNotEnabled, e.String())
}

func (m *Model) crash(n *State, inst int) {
	n.Up[inst] = false
	for v, owner := range m.spec.Volatile {
		if owner == inst {
			n.V[v] = m.spec.Init[v]
		}
	}
}

// Invariants implements twinrt.Model.
func (m *Model) Invariants(st twinrt.State) []twinrt.Violation {
	s := st.(*State)
	var out []twinrt.Violation
	for _, inv := range m.spec.Invariants {
		if inv.Err != nil {
			if kind := inv.Err(s); kind != "" {
				out = append(out, twinrt.Violation{Name: "ModelError." + kind, Kind: twinrt.ViolationModelError, Detail: "fake invariant error in " + inv.Name})
				continue
			}
		}
		if !inv.Check(s) {
			out = append(out, twinrt.Violation{Name: inv.Name, Kind: twinrt.ViolationInvariant, Refs: []string{"SPEC.md:1"}, Detail: inv.Name + " is false"})
		}
	}
	return out
}

// Terminal implements twinrt.Model.
func (m *Model) Terminal(st twinrt.State) (bool, *twinrt.ModelError) {
	if m.spec.Terminal == nil {
		return false, nil
	}
	t, kind := m.spec.Terminal(st.(*State))
	if kind != "" {
		return false, &twinrt.ModelError{Kind: kind, Context: "terminal", Name: "terminal", Detail: "fake terminal error"}
	}
	return t, nil
}
