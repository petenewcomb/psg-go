// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package permits implements weighted admission control over pluggable
// resources: the directed-delivery money model (docs/plan/directed-delivery.md)
// under the pot-at-park invariant (docs/plan/pot-at-park.md), model-checked
// under pgregory.net/rapid.
//
// # The invariant
//
// Idle units live in the pot (the resource's free capacity) or in queued
// parties' reservations — never in the hands of an unqueued party. A body
// that parks returns its units through the ordinary release path; a party
// that waits keeps its units in the reservation its queue entry names.
// Every idle unit is therefore visible at the one place everyone looks —
// the pool's own queues and pot — so no discovery structure exists.
//
// # The admission lifecycle
//
//   - Reserve at arrival: [Pool.TryReserve] draws up to the weight from the
//     pot in one atomic step behind the anchor gate. A whole draw stays
//     private to the caller's handle — no account, no queue, no mutex. A
//     short draw registers ([Pool.Register]): the partial becomes the
//     reservation's starting balance and the demand stands in arrival order
//     until its claim.
//   - Claim at the run boundary, on the worker: [Pool.ClaimPrivate] for a
//     private reservation (atomics only), [Pool.ClaimRegistered] for a
//     registered one — the claim retires the demand, always and only, and a
//     miss registers the party as a claimant to block via [Pool.AwaitClaim].
//   - Release at completion or park: [Pool.Release] takes the in-use debit
//     off and the units flow by the delivery order — claimant queue front to
//     tail, demand queue front to tail, pot for the residue. A parked body
//     holds nothing; its return is [Pool.TryReserve] again, falling back to
//     [Pool.ClaimParked] at the claimant queue's tail.
//   - Departure ([Pool.Depart], [Pool.SettleExited]) settles a party that
//     will never run: reserved units flow home and the account closes.
//
// The ledger's structures partition the world exactly: demand queue =
// registered admissions not yet running, claimant queue = parties blocked at
// the run boundary, in-use = running bodies.
//
// # Wakes are completion signals
//
// A delivery that completes a reservation fires the party's one wake — a
// claimant's direct waiter, or the demand's [Attendant]. A woken retry
// cannot miss on the reserve side unless a drain intervened; there is no
// herd, no retry sweep, no notification routing.
//
// # Stillness and the Discount consult
//
// When the pool can prove a front party's shortfall unservable from anything
// inside the system — the stillness proof: front shortfall, nothing in use,
// every other reservation drained, dry pot — only the resource can say
// whether capacity will ever appear, and [DiscountingResource.Discount] is
// consulted with the shortfall and the accounted sum. Wait keeps the party
// standing (the resource owes the eventual re-drive and remembers nothing);
// refuse retires it terminally with the resource's own error, settled and
// latched for the owner. Evaluation is discoverer-evaluates: the mutex
// section that made the premises true consults after unlocking, and no
// verdict commits unless the premises and ask were still exact under the
// re-taken mutex.
//
// # What the model check covers, and what it does not
//
// A SEQUENTIAL reference model of the admission ALGORITHM. The design's
// deadlock-freedom is a structural property ("a parked holder's permit is in
// the pot or a queued reservation, hence deliverable") that a state machine
// driving park/return/claim/depart transitions verifies without real
// goroutines. The concurrent locking is exercised separately (the
// race-detector simulation gate and the conservation hammer); the algorithm
// is what the model validates.
//
// # Invariants the model check targets
//
//   - Conservation: the resource's checked-out count equals Σ reserved +
//     in-use (plus the callers' private draws, which the ledger cannot see —
//     the sim reconstructs them at the Resource boundary).
//   - Pot-empty: the pot is nonempty only when no shortfall stands in either
//     queue — the operational face of deliverability.
//   - Anchor exactness: the anchor is the head-most unsatisfied demand or
//     nil, and the arrival fast path is gated exactly when a shortfall
//     exists.
//   - Front-loaded shape: at rest the demand queue is a satisfied prefix, at
//     most one partially-filled entry, an empty suffix.
package permits
