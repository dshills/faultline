package twinrt

import (
	"errors"
	"strings"
	"testing"
)

func sampleTrace() Trace {
	id := IntType(0, 2)
	return Trace{
		TraceVersion: TraceVersion,
		Twin:         TraceTwin{Name: "t", IRSHA256: "abc"},
		Kind:         TraceCounterexample,
		Violation:    "NoDoubleShip",
		Events: []Event{
			{Type: EventAction, Instance: InstanceRef{Actor: "server", Index: 1}, Action: "Pay",
				Params: map[string]Value{"id": Int(id, 2)}, Choices: []Value{Bool(true)}},
			{Type: EventCrash, Instance: InstanceRef{Actor: "server", Index: 0}},
			{Type: EventPartial, Instance: InstanceRef{Actor: "server", Index: 0}, Action: "Ship",
				Params: map[string]Value{"id": Int(id, 1), "fast": Bool(false)}, Cut: 1},
		},
	}
}

func TestTraceRoundTrip(t *testing.T) {
	s := testSchema()
	tr := sampleTrace()
	b, err := MarshalTraceIndent(tr)
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnmarshalTrace(s, b)
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if len(got.Events) != len(tr.Events) || got.Violation != tr.Violation || got.Twin != tr.Twin {
		t.Fatalf("mismatch: %+v", got)
	}
	for i := range tr.Events {
		if !EventsEqual(s, got.Events[i], tr.Events[i]) {
			t.Fatalf("event %d: %s vs %s", i, got.Events[i], tr.Events[i])
		}
	}
	id1, _ := TraceID(tr)
	id2, _ := TraceID(got)
	if id1 != id2 || len(id1) != 12 {
		t.Fatalf("ids %q %q", id1, id2)
	}
	b2, _ := MarshalTraceIndent(got)
	if string(b) != string(b2) {
		t.Fatalf("not stable:\n%s\n%s", b, b2)
	}
}

func TestTraceIDDivergencePrefix(t *testing.T) {
	tr := Trace{TraceVersion: TraceVersion, Kind: TraceDivergence, Path: "db"}
	id, err := TraceID(tr)
	if err != nil || !strings.HasPrefix(id, "divergence-") {
		t.Fatalf("%q %v", id, err)
	}
	b, _ := MarshalTrace(tr)
	if !strings.Contains(string(b), `"events":[]`) {
		t.Fatalf("empty events not encoded: %s", b)
	}
}

func TestUnmarshalTraceErrors(t *testing.T) {
	s := testSchema()
	cases := map[string]bool{ // input -> obsolete?
		`{"trace_version":1,"twin":{"name":"t","ir_sha256":"x"},"kind":"counterexample","violation":"I","events":[{"type":"action","instance":"server#0","action":"Gone","params":{}}]}`:                true,
		`{"trace_version":1,"twin":{"name":"t","ir_sha256":"x"},"kind":"counterexample","violation":"I","events":[{"type":"action","instance":"server#0","action":"Pay","params":{"id":1,"extra":2}}]}`: true,
		`{"trace_version":2,"twin":{"name":"t","ir_sha256":"x"},"kind":"counterexample","violation":"I","events":[]}`:                                                                                   false,
		`{"trace_version":1,"twin":{"name":"t","ir_sha256":"x"},"kind":"counterexample","events":[]}`:                                                                                                   false,
		`{"trace_version":1,"twin":{"name":"t","ir_sha256":"x"},"kind":"weird","events":[]}`:                                                                                                            false,
		`{"trace_version":1,"bogus":1}`: false,
	}
	for in, obsolete := range cases {
		_, err := UnmarshalTrace(s, []byte(in))
		if err == nil {
			t.Errorf("accepted %s", in)
			continue
		}
		if errors.Is(err, ErrTraceObsolete) != obsolete {
			t.Errorf("obsolete=%v for %s: %v", !obsolete, in, err)
		}
	}
}

func TestUnmarshalTraceStructure(t *testing.T) {
	s := testSchema()
	for _, in := range []string{
		`{"trace_version":1,"twin":{"name":"","ir_sha256":"x"},"kind":"counterexample","violation":"I","events":[]}`,
		`{"trace_version":1,"twin":{"name":"t","ir_sha256":"x"},"kind":"counterexample","violation":"I"}`,
		`{"trace_version":1,"twin":{"name":"t","ir_sha256":"x"},"kind":"counterexample","violation":"I","events":null}`,
		`{"trace_version":1,"twin":{"name":"t","ir_sha256":"x"},"kind":"divergence","events":[{"type":"crash","instance":"server#0"}]}`,
	} {
		if _, err := UnmarshalTrace(s, []byte(in)); err == nil {
			t.Errorf("accepted %s", in)
		}
	}
	if _, err := UnmarshalTrace(s, []byte(`{"trace_version":1,"twin":{"name":"t","ir_sha256":"x"},"kind":"divergence","events":[]}`)); err != nil {
		t.Errorf("step-zero divergence rejected: %v", err)
	}
}
