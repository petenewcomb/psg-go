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

	// reserved is the account's reservation: zero, or its party's whole
	// weight — the cover placed for it, out of a returning parked body's
	// reach (docs/plan/order-entitlement.md). A returning parked body's own
	// pot draw rests here while its claim draws the rest. Moved under the
	// pool mutex.
	reserved atomic.Uint64

	// standing is the account's service-queue membership at its pool.
	// Written at registration, the claim gate, and settlement; guarded by
	// the pool mutex.
	standing queueStanding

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
	if a.reserved.Load() != 0 || a.standing != standingNone {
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
// cover was not there when it claimed, or a returning parked body
// reclaiming its weight. Claimants queue FIFO at the pool, ahead of every
// demand in service order, because a claim settles only when its units come
// home and a release intercepted by a demand would park the claimant behind
// fresh arrivals forever (docs/plan/directed-delivery.md §The delivery
// order). Opaque to callers: obtained from the claim gate's miss arm and
// spent by [Pool.AwaitClaim] or [Pool.Depart].
type Claimant struct {
	// offered is the hint of the walk's wake: this claimant was woken for
	// cover resting in borrowable. The walk wakes it again only when it
	// stands past the ledger's boundary, its cover lost and regained, or
	// after the claimant's own look found the offered cover gone and
	// cleared it (awaitClaim). Written under the pool mutex; atomic so
	// the claimant's look can read it.
	offered atomic.Bool

	// Links is the claimant's membership in the pool's claimant queue.
	// Linked ⇔ blocked at the gate. Guarded by the pool mutex.
	dll.Links[*Claimant]

	// account homes the claimant's reservation, empty when it arrives.
	account *Account

	// weight is the whole amount the pending claim needs.
	weight uint64

	// waiter is the claimant's direct park point. Its wake fires when its
	// cover is placed or offered, or on a refusal so the owner reads the
	// latched verdict.
	waiter rdvq.Waiter[Wake]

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
