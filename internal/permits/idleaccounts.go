// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"github.com/petenewcomb/streampool/internal/dll"
	"github.com/petenewcomb/streampool/internal/omnipool"
)

// IdleAccounts is a wave's per-pool listing of idle accounts: the standing
// holdings of parties stalled on this wave — its parked pumpers and its
// postponed admissions — discoverable by exactly the work that can unstall
// it (the wave's nested subtree). It is pure discovery: no accounting lives
// here (bodies hold permits, never waves), and every read or edit of the
// entries runs under the owning pool's ledger mutex, preserving the
// single-mutex walk discipline. The node itself lives on the wave's
// [IdleAccountsList] anchor, created lazily at the first account install or
// listing for its (wave, pool); empty by settlement before the wave can
// reach Done (WORKING_NOTES teardown settlement, item 6).
type IdleAccounts struct {
	// pool keys this node within its wave's anchor ([IdleAccountsList]);
	// set before publication, constant until recycle.
	pool *Pool

	// waveNext links the nodes anchored on one wave. Set before
	// publication, constant until recycle; the prepend-only install
	// discipline is what makes a loaded chain a frozen snapshot.
	waveNext *IdleAccounts

	// entries are the listed idle accounts, in listing order. A parked
	// account's entry dies with its park; a postponed account's dies
	// atomically with its demand's retirement or departure.
	entries dll.List[*IdleAccount]
}

// idleAccountsPool recycles the per-pool nodes across wave cycles. (Its
// name and idleAccountPool's differ only by number, exactly as the types
// do.)
var idleAccountsPool = omnipool.For[IdleAccounts]()

// Reset implements [omnipool.Resetter]: a node must recycle empty —
// settlement delists every entry before the wave can reach Done, so
// anything still listed at recycle is a departure bug caught at the exact
// seam.
func (ia *IdleAccounts) Reset() {
	if !ia.Empty() {
		panic("permits: idle accounts recycled while listed")
	}
	ia.pool = nil
	ia.waveNext = nil
}

// Empty reports whether nothing is listed — the wave-teardown assert:
// settlement empties the listings before Done can fire, so a non-empty
// node at teardown is a departure bug. The owning pool's mutex must be
// held, except at the Done sweep, where wave quiescence orders every add
// and remove before the read.
func (ia *IdleAccounts) Empty() bool {
	return ia.entries.Front() == nil
}

// IdleAccount is one listing: an idle account and the waiting state that
// backs it. A parked account (demand nil) belongs to a body parked pumping
// the wave, its entry closed by the park frame at unwind; a postponed
// account (demand set) belongs to a registered admission of the wave, its
// entry removed atomically with the demand's retirement or departure.
// Loans drawn from a listed account outlive the listing on the account
// itself.
type IdleAccount struct {
	dll.Links[*IdleAccount]

	// account is the standing reservation this entry exposes at the node's
	// pool: the parked body's own, the postponed demand's own for its
	// registered pool, or the admission's below-prefix account for a
	// cross-pool arm.
	account *Account

	// demand keys a postponed entry's lifecycle; nil for a parked entry,
	// whose park frame owns the removal.
	demand *Demand
}

// idleAccountPool recycles the entries.
var idleAccountPool = omnipool.For[IdleAccount]()

// Reset implements [omnipool.Resetter].
func (e *IdleAccount) Reset() {
	e.account = nil
	e.demand = nil
}

// addParkedAccount lists a parked body's account — the park's standing lend
// offer on the wave it pumps. mu must be held; the returned entry belongs
// to the park frame and must be removed at unwind.
func (l *ledger) addParkedAccount(ia *IdleAccounts, account *Account) *IdleAccount {
	e := idleAccountPool.Get()
	e.account = account
	ia.entries.PushBack(e)
	return e
}

// addPostponedAccount lists a postponed admission's standing holdings at
// this node's pool — account is what the entry exposes here (the demand's
// own for its registered pool, the admission's below-prefix account for a
// cross-pool arm). mu must be held; the entry dies with the registration
// via removeIdleAccount.
func (l *ledger) addPostponedAccount(ia *IdleAccounts, account *Account, d *Demand) *IdleAccount {
	if d == nil {
		panic("permits: postponed listing without its demand")
	}
	e := idleAccountPool.Get()
	e.account = account
	e.demand = d
	ia.entries.PushBack(e)
	return e
}

// removeIdleAccount delists an entry — for a postponed account, in the same
// mutex section as the demand's retirement or departure, so no transiently
// discoverable departed lender exists. Loans the listing brokered stay on
// the account for the returning holder's claim to settle. mu must be held.
func (l *ledger) removeIdleAccount(ia *IdleAccounts, e *IdleAccount) {
	ia.entries.Remove(e)
	idleAccountPool.Release(e)
}
