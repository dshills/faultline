package twinrt

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// TraceVersion is the trace file format version written by this runtime.
const TraceVersion = 1

// TraceKind distinguishes twin counterexamples from conformance divergences.
type TraceKind string

// Trace kinds (SPEC.md §15.3).
const (
	TraceCounterexample TraceKind = "counterexample"
	TraceDivergence     TraceKind = "divergence"
)

// TraceTwin identifies the twin a trace was recorded against.
type TraceTwin struct {
	Name     string `json:"name"`
	IRSHA256 string `json:"ir_sha256"`
}

// Trace is a replayable event sequence (SPEC.md §15.3). For a
// counterexample, Violation names the failure the trace reproduces (§9);
// for a divergence, Path names the observation path that diverged (empty
// for a step-zero divergence with no events, §12.4) and Violation may be
// empty.
type Trace struct {
	TraceVersion int       `json:"trace_version"`
	Twin         TraceTwin `json:"twin"`
	Kind         TraceKind `json:"kind"`
	Violation    string    `json:"violation,omitempty"`
	Path         string    `json:"path,omitempty"`
	Events       []Event   `json:"events"`
}

// traceJSON is the decoding form: events stay raw until the schema is known.
type traceJSON struct {
	TraceVersion int                `json:"trace_version"`
	Twin         TraceTwin          `json:"twin"`
	Kind         TraceKind          `json:"kind"`
	Violation    string             `json:"violation,omitempty"`
	Path         string             `json:"path,omitempty"`
	Events       *[]json.RawMessage `json:"events"`
}

// MarshalTrace returns the canonical JSON encoding of t (sorted keys, no
// HTML escaping, no trailing newline). It is the form hashed by TraceID.
func MarshalTrace(t Trace) ([]byte, error) {
	if t.Events == nil {
		t.Events = []Event{}
	}
	b, err := CanonicalJSON(t)
	if err != nil {
		return nil, fmt.Errorf("marshal trace: %w", err)
	}
	return b, nil
}

// MarshalTraceIndent returns the canonical encoding indented for files.
func MarshalTraceIndent(t Trace) ([]byte, error) {
	b, err := MarshalTrace(t)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		return nil, fmt.Errorf("marshal trace: %w", err)
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// ErrTraceVersion reports a trace written by an unsupported format version.
var ErrTraceVersion = errors.New("unsupported trace_version")

// UnmarshalTrace decodes a trace, decoding each event against schema s.
// Unknown fields are rejected. An event that names an action, param,
// actor, or channel the schema does not have yields an error wrapping
// ErrTraceObsolete, so corpus loading can classify the trace as obsolete
// (§11.2); other malformations are plain errors.
func UnmarshalTrace(s *Schema, data []byte) (Trace, error) {
	var w traceJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return Trace{}, fmt.Errorf("parse trace: %w", err)
	}
	if err := expectEOF(dec); err != nil {
		return Trace{}, fmt.Errorf("parse trace: %w", err)
	}
	if w.TraceVersion != TraceVersion {
		return Trace{}, fmt.Errorf("parse trace: %w %d (want %d)", ErrTraceVersion, w.TraceVersion, TraceVersion)
	}
	if w.Twin.Name == "" || w.Twin.IRSHA256 == "" {
		return Trace{}, errors.New("parse trace: twin name and ir_sha256 are required")
	}
	if w.Events == nil {
		return Trace{}, errors.New("parse trace: events array is required")
	}
	switch w.Kind {
	case TraceCounterexample:
		if w.Violation == "" {
			return Trace{}, errors.New("parse trace: counterexample has no violation")
		}
	case TraceDivergence:
		if w.Path == "" && len(*w.Events) > 0 {
			return Trace{}, errors.New("parse trace: divergence after step zero needs a path")
		}
	default:
		return Trace{}, fmt.Errorf("parse trace: unknown kind %q", w.Kind)
	}
	t := Trace{
		TraceVersion: w.TraceVersion,
		Twin:         w.Twin,
		Kind:         w.Kind,
		Violation:    w.Violation,
		Path:         w.Path,
		Events:       make([]Event, 0, len(*w.Events)),
	}
	for i, raw := range *w.Events {
		e, err := ParseEvent(s, raw)
		if err != nil {
			if isSchemaMismatch(err) {
				return Trace{}, fmt.Errorf("parse trace event %d: %w: %w", i, ErrTraceObsolete, err)
			}
			return Trace{}, fmt.Errorf("parse trace event %d: %w", i, err)
		}
		t.Events = append(t.Events, e)
	}
	return t, nil
}

// ErrTraceObsolete marks a trace whose events no longer fit the twin.
var ErrTraceObsolete = errors.New("trace obsolete for current twin")

// isSchemaMismatch reports whether a ParseEvent error stems from the trace
// naming something the current schema lacks or types differently, as
// opposed to a syntactically malformed file.
func isSchemaMismatch(err error) bool {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return false
	}
	msg := err.Error()
	for _, frag := range []string{
		"unknown action", "has no param", "unknown actor", "has no instance",
		"unknown channel", "needs", "belongs to", "receives on", "parse event param",
	} {
		if strings.Contains(msg, frag) {
			return true
		}
	}
	return false
}

// TraceID returns the corpus identifier of t: the first 12 hex digits of
// sha256 over its canonical JSON (§11.2). Divergence traces are prefixed
// "divergence-" (§12.4).
func TraceID(t Trace) (string, error) {
	b, err := MarshalTrace(t)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	id := hex.EncodeToString(sum[:])[:12]
	if t.Kind == TraceDivergence {
		id = "divergence-" + id
	}
	return id, nil
}
