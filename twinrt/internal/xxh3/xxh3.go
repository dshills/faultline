// Package xxh3 is a pure-Go, standard-library-only implementation of the
// 128-bit XXH3 hash (XXH3_128bits with the default secret and seed 0).
//
// Output matches the reference xxHash implementation bit-for-bit on every
// platform: all multi-byte reads are little-endian via encoding/binary, and no
// unsafe, assembly, or CPU feature detection is used.
package xxh3

import (
	"encoding/binary"
	"math/bits"
)

const (
	prime32x1 = 0x9E3779B1
	prime32x2 = 0x85EBCA77
	prime32x3 = 0xC2B2AE3D

	prime64x1 = 0x9E3779B185EBCA87
	prime64x2 = 0xC2B2AE3D27D4EB4F
	prime64x3 = 0x165667B19E3779F9
	prime64x4 = 0x85EBCA77C2B2AE63
	prime64x5 = 0x27D4EB2F165667C5

	primeMx2 = 0x9FB21C651E98DF25

	stripeLen          = 64
	secretConsumeRate  = 8
	accNB              = stripeLen / 8
	secretSize         = 192
	secretSizeMin      = 136
	midSizeMax         = 240
	midSizeStartOffset = 3
	midSizeLastOffset  = 17
	secretLastAccStart = 7
	secretMergeStart   = 11

	stripesPerBlock = (secretSize - stripeLen) / secretConsumeRate
	blockLen        = stripeLen * stripesPerBlock
)

// kSecret is the default XXH3 secret (XXH3_kSecret in xxhash.h).
var kSecret = [secretSize]byte{
	0xb8, 0xfe, 0x6c, 0x39, 0x23, 0xa4, 0x4b, 0xbe, 0x7c, 0x01, 0x81, 0x2c, 0xf7, 0x21, 0xad, 0x1c,
	0xde, 0xd4, 0x6d, 0xe9, 0x83, 0x90, 0x97, 0xdb, 0x72, 0x40, 0xa4, 0xa4, 0xb7, 0xb3, 0x67, 0x1f,
	0xcb, 0x79, 0xe6, 0x4e, 0xcc, 0xc0, 0xe5, 0x78, 0x82, 0x5a, 0xd0, 0x7d, 0xcc, 0xff, 0x72, 0x21,
	0xb8, 0x08, 0x46, 0x74, 0xf7, 0x43, 0x24, 0x8e, 0xe0, 0x35, 0x90, 0xe6, 0x81, 0x3a, 0x26, 0x4c,
	0x3c, 0x28, 0x52, 0xbb, 0x91, 0xc3, 0x00, 0xcb, 0x88, 0xd0, 0x65, 0x8b, 0x1b, 0x53, 0x2e, 0xa3,
	0x71, 0x64, 0x48, 0x97, 0xa2, 0x0d, 0xf9, 0x4e, 0x38, 0x19, 0xef, 0x46, 0xa9, 0xde, 0xac, 0xd8,
	0xa8, 0xfa, 0x76, 0x3f, 0xe3, 0x9c, 0x34, 0x3f, 0xf9, 0xdc, 0xbb, 0xc7, 0xc7, 0x0b, 0x4f, 0x1d,
	0x8a, 0x51, 0xe0, 0x4b, 0xcd, 0xb4, 0x59, 0x31, 0xc8, 0x9f, 0x7e, 0xc9, 0xd9, 0x78, 0x73, 0x64,
	0xea, 0xc5, 0xac, 0x83, 0x34, 0xd3, 0xeb, 0xc3, 0xc5, 0x81, 0xa0, 0xff, 0xfa, 0x13, 0x63, 0xeb,
	0x17, 0x0d, 0xdd, 0x51, 0xb7, 0xf0, 0xda, 0x49, 0xd3, 0x16, 0x55, 0x26, 0x29, 0xd4, 0x68, 0x9e,
	0x2b, 0x16, 0xbe, 0x58, 0x7d, 0x47, 0xa1, 0xfc, 0x8f, 0xf8, 0xb8, 0xd1, 0x7a, 0xd0, 0x31, 0xce,
	0x45, 0xcb, 0x3a, 0x8f, 0x95, 0x16, 0x04, 0x28, 0xaf, 0xd7, 0xfb, 0xca, 0xbb, 0x4b, 0x40, 0x7e,
}

