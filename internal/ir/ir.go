// Package ir is the Twin IR data model (SPEC.md §6): loading twin.yaml (or its
// JSON form) with a strict YAML 1.2 JSON-schema resolver, resolving type
// expressions and constants, writing the IR back deterministically, and
// computing the canonical IR hash.
//
// Expressions (guards, effects, invariants, terminal, on_restart, init) are
// kept as source text with positions; they are parsed and type-checked by a
// later layer.
package ir

import (
	"reflect"
	"strings"
)

// Version is the only IR schema version this package accepts.
const Version = 1

// Pos is a 1-based line and column in the IR source file. The zero Pos means
// "unknown".
type Pos struct {
	Line int
	Col  int
}

// IsValid reports whether p carries a position.
func (p Pos) IsValid() bool { return p.Line > 0 }

// Twin is a loaded Twin IR. Lists keep declaration order; the Types and
// Constants mappings also keep the order in which they were written.
type Twin struct {
	Version     int
	Name        string
	Description string
	Sources     Sources
	Types       []TypeDecl
	Constants   []Constant
	Globals     []Variable
	Actors      []Actor
	Channels    []Channel
	Actions     []Action
	Invariants  []Invariant
	Terminal    *Expr // nil when omitted (equivalent to false, §8.6)
	Faults      Faults
	Observe     []Observe
	Assumptions []Assumption
}

// Sources records the documents the IR was extracted from.
type Sources struct {
	Spec *Source // nil when omitted
	Plan *Source // nil when omitted (no plan)
}

// Source is one input document and the sha256 (lowercase hex) of its raw
// bytes. SHA256 may be empty; its presence is a validation rule (V-REF-3).
type Source struct {
	Path   string
	SHA256 string
	Pos    Pos
}

// TypeDecl is a named type declared under `types:`.
type TypeDecl struct {
	Name     string
	TypeExpr *TypeExpr // as written
	Type     *Type     // resolved; Type.Name == Name
	Pos      Pos
}

// ConstKind distinguishes integer and boolean constants.
type ConstKind int

// Constant kinds.
const (
	ConstInt ConstKind = iota + 1
	ConstBool
)

// Constant is an entry of `constants:` (§6.4).
type Constant struct {
	Name string
	Kind ConstKind
	Int  int64 // when Kind == ConstInt
	Bool bool  // when Kind == ConstBool
	Pos  Pos
}

// Durability of a variable.
type Durability string

// Durabilities.
const (
	Durable  Durability = "durable"
	Volatile Durability = "volatile"
)

// Variable is a global (§6.5) or an actor state variable (§6.6).
type Variable struct {
	Name       string
	TypeExpr   *TypeExpr
	Type       *Type
	Durability Durability
	Init       *Expr // literal; nil when omitted (zero value, §6.3.1)
	Refs       []Ref
	Pos        Pos
}

// Actor is an entry of `actors:` (§6.6).
type Actor struct {
	Name       string
	Count      int    // resolved instance count, 1..8
	CountConst string // constant name when count was written as a constant
	State      []Variable
	OnRestart  *Expr // nil when omitted
	Refs       []Ref
	Pos        Pos
}

// Ordering of a channel.
type Ordering string

// Channel orderings.
const (
	FIFO      Ordering = "fifo"
	Unordered Ordering = "unordered"
)

// Channel is an entry of `channels:` (§6.7).
type Channel struct {
	Name        string
	From        string
	To          string
	MessageExpr *TypeExpr
	Message     *Type
	Capacity    int
	Ordering    Ordering
	Refs        []Ref
	Pos         Pos
}

// Param is an action parameter.
type Param struct {
	Name     string
	TypeExpr *TypeExpr
	Type     *Type
	Pos      Pos
}

// Receive makes an action a receive action (§6.8.1).
type Receive struct {
	Channel string
	As      string
	Pos     Pos
}

// Action is an entry of `actions:` (§6.8).
type Action struct {
	Name        string
	Actor       string
	Params      []Param
	Receive     *Receive // nil for ordinary actions
	Guard       *Expr    // nil when omitted (true)
	Effect      Expr
	Atomic      bool      // default true
	ReturnsExpr *TypeExpr // nil when omitted
	Returns     *Type     // nil when omitted
	Refs        []Ref
	Pos         Pos
}

// Invariant is an entry of `invariants:` (§6.9).
type Invariant struct {
	Name string
	Expr Expr
	Refs []Ref
	Pos  Pos
}

// Faults is the `faults:` section (§6.10) with defaults applied. See the
// Default* constants for omitted values.
type Faults struct {
	CrashRestart CrashRestartFaults
	PartialWrite PartialWriteFaults
	GlobalCrash  GlobalCrashFaults
	Messages     MessageFaults
}

