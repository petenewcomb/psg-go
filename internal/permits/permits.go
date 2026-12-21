// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/sll"
)

// HoldableResource is the pluggable accounting object permits are drawn from —
// the extension point for resources whose units can be held idle and returned
// (semaphore, memory, weighted). Holdability is what admits a resource to the
// full reservation model: queues, reservations, borrowable, and claims all
// hold units that Release will eventually bring home
// (docs/plan/directed-delivery.md §Resource taxonomy).
//
// TryAcquireUpTo checks out min(free, n) units and returns the amount drawn
// (0 when nothing is free). A partial draw is not a failure: the caller
// registers, and what it drew joins the capital the pool holds for its
// waiting parties. Implementations should commit the draw as a single atomic
// min(free, n) step — one observed free state then yields at most one partial
// grant, concurrent claimants resolve without double-counting, and the window
// between draw and registration is closed by the registration's pool-mutex
// sweep.
//
// CheckedOut reports the units currently out of the resource — drawn and
// not yet released. A holdable resource keeps this state in some form to
// give units back out on Release; the pool reads it when a party becomes
// the head, to bound how many units may pass the head before a release
// must serve it (docs/plan/borrowable-capital.md, the bound).
type HoldableResource interface {
	TryAcquireUpTo(n int) int
	Release(n int)
	CheckedOut() int
}

// EphemeralResource is the extension point for consume-on-acquire resources —
// units that are spent at acquisition and never released (rate is the
// canonical example). With no releases there are no capacity events, so an
// ephemeral resource cannot back the reservation model: its pool degenerates
// to an admission gate (barrier, FIFO, all-or-nothing head retry — no
// reservations, no claimants), and the resource itself must supply the
// re-drive that releases supply elsewhere. That channel is the refusal's
// retryAt: the earliest instant a retry could succeed (a rate resource folds
// its refill schedule into the refusal), which the admission gate uses to
// schedule the head's next attempt; it is meaningless when ok is true. Pools
// do not yet accept one — the admission-gate degeneration is unbuilt
// (docs/plan/directed-delivery.md §Resource taxonomy); the interface fixes
// the taxonomy so holdable-only machinery states its requirement as a type.
type EphemeralResource interface {
	TryAcquire(n int) (ok bool, retryAt time.Time)
}

// DiscountingResource is the optional holdable capability consulted when the
// pool has proven a front party's shortfall unservable from anything inside
// the system: the stillness proof (see ledger.stillness) has established that
// nothing is in use, every other reservation is drained, the pot is dry, and
// the accounted sum covers everything checked out. Only the resource itself
// can then say whether capacity will ever appear, so the verdict is delegated:
//
//	discount > 0           — discount: admit the party at a reduced price
//	                         (declared − discount). The discount arm is not
//	                         yet wired: the pool treats an unexpected discount
//	                         verdict as wait — the safe polarity — and the
//	                         obligation to build it is recorded in
//	                         WORKING_NOTES (docs/plan/pot-at-park.md).
//	discount == 0, err nil — wait: the party keeps waiting. NO commitment —
//	                         a later consult may answer differently. The
//	                         obligation is the resource's: having said "not
//	                         now", it must ensure a capacity event eventually
//	                         re-drives the pool (a release, a raise via
//	                         [Pool.NotifyCapacity]), or the party wedges.
//	err != nil             — refuse: the party's admission fails terminally
//	                         with err (the resource's own reason). The pool
//	                         settles its balance home and latches the error
//	                         on its queue frame for the owner to read.
//
// shortfall is the front party's unfilled amount; accounted is the pool-side
// sum of every reservation plus in-use at the proof point. Their sum is the
// party's full footprint — at stillness, accounted equals the party's own
// balance, so shortfall+accounted is the whole declared weight, which is what
// a capacity-bounded policy compares against its limit. The resource's own
// half of the proof is comparing accounted against its checked-out count:
// inequality means units are in flight outside the pool's view (a private
// draw mid-handoff), and the only sound answer is wait.
//
// Discount runs with no pool lock held and may be called concurrently; no
// verdict takes effect unless its premises were still exact at commit.
// A wait answer obligates the resource to remember nothing. Discount must
// not call back into the pool.
type DiscountingResource interface {
	HoldableResource
	Discount(shortfall, accounted int) (discount int, err error)
}

