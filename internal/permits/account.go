// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/rdvq"
)

// Account is a party's per-pool ledger object: the home of its reservation
// while it stands in the pool's queues. An account exists exactly while its
// party is a standing registrant or claimant at its pool; a happy
// admission's reservation stays handle-local and never touches an account
// (docs/plan/pot-at-park.md).
//
// An account is open until settlement closes it — a terminal transition made
// only under the pool mutex, so a mutex holder never sees an account close
// mid-walk. A closed account's ledger is zero, terminally.
type Account struct {
	// WeakRefCounter owns the account's memory: the owner's lifetime ref is
	// armed by the pool's Get, custodied by the admission's AccountList, and
	// dropped when the enclosing meta recycles.
	omnipool.WeakRefCounter

	// pool is the account's home; set at creation, constant thereafter.
	pool *Pool

	// ownerNext links the accounts anchored on one admission — the
	// [AccountList] entries, at most one per pool. Set before publication,
	// constant until the anchor recycles; the prepend-only install
	// discipline is what makes a loaded chain a frozen snapshot
	// (docs/plan/forest-severability.md §The account word).
	ownerNext *Account

	// reserved is the account's reservation balance: units set aside for its
	// party, not lent, not in use. The claim gate consumes it by gated CAS —
	// the one lock-free word of the money model; every other movement runs
	// under the pool mutex (docs/plan/directed-delivery.md §Vocabulary,
	// reservation-mechanics item 2).
	reserved atomic.Uint64

	// standing is the account's service-queue membership at its pool — the
	// drain discipline's class line. Drains move units between queued
	// parties as plain ledger transfers, and delivery order makes a drained
	// queue member whole. Written at registration, the claim gate, and
	// settlement; guarded by the pool mutex.
	standing queueStanding

	// privatized marks a reservation whose balance is in its holder's
	// attempt-scoped custody (docs/plan/pot-at-park.md §Postpone): the
	// balance stays in reserved, so the entry reads as a satisfied-prefix
	// member to every walk, and the one operation the bit prevents is
	// drain — the last-resort borrowing that would beggar a running
	// attempt's assembly. Set at the attempt's privatize, cleared at the
	// attempt boundary or by the claim that retires the entry; guarded by
	// the pool mutex.
	privatized bool

	// closed latches settlement, terminally. Stored only inside pool-mutex
	// sections (frozen liveness for walkers); read with an acquire load on
	// the lock-free happy-claim parent check.
	closed atomic.Bool
}

// queueStanding classifies an account's membership in its pool's service
// queues (see the standing field).
type queueStanding uint8

const (
	standingNone queueStanding = iota
	standingDemand
	standingClaimant
)

// accountPool recycles Accounts. Get arms refs=1 (the owner's lifetime ref);
// recycle at refs==0 is purely structural — settlement already routed every
// unit before closing.
var accountPool = omnipool.ForRefCounted[Account]()

// Reset implements [omnipool.Resetter]: a recycled account must already be
// settled — closing is the last act of settlement, and the closing store
// zeroes nothing because nothing may remain. Residue here is a departure or
// abandonment bug at the exact seam, so it panics
// (docs/plan/forest-severability.md §Verification obligations).
func (a *Account) Reset() {
	if !a.closed.Load() {
		panic("permits: account recycled while open")
	}
	if a.reserved.Load() != 0 {
		panic("permits: account recycled with nonzero ledger")
	}
	if a.standing != standingNone {
		panic("permits: account recycled while queued")
	}
	if a.privatized {
		panic("permits: account recycled while privatized")
	}
	a.pool = nil
	a.ownerNext = nil
	a.closed.Store(false)
}

// discard disposes of an account that never published: it closes out of band
// — safe under single-party custody, no walker can have seen it — so Reset's
// settled-state asserts hold. An unpublished account must be pristine;
// anything else means money or queue state reached an account nobody could
// see.
func (a *Account) discard() {
	if a.reserved.Load() != 0 || a.standing != standingNone || a.privatized {
		panic("permits: discard of a non-pristine account")
	}
	a.closed.Store(true)
	accountPool.Release(a)
}

// Closed reports whether settlement has closed the account. Closing is
// terminal, so a true result is final; the acquire load lets the anchor's
// find-or-install classify an entry without the pool mutex.
func (a *Account) Closed() bool { return a.closed.Load() }

// shortfall is the gap between a reservation's balance and its holder's
// weight (docs/plan/directed-delivery.md §Vocabulary).
func (a *Account) shortfall(weight uint64) uint64 {
	r := a.reserved.Load()
	if r >= weight {
		return 0
	}
	return weight - r
}

// Claimant is a party blocked at the claim gate — the reserved → in-use
// transition immediately before its body runs: a registered admission whose
// units were drained before it could claim, or a returning parked body
// reclaiming its weight. Claimants queue FIFO at the pool; deliveries serve
// them before any demand, because a claim settles only when its units come
// home and a release intercepted by a demand would park the claimant behind
// fresh arrivals forever (docs/plan/directed-delivery.md §The delivery
// order). Opaque to callers: obtained from the claim gate's miss arm and
// spent by [Pool.AwaitClaim] or [Pool.Depart].
type Claimant struct {
	// Links is the claimant's membership in the pool's claimant queue.
	// Linked ⇔ blocked at the gate. Guarded by the pool mutex.
	dll.Links[*Claimant]

	// account homes the claimant's reservation. A claimant arrives carrying
	// whatever its reservation still holds — a drained registrant's partial
	// balance, or nothing at all for a returning parked body — and
	// deliveries fill the front first.
	account *Account

	// weight is the whole amount the pending claim needs; the reservation's
	// shortfall against it is what deliveries fill.
	weight uint64

	// waiter is the claimant's direct park point. Its wake is a completion
	// signal — it fires when the reservation is whole, or once more on a
	// refusal so the owner reads the latched verdict
	// (docs/plan/directed-delivery.md §Spill and the anchor).
	waiter rdvq.Waiter

	// refused latches a resource-authored refusal (the stillness consult's
	// terminal verdict): the refusing commit retires the frame from the
	// queue and settles its balance, and the parked owner reads the verdict
	// through awaitClaim's refused arm.
	refused errLatch
}

// claimantPool recycles claimant frames across gate blocks.
var claimantPool = omnipool.For[Claimant]()

// Init implements [omnipool.Initer]: the embedded waiter allocates its wake
// channel once per physical frame.
func (c *Claimant) Init() {
	c.waiter.Init()
}

// Reset implements [omnipool.Resetter]: the frame unlinks before release and
// the waiter keeps its channel and generation (see rdvq.Waiter.Reset).
func (c *Claimant) Reset() {
	c.account = nil
	c.weight = 0
	c.waiter.Reset()
	c.refused.clear()
}
