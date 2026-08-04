// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import "github.com/petenewcomb/streampool/internal/omnipool"

// This file is the chain-margin walk: the borrow-time discovery and drain
// that funds a registered demand's standing reservation from the credit its
// submission ancestry can reach (docs/plan/forest-severability.md,
// docs/plan/directed-delivery.md §The drain discipline). Discovery ascends
// the demand's account-parent chain under the one pool mutex; each open hop
// offers its own margin, and its stamped home-wave attachment node exposes
// two more source kinds — episodes (parked pumpers' standing offers) and
// registration attachments (other admissions' standing holdings). Drains
// then run in the discipline's beneficiary-relative order, with the pool's
// own queues as the order authority for queued sources.
//
// Receivables follow queue standing. An unqueued lender — a parked body, or
// a below-prefix holder whose demand stands at another pool — records lent:
// nothing else routes units back to it before its return-claim. A queued
// source is plain-drained, made whole by delivery order exactly as
// recallToFront's sources are.

// walkSlices recycles the walk's hop and mark collections.
var walkSlices = omnipool.ForSlice([]*Account(nil))

// borrowFor funds d's standing reservation from its reachable credit, in
// the drain discipline's order for a demand beneficiary: junior demands
// deepest-first, then waiting-while-holding lenders outermost hop first,
// and only for the remainder the last-resort classes — senior demands and
// then claimants, deepest-first so the front is touched last. A trailing
// run of closed ancestors is severed on the way up (the walk just proved it
// terminal), the unwind normalizes inner receivables up to standing
// ancestor margin, and a reservation completed here fires the demand's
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

	// Discovery: collect the open hops, mark every queued in-reach source
	// for the sweeps, and walk closed hops on their historical edges.
	hops := walkSlices.Get()
	marks := walkSlices.Get()
	marks = l.markAnchor(a.attachments, d, marks)
	var runStart *Account
	for cur := a.Parent(); cur != nil; cur = cur.Parent() {
		if cur.Closed() {
			if runStart == nil {
				runStart = cur
			}
			continue
		}
		runStart = nil
		hops = append(hops, cur)
		if !cur.marked {
			cur.marked = true
			marks = append(marks, cur)
		}
		marks = l.markAnchor(cur.attachments, d, marks)
	}
	if runStart != nil {
		l.sever(runStart)
	}

	// Pass 1 — sources whose holders lose nothing in service order: junior
	// demands deepest-first, then the waiting-while-holding lenders,
	// outermost hop first (debt lands as high as the chain allows, where
	// normalization would carry it anyway) with each hop's own margin ahead
	// of its anchor's sources. The beneficiary's own wave anchor is the
	// innermost rung.
	for dm := l.demands.Back(); need > 0 && dm != nil && dm != d; dm = l.demands.Prev(dm) {
		if dm.account.marked {
			need -= l.drain(dm.account, a, need)
		}
	}
	for i := len(hops) - 1; need > 0 && i >= 0; i-- {
		h := hops[i]
		if h.standing == standingNone {
			need -= l.borrow(h, a, need)
		}
		if need > 0 {
			need -= l.borrowAnchor(h.attachments, a, need)
		}
	}
	if need > 0 {
		need -= l.borrowAnchor(a.attachments, a, need)
	}

	// Pass 2 — last resort, nearest the front last: senior demands, then
	// claimants. Draining a senior delays it for a junior's benefit;
	// liveness may require it, so it is ordered, not forbidden — the
	// drained holders keep their queue positions and delivery order makes
	// them whole.
	for dm := l.demands.Prev(d); need > 0 && dm != nil; dm = l.demands.Prev(dm) {
		if dm.account.marked {
			need -= l.drain(dm.account, a, need)
		}
	}
	for c := l.claimants.Back(); need > 0 && c != nil; c = l.claimants.Prev(c) {
		if c.account.marked {
			need -= l.drain(c.account, a, need)
		}
	}

	// Unwind: normalization is emergent — wherever inner debt and ancestor
	// margin coexist, the receivable moves up, landing debt as high as the
	// chain allows so the credit episode's scope shrinks soonest. A
	// claiming account is not a valid target.
	t := len(hops) - 1
	for i := -1; i < len(hops)-1 && t >= 0; i++ {
		inner := a
		if i >= 0 {
			inner = hops[i]
		}
		for inner.lent > 0 && t > i {
			tgt := hops[t]
			if tgt.standing == standingClaimant || tgt.reserved.Load() == 0 {
				t--
				continue
			}
			if l.shiftDebt(inner, tgt, inner.lent) == 0 {
				t--
			}
		}
	}

	for _, m := range marks {
		m.marked = false
	}
	walkSlices.Put(marks)
	walkSlices.Put(hops)

	if a.shortfall(d.w) == 0 {
		if att := d.attendant; att != nil {
			att.Notify()
		}
	}
	l.recallToFront()
	l.refreshAnchor()
}

// markAnchor marks the queued standing reservations an attachment node
// exposes, so the queue sweeps recognize in-reach entries; unqueued entries
// are borrowAnchor's to drain directly. The beneficiary's own registration
// is never a source. mu must be held.
func (l *ledger) markAnchor(at *Attachments, d *Demand, marks []*Account) []*Account {
	if at == nil {
		return marks
	}
	for ra := at.registrations.Front(); ra != nil; ra = at.registrations.Next(ra) {
		if ra.demand != d && !ra.account.marked {
			ra.account.marked = true
			marks = append(marks, ra.account)
		}
	}
	return marks
}

// borrowAnchor drains an attachment node's unqueued sources for the
// beneficiary — below-prefix holders postponed at another pool, then
// episodes, tail-first within each — recording the receivable on each.
// Queued registrations are the sweeps' to serve, in queue order. mu must be
// held.
func (l *ledger) borrowAnchor(at *Attachments, ben *Account, need uint64) (got uint64) {
	if at == nil {
		return 0
	}
	for ra := at.registrations.Back(); need > got && ra != nil; ra = at.registrations.Prev(ra) {
		if ra.account.standing == standingNone {
			got += l.borrow(ra.account, ben, need-got)
		}
	}
	for e := at.episodes.Back(); need > got && e != nil; e = at.episodes.Prev(e) {
		got += l.borrow(e.lender, ben, need-got)
	}
	return got
}
