// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"time"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/trace"
	"github.com/petenewcomb/streampool/internal/workq"
)

// holdState is one hold's position in the pot-at-park admission lifecycle
// (docs/plan/pot-at-park.md): reserve at the gate, claim at the run
// boundary, release at completion — and park = release, because a parked
// body holds nothing.
type holdState uint8

const (
	// holdNone: nothing reserved — initial, released, departed, or refused.
	holdNone holdState = iota
	// holdPrivate: a whole private reservation from the pot's fast path —
	// no account, no queue entry; the bounded-absence license (the executor
	// hand-off resolves by spawn) is what permits its invisibility.
	holdPrivate
	// holdRegistered: a registered demand stands at the pool; the
	// reservation assembles under the pool's delivery order and the claim
	// retires it at the run boundary.
	holdRegistered
	// holdPrivatized: a standing registered entry whose whole balance is in
	// this holder's attempt-scoped custody (the account's privatized bit):
	// the entry keeps its queue position as a satisfied-prefix member while
	// the balance rides the attempt — and, on Starting, the handoff
	// corridor — to the worker's claim, which retires the entry
	// (docs/plan/pot-at-park.md §Postpone).
	holdPrivatized
	// holdClaimed: in-use — the body runs on these units.
	holdClaimed
	// holdParked: the body released its units for a framework park and owes
	// itself a return; the frame records only the weight to reclaim.
	holdParked
)

// heldPermit is the native limiter handle a body carries through one
// admission: the demand identity, the weight, and the hold's lifecycle
// state against one pool.
//
// A joint (multi-limiter) admission is the head handle plus rest, in
// canonical global acquisition order (ascending pool rank): every gate,
// claim, park, and return walks head-then-rest, so a blocked party holds
// only ranks ordered before its wait and no wait-for cycle can close.
//
// Externally serialized: created at dispatch, reserved at the gate on the
// scheduler side, claimed at the run boundary on the worker, parked and
// returned at framework park points on the body's goroutine, released at
// completion — never touched concurrently. Every cross-goroutine hand-off
// (dispatch → gate → worker → body) carries a happens-before edge through
// the queue the handle travels on.
type heldPermit struct {
	pool *permits.Pool

	// meta is the admission's body meta — the account anchor
	// (permits.AccountList) a registration or parked return opens its
	// per-pool account on, and whose exit settles whatever stays open.
	// Stamped right after the body-context borrow.
	meta *ctxMeta

	// weight is the number of permits this admission holds — 1 for a plain
	// limiter, or the op's weigher applied to the dispatched value for a
	// weighted limiter. Set at dispatch.
	weight int

	state holdState

	// rest are the additional per-limiter holds for a MULTI-limiter body, in
	// canonical global acquisition order AFTER this one. nil for a
	// single-limiter body or a funnel (the 0-alloc common case).
	rest []*heldPermit

	// demand is the caller-held demand identity this handle presents to the
	// pool (weighted-acquisition.md Decision 4): registration is durable —
	// the postpone/retry cycle re-presents the SAME identity, and the claim
	// retires it. It persists across handle recycling.
	demand permits.Demand

	// releaseFn is the handle's own release method value, bound once and
	// reused as a task's per-completion callback (see Wave.newTaskWork).
	// Bound to the stable pooled pointer, it always acts on the handle's
	// current state.
	releaseFn func()

	// acquireErr latches a resource-authored refusal — terminal for this
	// dispatch (the unit fails with the resource's own reason; the pool
	// already settled the reservation home). Sticky so every gate loop
	// observes it and stops parking; cleared at Reset.
	acquireErr error
}

// waiterPool recycles the park points blocking gates use — one per park
// frame. A stale wake into a recycled waiter is a spurious confirm for its
// next borrower, harmless by the generation protocol.
var waiterPool = omnipool.For[rdvq.Waiter]()

