// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/trace"
)

// ledger is a pool's money model under directed delivery
// (docs/plan/directed-delivery.md): every unit not in use and not in the pot
// lives in some party's reservation, deliveries fill reservations under the
// ledger mutex in service order, and a party's wake is a completion signal —
// it fires exactly once, when its reservation is whole.
//
// The mutex owns all multi-word movement: registration, delivery, drains,
// claims that miss, departure. The lock-free surface is exactly: the
// debit-first in-use counter, the gated CAS on a reservation's balance (the
// happy claim), the anchor load (the barrier gate and the release guard),
// and the waiting-claimants guard counter.
type ledger struct {
	mu sync.Mutex

	// resource holds the pot: free capacity checked in with the backing
	// HoldableResource. Reservations and in-use units are checked OUT of it;
	// ledger transfers between reservations never touch it — a release
	// reaches it only for the residue no shortfall wanted.
	resource HoldableResource

	// inUse counts running bodies' units, pool-wide. Claims debit it first
	// and refund on a miss (never-invisible: a mid-claim unit over-counts,
	// so concurrent use never exceeds capacity).
	inUse atomic.Int64

	// waitingClaimants counts parties blocked at the claim gate — the
	// release fast path's lock-avoidance guard: while one stands, every
	// release must deliver under the mutex (the front claimant is repaid by
	// the next release of anyone in the pool).
	waitingClaimants atomic.Int64

	// borrowable counts units checked out of the resource and committed to
	// no party: what the workload still needs, held by the framework while
	// a head stands (docs/plan/borrowable-capital.md). Fed by every release
	// made behind a head — a park's, a completion's — that does not complete
	// the head; drawn lock-free by claimants (claimParked), so a returning
	// parked body never enters the mutex while borrowable covers it; drained
	// into the head under mu (publish) the moment it could complete the
	// head. Zero whenever no head stands: the section that retires the last
	// head flushes it to the pot, and a releaser that finds the sentinel
	// gone after its deposit flushes too.
	borrowable atomic.Int64

	// sentinel publishes the head's outstanding need — the front claimant's
	// when one stands, else the front-most unsatisfied demand's — or zero
	// for no head. Written under mu at every section tail (publish, from
	// stillness); read lock-free by the release loop, which enters the mutex
	// only when its units with borrowable's cover it.
	sentinel atomic.Int64

	// head is the party whose need the sentinel publishes — the claimant or
	// demand — so that publish can wake it. A change of party, not of its
	// need, resets overtake; the party is its account, which a demand's
	// claim carries into the claimant it becomes. Guarded by mu.
	head any

	// overtake counts the units that may still be released past the head
	// before a release must serve it: the resource's checked-out units less
	// the head's weight when the party became head — one turnover of the
	// units that may be out beside its share — decremented by every unit a
	// release deposits. Above zero the head is barged: releases deposit,
	// and the head is woken to claim the capital that covers it. At or
	// below zero every release that can complete it does, under mu
	// (docs/plan/borrowable-capital.md, the bound). Reset under mu; the
	// decrement is lock-free, so a release racing the reset counts against
	// whichever head it lands on — an error of one release.
	overtake atomic.Int64

	// headWoken records that the barged head has been offered the wake for
	// the capital now covering it, so the sections that follow do not
	// offer again until the cover is broken — by the head's own draw or a
	// claimant's — and restored. Guarded by mu.
	headWoken bool

	// offered names the demand head the ledger has woken for the capital
	// covering it, so that demand's gate re-check ([Demand.Claimable]) —
	// and no other's — may count borrowable. Written under mu, before the
	// wake it describes; read lock-free.
	offered atomic.Pointer[Demand]

	// anchor publishes the demand queue's front-loaded boundary: the
	// head-most unsatisfied demand, or nil. It is the spill target, the
	// drain entry point, and the barrier gate — the acquisition fast path
	// stays lock-free on this one load, gated exactly when a shortfall
	// exists (a fresh arrival takes from the pot and jumps nobody when
	// every queued reservation is satisfied).
	anchor atomic.Pointer[Demand]

	// demands is the registered-admission queue: unstamped demands stand in
	// arrival order, stamped ones in stamp order across the slots their
	// arrivals created (see place). At rest it is front-loaded: a satisfied
	// prefix, at most one partially-filled entry, an empty suffix —
	// transiently perturbed by in-subtree borrows, restored by spill's
	// front-first priority. An entry leaves exactly at its claim (claim-only
	// retirement). Guarded by mu.
	demands dll.List[*Demand]

	// claimants is the claim-gate queue, FIFO. Entries arrive carrying
	// whatever their reservations still hold — a drained registrant's
	// partial balance, or nothing at all for a returning parked body — and
	// deliveries fill the front first. Guarded by mu.
	claimants dll.List[*Claimant]

	// discountPolicy is the resource's own Discount when it implements
	// [DiscountingResource], else nil — the capability-discovery nil-field
	// test. Resolved once at NewPool; consulted only at stillness
	// (discount.go), where nil means every proven-unservable shortfall
	// waits.
	discountPolicy DiscountingResource
}

