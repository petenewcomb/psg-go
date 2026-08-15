// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
)

// HoldableResource is the pluggable accounting object permits are drawn from —
// the extension point for resources whose units can be held idle and returned
// (semaphore, memory, weighted). Holdability is what admits a resource to the
// full reservation model: queues, reservations, deliveries, and claims all
// move units that Release will eventually bring home
// (docs/plan/directed-delivery.md §Resource taxonomy).
//
// TryAcquireUpTo checks out min(free, n) units and returns the amount drawn
// (0 when nothing is free). A partial draw is not a failure: the caller keeps
// what was drawn as the starting balance of its reservation and registers for
// the shortfall. Implementations should commit the draw as a single atomic
// min(free, n) step — one observed free state then yields at most one partial
// grant, concurrent claimants resolve without double-counting, and the window
// between draw and registration is closed by the registration's pool-mutex
// sweep with the drain discipline as backstop.
type HoldableResource interface {
	TryAcquireUpTo(n int) int
	Release(n int)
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
	p.mu.Lock()
	p.sweepPot()
	p.recallToFront()
	p.refreshAnchor()
	s, ok := p.stillness()
	p.mu.Unlock()
	p.consult(s, ok)
}

// TryReserve attempts an arrival's happy-path reservation: draw up to w from
// the pot in one atomic step, returning the amount drawn. w means the
// reservation is whole and stays private to the caller's handle (no account,
// no queue, no mutex); anything less is the caller's cue to register,
// carrying the partial draw as its reservation's starting balance.
func (p *Pool) TryReserve(w int) int {
	//nolint:gosec // G115: w is a validated positive weight; the draw is 0..w
	return int(p.tryReserve(uint64(w)))
}

// Register turns a short arrival into a registered demand standing at the
// queue's tail: a takes the partial draw as the reservation's starting
// balance and d links until its claim retires it. Registration is an idling
// transition, so the carried balance distributes to the queue's standing
// shortfalls first (docs/plan/pot-at-park.md §Postpone). A converted joint
// below-prefix draw registers the same way with drawn == w: the satisfied
// entry never arms the anchor, so the pool's happy path stays open.
func (p *Pool) Register(d *Demand, a *Account, w, drawn int) {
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
	p.register(d, a, uint64(w), uint64(drawn))
}

// ClaimPrivate converts a whole private reservation to in-use at the run
// boundary: pure accounting, atomics only — the units were drawn from the pot
// at reserve time and no other party can see them.
func (p *Pool) ClaimPrivate(w int) {
	//nolint:gosec // G115: w is a validated positive weight
	p.claimPrivate(uint64(w))
}

// ClaimRegistered runs a registered admission's claim at the run boundary:
// success retires the demand and returns nil; a miss (a drain emptied the
// reservation before the claim) retires it and returns the claimant frame to
// block on with [Pool.AwaitClaim].
func (p *Pool) ClaimRegistered(d *Demand) *Claimant {
	return p.claimRegistered(d)
}

// Privatize takes a registered admission's whole reservation into its
// holder's attempt-scoped custody: the balance stays put, the entry keeps
// its queue position reading as a satisfied-prefix member, and drains
// cannot reach it for the duration (docs/plan/pot-at-park.md §Postpone).
// false means the reservation is short or the registration was retired —
// the owner distinguishes by [Demand.Refused].
func (p *Pool) Privatize(d *Demand) bool {
	return p.privatize(d)
}

// ClaimPrivatized runs a privatized entry's run-boundary claim: the
// balance is already in holder custody, so the claim cannot miss —
// reserved converts to in-use and the registration retires in one
// section. false means the registration was already retired; the owner
// distinguishes by [Demand.Refused].
func (p *Pool) ClaimPrivatized(d *Demand) bool {
	return p.claimPrivatized(d)
}

