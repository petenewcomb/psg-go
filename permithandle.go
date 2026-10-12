// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync"
	"sync/atomic"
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
// Serialized by hand-off except at the park bracket: created at dispatch,
// reserved at the gate on the scheduler side, claimed at the run boundary
// on the worker, released at completion — every cross-goroutine hand-off
// (dispatch → gate → worker → body) carries a happens-before edge through
// the queue the handle travels on. The park bracket is the exception: a
// body's context is shareable, so any goroutine running under it may park
// at a framework park point, and the bracket's own state (parks,
// reclaiming, the states it moves) is guarded by mu
// (docs/plan/pot-at-park.md §Shared body contexts).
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

	// mu guards the park bracket: parks, reclaiming, and the state moves
	// the bracket makes on this handle and its rest.
	mu sync.Mutex
	// parks counts the park brackets in flight on this admission, across
	// every goroutine sharing the body's context and across nesting on one.
	// The first park releases the units and the last return reclaims them;
	// in between the body holds nothing.
	parks int
	// reclaiming marks the last return's reclaim in progress, which waits
	// outside mu: a park that arrives meanwhile counts but releases nothing,
	// and the reclaim, once it lands, releases again if parks are pending.
	reclaiming bool

	// rest are the additional per-limiter holds for a MULTI-limiter body, in
	// canonical global acquisition order AFTER this one. nil for a
	// single-limiter body or a funnel (the 0-alloc common case).
	rest []*heldPermit

	// stamp is the admission's arbitration seat: the virtual-clock reading
	// ([permits.NextStamp]) a joint set takes at its first gate miss — its
	// entry into contention — and keeps for the admission's whole life
	// (durable registration holds the seat across retry cycles). Carried on
	// the head handle only and presented with every demand the set
	// registers, so all its demands stand in the same clock order at every
	// pool; 0 for a single-limiter admission or a joint set that has never
	// missed.
	stamp uint64

	// demand is the caller-held demand identity this handle presents to the
	// pool (weighted-acquisition.md Decision 4): registration is durable —
	// the postpone/retry cycle re-presents the SAME identity, and the claim
	// retires it. It persists across handle recycling.
	demand permits.Demand

	// attendant is the admission's wake target at every registered rank
	// under a controller: it carries the item on the completion wake and
	// counts the attempt in flight. Meaningful on the head handle only.
	attendant hintAttendant

	// releaseFn is the handle's own release method value, bound once and
	// reused as a task's per-completion callback (see Wave.newTaskWork).
	// Bound to the stable pooled pointer, it always acts on the handle's
	// current state.
	releaseFn func()

	// blockConfirmFn is the handle's own blockConfirm method value, bound
	// once and handed to the block-and-help pump as its confirm at every
	// park; blockBelow and blockWaiter are that confirm's per-park inputs,
	// set for the duration of blockAcquire.
	blockConfirmFn func() bool
	blockBelow     []*heldPermit
	blockWaiter    *rdvq.Waiter[permits.Wake]
	blockAtt       *blockAttendant // the waiter with its away bracket

	// acquireErr latches a resource-authored refusal — terminal for this
	// dispatch (the unit fails with the resource's own reason; the pool
	// already settled the reservation home). Sticky so every gate loop
	// observes it and stops parking; cleared at Reset.
	acquireErr error
}

// waiterPool recycles the park points blocking gates use — one per park
// frame. A stale wake into a recycled waiter is a spurious confirm for its
// next borrower, harmless by the generation protocol.
var waiterPool = omnipool.For[rdvq.Waiter[permits.Wake]]()