// Pool is the Resource boundary: the admission gate, the two service queues,
// and the money model over the backing resource (the embedded ledger). It is
// the only place units cross in or out of the Resource.
type Pool struct {
	ledger

	// rank is a process-global monotonic identity assigned at construction. It is
	// the canonical global acquisition order over Pools: an op that binds several
	// limiters acquires them in ascending rank, and because every op uses the same
	// order, a joint acquirer blocked at one limiter holds only limiters ordered
	// before it — every wait-for edge points strictly up the order, so no cycle can
	// close (weighted-acquisition.md §"Multi-limiter: the FIFO under joint
	// admission"). All limiters are holdable, so creation order — a stable
	// total order — suffices.
	rank uint64
}

// nextPoolRank issues the process-global monotonic Pool ranks.
var nextPoolRank atomic.Uint64

// arbitrationClock is the package-level virtual clock behind admission
// stamps: a process-global monotonic counter whose readings order joint
// admissions by entry into contention. 0 is reserved to mean unstamped,
// so the first stamp is 1.
var arbitrationClock atomic.Uint64

// NextStamp mints an arbitration stamp: the virtual-clock reading a joint
// admission takes at its first gate miss — its entry into contention — and
// keeps for life, presenting it with every demand it registers. Stamps are
// nonzero and strictly increasing process-wide, and every pool queues its
// stamped demands in stamp order, so concurrent joint admissions meet in
// the same relative order at every pool they share.
func NextStamp() uint64 {
	return arbitrationClock.Add(1)
}

// NewPool returns a Pool drawing permits from r. When r implements
// [DiscountingResource] its policy is consulted at stillness; otherwise every
// proven-unservable shortfall waits (the safe polarity — capacity events are
// the only re-drive).
func NewPool(r HoldableResource) *Pool {
	if r == nil {
		panic("permits: nil HoldableResource")
	}
	p := &Pool{rank: nextPoolRank.Add(1)}
	p.resource = r
	if dr, ok := r.(DiscountingResource); ok {
		p.discountPolicy = dr
	}
	return p
}

// Rank returns this Pool's position in the canonical global acquisition order.
func (p *Pool) Rank() uint64 { return p.rank }

// Resource returns the Pool's backing Resource — the accounting object permits are drawn
// from. Callers that constructed the Resource use it to reach Resource-specific controls
// (e.g. a semaphore's dynamic capacity), type-asserting back to the concrete type.
func (p *Pool) Resource() HoldableResource {
	return p.resource
}

// NotifyCapacity delivers an externally minted capacity event — the Resource's
// capacity moved without any release (a concurrency-limit change). A raise
// sweeps the new capacity into standing shortfalls; a lowering may prove a
// standing front unservable, which the stillness epilogue evaluates.
func (p *Pool) NotifyCapacity() {
	p.epoch.Add(1)
	p.lock()
	p.sweepPot()
	p.refreshAnchor()
	s, ok := p.stillness(nil)
	p.unlock()
	p.consult(s, ok)
}

// TryReserve attempts an arrival's happy-path reservation: draw up to w from
// the pot in one atomic step, returning the amount drawn. w means the
// reservation is whole and stays private to the caller's handle (no account,
// no queue, no mutex); anything less is the caller's cue to register,
// carrying the partial draw.
// TryReserveBarred is [Pool.TryReserve] that also reports whether the draw
// was barred by a waiting party that stood uncovered.
func (p *Pool) TryReserveBarred(w int) (int, bool) {
	drawn, barred := p.tryReserveBarred(uint64(w)) //nolint:gosec // G115: w is a validated positive weight
	return int(drawn), barred                      //nolint:gosec // G115: the draw is 0..w
}