// ReturnPrivatized ends a postponed attempt's custody of a standing
// entry: the balance re-enters the delivery order from the entry's own
// queue position — claimants and senior shortfalls served, the front's
// share staying home in place — and the entry stands on as an ordinary
// reservation.
func (p *Pool) ReturnPrivatized(d *Demand) {
	p.returnPrivatized(d)
}

// ReturnReserved ends a postponed attempt's custody of a pot-drawn
// private reservation: with an anchor standing the work registers with
// the draw as its whole starting balance — units and membership enter
// the queue together, and registration's idling distribution serves the
// standing shortfalls; with no anchor the units go home to the pot and
// nothing enqueues. account resolves lazily — only the enqueue arm
// consults it. Reports whether the work now stands registered.
func (p *Pool) ReturnReserved(d *Demand, account func() *Account, w int) bool {
	//nolint:gosec // G115: w is a validated positive weight
	return p.returnReserved(d, account, uint64(w))
}

// SweepOverage moves a postponing attempt's overage — a satisfied
// standing balance at a rank above the attempt's miss — to the pool's
// other standing shortfalls, self-excluded, keeping what nobody else
// wants. The eager sweep bounds an out-of-order fill's dwell to one
// wake-cycle; the drain discipline remains the backstop.
func (p *Pool) SweepOverage(d *Demand) {
	p.sweepOverage(d)
}

// ClaimParked runs a returning parked body's claim: drawn is whatever the
// pot's fast path yielded short of w (the caller's [Pool.TryReserve]); the
// party joins the claimant queue at the tail — behind every queued claimant,
// ahead of every demand — to wait for the rest to come home. The whole-draw
// fast path belongs to the caller ([Pool.TryReserve] == w, then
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
// same admission. Its reserved units flow home by the delivery order and its
// account closes.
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

// Attendant is a registered demand's wake target: a [rdvq.Waiter] when the
// demand's owner parks (a blocking submit), or the [rdvq.Listener] of the queue
// holding the demand's postponed work (a listen-capable postpone). A delivery
// that completes the demand's reservation fires exactly its attendant — the
// party's one completion signal (docs/plan/directed-delivery.md).
type Attendant interface{ Notify() }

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

	// account homes the demand's standing reservation: deliveries fill it in
	// service order, and the claim consumes it at the run boundary.
	// Owner-serialized like the demand itself; other goroutines reach it
	// only through the ledger mutex.
	account *Account

	// attendant is the demand's wake target — nil while the owner is running
	// (unattended-but-cycling: the owner's own re-presentations are the
	// attendance). Written by the owner before its final pre-park re-check,
	// cleared by delivery on fire; a stale stash costs one generation-guarded
	// spurious wake. Published under the registering pool's mu by register;
	// while unregistered only the owner touches it.
	attendant Attendant

	// refused latches a resource-authored refusal (the stillness consult's
	// terminal verdict) for the owner to read: the pool-side retirement is
	// immediate at commit, and the owner observes it at its next wake or
	// re-presentation ([Demand.Refused]).
	refused errLatch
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
	d.attendant = nil
	d.refused.clear()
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
func (d *Demand) SetAttendant(a Attendant) {
	if p := d.pool.Load(); p != nil {
		p.mu.Lock()
		d.attendant = a
		p.mu.Unlock()
		return
	}
	// Unregistered: unreachable by deliverers (not in any queue), owner-serialized.
	d.attendant = a
}

// Registered reports whether d currently stands in a pool's demand queue —
// from its registration until its claim retires it or [Pool.Depart]
// withdraws it.
func (d *Demand) Registered() bool {
	return d.pool.Load() != nil
}

// Satisfied reports whether the demand's reservation is whole — the gate's
// completion check. Meaningful only while registered; deliveries move the
// balance under the pool mutex, and the completion wake is the signal this
// re-check answers.
func (d *Demand) Satisfied() bool {
	a := d.account
	return a != nil && a.shortfall(d.w) == 0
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
