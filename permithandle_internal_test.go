// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/workq"
)

// TestClaimMiss_ConvertsRanksAbove pins the run-boundary waiting rule: a
// joint admission whose claim misses at a lower rank parks as a claimant
// there, and the ranks above it — still private from the gate phase —
// convert to registered demands first, so their pools can drain them. The
// inversion this prevents: the claimant holds a higher rank's unit
// invisibly while waiting on the lower one, and a party holding the lower
// pool's unit while waiting on the higher one waits forever with it.
func TestClaimMiss_ConvertsRanksAbove(t *testing.T) {
	chk := require.New(t)
	a := NewSemaphore(1) // rank A — created first, the lower pool rank
	b := NewSemaphore(1) // rank B
	meta := newCtxMeta()

	head := heldPermitPool.Get()
	head.pool, head.weight, head.meta = a.pool, 1, meta
	rest := heldPermitPool.Get()
	rest.pool, rest.weight, rest.meta = b.pool, 1, meta
	head.rest = []*heldPermit{rest}

	// The gate phase, in canonical order: A drawn and converted to a
	// registered satisfied demand (as a later miss would leave it), B drawn
	// privately — invisible to B's ledger, as the fast path permits.
	chk.Equal(1, a.pool.TryReserve(1))
	head.state = holdPrivate
	head.convert(head.ensureStamp())
	chk.Equal(1, b.pool.TryReserve(1))
	rest.state = holdPrivate

	// Between gate and claim, A is drained: a parked party returning at A
	// misses, and the recall repays it from the head's patient balance. A is
	// now in use by that party.
	partyA := newCtxMeta()
	clA := a.pool.ClaimParked(partyA.ensureAccount(a.pool), 1, 0)
	chk.NotNil(clA)
	claimedA, err := a.pool.AwaitClaim(clA, deadline(3*time.Second))
	chk.NoError(err)
	chk.True(claimedA, "the recall repays the returner from the drained head")

	// The worker's claim: rank 1 misses at A and parks. The pin: rank 2's
	// private draw at B converts before the park, so a party returning at B
	// is repaid by B's recall — without the conversion it would wait on an
	// unqueued unit forever.
	done := make(chan struct{})
	res := make(chan bool, 1)
	go func() { res <- head.claim(done) }()

	partyB := newCtxMeta()
	clB := b.pool.ClaimParked(partyB.ensureAccount(b.pool), 1, 0)
	chk.NotNil(clB, "B's unit is the claimant's higher rank")
	claimedB, err := b.pool.AwaitClaim(clB, deadline(3*time.Second))
	chk.NoError(err)
	chk.True(claimedB, "the claim miss made the higher rank visible: B's recall repaid the returner")

	// The parties finish: B first, refilling rank 2's registration; then A,
	// repaying the claimant, whose claim proceeds through rank 2 and runs.
	b.pool.Release(1)
	a.pool.Release(1)
	select {
	case ok := <-res:
		chk.True(ok, "the admission claims whole once both pools come home")
	case <-time.After(3 * time.Second):
		chk.FailNow("the claim never completed")
	}
	head.release()
	close(done)
}

// deadline returns a channel that closes after d, for bounding a blocking
// claim in a test.
func deadline(d time.Duration) <-chan struct{} {
	ch := make(chan struct{})
	go func() { time.Sleep(d); close(ch) }()
	return ch
}

// TestBlockAcquire_GateReadyForwardsHeldWake pins the gate-ready settle: a
// completion wake that lands in the pump's park window and rides up to a
// successful loop-guard acquire is forwarded, not consumed — the verdict on
// the demand is the claim's, still ranks away, and a destroyed value must
// not leave wakeOutstanding asserting a holder. Observable: a later
// arrival at the pool can be funded from the gate-ready reservation
// (declined, drainable); with the wake consumed, the motion premise
// freezes every evaluation and the arrival starves. The landing races the
// park, so the scenario repeats; rounds that go deaf instead are benign
// either way.
func TestBlockAcquire_GateReadyForwardsHeldWake(t *testing.T) {
	chk := require.New(t)
	w := NewWave()
	wv := waveImplOf(w)
	ctx := context.Background()
	ex := workq.Execution[permits.Wake]{Blocking: func() {}}

	for round := 0; round < 50; round++ {
		a := NewSemaphore(1)
		meta := newCtxMeta()
		h := heldPermitPool.Get()
		h.pool, h.weight, h.meta = a.pool, 1, meta

		// The unit is in use elsewhere; the acquire blocks.
		chk.Equal(1, a.pool.TryReserve(1))
		a.pool.ClaimPrivate(1)
		res := make(chan error, 1)
		go func() { res <- blockAcquire(ctx, ex, wv, h, nil) }()

		// Once the rank stands registered, give the pump a moment to reach
		// its park, then release: the delivery completes the rank, and in
		// the landed rounds the wake rides to the gate-ready exit.
		for !h.demand.Registered() {
			runtime.Gosched()
		}
		for i := 0; i < 10; i++ {
			runtime.Gosched()
		}
		a.pool.Release(1)
		select {
		case err := <-res:
			chk.NoError(err)
		case <-time.After(3 * time.Second):
			chk.FailNow("blockAcquire never returned")
		}

		// The pool must not be frozen: a later arrival is funded from the
		// gate-ready reservation, which the claim gate will recover.
		x := permits.NewDemand()
		xmeta := newCtxMeta()
		a.pool.Register(x, xmeta.ensureAccount(a.pool), 1, 0, 0)
		chk.True(x.Satisfied(),
			"round %d: the arrival starved behind a gate-ready rank — the held wake was consumed, not settled", round)

		a.pool.Depart(x, nil)
		x.Free()
		h.release()
	}
}
