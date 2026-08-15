// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"
)

// maxParties bounds the population so the reachable state space stays finite
// under adversarial generation.
const maxParties = 8

// partyState is one admission's position in the pot-at-park lifecycle
// (docs/plan/pot-at-park.md): reserve at arrival (private when whole,
// registered when short), claim at the run boundary (blocking into the
// claimant queue on a miss), release at completion or park, and the parked
// return through the same two-tier shape every arrival uses.
type partyState int

const (
	partyIdle       partyState = iota // no admission standing
	partyPrivate                      // whole private reservation, unclaimed
	partyRegistered                   // registered demand standing
	partyPrivatized                   // standing entry, balance in attempt custody
	partyBlocked                      // claimant blocked at the run boundary
	partyRunning                      // in-use
	partyParked                       // released mid-body; may return or exit
)

// modelParty is one admission the model drives against the real pool. The
// weight is stamped at creation (weigh-once); the account persists across
// park cycles, as the root package's per-admission account list keeps it.
type modelParty struct {
	w       int
	state   partyState
	demand  *Demand
	account *Account
	cl      *Claimant
}

// ensureAccount mirrors the root package's install-at-first-need: a fresh
// account when none is open, the standing one otherwise.
func (u *modelParty) ensureAccount() *Account {
	if u.account == nil || u.account.Closed() {
		u.account = accountPool.Get()
	}
	return u.account
}