func (p *Pool) TryReserve(w int) int {
	//nolint:gosec // G115: w is a validated positive weight; the draw is 0..w
	return int(p.tryReserve(uint64(w)))
}

// Register turns a short arrival into a registered demand: the partial draw
// joins borrowable, and d links until its claim retires it. stamp is the admission's arbitration stamp ([NextStamp];
// 0 unstamped): an unstamped demand joins at the queue's tail, a stamped one
// joins the queue's stamped occupants in stamp order. The section's walk
// covers the parties by order (docs/plan/order-entitlement.md). A
// converted joint below-prefix draw registers the same way with drawn == w:
// unless a party ahead stands uncovered, its own draw covers it, so the
// pool's happy path stays open.
func (p *Pool) Register(d *Demand, a *Account, w, drawn int, stamp uint64) {
	if w < 1 {
		panic("permits: Register weight < 1")
	}
	if drawn < 0 || drawn > w {
		panic("permits: Register drawn outside 0..w")
	}
	// Publish the registration identity BEFORE the demand links: the owner's
	// later SetAttendant must take the mutex arm for every registered demand
	// (the plain arm is sound only while deliverers cannot reach it), and
	// retirement's nil store always follows the unlink, so the order cannot
	// resurrect a retired registration.
	d.pool.Store(p)
	//nolint:gosec // G115: both validated just above
	p.register(d, a, uint64(w), uint64(drawn), stamp)
}

// RegisterDeferred is [Pool.Register] for an owner that must not wait for
// the pool's mutex — a relaying attempt on a scheduler worker. att becomes
// the demand's attendant before the demand is published; asks is as for
// [Demand.Ask] (it ends a decline here). The registration completes now if
// the mutex is free, else when its holder releases it; either way the
// demand counts as registered on return ([Demand.Registered]), and its
// attendant hears its offers and completions.
func (p *Pool) RegisterDeferred(d *Demand, a *Account, w, drawn int, stamp uint64, att Attendant, asks bool) {
	if w < 1 {
		panic("permits: RegisterDeferred weight < 1")
	}
	if drawn < 0 || drawn > w {
		panic("permits: RegisterDeferred drawn outside 0..w")
	}
	//nolint:gosec // G115: both validated just above
	prepareRegistration(d, a, uint64(w), uint64(drawn), stamp)
	d.attendant = att
	if asks {
		d.declinedAt = 0
	}
	d.pool.Store(p)
	p.registerDeferred(d)
}

// ClaimPrivate converts a whole private reservation to in-use at the run
// boundary: pure accounting, atomics only — the units were drawn from the pot
// at reserve time and no other party can see them.
func (p *Pool) ClaimPrivate(w int) {
	//nolint:gosec // G115: w is a validated positive weight
	p.claimPrivate(uint64(w))
}

// ClaimRegistered runs a registered admission's claim at the run boundary:
// success retires the demand and returns nil; a miss (the order moved its
// cover to a party ahead before the claim) retires it and returns the
// claimant frame to block on with [Pool.AwaitClaim].
func (p *Pool) ClaimRegistered(d *Demand) *Claimant {
	return p.claimRegistered(d)
}

// ClaimParked runs a returning parked body's claim: drawn is whatever the
// pot's fast path yielded short of w (the caller's [Pool.TryReserve]). A
// returning body is a claimant, and claimants draw borrowable lock-free
// (docs/plan/borrowable-capital.md): when borrowable covers the shortfall
// the claim converts at once and nil is returned. Otherwise the party joins
// the claimant queue at the tail — behind every queued claimant, ahead of
// every demand — to wait for the rest to come home. The whole-draw fast
// path belongs to the caller ([Pool.TryReserve] == w, then
// [Pool.ClaimPrivate]); this is the contended tier.
func (p *Pool) ClaimParked(a *Account, w, drawn int) *Claimant {
	if drawn > 0 {
		//nolint:gosec // G115: drawn is a 0..w pot draw
		a.reserved.Add(uint64(drawn))
	}
	//nolint:gosec // G115: w is a validated positive weight
	return p.claimParked(a, uint64(w))
}

