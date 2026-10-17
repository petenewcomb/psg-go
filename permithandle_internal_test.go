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
	"github.com/petenewcomb/streampool/internal/rdvq"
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
// not leave wakeOutstanding asserting a holder. Observable: once the
// gate-ready owner is known absent, a later arrival at the pool is funded
// from its reservation; with the wake consumed, the motion premise freezes
// every evaluation and the arrival starves. The landing races the park, so
// the scenario repeats; rounds that go deaf instead are benign either way.
func TestBlockAcquire_GateReadyForwardsHeldWake(t *testing.T) {
	chk := require.New(t)
	w := NewWave()
	wv := waveImplOf(w)
	ctx := context.Background()
	ex := &workq.Inline{}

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

		// The pool must not be frozen: with the gate-ready owner known
		// absent, a later arrival is funded from its reservation, which the
		// claim gate will recover.
		h.demand.SetAttendant(absentAttendant{})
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

// deafListenerExecution is a controller-shaped Execution whose queue relay is
// deaf: no worker is parked to take an offer, as when a wave's pump is
// captured in a nested drive.
type deafListenerExecution struct {
	listener *rdvq.Listener[hint]
}

func (deafListenerExecution) Starting()       { panic("not started in this test") }
func (deafListenerExecution) Started() bool   { return false }
func (deafListenerExecution) MayBlock() bool  { return false }
func (deafListenerExecution) Delivered() bool { return false }

// QueueResponsiveFunc reports the queue as not responsive: the
// captured-pump case, told rather than inferred from deafness.
func (deafListenerExecution) QueueResponsiveFunc() func() bool { return func() bool { return false } }
func (e deafListenerExecution) Relay() (*rdvq.Listener[hint], workq.Work) {
	return e.listener, nil
}

var _ relaying = deafListenerExecution{}

// TestGateAcquire_ArmsEveryRegisteredRank pins the arm of a postponed joint
// admission's registered lower ranks. Two admissions take rank 1 at pool A
// (weight 3 each, four units) and miss rank 2 at pool B under a controller
// whose queue is not responsive, as when a wave's pump is captured in a
// nested drive. Their rank-1 demands stand registered, one whole and one
// short, with no owner coming. A junior at A needs all four units, so it
// needs the short senior's partial too — and a senior lends only when its
// owner is known absent. Armed with the queue's attendant, both seniors
// report absent, and the junior is funded. Unattended, a short senior counts
// as present and assembling, and the junior starves — the trace2 still of
// 2026-09-11 (a weight-4 task behind two weight-3 skim admissions on a
// ceiling of 4).
func TestGateAcquire_ArmsEveryRegisteredRank(t *testing.T) {
	chk := require.New(t)
	ctx := context.Background()
	a := NewSemaphore(4) // rank A — created first, the lower pool rank
	b := NewSemaphore(1) // rank B, held by someone else throughout
	chk.Equal(1, b.pool.TryReserve(1))
	b.pool.ClaimPrivate(1)
	defer b.pool.Release(1)

	deaf := rdvq.NewListener[hint](func(hint) bool { return false })
	ex := deafListenerExecution{listener: deaf}
	wv := waveImplOf(NewWave())

	newJoint := func() *heldPermit {
		meta := newCtxMeta()
		head := heldPermitPool.Get()
		head.pool, head.weight, head.meta = a.pool, 3, meta
		rest := heldPermitPool.Get()
		rest.pool, rest.weight, rest.meta = b.pool, 1, meta
		head.rest = []*heldPermit{rest}
		return head
	}
	seniors := []*heldPermit{newJoint(), newJoint()}
	for _, h := range seniors {
		held, err := h.acquireJoint(ctx, ex, wv)
		chk.NoError(err)
		chk.False(held, "rank 2 misses: the admission postpones")
		chk.Equal(holdRegistered, h.state, "rank 1 stands registered")
	}

	// A junior at A needing the whole pool: registered short, with a live
	// attendant.
	junior := permits.NewDemand()
	juniorMeta := newCtxMeta()
	live := rdvq.NewListener[permits.Wake](func(permits.Wake) bool { return true })
	drawn := a.pool.TryReserve(4)
	a.pool.Register(junior, juniorMeta.ensureAccount(a.pool), 4, drawn, 0)
	junior.SetAttendant(presentAttendant[*rdvq.Listener[permits.Wake]]{live}) // arming evaluates the pool

	chk.True(junior.Satisfied(), "the junior is funded from both postponed seniors' absent balances")

	a.pool.Depart(junior, nil)
	for _, h := range seniors {
		h.release()
		heldPermitPool.Release(h.rest[0])
		heldPermitPool.Release(h)
	}
}

// TestReturnOne_ClaimsFromBorrowable pins the park bracket's return under
// borrowable capital (docs/plan/borrowable-capital.md): a returning body
// whose reclaim misses the pot is a claimant, and a claimant draws
// borrowable lock-free — the units its own park released behind the head
// — so it converts at once instead of waiting in the claimant tier. The
// cancelled context is the discriminator: a claimant wait would depart
// and resume unpermitted (holdNone); the lock-free claim converts
// (holdClaimed).
func TestReturnOne_ClaimsFromBorrowable(t *testing.T) {
	chk := require.New(t)
	s := NewSemaphore(2)

	hold := func() *heldPermit {
		h := heldPermitPool.Get()
		h.pool, h.weight, h.meta = s.pool, 1, newCtxMeta()
		chk.True(h.acquire(nil), "the pot covers the draw")
		chk.True(h.claim(nil))
		chk.Equal(holdClaimed, h.state)
		return h
	}
	a, c := hold(), hold() // the pool is full: two bodies running

	// A demand for the whole pool registers short: the head, need 2.
	d := permits.NewDemand()
	acct := newCtxMeta().ensureAccount(s.pool)
	chk.Zero(s.pool.TryReserve(2))
	s.pool.Register(d, acct, 2, 0, 0)

	// A parks: its unit cannot complete the head and rests borrowable.
	a.parkOne()
	chk.Equal(holdParked, a.state)
	chk.False(d.Satisfied(), "one unit does not complete a head of two")

	// A returns while the head still stands: no pot, but borrowable holds
	// its unit, and the claim converts without a wait.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.returnOne(ctx, &a.mu)
	chk.Equal(holdClaimed, a.state, "the return claimed from borrowable, lock-free")

	a.release()
	c.release()
	chk.True(d.Satisfied(), "both releases complete the head")
	s.pool.Depart(d, nil)
	d.Free()
	heldPermitPool.Release(a)
	heldPermitPool.Release(c)
}

// absentAttendant reports its owner known absent and takes no wake.
type absentAttendant struct{}

func (absentAttendant) Notify(permits.Wake) bool { return false }
func (absentAttendant) Absent() bool             { return true }

// presentAttendant makes a waiter or a relay the attendant of an owner that
// is present.
type presentAttendant[T interface{ Notify(permits.Wake) bool }] struct{ notifier T }

func (a presentAttendant[T]) Notify(n permits.Wake) bool { return a.notifier.Notify(n) }
func (presentAttendant[T]) Absent() bool                 { return false }
