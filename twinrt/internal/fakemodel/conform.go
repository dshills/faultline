package fakemodel

import (
	"fmt"
	"strconv"

	"github.com/dshills/faultline/twinrt"
)

// RegSpec describes Reg, a small model with an observable projection,
// return values, and choose bindings, for conformance tests (SPEC.md §12).
//
// One actor "node" with Nodes instances shares a global register x in
// [0, Max]. Actions, in declaration order:
//
//   - Inc(by int[1..2]) on an up node: x += by (guard x+by <= Max); returns
//     the new x.
//   - Flip on an up node (only if Flip is set): chooses c in int[0..1] and
//     sets x = c. Enabled returns one event per choice; no return value.
//
// Faults: crash of an up node (shared budget Crashes), restart of a down
// node, and global_crash (budget GlobalCrashes), which sets every node down
// and resets x to 0. Observations: "x" and "node#<i>.up". The state with
// x == Max is terminal.
//
// Twin-failure knobs (-1 disables each): invariant "XNotBad" fails when
// x == BadAt; no event is enabled when x == DeadlockAt (a deadlock unless
// x == Max); Inc's guard raises a range model error when x == GuardErrorAt;
// Inc executes fail("FailAt") when it would set x to FailAt.
type RegSpec struct {
	Nodes         int
	Max           int64
	Flip          bool
	Crashes       int
	GlobalCrashes int
	BadAt         int64
	DeadlockAt    int64
	GuardErrorAt  int64
	FailAt        int64
}

// DefaultReg returns a RegSpec with no twin-failure knobs set.
func DefaultReg() RegSpec {
	return RegSpec{Nodes: 2, Max: 9, Flip: true, Crashes: 2, GlobalCrashes: 1, BadAt: -1, DeadlockAt: -1, GuardErrorAt: -1, FailAt: -1}
}

// Reg is the model of a RegSpec.
type Reg struct {
	spec   RegSpec
	schema twinrt.Schema
	xT     *twinrt.TypeRef
	byT    *twinrt.TypeRef
	cT     *twinrt.TypeRef
	upT    *twinrt.TypeRef
}

// RegState is an immutable Reg state.
type RegState struct {
	X          int64
	Up         []bool
	CrashLeft  int
	GlobalLeft int
}

// NewReg returns the model for spec.
func NewReg(spec RegSpec) *Reg {
	r := &Reg{
		spec: spec,
		xT:   twinrt.IntType(0, spec.Max),
		byT:  twinrt.IntType(1, 2),
		cT:   twinrt.IntType(0, 1),
		upT:  twinrt.BoolType(),
	}
	r.schema = twinrt.Schema{
		Name:   "reg",
		Actors: []twinrt.ActorSchema{{Name: "node", Count: spec.Nodes}},
		Actions: []twinrt.ActionSchema{
			{Name: "Inc", Actor: "node", Params: []twinrt.FieldRef{{Name: "by", Type: *r.byT}}, Returns: r.xT, Atomic: true},
			{Name: "Flip", Actor: "node", Atomic: true},
		},
		Types:      map[string]twinrt.TypeRef{},
		Observe:    []string{"x"},
		Invariants: []string{"XNotBad"},
	}
	return r
}

// XType returns the type of x and of Inc's return value.
func (r *Reg) XType() *twinrt.TypeRef { return r.xT }

// ByType returns the type of Inc's param.
func (r *Reg) ByType() *twinrt.TypeRef { return r.byT }

// Name implements twinrt.Model.
func (r *Reg) Name() string { return "reg" }

// Describe implements twinrt.Model.
func (r *Reg) Describe() twinrt.Schema { return r.schema }

// Init implements twinrt.Model.
func (r *Reg) Init() twinrt.State {
	s := &RegState{Up: make([]bool, r.spec.Nodes), CrashLeft: r.spec.Crashes, GlobalLeft: r.spec.GlobalCrashes}
	for i := range s.Up {
		s.Up[i] = true
	}
	return s
}

func (s *RegState) clone() *RegState {
	c := *s
	c.Up = append([]bool(nil), s.Up...)
	return &c
}

func node(i int) twinrt.InstanceRef { return twinrt.InstanceRef{Actor: "node", Index: i} }

// Enabled implements twinrt.Model.
func (r *Reg) Enabled(st twinrt.State, _ twinrt.Mask) []twinrt.Event {
	s := st.(*RegState)
	if s.X == r.spec.DeadlockAt {
		return nil
	}
	var out []twinrt.Event
	for i := 0; i < r.spec.Nodes; i++ {
		if !s.Up[i] {
			continue
		}
		for by := int64(1); by <= 2; by++ {
			ev := twinrt.Event{Type: twinrt.EventAction, Instance: node(i), Action: "Inc", Params: map[string]twinrt.Value{"by": twinrt.Int(r.byT, by)}}
			if s.X == r.spec.GuardErrorAt {
				ev.Type = twinrt.EventGuardError
				return []twinrt.Event{ev}
			}
			if s.X+by <= r.spec.Max {
				out = append(out, ev)
			}
		}
	}
	if r.spec.Flip {
		for i := 0; i < r.spec.Nodes; i++ {
			if !s.Up[i] {
				continue
			}
			for c := int64(0); c <= 1; c++ {
				out = append(out, twinrt.Event{Type: twinrt.EventAction, Instance: node(i), Action: "Flip", Choices: []twinrt.Value{twinrt.Int(r.cT, c)}})
			}
		}
	}
	if s.CrashLeft > 0 {
		for i := 0; i < r.spec.Nodes; i++ {
			if s.Up[i] {
				out = append(out, twinrt.Event{Type: twinrt.EventCrash, Instance: node(i)})
			}
		}
	}
	for i := 0; i < r.spec.Nodes; i++ {
		if !s.Up[i] {
			out = append(out, twinrt.Event{Type: twinrt.EventRestart, Instance: node(i)})
		}
	}
	if s.GlobalLeft > 0 {
		out = append(out, twinrt.Event{Type: twinrt.EventGlobalCrash})
	}
	return out
}