// newWake mints the conserved value every completion wake this ledger fires
// carries ([rdvq.Notification]): the wake's consumer settles it by outcome,
// and a forward comes back through ForwardWake.
func (l *ledger) newWake() Wake {
	return Wake{l: l}
}

// ForwardWake is the forward of a claimant wake ([Wake] naming this ledger
// only): the holder could not act on it, so the pool re-proves under its own
// lock what its capital should do. Runs with no lock held; idempotent at
// rest, so late and duplicate forwards are no-ops. It touches no demand's
// outstanding wake — that obligation belongs to the completion wake's holder
// ([Wake.Forward], or the claim) — and an evaluation resumed while one
// stands simply defers again.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) ForwardWake() {
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.forward", "ledger=%p", l)
	}
	l.mu.Lock()
	s, ok := l.stillness(nil)
	l.mu.Unlock()
	l.consult(s, ok)
}

// potEmptyInvariant reports whether the pot may hold units: only when no
// shortfall stands in either queue. Callers assert it after every delivery
// (docs/plan/directed-delivery.md §Spill and the anchor).
//
// It reads queue state, so mu must be held.
func (l *ledger) unservedShortfall() bool {
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		if c.account.shortfall(c.weight) > 0 {
			return true
		}
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) > 0 {
			return true
		}
	}
	return false
}

// frontShortfall returns the head-most demand standing short — the next
// beneficiary of the delivery order, and the fund's. mu must be held.
func (l *ledger) frontShortfall() *Demand {
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) > 0 {
			return d
		}
	}
	return nil
}

// nextShortfall returns the first unsatisfied demand after d in queue order,
// or nil. mu must be held.
func (l *ledger) nextShortfall(d *Demand) *Demand {
	for d = l.demands.Next(d); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) > 0 {
			return d
		}
	}
	return nil
}

// refreshAnchor republishes the head-most unsatisfied demand (or nil) and
// the sentinel, in one scan. mu must be held; every structural or balance
// change to either queue ends by re-deriving them.
func (l *ledger) refreshAnchor() {
	var anchor *Demand
	var head any
	need, weight := uint64(0), uint64(0)
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		if short := c.account.shortfall(c.weight); short > 0 {
			head, need, weight = c, short, c.weight
			break
		}
	}
	var declinedHead *Demand
	var declined uint64
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		short := d.account.shortfall(d.w)
		if short == 0 {
			continue
		}
		if anchor == nil {
			anchor = d
		}
		if need != 0 {
			break
		}
		if !d.declined {
			head, need, weight = d, short, d.w
			break
		}
		if declinedHead == nil {
			declinedHead, declined = d, short
		}
	}
	if need == 0 && declinedHead != nil {
		head, need, weight = declinedHead, declined, declinedHead.w
	}
	l.anchor.Store(anchor)
	l.sentinel.Store(int64(need)) //nolint:gosec // G115: a registered weight
	if partyAccount(head) != partyAccount(l.head) {
		var overtake int64
		if head != nil {
			overtake = int64(l.resource.CheckedOut()) - int64(weight) //nolint:gosec // G115: a registered weight
		}
		l.overtake.Store(overtake)
		l.unwake()
	}
	l.head = head
}

// unwake forgets the barged head's offer: the cover broke or the head
// changed, and the next cover offers afresh. mu must be held.
func (l *ledger) unwake() {
	l.headWoken = false
	if l.offered.Load() != nil {
		l.offered.Store(nil)
	}
}