// acquire drives this hold toward gate-ready — its balance in attempt
// custody — and reports whether it is. A fresh hold tries the pot's
// lock-free fast path and registers on a short draw (durable
// registration: the demand stands until its claim); a standing
// registered hold is gate-ready when its whole reservation privatizes
// (docs/plan/pot-at-park.md §Postpone; the completion wake is the signal
// this re-check answers). A refusal latches in acquireErr (terminal —
// see the field).
//
//nolint:contextcheck // background context used only for tracing
func (h *heldPermit) acquire() bool {
	switch h.state {
	case holdPrivate, holdPrivatized, holdClaimed:
		return true
	case holdRegistered:
		if err := h.demand.Refused(); err != nil {
			h.acquireErr = err
			h.state = holdNone // pool-side retirement already happened
			return false
		}
		if !h.demand.Satisfied() {
			return false
		}
		if h.pool.Privatize(&h.demand) {
			h.state = holdPrivatized
			return true
		}
		// A drain emptied the reservation between the check and the
		// section, or a refusing commit retired the registration.
		if err := h.demand.Refused(); err != nil {
			h.acquireErr = err
			h.state = holdNone
		}
		return false
	case holdParked:
		panic("streampool: gate acquire of a parked hold")
	case holdNone:
	}
	if h.acquireErr != nil {
		return false
	}
	drawn := h.pool.TryReserve(h.weight)
	if drawn == h.weight {
		h.state = holdPrivate
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "heldPermit.acquire",
				"h=%p Pool=%p w=%d reserved private", h, h.pool, h.weight)
		}
		return true
	}
	h.pool.Register(&h.demand, h.meta.ensureAccount(h.pool), h.weight, drawn)
	h.state = holdRegistered
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "heldPermit.acquire",
			"h=%p Pool=%p Demand=%p w=%d drawn=%d registered", h, h.pool, &h.demand, h.weight, drawn)
	}
	if err := h.demand.Refused(); err != nil {
		h.acquireErr = err
		h.state = holdNone
		return false
	}
	if h.demand.Satisfied() {
		// The registration's own sweep filled it: privatize through the
		// registered arm above.
		return h.acquire()
	}
	return false
}

// postpone is the attempt boundary: whatever ended the attempt short of
// Starting, every rank's custody returns to its pool — a privatized
// entry's balance flows out by the delivery order from its standing
// queue position, a pot-drawn private reservation joins the queue before
// its units enter the flow (or pots when nobody waits), and a standing
// satisfied rank the attempt never reached sheds its overage to other
// shortfalls. Short registered ranks stand untouched: they are the wants
// the next attempt re-derives from (docs/plan/pot-at-park.md §Postpone).
func (h *heldPermit) postpone() {
	h.postponeOne()
	for _, r := range h.rest {
		r.postponeOne()
	}
}

//nolint:contextcheck // background context used only for tracing
func (h *heldPermit) postponeOne() {
	switch h.state {
	case holdPrivatized:
		h.pool.ReturnPrivatized(&h.demand)
		h.state = holdRegistered
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "heldPermit.return",
				"h=%p Pool=%p Demand=%p w=%d privatized returned", h, h.pool, &h.demand, h.weight)
		}
	case holdPrivate:
		if h.pool.ReturnReserved(&h.demand, func() *permits.Account { return h.meta.ensureAccount(h.pool) }, h.weight) {
			h.state = holdRegistered
		} else {
			h.state = holdNone
		}
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "heldPermit.return",
				"h=%p Pool=%p w=%d private returned standing=%v", h, h.pool, h.weight, h.state == holdRegistered)
		}
	case holdRegistered:
		// A satisfied standing rank above the attempt's miss is overage.
		// One filled in the miss-to-boundary window sweeps the same way:
		// its wake has already fired and the woken retry re-derives.
		if h.demand.Satisfied() {
			h.pool.SweepOverage(&h.demand)
		}
	case holdNone, holdClaimed, holdParked:
	}
}

