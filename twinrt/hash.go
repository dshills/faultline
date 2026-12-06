package twinrt

import (
	"encoding/hex"

	"github.com/dshills/faultline/twinrt/internal/xxh3"
)

// Hash is a 128-bit state hash (xxh3-128, fixed per twinrt major version).
type Hash struct{ Hi, Lo uint64 }

// Hash128 hashes b with xxh3-128.
func Hash128(b []byte) Hash {
	hi, lo := xxh3.Hash128(b)
	return Hash{Hi: hi, Lo: lo}
}

// String renders the hash as 32 lowercase hex digits.
func (h Hash) String() string {
	var b [16]byte
	for i := 0; i < 8; i++ {
		b[i] = byte(h.Hi >> (56 - 8*i))
		b[8+i] = byte(h.Lo >> (56 - 8*i))
	}
	return hex.EncodeToString(b[:])
}
