package twinrt

import "github.com/dshills/faultline/twinrt/internal/rng"

// Rand is the deterministic random source used by exploration, shrinking,
// and conformance (PLAN.md D6). Sequences depend only on the seed.
type Rand struct{ src *rng.Source }

// NewRand returns a generator for seed.
func NewRand(seed uint64) *Rand { return &Rand{src: rng.New(seed)} }

// RunSeed returns the seed of run i under master seed m:
// splitmix64(m + i) (§5.3).
func RunSeed(master uint64, i int) uint64 { return rng.SplitMix64(master + uint64(i)) }

// ForRun returns the generator for run i under master seed m.
func ForRun(master uint64, i int) *Rand { return NewRand(RunSeed(master, i)) }

// Uint64 returns 64 random bits.
func (r *Rand) Uint64() uint64 { return r.src.Uint64() }

// Intn returns a uniform int in [0, n); n must be > 0.
func (r *Rand) Intn(n int) int { return int(r.src.Uint64n(uint64(n))) }

// Pick is Intn, named for choosing among n alternatives.
func (r *Rand) Pick(n int) int { return r.Intn(n) }

// Float64 returns a uniform float in [0, 1).
func (r *Rand) Float64() float64 { return float64(r.src.Uint64()>>11) / (1 << 53) }

// Bool returns true with probability p.
func (r *Rand) Bool(p float64) bool { return r.Float64() < p }
