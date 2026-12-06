package rng

import "testing"

// Reference xoshiro256** output for state {1,2,3,4} (from the reference C
// implementation's documented first outputs).
func TestXoshiroReference(t *testing.T) {
	r := &Source{s: [4]uint64{1, 2, 3, 4}}
	want := []uint64{11520, 0, 1509978240, 1215971899390074240}
	for i, w := range want {
		if got := r.Uint64(); got != w {
			t.Fatalf("output %d: got %d want %d", i, got, w)
		}
	}
}

func TestSplitMix64Reference(t *testing.T) {
	// splitmix64 with state 0 yields 0xe220a8397b1dcdaf as its first output.
	if got := SplitMix64(0); got != 0xe220a8397b1dcdaf {
		t.Fatalf("got %#x", got)
	}
}
