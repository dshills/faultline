package twinrt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// EventType names the kind of a trace event (SPEC.md §15.3).
type EventType string

// Event types.
const (
	EventAction      EventType = "action"
	EventCrash       EventType = "crash"
	EventRestart     EventType = "restart"
	EventPartial     EventType = "partial"
	EventGlobalCrash EventType = "global_crash"
	EventDrop        EventType = "drop"
	EventDuplicate   EventType = "duplicate"
	EventReorder     EventType = "reorder"
	EventGuardError  EventType = "guard_error"
)

// FaultOrder is the canonical order of fault event types (§6.3.3).
var FaultOrder = []EventType{EventCrash, EventRestart, EventPartial, EventGlobalCrash, EventDrop, EventDuplicate, EventReorder}

func eventRank(t EventType) int {
	switch t {
	case EventAction, EventGuardError:
		return 0
	}
	for i, f := range FaultOrder {
		if f == t {
			return i + 1
		}
	}
	return len(FaultOrder) + 1
}

// InstanceRef names an instance; the zero value (Actor == "") is none.
type InstanceRef struct {
	Actor string
	Index int
}

// IsNone reports whether r is the none instance.
func (r InstanceRef) IsNone() bool { return r.Actor == "" }

// String renders r as "actor#i" or "none".
func (r InstanceRef) String() string {
	if r.IsNone() {
		return "none"
	}
	return r.Actor + "#" + strconv.Itoa(r.Index)
}

// MarshalJSON encodes r as "actor#i" or null.
func (r InstanceRef) MarshalJSON() ([]byte, error) {
	if r.IsNone() {
		return []byte("null"), nil
	}
	return json.Marshal(r.String())
}

// UnmarshalJSON decodes "actor#i" or null.
func (r *InstanceRef) UnmarshalJSON(b []byte) error {
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		*r = InstanceRef{}
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	p, err := ParseInstanceRef(s)
	if err != nil {
		return err
	}
	*r = p
	return nil
}

// MessageRef identifies an in-flight message (§6.7).
type MessageRef struct {
	Channel  string      `json:"channel"`
	Sender   InstanceRef `json:"sender"`
	Dest     InstanceRef `json:"dest"`
	Position int         `json:"position"`
}

// Event is one step of a trace: an action with its bindings, or a fault.
type Event struct {
	Type     EventType
	Instance InstanceRef // zero for global_crash and message faults
	Action   string      // action, partial, guard_error
	Params   map[string]Value
	Message  *MessageRef // receive actions and message faults
	Choices  []Value     // choose values in execution order
	Cut      int         // partial only: k

	rawChoices []json.RawMessage // choices parsed lazily (types are path-dependent)
}

// eventJSON is the wire form of an event (§15.3).
type eventJSON struct {
	Type     EventType                  `json:"type"`
	Instance *InstanceRef               `json:"instance,omitempty"`
	Action   string                     `json:"action,omitempty"`
	Params   map[string]json.RawMessage `json:"params,omitempty"`
	Message  *MessageRef                `json:"message,omitempty"`
	Choices  []json.RawMessage          `json:"choices,omitempty"`
	Cut      int                        `json:"cut,omitempty"`
}

// MarshalJSON encodes the event per §15.3.
func (e Event) MarshalJSON() ([]byte, error) {
	w := eventJSON{Type: e.Type, Action: e.Action, Message: e.Message, Cut: e.Cut}
	if !e.Instance.IsNone() {
		inst := e.Instance
		w.Instance = &inst
	}
	if len(e.Params) > 0 {
		w.Params = make(map[string]json.RawMessage, len(e.Params))
		for k, v := range e.Params {
			b, err := v.MarshalJSON()
			if err != nil {
				return nil, fmt.Errorf("param %s: %w", k, err)
			}
			w.Params[k] = b
		}
	}
	if len(e.Choices) > 0 {
		for i, c := range e.Choices {
			b, err := c.MarshalJSON()
			if err != nil {
				return nil, fmt.Errorf("choice %d: %w", i, err)
			}
			w.Choices = append(w.Choices, b)
		}
	} else if len(e.rawChoices) > 0 {
		w.Choices = e.rawChoices
	}
	return json.Marshal(w)
}

// ParseEvent decodes an event using the model schema for parameter types.
// Choice values are kept raw until the model consumes them (ChoiceAt).
func ParseEvent(s *Schema, data []byte) (Event, error) {
	var w eventJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return Event{}, fmt.Errorf("parse event: %w", err)
	}
	if err := expectEOF(dec); err != nil {
		return Event{}, fmt.Errorf("parse event: %w", err)
	}
	e := Event{Type: w.Type, Action: w.Action, Message: w.Message, Cut: w.Cut, rawChoices: w.Choices}
	if w.Instance != nil {
		e.Instance = *w.Instance
	}
	if eventRank(e.Type) > len(FaultOrder) {
		return Event{}, fmt.Errorf("parse event: unknown type %q", e.Type)
	}
	var as *ActionSchema
	if e.Action != "" || len(w.Params) > 0 || e.Type == EventAction || e.Type == EventGuardError || e.Type == EventPartial {
		as = s.Action(e.Action)
		if as == nil {
			return Event{}, fmt.Errorf("parse event: unknown action %q", e.Action)
		}
	}
	if len(w.Params) > 0 {
		e.Params = make(map[string]Value, len(w.Params))
		for name, raw := range w.Params {
			pt := as.Param(name)
			if pt == nil {
				return Event{}, fmt.Errorf("parse event: action %s has no param %q", e.Action, name)
			}
			v, err := ParseValue(pt, raw)
			if err != nil {
				return Event{}, fmt.Errorf("parse event param %s: %w", name, err)
			}
			e.Params[name] = v
		}
	}
	if err := validateEvent(s, e, as); err != nil {
		return Event{}, fmt.Errorf("parse event: %w", err)
	}
	return e, nil
}

