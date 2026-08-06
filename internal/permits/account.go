// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/rdvq"
)

// Account is a party's per-pool ledger object in the permit forest: the home
// of its reservation, the record of its receivables, and a link in its
// descendants' credit-discovery chains. An account exists exactly while its
// party's state must be discoverable by others — as a lender, a standing
// registrant, or a link in someone else's chain
// (docs/plan/forest-severability.md, "The lazy forest"); a happy admission's
// reservation stays handle-local and never touches the forest.
//
// An account is open until settlement closes it — a terminal transition made
// only under the pool mutex, so a mutex holder never sees an account close
// mid-walk. A closed account's ledger is zero, terminally; that is the whole
// reason money never routes through closed territory. A nil parent means
// nothing live above: a root while open, ancestry-closed once closed.
type Account struct {
	// WeakRefCounter owns the account's memory. Two ref kinds exist: the
	// owner's lifetime ref (armed by the pool's Get, custodied by the
	// admission's AccountList, dropped when the enclosing meta recycles —
	// docs/plan/forest-severability.md §Memory and refs) and child
	// parent-edge refs (install takes one pre-publication; splice and sever
	// move and drop them under the pool mutex).
	omnipool.WeakRefCounter

	// pool is the account's forest; set at creation, constant thereafter.
	pool *Pool

	// parent is the account's edge toward the forest root. Writers: the
	// creator (pre-publication) and pool-mutex holders (splice, sever).
	// Readers outside the mutex, which the atomic keeps coherent against a
	// concurrent sever: the happy-claim check's one load of its own edge
	// (single-writer under claim serialization), and the release cascade at
	// recycle. A claim that finds its parent closed splices past it under
	// the mutex — once per closure per child
	// (docs/plan/forest-severability.md §Synchronization).
	parent atomic.Pointer[Account]

	// ownerNext links the accounts anchored on one admission — the
	// [AccountList] entries, at most one per pool. Set before publication,
	// constant until the anchor recycles; the prepend-only install
	// discipline is what makes a loaded chain a frozen snapshot
	// (docs/plan/forest-severability.md §The account word).
	ownerNext *Account

	// idleAccounts is the home-wave idle-accounts node for this account's
	// pool — the walk's per-hop door to the parked and postponed accounts
	// of parties stalled on that wave. Set before publication, constant
	// until Reset; nil when the home wave was waveless or already dead at
	// install (a dead wave's listings are definitionally empty).
	// Dereference only under the pool mutex after observing this account
	// open in the same section: an open account's body cannot finish
	// exiting past this pool's settlement, which orders before its wave
	// reference drops, so the wave — and this node — outlive the mutex
	// section.
	idleAccounts *IdleAccounts

	// reserved is the account's reservation balance: units set aside for its
	// party, not lent, not in use. The claim gate consumes it by gated CAS —
	// the one lock-free word of the money model; every other movement runs
	// under the pool mutex (docs/plan/directed-delivery.md §Vocabulary,
	// reservation-mechanics item 2).
	reserved atomic.Uint64

	// lent is the account's receivable: units currently backing borrowers'
	// reservations elsewhere. Written only under the pool mutex. A receivable
	// ends by repayment (delivery tier 2) or by departure abandonment —
	// never by recall from the borrower's side.
	lent uint64

	// standing is the account's service-queue membership at its pool — the
	// drain discipline's class line, and the ownership ladder made explicit
	// (running = tenure, parked = lendable, claiming = earmarked). The
	// borrow walk drains an unqueued source directly with a receivable
	// recorded; a queued source is the queue sweeps' to serve, in queue
	// order and with no receivable, because delivery order makes a queue
	// member whole. A claiming account is additionally never a
	// normalization target. Written at registration, the claim gate, and
	// settlement; guarded by the pool mutex.
	standing queueStanding

	// marked is the borrow walk's reach scratch: set during discovery so
	// the queue sweeps recognize in-reach entries, cleared before the walk
	// returns. Guarded by the pool mutex.
	marked bool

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
	if a.reserved.Load() != 0 || a.lent != 0 {
		panic("permits: account recycled with nonzero ledger")
	}
	if a.standing != standingNone {
		panic("permits: account recycled while queued")
	}
	if a.marked {
		panic("permits: account recycled while marked")
	}
	a.pool = nil
	a.parent.Store(nil)
	a.ownerNext = nil
	a.idleAccounts = nil
	a.closed.Store(false)
}