// acquire drives this hold toward gate-ready — a whole reservation — and
// reports whether it is one. A fresh hold tries the pot's lock-free fast
// path; a short draw registers immediately (durable registration: the
// demand stands until its claim), converting any private below-prefix draws
// of the joint set into registered satisfied demands at their own pools —
// the moment a shortfall registers, the admission's absence is unbounded
// and a private holding would violate the pot-at-park invariant. A
// registered hold is gate-ready when its reservation is whole (the
// completion wake is the signal this re-check answers). A refusal latches
// in acquireErr (terminal — see the field).
//
//nolint:contextcheck // background context used only for tracing
func (h *heldPermit) acquire(below []*heldPermit) bool {
	switch h.state {
	case holdPrivate, holdClaimed:
		return true
	case holdRegistered:
		if err := h.demand.Refused(); err != nil {
			h.acquireErr = err
			h.state = holdNone // pool-side retirement already happened
			return false
		}
		return h.demand.Claimable()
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
	// A joint set's first registration is its entry into contention: the
	// head takes the admission's arbitration stamp here, once, so this
	// registration and every later one of the set carries the same seat.
	head := h
	if len(below) > 0 {
		head = below[0]
	}
	head.ensureStamp()
	h.pool.Register(&h.demand, h.meta.ensureAccount(h.pool), h.weight, drawn, head.stamp)
	h.state = holdRegistered
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "heldPermit.acquire",
			"h=%p Pool=%p Demand=%p w=%d drawn=%d stamp=%d registered",
			h, h.pool, &h.demand, h.weight, drawn, head.stamp)
	}
	for _, b := range below {
		b.convert(head.stamp)
	}
	if err := h.demand.Refused(); err != nil {
		h.acquireErr = err
		h.state = holdNone
		return false
	}
	return h.demand.Claimable()
}

// convert turns a private below-prefix draw into a registered SATISFIED
// demand at its own pool — the below-prefix conversion rule
// (docs/plan/pot-at-park.md §Postpone): register with the whole draw as the
// starting balance. stamp is the admission's arbitration seat, carried on
// the head handle (0 for a single admission, which never stamps). A
// satisfied entry never arms the
// anchor, so the pool's happy path stays open; its balance is visible in
// its own queue, drainable by that pool's own discipline.
//
//nolint:contextcheck // background context used only for tracing
func (h *heldPermit) convert(stamp uint64) {
	if h.state != holdPrivate {
		return
	}
	h.pool.Register(&h.demand, h.meta.ensureAccount(h.pool), h.weight, h.weight, stamp)
	h.state = holdRegistered
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "heldPermit.convert",
			"h=%p Pool=%p Demand=%p w=%d stamp=%d", h, h.pool, &h.demand, h.weight, stamp)
	}
}

// armRegistered makes att the attendant of every registered rank in hs.
func armRegistered(hs []*heldPermit, att permits.Attendant) {
	for _, r := range hs {
		if r.state == holdRegistered {
			r.demand.SetAttendant(att)
		}
	}
}