// gateErr returns the terminal refusal latched on this hold, if any.
func (h *heldPermit) gateErr() error {
	return h.acquireErr
}

// claim converts the whole joint set's reservations to in-use at the run
// boundary, on the worker goroutine, in canonical order. It reports whether
// the body may run; false means refused or cancelled — already-converted
// lower ranks are unwound (released or departed) and the caller frees the
// work without executing (the freed-without-executing path). done aborts a
// blocked claim (the body context's cancellation).
func (h *heldPermit) claim(done <-chan struct{}) bool {
	if !h.claimOne(done) {
		return false
	}
	for _, r := range h.rest {
		if !r.claimOne(done) {
			h.release() // per-rank departure settlement unwinds the below-prefix
			return false
		}
	}
	return true
}

// claimOne is one rank's run-boundary claim: atomics-only for a private
// reservation, the claim gate for a registered one — blocking on the
// pool's claimant queue when a drain emptied the reservation first. A
// refusal resumes nothing (the unit never ran); a cancellation departs.
func (h *heldPermit) claimOne(done <-chan struct{}) bool {
	switch h.state {
	case holdPrivate:
		h.pool.ClaimPrivate(h.weight)
		h.state = holdClaimed
		return true
	case holdPrivatized:
		if h.pool.ClaimPrivatized(&h.demand) {
			h.state = holdClaimed
			return true
		}
		// The registration was retired out from under the claim — a
		// refusal the owner never read. The unit fails with the verdict.
		if err := h.demand.Refused(); err != nil {
			h.acquireErr = err
		}
		h.state = holdNone
		return false
	case holdRegistered:
		cl := h.pool.ClaimRegistered(&h.demand)
		if cl == nil {
			if err := h.demand.Refused(); err != nil {
				h.acquireErr = err
				h.state = holdNone
				return false
			}
			h.state = holdClaimed
			return true
		}
		claimed, err := h.pool.AwaitClaim(cl, done)
		switch {
		case claimed:
			h.state = holdClaimed
			return true
		case err != nil:
			h.acquireErr = err
			h.state = holdNone
			return false
		default: // done fired: cancelled — the departure settles the balance home
			h.pool.Depart(nil, cl)
			h.state = holdNone
			return false
		}
	case holdNone:
		if h.acquireErr != nil {
			return false
		}
		panic("streampool: claim of an unreserved hold")
	default:
		panic("streampool: claim of a parked or already-claimed hold")
	}
}

// release gives the joint set's holdings back to their pools, whatever
// state each rank is in: in-use units release (completion or the freed
// backstop), a private reservation routes home (freed-without-executing),
// and a standing registration departs. Idempotent: an empty hold no-ops,
// so a completion backstop after a normal release is safe.
func (h *heldPermit) release() {
	h.releaseOne()
	for _, r := range h.rest {
		r.releaseOne()
	}
}

func (h *heldPermit) releaseOne() {
	switch h.state {
	case holdClaimed:
		h.pool.Release(h.weight)
	case holdPrivate:
		h.pool.ReleaseReserved(h.weight)
	case holdRegistered, holdPrivatized:
		// Departure settles the standing balance home — a privatized
		// entry's custody ends with its holder's abandonment.
		h.pool.Depart(&h.demand, nil)
	case holdNone, holdParked:
		// holdParked is unreachable here in a balanced bracket; a parked
		// hold's units are already home either way.
	}
	h.state = holdNone
}

