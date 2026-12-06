package twinrt

import (
	"math"
	"math/big"
	"testing"
)

func TestDomainIntEndsAtMaxInt64(t *testing.T) {
	ty := IntType(math.MaxInt64-2, math.MaxInt64)
	n := 0
	for v := range Domain(ty) {
		n++
		if v.AsInt() < ty.Lo {
			t.Fatalf("wrapped to %d", v.AsInt())
		}
		if n > 3 {
			t.Fatal("enumeration did not stop at MaxInt64")
		}
	}
	if n != 3 {
		t.Fatalf("got %d values, want 3", n)
	}
}

func TestDomainSetLazyOnHugeElementDomain(t *testing.T) {
	ty := SetType(IntType(math.MinInt64, math.MaxInt64))
	n := 0
	for range Domain(ty) {
		n++
		if n == 5 {
			break
		}
	}
	if n != 5 {
		t.Fatalf("got %d", n)
	}
	m := MapType(IntType(0, math.MaxInt64), BoolType())
	n = 0
	for range Domain(m) {
		n++
		if n == 5 {
			break
		}
	}
	if n != 5 {
		t.Fatalf("got %d", n)
	}
}

func TestCardinalityEdges(t *testing.T) {
	full := IntType(math.MinInt64, math.MaxInt64).Cardinality()
	want := new(big.Int).Lsh(big.NewInt(1), 64)
	if full.Cmp(want) != 0 {
		t.Fatalf("full int64 range = %s", full)
	}
	if c := IntType(0, math.MaxInt64).Cardinality(); c.Sign() <= 0 {
		t.Fatalf("int[0..max] = %s", c)
	}
	if c := SetType(IntType(math.MinInt64, math.MaxInt64)).Cardinality(); c.Cmp(cardCap) != 0 {
		t.Fatalf("huge set not saturated: bitlen %d", c.BitLen())
	}
	if c := SeqType(EnumType("a"), math.MaxInt32).Cardinality(); c.Int64() != math.MaxInt32+1 {
		t.Fatalf("seq of unit = %s", c)
	}
	if c := SeqType(IntType(0, 2), 3).Cardinality(); c.Int64() != 1+3+9+27 {
		t.Fatalf("seq<int[0..2],3> = %s", c)
	}
}

func TestEnumTypeCopiesMembers(t *testing.T) {
	m := []string{"a", "b"}
	ty := EnumType(m...)
	m[0] = "z"
	if ty.Enum[0] != "a" {
		t.Fatal("EnumType retained caller slice")
	}
}

func TestRefOutOfRangePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	Ref(RefType("node", 2), 2)
}

func TestParseValueTrailingData(t *testing.T) {
	if _, err := ParseValue(BoolType(), []byte("true false")); err == nil {
		t.Fatal("accepted trailing data")
	}
	if _, err := ParseValue(BoolType(), []byte(" true \n")); err != nil {
		t.Fatalf("rejected whitespace: %v", err)
	}
}

func TestChoiceAtNegative(t *testing.T) {
	if _, ok := (Event{}).ChoiceAt(-1, BoolType()); ok {
		t.Fatal("negative index ok")
	}
}

