package twinrt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func testSchema() *Schema {
	id := IntType(0, 2)
	return &Schema{
		Name:     "t",
		Actors:   []ActorSchema{{Name: "client", Count: 2}, {Name: "server", Count: 2}},
		Channels: []string{"requests", "replies"},
		Actions: []ActionSchema{
			{Name: "Pay", Actor: "server", Params: []FieldRef{{Name: "id", Type: *id}}},
			{Name: "Ship", Actor: "server", Params: []FieldRef{{Name: "id", Type: *id}, {Name: "fast", Type: *BoolType()}}},
		},
	}
}

func TestCompareEventsCanonicalOrder(t *testing.T) {
	s := testSchema()
	id := s.Action("Pay").Param("id")
	srv := func(i int) InstanceRef { return InstanceRef{Actor: "server", Index: i} }
	ordered := []Event{
		{Type: EventAction, Action: "Pay", Instance: srv(0), Params: map[string]Value{"id": Int(id, 0)}},
		{Type: EventAction, Action: "Pay", Instance: srv(0), Params: map[string]Value{"id": Int(id, 1)}},
		{Type: EventAction, Action: "Pay", Instance: srv(1), Params: map[string]Value{"id": Int(id, 0)}},
		{Type: EventAction, Action: "Ship", Instance: srv(0), Params: map[string]Value{"id": Int(id, 0), "fast": Bool(false)}},
		{Type: EventAction, Action: "Ship", Instance: srv(0), Params: map[string]Value{"id": Int(id, 0), "fast": Bool(true)}},
		{Type: EventCrash, Instance: srv(0)},
		{Type: EventCrash, Instance: srv(1)},
		{Type: EventRestart, Instance: srv(0)},
		{Type: EventPartial, Action: "Pay", Instance: srv(0), Params: map[string]Value{"id": Int(id, 0)}, Cut: 1},
		{Type: EventGlobalCrash},
		{Type: EventDrop, Message: &MessageRef{Channel: "requests", Sender: InstanceRef{Actor: "client", Index: 0}, Dest: srv(0)}},
		{Type: EventDrop, Message: &MessageRef{Channel: "replies", Sender: srv(0), Dest: InstanceRef{Actor: "client", Index: 0}}},
		{Type: EventDuplicate, Message: &MessageRef{Channel: "requests", Sender: InstanceRef{Actor: "client", Index: 0}, Dest: srv(0)}},
		{Type: EventReorder, Message: &MessageRef{Channel: "requests", Sender: InstanceRef{Actor: "client", Index: 0}, Dest: srv(0), Position: 1}},
	}
	shuffled := append([]Event(nil), ordered...)
	for i := range shuffled {
		j := (i * 7) % len(shuffled)
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	}
	sort.SliceStable(shuffled, func(i, j int) bool { return CompareEvents(s, shuffled[i], shuffled[j]) < 0 })
	for i := range ordered {
		if !EventsEqual(s, ordered[i], shuffled[i]) {
			t.Fatalf("position %d: got %s want %s", i, shuffled[i], ordered[i])
		}
	}
}

func TestEventJSONRoundTrip(t *testing.T) {
	s := testSchema()
	id := s.Action("Ship").Param("id")
	e := Event{
		Type: EventPartial, Action: "Ship", Instance: InstanceRef{Actor: "server", Index: 1},
		Params:  map[string]Value{"id": Int(id, 2), "fast": Bool(true)},
		Choices: []Value{Bool(true), Int(IntType(0, 3), 2)},
		Cut:     1,
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseEvent(s, b)
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if back.Cut != 1 || back.Instance != e.Instance || !Equal(back.Params["id"], e.Params["id"]) || back.NumChoices() != 2 {
		t.Fatalf("round trip lost data: %s", b)
	}
	c, ok := back.ChoiceAt(1, IntType(0, 3))
	if !ok || c.AsInt() != 2 {
		t.Fatal("choice decode")
	}
	b2, _ := json.Marshal(back)
	if string(b) != string(b2) {
		t.Fatalf("re-marshal differs:\n%s\n%s", b, b2)
	}
	if _, err := ParseEvent(s, []byte(`{"type":"bogus"}`)); err == nil {
		t.Fatal("unknown type accepted")
	}
}

type randVector struct {
	Master uint64   `json:"master"`
	Run    int      `json:"run"`
	Values []uint64 `json:"values"`
}

// TestRandVectors pins the generator output; explore and conformance assert
// the same file so both consumers draw identical sequences.
func TestRandVectors(t *testing.T) {
	path := filepath.Join("testdata", "rand-vectors.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		var vs []randVector
		for _, p := range [][2]uint64{{0, 0}, {1, 0}, {1, 1}, {8823114, 4120}} {
			r := ForRun(p[0], int(p[1]))
			v := randVector{Master: p[0], Run: int(p[1])}
			for i := 0; i < 64; i++ {
				v.Values = append(v.Values, r.Uint64())
			}
			vs = append(vs, v)
		}
		b, _ := json.MarshalIndent(vs, "", " ")
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checkRandVectors(t, path)
}

// checkRandVectors asserts ForRun against a vectors file.
func checkRandVectors(t interface {
	Helper()
	Fatalf(string, ...any)
}, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (run twinrt tests with UPDATE_GOLDEN=1)", path, err)
	}
	var vs []randVector
	if err := json.Unmarshal(b, &vs); err != nil {
		t.Fatalf("%v", err)
	}
	for _, v := range vs {
		r := ForRun(v.Master, v.Run)
		for i, want := range v.Values {
			if got := r.Uint64(); got != want {
				t.Fatalf("ForRun(%d,%d)[%d] = %d, want %d", v.Master, v.Run, i, got, want)
			}
		}
	}
}

func TestRandIntnUniformBounds(t *testing.T) {
	r := NewRand(1)
	counts := make([]int, 7)
	for i := 0; i < 70000; i++ {
		counts[r.Intn(7)]++
	}
	for i, c := range counts {
		if c < 9000 || c > 11000 {
			t.Fatalf("bucket %d count %d", i, c)
		}
	}
}