func (r *Reg) inst(ref twinrt.InstanceRef) (int, error) {
	if ref.Actor != "node" || ref.Index < 0 || ref.Index >= r.spec.Nodes {
		return 0, fmt.Errorf("reg: bad instance %s", ref)
	}
	return ref.Index, nil
}

// Apply implements twinrt.Model.
func (r *Reg) Apply(st twinrt.State, e twinrt.Event) ([]twinrt.Outcome, error) {
	s := st.(*RegState)
	misuse := fmt.Errorf("reg: event not enabled: %s", e.String())
	switch e.Type {
	case twinrt.EventGuardError:
		if s.X != r.spec.GuardErrorAt {
			return nil, misuse
		}
		return []twinrt.Outcome{{State: s, Err: &twinrt.ModelError{Kind: twinrt.ErrRange, Context: "guard", Name: e.Action, Detail: "fake guard error"}}}, nil
	case twinrt.EventAction:
		i, err := r.inst(e.Instance)
		if err != nil || !s.Up[i] || s.X == r.spec.DeadlockAt {
			return nil, misuse
		}
		n := s.clone()
		switch e.Action {
		case "Inc":
			by := e.Params["by"].AsInt()
			if s.X+by > r.spec.Max || s.X == r.spec.GuardErrorAt {
				return nil, misuse
			}
			n.X = s.X + by
			ret := twinrt.Int(r.xT, n.X)
			o := twinrt.Outcome{State: n, Return: &ret}
			if n.X == r.spec.FailAt {
				o.Fail = &twinrt.Violation{Name: "Inc.fail", Kind: twinrt.ViolationFail, Detail: "FailAt"}
			}
			return []twinrt.Outcome{o}, nil
		case "Flip":
			c, ok := e.ChoiceAt(0, r.cT)
			if !r.spec.Flip || !ok {
				return nil, misuse
			}
			n.X = c.AsInt()
			return []twinrt.Outcome{{State: n, Choice: []twinrt.Value{c}}}, nil
		}
	case twinrt.EventCrash:
		i, err := r.inst(e.Instance)
		if err != nil || !s.Up[i] || s.CrashLeft <= 0 || s.X == r.spec.DeadlockAt {
			return nil, misuse
		}
		n := s.clone()
		n.Up[i] = false
		n.CrashLeft--
		return []twinrt.Outcome{{State: n}}, nil
	case twinrt.EventRestart:
		i, err := r.inst(e.Instance)
		if err != nil || s.Up[i] || s.X == r.spec.DeadlockAt {
			return nil, misuse
		}
		n := s.clone()
		n.Up[i] = true
		return []twinrt.Outcome{{State: n}}, nil
	case twinrt.EventGlobalCrash:
		if s.GlobalLeft <= 0 || s.X == r.spec.DeadlockAt {
			return nil, misuse
		}
		n := s.clone()
		n.GlobalLeft--
		n.X = 0
		for i := range n.Up {
			n.Up[i] = false
		}
		return []twinrt.Outcome{{State: n}}, nil
	}
	return nil, misuse
}

// Invariants implements twinrt.Model.
func (r *Reg) Invariants(st twinrt.State) []twinrt.Violation {
	if st.(*RegState).X == r.spec.BadAt {
		return []twinrt.Violation{{Name: "XNotBad", Kind: twinrt.ViolationInvariant, Detail: "x == BadAt"}}
	}
	return nil
}

// Terminal implements twinrt.Model.
func (r *Reg) Terminal(st twinrt.State) (bool, *twinrt.ModelError) {
	return st.(*RegState).X == r.spec.Max, nil
}

// Observe implements twinrt.Model.
func (r *Reg) Observe(st twinrt.State) twinrt.Observation {
	s := st.(*RegState)
	o := twinrt.Observation{"x": twinrt.Int(r.xT, s.X)}
	for i, u := range s.Up {
		o["node#"+strconv.Itoa(i)+".up"] = twinrt.Bool(u)
	}
	return o
}

// Encode implements twinrt.Model.
func (r *Reg) Encode(st twinrt.State) []byte {
	s := st.(*RegState)
	var e twinrt.Encoder
	e.Int(s.X)
	for _, u := range s.Up {
		e.Bool(u)
	}
	e.Int(int64(s.CrashLeft))
	e.Int(int64(s.GlobalLeft))
	return append([]byte(nil), e.Bytes()...)
}
