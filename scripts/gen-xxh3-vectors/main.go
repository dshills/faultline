// Command gen-xxh3-vectors writes XXH3-128 reference test vectors for
// twinrt/internal/xxh3 using github.com/zeebo/xxh3 as the oracle.
//
// It lives in its own Go module so that the reference dependency never
// enters the root faultline module. Run from this directory:
//
//	go run . -out ../../twinrt/internal/xxh3/testdata/vectors.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/zeebo/xxh3"
)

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

func main() {
	out := flag.String("out", "../../twinrt/internal/xxh3/testdata/vectors.json", "output path")
	flag.Parse()

	lengths := make([]int, 0, 280)
	for n := 0; n <= 256; n++ {
		lengths = append(lengths, n)
	}
	lengths = append(lengths, 257, 300, 511, 512, 513, 1023, 1024, 1025, 1088, 2047, 2048, 2049, 4095, 4096, 4097, 10000, 1<<20)

	vs := make([]vector, 0, len(lengths))
	for _, n := range lengths {
		h := xxh3.Hash128(input(n))
		vs = append(vs, vector{Len: n, Hi: fmt.Sprintf("%016x", h.Hi), Lo: fmt.Sprintf("%016x", h.Lo)})
	}

	data, err := json.MarshalIndent(vs, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("wrote %d vectors to %s\n", len(vs), *out)
}
