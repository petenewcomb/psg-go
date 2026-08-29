// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// errTooHeavy is the test resource's own refusal reason (the root package's
// ErrWeightExceedsCapacity plays this role in production).
var errTooHeavy = errors.New("weight exceeds capacity")

// discountRecord is one consult as the resource saw it.
type discountRecord struct{ shortfall, accounted int }

// refusingResource implements the weighted stillness policy over the test
// semaphore: count mismatch → wait (FULLY ACCOUNTED is the resource-side
// premise), footprint past a nonzero ceiling → refuse, everything else —
// paused included — waits. hook, when set, runs before the verdict so a test
// can interleave motion between consult and commit.
type refusingResource struct {
	*semaphore
	hook func(shortfall, accounted int)

	mu       sync.Mutex
	consults []discountRecord
}

func (r *refusingResource) Discount(shortfall, accounted int) (int, error) {
	if r.hook != nil {
		r.hook(shortfall, accounted)
	}
	r.mu.Lock()
	r.consults = append(r.consults, discountRecord{shortfall, accounted})
	r.mu.Unlock()
	if accounted != int(r.inFlight.Load()) {
		return 0, nil // units in flight outside the pool's view: wait
	}
	if limit := r.capacity; limit > 0 && shortfall+accounted > limit {
		return 0, errTooHeavy
	}
	return 0, nil // paused, or servable by future capacity: wait
}

func (r *refusingResource) consultCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.consults)
}

func newRefusingPool(capacity int) (*Pool, *refusingResource) {
	r := &refusingResource{semaphore: &semaphore{capacity: capacity}}
	return NewPool(r), r
}

// TestDiscount_LoneOversizedDemandRefused is the eternal-wait regression pin
// (WORKING_NOTES, the footprint test): a lone w=8 at capacity 5 draws the
// whole pot and registers r=5 n=3; judging the ask alone (3 ≤ 5) would wait
// forever for units that cannot exist. The footprint — shortfall plus
// accounted, which at stillness is the whole declared weight — is what the
// policy judges, and the refusal settles the partial draw home.
func TestDiscount_LoneOversizedDemandRefused(t *testing.T) {
	p, r := newRefusingPool(5)
	chk := require.New(t)

	drawn := p.TryReserve(8)
	chk.Equal(5, drawn)
	d := NewDemand()
	att := &countingAttendant{}
	d.attendant = att
	a := accountPool.Get()
	p.Register(d, a, 8, drawn, 0)

	chk.ErrorIs(d.Refused(), errTooHeavy, "the registration's own epilogue consults and refuses")
	chk.False(d.Registered(), "pool-side retirement is immediate at commit")
	chk.True(a.Closed(), "the refusal settles the account")
	chk.Equal(int64(0), r.inFlight.Load(), "the partial draw routed home")
	chk.Zero(att.fired.Load(), "the registering owner reads its own refusal at its re-check; no wake")
	chk.Equal([]discountRecord{{3, 5}}, r.consults)
	d.Free()
	accountPool.Release(a)
}

// TestDiscount_NoConsultWhileAnythingInUse pins NOTHING IN-USE: while any
// body runs, its releases can move the world, so the resource is never
// asked. The release that idles the pool is the premises-true transition,
// and its own epilogue runs the consult.
func TestDiscount_NoConsultWhileAnythingInUse(t *testing.T) {
	p, r := newRefusingPool(2)
	chk := require.New(t)

	chk.Equal(2, p.TryReserve(2))
	p.ClaimPrivate(2)

	d := NewDemand()
	a := accountPool.Get()
	p.Register(d, a, 3, 0, 0)
	chk.Zero(r.consultCount(), "no consult while a body runs")
	chk.NoError(d.Refused())

	p.Release(2)
	chk.ErrorIs(d.Refused(), errTooHeavy, "the idling release's epilogue consults on fresh numbers")
	chk.Equal([]discountRecord{{1, 2}}, r.consults, "delivery first: the shortfall consulted is post-delivery")
	chk.Equal(int64(0), r.inFlight.Load())
	d.Free()
	accountPool.Release(a)
}