// parkHeldPermits releases the enclosing body's held units for the duration
// of a framework park — a drive of another wave, a blocking dispatch, a
// block-and-help wait: a parked body holds nothing, and its units flow by
// the delivery order the moment it parks (docs/plan/pot-at-park.md §Park).
// Returns the handle to return at bracket end, or nil when no enclosing
// body holds units — including when an enclosing bracket already parked
// them (re-entrancy: the return belongs to that bracket). The park frame
// records only the weight each rank must reclaim (its state).
//
//nolint:contextcheck // background context used only for tracing
func parkHeldPermits(meta *ctxMeta) *heldPermit {
	h := meta.currentHeldPermit()
	if h == nil {
		return nil
	}
	parked := h.parkOne()
	for _, r := range h.rest {
		parked = r.parkOne() || parked
	}
	if !parked {
		return nil
	}
	return h
}

//nolint:contextcheck // background context used only for tracing
func (h *heldPermit) parkOne() bool {
	if h.state != holdClaimed {
		return false
	}
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "heldPermit.park", "h=%p Pool=%p w=%d", h, h.pool, h.weight)
	}
	h.pool.Release(h.weight)
	h.state = holdParked
	return true
}

// returnHeldPermits ends a park bracket: each rank this bracket parked
// reclaims through the same two-tier shape every arrival uses — the pot's
// lock-free fast path, else the claimant queue's tail — in canonical order,
// as a PLAIN wait (no help loop: liveness rests on parks-release, delivery
// order, and up-rank-only claims; a returning body's already-reclaimed
// lower ranks stay in use during the up-rank wait). On cancellation or a
// refusal (a ceiling lowered while the body was away) the body resumes
// unpermitted — the completion release no-ops for that rank, old parity.
func (h *heldPermit) returnHeldPermits(ctx context.Context) {
	h.returnOne(ctx)
	for _, r := range h.rest {
		r.returnOne(ctx)
	}
}

func (h *heldPermit) returnOne(ctx context.Context) {
	if h.state != holdParked {
		return
	}
	drawn := h.pool.TryReserve(h.weight)
	if drawn == h.weight {
		h.pool.ClaimPrivate(h.weight)
		h.state = holdClaimed
		if trace.IsEnabled() {
			trace.Logf(ctx, "heldPermit.return", "h=%p Pool=%p w=%d quiet", h, h.pool, h.weight)
		}
		return
	}
	cl := h.pool.ClaimParked(h.meta.ensureAccount(h.pool), h.weight, drawn)
	if trace.IsEnabled() {
		trace.Logf(ctx, "heldPermit.return", "h=%p Pool=%p w=%d drawn=%d claimant wait", h, h.pool, h.weight, drawn)
	}
	claimed, err := h.pool.AwaitClaim(cl, ctx.Done())
	switch {
	case claimed:
		h.state = holdClaimed
	case err != nil:
		// Refused mid-body: resume unpermitted (the balance already settled
		// home; the completion release no-ops). Old parity — a refusal never
		// interrupts a running body.
		h.state = holdNone
	default:
		// Cancelled: depart and resume unpermitted, as above.
		h.pool.Depart(nil, cl)
		h.state = holdNone
	}
}

