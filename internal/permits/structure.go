// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

// This file is the forest's structural maintenance under the ledger mutex:
// splice and sever, the two writers of published parent edges
// (docs/plan/forest-severability.md §Synchronization, §Severing).
//
// A closed account's parent edge exists for exactly one purpose: it is a
// historical pointer, kept so that a walker entering the dead zone can keep
// going up to find what is above. Three mechanisms cooperate around that
// purpose, each proving only its own local condition:
//
//   - splice re-routes a claimant's OWN edge to its real attachment — the
//     first open ancestor, or nil when the walk proves everything above
//     closed. Once per closure per child, at the child's next claim.
//   - sever memoizes a PROVEN dead end into the run that yielded it. When a
//     walk reaches root through closed accounts, what it learned is
//     terminal — closing is terminal and nothing ever inserts above — so
//     each traversed edge is replaced with the answer it would yield: nil,
//     the ancestry-closed encoding. A straggler that enters the run later
//     stops at the memo in one hop instead of re-deriving it; that is the
//     dead half of the chain-boundedness bound (splice bounds the live
//     half). A run below a LIVE ancestor is never severed: its edges'
//     answer — "the live ancestor is above you" — is still true and still
//     needed by the stragglers that have not yet spliced past it.
//   - the release cascade (releaseAccount) frees whatever nothing points at
//     anymore, needing no proof because unreachability is the proof.

// splice re-points a's edge to its real attachment — the first open ancestor,
// or nil when the walk proves everything above closed — dropping a's ref on
// the old parent and taking one on the new before publication. A no-op when
// the edge is already attached, so it runs once per closure per child. mu
// must be held, and a must be the caller's own open account: the edge is
// claim-owned (see the parent field's writer contract).
func (l *ledger) splice(a *Account) {
	old := a.parent.Load()
	if old == nil || !old.closed.Load() {
		return
	}
	// The run is pinned throughout: a's unreleased edge pins old, and each
	// closed account's unreleased edge pins the next, mutex-stable.
	attach := old.parent.Load()
	for attach != nil && attach.closed.Load() {
		attach = attach.parent.Load()
	}
	if attach == nil {
		l.sever(old)
	} else {
		attach.AddRef()
	}
	a.parent.Store(attach)
	releaseAccount(old)
}

// sever memoizes a proven dead end: every account from `from` up must be
// closed with the run ending at nil — the caller just walked that, and the
// proof cannot decay (closing is terminal, nothing inserts above). Each
// account's edge is nilled and the ref it held on the next released, leaving
// the run's accounts ref'd only by their metas and their remaining
// stragglers' edges. mu must be held; the caller must pin `from` (the edge
// it arrived on, not yet released).
func (l *ledger) sever(from *Account) {
	pinned := false
	for cur := from; cur != nil; {
		if !cur.closed.Load() {
			panic("permits: sever crossed an open account")
		}
		next := cur.parent.Load()
		cur.parent.Store(nil)
		if pinned {
			// The severed predecessor edge that pinned cur is ours to drop;
			// cur's own parent is already nil, so no cascade follows.
			releaseAccount(cur)
		}
		cur, pinned = next, true
	}
}
