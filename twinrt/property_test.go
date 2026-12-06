package twinrt

import (
	"bytes"
	"testing"
)

// randomType builds a random small type from r for property tests.
func randomType(r *Rand, depth int) *TypeRef {
	k := r.Intn(9)
	if depth > 2 {
		k = r.Intn(4)
	}
	switch k {
	case 0:
		return BoolType()
	case 1:
		lo := int64(r.Intn(5)) - 2
		return IntType(lo, lo+int64(r.Intn(3)))
	case 2:
		return EnumType([]string{"a", "b", "c"}[:1+r.Intn(3)]...)
	case 3:
		return RefType("srv", 1+r.Intn(2))
	case 4:
		return RecordType(FieldRef{Name: "x", Type: *randomType(r, depth+1)}, FieldRef{Name: "y", Type: *randomType(r, depth+1)})
	case 5:
		return SetType(randomType(r, depth+2))
	case 6:
		return MapType(randomType(r, depth+2), randomType(r, depth+2))
	case 7:
		return SeqType(randomType(r, depth+2), 1+r.Intn(2))
	default:
		return OptType(randomType(r, depth+1))
	}
}

func smallRandomType(r *Rand) *TypeRef {
	for {
		t := randomType(r, 0)
		if c := t.Cardinality(); c.IsInt64() && c.Int64() <= 10000 {
			return t
		}
	}
}

func sampleValue(r *Rand, ty *TypeRef) Value {
	k := r.Intn(int(ty.Cardinality().Int64()))
	i := 0
	for v := range Domain(ty) {
		if i == k {
			return v
		}
		i++
	}
	return Value{}
}

// 10,000 random small types: enumeration is strictly increasing and its
// length equals Cardinality (PLAN.md Phase 2).
func TestPropertyRandomDomains(t *testing.T) {
	r := NewRand(1)
	for iter := 0; iter < 10000; iter++ {
		ty := smallRandomType(r)
		var prev Value
		n := int64(0)
		for v := range Domain(ty) {
			if n > 0 && Compare(prev, v) >= 0 {
				t.Fatalf("%s: not strictly increasing: %s then %s", ty, prev, v)
			}
			prev = v
			n++
		}
		if want := ty.Cardinality().Int64(); n != want {
			t.Fatalf("%s: enumerated %d, cardinality %d", ty, n, want)
		}
	}
}

// 10,000 random value pairs: Equal ⇔ equal encodings; JSON round-trips.
func TestPropertyRandomValues(t *testing.T) {
	r := NewRand(2)
	for iter := 0; iter < 10000; iter++ {
		ty := smallRandomType(r)
		a, b := sampleValue(r, ty), sampleValue(r, ty)
		if Equal(a, b) != bytes.Equal(EncodeValue(a), EncodeValue(b)) {
			t.Fatalf("%s: Equal/encoding disagree for %s / %s", ty, a, b)
		}
		js, err := a.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		back, err := ParseValue(ty, js)
		if err != nil || !Equal(a, back) {
			t.Fatalf("%s: %s round-tripped to %s (%v)", ty, js, back, err)
		}
	}
}