// partyAccount is the account behind a head party, or nil for none.
func partyAccount(party any) *Account {
	switch p := party.(type) {
	case *Claimant:
		return p.account
	case *Demand:
		return p.account
	}
	return nil
}

// deliver places n released (or newly raised) units into reservations in
// service order — claimant queue front to tail, then demand queue front to
// tail — spilling past satisfied entries into successive shortfalls, and
// returns the residue for the pot. A reservation completed by delivery gets
// its party's one completion wake: the claimant's direct waiter, or the
// demand's attendant (see notifyCompletion for self). mu must be held.
func (l *ledger) deliver(n uint64, self *Demand) (residue uint64) {
	for c := l.claimants.Front(); n > 0 && c != nil; c = l.claimants.Next(c) {
		n = l.fill(c.account, c.weight, n, func() { c.waiter.Notify(l.newWake()) })
	}
	// Presented demands first in seat order, then declined ones in seat
	// order: an absent party is fed only when nobody live is short, so
	// capital parks at declined holders at quiet instead of cycling
	// through them under load. No unit rests in the pot while any
	// shortfall stands, declined included.
	for d := l.demands.Front(); n > 0 && d != nil; d = l.demands.Next(d) {
		if d.declined {
			continue
		}
		n = l.fill(d.account, d.w, n, func() { l.notifyCompletion(d, self) })
	}
	for d := l.demands.Front(); n > 0 && d != nil; d = l.demands.Next(d) {
		if !d.declined {
			continue
		}
		n = l.fill(d.account, d.w, n, func() { l.notifyCompletion(d, self) })
	}
	l.refreshAnchor()
	return n
}

// fill moves up to n units into the account's reservation toward weight and
// returns what remains; when the fill completes the reservation it fires
// wake — the party's single completion signal. mu must be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) fill(a *Account, weight, n uint64, wake func()) uint64 {
	short := a.shortfall(weight)
	if short == 0 {
		return n
	}
	take := min(short, n)
	a.reserved.Add(take)
	if take == short {
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.fill", "ledger=%p Account=%p completed w=%d", l, a, weight)
		}
		wake()
	}
	return n - take
}

// headNeed is the head's outstanding need: the delivery order's next
// beneficiary — the front-most claimant standing short, else the front-most
// presented demand standing short, else the front-most declined one (an
// absent party is fed only when nobody live is short, as deliver orders
// it) — or 0 when no shortfall stands in either queue. A whole claimant
// waiting to finish is not a head; the units behind it are the next
// shortfall's. mu must be held.
func (l *ledger) headNeed() uint64 {
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		if short := c.account.shortfall(c.weight); short > 0 {
			return short
		}
	}
	var declined uint64
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		short := d.account.shortfall(d.w)
		if short == 0 {
			continue
		}
		if !d.declined {
			return short
		}
		if declined == 0 {
			declined = short
		}
	}
	return declined
}

// publish is every mutex section's tail for the borrowable count: while
// borrowable covers the head it wakes a barged head, which draws the
// capital in its own claim, and completes from borrowable an overtaken
// head or one whose wake did not land (the invariant: no unit rests
// borrowable, unlooked at, while it could complete the head); it flushes
// borrowable to the pot when no head remains. The sentinel itself is exact
// under mu (refreshAnchor). self is the demand whose owner is the
// evaluating goroutine (notifyCompletion). mu must be held.
func (l *ledger) publish(self *Demand) {
	refused := false
	for {
		need := uint64(l.sentinel.Load()) //nolint:gosec // G115: the sentinel is never negative
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.publish", "ledger=%p need=%d borrowable=%d overtake=%d",
				l, need, l.borrowable.Load(), l.overtake.Load())
		}
		if need == 0 {
			l.unwake()
			l.flushBorrowable()
			return
		}
		b := l.borrowable.Load()
		if uint64(b) < need { //nolint:gosec // G115: borrowable is never negative
			l.unwake()
			return
		}
		if l.overtake.Load() > 0 && !refused {
			if l.headWoken {
				return
			}
			if l.wakeHead(self) {
				l.headWoken = true
				return
			}
			// The offer did not land: no party will come for this cover on
			// its own, so this section delivers it. The allowance counts
			// units that passed the head and is untouched; the next cover
			// is offered afresh.
			refused = true
		}
		if !l.borrowable.CompareAndSwap(b, b-int64(need)) { //nolint:gosec // G115: need ≤ b
			continue // a claimant drew meanwhile
		}
		if residue := l.deliver(need, self); residue > 0 {
			l.borrowable.Add(int64(residue)) //nolint:gosec // G115: residue ≤ need
		}
	}
}

