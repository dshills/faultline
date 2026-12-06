package twinrt

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// typeGen builds small random types for property tests.
func smallTypes() []*TypeRef {
	e3 := EnumType("a", "b", "c")
	i3 := IntType(-1, 1)
	ref := RefType("server", 2)
	rec := RecordType(FieldRef{Name: "st", Type: *e3}, FieldRef{Name: "n", Type: *IntType(0, 2)})
	return []*TypeRef{
		BoolType(), i3, IntType(0, 9), e3, ref, rec,
		SetType(e3), SetType(ref), MapType(IntType(0, 2), BoolType()),
		SeqType(BoolType(), 3), OptType(e3), OptType(ref),
		RecordType(FieldRef{Name: "s", Type: *SetType(BoolType())}, FieldRef{Name: "o", Type: *OptType(i3)}),
		MapType(e3, SeqType(BoolType(), 2)),
	}
}

func TestDomainOrderAndCardinality(t *testing.T) {
	for _, ty := range smallTypes() {
		card := ty.Cardinality()
		if card.Cmp(big.NewInt(10000)) > 0 {
			t.Fatalf("%s: test type too large (%s)", ty, card)
		}
		var prev Value
		n := 0
		for v := range Domain(ty) {
			if n > 0 && Compare(prev, v) >= 0 {
				t.Fatalf("%s: domain not strictly increasing at %d: %s then %s", ty, n, prev, v)
			}
			prev = v
			n++
		}
		if int64(n) != card.Int64() {
			t.Fatalf("%s: enumerated %d values, cardinality %s", ty, n, card)
		}
	}
}

func TestDomainEarlyStop(t *testing.T) {
	big := SeqType(IntType(0, 1000), 30) // astronomically large; must stay lazy
	n := 0
	for range Domain(big) {
		n++
		if n == 5 {
			break
		}
	}
	if n != 5 {
		t.Fatal("early stop failed")
	}
}

func TestEncodingMatchesEquality(t *testing.T) {
	for _, ty := range smallTypes() {
		var vals []Value
		for v := range Domain(ty) {
			vals = append(vals, v)
			if len(vals) == 300 {
				break
			}
		}
		seen := map[string]Value{}
		for _, v := range vals {
			k := string(EncodeValue(v))
			if prev, ok := seen[k]; ok && !Equal(prev, v) {
				t.Fatalf("%s: distinct values %s and %s share encoding", ty, prev, v)
			}
			seen[k] = v
		}
		if len(seen) != len(vals) {
			t.Fatalf("%s: %d values but %d encodings", ty, len(vals), len(seen))
		}
	}
}

func TestJSONRoundTrip(t *testing.T) {
	for _, ty := range smallTypes() {
		for v := range Domain(ty) {
			b, err := v.MarshalJSON()
			if err != nil {
				t.Fatalf("%s: marshal %s: %v", ty, v, err)
			}
			back, err := ParseValue(ty, b)
			if err != nil {
				t.Fatalf("%s: parse %s: %v", ty, b, err)
			}
			if !Equal(v, back) {
				t.Fatalf("%s: round trip %s -> %s -> %s", ty, v, b, back)
			}
		}
	}
}

func TestJSONGolden(t *testing.T) {
	e := EnumType("pending", "paid")
	ref := RefType("client", 2)
	rec := RecordType(FieldRef{Name: "status", Type: *e}, FieldRef{Name: "amount", Type: *IntType(0, 3)})
	optRef := OptType(ref)
	cases := []struct {
		name string
		v    Value
	}{
		{"bool", Bool(true)},
		{"int_negative", Int(IntType(-5, 5), -3)},
		{"enum", EnumNamed(e, "paid")},
		{"ref", Ref(ref, 1)},
		{"ref_none", NoneRef(ref)},
		{"record", Record(rec, EnumNamed(e, "paid"), Int(IntType(0, 3), 2))},
		{"set", SetOf(SetType(IntType(0, 5)), Int(IntType(0, 5), 4), Int(IntType(0, 5), 1))},
		{"map", EmptyMap(MapType(IntType(0, 2), e)).MapSet(Int(IntType(0, 2), 2), EnumNamed(e, "paid")).MapSet(Int(IntType(0, 2), 0), EnumNamed(e, "pending"))},
		{"seq", SeqOf(SeqType(BoolType(), 4), Bool(true), Bool(false))},
		{"opt_none", None(OptType(e))},
		{"opt_some", Some(OptType(e), EnumNamed(e, "pending"))},
		{"opt_ref_none", Some(optRef, NoneRef(ref))},
	}
	got := map[string]json.RawMessage{}
	for _, c := range cases {
		b, err := c.v.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		got[c.name] = b
	}
	out, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "values.golden.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(golden, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with UPDATE_GOLDEN=1)", err)
	}
	if !bytes.Equal(bytes.TrimSpace(want), bytes.TrimSpace(out)) {
		t.Fatalf("golden mismatch:\n%s\nwant\n%s", out, want)
	}
	if string(got["opt_ref_none"]) != `{"some":null}` || string(got["ref_none"]) != "null" {
		t.Fatalf("opt/ref none encoding wrong: %s %s", got["opt_ref_none"], got["ref_none"])
	}
}