func TestParseEventStrictness(t *testing.T) {
	s := testSchema()
	if _, err := ParseEvent(s, []byte(`{"type":"action","instance":"server#0","action":"Nope"}`)); err == nil {
		t.Fatal("unknown action without params accepted")
	}
	if _, err := ParseEvent(s, []byte(`{"type":"action","instance":"server#0","action":"Pay","params":{"id":1}} {}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
}

func TestCompareEventsUsesParsedChoices(t *testing.T) {
	s := testSchema()
	a, err := ParseEvent(s, []byte(`{"type":"action","instance":"server#0","action":"Pay","params":{"id":1},"choices":[true]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseEvent(s, []byte(`{"type":"action","instance":"server#0","action":"Pay","params":{"id":1},"choices":[false]}`))
	if err != nil {
		t.Fatal(err)
	}
	if EventsEqual(s, a, b) {
		t.Fatal("parsed events with different choices compare equal")
	}
	orig := Event{Type: EventAction, Instance: InstanceRef{Actor: "server"}, Action: "Pay",
		Params: map[string]Value{"id": Int(IntType(0, 2), 1)}, Choices: []Value{Bool(true)}}
	if !EventsEqual(s, a, orig) {
		t.Fatal("parsed event differs from in-memory original")
	}
}

func TestParseEventRejectsIncomplete(t *testing.T) {
	s := testSchema()
	bad := []string{
		`{"type":"action","action":"Pay","params":{"id":1}}`,
		`{"type":"action","instance":"server#0","action":"Ship","params":{"id":1}}`,
		`{"type":"action","instance":"client#0","action":"Pay","params":{"id":1}}`,
		`{"type":"action","instance":"server#5","action":"Pay","params":{"id":1}}`,
		`{"type":"crash"}`,
		`{"type":"global_crash","instance":"server#0"}`,
		`{"type":"drop"}`,
		`{"type":"drop","message":{"channel":"nope","sender":"client#0","dest":"server#0","position":0}}`,
		`{"type":"crash","instance":"server#0","cut":2}`,
	}
	for _, in := range bad {
		if _, err := ParseEvent(s, []byte(in)); err == nil {
			t.Errorf("accepted %s", in)
		}
	}
	good := []string{
		`{"type":"crash","instance":"server#1"}`,
		`{"type":"global_crash"}`,
		`{"type":"drop","message":{"channel":"requests","sender":"client#0","dest":"server#0","position":0}}`,
	}
	for _, in := range good {
		if _, err := ParseEvent(s, []byte(in)); err != nil {
			t.Errorf("rejected %s: %v", in, err)
		}
	}
}

func TestParseValueDuplicateMembers(t *testing.T) {
	o := OptType(BoolType())
	if _, err := ParseValue(o, []byte(`{"some":true,"some":false}`)); err == nil {
		t.Fatal("duplicate member accepted")
	}
	r := RecordType(FieldRef{Name: "a", Type: *BoolType()})
	if _, err := ParseValue(SeqType(r, 2), []byte(`[{"a":true},{"a":false,"a":true}]`)); err == nil {
		t.Fatal("nested duplicate accepted")
	}
	if _, err := ParseValue(SetType(IntType(0, 9)), []byte(`[3,1,3]`)); err == nil {
		t.Fatal("duplicate set element accepted")
	}
	v, err := ParseValue(SetType(IntType(0, 9)), []byte(`[3,1,2]`))
	if err != nil || v.String() != SetOf(SetType(IntType(0, 9)), Int(IntType(0, 9), 1), Int(IntType(0, 9), 2), Int(IntType(0, 9), 3)).String() {
		t.Fatalf("set parse: %v %v", v, err)
	}
}

func TestBoolEncodingConsistent(t *testing.T) {
	var a, b Encoder
	a.Bool(true)
	b.Value(Bool(true))
	if string(a.Bytes()) != string(b.Bytes()) {
		t.Fatalf("Bool %x vs Value %x", a.Bytes(), b.Bytes())
	}
}

func TestConforms(t *testing.T) {
	i := IntType(0, 3)
	if !Conforms(Int(i, 2), i) || Conforms(Int(IntType(0, 9), 7), i) {
		t.Fatal("int conformance")
	}
	e := Event{Choices: []Value{Int(IntType(0, 9), 7)}}
	if _, ok := e.ChoiceAt(0, i); ok {
		t.Fatal("out-of-range decoded choice accepted")
	}
}

func TestParseEventFieldsPerType(t *testing.T) {
	s := testSchema()
	for _, in := range []string{
		`{"type":"global_crash","action":"Pay"}`,
		`{"type":"crash","instance":"server#0","choices":[true]}`,
		`{"type":"action","instance":"server#0","action":"Pay","params":{"id":1},"message":{"channel":"requests","sender":"client#0","dest":"server#0","position":0}}`,
		`{"type":"partial","instance":"server#0","action":"Ship","params":{"id":1},"cut":1}`,
	} {
		if _, err := ParseEvent(s, []byte(in)); err == nil {
			t.Errorf("accepted %s", in)
		}
	}
}