// validateEvent checks the fields each event type requires or forbids, so a
// parsed trace event can always be replayed (§15.3).
func validateEvent(s *Schema, e Event, as *ActionSchema) error {
	checkInst := func(r InstanceRef, what string) error {
		a := s.Actor(r.Actor)
		if a == nil {
			return fmt.Errorf("%s: unknown actor %q", what, r.Actor)
		}
		if r.Index < 0 || r.Index >= a.Count {
			return fmt.Errorf("%s: %s has no instance %d", what, r.Actor, r.Index)
		}
		return nil
	}
	hasInst := e.Instance.Actor != ""
	isActionLike := e.Type == EventAction || e.Type == EventGuardError || e.Type == EventPartial
	if !isActionLike && (e.Action != "" || len(e.Params) > 0) {
		return fmt.Errorf("%s event takes no action or params", e.Type)
	}
	if e.NumChoices() > 0 && !isActionLike && e.Type != EventRestart {
		return fmt.Errorf("%s event takes no choices", e.Type)
	}
	switch e.Type {
	case EventGlobalCrash:
		if hasInst {
			return errors.New("global_crash takes no instance")
		}
	case EventDrop, EventDuplicate, EventReorder:
		if hasInst {
			return fmt.Errorf("%s takes no instance", e.Type)
		}
	default:
		if !hasInst {
			return fmt.Errorf("%s event needs an instance", e.Type)
		}
		if err := checkInst(e.Instance, "instance"); err != nil {
			return err
		}
	}
	if as != nil && hasInst && e.Instance.Actor != as.Actor {
		return fmt.Errorf("action %s belongs to %s, not %s", as.Name, as.Actor, e.Instance.Actor)
	}
	if isActionLike && len(e.Params) != len(as.Params) {
		return fmt.Errorf("action %s needs %d params, got %d", as.Name, len(as.Params), len(e.Params))
	}
	msgFault := e.Type == EventDrop || e.Type == EventDuplicate || e.Type == EventReorder
	receive := isActionLike && as.Receive != ""
	switch {
	case (msgFault || receive) && e.Message == nil:
		return fmt.Errorf("%s event needs a message", e.Type)
	case !msgFault && !receive && e.Message != nil:
		return fmt.Errorf("%s event takes no message", e.Type)
	case receive && (e.Message.Channel != as.Receive || e.Message.Dest != e.Instance):
		return fmt.Errorf("action %s receives on %s at %s", as.Name, as.Receive, e.Instance)
	}
	if e.Message != nil {
		if s.channelIndex(e.Message.Channel) >= len(s.Channels) {
			return fmt.Errorf("message: unknown channel %q", e.Message.Channel)
		}
		if err := checkInst(e.Message.Sender, "message sender"); err != nil {
			return err
		}
		if err := checkInst(e.Message.Dest, "message dest"); err != nil {
			return err
		}
		if e.Message.Position < 0 {
			return errors.New("message: negative position")
		}
	}
	if e.Cut < 0 || (e.Cut > 0 && e.Type != EventPartial) {
		return fmt.Errorf("cut %d not valid for %s", e.Cut, e.Type)
	}
	return nil
}

// NumChoices returns the number of recorded choices (parsed or raw).
func (e Event) NumChoices() int {
	if len(e.Choices) > 0 {
		return len(e.Choices)
	}
	return len(e.rawChoices)
}

// ChoiceAt returns choice k decoded as type t; ok is false if absent or
// malformed.
func (e Event) ChoiceAt(k int, t *TypeRef) (Value, bool) {
	if k < 0 {
		return Value{}, false
	}
	if len(e.Choices) > 0 {
		if k >= len(e.Choices) || !Conforms(e.Choices[k], t) {
			return Value{}, false
		}
		return e.Choices[k], true
	}
	if k < len(e.rawChoices) {
		v, err := ParseValue(t, e.rawChoices[k])
		return v, err == nil
	}
	return Value{}, false
}

// WithoutChoices returns a copy of e with no recorded choices (§12.3).
func (e Event) WithoutChoices() Event {
	e.Choices, e.rawChoices = nil, nil
	return e
}