// AwaitClaim blocks a claimant until its reservation is whole and converted
// to in-use (claimed true; the frame is spent), the resource refuses it at
// stillness (err non-nil, terminal; the frame is spent and its balance
// already settled home), or done fires (claimed false, err nil; the caller
// owns the subsequent [Pool.Depart]).
func (p *Pool) AwaitClaim(c *Claimant, done <-chan struct{}) (claimed bool, err error) {
	return p.awaitClaim(c, done)
}

// Release returns a running body's w units to the pool — a completion, or a
// park (docs/plan/pot-at-park.md: a parked body holds nothing). The in-use
// debit comes off and the units flow by the delivery order; with nobody
// waiting this is the lock-free fast path.
func (p *Pool) Release(w int) {
	//nolint:gosec // G115: w is a validated positive weight
	p.release(uint64(w))
}

// ReleaseReserved returns a private, never-claimed reservation to the pool —
// the freed-without-executing path for a happy-path admission abandoned
// between its draw and its claim. Same delivery flow as [Pool.Release]
// without the in-use debit.
func (p *Pool) ReleaseReserved(w int) {
	//nolint:gosec // G115: w is a validated positive weight
	p.releaseReserved(uint64(w))
}

// Depart settles a party that will never run — a cancelled or abandoned
// registration (d), a claim wait the owner gave up (c), or both ends of the
// same admission. Its placed cover joins borrowable and its account closes.
func (p *Pool) Depart(d *Demand, c *Claimant) {
	p.depart(d, c)
}

// SettleExited settles one account taken by an exiting body's anchor Close:
// the party will never return, so its ledger routes home now rather than at
// the meta's recycle. An account already closed by an earlier departure is
// terminally zero — nothing to do.
func (p *Pool) SettleExited(a *Account) {
	p.settleExited(a)
}

// Attendant is a registered demand's wake target, standing for its owner:
// the waiter of an owner that parks, or the relay of the queue holding the
// owner's postponed work. A demand with no attendant has an owner that is
// cycling, and that owner is present. A delivery
// that completes the demand's reservation fires exactly its attendant — the
// party's one completion signal (docs/plan/directed-delivery.md) — carrying
// the pool-minted conserved wake ([rdvq.Notification]) its taker settles by
// outcome.
//
// Notify reports whether the wake LANDED: it reached a party that will act
// without any further event — a parked waiter took it, or the relayed queue
// woke a parked worker or spawned one and holds the wake for it. The report
// is the offer's only oracle (docs/notification-conservation.md): a false
// report means the armed attendant is deaf and the carried value dies with
// the report — the pool still holds its mutex and its evaluation is live, so
// nothing is owed. A deaf report changes nothing at the pool: the capital
// stays (docs/plan/capital-movement.md, rule 4).
//
// Absent reports whether the owner is known absent: it will not come back
// to the demand without a further event. The pool is told absence, never
// infers it (docs/plan/capital-movement.md, rule 3), and moves an owner's
// capital backward only while it is absent (rule 2).
type Attendant interface {
	Notify(Wake) bool
	Absent() bool
}