func TestParseValueRejects(t *testing.T) {
	cases := []struct {
		ty   *TypeRef
		data string
	}{
		{IntType(0, 3), "4"},
		{IntType(0, 3), "1.5"},
		{EnumType("a"), `"b"`},
		{RefType("s", 2), `"s#2"`},
		{RefType("s", 2), `"t#0"`},
		{SeqType(BoolType(), 1), "[true,false]"},
		{SetType(BoolType()), "[true,true]"},
		{OptType(BoolType()), `{"other":true}`},
		{RecordType(FieldRef{Name: "a", Type: *BoolType()}), `{"b":true}`},
	}
	for _, c := range cases {
		if _, err := ParseValue(c.ty, []byte(c.data)); err == nil {
			t.Fatalf("%s: %s accepted", c.ty, c.data)
		}
	}
}

func TestConcurrentSchemasSerializeIndependently(t *testing.T) {
	a := EnumType("red", "green")
	b := EnumType("cat", "dog")
	ra := RefType("server", 3)
	rb := RefType("client", 3)
	var wg sync.WaitGroup
	errs := make(chan string, 200)
	for i := 0; i < 100; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			j1, _ := EnumAt(a, 1).MarshalJSON()
			j2, _ := Ref(ra, 2).MarshalJSON()
			if string(j1) != `"green"` || string(j2) != `"server#2"` {
				errs <- string(j1) + string(j2)
			}
		}()
		go func() {
			defer wg.Done()
			j1, _ := EnumAt(b, 1).MarshalJSON()
			j2, _ := Ref(rb, 2).MarshalJSON()
			if string(j1) != `"dog"` || string(j2) != `"client#2"` {
				errs <- string(j1) + string(j2)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
}

func TestValueSemantics(t *testing.T) {
	st := SetType(IntType(0, 5))
	s1 := SetOf(st, Int(IntType(0, 5), 1))
	s2 := s1.SetAdd(Int(IntType(0, 5), 2))
	if s1.Len() != 1 || s2.Len() != 2 {
		t.Fatal("SetAdd mutated receiver")
	}
	mt := MapType(IntType(0, 3), BoolType())
	m1 := EmptyMap(mt).MapSet(Int(IntType(0, 3), 1), Bool(true))
	m2 := m1.MapSet(Int(IntType(0, 3), 1), Bool(false))
	if !m1.MapGet(Int(IntType(0, 3), 1)).AsBool() || m2.MapGet(Int(IntType(0, 3), 1)).AsBool() {
		t.Fatal("MapSet mutated receiver")
	}
	if m1.MapGet(Int(IntType(0, 3), 3)).AsBool() {
		t.Fatal("absent key should read zero")
	}
	seq := SeqOf(SeqType(BoolType(), 2), Bool(true))
	seq2, ok := seq.Append(Bool(false))
	if !ok || seq.Len() != 1 || seq2.Len() != 2 {
		t.Fatal("Append semantics")
	}
	if _, ok := seq2.Append(Bool(true)); ok {
		t.Fatal("Append beyond MaxLen should fail")
	}
}

func TestZeroValues(t *testing.T) {
	cases := []struct {
		ty   *TypeRef
		want int64
	}{
		{IntType(2, 5), 2}, {IntType(-3, 4), 0}, {IntType(-5, -2), -5},
	}
	for _, c := range cases {
		if z := Zero(c.ty); z.AsInt() != c.want {
			t.Fatalf("%s zero = %d, want %d", c.ty, z.AsInt(), c.want)
		}
	}
	if !Zero(RefType("a", 2)).IsNone() || !Zero(OptType(BoolType())).IsNone() {
		t.Fatal("ref/opt zero should be none")
	}
}

func TestCanonicalJSON(t *testing.T) {
	b, err := CanonicalJSON(struct {
		Z int    `json:"z"`
		A string `json:"a"`
	}{Z: 1, A: "<x>"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"a":"<x>","z":1}` {
		t.Fatalf("got %s", b)
	}
}

func TestHash128Stable(t *testing.T) {
	h := Hash128(nil)
	if h.String() != "99aa06d3014798d86001c324468d497f" {
		t.Fatalf("xxh3-128 of empty = %s", h)
	}
}

func TestSourceFSComplete(t *testing.T) {
	for _, dir := range []string{".", "explore", "shrink", "conform"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			if _, err := fs.Stat(SourceFS, filepath.ToSlash(filepath.Join(dir, name))); err != nil {
				t.Errorf("SourceFS missing %s/%s", dir, name)
			}
		}
	}
	if _, err := fs.Stat(SourceFS, "internal/xxh3/xxh3.go"); err != nil {
		t.Error("SourceFS missing internal/xxh3")
	}
}