// flushBorrowable returns borrowable to the pot: nothing in the workload
// needs it once no head stands. Safe without mu — a claimant's concurrent
// draw either lands before the swap or fails its CAS and falls to the pot
// — and idempotent.
func (l *ledger) flushBorrowable() {
	if l.borrowable.Load() == 0 {
		return // the common case: a plain load, no write to the shared line
	}
	if b := l.borrowable.Swap(0); b > 0 {
		l.resource.Release(int(b))
	}
}

// wakeHead offers the barged head the ledger's wake: borrowable covers it
// and its own claim may take the capital (a demand's re-check sees the
// offer, [Demand.Claimable]; a claimant's finish draws), or find a claimant
// took it first and wait on, still head. The wake names the ledger, not
// the demand — no completion is owed, so its forward is the ledger's
// re-evaluation and it records nothing on the demand. It reports whether
// the offer landed: reached a party that will act on it without any
// further event. A claimant's lands only in a registered wait; a demand's
// only in an attendant with no attempt in flight, and an attempt in flight
// re-checks once for each offer it refuses, which is why publish offers
// once per cover. A refusal declines nobody: publish delivers the refused
// cover, and that completion judges the attendant. The evaluating
// goroutine's own demand (self) is never offered; its cover is delivered
// and its re-check reads the result. The offer is recorded before the
// wake, so a woken party that looks at once finds it. mu must be held.
func (l *ledger) wakeHead(self *Demand) bool {
	switch h := l.head.(type) {
	case *Claimant:
		return h.waiter.Notify(l.newWake())
	case *Demand:
		if att := h.attendant; h != self && att != nil {
			l.offered.Store(h)
			if att.Notify(l.newWake()) {
				return true
			}
			l.offered.Store(nil)
		}
	}
	return false
}

// takeBorrowable draws n units from borrowable when it holds them, with
// one CAS and no lock — the draw of every party that may take the capital
// the workload holds: a returning parked body, a claimant at its claim, a
// woken head (docs/plan/borrowable-capital.md).
func (l *ledger) takeBorrowable(n uint64) bool {
	for {
		b := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
		if b < n {
			return false
		}
		if l.borrowable.CompareAndSwap(int64(b), int64(b-n)) { //nolint:gosec // G115: n ≤ b
			return true
		}
	}
}

// drawBorrowable moves short units from borrowable into a's reservation
// when borrowable holds them. mu must be held.
func (l *ledger) drawBorrowable(a *Account, short uint64) bool {
	if !l.takeBorrowable(short) {
		return false
	}
	a.reserved.Add(short)
	return true
}

// release returns a running body's w units to the pool: the in-use debit
// comes off, and the units flow by the delivery order.
func (l *ledger) release(w uint64) {
	l.inUse.Add(-int64(w)) //nolint:gosec // G115: w came from a validated int weight
	l.releaseUnits(w)
}

// releaseReserved returns a private, never-claimed reservation to the pool —
// the freed-without-executing path. Same flow as release without the in-use
// debit (the units never converted).
func (l *ledger) releaseReserved(w uint64) {
	l.releaseUnits(w)
}