// Demand is the caller-held identity of one registered admission — the
// conservation token of weighted-acquisition.md Decision 4: a registered
// demand is retired by its claim or explicitly departed, never dropped, and
// the CALLER holds the identity so re-presentations reach the SAME queue
// entry. Obtain one from [NewDemand] (pooled; return it with [Demand.Free])
// or embed one in a pooled host — the zero value is ready. A Demand's
// operations are externally serialized — one goroutine at a time, like the
// handle that carries it; what other goroutines observe is published through
// the pool mutex and the demand's atomics.
type Demand struct {
	// Links is the demand's membership in the pool's demand queue.
	// Registered ⇔ linked. Guarded by the pool's mu.
	dll.Links[*Demand]

	// pool is non-nil exactly while the demand is registered in that Pool —
	// published atomically so the owner's lifecycle checks ([Demand.Registered])
	// stay lock-free.
	pool atomic.Pointer[Pool]

	// w is the registered weight (0 when not registered) — stamped at
	// registration; re-presentations carry it unchanged (weigh-once).
	w uint64

	// stamp is the arbitration stamp of the demand's admission ([NextStamp]),
	// mirrored from the caller at registration; 0 while the admission holds
	// no stamp (a single-limiter admission, or a joint one that has never
	// missed). Stamped cohabitants of the demand queue stand in stamp order;
	// unstamped ones keep arrival order. Guarded like w.
	stamp uint64

	// account homes the demand's reservation: its cover when placed, which
	// the claim consumes at the run boundary.
	// Owner-serialized like the demand itself; other goroutines reach it
	// only through the ledger mutex.
	account *Account

	// attendant is the demand's wake target — nil while the owner is running
	// (unattended-but-cycling: the owner's own re-presentations are the
	// attendance). Owner-written (SetAttendant, before the final pre-park
	// re-check) and cleared only by recycling (Reset); an armed attendant
	// is live for the demand's whole registration and answers each offer
	// honestly — landing or deaf. A stash surviving into a later
	// registration costs one generation-guarded spurious wake. Published
	// under the registering pool's mu by register; while unregistered only
	// the owner touches it.
	attendant Attendant

	// passedOver marks d as left for a walk's second pass (passOver). Set
	// and read under the pool's mu within one walk.
	passedOver bool

	// refused latches a resource-authored refusal (the stillness consult's
	// terminal verdict) for the owner to read: the pool-side retirement is
	// immediate at commit, and the owner observes it at its next wake or
	// re-presentation ([Demand.Refused]).
	refused errLatch

	// gen counts this demand's registrations; a completion wake minted for
	// one registration carries the generation it was minted at (per copy,
	// [Wake.gen]), so a wake forwarded after the demand retired and
	// re-registered is inert. Atomic for the cross-pool window: a late
	// forward locks the pool it loads from d.pool, which during a
	// re-registration elsewhere is not the pool whose mutex guards the
	// bump.
	gen atomic.Uint64

	// declinedAt records that the owner declined an offer — cover resting
	// in borrowable, made to a party past the front — by forwarding it
	// (docs/plan/capital-movement.md, the offer marker): 0 none, else the
	// pool's capacity epoch + 1 at the decline. While it matches the
	// current epoch the party is second tier, is not offered again, and is
	// not funded by another party's evaluation (its own re-presentation,
	// as self, still is). Without it the next evaluation would offer the
	// same party again and its owner would forward again: a wake and an
	// attempt per turn with no new information. New capacity at the pool
	// ends it: while registered, a value from an earlier epoch is ignored,
	// not cleared; registration and Reset clear it. Guarded by the pool's
	// mu while registered.
	declinedAt uint64

	// wakeOutstanding marks a landed completion wake the owner has not yet
	// settled — a conserved obligation: the wake reached a party that will
	// act without any further event, so an attempt is owed. It is the
	// demand's whole attendance record: a satisfied entry with a wake
	// outstanding is IN MOTION (its attempt is imminent, and the stillness
	// premise defers). Its cover still yields to the order: a claim that
	// finds it moved to a party ahead falls to the contended tier. A fresh
	// registration is born with no wake owed; a deaf or missed placement
	// sets nothing. The
	// owner settles by outcome: the claim retires the demand (the wake is
	// consumed), or the holder of the wake forwards it
	// ([rdvq.Notification.Forward], the attempt ran and could not convert)
	// and the same mutex section's tail resumes the evaluation. Guarded by
	// the pool's mu while registered; only the owner touches it otherwise.
	wakeOutstanding bool

	// drawn is a registering demand's partial pot draw, from its
	// preparation until registerLocked adds it to borrowable. Owner-written
	// before the registration; read by the section that links it.
	drawn uint64

	// Link links the demand on its pool's pending list while its
	// registration waits for the mutex (registerDeferred).
	sll.Link[*Demand]

	// offered is the hint of an offer's wake: the ledger woke this demand
	// for cover resting in borrowable, so its gate re-check
	// ([Demand.Claimable]) may count borrowable. It is a hint and is never
	// swept: whether the cover is still this demand's is decided at its
	// claim, under the pool's mu, by its standing at or before the
	// ledger's boundary. Set under mu before the wake it describes; reset
	// when the demand registers, is placed, or claims, and when its owner
	// forwards the offer's wake, having declined the offer or found it
	// rescinded ([Wake.Forward]); read lock-free by the owner.
	offered atomic.Bool
}