// TestDiscount_SatisfiedSeniorIsMotion pins NO PENDING MOTION: a satisfied
// registration whose completion wake LANDED is a party whose claim is
// imminent, so the idling release's epilogue neither drains it for the
// anchor nor consults — the pool is not at rest while one stands. The
// senior's claim then converts whole without ever parking, and the doomed
// junior is judged only after the senior flows through, on fresh numbers.
func TestDiscount_SatisfiedSeniorIsMotion(t *testing.T) {
	p, r := newRefusingPool(2)
	chk := require.New(t)

	chk.Equal(2, p.TryReserve(2))
	p.ClaimPrivate(2)

	senior := NewDemand()
	senior.attendant = &countingAttendant{} // the release's delivery lands on it
	sa := accountPool.Get()
	p.Register(senior, sa, 2, 0, 0)
	junior := NewDemand()
	ja := accountPool.Get()
	p.Register(junior, ja, 3, 0, 0)
	chk.Zero(r.consultCount(), "no consult while a body runs")

	// The release satisfies the senior. Its standing registration is
	// pending motion: the epilogue defers — the senior keeps its balance,
	// the junior is not judged.
	p.Release(2)
	chk.True(senior.Satisfied(), "the satisfied senior keeps its balance")
	chk.NoError(junior.Refused())
	chk.Zero(r.consultCount(), "no consult while a satisfied registration stands")

	// The claim resolves the motion: it converts whole, without parking,
	// and the running body keeps the consult deferred (in-use).
	chk.Nil(p.ClaimRegistered(senior), "a satisfied registration's claim never parks")
	senior.Free()
	chk.Zero(r.consultCount(), "no consult while a body runs")

	// Only once the senior has flowed through — run, complete, release —
	// is the junior judged at stillness, and its footprint (3 > 2) refuses
	// on fresh numbers: two units delivered, one short.
	p.Release(2)
	chk.ErrorIs(junior.Refused(), errTooHeavy)
	chk.Equal(discountRecord{1, 2}, r.consults[len(r.consults)-1])
	junior.Free()
	p.SettleExited(sa)
	accountPool.Release(sa)
	accountPool.Release(ja)
}

// TestDiscount_StillnessFundsHeadFromPatientJunior pins the consult's
// gather over the patient lane: a junior's satisfied conversion with no
// wake outstanding is patient capital, gathered toward the uncoverable
// short head in the head's own registration epilogue (the walk skips it;
// the gather assembles its footprint for judgment); the head is judged on
// the resulting numbers, its refusal settles home by delivery order, and
// the drained junior is repaid with a fresh completion wake.
func TestDiscount_StillnessFundsHeadFromPatientJunior(t *testing.T) {
	p, r := newRefusingPool(2)
	chk := require.New(t)

	// A joint's below-prefix conversion registers satisfied (seat 7): born
	// with no wake owed, its balance is patient from the start.
	junior := NewDemand()
	jAtt := &countingAttendant{}
	junior.attendant = jAtt
	ja := accountPool.Get()
	chk.Equal(1, p.TryReserve(1))
	p.Register(junior, ja, 1, 1, 7)
	chk.Zero(r.consultCount(), "a satisfied patient head is inert, not judged")

	// An earlier seat arrives short and places ahead: its registration's
	// epilogue funds the new head from the patient junior and judges the
	// residual ask — 3 wanted, 2 accounted, refused.
	head := NewDemand()
	ha := accountPool.Get()
	chk.Equal(1, p.TryReserve(3))
	p.Register(head, ha, 3, 1, 3)
	chk.ErrorIs(head.Refused(), errTooHeavy)
	chk.Equal(discountRecord{1, 2}, r.consults[len(r.consults)-1])

	// The refusal settled the head's gathered units home by delivery
	// order: the drained junior is repaid and its fresh completion wake
	// fires — landing, so the repaid balance is now in motion.
	chk.True(junior.Satisfied(), "delivery repaid the drained junior")
	chk.Equal(int64(1), jAtt.fired.Load(), "re-completion fires a fresh wake")
	head.Free()
	accountPool.Release(ha)

	// The junior claims whole when its owner attends.
	chk.Nil(p.ClaimRegistered(junior))
	junior.Free()
	p.Release(1)
	p.SettleExited(ja)
	accountPool.Release(ja)
}

// TestDiscount_PausedWaitsNotRefuses pins the plain-semaphore parity: a
// zero ceiling blocks every dispatch until raised — the policy answers wait,
// and a raise delivers rather than refuses.
func TestDiscount_PausedWaitsNotRefuses(t *testing.T) {
	p, r := newRefusingPool(0)
	chk := require.New(t)

	d := NewDemand()
	a := accountPool.Get()
	chk.Equal(0, p.TryReserve(1))
	p.Register(d, a, 1, 0, 0)

	chk.NoError(d.Refused(), "paused waits, never refuses")
	chk.Equal(1, r.consultCount(), "stillness held, so the resource was asked")

	// The raise is a capacity event: the sweep delivers and the party
	// completes normally.
	r.capacity = 2
	p.NotifyCapacity()
	chk.True(d.Satisfied())
	chk.Nil(p.ClaimRegistered(d))
	p.Release(1)
	d.Free()
	p.SettleExited(a)
	accountPool.Release(a)
}

