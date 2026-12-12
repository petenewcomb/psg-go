// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync"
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
	// deferred counts the lazy park brackets ([lazyPark]) open on this
	// admission that have not parked yet: the body keeps its units until a
	// wait really parks. The first park, the lazy bracket's own or any other,
	// turns every deferred bracket into a park, so a bracket a wait inside
	// it opened closes no earlier than the lazy one (the return after the
	// inner post, on self-acquisition).
	deferred int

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

	// reg is the Regulator whose count the admission is in while it waits
	// for a permit: a task's or an accumulate's op's; nil for a skim value,
	// which waits for its pool's pump too (poolScope.unskimmed), and for a
	// flush. waiting is set while it is counted. Meaningful on the head
	// handle only.
	reg     *Regulator
	waiting bool

	// attendant is the admission's wake target at every registered rank
	// under a controller: it carries the item on the completion wake and
	// counts the attempt in flight. Meaningful on the head handle only.
	attendant hintAttendant

	// deferTo is set, for one acquire, by a relaying attempt (gateAcquire):
	// the registration that acquire makes is deferred with this attendant
	// armed ([permits.Pool.RegisterDeferred]), so a scheduler worker never
	// waits for the pool's mutex. armed records that it did, so the arm
	// that follows does not arm the rank again.
	deferTo *hintAttendant
	armed   bool

	// releaseFn is the handle's own release method value, bound once and
	// reused as a task's per-completion callback (see Wave.newTaskWork).
	// Bound to the stable pooled pointer, it always acts on the handle's
	// current state.
	releaseFn func()

	// blockConfirmFn is the handle's own blockConfirm method value, bound
	// once and handed to the block-and-help pump as its confirm at every
	// park; blockBelow and blockAtt are that confirm's per-park inputs,
	// set for each blockAcquire. blockSession is blockAcquire's session on
	// the wave's queue.
	blockConfirmFn func() bool
	blockBelow     []*heldPermit
	blockAtt       blockAttendant
	blockSession   workq.Session[hint]

	// triedBarred records whether this rank's last fresh try was barred: a
	// waiting party at the pool stood uncovered. bodyParked is the
	// admission's sticky mark (head only): once a body parks for one rank,
	// it parks for every later rank whatever the sentinel says (candidate A,
	// WORKING_NOTES PN 10-24/25).
	triedBarred bool
	bodyParked  bool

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
	head := h
	if len(below) > 0 {
		head = below[0]
	}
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
	drawn, barred := h.pool.TryReserveBarred(h.weight)
	h.triedBarred = barred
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
	head.ensureStamp()
	if h.deferTo != nil {
		h.pool.RegisterDeferred(&h.demand, h.meta.ensureAccount(h.pool), h.weight, drawn, head.stamp, h.deferTo, true)
		h.armed = true
	} else {
		h.pool.Register(&h.demand, h.meta.ensureAccount(h.pool), h.weight, drawn, head.stamp)
	}
	h.state = holdRegistered
	head.enterPermitWait()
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

// enterPermitWait puts the admission in its Regulator's count, once per
// joint set: a rank is short. Called on the head handle.
func (h *heldPermit) enterPermitWait() {
	if h.reg != nil && !h.waiting {
		h.waiting = true
		h.reg.permitWaiting.enter()
	}
}