// releaseUnits flows w returning units by the delivery order, lock-free
// unless they complete the head (docs/plan/borrowable-capital.md, the
// release and the bound). With no head the units go straight home to the
// pot, and the post-release re-check closes the racing-registrant window
// (a registration that lost the race re-derives capacity from the pot in
// its own mutex sweep). With a head standing, units that cannot complete it
// join borrowable with one CAS, where a claimant may take them. While the
// head is barged every release's units join borrowable too, and the one
// whose deposit covers the head runs a section, whose tail wakes the head
// to draw them for itself (publish). Units that can complete an overtaken
// head are held with borrowable's and delivered under the mutex, or
// returned to borrowable when the head changed meanwhile.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) releaseUnits(w uint64) {
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.release", "ledger=%p w=%d guarded=%v", l, w, l.guarded())
	}
	have := w // units in this releaser's hands
	for {
		need := uint64(l.sentinel.Load()) //nolint:gosec // G115: the sentinel is never negative
		if need == 0 {
			if have > 0 {
				l.resource.Release(int(have)) //nolint:gosec // G115: bounded by a validated int weight
			}
			l.flushBorrowable()
			if l.guarded() {
				// A shortfall registered between the sentinel load and the
				// pot deposit: sweep the pot back through delivery so the
				// deposit cannot strand. Paired with the registering side's
				// own mutex-held sweep, one of the two always observes the
				// other — deposit-then-load here, register-then-sweep there.
				l.mu.Lock()
				l.sweepPot(nil)
				s, ok := l.stillness(nil)
				l.mu.Unlock()
				l.consult(s, ok)
			}
			return
		}
		b := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
		barged := l.overtake.Load() > 0
		if barged || b+have < need {
			deposited := have
			if have > 0 {
				if !l.borrowable.CompareAndSwap(int64(b), int64(b+have)) { //nolint:gosec // G115: bounded sums
					continue
				}
				l.overtake.Add(-int64(have)) //nolint:gosec // G115: bounded by a validated int weight
				b += have
				have = 0
			}
			switch {
			case barged && b >= need:
				// Borrowable covers the barged head — by this deposit, or by
				// units this loop returned when the head changed under it.
				// The section's tail wakes the head to draw the capital, or
				// flushes if it left.
			case deposited == 0:
				return // nothing new rests borrowable; the head still needs more
			case l.inUse.Load() == 0:
				// The deposit may have idled the pool: nothing in use, the
				// head still short. That is the premises-true transition
				// the stillness proof judges (a head no capacity can ever
				// cover is refused there), so it evaluates like a delivery
				// would have. A release that leaves bodies running skips
				// the mutex entirely.
			default:
				// Go around once more with nothing in hand: the head may
				// have left (the deposit then flushes) or its need may have
				// dropped past what borrowable now holds (the deposit then
				// serves it). Either way the units never rest where nobody
				// looks.
				continue
			}
			l.mu.Lock()
			s, ok := l.stillness(nil)
			l.mu.Unlock()
			l.consult(s, ok)
			return
		}
		// The overtaken head takes exactly its need; what this release holds
		// beyond its part of that passes into borrowable in the same CAS.
		if after := b + have - need; after != b {
			if !l.borrowable.CompareAndSwap(int64(b), int64(after)) { //nolint:gosec // G115: bounded sums
				continue // a claimant drew meanwhile
			}
			if after > b {
				l.overtake.Add(-int64(after - b)) //nolint:gosec // G115: bounded sums
			}
		}
		held := need
		l.mu.Lock()
		if now := uint64(l.sentinel.Load()); now == 0 || held < now { //nolint:gosec // G115: exact under mu
			// The head changed under us. The units go back to borrowable,
			// where a claimant can see them, and the loop re-evaluates.
			l.mu.Unlock()
			l.borrowable.Add(int64(held)) //nolint:gosec // G115: bounded sums
			have = 0
			continue
		}
		if residue := l.deliver(held, nil); residue > 0 {
			l.borrowable.Add(int64(residue)) //nolint:gosec // G115: residue ≤ held
		}
		s, ok := l.stillness(nil)
		l.mu.Unlock()
		l.consult(s, ok)
		return
	}
}

// guarded reports whether a release may bypass delivery: only when no party
// anywhere could be owed the units — no anchored demand shortfall, no
// claimant blocked at the gate.
func (l *ledger) guarded() bool {
	return l.anchor.Load() != nil || l.waitingClaimants.Load() != 0
}

// sweepPot draws whatever the pot can supply toward the outstanding
// shortfalls and delivers it — the registration-side arm that closes the
// draw/register race (docs/plan/directed-delivery.md §The Resource
// taxonomy), and the release-side compensation's shared body. mu must be
// held.
func (l *ledger) sweepPot(self *Demand) {
	need := l.totalShortfall()
	if need == 0 {
		return
	}
	got := l.resource.TryAcquireUpTo(int(need)) //nolint:gosec // G115: shortfall bounded by registered weights
	if got == 0 {
		return
	}
	if residue := l.deliver(uint64(got), self); residue > 0 { //nolint:gosec // G115: got is a 0..need draw
		l.resource.Release(int(residue)) //nolint:gosec // G115: residue ≤ got
	}
}