// Hash128 returns the XXH3 128-bit hash of b (default secret, seed 0) as its
// high and low 64-bit halves.
func Hash128(b []byte) (hi, lo uint64) {
	n := len(b)
	switch {
	case n <= 16:
		return len0to16(b)
	case n <= 128:
		return len17to128(b)
	case n <= midSizeMax:
		return len129to240(b)
	default:
		return hashLong(b)
	}
}

// Sum128 returns the canonical (big-endian) form of the XXH3 128-bit hash of
// b: the high half followed by the low half, as XXH128_canonicalFromHash.
func Sum128(b []byte) [16]byte {
	hi, lo := Hash128(b)
	var out [16]byte
	binary.BigEndian.PutUint64(out[0:8], hi)
	binary.BigEndian.PutUint64(out[8:16], lo)
	return out
}

func le32(b []byte, i int) uint32 { return binary.LittleEndian.Uint32(b[i:]) }
func le64(b []byte, i int) uint64 { return binary.LittleEndian.Uint64(b[i:]) }

func secret64(i int) uint64 { return binary.LittleEndian.Uint64(kSecret[i:]) }

func mulFold64(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return hi ^ lo
}

// xxh64Avalanche is XXH64_avalanche.
func xxh64Avalanche(h uint64) uint64 {
	h ^= h >> 33
	h *= prime64x2
	h ^= h >> 29
	h *= prime64x3
	h ^= h >> 32
	return h
}

// xxh3Avalanche is XXH3_avalanche.
func xxh3Avalanche(h uint64) uint64 {
	h ^= h >> 37
	h *= 0x165667919E3779F9
	h ^= h >> 32
	return h
}

func len0to16(b []byte) (hi, lo uint64) {
	n := len(b)
	switch {
	case n > 8:
		return len9to16(b)
	case n >= 4:
		return len4to8(b)
	case n > 0:
		return len1to3(b)
	default:
		lo = xxh64Avalanche(secret64(64) ^ secret64(72))
		hi = xxh64Avalanche(secret64(80) ^ secret64(88))
		return hi, lo
	}
}

func len1to3(b []byte) (hi, lo uint64) {
	n := len(b)
	c1 := uint32(b[0])
	c2 := uint32(b[n>>1])
	c3 := uint32(b[n-1])
	combinedl := c1<<16 | c2<<24 | c3 | uint32(n)<<8
	combinedh := bits.RotateLeft32(bits.ReverseBytes32(combinedl), 13)
	bitflipl := uint64(le32(kSecret[:], 0) ^ le32(kSecret[:], 4))
	bitfliph := uint64(le32(kSecret[:], 8) ^ le32(kSecret[:], 12))
	lo = xxh64Avalanche(uint64(combinedl) ^ bitflipl)
	hi = xxh64Avalanche(uint64(combinedh) ^ bitfliph)
	return hi, lo
}

func len4to8(b []byte) (hi, lo uint64) {
	n := len(b)
	inputLo := uint64(le32(b, 0))
	inputHi := uint64(le32(b, n-4))
	input64 := inputLo + inputHi<<32
	bitflip := secret64(16) ^ secret64(24)
	keyed := input64 ^ bitflip

	mHi, mLo := bits.Mul64(keyed, prime64x1+uint64(n)<<2)
	mHi += mLo << 1
	mLo ^= mHi >> 3

	mLo ^= mLo >> 35
	mLo *= primeMx2
	mLo ^= mLo >> 28
	return xxh3Avalanche(mHi), mLo
}

func len9to16(b []byte) (hi, lo uint64) {
	n := len(b)
	bitflipl := secret64(32) ^ secret64(40)
	bitfliph := secret64(48) ^ secret64(56)
	inputLo := le64(b, 0)
	inputHi := le64(b, n-8)

	mHi, mLo := bits.Mul64(inputLo^inputHi^bitflipl, prime64x1)
	mLo += uint64(n-1) << 54
	inputHi ^= bitfliph
	mHi += inputHi + uint64(uint32(inputHi))*(prime32x2-1)
	mLo ^= bits.ReverseBytes64(mHi)

	hHi, hLo := bits.Mul64(mLo, prime64x2)
	hHi += mHi * prime64x2
	return xxh3Avalanche(hHi), xxh3Avalanche(hLo)
}

// mix16B is XXH3_mix16B with seed 0.
func mix16B(b []byte, i, s int) uint64 {
	return mulFold64(le64(b, i)^secret64(s), le64(b, i+8)^secret64(s+8))
}