// ensureStamp takes the admission's arbitration seat at its first
// registration of any kind — a shortfall or a postpone-site conversion —
// so every registered demand of a joint set carries the same seat, and a
// registered joint admission is always stamped. Must be called on the head
// handle. Single admissions never stamp; their entries keep pool arrival
// order.
func (h *heldPermit) ensureStamp() uint64 {
	if h.rest != nil && h.stamp == 0 {
		h.stamp = permits.NextStamp()
	}
	return h.stamp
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
// blocked claim (the body context's cancellation). Called on the head
// handle: a miss at any rank makes the admission a waiting party, and a
// waiting party keeps queued, visible, drainable reservations — so the
// ranks above the miss convert (claimOne's above) before the park, with
// the admission's seat.
func (h *heldPermit) claim(done <-chan struct{}) bool {
	stamp := h.ensureStamp()
	if !h.claimOne(done, stamp, h.rest) {
		return false
	}
	for i, r := range h.rest {
		if !r.claimOne(done, stamp, h.rest[i+1:]) {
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
// above are the admission's ranks after this one, not yet claimed: on a
// miss their private draws convert to registered satisfied demands at
// their own pools before this rank parks, the postpone-site rule at the
// run boundary — a claimant holding an unqueued unit elsewhere is a
// waiting party whose reservation no recall can reach, and two such
// parties waiting on each other's pools stand forever. The ranks below,
// already in use, are held in canonical order.
func (h *heldPermit) claimOne(done <-chan struct{}, stamp uint64, above []*heldPermit) bool {
	switch h.state {
	case holdPrivate:
		h.pool.ClaimPrivate(h.weight)
		h.state = holdClaimed
		return true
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
		for _, r := range above {
			r.convert(stamp)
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
	case holdRegistered:
		h.pool.Depart(&h.demand, nil)
	case holdNone, holdParked:
		// holdParked is unreachable here in a balanced bracket; a parked
		// hold's units are already home either way.
	}
	h.state = holdNone
}

// parkHeldPermits opens a park bracket on the enclosing body's held units
// for the duration of a framework park — a drive of another wave, a
// blocking dispatch, a block-and-help wait: a parked body holds nothing,
// and its units flow by the delivery order the moment it parks
// (docs/plan/pot-at-park.md §Park). Brackets count: the first open one
// releases the units, and they stay released until the last one closes
// (returnHeldPermits), whether the brackets nest on one goroutine or run
// concurrently on goroutines sharing the body's context. Returns the
// handle to return at bracket end, or nil when no enclosing body holds
// units. The park frame records only the weight each rank must reclaim
// (its state).
//
//nolint:contextcheck // background context used only for tracing
func parkHeldPermits(meta *ctxMeta) *heldPermit {
	h := meta.currentHeldPermit()
	if h == nil {
		return nil
	}
	h.mu.Lock()
	h.parks++
	if h.parks == 1 && !h.reclaiming {
		h.parkOne()
		for _, r := range h.rest {
			r.parkOne()
		}
	}
	h.mu.Unlock()
	return h
}

//nolint:contextcheck // background context used only for tracing
func (h *heldPermit) parkOne() {
	if h.state != holdClaimed {
		return
	}
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "heldPermit.park", "h=%p Pool=%p w=%d", h, h.pool, h.weight)
	}
	h.pool.Release(h.weight)
	h.state = holdParked
}

// returnHeldPermits closes a park bracket. The last bracket to close
// reclaims each rank through the same two-tier shape every arrival uses —
// the pot's lock-free fast path, else the claimant queue's tail — in
// canonical order, as a PLAIN wait (no help loop: liveness rests on
// parks-release, delivery order, and up-rank-only claims; a returning
// body's already-reclaimed lower ranks stay in use during the up-rank
// wait). The wait runs outside mu under the reclaiming mark; a bracket
// that opens meanwhile counts, and the reclaim releases the units again
// on landing when it finds that bracket still open. On cancellation or a
// refusal (a ceiling lowered while the body was away) the body resumes
// unpermitted — the completion release no-ops for that rank, old parity.
func (h *heldPermit) returnHeldPermits(ctx context.Context) {
	h.mu.Lock()
	h.parks--
	if h.parks > 0 || h.reclaiming {
		h.mu.Unlock()
		return
	}
	h.reclaiming = true
	h.mu.Unlock()

	h.returnOne(ctx, &h.mu)
	for _, r := range h.rest {
		r.returnOne(ctx, &h.mu)
	}

	h.mu.Lock()
	h.reclaiming = false
	if h.parks > 0 {
		h.parkOne()
		for _, r := range h.rest {
			r.parkOne()
		}
	}
	h.mu.Unlock()
}

// returnOne reclaims one rank. mu is the bracket's lock (the head's): the
// reclaim itself waits outside it, and only the state moves take it, so a
// concurrent park or vet reads a settled state.
func (h *heldPermit) returnOne(ctx context.Context, mu *sync.Mutex) {
	if h.state != holdParked {
		return
	}
	drawn := h.pool.TryReserve(h.weight)
	if drawn == h.weight {
		h.pool.ClaimPrivate(h.weight)
		h.setState(mu, holdClaimed)
		if trace.IsEnabled() {
			trace.Logf(ctx, "heldPermit.return", "h=%p Pool=%p w=%d quiet", h, h.pool, h.weight)
		}
		return
	}
	cl := h.pool.ClaimParked(h.meta.ensureAccount(h.pool), h.weight, drawn)
	if cl == nil {
		// Borrowable covered the shortfall: claimed lock-free, no wait
		// (docs/plan/borrowable-capital.md).
		h.setState(mu, holdClaimed)
		if trace.IsEnabled() {
			trace.Logf(ctx, "heldPermit.return", "h=%p Pool=%p w=%d drawn=%d borrowable", h, h.pool, h.weight, drawn)
		}
		return
	}
	if trace.IsEnabled() {
		trace.Logf(ctx, "heldPermit.return", "h=%p Pool=%p w=%d drawn=%d claimant wait", h, h.pool, h.weight, drawn)
	}
	claimed, err := h.pool.AwaitClaim(cl, ctx.Done())
	switch {
	case claimed:
		h.setState(mu, holdClaimed)
	case err != nil:
		// Refused mid-body: resume unpermitted (the balance already settled
		// home; the completion release no-ops). Old parity — a refusal never
		// interrupts a running body.
		h.setState(mu, holdNone)
	default:
		// Cancelled: depart and resume unpermitted, as above.
		h.pool.Depart(nil, cl)
		h.setState(mu, holdNone)
	}
}

// lazyPark is the park bracket of a skim that may run no handler at all —
// a try, a backpressure yield: it opens at the call's first handler, as the
// queue's first-body hook ([workq.Securer]), and closes when the call ends,
// after every handler the call ran. A call that runs nothing releases and
// reclaims nothing. A wait opens its bracket before waiting instead
// (Skim, SkimAll, block-and-help).
type lazyPark struct {
	meta   *ctxMeta
	opened bool
	h      *heldPermit
}

var lazyParkPool = omnipool.For[lazyPark]()

func newLazyPark(meta *ctxMeta) *lazyPark {
	lp := lazyParkPool.Get()
	lp.meta = meta
	return lp
}

// Secure implements [workq.Securer]: the first handler is about to run.
func (lp *lazyPark) Secure() {
	if lp.opened {
		return
	}
	lp.opened = true
	lp.h = parkHeldPermits(lp.meta)
}

// end closes the bracket, if one opened, and recycles the frame.
func (lp *lazyPark) end(ctx context.Context) {
	if lp.h != nil {
		lp.h.returnHeldPermits(ctx)
	}
	lazyParkPool.Release(lp)
}

func (lp *lazyPark) Reset() {
	lp.meta, lp.opened, lp.h = nil, false, nil
}

// setState moves the hold's state under the bracket lock.
func (h *heldPermit) setState(mu *sync.Mutex, st holdState) {
	mu.Lock()
	h.state = st
	mu.Unlock()
}

// gateAcquire drives h to gate-ready under the dispatch context's
// discipline. It implements the three admission modes:
//
//   - one-shot (ex not blocking/postponing): a single non-blocking attempt.
//     A short draw leaves the demand REGISTERED — durable registration: the
//     entry stands, its reservation assembling, until the work's own queue
//     re-presents it. Under a controller (a relaying execution) the admission's
//     attendant arms at the demand, so a completion wake carries the item to
//     a worker; an inline nested try leaves the attendant nil — the actively
//     cycling driver is the attendance.
//   - manager postpone (queued, non-top-level): as above, with the relay
//     attendant always armed, then recheck (arm-then-confirm closes the
//     lost-wakeup window).
//   - top-level: block-and-help — park in the demand's completion-wake
//     waiter composed with the wave's own queue, help-executing wave work
//     while waiting.
//
// below is the joint set's already-driven lower prefix, for the conversion
// rule. Returns whether h is gate-ready on return.
//
//nolint:contextcheck // background context used only for tracing
func gateAcquire(
	ctx context.Context, ex workq.Execution, wv *waveImpl, h *heldPermit, below []*heldPermit,
) (bool, error) {
	if h.acquire(below) {
		return true, nil
	}
	if trace.IsEnabled() {
		trace.Logf(ctx, "gateAcquire", "h=%p Pool=%p Demand=%p miss", h, h.pool, &h.demand)
	}
	if err := h.gateErr(); err != nil {
		return false, err // refusal: the unit fails, no retry
	}
	if _, ok := ex.(relaying); ok {
		// Under a relaying driver: the drive is about to leave this
		// admission at the pool and move on, so arm the admission's
		// attendant at the registered demand, then confirm. The attendant
		// becomes the attendance (the arm's own evaluation may complete
		// this demand as its own attendance, which the confirm answers),
		// then the re-check closes the lost-wakeup window. The completion
		// wake carries this item to one worker of the relay's queue, whose
		// attempt re-runs it and forwards the wake after. A permit wait is
		// unbounded, so a listen-capable pass registers rather than blocks.
		//
		// The ranks below stand registered too (the conversion rule), and a
		// postponed admission is re-presented only by its queue's worker —
		// so every one of them carries the same attendant, and an offer to
		// a rank whose worker is not parked is refused honestly and its
		// balance declined (lendable) rather than rolled between unattended
		// seniors forever.
		head := h
		if len(below) > 0 {
			head = below[0]
		}
		head.attendant.arm(ex, append([]*heldPermit{h}, below...))
		if h.acquire(below) {
			return true, nil
		}
		return false, h.gateErr()
	}
	if !ex.MayBlock() {
		// A one-shot inline try arms nothing: the actively cycling driver is
		// the attendance, and its next re-presentation is the attempt.
		return false, nil
	}
	// Top-level: block-and-help.
	if err := blockAcquire(ctx, ex, wv, h, below); err != nil {
		return false, err
	}
	return true, nil
}

// acquireJoint drives this handle and all its rest holds to gate-ready, in
// canonical global acquisition order (this handle first — the lowest rank —
// then rest ascending), under the dispatch discipline. A mid-sequence miss
// leaves the earlier ranks' reservations standing — registered and visible
// once any rank registers a shortfall (the conversion rule) — so every
// wait-for edge points up the order and no cycle can close. Returns whether
// ALL are gate-ready; the retry re-drives from the top, where ready holds
// pass through idempotently. A refusal on any rank is terminal for the
// whole admission.
//
// The attempt runs under the attendant's counter when it owns it (the
// delivered attempt, or one that found nobody attempting): an offer that
// fills a rank meanwhile is refused and counted, and the attempt that
// misses re-drives from the top until no offer was refused during it. A
// gate-ready return keeps the count, which the start consumes; an errored
// return keeps it too, for the recycle that follows the unit's failure. A
// non-owner attempts nothing: a delivery is in flight elsewhere.
func (h *heldPermit) acquireJoint(ctx context.Context, ex workq.Execution, wv *waveImpl) (bool, error) {
	if !h.attendant.own(ex) {
		return false, nil
	}
	for {
		held, err := h.acquireRanks(ctx, ex, wv)
		if err != nil || held {
			return held, err
		}
		// the attempt missed because a rank was short; its whole ranks
		// decline forward, while the attempt still owns the item.
		if !h.attendant.decline() {
			return false, nil
		}
	}
}

// acquireRanks is one drive of every rank, head first, to gate-ready.
func (h *heldPermit) acquireRanks(ctx context.Context, ex workq.Execution, wv *waveImpl) (bool, error) {
	held, err := gateAcquire(ctx, ex, wv, h, nil)
	if err != nil || !held {
		return held, err
	}
	for i, r := range h.rest {
		below := h.jointBelow(i)
		if held, err = gateAcquire(ctx, ex, wv, r, below); err != nil || !held {
			return held, err
		}
	}
	return true, nil
}

// jointBelow returns the joint set's ranks strictly below rest[i]: the head
// plus rest[:i]. The head is prepended via a small stack-free walk — the
// conversion rule needs the whole below-prefix, and the set is tiny (op
// limiter arity).
func (h *heldPermit) jointBelow(i int) []*heldPermit {
	// The below-prefix must include the head; build the slice lazily only
	// when a conversion could matter. Arity is small, so the append cost is
	// negligible against the register it precedes.
	below := make([]*heldPermit, 0, i+1)
	below = append(below, h)
	below = append(below, h.rest[:i]...)
	return below
}

// blockAcquire is the top-level blocking gate: park via wv.blockAndHelp —
// help-executing the caller's own wave while the demand's completion wake is
// awaited — and retry from the loop guard. The demand stays registered
// throughout (durable registration); walking away — cancellation, wave
// done, a helped handler's error — departs the admission, which settles its
// reservation home, and the unit fails.
//
// The park point is the handle's waiter, armed as the demand's attendant;
// the pump registers it immediately before each of its selects and runs
// blockConfirm under that registration (forward-then-arm-then-confirm at
// the block itself), so while a helped work item runs no wait is in flight
// and this goroutine is deaf — the truth, since it is not engaged to take a
// wake. A confirm that finds the reservation whole short-circuits the park
// and returns here to the loop guard.
//
// A received completion wake is a conserved value ([rdvq.Notification]) held
// across the retry it announces: an acquire that converts consumes it, and
// every other outcome — a re-park after an intervening drain, a refusal, a
// walk-away — forwards it, which settles the obligation the landing
// recorded at its pool and resumes that pool's evaluation.
//
//nolint:contextcheck // background context used only for tracing
func blockAcquire(
	ctx context.Context, ex workq.Execution, wv *waveImpl, h *heldPermit, below []*heldPermit,
) error {
	waiter := waiterPool.Get()
	defer waiterPool.Release(waiter)
	if h.blockConfirmFn == nil {
		h.blockConfirmFn = h.blockConfirm
	}
	h.blockBelow, h.blockWaiter = below, waiter
	att := &blockAttendant{Waiter: waiter}
	att.tell = func() {
		// the owner is going away; its ranks' pools evaluate.
		if h.state == holdRegistered {
			h.pool.ProbeEvaluate()
		}
		for _, r := range below {
			if r.state == holdRegistered {
				r.pool.ProbeEvaluate()
			}
		}
	}
	h.blockAtt = att
	defer func() { h.blockBelow, h.blockWaiter, h.blockAtt = nil, nil, nil }()
	wv.workQueue.PumpBegin()
	defer wv.workQueue.PumpEnd()
	// Every registered rank carries the block point's waiter from here on —
	// the missed rank and the ranks below it that converted at the miss —
	// not only from the park's confirm: a help pass may run a body before
	// this goroutine ever parks, and while it is away an offer to any of
	// its ranks must be refused honestly (the waiter is not registered), so
	// the balance declines and lends instead of standing protected as a
	// cycling owner's. The confirm re-arms at each select and clears the
	// decline.
	h.demand.SetAttendant(att)
	armRegistered(below, att)
	var held permits.Wake
	for !h.acquire(below) {
		if err := h.gateErr(); err != nil {
			held.Forward()
			return err // refusal: terminal, don't park
		}
		// Parking (again): the held wake's attempt — the loop guard — did
		// not convert, so it goes back to its pool before the pump arms
		// afresh.
		held.Forward()
		held = permits.Wake{}
		woken, wake, err := wv.blockAndHelp(ctx, time.Time{}, waiter.WaitFunc, h.blockConfirmFn, att)
		if woken && wake.Conserved() {
			held = wake
		}
		if err != nil {
			held.Forward()
			h.releaseOne() // departs the standing registration; the unit fails
			return err
		}
	}
	// Gate-ready. A held completion wake is a value with a verdict still
	// owing: consuming it here would leave wakeOutstanding asserting a
	// holder that no longer exists, freezing the pool on a claim that may
	// be ranks away. Settling it clears the bit — the demand stands
	// declined through the driving window (drainable, as amendment 2 ranks
	// it, and backstopped by the claim, which lifts the decline). A held
	// offer owes nothing: its cover rests in borrowable for the claim.
	held.GateReady()
	return nil
}

// blockConfirm is the block-and-help pump's confirm for a permit park,
// run under the waiter's fresh registration immediately before each select:
// the waiter becomes the demand's attendance (the arm evaluates as the
// owner's own attendance, serving a grant a deaf interval rolled past), and
// the re-check answers whatever the evaluation produced. Reports whether
// the owner should still wait — false on a whole reservation or a refusal,
// both of which the loop guard then reads.
func (h *heldPermit) blockConfirm() bool {
	h.demand.SetAttendant(h.blockAtt)
	armRegistered(h.blockBelow, h.blockAtt)
	return !h.acquire(h.blockBelow) && h.gateErr() == nil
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
	h.attendant.reset()
	h.pool = nil
	h.meta = nil
	h.weight = 0
	h.stamp = 0
	h.acquireErr = nil
	h.blockBelow, h.blockWaiter = nil, nil
	if h.parks != 0 || h.reclaiming {
		panic("streampool: heldPermit recycled inside a park bracket")
	}
	h.rest = nil // the rest holds are recycled separately by their owner (taskWork.Free)
}

// blockAttendant is a block-and-help waiter with the away bracket of
// capital-movement rule 3: its owner is absent while it executes a helped body.
type blockAttendant struct {
	*rdvq.Waiter[permits.Wake]
	away atomic.Bool
	tell func() // evaluates the owner's ranks' pools as it goes away
}

// Absent reports whether the owner is executing a helped body.
func (a *blockAttendant) Absent() bool { return a.away.Load() }

// awaySecurer opens the away bracket as a helped body starts — not at
// the first attempt, which is part of the owner's bounded pass.
type awaySecurer struct{ att *blockAttendant }

// Secure implements workq.Securer; the bracket opens at BodyStart instead.
func (s awaySecurer) Secure() {}

// BodyStart opens the away bracket.
func (s awaySecurer) BodyStart() {
	s.att.away.Store(true)
	s.att.tell()
}