// String renders the event compactly for humans.
func (e Event) String() string {
	var b bytes.Buffer
	switch e.Type {
	case EventAction, EventGuardError, EventPartial:
		b.WriteString(e.Instance.String() + "  " + e.Action + "(")
	default:
		b.WriteString(string(e.Type))
		if !e.Instance.IsNone() {
			b.WriteString(" " + e.Instance.String())
		}
		if e.Message != nil {
			fmt.Fprintf(&b, " %s %s->%s @%d", e.Message.Channel, e.Message.Sender, e.Message.Dest, e.Message.Position)
		}
		return b.String()
	}
	for i, k := range sortedKeys(e.Params) {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(k + "=" + e.Params[k].String())
	}
	b.WriteByte(')')
	if e.Message != nil {
		fmt.Fprintf(&b, " <- %s from %s @%d", e.Message.Channel, e.Message.Sender, e.Message.Position)
	}
	if len(e.Choices) > 0 {
		b.WriteString(" choose[")
		for i, c := range e.Choices {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(c.String())
		}
		b.WriteByte(']')
	} else if len(e.rawChoices) > 0 {
		b.WriteString(" choose[")
		for i, c := range e.choiceBytes() {
			if i > 0 {
				b.WriteString(", ")
			}
			b.Write(c)
		}
		b.WriteByte(']')
	}
	switch e.Type {
	case EventPartial:
		fmt.Fprintf(&b, " [partial cut %d]", e.Cut)
	case EventGuardError:
		b.WriteString(" [guard error]")
	}
	return b.String()
}

func sortedKeys(m map[string]Value) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	for i := 1; i < len(ks); i++ {
		for j := i; j > 0 && ks[j] < ks[j-1]; j-- {
			ks[j], ks[j-1] = ks[j-1], ks[j]
		}
	}
	return ks
}

// EventsEqual reports whether two events have identical bindings. Choices
// are compared by canonical JSON, so an event parsed from a trace equals the
// in-memory event it was written from.
func EventsEqual(s *Schema, a, b Event) bool {
	if CompareEvents(s, a.WithoutChoices(), b.WithoutChoices()) != 0 {
		return false
	}
	return compareChoiceBytes(a.choiceBytes(), b.choiceBytes()) == 0
}

// CompareEvents orders events canonically (§6.3.3): action events first by
// action declaration order, instance, params (declaration order), message,
// and choices; then fault events by kind order, then instance, action,
// params, message, and cut.
func CompareEvents(s *Schema, a, b Event) int {
	if c := cmpInt(eventRank(a.Type), eventRank(b.Type)); c != 0 {
		return c
	}
	if a.Type != b.Type { // action vs guard_error share rank 0
		return cmpString(string(a.Type), string(b.Type))
	}
	if a.Type == EventAction || a.Type == EventGuardError {
		if c := cmpInt(s.actionIndex(a.Action), s.actionIndex(b.Action)); c != 0 {
			return c
		}
		if c := s.compareInstances(a.Instance, b.Instance); c != 0 {
			return c
		}
	} else {
		if c := s.compareInstances(a.Instance, b.Instance); c != 0 {
			return c
		}
		if c := cmpInt(s.actionIndex(a.Action), s.actionIndex(b.Action)); c != 0 {
			return c
		}
	}
	if c := s.compareParams(a, b); c != 0 {
		return c
	}
	if c := s.compareMessages(a.Message, b.Message); c != 0 {
		return c
	}
	if c := compareChoices(a, b); c != 0 {
		return c
	}
	return cmpInt(a.Cut, b.Cut)
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpString(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// compareChoices orders recorded choices. Events the explorer generates
// hold decoded choices, compared by value order (§6.3.3). Choices read from
// a trace stay raw until the model consumes them, because their types
// depend on the execution path. To keep the order total and transitive,
// decoded choice vectors sort before raw ones, and raw ones are compared by
// canonical JSON encoding. Equality across representations is decided by
// EventsEqual.
func compareChoices(a, b Event) int {
	ra, rb := len(a.rawChoices) > 0, len(b.rawChoices) > 0
	switch {
	case !ra && !rb:
		return compareLists(a.Choices, b.Choices)
	case ra != rb:
		if ra {
			return 1
		}
		return -1
	}
	return compareChoiceBytes(a.choiceBytes(), b.choiceBytes())
}

func compareChoiceBytes(ca, cb [][]byte) int {
	for k := 0; k < len(ca) && k < len(cb); k++ {
		if c := bytes.Compare(ca[k], cb[k]); c != 0 {
			return c
		}
	}
	return cmpInt(len(ca), len(cb))
}

// choiceBytes returns the canonical JSON (sorted keys, no escapes) of each
// choice, whether decoded or raw.
func (e Event) choiceBytes() [][]byte {
	out := make([][]byte, 0, e.NumChoices())
	if len(e.Choices) > 0 {
		for _, v := range e.Choices {
			b, err := CanonicalJSON(v)
			if err != nil {
				b = []byte(v.String())
			}
			out = append(out, b)
		}
		return out
	}
	for _, raw := range e.rawChoices {
		b, err := CanonicalJSON(raw)
		if err != nil {
			b = raw
		}
		out = append(out, b)
	}
	return out
}
