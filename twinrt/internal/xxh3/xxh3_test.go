package xxh3

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Vectors in testdata/vectors.json are produced by scripts/gen-xxh3-vectors
// using github.com/zeebo/xxh3 as the reference oracle.
type vector struct {
	Len int    `json:"len"`
	Hi  string `json:"hi"`
	Lo  string `json:"lo"`
}

func input(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + 7)
	}
	return b
}

func loadVectors(t *testing.T) []vector {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "vectors.json"))
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var vs []vector
	if err := json.Unmarshal(data, &vs); err != nil {
		t.Fatalf("decode vectors: %v", err)
	}
	if len(vs) == 0 {
		t.Fatal("no vectors loaded")
	}
	return vs
}

func TestHash128Vectors(t *testing.T) {
	for _, v := range loadVectors(t) {
		t.Run(fmt.Sprintf("len=%d", v.Len), func(t *testing.T) {
			b := input(v.Len)
			hi, lo := Hash128(b)
			gotHi, gotLo := fmt.Sprintf("%016x", hi), fmt.Sprintf("%016x", lo)
			if gotHi != v.Hi || gotLo != v.Lo {
				t.Fatalf("Hash128(len=%d) = %s%s, want %s%s", v.Len, gotHi, gotLo, v.Hi, v.Lo)
			}

			sum := Sum128(b)
			if got := binary.BigEndian.Uint64(sum[:8]); got != hi {
				t.Errorf("Sum128 hi = %016x, want %016x", got, hi)
			}
			if got := binary.BigEndian.Uint64(sum[8:]); got != lo {
				t.Errorf("Sum128 lo = %016x, want %016x", got, lo)
			}
		})
	}
}

func TestHash128EmptyKnownValue(t *testing.T) {
	// XXH3_128bits("") from the reference implementation.
	hi, lo := Hash128(nil)
	if hi != 0x99aa06d3014798d8 || lo != 0x6001c324468d497f {
		t.Fatalf("Hash128(nil) = %016x%016x", hi, lo)
	}
}

func benchmarkHash128(b *testing.B, n int) {
	data := input(n)
	b.SetBytes(int64(n))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Hash128(data)
	}
}

func BenchmarkHash128_64B(b *testing.B)  { benchmarkHash128(b, 64) }
func BenchmarkHash128_4KiB(b *testing.B) { benchmarkHash128(b, 4096) }