// discard disposes of an account that never published: it closes out of band
// — safe under single-party custody, no walker can have seen it — so Reset's
// settled-state asserts hold, and the release cascade returns its
// parent-edge ref. An unpublished account must be pristine; anything else
// means money or queue state reached an account nobody could see.
func (a *Account) discard() {
	if a.reserved.Load() != 0 || a.lent != 0 || a.standing != standingNone || a.marked {
		panic("permits: discard of a non-pristine account")
	}
	a.closed.Store(true)
	releaseAccount(a)
}

// releaseAccount drops one reference on a and, when the drop recycles it,
// drops the recycled account's ref on its own parent — iteratively, so a
// cascade of last references never recurses through Reset (the meta chain's
// unrefMeta shape, one level down). An edge ref that turns out to be last
// implies the parent's own meta already exited and settled it, so Reset's
// asserts hold up the whole cascade.
func releaseAccount(a *Account) {
	for a != nil {
		parent := a.parent.Load()
		if !accountPool.Release(a) {
			return
		}
		a = parent
	}
}

// Closed reports whether settlement has closed the account. Closing is
// terminal, so a true result is final. This acquire load and [Account.Parent]
// are the lock-free structural reads of the happy-claim parent check
// (docs/plan/forest-severability.md §Synchronization).
func (a *Account) Closed() bool { return a.closed.Load() }

// Parent returns the account's edge toward the forest root, nil for a root.
// Constant from publication until the first splice or sever, which run only
// under the pool mutex.
func (a *Account) Parent() *Account { return a.parent.Load() }

// shortfall is the gap between a reservation's balance and its holder's
// weight (docs/plan/directed-delivery.md §Vocabulary).
func (a *Account) shortfall(weight uint64) uint64 {
	r := a.reserved.Load()
	if r >= weight {
		return 0
	}
	return weight - r
}

// claimant is a party blocked at the claim gate — the reserved → in-use
// transition immediately before its body runs: a registered admission whose
// units were drained before it could claim, or a returning parked body whose
// units were lent and not yet repaid. Claimants queue FIFO at the pool;
// deliveries serve them before any demand, because a claim settles only when
// its units come home and a release intercepted by a demand would park the
// claimant behind fresh arrivals forever (docs/plan/directed-delivery.md
// §The delivery order).
type claimant struct {
	// Links is the claimant's membership in the pool's claimant queue.
	// Linked ⇔ blocked at the gate. Guarded by the pool mutex.
	dll.Links[*claimant]

	// account homes the claimant's reservation. A claimant arrives carrying
	// whatever its reservation still holds after loans (its unlent residue),
	// so the claimant queue is never front-loaded at rest and junior
	// claimants hold real units.
	account *Account

	// weight is the whole amount the pending claim needs; the reservation's
	// shortfall against it is what deliveries fill.
	weight uint64

	// waiter is the claimant's direct park point. Its wake is a completion
	// signal — it fires only when the reservation is whole, so the woken
	// retry cannot miss on the reserve side unless a drain intervened
	// (docs/plan/directed-delivery.md §Spill and the anchor).
	waiter rdvq.Waiter
}

// claimantPool recycles claimant frames across gate blocks.
var claimantPool = omnipool.For[claimant]()

// Init implements [omnipool.Initer]: the embedded waiter allocates its wake
// channel once per physical frame.
func (c *claimant) Init() {
	c.waiter.Init()
}

// Reset implements [omnipool.Resetter]: the frame unlinks before release and
// the waiter keeps its channel and generation (see rdvq.Waiter.Reset).
func (c *claimant) Reset() {
	c.account = nil
	c.weight = 0
	c.waiter.Reset()
}