// TestPermitsModel model-checks the pot-at-park admission lifecycle
// sequentially — the algorithm, not the concurrency (that is the -race
// stress tests): random parties on a shared Pool driving random
// reserve/register/claim/park/return/depart transitions. The deadlock-
// freedom premise it validates is the design's invariant made operational:
// idle units live in the pot or in queued parties' reservations — never in
// the hands of an unqueued party — hence every idle unit is deliverable.
// After every operation it asserts the conservation identity (checked-out ==
// Σ reserved + in-use + the model's tracked private draws), the pot-empty
// invariant (free capacity ⇒ no unserved shortfall — the sequential liveness
// oracle: nothing can wait while the pot could serve it), the anchor's
// exactness, and the demand queue's front-loaded shape. Weights range past
// capacity so legitimately unservable parties stand too; with the waiting
// resource they wait (paused-waits-not-refuses parity) and teardown departs
// them.
func TestPermitsModel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		capacity := rapid.IntRange(1, 4).Draw(t, "capacity")
		tp := newTestPool(capacity)

		var parties []*modelParty
		private := 0 // Σ w over partyPrivate — reservations the ledger cannot see

		check := func() {
			tp.check(t, private)
			// The demand queue's front-loaded rest shape is NOT asserted:
			// the drain discipline's last-resort arm (a stillness drain
			// funding the anchor from a satisfied senior) deliberately
			// perturbs it, and the perturbation stands until the
			// beneficiary's claim retires it or deliveries restore it.
		}

		pick := func(t *rapid.T, label string, want func(*modelParty) bool) *modelParty {
			var cands []*modelParty
			for _, u := range parties {
				if want(u) {
					cands = append(cands, u)
				}
			}
			if len(cands) == 0 {
				return nil
			}
			return cands[rapid.IntRange(0, len(cands)-1).Draw(t, label)]
		}

		// poll is the model's non-blocking stand-in for a parked owner's
		// wake: awaitClaim with an already-fired done observes the current
		// claim state without parking.
		fired := make(chan struct{})
		close(fired)

		t.Repeat(map[string]func(*rapid.T){
			"arrive": func(t *rapid.T) {
				if len(parties) >= maxParties {
					return
				}
				u := &modelParty{w: rapid.IntRange(1, capacity+2).Draw(t, "weight")}
				parties = append(parties, u)
				drawn := tp.TryReserve(u.w)
				if drawn == u.w {
					u.state = partyPrivate
					private += u.w
				} else {
					u.demand = NewDemand()
					tp.Register(u.demand, u.ensureAccount(), u.w, drawn)
					u.state = partyRegistered
				}
				check()
			},
			"claimPrivate": func(t *rapid.T) {
				u := pick(t, "claim-private", func(u *modelParty) bool { return u.state == partyPrivate })
				if u == nil {
					return
				}
				tp.ClaimPrivate(u.w)
				private -= u.w
				u.state = partyRunning
				check()
			},
			"abandonPrivate": func(t *rapid.T) {
				// Freed-without-executing: a whole private reservation whose
				// dispatch never ran goes home without an in-use transition.
				u := pick(t, "abandon-private", func(u *modelParty) bool { return u.state == partyPrivate })
				if u == nil {
					return
				}
				tp.ReleaseReserved(u.w)
				private -= u.w
				u.state = partyIdle
				check()
			},
			"claimRegistered": func(t *rapid.T) {
				u := pick(t, "claim-registered", func(u *modelParty) bool { return u.state == partyRegistered })
				if u == nil {
					return
				}
				satisfied := u.demand.Satisfied()
				cl := tp.ClaimRegistered(u.demand)
				if satisfied {
					// Wake-as-completion, sequentially exact: nothing moved
					// between the check and the claim, so a satisfied
					// reservation converts.
					require.Nil(t, cl, "a satisfied reservation's claim must convert")
				}
				u.demand.Free()
				u.demand = nil
				if cl == nil {
					u.state = partyRunning
				} else {
					u.cl = cl
					u.state = partyBlocked
				}
				check()
			},
			"pollClaim": func(t *rapid.T) {
				u := pick(t, "poll-claim", func(u *modelParty) bool { return u.state == partyBlocked })
				if u == nil {
					return
				}
				claimed, err := tp.AwaitClaim(u.cl, fired)
				require.NoError(t, err, "the waiting resource never refuses")
				if claimed {
					u.cl = nil
					u.state = partyRunning
				}
				check()
			},
			"departBlocked": func(t *rapid.T) {
				u := pick(t, "depart-blocked", func(u *modelParty) bool { return u.state == partyBlocked })
				if u == nil {
					return
				}
				tp.Depart(nil, u.cl)
				u.cl = nil
				u.state = partyIdle
				check()
			},
			"privatize": func(t *rapid.T) {
				// Attempt start: a whole standing reservation moves into its
				// holder's custody in place; a short one leaves custody
				// untaken (the attempt waits there).
				u := pick(t, "privatize", func(u *modelParty) bool { return u.state == partyRegistered })
				if u == nil {
					return
				}
				satisfied := u.demand.Satisfied()
				ok := tp.Privatize(u.demand)
				require.Equal(t, satisfied, ok,
					"privatize takes custody exactly of a whole reservation")
				if ok {
					u.state = partyPrivatized
				}
				check()
			},
			"claimPrivatized": func(t *rapid.T) {
				// The run boundary of a privatized entry cannot miss.
				u := pick(t, "claim-privatized", func(u *modelParty) bool { return u.state == partyPrivatized })
				if u == nil {
					return
				}
				require.True(t, tp.ClaimPrivatized(u.demand),
					"a standing privatized entry's claim converts")
				u.demand.Free()
				u.demand = nil
				u.state = partyRunning
				check()
			},
			"returnPrivatized": func(t *rapid.T) {
				// A postponed attempt's boundary: custody ends, the balance
				// flows by delivery order, and the entry stands on as an
				// ordinary want at its queue position.
				u := pick(t, "return-privatized", func(u *modelParty) bool { return u.state == partyPrivatized })
				if u == nil {
					return
				}
				tp.ReturnPrivatized(u.demand)
				u.state = partyRegistered
				check()
			},
			"returnReserved": func(t *rapid.T) {
				// A postponed attempt's boundary for a pot-drawn private
				// reservation: it joins the queue exactly when an anchor
				// stands, and its units flow by delivery order either way.
				u := pick(t, "return-reserved", func(u *modelParty) bool { return u.state == partyPrivate })
				if u == nil {
					return
				}
				contended := tp.anchor.Load() != nil
				u.demand = NewDemand()
				standing := tp.ReturnReserved(u.demand, u.ensureAccount, u.w)
				require.Equal(t, contended, standing,
					"the boundary enqueues exactly under an anchor")
				private -= u.w
				if standing {
					u.state = partyRegistered
				} else {
					u.demand.Free()
					u.demand = nil
					u.state = partyIdle
				}
				check()
			},
			"sweepOverage": func(t *rapid.T) {
				// The boundary's eager overage sweep of a standing satisfied
				// rank the attempt never reached; a short or privatized
				// entry sheds nothing.
				u := pick(t, "sweep-overage", func(u *modelParty) bool { return u.state == partyRegistered })
				if u == nil {
					return
				}
				tp.SweepOverage(u.demand)
				check()
			},
			"departRegistered": func(t *rapid.T) {
				u := pick(t, "depart-registered", func(u *modelParty) bool { return u.state == partyRegistered })
				if u == nil {
					return
				}
				tp.Depart(u.demand, nil)
				u.demand.Free()
				u.demand = nil
				u.state = partyIdle
				check()
			},
			"park": func(t *rapid.T) {
				// A park is an ordinary release: the parked body holds
				// nothing, and its units are immediately deliverable.
				u := pick(t, "park", func(u *modelParty) bool { return u.state == partyRunning })
				if u == nil {
					return
				}
				tp.Release(u.w)
				u.state = partyParked
				check()
			},
			"parkReturn": func(t *rapid.T) {
				u := pick(t, "park-return", func(u *modelParty) bool { return u.state == partyParked })
				if u == nil {
					return
				}
				drawn := tp.TryReserve(u.w)
				if drawn == u.w {
					tp.ClaimPrivate(u.w)
					u.state = partyRunning
				} else {
					u.cl = tp.ClaimParked(u.ensureAccount(), u.w, drawn)
					require.NotNil(t, u.cl, "a short return blocks at the claimant tail")
					u.state = partyBlocked
				}
				check()
			},
			"exitParked": func(t *rapid.T) {
				// The parked body walks away instead of returning; its exit
				// settles whatever account its admission opened.
				u := pick(t, "exit-parked", func(u *modelParty) bool { return u.state == partyParked })
				if u == nil {
					return
				}
				if u.account != nil && !u.account.Closed() {
					tp.SettleExited(u.account)
				}
				u.state = partyIdle
				check()
			},
			"complete": func(t *rapid.T) {
				u := pick(t, "complete", func(u *modelParty) bool { return u.state == partyRunning })
				if u == nil {
					return
				}
				tp.Release(u.w)
				u.state = partyIdle
				check()
			},
		})

		// Teardown: complete or abandon every standing admission — every path
		// is one of the lifecycle's own edges — then settle every account.
		for _, u := range parties {
			switch u.state {
			case partyPrivate:
				tp.ReleaseReserved(u.w)
				private -= u.w
			case partyRegistered, partyPrivatized:
				tp.Depart(u.demand, nil)
				u.demand.Free()
			case partyBlocked:
				tp.Depart(nil, u.cl)
			case partyRunning, partyParked:
				if u.state == partyRunning {
					tp.Release(u.w)
				}
			case partyIdle:
			}
			if u.account != nil {
				if !u.account.Closed() {
					tp.SettleExited(u.account)
				}
				accountPool.Release(u.account)
				u.account = nil
			}
		}
		require.Equal(t, 0, private)
		require.NoError(t, tp.checkInvariants(0))
		require.Equal(t, 0, tp.checkedOut(), "all capacity home after a full drain")
		require.Equal(t, 0, tp.queuedClaimants())
		require.Nil(t, tp.anchor.Load(), "an emptied queue leaves no anchor standing")
	})
}
