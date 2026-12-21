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
	partyContending                   // arbitration stamp minted, not yet arrived
	partyPrivate                      // whole private reservation, unclaimed
	partyRegistered                   // registered demand standing
	partyBlocked                      // claimant blocked at the run boundary
	partyRunning                      // in-use
	partyParked                       // released mid-body; may return or exit
)

// modelParty is one admission the model drives against the real pool. The
// weight is fixed at creation (weigh-once); the account persists across
// park cycles, as the root package's per-admission account list keeps it.
// stamp is the admission's arbitration stamp — nonzero for a joint
// admission that entered contention (the model mints it at contend and
// arrives later, so stamps reach the pool out of arrival order, as a joint
// set stamped by a miss at another pool does).
type modelParty struct {
	w       int
	stamp   uint64
	state   partyState
	demand  *Demand
	account *Account
	cl      *Claimant
	// satisfied records whether the registered demand was satisfied at the
	// last post-op check, for the satisfied-registration oracle (see check).
	satisfied bool
	// att is the registered demand's attendant — the model party holding
	// the wakes that land on it (countingAttendant.last). woke mirrors the
	// demand's outstanding completion wake: set when a wake lands on att
	// (observed at check as att.landed advancing past landedSeen), settled by
	// the forward op (the party forwards the wake it holds) or retirement.
	// A completion in the party's own registration epilogue lands as its
	// own attendance — fires nothing, records nothing — so it never sets
	// woke.
	att        *countingAttendant
	landedSeen int64
	woke       bool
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
// exactness, and the arbitration order (stamped demands stand in stamp
// order at every point, however stamps interleave with registrations and
// retirements). Weights range past
// capacity so legitimately unservable parties stand too; with the waiting
// resource they wait (paused-waits-not-refuses parity) and teardown departs
// them.
func TestPermitsModel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		capacity := rapid.IntRange(1, 4).Draw(t, "capacity")
		tp := newTestPool(capacity)

		var parties []*modelParty
		private := 0 // Σ w over partyPrivate — reservations the ledger cannot see

		claimantFreePrev := true
		check := func() {
			tp.check(t, private)
			// The demand queue's front-loaded rest shape is NOT asserted:
			// the recall (draining queued reservations, satisfied demands
			// included, into a front claimant) deliberately perturbs it,
			// and the perturbation stands until delivery order repays the
			// drained holders.
			//
			// The satisfied-registration oracle (the stillness NO PENDING
			// MOTION premise made operational): a satisfied registration
			// whose wake LANDED is its own admission's — no other party's
			// transition may take its balance. The recall (for claimants)
			// and the drain of a patient entry (fund's lane: no wake
			// outstanding) are the two legitimate takers, so the assertion
			// holds exactly for woken entries across claimant-free checks.
			// An unattended completion between checks does not land, so
			// the satisfied flag alone never implies protection.
			claimantFree := tp.queuedClaimants() == 0
			for _, u := range parties {
				if u.state == partyRegistered && u.demand != nil {
					sat := u.demand.Satisfied()
					if claimantFreePrev && claimantFree && u.satisfied && u.woke {
						require.True(t, sat,
							"a granted-and-awaited registration lost its balance with no claimant standing")
					}
					if landed := u.att.completed.Load(); landed > u.landedSeen {
						u.landedSeen = landed
						u.woke = true // a completion wake landed on the party since the last check
					}
					u.satisfied = sat
				} else {
					u.satisfied = false
					u.woke = false
				}
			}
			claimantFreePrev = claimantFree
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
					u.att = &countingAttendant{}
					u.demand.attendant = u.att
					u.landedSeen, u.woke = 0, false
					tp.Register(u.demand, u.ensureAccount(), u.w, drawn, 0)
					u.state = partyRegistered
					u.satisfied = u.demand.Satisfied()
				}
				check()
			},
			"contend": func(t *rapid.T) {
				// A joint admission enters contention: it takes its stamp at
				// the first miss (somewhere in the set) and registers at this
				// pool only later, so an older stamp can arrive behind newer
				// ones and the placement must sort it in.
				if len(parties) >= maxParties {
					return
				}
				u := &modelParty{
					w:     rapid.IntRange(1, capacity+2).Draw(t, "weight"),
					stamp: NextStamp(),
					state: partyContending,
				}
				parties = append(parties, u)
			},
			"arriveStamped": func(t *rapid.T) {
				u := pick(t, "arrive-stamped", func(u *modelParty) bool { return u.state == partyContending })
				if u == nil {
					return
				}
				drawn := tp.TryReserve(u.w)
				if drawn == u.w && rapid.Bool().Draw(t, "stay-private") {
					u.state = partyPrivate
					private += u.w
				} else {
					// Short (the missing rank) or whole-but-converted (a
					// below-prefix draw of the same joint set): either way the
					// demand registers carrying the admission's stamp.
					u.demand = NewDemand()
					u.att = &countingAttendant{}
					u.demand.attendant = u.att
					u.landedSeen, u.woke = 0, false
					tp.Register(u.demand, u.ensureAccount(), u.w, drawn, u.stamp)
					u.state = partyRegistered
					u.satisfied = u.demand.Satisfied()
				}
				check()
			},
			"deafen": func(t *rapid.T) {
				// The party's driver goes away (a captured queue, a pump
				// between selects): offers now find the attendant deaf and
				// decline the demand.
				u := pick(t, "deafen", func(u *modelParty) bool {
					return u.state == partyRegistered && !u.att.deaf
				})
				if u == nil {
					return
				}
				u.att.deaf = true
				check()
			},
			"undeafen": func(t *rapid.T) {
				// The driver returns to its park: the next completing
				// fill's offer lands and converts the demand to motion.
				u := pick(t, "undeafen", func(u *modelParty) bool {
					return u.state == partyRegistered && u.att.deaf
				})
				if u == nil {
					return
				}
				u.att.deaf = false
				check()
			},
			"forward": func(t *rapid.T) {
				// The owner's pumping drive requeues the admission and moves
				// on, or the owner parks: the attempt its landed wake owed
				// has run without converting, so the wake it holds goes back.
				u := pick(t, "forward", func(u *modelParty) bool {
					return u.state == partyRegistered && u.att.fired.Load() > 0
				})
				if u == nil {
					return
				}
				u.landedSeen = u.att.completed.Load()
				u.att.last.Forward()
				u.woke = false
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
				satisfied := tp.claimConverts(u.demand)
				if satisfied {
					require.True(t, u.demand.Claimable(), "the look must see what the claim will take")
				}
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
				} else if u.cl = tp.ClaimParked(u.ensureAccount(), u.w, drawn); u.cl == nil {
					// The claimant's lock-free draw: borrowable covered the
					// shortfall (docs/plan/borrowable-capital.md).
					u.state = partyRunning
				} else {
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
			case partyRegistered:
				tp.Depart(u.demand, nil)
				u.demand.Free()
			case partyBlocked:
				tp.Depart(nil, u.cl)
			case partyRunning, partyParked:
				if u.state == partyRunning {
					tp.Release(u.w)
				}
			case partyIdle, partyContending:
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
