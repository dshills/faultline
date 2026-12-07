package fakemodel

import "github.com/dshills/faultline/twinrt"

func one(name string) []twinrt.ActorSchema { return []twinrt.ActorSchema{{Name: name, Count: 1}} }

// Counter is a single counter x in [0, max] with Inc (x < max). Invariant
// Below fails when x == bugAt (bugAt < 0 disables it; bugAt == 0 fails in the
// initial state). When terminalAtMax is false, x == max deadlocks.
func Counter(max int64, bugAt int64, terminalAtMax bool) *Spec {
	s := &Spec{
		Name:   "counter",
		Actors: one("c"),
		Init:   []int64{0},
		Actions: []Action{{
			Name: "Inc", Actor: "c", Atomic: true,
			Guard:  func(s *State, _ int, _ int64) (bool, string) { return s.V[0] < max, "" },
			Effect: func(s *State, _ int, _ int64) Result { return Result{Writes: []Write{{Var: 0, Val: s.V[0] + 1}}} },
		}},
		Invariants: []Invariant{{Name: "Below", Check: func(s *State) bool { return bugAt < 0 || s.V[0] != bugAt }}},
	}
	if terminalAtMax {
		s.Terminal = func(s *State) (bool, string) { return s.V[0] == max, "" }
	}
	return s
}

// Lottery draws one value v in [0, k) with Draw(v) from the initial state
// (x = -1); then the state is terminal. Invariants named in fails[v] fail
// after drawing v, in the order listed in names (declaration order).
func Lottery(k int, names []string, fails map[int64][]string) *Spec {
	s := &Spec{
		Name:   "lottery",
		Actors: one("p"),
		Init:   []int64{-1},
		Actions: []Action{{
			Name: "Draw", Actor: "p", Params: k, Atomic: true,
			Guard:  func(s *State, _ int, _ int64) (bool, string) { return s.V[0] == -1, "" },
			Effect: func(_ *State, _ int, p int64) Result { return Result{Writes: []Write{{Var: 0, Val: p}}} },
		}},
		Terminal: func(s *State) (bool, string) { return s.V[0] != -1, "" },
	}
	for _, n := range names {
		s.Invariants = append(s.Invariants, Invariant{Name: n, Check: func(s *State) bool {
			for _, f := range fails[s.V[0]] {
				if f == n {
					return false
				}
			}
			return true
		}})
	}
	return s
}

// Lease variables.
const (
	LeaseOwner = 0 // -1 none, else node index
	LeaseHeld0 = 1
	LeaseHeld1 = 2
)

// Lease is a 2-node lease with a known MutualExclusion violation reachable
// only through a crash: Acquire#0, crash#0, Expire#1, Acquire#1 (length 4).
// Acquire is non-atomic with two durable writes, so it has a partial fault
// with cut 1. crashBudget is shared by crash and partial; globalBudget
// enables global_crash.
func Lease(crashBudget, globalBudget int) *Spec {
	held := func(inst int) int { return LeaseHeld0 + inst }
	return &Spec{
		Name:   "lease",
		Actors: []twinrt.ActorSchema{{Name: "node", Count: 2}},
		Init:   []int64{-1, 0, 0},
		Actions: []Action{
			{
				Name: "Acquire", Actor: "node", Atomic: false,
				Guard: func(s *State, _ int, _ int64) (bool, string) { return s.V[LeaseOwner] == -1, "" },
				Effect: func(_ *State, inst int, _ int64) Result {
					return Result{Writes: []Write{{Var: LeaseOwner, Val: int64(inst)}, {Var: held(inst), Val: 1}}}
				},
			},
			{
				Name: "Release", Actor: "node", Atomic: true,
				Guard: func(s *State, inst int, _ int64) (bool, string) { return s.V[held(inst)] == 1, "" },
				Effect: func(_ *State, inst int, _ int64) Result {
					return Result{Writes: []Write{{Var: held(inst), Val: 0}, {Var: LeaseOwner, Val: -1}}}
				},
			},
			{
				Name: "Expire", Actor: "node", Atomic: true,
				Guard: func(s *State, inst int, _ int64) (bool, string) {
					o := s.V[LeaseOwner]
					return o >= 0 && int(o) != inst && !s.Up[o], ""
				},
				Effect: func(_ *State, _ int, _ int64) Result { return Result{Writes: []Write{{Var: LeaseOwner, Val: -1}}} },
			},
		},
		Invariants:  []Invariant{{Name: "MutualExclusion", Check: func(s *State) bool { return s.V[LeaseHeld0]+s.V[LeaseHeld1] <= 1 }}},
		CrashActors: []string{"node"},
		CrashBudget: crashBudget,
		Partial:     true,
		GlobalCrash: globalBudget,
	}
}