// TestDiscount_UnaccountedAnswersWait pins FULLY ACCOUNTED, the
// resource-side premise: a private draw in flight between its draw and its
// claim is dark to the pool's queues, and the count mismatch makes the only
// sound answer wait — in both directions, refuse only on exact equality.
func TestDiscount_UnaccountedAnswersWait(t *testing.T) {
	p, r := newRefusingPool(2)
	chk := require.New(t)

	// A private whole draw stands unclaimed: checked-out 2, none of it
	// visible in a queue.
	chk.Equal(2, p.TryReserve(2))

	d := NewDemand()
	a := accountPool.Get()
	p.Register(d, a, 3, 0, 0)
	chk.NoError(d.Refused(), "count mismatch answers wait")
	chk.Equal([]discountRecord{{3, 0}}, r.consults)

	// The abandoned draw routes home; the delivery's epilogue re-consults
	// on fresh, fully accounted numbers and the footprint refuses.
	p.ReleaseReserved(2)
	chk.ErrorIs(d.Refused(), errTooHeavy)
	chk.Equal(discountRecord{1, 2}, r.consults[len(r.consults)-1])
	d.Free()
	accountPool.Release(a)
}

// TestDiscount_StaleCommitDiscards pins the commit protocol: a verdict takes
// effect only if the premises and the exact ask still hold under the mutex.
// A capacity raise landing mid-consult satisfies the party; the refusal the
// policy went on to answer is discarded with no retry — the invalidating
// motion owed (and ran) its own evaluation.
func TestDiscount_StaleCommitDiscards(t *testing.T) {
	p, r := newRefusingPool(2)
	chk := require.New(t)

	consultStarted := make(chan struct{})
	proceed := make(chan struct{})
	var once sync.Once
	r.hook = func(int, int) {
		once.Do(func() {
			close(consultStarted)
			<-proceed
		})
	}

	d := NewDemand()
	a := accountPool.Get()
	chk.Equal(2, p.TryReserve(3))

	registered := make(chan struct{})
	go func() {
		defer close(registered)
		p.Register(d, a, 3, 2, 0)
	}()

	<-consultStarted
	// Mid-consult motion: the ceiling rises and the sweep completes the
	// party's reservation. The blocked consult's eventual refusal must then
	// fail its commit verification.
	r.capacity = 3
	p.NotifyCapacity()
	close(proceed)
	<-registered

	chk.NoError(d.Refused(), "the stale refusal was discarded")
	chk.True(d.Satisfied(), "the raise's delivery completed the reservation")
	chk.Nil(p.ClaimRegistered(d))
	p.Release(3)
	d.Free()
	p.SettleExited(a)
	accountPool.Release(a)
}

// TestDiscount_RefusalReachesBlockedClaimant pins refusal delivery at the
// run boundary: a returning parked body blocked at the claim gate is refused
// when a lowered ceiling makes its footprint unservable — it resumes
// unpermitted (AwaitClaim surfaces the resource's error), and its balance is
// already settled home.
func TestDiscount_RefusalReachesBlockedClaimant(t *testing.T) {
	p, r := newRefusingPool(3)
	chk := require.New(t)

	// The body runs whole, then parks: everything pots.
	chk.Equal(3, p.TryReserve(3))
	p.ClaimPrivate(3)
	p.Release(3)

	// The ceiling drops below the body's weight while it is away.
	r.capacity = 2

	// The return draws what the pot still offers and blocks at the claimant
	// tail; the claim-gate miss's own epilogue consults, and the footprint
	// refuses. AwaitClaim reads the latched verdict without parking.
	a := accountPool.Get()
	drawn := p.TryReserve(3)
	chk.Equal(2, drawn)
	cl := p.ClaimParked(a, 3, drawn)
	chk.NotNil(cl)
	claimed, err := p.AwaitClaim(cl, nil)
	chk.False(claimed)
	chk.ErrorIs(err, errTooHeavy)
	chk.True(a.Closed(), "the refusal settled the return's partial draw home")
	chk.Equal(int64(0), r.inFlight.Load())
	accountPool.Release(a)
}

// TestDiscount_DoomedQueueDrainsOneRefusalPerEvaluation pins the refusal
// cascade: each refusing commit's own epilogue re-runs the premises check,
// so a queue of doomed oversized demands drains one refusal per evaluation,
// each judged on fresh post-settlement numbers — all from the single release
// that idled the pool.
func TestDiscount_DoomedQueueDrainsOneRefusalPerEvaluation(t *testing.T) {
	p, r := newRefusingPool(2)
	chk := require.New(t)

	chk.Equal(2, p.TryReserve(2))
	p.ClaimPrivate(2)

	first := NewDemand()
	fa := accountPool.Get()
	p.Register(first, fa, 4, 0, 0)
	second := NewDemand()
	sa := accountPool.Get()
	p.Register(second, sa, 3, 0, 0)
	chk.Zero(r.consultCount())

	p.Release(2)
	chk.ErrorIs(first.Refused(), errTooHeavy)
	chk.ErrorIs(second.Refused(), errTooHeavy)
	assert.Equal(t, []discountRecord{{2, 2}, {1, 2}}, r.consults,
		"each refusal judged on fresh numbers after its predecessor settled")
	chk.Equal(int64(0), r.inFlight.Load(), "both settlements routed home")
	first.Free()
	second.Free()
	accountPool.Release(fa)
	accountPool.Release(sa)
}
