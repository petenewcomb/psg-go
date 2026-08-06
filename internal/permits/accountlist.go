// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import "sync/atomic"

// AccountList is an admission's anchor in the permit forests: the accounts
// opened for one body, at most one per pool, reached through the body's meta.
// The zero value is ready — no structural need has arisen. Within an
// incarnation the head moves one way: nil, through prepend-only installs, to
// the closed sentinel at the body's exit. Readers reach the anchor only
// through the lifetime-ref-pinned meta chain, and each entry is pinned by the
// armed ref the anchor custodies for the meta, so plain entry pointers are
// safe (docs/plan/forest-severability.md §The account word).
type AccountList struct {
	head atomic.Pointer[Account]

	// settled holds the chain Close took, refs intact, until the enclosing
	// meta recycles: a reader that loaded the head just before the swap may
	// still be walking the entries, and every such reader holds the meta
	// chain pinned, so the meta's lifetime bounds theirs
	// (docs/plan/forest-severability.md §Memory and refs).
	settled *Account
}

// closedList is the terminal head value: installed by Close, compared by
// address, never dereferenced.
var closedList Account

// Find returns the account anchored here for pool — open or closed, the
// caller classifies — or nil. closed reports the anchor's own terminal
// state: the body exited, so no account can ever be anchored here again.
func (al *AccountList) Find(pool *Pool) (a *Account, closed bool) {
	h := al.head.Load()
	if h == &closedList {
		return nil, true
	}
	for e := h; e != nil; e = e.ownerNext {
		if e.pool == pool {
			return e, false
		}
	}
	return nil, false
}

// Install opens an account for pool on this anchor, its parent edge and
// idle-accounts stamp set before publication. parent is nil for a root and
// must otherwise be pinned by the caller — reaching it through the meta
// chain suffices. ia is the home-wave idle-accounts node the account will
// carry, resolved by the caller while it holds the wave pinned; nil when
// there is none to carry. The returned account is whichever one represents
// pool here: the fresh install, or an existing entry adopted because
// another opener won the race (an adopted entry can itself be closed — the
// admission is then settled for pool and can never anchor it again).
// closed reports that the anchor closed first: the body exited, nothing was
// installed.
func (al *AccountList) Install(pool *Pool, parent *Account, ia *IdleAccounts) (a *Account, closed bool) {
	if pool == nil {
		panic("permits: account install without a pool")
	}
	acct := accountPool.Get()
	acct.pool = pool
	acct.idleAccounts = ia
	acct.parent.Store(parent)
	if parent != nil {
		parent.AddRef()
	}
	for {
		h := al.head.Load()
		if h == &closedList {
			acct.discard()
			return nil, true
		}
		for e := h; e != nil; e = e.ownerNext {
			if e.pool == pool {
				acct.discard()
				return e, false
			}
		}
		acct.ownerNext = h
		if al.head.CompareAndSwap(h, acct) {
			return acct, false
		}
	}
}

// Close seals the anchor at the body's exit — the design's whole hot-path
// cost, this one unconditional swap — and returns the chain it took, nil in
// the happy never-opened case. Every entry is the exiting owner's to settle,
// including installs it never saw: descendants made them on its behalf
// (docs/plan/forest-severability.md §The account word). The chain stays
// stashed here, refs intact, until the meta recycles.
func (al *AccountList) Close() *Account {
	h := al.head.Swap(&closedList)
	if h == &closedList {
		panic("permits: account list closed twice")
	}
	al.settled = h
	return h
}

// Reset restores the zero value for the enclosing meta's recycle, dropping
// the stashed chain's armed refs — the meta's lifetime is what pinned every
// reader, so none can remain. Each entry must already be settled; a head
// still holding a live list means an admission recycled without its exit's
// Close.
func (al *AccountList) Reset() {
	if h := al.head.Load(); h != nil && h != &closedList {
		panic("permits: account list recycled while open")
	}
	al.head.Store(nil)
	for a := al.settled; a != nil; {
		next := a.ownerNext
		a.ownerNext = nil
		releaseAccount(a)
		a = next
	}
	al.settled = nil
}
