package twinrt

import (
	"errors"
	"fmt"
	"sync/atomic"
)

// State is a generated model state. It is opaque to callers; use the
// model's Encode, Observe, and (optionally) Inspect.
type State interface{}

// Observation maps observable paths (§12.2) to values.
type Observation map[string]Value

// Mask disables action and fault kinds in swarm mode. A nil map enables
// everything in that class.
type Mask struct {
	Actions map[string]bool
	Faults  map[string]bool
}

// ActionOn reports whether action kind name is enabled by the mask.
func (m Mask) ActionOn(name string) bool { return m.Actions == nil || m.Actions[name] }

// FaultOn reports whether fault kind k is enabled by the mask. restart is
// never masked (§8.3).
func (m Mask) FaultOn(k EventType) bool {
	if k == EventRestart || m.Faults == nil {
		return true
	}
	return m.Faults[string(k)]
}

// Violation kinds.
const (
	ViolationInvariant  = "invariant"
	ViolationDeadlock   = "deadlock"
	ViolationModelError = "model_error"
	ViolationFail       = "fail"
)

// Violation is a failed invariant, deadlock, model error, or fail statement.
type Violation struct {
	Name   string
	Kind   string
	Refs   []string
	Detail string
}

// Model error kinds (§8.7).
const (
	ErrRange       = "range"
	ErrOverflow    = "overflow"
	ErrDivZero     = "div_zero"
	ErrSeqFull     = "seq_full"
	ErrSeqEmpty    = "seq_empty"
	ErrIndex       = "index"
	ErrNone        = "none"
	ErrNoneRef     = "none_ref"
	ErrChannelFull = "channel_full"
)

// ModelError is a runtime failure while evaluating IR code (§8.7).
type ModelError struct {
	Kind    string // one of the Err* kinds
	Context string // "guard","effect","on_restart","invariant","terminal"
	Name    string // action or invariant name
	Detail  string // description with the IR path
}

// Error implements error.
func (e *ModelError) Error() string {
	return fmt.Sprintf("model error %s in %s %s: %s", e.Kind, e.Context, e.Name, e.Detail)
}

// ViolationName returns "ModelError.<kind>".
func (e *ModelError) ViolationName() string { return "ModelError." + e.Kind }

// Outcome is the result of applying an event.
type Outcome struct {
	State  State
	Return *Value // nil unless the action declares `returns`
	Choice []Value
	Err    *ModelError // non-nil if applying the event hit a model error (§8.7)
	Fail   *Violation  // non-nil if the effect executed fail(...)
}

// Model is implemented by generated twins (§12.1).
type Model interface {
	Name() string
	Init() State
	Enabled(s State, mask Mask) []Event
	Apply(s State, e Event) (next []Outcome, err error)
	Invariants(s State) []Violation
	Terminal(s State) (bool, *ModelError)
	Observe(s State) Observation
	Encode(s State) []byte
	Describe() Schema
}

// Inspector is implemented by generated models to expose the full state
// (§12.1): globals, actor state, up flags, channel queues, fault counters.
type Inspector interface {
	Inspect(s State) Observation
}

// AbortFlag is a per-worker cancellation flag (§12.1 Cancellation).
type AbortFlag struct{ b atomic.Bool }

// Set requests an abort.
func (f *AbortFlag) Set() { f.b.Store(true) }

// Clear resets the flag.
func (f *AbortFlag) Clear() { f.b.Store(false) }

// IsSet reports whether an abort was requested. A nil flag is never set.
func (f *AbortFlag) IsSet() bool { return f != nil && f.b.Load() }

// Abortable is implemented by generated models.
type Abortable interface {
	SetAbort(flag *AbortFlag)
}

// ErrAborted is returned by Apply when the abort flag was set.
var ErrAborted = errors.New("twinrt: aborted")