// totalShortfall sums both queues' unfilled amounts. mu must be held.
func (l *ledger) totalShortfall() (sum uint64) {
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		sum += c.account.shortfall(c.weight)
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		sum += d.account.shortfall(d.w)
	}
	return
}

// recallToFront runs the drain discipline for the beneficiary with nothing
// ahead of it — the front claimant's recall
// (docs/plan/directed-delivery.md §The drain discipline). Sources behind the
// beneficiary drain freely, deepest-first: demands' reservations tail-first,
// then junior claimants' reservations tail-first. Units behind the front
// cannot advance their own holders until the front completes — deliveries
// serve the front first — so moving them forward costs their holders
// nothing in service order and accelerates the completion the whole queue
// waits on. There are no exclusions and no pairwise debt: the drained
// holders keep their queue positions and are made whole by delivery order.
//
// It runs, mu held, at every point the pool's parked money changes shape
// with a front claimant standing: a party registered (its carried residue
// became drainable), the front advanced, a departure re-homed units. This
// is the liveness backstop the completion-signal model rests on — without
// it, capacity fragmented across partial reservations of parked parties
// deadlocks with nothing in use and nothing owed a wake.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) recallToFront() {
	front := l.claimants.Front()
	if front == nil {
		return
	}
	need := front.account.shortfall(front.weight)
	if need == 0 {
		return
	}
	for d := l.demands.Back(); need > 0 && d != nil; d = l.demands.Prev(d) {
		need -= l.drain(d.account, front.account, need)
	}
	for c := l.claimants.Back(); need > 0 && c != nil && c != front; c = l.claimants.Prev(c) {
		need -= l.drain(c.account, front.account, need)
	}
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.recallToFront",
			"ledger=%p Claimant=%p w=%d still-short=%d", l, front, front.weight, need)
	}
	if need == 0 {
		front.waiter.Notify(l.newWake())
	}
	l.refreshAnchor()
}

// conservationProbe is TEMPORARY wedge-4 diagnostic instrumentation (see
// WORKING_NOTES): at a mutex-section tail it compares the resource's
// checked-out count against the pool-side accounted sum Σ reserved + in-use.
// The difference (slack) is legitimately positive while private draws are
// outstanding — handles hold them outside the pool's view — and transiently
// negative under another party's debit-first claim; at a rest state with all
// workers idle it must be zero, so a persistent nonzero residue is a
// conservation leak and its first divergence names the leaking path. mu must
// be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) conservationProbe() {
	if !trace.IsEnabled() {
		return
	}
	var reserved uint64
	for c := l.claimants.Front(); c != nil; c = l.claimants.Next(c) {
		reserved += c.account.reserved.Load()
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		reserved += d.account.reserved.Load()
	}
	inUse := l.inUse.Load()
	borrowable := l.borrowable.Load()
	out := l.resource.CheckedOut()
	//nolint:gosec // G115: diagnostic arithmetic only
	slack := int64(out) - int64(reserved) - inUse - borrowable
	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.conserve",
			"ledger=%p checkedOut=%d reserved=%d inUse=%d borrowable=%d slack=%d", l, out, reserved, inUse, borrowable, slack)
	}
}

// fundWalk serves the queued patient capital at rest. It walks the demand
// queue once, front to tail; at each unsatisfied entry whose shortfall the
// other reservations can cover, it completes the reservation (fundOne) and
// fires the attendant, whose report says whether the wake LANDED — reached a
// party that will act without any further event. Landed: the walk stops,
// reporting true — the capital is committed where the delivery order put it,
// the wake stands outstanding on the recipient ([Demand.wakeOutstanding])
// until its owner settles it, and the settle is the imminent motion. Missed
// (the wake persisted as a credit no parked party will see): the completed
// balance is ordinary patient capital for the walk's later candidates, and
// the walk knocks on the next door — the loop that finds a responsive owner
// when the front-most ones are deaf. An uncoverable candidate is skipped
// without a wake (completion-only signals), and so is a DECLINED one — a
// demand whose last grant came back by forward ([Demand.declined]): its
// owner cannot convert until something changes elsewhere, and will
// re-present when it does.
//
// Each entry is visited at most once, so the walk is bounded and — running
// only at proven rest, on a deterministic order — idempotent: successive
// evaluations of an unchanged queue land the capital identically, which is
// what makes rest-time reassignment unable to reverse itself. mu must be
// held; the walk runs with the claimant queue empty (its sole caller is the
// stillness evaluation's demand branch, which a standing front claimant
// preempts, and no claimant can arrive while mu is held).
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) fundWalk(self *Demand) (landed, granted bool) {
	if l.claimants.Front() != nil {
		panic("permits: fund walk with a claimant standing")
	}
	for d := l.demands.Front(); d != nil; d = l.demands.Next(d) {
		if d.account.shortfall(d.w) == 0 || d.declined {
			continue
		}
		if !l.fundOne(d, false) {
			continue
		}
		granted = true
		if l.notifyCompletion(d, self) {
			return true, granted
		}
	}
	return false, granted
}