// Grid has x in [0,30) and y in [0,40) with wrapping IncX and IncY: exactly
// 1,200 reachable states, no violation, no deadlock.
func Grid() *Spec {
	return &Spec{
		Name:   "grid",
		Actors: one("g"),
		Init:   []int64{0, 0},
		Actions: []Action{
			{Name: "IncX", Actor: "g", Atomic: true, Effect: func(s *State, _ int, _ int64) Result {
				return Result{Writes: []Write{{Var: 0, Val: (s.V[0] + 1) % 30}}}
			}},
			{Name: "IncY", Actor: "g", Atomic: true, Effect: func(s *State, _ int, _ int64) Result {
				return Result{Writes: []Write{{Var: 1, Val: (s.V[1] + 1) % 40}}}
			}},
		},
		Invariants: []Invariant{{Name: "InRange", Check: func(s *State) bool { return s.V[0] < 30 && s.V[1] < 40 }}},
	}
}

// Shortest3 has x in [0,10] with Add1 and Add2; NotFive fails at x == 5, so
// the shortest counterexample has 3 events (2+2+1 in some order).
func Shortest3() *Spec {
	add := func(k int64) Action {
		return Action{
			Name: map[int64]string{1: "Add1", 2: "Add2"}[k], Actor: "c", Atomic: true,
			Guard:  func(s *State, _ int, _ int64) (bool, string) { return s.V[0]+k <= 10, "" },
			Effect: func(s *State, _ int, _ int64) Result { return Result{Writes: []Write{{Var: 0, Val: s.V[0] + k}}} },
		}
	}
	return &Spec{
		Name:       "shortest3",
		Actors:     one("c"),
		Init:       []int64{0},
		Actions:    []Action{add(1), add(2)},
		Invariants: []Invariant{{Name: "NotFive", Check: func(s *State) bool { return s.V[0] != 5 }}},
		Terminal:   func(s *State) (bool, string) { return s.V[0] == 10, "" },
	}
}

// FanOut has a level counter d in [0, depth] and x in [0, mod). Pick(v) for
// v in [0, picks) sets d = d+1 and x = (x*picks + v) % mod, so each state
// has picks successors, many of them duplicates when mod is small.
func FanOut(depth int64, picks int, mod int64) *Spec {
	return &Spec{
		Name:   "fanout",
		Actors: one("f"),
		Init:   []int64{0, 0},
		Actions: []Action{{
			Name: "Pick", Actor: "f", Params: picks, Atomic: true,
			Guard: func(s *State, _ int, _ int64) (bool, string) { return s.V[0] < depth, "" },
			Effect: func(s *State, _ int, p int64) Result {
				return Result{Writes: []Write{{Var: 0, Val: s.V[0] + 1}, {Var: 1, Val: (s.V[1]*int64(picks) + p) % mod}}}
			},
		}},
		Invariants: []Invariant{{Name: "Fine", Check: func(*State) bool { return true }}},
		Terminal:   func(s *State) (bool, string) { return s.V[0] == depth, "" },
	}
}

// Queue variables.
const (
	QueueNext = 0 // next sequence number to send
	QueueLast = 1 // last received, -1 initially
	QueueBad  = 2 // 1 once a message arrived out of order or twice
)

// Queue sends 0..n-1 from sender#0 to receiver#0 over a FIFO channel of
// capacity 3. InOrder fails when a message arrives that is not greater than
// the previous one, which only drop/duplicate/reorder faults can cause
// (duplicate and reorder do; drop alone does not).
func Queue(n int64, budget int) *Spec {
	return &Spec{
		Name:   "queue",
		Actors: []twinrt.ActorSchema{{Name: "sender", Count: 1}, {Name: "receiver", Count: 1}},
		Init:   []int64{0, -1, 0},
		Actions: []Action{
			{
				Name: "Send", Actor: "sender", Atomic: true,
				Guard: func(s *State, _ int, _ int64) (bool, string) { return s.V[QueueNext] < n, "" },
				Effect: func(s *State, _ int, _ int64) Result {
					return Result{Writes: []Write{{Var: QueueNext, Val: s.V[QueueNext] + 1}, {Send: true, Val: s.V[QueueNext]}}}
				},
			},
			{
				Name: "Recv", Actor: "receiver", Receive: true, Atomic: true,
				Effect: func(s *State, _ int, m int64) Result {
					bad := s.V[QueueBad]
					if m <= s.V[QueueLast] {
						bad = 1
					}
					return Result{Writes: []Write{{Var: QueueBad, Val: bad}, {Var: QueueLast, Val: m}}}
				},
			},
		},
		Invariants: []Invariant{{Name: "InOrder", Check: func(s *State) bool { return s.V[QueueBad] == 0 }}},
		Terminal:   func(s *State) (bool, string) { return s.V[QueueNext] == n && len(s.Q) == 0, "" },
		Channel:    &Channel{Name: "ch", From: "sender", To: "receiver", Capacity: 3, Drop: true, Duplicate: true, Reorder: true, Budget: budget},
	}
}