// demandPool recycles standalone Demands.
var demandPool = omnipool.For[Demand]()

// NewDemand returns a pooled Demand. Return it with [Demand.Free] once
// departed (or let Free depart it).
func NewDemand() *Demand {
	return demandPool.Get()
}

// Reset implements [omnipool.Resetter]: recycling withdraws the identity —
// a still-registered demand departs, and the refusal latch clears.
func (d *Demand) Reset() {
	if p := d.pool.Load(); p != nil {
		p.depart(d, nil)
	}
	d.account = nil
	d.stamp = 0
	d.drawn = 0
	d.attendant = nil
	d.wakeOutstanding = false
	d.declinedAt = 0
	d.offered.Store(false)
	// gen persists across recycling: a wake minted for a past registration
	// may still be held, and its forward must read a generation that no
	// longer matches.
	d.refused.clear()
}

// Wake is the wake value every rendezvous in this domain carries — the
// concrete type behind [rdvq.Notification] here. A completion wake names
// the demand it completed and the registration generation it was minted at
// (per copy, so a wake forwarded after the demand retired and re-registered
// is inert); a claimant wake names the ledger, whose forward is a stillness
// re-proof. The zero value is the valueless wake.
type Wake struct {
	d   *Demand
	l   *ledger
	gen uint64

	// offer marks a wake that offers the demand cover resting in
	// borrowable, where a completion wake reports a whole reservation.
	// Nothing was granted, so it records no outstanding wake; its forward
	// declines the offer.
	offer bool
}

// Conserved reports whether the wake is a value somebody owes a settle.
func (n Wake) Conserved() bool {
	return n.d != nil || n.l != nil
}

// GateReady settles a wake whose holder's attempt converted at the gate
// while its claim is still to come. A completion wake is forwarded: the
// outstanding mark it recorded must not assert a holder through the driving
// window. An offer recorded nothing and its holder is using the cover, so
// there is nothing to settle; forwarding it would decline the party.
func (n Wake) GateReady() {
	if n.offer {
		return
	}
	n.Forward()
}