// fundOne assembles d's shortfall from the queued patient capital: juniors
// behind drain first, deepest-first — they cannot advance before d, so that
// drain costs nothing in service order — then the entries ahead that are
// not assembling, nearest first so the most senior holder is disturbed
// last. A senior ahead is assembling while it stands short and its owner
// is coming: its partial balance is that party's own front-first assembly,
// and moving it tail-ward would both jump the queue and starve a heavy
// demand behind lighter ones. A DECLINED senior is not assembling — its
// owner cannot convert until something changes at another pool — so its
// balance, whole or partial, is patient capital like a satisfied entry's;
// a delivery it received in service order would otherwise sit dead while
// a party behind it stands one unit short. A drained holder keeps its seat
// and is repaid by delivery order, with a fresh completion wake on each
// re-completion. Unless partial is set, nothing moves at all when the
// sources cannot cover the shortfall. Reports whether the reservation
// completed; the caller owes the completion wake (notifyCompletion). mu
// must be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) fundOne(d *Demand, partial bool) bool {
	a := d.account
	if a == nil || !l.demands.Owns(d) {
		panic("permits: fund of an unregistered demand")
	}
	need := a.shortfall(d.w)
	if need == 0 {
		return false
	}
	if !partial {
		avail := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
		ahead := true
		for dm := l.demands.Front(); avail < need && dm != nil; dm = l.demands.Next(dm) {
			if dm == d {
				ahead = false
				continue
			}
			if ahead && dm.account.shortfall(dm.w) > 0 && !dm.declined {
				continue
			}
			avail += dm.account.reserved.Load()
		}
		if avail < need {
			if trace.IsEnabled() {
				trace.Logf(context.Background(), "permits.fund",
					"ledger=%p Demand=%p w=%d uncoverable need=%d avail=%d declined=%v", l, d, d.w, need, avail, d.declined)
			}
			return false
		}
	}

	// Borrowable first: it is patient capital that belongs to no party, so
	// taking it disturbs nobody (docs/plan/borrowable-capital.md).
	for need > 0 {
		b := uint64(l.borrowable.Load()) //nolint:gosec // G115: borrowable is never negative
		take := min(b, need)
		if take == 0 {
			break
		}
		if l.borrowable.CompareAndSwap(int64(b), int64(b-take)) { //nolint:gosec // G115: take ≤ b
			a.reserved.Add(take)
			need -= take
		}
	}
	for dm := l.demands.Back(); need > 0 && dm != d; dm = l.demands.Prev(dm) {
		need -= l.drain(dm.account, a, need)
	}
	for dm := l.demands.Prev(d); need > 0 && dm != nil; dm = l.demands.Prev(dm) {
		if dm.account.shortfall(dm.w) > 0 && !dm.declined {
			continue
		}
		need -= l.drain(dm.account, a, need)
	}

	if trace.IsEnabled() {
		trace.Logf(context.Background(), "permits.fund",
			"ledger=%p Demand=%p w=%d reserved=%d attended=%v", l, d, d.w, a.reserved.Load(), d.attendant != nil)
	}
	l.refreshAnchor()
	return a.shortfall(d.w) == 0
}