// leavePermitWait takes the admission out of its Regulator's count, if it
// is in it: every rank is covered, or the admission ends. Called on the
// head handle.
func (h *heldPermit) leavePermitWait() {
	if h.waiting {
		h.waiting = false
		h.reg.permitWaiting.leave()
	}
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
	defer h.leavePermitWait()
	stamp := h.ensureStamp()
	if !h.claimOne(done, h, stamp, h.rest) {
		return false
	}
	for i, r := range h.rest {
		if !r.claimOne(done, h, stamp, h.rest[i+1:]) {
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
// already in use, are held in canonical order. A miss waits for a permit
// again, so it enters head, the admission's first rank, in its Regulator's
// count.
func (h *heldPermit) claimOne(done <-chan struct{}, head *heldPermit, stamp uint64, above []*heldPermit) bool {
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
		head.enterPermitWait()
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
	h.leavePermitWait()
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
	h.parkLocked(1)
	h.mu.Unlock()
	return h
}

// parkLocked opens n park brackets and turns every deferred one into a
// park; the first park releases the units. h.mu must be held.
func (h *heldPermit) parkLocked(n int) {
	was := h.parks
	h.parks += n + h.deferred
	h.deferred = 0
	if was == 0 && h.parks > 0 && !h.reclaiming {
		h.parkOne()
		for _, r := range h.rest {
			r.parkOne()
		}
	}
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

// lazyPark is a park bracket that parks only when a wait inside it really
// parks: a skim that may run no handler at all (a try, a backpressure
// yield), and a body's blocking dispatch, which may wait at the gate, at a
// limiter, or not at all (PN 2026-12-11: a body parks when it waits, not
// when it might; releasing and reclaiming its units on every nested
// dispatch saturated a small limiter). It opens deferred and parks at the
// first wait that parks — its own [lazyPark.Secure] (the queue's
// first-body hook, a gate wait) or any park bracket a wait inside it opens
// — and closes when the call ends, after every handler the call ran and
// after the inner post. A call that never waits releases and reclaims
// nothing.
type lazyPark struct {
	h *heldPermit
}

var lazyParkPool = omnipool.For[lazyPark]()

func newLazyPark(meta *ctxMeta) *lazyPark {
	lp := lazyParkPool.Get()
	if h := meta.currentHeldPermit(); h != nil {
		h.mu.Lock()
		h.deferred++
		h.mu.Unlock()
		lp.h = h
	}
	return lp
}

// Secure implements [workq.Securer]: a handler is about to run, or a wait
// is about to park.
func (lp *lazyPark) Secure() {
	if h := lp.h; h != nil {
		h.mu.Lock()
		h.parkLocked(0)
		h.mu.Unlock()
	}
}

// end closes the bracket — a deferred one that never parked closes with
// nothing to return — and recycles the frame.
func (lp *lazyPark) end(ctx context.Context) {
	if h := lp.h; h != nil {
		h.mu.Lock()
		if h.deferred > 0 {
			h.deferred--
			h.mu.Unlock()
		} else {
			h.mu.Unlock()
			h.returnHeldPermits(ctx)
		}
	}
	lazyParkPool.Release(lp)
}

func (lp *lazyPark) Reset() {
	lp.h = nil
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
	head := h
	if len(below) > 0 {
		head = below[0]
	}
	if head.attendant.prepare(ex, wv.scope) {
		h.deferTo = &head.attendant // a relaying attempt registers without waiting for the mutex
	}
	ready := h.acquire(below)
	h.deferTo = nil
	if ready {
		h.armed = false
		return true, nil
	}
	if trace.IsEnabled() {
		trace.Logf(ctx, "gateAcquire", "h=%p Pool=%p Demand=%p miss", h, h.pool, &h.demand)
	}
	if err := h.gateErr(); err != nil {
		return false, err // refusal: the unit fails, no retry
	}
	if pk, ok := ex.(permitParking); ok && pk.ParkBracket() != nil {
		// A dispatch from a body: candidate A's trigger (T1). The body
		// parks as its child's attendant when the try was barred — a party
		// at this pool stands uncovered, so the pool has a backlog — or
		// when the admission already parked at a lower rank (the sticky
		// mark: the decision is made once per admission). Otherwise it
		// relays as below.
		if head.bodyParked || h.triedBarred {
			head.bodyParked = true
			if err := bodyParkAcquire(ctx, h, below, pk.ParkBracket()); err != nil {
				return false, err
			}
			return true, nil
		}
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
		// a rank whose worker is not parked is refused honestly.
		head.attendant.arm(ex, wv.scope, append([]*heldPermit{h}, below...))
		if h.acquire(below) {
			return true, nil
		}
		// The confirm against the pool's cancel sweep: a sweep that ran
		// before this arm recorded the limiter has passed the item by, so an
		// item of a cancelled pool does not rest; the attempt fails and its
		// caller frees it.
		if ps := wv.scope; ps.ctx.Err() != nil {
			return false, context.Cause(ps.ctx) //nolint:contextcheck // the pool's own cancellation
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
// ALL are gate-ready; the retry runs again from the top, where ready holds
// pass through idempotently. A refusal on any rank is terminal for the
// whole admission.
//
// The attempt runs under the attendant's counter when it begins (the
// delivered attempt, or one that found nobody attempting): an offer that
// fills a rank meanwhile is refused and counted, and the attempt that
// misses runs again from the top until no offer was refused during it. A
// gate-ready return keeps the count, which the start consumes; an errored
// return keeps it too, for the recycle that follows the unit's failure. An
// attempt that does not begin attempts nothing: a delivery is in flight
// elsewhere.
func (h *heldPermit) acquireJoint(ctx context.Context, ex workq.Execution, wv *waveImpl) (bool, error) {
	if !h.attendant.tryBeginAttempt(ex) {
		return false, nil
	}
	for {
		held, err := h.acquireRanks(ctx, ex, wv)
		if err != nil || held {
			h.leavePermitWait()
			return held, err
		}
		// the attempt missed because a rank was short.
		if h.attendant.tryEndAttempt() {
			return false, nil
		}
	}
}

// acquireRanks brings every rank, head first, to gate-ready.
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
	h.blockBelow = below
	h.blockAtt.Waiter, h.blockAtt.h = waiter, h
	att := &h.blockAtt
	defer func() { h.blockBelow = nil }()
	h.blockSession.Begin(&wv.scope.workQueue)
	defer h.blockSession.End()
	h.blockSession.WatchResponsiveness(att)
	// Every registered rank carries the block point's waiter from here on —
	// the missed rank and the ranks below it that converted at the miss —
	// not only from the park's confirm: a help pass may run a body before
	// this goroutine ever parks, and while it is away an offer to any of
	// its ranks must be refused honestly (the waiter is not registered), so
	// the balance is lendable while the owner is away ([blockAttendant.Absent];
	// docs/plan/capital-movement.md, rule 2) instead of standing protected as
	// a cycling owner's. The confirm re-arms at each select.
	h.demand.Ask(att)
	armRegistered(below, att)
	// A body that blocks on a submit (a subwave dispatch, top-level for its
	// target) teaches its own domain the child op's Regulator; top-level
	// code has none.
	if m, ok := metaFromContext(ctx); ok {
		learnChild(regulatorOf(m), h)
	}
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
		woken, wake, err := wv.blockAndHelp(ctx, &h.blockSession, time.Time{}, waiter.WaitFunc, h.blockConfirmFn)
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
	// be ranks away. Settling it clears the bit; through the driving window
	// the owner is present, so its capital does not move backward
	// (docs/plan/capital-movement.md, rule 2). A held
	// offer owes nothing: its cover rests in borrowable for the claim.
	held.GateReady()
	return nil
}

// permitParking is the execution of a body's dispatch that may park for a
// permit: [workq.Registering.TryParking].
type permitParking interface {
	ParkBracket() workq.Securer
}

// bodyParkAcquire is a body's permit park (candidate A, PN 10-24/25): the
// body is the attendant of its child's demand and waits for the grant
// without helping, since a body may not pump. It is blockAcquire's loop
// with the wait on the handle's own waiter and the dispatch ctx in place
// of block-and-help. The waiter is armed on every registered rank before
// the bracket opens, because the bracket's release can grant the child at
// once. The owner never runs other work, so it is never absent: its
// blockSession is never begun, and a session never begun is responsive.
// On cancellation the child's demand departs and the unit fails, as at
// top level; the dispatch returns the ctx's error.
//
//nolint:contextcheck // background context used only for tracing
func bodyParkAcquire(ctx context.Context, h *heldPermit, below []*heldPermit, bracket workq.Securer) error {
	waiter := waiterPool.Get()
	defer waiterPool.Release(waiter)
	if h.blockConfirmFn == nil {
		h.blockConfirmFn = h.blockConfirm
	}
	h.blockBelow = below
	h.blockAtt.Waiter, h.blockAtt.h = waiter, h
	att := &h.blockAtt
	defer func() { h.blockBelow = nil }()
	h.demand.Ask(att)
	armRegistered(below, att)
	if trace.IsEnabled() {
		trace.Logf(ctx, "bodyParkAcquire", "h=%p Pool=%p Demand=%p parking", h, h.pool, &h.demand)
	}
	// The body blocks on a submit: its domain learns the child op's
	// Regulator, whose count includes the child.
	if m, ok := metaFromContext(ctx); ok {
		learnChild(regulatorOf(m), h)
	}
	bracket.Secure()
	done := ctx.Done()
	selectFn := func(ch <-chan permits.Wake) (permits.Wake, bool) {
		select {
		case n := <-ch:
			return n, true
		case <-done:
			return permits.Wake{}, false
		}
	}
	var held permits.Wake
	for !h.acquire(below) {
		if err := h.gateErr(); err != nil {
			held.Forward()
			return err // refusal: terminal, don't park
		}
		held.Forward()
		held = permits.Wake{}
		wake, woken := waiter.WaitFunc(h.blockConfirmFn, selectFn)
		if woken && wake.Conserved() {
			held = wake
		}
		if err := ctx.Err(); err != nil {
			held.Forward()
			h.releaseOne() // departs the standing registration; the unit fails
			return err
		}
	}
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
	h.demand.Ask(&h.blockAtt)
	armRegistered(h.blockBelow, &h.blockAtt)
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
	if h.waiting {
		panic("streampool: heldPermit recycled while counted as waiting for a permit")
	}
	h.reg = nil
	h.demand.Reset()
	h.attendant.reset()
	h.pool = nil
	h.meta = nil
	h.weight = 0
	h.stamp = 0
	h.acquireErr = nil
	h.triedBarred, h.bodyParked = false, false
	h.deferTo, h.armed = nil, false
	h.blockBelow = nil
	h.blockAtt.Waiter, h.blockAtt.h = nil, nil
	if h.parks != 0 || h.deferred != 0 || h.reclaiming {
		panic("streampool: heldPermit recycled inside a park bracket")
	}
	h.rest = nil // the rest holds are recycled separately by their owner (taskWork.Free)
}

// blockAttendant is a block-and-help owner's attendant: its waiter, absent
// while the owner executes a helped body (docs/plan/capital-movement.md,
// rule 3), which its session on the wave's queue tells.
type blockAttendant struct {
	*rdvq.Waiter[permits.Wake]
	h *heldPermit
}

// Absent reports whether the owner is executing a helped body.
func (a *blockAttendant) Absent() bool { return !a.h.blockSession.Responsive() }

// ResponsivenessChanged implements workq.ResponsivenessWatcher for the
// owner's session: it tells the pools of the owner's registered ranks. It
// also takes the dispatch out of its Regulator's count while the owner
// executes a helped body, and puts it back when the body returns: until it
// is acquired, the dispatch's start needs the owner's goroutine, which a
// helped body may hold on the very count (PN 2026-12-05, option 2). The
// edges come in pairs within the block point, so the count balances.
func (a *blockAttendant) ResponsivenessChanged() {
	h := a.h
	head := h
	if len(h.blockBelow) > 0 {
		head = h.blockBelow[0]
	}
	if a.Absent() {
		head.leavePermitWait()
	} else {
		head.enterPermitWait()
	}
	if h.state == holdRegistered {
		h.pool.ResponsivenessChanged()
	}
	for _, r := range h.blockBelow {
		if r.state == holdRegistered {
			r.pool.ResponsivenessChanged()
		}
	}
}
