// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

import (
	"math"
	"math/rand/v2"
)

// Rand is the source every plan draw comes from. A plan is a pure function of
// its configuration and the seed its Rand was made with, so a seed names a
// plan and regenerates it exactly; no draw log is kept and nothing shrinks.
type Rand struct {
	r *rand.Rand
}

// NewRand returns the source for the plan named by seed.
func NewRand(seed uint64) *Rand {
	return &Rand{r: rand.New(rand.NewPCG(seed, DeriveSeed(seed, 0)))} //nolint:gosec // reproducibility, not secrecy
}

// The splitmix64 finalizer's constants.
const (
	splitmixGamma = 0x9E3779B97F4A7C15
	splitmixMul1  = 0xBF58476D1CE4E5B9
	splitmixMul2  = 0x94D049BB133111EB
	splitmixSh1   = 30
	splitmixSh2   = 27
	splitmixSh3   = 31
)

// DeriveSeed names the index-th child of the unit named by seed: a lane of a
// run, a tuple of a lane, a plan of a tuple. It is a splitmix64 step, so
// children of one seed are unrelated to each other and to their parent.
func DeriveSeed(seed uint64, index int) uint64 {
	z := seed + (uint64(index)+1)*splitmixGamma //nolint:gosec // index is small and non-negative
	z = (z ^ (z >> splitmixSh1)) * splitmixMul1
	z = (z ^ (z >> splitmixSh2)) * splitmixMul2
	return z ^ (z >> splitmixSh3)
}

// IntRange draws uniformly from [lo, hi].
func (r *Rand) IntRange(lo, hi int) int {
	if hi <= lo {
		return lo
	}
	return lo + r.r.IntN(hi-lo+1)
}

// Float64 draws uniformly from [0, 1).
func (r *Rand) Float64() float64 { return r.r.Float64() }

// Permute shuffles s in place.
func Permute[T any](r *Rand, s []T) {
	r.r.Shuffle(len(s), func(i, j int) { s[i], s[j] = s[j], s[i] })
}

// aroundMedian draws from [lo, hi] so that med is the median: each half of
// the mass lies on its own side of med, and within a side the density is a
// half-triangle that peaks at med and reaches zero at the bound. A
// Min/Med/Max configuration therefore reads as it is written: the median
// setting is the typical value, and the bounds are reachable but rare.
func (r *Rand) aroundMedian(lo, med, hi float64) float64 {
	u := r.Float64()
	const half = 0.5
	if u < half {
		return lo + (med-lo)*math.Sqrt(u/half)
	}
	return hi - (hi-med)*math.Sqrt((1-u)/half)
}

// aroundMedianLog is aroundMedian in log space: the sides are measured in
// ratios, so a wide range below or above the median does not pull the draw
// toward the wider bound. lo must be positive.
func (r *Rand) aroundMedianLog(lo, med, hi float64) float64 {
	return math.Exp(r.aroundMedian(math.Log(lo), math.Log(med), math.Log(hi)))
}
