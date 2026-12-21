// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"testing"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/stretchr/testify/require"
)

// These cover the weighted limiter's core mechanic at the pool level: a
// reservation of weight w consumes w of the ceiling, and the weighted
// Discount policy (paused → wait, oversized → refuse). The dispatch wiring
// (weigher → heldPermit.weight) is covered end-to-end in
// weightedlimiter_test.go.

func TestWeightedSemaphore_WeightedReserve(t *testing.T) {
	chk := require.New(t)
	wl := NewWeightedSemaphore(5)
	p := wl.weightedPool()

	chk.Equal(3, p.TryReserve(3), "weight 3 fits under ceiling 5")
	p.ClaimPrivate(3)

	chk.Equal(2, p.TryReserve(3), "a second weight-3 would total 6 > 5: partial draw")
	// The partial draw registers; a full second admission must wait, not
	// refuse — the units it needs are in use and will release.
	var al permits.AccountList
	a, _ := al.Install(p)
	d := permits.NewDemand()
	p.Register(d, a, 3, 2, 0)
	chk.False(d.Satisfied())
	chk.NoError(d.Refused(), "in-use capacity re-drives: must wait, not refuse")

	p.Release(3)
	chk.True(d.Satisfied(), "the release delivers into the standing reservation")
	chk.Nil(p.ClaimRegistered(d))
	p.Release(3)
	d.Free()
	al.CloseAndSettle()
	al.Reset()
}

func TestWeightedSemaphore_OversizedRefuses(t *testing.T) {
	chk := require.New(t)
	wl := NewWeightedSemaphore(5)
	p := wl.weightedPool()

	// The lone-oversized pin (the eternal-wait regression): the arrival
	// draws the whole pot, registers short, and the registration's own
	// stillness consult judges the FOOTPRINT — refusing what can never fit.
	drawn := p.TryReserve(6)
	chk.Equal(5, drawn)
	var al permits.AccountList
	a, _ := al.Install(p)
	d := permits.NewDemand()
	p.Register(d, a, 6, drawn, 0)
	chk.ErrorIs(d.Refused(), ErrWeightExceedsCapacity,
		"weight 6 permanently exceeds ceiling 5: refuse, not wait")
	chk.False(d.Registered(), "the refusal retired the registration")
	chk.Equal(5, p.TryReserve(5), "the refused draw settled home")
	p.ReleaseReserved(5) // returns the probe draw (reserved, never claimed)

	d.Free()
	al.CloseAndSettle()
	al.Reset()
}

// The FULLY ACCOUNTED premise: a consult whose accounted sum disagrees with
// the resource's own checked-out count sees units in flight outside the
// pool's view, and the only sound answer is wait — in both directions,
// refuse only on exact equality.
func TestWeightedSemaphore_UnaccountedWaits(t *testing.T) {
	chk := require.New(t)
	r := &weightedSemaphoreResource{}
	r.maxConcurrency.Store(3)

	r.inFlight.AddUpTo(2, 3) // two units checked out, dark to the pool
	discount, err := r.Discount(2, 0)
	chk.Zero(discount)
	chk.NoError(err, "count mismatch: wait, even though the footprint would refuse")

	discount, err = r.Discount(2, 2) // exact: footprint 4 > 3 refuses
	chk.Zero(discount)
	chk.ErrorIs(err, ErrWeightExceedsCapacity)

	discount, err = r.Discount(1, 2) // exact: footprint 3 fits — wait for releases
	chk.Zero(discount)
	chk.NoError(err)

	r.maxConcurrency.Store(0) // paused: wait for a raise, never refuse
	r.inFlight.Decrement()
	r.inFlight.Decrement()
	discount, err = r.Discount(5, 0)
	chk.Zero(discount)
	chk.NoError(err)
}

func TestWeightedSemaphore_PausedWaits(t *testing.T) {
	chk := require.New(t)
	wl := NewWeightedSemaphore(0) // paused
	p := wl.weightedPool()

	chk.Zero(p.TryReserve(6))
	var al permits.AccountList
	a, _ := al.Install(p)
	d := permits.NewDemand()
	p.Register(d, a, 6, 0, 0)
	chk.NoError(d.Refused(), "paused (ceiling 0) waits for a raise — no per-unit refusal")
	chk.False(d.Satisfied())

	p.Depart(d, nil)
	d.Free()
	al.CloseAndSettle()
	al.Reset()
}

// WithWeightLimits records the weighted pool and the weigher on the op copy; WithLimits
// and WithWeightLimits are mutually exclusive single-limiter binders (multi-composition
// is a later follow-up).
func TestWithWeightLimits_BindsWeigher(t *testing.T) {
	chk := require.New(t)
	wl := NewWeightedSemaphore(4)
	base := NewFnLauncher(func(_ context.Context, _ int, _ error) error { return nil })

	bound := base.WithWeightLimits(NewWeightLimiter(wl, func(v int) int { return v * 2 }))
	chk.Len(bound.bindings, 1)
	chk.Same(wl.weightedPool(), bound.bindings[0].pool, "the weighted pool is bound")
	chk.NotNil(bound.bindings[0].weigh, "the weigher is recorded")
	chk.Equal(6, bound.bindings[0].weigh(3), "the recorded weigher is the one supplied")

	chk.Empty(base.bindings, "the original op copy is unmodified")
}