// Forward implements [rdvq.Notification]: the holder could not use the
// wake, so the obligation it recorded clears and the pool re-evaluates.
// Runs with no lock held; inert for a stale or valueless wake.
//
//nolint:contextcheck // background context used only for tracing
func (n Wake) Forward() {
	if n.d == nil {
		if n.l != nil {
			n.l.ForwardWake()
		}
		return
	}
	d := n.d
	p := d.pool.Load()
	if p == nil {
		return
	}
	// Discoverer-evaluates: the settle is a premises-true transition — it
	// ends motion a deferring evaluation just counted — so it runs as a
	// mutex section with the standard stillness tail.
	p.lock()
	if n.offer {
		// The owner looked and could not use the cover. Either the offer
		// stands and the owner cannot use it now (a joint admission whose
		// other rank is short): the party declines, its need leaves the
		// walk's running total and the cover goes to the next party. Or
		// the offer was rescinded, the cover lost to a lock-free draw: the
		// owner found it gone. Either way the hint goes with the wake. A
		// hint that outlived its rescinded offer would count as an offer of
		// the next cover that reaches the party, and the walk would wake
		// nobody: a party that stood behind the boundary and comes back in
		// front of it (its owner, known absent, is present again) would
		// hold that cover, and nobody would tell its owner (PN 2026-12-20).
		offered := d.gen.Load() == n.gen && d.offered.Load()
		if offered && p.within(nil, d) {
			p.retreat(d)
			// The offer is spent: the party is not offered again, nor
			// funded by another's evaluation, until this pool gets new
			// capacity (docs/plan/capital-movement.md, the offer marker).
			d.decline(&p.ledger)
			p.declining.Store(true)
			p.refreshAnchor() // the party left the present tier: the front may change
		}
		if offered {
			d.offered.Store(false)
		}
		s, ok := p.stillness(nil)
		p.unlock()
		p.consult(s, ok)
		return
	}
	if d.gen.Load() != n.gen || !d.wakeOutstanding {
		p.unlock()
		return
	}
	d.wakeOutstanding = false
	s, ok := p.stillness(nil)
	p.unlock()
	p.consult(s, ok)
}

// Free returns a pooled Demand for reuse.
func (d *Demand) Free() {
	demandPool.Release(d)
}

// SetAttendant records the demand's wake target for completion delivery.
// The owner calls it before the final re-check that precedes parking (the
// standard race-closing order): a delivery landing between the failed check
// and this write is caught by that re-check, and one landing after it fires
// the attendant. Valid on an unregistered demand too — a registration
// created by a subsequent re-check carries the standing attendant with it.
//
// On a registered demand the arm also evaluates the pool, because arming
// is the owner becoming attentive and that is a premises-true transition: a
// placement that reached this demand while it had no attendant did not land,
// so only a fresh evaluation can serve it, and this is the first moment one
// can land. That evaluation knows this
// demand as its own: a completion it produces here is observed by the
// re-check that follows, so it counts landed without firing the attendant
// just installed (firing it would at best waste a wake and at worst report
// the owner deaf — a relay whose only driver is this goroutine).
//
//nolint:contextcheck // background context used only for tracing
func (d *Demand) SetAttendant(a Attendant) { d.setAttendant(a, false) }

// Ask is [Demand.SetAttendant] for the rank the owner's attempt stopped at:
// every rank before it is covered, and this is the one it waits for. It ends
// a decline made here earlier, when another rank was short: the owner can
// use this pool's units now, and with nothing in use no new capacity may
// come to end the decline (PN 2026-12-08). An owner that arms a rank it is
// not waiting for uses SetAttendant, which leaves a decline standing.
//
//nolint:contextcheck // background context used only for tracing
func (d *Demand) Ask(a Attendant) { d.setAttendant(a, true) }

func (d *Demand) setAttendant(a Attendant, asks bool) {
	p := d.pool.Load()
	if p == nil {
		// Unregistered: unreachable by deliverers (not in any queue), owner-serialized.
		d.attendant = a
		return
	}
	p.lock()
	d.attendant = a
	if asks {
		d.declinedAt = 0
	}
	s, ok := p.stillness(d)
	p.unlock()
	p.consult(s, ok)
}

// Registered reports whether d currently stands in a pool's demand queue —
// from its registration until its claim retires it or [Pool.Depart]
// withdraws it.
func (d *Demand) Registered() bool {
	return d.pool.Load() != nil
}

// Satisfied reports whether the demand's reservation is whole — the gate's
// completion check. Meaningful only while registered; placements move the
// balance under the pool mutex, and the completion wake is the signal this
// re-check answers.
func (d *Demand) Satisfied() bool {
	a := d.account
	return a != nil && a.shortfall(d.w) == 0
}

