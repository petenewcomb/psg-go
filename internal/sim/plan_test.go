// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim_test

import (
	"fmt"
	"testing"

	"github.com/petenewcomb/streampool/internal/sim"
	"github.com/stretchr/testify/assert"
)

// A plan is a pure function of its configuration and seed: the same seed
// regenerates the same plan, and another seed gives another plan.
func TestPlanIsAFunctionOfItsSeed(t *testing.T) {
	const seed = 123
	a := fmt.Sprintf("%#v", sim.NewPlan(sim.NewRand(seed), &sim.DefaultConfig))
	b := fmt.Sprintf("%#v", sim.NewPlan(sim.NewRand(seed), &sim.DefaultConfig))
	c := fmt.Sprintf("%#v", sim.NewPlan(sim.NewRand(seed+1), &sim.DefaultConfig))
	assert.Equal(t, a, b, "the same seed must regenerate the same plan")
	assert.NotEqual(t, a, c, "another seed must give another plan")
	assert.NotEmpty(t, a)
}

// Every seed derivation names a distinct unit, and a unit's children differ
// from it and from each other.
func TestDeriveSeed(t *testing.T) {
	seen := map[uint64]bool{}
	for _, seed := range []uint64{0, 1, 123, ^uint64(0)} {
		for i := range 8 {
			d := sim.DeriveSeed(seed, i)
			assert.NotEqual(t, seed, d)
			assert.False(t, seen[d], "derived seed collides: %#x", d)
			seen[d] = true
		}
	}
}
