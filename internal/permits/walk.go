// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

// This file is the borrow walk: the pull side of funding a registered
// demand's standing reservation (docs/plan/directed-delivery.md §The drain
// discipline, docs/plan/pot-at-park.md). Every source is a queue member of
// this pool — idle units live in the pot or in queued parties' reservations
// — so discovery is the pool's own queues, under the one pool mutex, and
// drains run in the discipline's beneficiary-relative order.

// borrowFor funds d's standing reservation from the pool's queued sources,
// in the drain discipline's order for a demand beneficiary: junior demands
// deepest-first drain freely, and only for the remainder the last-resort
// classes — senior demands and then claimants, deepest-first so the front
// is touched last. A reservation completed here fires the demand's
// attendant — the party's one completion signal. mu must be held.
func (l *ledger) borrowFor(d *Demand) {
	a := d.account
	if a == nil || !l.demands.Owns(d) {
		panic("permits: borrow walk for an unregistered demand")
	}
	need := a.shortfall(d.w)
	if need == 0 {
		return
	}

	// Pass 1 — juniors, deepest-first: sources behind the beneficiary lose
	// nothing in service order (deliveries serve the front first), so
	// moving their units forward is free.
	for dm := l.demands.Back(); need > 0 && dm != nil && dm != d; dm = l.demands.Prev(dm) {
		need -= l.drain(dm.account, a, need)
	}

	// Pass 2 — last resort, nearest the front last: senior demands, then
	// claimants. Draining a senior delays it for a junior's benefit;
	// liveness may require it, so it is ordered, not forbidden — the
	// drained holders keep their queue positions and delivery order makes
	// them whole.
	for dm := l.demands.Prev(d); need > 0 && dm != nil; dm = l.demands.Prev(dm) {
		need -= l.drain(dm.account, a, need)
	}
	for c := l.claimants.Back(); need > 0 && c != nil; c = l.claimants.Prev(c) {
		need -= l.drain(c.account, a, need)
	}

	if a.shortfall(d.w) == 0 {
		if att := d.attendant; att != nil {
			att.Notify()
		}
	}
	l.recallToFront()
	l.refreshAnchor()
}