// mix32B is XXH128_mix32B with seed 0: in1 and in2 are offsets into b of two
// 16-byte inputs, s is the secret offset.
func mix32B(accHi, accLo uint64, b []byte, in1, in2, s int) (hi, lo uint64) {
	accLo += mix16B(b, in1, s)
	accLo ^= le64(b, in2) + le64(b, in2+8)
	accHi += mix16B(b, in2, s+16)
	accHi ^= le64(b, in1) + le64(b, in1+8)
	return accHi, accLo
}

// finalize128 applies the shared 17..240-byte finalization.
func finalize128(accHi, accLo uint64, n int) (hi, lo uint64) {
	lo = accLo + accHi
	hi = accLo*prime64x1 + accHi*prime64x4 + uint64(n)*prime64x2
	return -xxh3Avalanche(hi), xxh3Avalanche(lo)
}

func len17to128(b []byte) (hi, lo uint64) {
	n := len(b)
	accLo := uint64(n) * prime64x1
	var accHi uint64
	if n > 32 {
		if n > 64 {
			if n > 96 {
				accHi, accLo = mix32B(accHi, accLo, b, 48, n-64, 96)
			}
			accHi, accLo = mix32B(accHi, accLo, b, 32, n-48, 64)
		}
		accHi, accLo = mix32B(accHi, accLo, b, 16, n-32, 32)
	}
	accHi, accLo = mix32B(accHi, accLo, b, 0, n-16, 0)
	return finalize128(accHi, accLo, n)
}

func len129to240(b []byte) (hi, lo uint64) {
	n := len(b)
	accLo := uint64(n) * prime64x1
	var accHi uint64
	for i := 32; i < 160; i += 32 {
		accHi, accLo = mix32B(accHi, accLo, b, i-32, i-16, i-32)
	}
	accLo = xxh3Avalanche(accLo)
	accHi = xxh3Avalanche(accHi)
	for i := 160; i <= n; i += 32 {
		accHi, accLo = mix32B(accHi, accLo, b, i-32, i-16, midSizeStartOffset+i-160)
	}
	// Final 32 bytes, inputs swapped; seed is 0 so the negated seed is 0 too.
	accHi, accLo = mix32B(accHi, accLo, b, n-16, n-32, secretSizeMin-midSizeLastOffset-16)
	return finalize128(accHi, accLo, n)
}

// accumulate512 is the scalar XXH3_accumulate_512 over the stripe at b[in:]
// using the secret at offset s.
func accumulate512(acc *[accNB]uint64, b []byte, in, s int) {
	for i := 0; i < accNB; i++ {
		dataVal := le64(b, in+8*i)
		dataKey := dataVal ^ secret64(s+8*i)
		acc[i^1] += dataVal
		acc[i] += uint64(uint32(dataKey)) * (dataKey >> 32)
	}
}

// scramble is the scalar XXH3_scrambleAcc using the secret at offset s.
func scramble(acc *[accNB]uint64, s int) {
	for i := 0; i < accNB; i++ {
		a := acc[i]
		a ^= a >> 47
		a ^= secret64(s + 8*i)
		a *= prime32x1
		acc[i] = a
	}
}

func mergeAccs(acc *[accNB]uint64, s int, start uint64) uint64 {
	result := start
	for i := 0; i < 4; i++ {
		result += mulFold64(acc[2*i]^secret64(s+16*i), acc[2*i+1]^secret64(s+16*i+8))
	}
	return xxh3Avalanche(result)
}

func hashLong(b []byte) (hi, lo uint64) {
	n := len(b)
	acc := [accNB]uint64{
		prime32x3, prime64x1, prime64x2, prime64x3,
		prime64x4, prime32x2, prime64x5, prime32x1,
	}

	nbBlocks := (n - 1) / blockLen
	for blk := 0; blk < nbBlocks; blk++ {
		base := blk * blockLen
		for st := 0; st < stripesPerBlock; st++ {
			accumulate512(&acc, b, base+st*stripeLen, st*secretConsumeRate)
		}
		scramble(&acc, secretSize-stripeLen)
	}

	// Last partial block.
	base := nbBlocks * blockLen
	nbStripes := ((n - 1) - base) / stripeLen
	for st := 0; st < nbStripes; st++ {
		accumulate512(&acc, b, base+st*stripeLen, st*secretConsumeRate)
	}

	// Last stripe.
	accumulate512(&acc, b, n-stripeLen, secretSize-stripeLen-secretLastAccStart)

	lo = mergeAccs(&acc, secretMergeStart, uint64(n)*prime64x1)
	hi = mergeAccs(&acc, secretSize-stripeLen-secretMergeStart, ^(uint64(n) * prime64x2))
	return hi, lo
}