// notifyCompletion fires a completed demand reservation's completion signal
// — the one wake every completing fill, distribution, or fund grant owes —
// and reports whether it landed: reached a party that will act without any
// further event. The wake names the demand ([Wake]): its holder
// settles it by outcome — the claim consumes it, or its forward returns it
// here — and while it stands the demand is outstanding
// ([Demand.wakeOutstanding]), pending motion no bystander may drain.
//
// self is the demand whose owner is the evaluating goroutine itself — the
// party arming, registering, or forwarding, whose own re-check follows this
// section: its completion is landed by construction, fires nothing, and
// records nothing (nobody holds a wake for it; the re-check-to-claim window
// is the unprotected driving window). Any other demand's completion lands
// only through its attendant; one with no attendant was told nothing and
// no attempt is guaranteed, so it does not land — the balance stays
// patient, and the owner's next arm re-evaluates. mu must be held.
//
//nolint:contextcheck // background context used only for tracing
func (l *ledger) notifyCompletion(d, self *Demand) bool {
	if d == self {
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.notify", "ledger=%p Demand=%p completed as its own attendance", l, d)
		}
		return true
	}
	att := d.attendant
	if att == nil {
		// A cycling owner: its own re-presentation is the attendance and
		// its re-check is the taker. Not a landing, not a decline.
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.notify", "ledger=%p Demand=%p completed UNATTENDED, not landed", l, d)
		}
		return false
	}
	if !att.Notify(Wake{d: d, gen: d.gen.Load()}) {
		// The armed attendant is deaf: nobody is coming until the owner
		// re-presents, so the balance becomes lendable ([Demand.declined])
		// and the wake dies with this report — the offer was the attempt.
		d.declined = true
		if trace.IsEnabled() {
			trace.Logf(context.Background(), "permits.notify", "ledger=%p Demand=%p completed DEAF, declined", l, d)
		}
		return false
	}
	// A landing is re-attendance: the taker's attempt is coming, whatever
	// verdict stood before.
	d.wakeOutstanding = true
	d.declined = false
	return true
}

// distribute pushes a registering party's carried balance to the pool's
// standing shortfalls, in the same service order a release's delivery uses
// — claimants front to tail, then demands front to tail — stopping when
// the units or the shortfalls run out. Registration is an idling
// transition, so the push runs in the registration's own mutex section: a
// junior holding units while seniors stand short is the front-loaded
// shape's violation, repaired at the moment it would arise (a converted
// below-prefix entry surrenders its whole balance the same way,
// docs/plan/pot-at-park.md §Postpone). until bounds the demand sweep at
// the distributor's own queue position — exactly self-exclusion. The
// remainder stays home in the reservation: this is a ledger transfer, not
// a release, so the pot is never touched, and the distributor keeps its
// queue position with delivery order owing it repair. A reservation
// completed here gets its party's one completion wake, exactly as
// delivery's fill fires it. mu must be held.
func (l *ledger) distribute(from *Account, until *Demand) {
	avail := from.reserved.Load()
	if avail == 0 {
		return
	}
	for c := l.claimants.Front(); avail > 0 && c != nil; c = l.claimants.Next(c) {
		avail -= l.give(from, c.account, c.weight, avail, func() { c.waiter.Notify(l.newWake()) })
	}
	for dm := l.demands.Front(); avail > 0 && dm != nil && dm != until; dm = l.demands.Next(dm) {
		avail -= l.give(from, dm.account, dm.w, avail, func() { l.notifyCompletion(dm, until) })
	}
	l.refreshAnchor()
}

// give moves up to avail units from a distributor's reservation toward a
// recipient's weight — distribution's fill, firing wake when it completes
// the recipient's reservation. mu must be held.
func (l *ledger) give(from, to *Account, weight, avail uint64, wake func()) uint64 {
	short := to.shortfall(weight)
	if short == 0 {
		return 0
	}
	take := l.drain(from, to, min(short, avail))
	if take == short {
		wake()
	}
	return take
}

// drain moves up to need units from one reservation to another — the
// ledger transfer at the heart of distribution and recall. The drained
// holder keeps its queue position and is made whole by delivery order; no
// receivable exists, because permits are fungible and every holder of idle
// units is queued (docs/plan/pot-at-park.md §The invariant). mu must be
// held.
func (l *ledger) drain(from, to *Account, need uint64) uint64 {
	take := min(from.reserved.Load(), need)
	if take > 0 {
		from.reserved.Add(-take)
		to.reserved.Add(take)
	}
	return take
}