// Claimable is the gate's completion check: it reports whether the
// demand's claim can convert now — the reservation is whole, or the ledger
// has offered this demand cover that still rests in borrowable
// (docs/plan/borrowable-capital.md, prefix offers). It
// only looks: the claim's own section draws the capital, and a claim that
// finds its cover gone waits in the claimant tier. Lock-free. Meaningful only while registered.
func (d *Demand) Claimable() bool {
	a := d.account
	if a == nil {
		return false
	}
	short := a.shortfall(d.w)
	if short == 0 {
		return true
	}
	p := d.pool.Load()
	return p != nil && d.offered.Load() &&
		p.borrowable.Load() >= int64(short) //nolint:gosec // G115: a registered weight
}

// Refused returns the resource-authored refusal latched on this demand, or
// nil. Terminal for the admission: the pool already settled the reservation
// home and retired the registration; the owner fails the unit with the
// resource's own reason.
func (d *Demand) Refused() error {
	return d.refused.get()
}

// errLatch is a store-once error published across goroutines: refusal commits
// write it under the pool mutex, and owners read it lock-free on their next
// wake or re-presentation.
type errLatch struct {
	p atomic.Pointer[error]
}

func (e *errLatch) latch(err error) {
	e.p.Store(&err)
}

func (e *errLatch) get() error {
	if p := e.p.Load(); p != nil {
		return *p
	}
	return nil
}

func (e *errLatch) clear() {
	e.p.Store(nil)
}

// absent reports whether d's owner is known absent, read
// lazily from its attendant; a cycling owner (no attendant) is present.
func (d *Demand) absent() bool {
	return d.attendant != nil && d.attendant.Absent()
}

// declined reports whether d's owner declined an offer at l, d's own
// pool's ledger, since l last got new capacity.
func (d *Demand) declined(l *ledger) bool {
	return d.declinedAt == l.epoch.Load()+1
}

// decline records that d's owner declined an offer at l, d's own pool's
// ledger; it stands until l gets new capacity.
func (d *Demand) decline(l *ledger) {
	d.declinedAt = l.epoch.Load() + 1
}

// ResponsivenessChanged runs the pool's evaluation: the responsiveness of
// an owner with a demand here changed, which is new information for the
// capital it holds or needs here.
func (p *Pool) ResponsivenessChanged() {
	p.lock()
	p.refreshAnchor() // a party may have changed tier: the front may change
	s, ok := p.stillness(nil)
	p.unlock()
	p.consult(s, ok)
}

// secondTier reports whether d is fed only when no present party is short:
// its owner declined an offer at l, d's own pool's ledger, or is known absent.
func (d *Demand) secondTier(l *ledger) bool { return d.declined(l) || d.absent() }

// passOver decides d's tier for a walk in two passes: true leaves d for the
// second pass, which reads passedOver. The tier is read once because it can
// change during the walk (an owner's presence, and the epoch that ends a
// decline, change without mu): a demand read as second-tier in the first
// pass and as first-tier in the second would be missed by both. mu must be
// held.
func (d *Demand) passOver(l *ledger) bool {
	d.passedOver = d.secondTier(l)
	return d.passedOver
}

// AttendantVisitor is shown the attendants of a pool's registered demands
// ([Pool.VisitAttendants]).
type AttendantVisitor interface {
	// VisitAttendant runs under the pool's mutex: it must be short, run no
	// user code, and not re-enter the pool.
	VisitAttendant(a Attendant)
}

// VisitAttendants shows v the attendant of every registered demand that has
// one, under the pool's mutex. While v runs, no demand of the pool can
// depart, so an attendant v sees stays armed at its demand until the
// mutex is released.
func (p *Pool) VisitAttendants(v AttendantVisitor) {
	p.lock()
	defer p.unlock()
	for d := p.demands.Front(); d != nil; d = p.demands.Next(d) {
		if a := d.attendant; a != nil {
			v.VisitAttendant(a)
		}
	}
}