// Fault defaults for omitted keys.
const (
	DefaultCrashMaxPerRun       = 3
	DefaultGlobalCrashMaxPerRun = 1
	DefaultMessageMaxPerRun     = 4
)

// DefaultFaults returns the configuration of an omitted `faults:` section:
// every fault kind enabled, default budgets, all actors and channels.
func DefaultFaults() Faults {
	return Faults{
		CrashRestart: CrashRestartFaults{MaxPerRun: DefaultCrashMaxPerRun},
		PartialWrite: PartialWriteFaults{Enabled: true},
		GlobalCrash:  GlobalCrashFaults{Enabled: true, MaxPerRun: DefaultGlobalCrashMaxPerRun},
		Messages:     MessageFaults{Drop: true, Duplicate: true, Reorder: true, MaxPerRun: DefaultMessageMaxPerRun},
	}
}

// IsDefault reports whether f equals DefaultFaults() (with omitted actor
// and channel lists and no refs).
func (f *Faults) IsDefault() bool { return reflect.DeepEqual(*f, DefaultFaults()) }

// CrashRestartFaults configures crash and restart faults.
type CrashRestartFaults struct {
	// Actors lists the actors that may crash. nil means the key was omitted
	// (every actor); an empty non-nil slice disables crash and partial_write.
	Actors    []string
	MaxPerRun int
	Refs      []Ref
}

// PartialWriteFaults configures partial-write faults.
type PartialWriteFaults struct {
	Enabled bool
	Refs    []Ref
}

// GlobalCrashFaults configures the global crash fault.
type GlobalCrashFaults struct {
	Enabled   bool
	MaxPerRun int
	Refs      []Ref
}

// MessageFaults configures drop, duplicate, and reorder faults.
type MessageFaults struct {
	Drop      bool
	Duplicate bool
	Reorder   bool
	// Channels lists the affected channels; nil means omitted (all).
	Channels  []string
	MaxPerRun int
	Refs      []Ref
}

// CrashActors returns the effective list of crashable actors.
func (t *Twin) CrashActors() []string {
	if t.Faults.CrashRestart.Actors != nil {
		return t.Faults.CrashRestart.Actors
	}
	out := make([]string, 0, len(t.Actors))
	for i := range t.Actors {
		out = append(out, t.Actors[i].Name)
	}
	return out
}

// MessageFaultChannels returns the effective list of channels subject to
// message faults.
func (t *Twin) MessageFaultChannels() []string {
	if t.Faults.Messages.Channels != nil {
		return t.Faults.Messages.Channels
	}
	out := make([]string, 0, len(t.Channels))
	for i := range t.Channels {
		out = append(out, t.Channels[i].Name)
	}
	return out
}

// Observe is an entry of `observe:` (§12.2): a global name or `actor.var`.
type Observe struct {
	Text string
	Pos  Pos
}

// Split returns the actor and variable of the entry; actor is empty for a
// global.
func (o Observe) Split() (actor, variable string) {
	if i := strings.IndexByte(o.Text, '.'); i >= 0 {
		return o.Text[:i], o.Text[i+1:]
	}
	return "", o.Text
}

// Assumption is an informational entry of `assumptions:` (§14.4).
type Assumption struct {
	Text string
	Refs []Ref
	Pos  Pos
}

// Actor returns the actor with the given name, or nil.
func (t *Twin) Actor(name string) *Actor {
	for i := range t.Actors {
		if t.Actors[i].Name == name {
			return &t.Actors[i]
		}
	}
	return nil
}

// Channel returns the channel with the given name, or nil.
func (t *Twin) Channel(name string) *Channel {
	for i := range t.Channels {
		if t.Channels[i].Name == name {
			return &t.Channels[i]
		}
	}
	return nil
}

// Action returns the action with the given name, or nil.
func (t *Twin) Action(name string) *Action {
	for i := range t.Actions {
		if t.Actions[i].Name == name {
			return &t.Actions[i]
		}
	}
	return nil
}

// TypeDecl returns the named type declaration, or nil.
func (t *Twin) TypeDecl(name string) *TypeDecl {
	for i := range t.Types {
		if t.Types[i].Name == name {
			return &t.Types[i]
		}
	}
	return nil
}

// Constant returns the constant with the given name, or nil.
func (t *Twin) Constant(name string) *Constant {
	for i := range t.Constants {
		if t.Constants[i].Name == name {
			return &t.Constants[i]
		}
	}
	return nil
}

// Global returns the global variable with the given name, or nil.
func (t *Twin) Global(name string) *Variable {
	for i := range t.Globals {
		if t.Globals[i].Name == name {
			return &t.Globals[i]
		}
	}
	return nil
}

// StateVar returns the actor's state variable with the given name, or nil.
func (a *Actor) StateVar(name string) *Variable {
	for i := range a.State {
		if a.State[i].Name == name {
			return &a.State[i]
		}
	}
	return nil
}