// acquireJoint drives the whole joint set to gate-ready under the
// dispatch discipline, walking ranks in canonical global acquisition
// order (this handle first — the lowest rank — then rest ascending).
// Each pass privatizes or draws rank by rank until one misses; the
// dispatch mode then decides the wait:
//
//   - one-shot (ex not blocking/postponing): under a controller
//     (ex.Listener set) the queue's relay arms as the miss demand's
//     attendant, then one recheck (arm-then-confirm closes the
//     lost-wakeup window); an inline nested try leaves the attendant nil
//     — the actively cycling driver is the attendance. The caller's
//     postpone runs the attempt boundary.
//   - manager postpone (queued, non-top-level): as above, with the relay
//     always armed. The completion wake reaches one worker of the queue
//     holding this work, whose retry sweep re-runs it.
//   - top-level: run the boundary and park block-and-help on the miss
//     rank (blockOnce), re-deriving the whole walk on every wake — ready
//     ranks pass through idempotently.
//
// A refusal on any rank is terminal for the whole admission.
func (h *heldPermit) acquireJoint(ctx context.Context, ex workq.Execution, wv *waveImpl) (bool, error) {
	blockingFired := false
	for {
		miss := h.attempt()
		if miss == nil {
			return true, nil
		}
		if err := miss.gateErr(); err != nil {
			return false, err // refusal: the unit fails, no retry
		}
		if trace.IsEnabled() {
			trace.Logf(ctx, "gateAcquire", "h=%p Pool=%p Demand=%p miss", miss, miss.pool, &miss.demand)
		}
		if !ex.ShouldBlockOrPostpone() {
			if ex.Listener == nil {
				return false, nil
			}
			miss.demand.SetAttendant(ex.Listener)
			if miss.acquire() {
				continue
			}
			return false, miss.gateErr()
		}
		if wv.shouldBlock(ctx) == nil {
			miss.demand.SetAttendant(ex.Listener)
			if miss.acquire() {
				continue
			}
			return false, miss.gateErr()
		}
		if err := h.blockOnce(ctx, wv, ex, miss, &blockingFired); err != nil {
			return false, err
		}
	}
}

// attempt is one synchronous pass over the joint set: each rank
// privatizes or draws in canonical order, and the first rank that cannot
// is returned (nil when the whole set is gate-ready — every rank's
// balance in attempt custody).
func (h *heldPermit) attempt() *heldPermit {
	if !h.acquire() {
		return h
	}
	for _, r := range h.rest {
		if !r.acquire() {
			return r
		}
	}
	return nil
}

// blockOnce is the top-level blocking gate's park: prepare a waiter, arm
// it as the miss demand's attendant (the completion wake fires it when
// the reservation is whole), recheck once (arm-then-confirm), run the
// attempt boundary — a parked party holds nothing — and park via
// wv.blockAndHelp, help-executing the caller's own wave until the waiter
// fires. The caller re-derives the whole joint walk on return; the miss
// demand stays registered throughout (durable registration). Walking
// away — cancellation, wave done, a helped handler's error — departs the
// miss rank's admission and the unit fails; the boundary has already
// returned every other rank.
func (h *heldPermit) blockOnce(
	ctx context.Context, wv *waveImpl, ex workq.Execution, miss *heldPermit, blockingFired *bool,
) error {
	waiter := waiterPool.Get()
	defer waiterPool.Release(waiter)
	ch := waiter.Prepare()
	miss.demand.SetAttendant(waiter)
	if miss.acquire() {
		waiter.Finish(false)
		return nil
	}
	if err := miss.gateErr(); err != nil {
		waiter.Finish(false)
		return err
	}
	if !*blockingFired {
		*blockingFired = true
		ex.Blocking() // about to actually block: release held resources once
	}
	// The boundary may deliver straight into the miss demand
	// (keep-when-front); the armed waiter catches that completion, so the
	// park below wakes immediately rather than losing it.
	h.postpone()
	woken, err := wv.blockAndHelp(ctx, time.Time{}, ch)
	waiter.Finish(woken)
	if err != nil {
		miss.releaseOne() // departs the standing registration; the unit fails
		return err
	}
	return nil
}

var heldPermitPool = omnipool.For[heldPermit]()

// Reset implements omnipool.Resetter for the handle pool. A recycled handle
// must hold nothing (release ran — the taskWork/funnelWork Free backstop
// guarantees it). The bound releaseFn is preserved — it captures only the
// (stable) pooled pointer, so it stays valid across reuse and need not be
// re-bound each cycle. The demand's identity resets with it (a registered
// demand would have been departed by release).
func (h *heldPermit) Reset() {
	if h.state != holdNone {
		panic("streampool: heldPermit recycled while holding")
	}
	h.demand.Reset()
	h.pool = nil
	h.meta = nil
	h.weight = 0
	h.acquireErr = nil
	h.rest = nil // the rest holds are recycled separately by their owner (taskWork.Free)
}
