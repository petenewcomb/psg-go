// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package permits

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFundWalk_FrontMostFirst pins the walk's beneficiary order: the
// front-most unsatisfied demand is served first — the entry the delivery
// order serves next — reaching the satisfied prefix ahead of it as sources,
// and a landed wake commits the capital there and stops the walk.
func TestFundWalk_FrontMostFirst(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	// Environment: one unit runs in-use; the other rests in the head's
	// completed reservation, no wake outstanding — patient capital.
	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)

	head, headAtt := registerDemand(l, 1)
	head.account.reserved.Add(1)
	junior, juniorAtt := registerDemand(l, 1)

	l.mu.Lock()
	landed, granted := l.fundWalk(nil)
	l.mu.Unlock()

	chk.True(landed)
	chk.True(granted)
	chk.Equal(uint64(1), junior.account.reserved.Load())
	chk.Equal(int64(1), juniorAtt.fired.Load(), "completion fires the beneficiary's attendant")
	chk.Equal(uint64(0), head.account.reserved.Load(), "the patient prefix lends at rest")
	chk.Zero(headAtt.fired.Load())
	chk.Same(head, l.anchor.Load(), "the drained holder keeps its seat and anchors, owed by delivery order")
}

// TestFundWalk_RollsPastDeafOwners is the traced-wedge pin: when the
// front-most unsatisfied owners are deaf — their wakes persist as credits
// nobody will see — the walk rolls the capital past them, door by door,
// until a wake lands. The parked owner two doors behind the deaf front is
// reached in one evaluation.
func TestFundWalk_RollsPastDeafOwners(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)

	source, sourceAtt := registerDemand(l, 1)
	source.account.reserved.Add(1)
	deaf, deafAtt := registerDemand(l, 1)
	deafAtt.deaf = true
	parked, parkedAtt := registerDemand(l, 1)

	l.mu.Lock()
	landed, granted := l.fundWalk(nil)
	l.mu.Unlock()

	chk.True(landed)
	chk.True(granted)
	chk.Equal(uint64(1), parked.account.reserved.Load(), "the capital lands on the responsive owner")
	chk.Equal(int64(1), parkedAtt.fired.Load())
	chk.True(parked.wakeOutstanding, "the landed wake stands outstanding until its owner settles it")
	chk.Equal(uint64(0), deaf.account.reserved.Load(), "the deaf grant rolled onward")
	chk.Equal(int64(1), deafAtt.fired.Load(), "the deaf owner's credit was still minted")
	chk.False(deaf.wakeOutstanding, "a deaf wake rolls as ratified — no obligation")
	chk.Equal(uint64(0), source.account.reserved.Load())
	chk.Zero(sourceAtt.fired.Load())
}

// TestFundWalk_AllDeafIsIdempotent pins the anti-ping property: with every
// owner deaf, the walk is a deterministic function of the queue, so
// successive evaluations of an unchanged queue land the capital identically
// — no protection state, no flips, one credit per owner per walk.
func TestFundWalk_AllDeafDeclinesEachOnce(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)

	source, sourceAtt := registerDemand(l, 1)
	sourceAtt.deaf = true
	source.account.reserved.Add(1)
	first, firstAtt := registerDemand(l, 1)
	firstAtt.deaf = true
	second, secondAtt := registerDemand(l, 1)
	secondAtt.deaf = true

	l.mu.Lock()
	landed, granted := l.fundWalk(nil)
	l.mu.Unlock()
	chk.False(landed)
	chk.True(granted)
	chk.Equal(uint64(1), second.account.reserved.Load(), "the capital rests at the last completable candidate")
	chk.Equal(uint64(0), first.account.reserved.Load())
	chk.True(first.declined, "a deaf completion is a decline")
	chk.True(second.declined)

	// The second walk serves the one party not yet declined — source,
	// drained short by the first — declines it the same way, and the pool
	// is at rest.
	l.mu.Lock()
	landed, granted = l.fundWalk(nil)
	l.mu.Unlock()
	chk.False(landed)
	chk.True(granted)
	chk.True(source.declined)
	chk.Equal(uint64(1), source.account.reserved.Load())
	chk.Equal(uint64(0), second.account.reserved.Load())

	// Every party has had its one offer: the third walk moves nothing and
	// offers nothing.
	l.mu.Lock()
	landed, granted = l.fundWalk(nil)
	l.mu.Unlock()
	chk.False(landed)
	chk.False(granted, "declined parties are passed over: nothing to grant")
	chk.Equal(int64(1), sourceAtt.fired.Load(), "one offer per party, ever, until re-presented")
	chk.Equal(int64(1), firstAtt.fired.Load())
	chk.Equal(int64(1), secondAtt.fired.Load())
	chk.False(second.wakeOutstanding, "deaf wakes leave no obligation behind")
}

// TestFundOne_PrefixNearestFirstHeadLast pins the prefix source order: the
// satisfied prefix drains nearest the beneficiary first, so the
// most senior holder is disturbed last and keeps its balance when the
// shortfall is covered earlier.
func TestFundOne_PrefixNearestFirstHeadLast(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(1)

	head, _ := registerDemand(l, 1)
	head.account.reserved.Add(1)
	near, _ := registerDemand(l, 1)
	near.account.reserved.Add(1)
	ben, _ := registerDemand(l, 1)

	l.mu.Lock()
	completed := l.fundOne(ben, false)
	l.mu.Unlock()

	chk.True(completed)
	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Equal(uint64(0), near.account.reserved.Load(), "the prefix drains nearest the beneficiary first")
	chk.Equal(uint64(1), head.account.reserved.Load(), "the most senior holder is disturbed last")
}

// TestFundOne_JuniorsBeforePrefix pins the source priority between the two
// passes: juniors behind the beneficiary drain first — they cannot advance
// before it, so that drain costs nothing in service order — and the
// satisfied prefix ahead is touched only as the last resort.
func TestFundOne_JuniorsBeforePrefix(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(1)

	head, _ := registerDemand(l, 1)
	head.account.reserved.Add(1)
	ben, _ := registerDemand(l, 1)
	junior, _ := registerDemand(l, 1)
	junior.account.reserved.Add(1)

	l.mu.Lock()
	completed := l.fundOne(ben, false)
	l.mu.Unlock()

	chk.True(completed)
	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Equal(uint64(0), junior.account.reserved.Load(), "juniors behind drain first")
	chk.Equal(uint64(1), head.account.reserved.Load(), "the prefix is the last resort")
}

// TestFundOne_CompleteOnlyUnlessPartial pins the walk's skip rule: with
// sources short of the shortfall, nothing moves at all — a candidate the
// walk cannot complete is skipped without perturbing the queue — while the
// partial mode (the consult's gather-to-front) moves what there is and
// reports incomplete.
func TestFundOne_CompleteOnlyUnlessPartial(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(3)

	chk.Equal(uint64(3), l.tryReserve(3))
	l.inUse.Add(1)

	source, _ := registerDemand(l, 1)
	source.account.reserved.Add(1)
	ben, benAtt := registerDemand(l, 2)

	l.mu.Lock()
	completed := l.fundOne(ben, false)
	l.mu.Unlock()
	chk.False(completed)
	chk.Equal(uint64(1), source.account.reserved.Load(), "an uncoverable candidate moves nothing")
	chk.Equal(uint64(0), ben.account.reserved.Load())

	l.mu.Lock()
	completed = l.fundOne(ben, true)
	l.mu.Unlock()
	chk.False(completed)
	chk.Equal(uint64(0), source.account.reserved.Load(), "the partial gather assembles what there is")
	chk.Equal(uint64(1), ben.account.reserved.Load())
	chk.Zero(benAtt.fired.Load(), "no completion, no wake")
}

// TestOutstandingWake_BystanderDefersUntilForward pins the conserved-wake
// settle contract across its full cycle. A landed grant leaves an
// outstanding wake on the recipient, and while it stands the entry reads as
// pending motion: a bystander evaluation defers whole — it cannot drain the
// granted-and-awaited reservation (the relay-fed rotation's fuel line). The
// owner's own Forward clears the obligation as the verdict that the attempt
// ran and could not convert, and the same section's tail resumes the walk,
// which lands the capital on the next candidate in delivery order.
func TestOutstandingWake_BystanderDefersUntilForward(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(2)
	l := &tp.ledger

	// One unit is parked as in-use to hold every evaluation off during
	// setup; the other rests in the head's completed reservation, no wake
	// outstanding.
	chk.Equal(2, tp.TryReserve(2))
	l.inUse.Add(1)
	head, headAtt := registerDemand(l, 1)
	head.account.reserved.Add(1)
	ben := NewDemand()
	benAtt := &countingAttendant{}
	ben.attendant = benAtt
	tp.Register(ben, accountPool.Get(), 1, 0, 0)

	l.mu.Lock()
	landed, _ := l.fundWalk(nil)
	l.mu.Unlock()
	chk.True(landed)
	chk.Equal(int64(1), benAtt.fired.Load())
	chk.True(ben.wakeOutstanding, "the landed grant is an outstanding obligation")

	// The parked unit returns: a bystander evaluation is now otherwise
	// unobstructed, but the outstanding wake reads as pending motion and
	// defers it whole — the grant stays put.
	l.inUse.Add(-1)
	l.mu.Lock()
	_, ok := l.stillness(nil)
	l.mu.Unlock()
	chk.False(ok)
	chk.Equal(uint64(1), ben.account.reserved.Load(), "no bystander moves a granted-and-awaited reservation")
	chk.Equal(int64(1), benAtt.fired.Load(), "and no wake re-fires")

	// The owner forwards the wake it holds: the attempt ran and could not
	// convert. The same section's tail resumes the walk, which serves the
	// front-most unsatisfied demand — the drained head — from the forfeited
	// grant.
	benAtt.last.Forward()
	chk.False(ben.wakeOutstanding, "the forward settles the obligation")
	chk.Equal(uint64(0), ben.account.reserved.Load(), "the forfeited grant becomes patient capital again")
	chk.Equal(uint64(1), head.account.reserved.Load(), "the resumed walk serves the front-most candidate")
	chk.Equal(int64(1), headAtt.fired.Load())
	chk.True(head.wakeOutstanding, "the new landing carries the obligation forward")
}

// TestFundWalk_ArmingRefundsDeafRolledOwner pins the arm as a transition:
// a grant that reaches a deaf owner is rolled onward and rests elsewhere,
// leaving that demand short with no event left to complete it; the owner's
// arm re-evaluates AS ITS OWN ATTENDANCE — the walk serves it, counts the
// completion landed without firing anything (the owner's re-check follows),
// and stops — so even a deaf incoming attendant cannot roll the grant away
// again.
func TestFundWalk_ArmingRefundsDeafRolledOwner(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(2)
	l := &tp.ledger

	// One unit in use holds evaluations off during setup; the other rests
	// in the head's completed reservation, patient. Every owner is deaf, so
	// no grant lands and the walk is a pure function of the queue.
	chk.Equal(2, tp.TryReserve(2))
	l.inUse.Add(1)
	head, headAtt := registerDemand(l, 1)
	headAtt.deaf = true
	head.account.reserved.Add(1)
	deaf := NewDemand() // registered through the Pool: the arm below must find it
	deafAtt := &countingAttendant{deaf: true}
	deaf.attendant = deafAtt
	tp.Register(deaf, accountPool.Get(), 1, 0, 0)
	last, lastAtt := registerDemand(l, 1)
	lastAtt.deaf = true

	// The walk grants the deaf owner from the head; the offer finds it
	// deaf and declines it, and the roll onward takes its grant for the
	// last candidate, which declines the same way. Nothing is outstanding.
	l.mu.Lock()
	landed, _ := l.fundWalk(nil)
	l.mu.Unlock()
	chk.False(landed)
	chk.Equal(int64(1), deafAtt.fired.Load())
	chk.True(deaf.declined, "a deaf completion is a decline")
	chk.Equal(uint64(0), deaf.account.reserved.Load(), "the deaf grant rolled onward")
	chk.Equal(uint64(1), last.account.reserved.Load())
	chk.True(last.declined)
	chk.False(deaf.wakeOutstanding)

	// The parked unit returns: the evaluation serves head — drained short
	// by the first walk and not yet declined — which declines in turn.
	// Every party has now had its one offer.
	l.inUse.Add(-1)
	l.mu.Lock()
	_, ok := l.stillness(nil)
	l.mu.Unlock()
	chk.False(ok)
	chk.True(head.declined)
	chk.Equal(uint64(1), head.account.reserved.Load())
	chk.Equal(uint64(0), deaf.account.reserved.Load())
	chk.Equal(uint64(0), last.account.reserved.Load())

	// The owner arms — a still-deaf attendant, the relay of a queue this
	// owner alone drives. The arm lifts the decline (a fresh attempt) and
	// its own evaluation serves it as its own attendance: funded from the
	// declined last candidate, landed, nothing fired, the walk stopped
	// there.
	relay := &countingAttendant{deaf: true}
	deaf.SetAttendant(relay)
	chk.False(deaf.declined, "re-presentation lifts the decline")
	chk.Equal(uint64(1), deaf.account.reserved.Load(), "the arm's evaluation re-funds the rolled-past owner")
	chk.Zero(relay.fired.Load(), "the arming owner is its own attendance: nothing fires")
	chk.False(deaf.wakeOutstanding, "and nothing is recorded: the owner's re-check is the taker, nobody holds a wake")
	chk.Equal(uint64(0), head.account.reserved.Load(), "funded from the declined head")
	chk.Same(relay, deaf.attendant, "the attendant stands armed for what lands later")
}

// TestOutstandingWake_DeliveryAndDistributeFills pins the other two landing
// sites: a delivery fill that completes a reservation and lands its wake
// leaves the same outstanding obligation the fund walk's grant does, a deaf
// one leaves none, and a registering party's distribute behaves as delivery.
func TestOutstandingWake_DeliveryAndDistributeFills(t *testing.T) {
	chk := require.New(t)

	l, _ := newLedger(1)
	chk.Equal(uint64(1), l.tryReserve(1))
	l.inUse.Add(1)
	d, att := registerDemand(l, 1)
	l.release(1)
	chk.Equal(int64(1), att.fired.Load())
	chk.True(d.wakeOutstanding, "a landed completing delivery is an outstanding obligation")

	l2, _ := newLedger(1)
	chk.Equal(uint64(1), l2.tryReserve(1))
	l2.inUse.Add(1)
	d2, att2 := registerDemand(l2, 1)
	att2.deaf = true
	l2.release(1)
	chk.Equal(int64(1), att2.fired.Load())
	chk.False(d2.wakeOutstanding, "a deaf delivery rolls as ratified — no obligation")

	l3, _ := newLedger(1)
	chk.Equal(uint64(1), l3.tryReserve(1))
	senior, seniorAtt := registerDemand(l3, 1)
	carrier := NewDemand()
	l3.register(carrier, accountPool.Get(), 1, 1, 0)
	chk.Equal(int64(1), seniorAtt.fired.Load(), "the carried balance distributes to the standing shortfall")
	chk.True(senior.wakeOutstanding, "a landed distribute fill is an outstanding obligation")
}

// TestOutstandingWake_RegisterAndResetClear pins the identity hygiene: an
// obligation is settled by its owner within one admission — a fresh
// registration and a recycle both start with no wake owed.
func TestOutstandingWake_RegisterAndResetClear(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(1)

	d, _ := registerDemand(l, 1)
	d.wakeOutstanding = true
	chk.Nil(l.claimRegistered(d), "the claim consumes the wake by retiring the demand")

	l.release(1)
	l.register(d, accountPool.Get(), 1, l.tryReserve(1), 0)
	chk.False(d.wakeOutstanding, "a fresh registration is born with no wake owed")

	d.wakeOutstanding = true
	chk.Nil(l.claimRegistered(d))
	l.release(1)
	d.Reset()
	chk.False(d.wakeOutstanding)
}

// TestFundWalk_RequiresEmptyClaimantQueue pins the walk's entry contract: it
// runs only while the claimant queue is empty (its sole caller is the
// stillness evaluation's demand branch, which a standing front claimant
// preempts), and it asserts as much on entry.
func TestFundWalk_RequiresEmptyClaimantQueue(t *testing.T) {
	chk := require.New(t)
	l, _ := newLedger(2)

	// A registered arrival with a partial draw misses its claim and parks
	// as a claimant carrying its residue.
	chk.Equal(uint64(2), l.tryReserve(2))
	l.inUse.Add(1)
	hc := accountPool.Get()
	dc := NewDemand()
	l.register(dc, hc, 2, 1, 0)
	c := l.claimRegistered(dc)
	chk.NotNil(c)

	registerDemand(l, 1)
	l.mu.Lock()
	chk.Panics(func() { l.fundWalk(nil) }, "the walk must refuse to run past a standing claimant")
	l.mu.Unlock()
}

// TestFundWalk_ForwardPingPongBetweenBlockedPeers pins the rest two peers
// reach at one pool when both are blocked elsewhere: each holds a rank here
// and a rank at some other pool that cannot be served. A landing makes one
// whole; its attempt fails at the other pool; it forwards the wake; the
// forward's evaluation lends its now-patient balance to the other peer's
// shortfall, which lands, whose attempt fails, which forwards — and there
// the walk stops: the first peer is DECLINED (its last grant came back),
// so the unit rests patient with the second, and the pool is at rest with
// no landing pending. Without the decline the unit would oscillate, one
// landing per forward, a busy wait for as long as the other pool stayed
// held. A re-presentation lifts the decline: the first peer's arm
// evaluates as its own attendance and takes the resting unit.
func TestFundWalk_ForwardPingPongBetweenBlockedPeers(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(1)
	l := &tp.ledger

	// The unit is in use; two peers register short behind it.
	chk.Equal(1, tp.TryReserve(1))
	l.inUse.Add(1)
	x := NewDemand()
	xAtt := &countingAttendant{}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 1, 0, 0)
	y := NewDemand()
	yAtt := &countingAttendant{}
	y.attendant = yAtt
	tp.Register(y, accountPool.Get(), 1, 0, 0)

	// The release delivers to the front-most shortfall: x lands.
	tp.Release(1)
	chk.True(x.Satisfied())
	chk.False(y.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load())
	chk.True(x.wakeOutstanding, "landed: pending motion")

	// x's attempt fails at its other pool; x forwards the wake it holds. The
	// forward's evaluation lends x's patient balance to y: y lands, x is
	// declined.
	xAtt.last.Forward()
	chk.False(x.wakeOutstanding)
	chk.True(x.declined)
	chk.False(x.Satisfied(), "the forward's evaluation lent x's balance onward")
	chk.True(y.Satisfied())
	chk.Equal(int64(1), yAtt.fired.Load())
	chk.True(y.wakeOutstanding)

	// y's attempt fails likewise; y forwards. x is declined, so the walk
	// passes it over: the unit rests with y, patient, and nothing lands.
	yAtt.last.Forward()
	chk.False(y.wakeOutstanding)
	chk.True(y.declined)
	chk.True(y.Satisfied(), "the unit rests with y")
	chk.False(x.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load(), "no landing: the pool is at rest")
	chk.Equal(int64(1), yAtt.fired.Load())

	// x re-presents (its other pool freed and re-drove its attempt): the arm
	// lifts x's decline and evaluates as x's own attendance — the walk lends
	// y's resting unit to x, which lands without a wake.
	x.SetAttendant(xAtt)
	chk.False(x.declined)
	chk.True(x.Satisfied(), "the re-presentation takes the resting unit")
	chk.False(y.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load(), "own attendance: nothing fires")
	chk.False(x.wakeOutstanding, "and nothing is recorded: the re-check is the taker")
}

// TestFundOne_DrainsDeclinedPartialAhead pins the gather's reading of a
// short senior: it is passed over while assembling, not while declined.
// Capacity 3; x (w=2) completed, forwarded (declined), then gathered to
// y (w=3) behind it, and refilled by one unit in service order — a declined
// partial standing ahead of a front one unit short. The next evaluation
// must lend that unit to y, whose owner will act; without it both parties
// stand short forever with a free unit between them.
func TestFundOne_DrainsDeclinedPartialAhead(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(3)
	l := &tp.ledger

	// Every unit is out privately; x registers short and two units return.
	chk.Equal(3, tp.TryReserve(3))
	x := NewDemand()
	xAtt := &countingAttendant{}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 2, 0, 0)
	tp.ReleaseReserved(2)
	chk.True(x.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load())

	// x's attempt fails at its other pool: forwarded, declined.
	xAtt.last.Forward()
	chk.True(x.declined)

	// z takes one of x's units and runs: x is now a declined PARTIAL.
	z := NewDemand()
	zAtt := &countingAttendant{}
	z.attendant = zAtt
	tp.Register(z, accountPool.Get(), 1, 0, 0)
	l.ForwardWake()
	chk.True(z.Satisfied())
	chk.Equal(uint64(1), x.account.reserved.Load(), "one of x's units lent to z")
	chk.Nil(tp.ClaimRegistered(z))
	z.Free()

	// y registers; z completes, and delivery serves the presented y first
	// — one unit, one short of y's weight even with x's remainder standing
	// ahead.
	y := NewDemand()
	yAtt := &countingAttendant{}
	y.attendant = yAtt
	tp.Register(y, accountPool.Get(), 2, 0, 0)
	tp.Release(1)

	// The release's own evaluation at rest completes y: delivery gave it
	// the returned unit, and the gather took the declined partial — a
	// short senior is passed over only while assembling, and x is not.
	chk.Equal(uint64(0), x.account.reserved.Load(), "the declined partial drained")
	chk.True(y.Satisfied())
	chk.Equal(int64(1), yAtt.landed.Load(), "y lands")
	chk.True(y.wakeOutstanding)
	chk.True(x.declined, "x stays declined until it re-presents")
	tp.check(t, 1)
}

// TestNotify_DeafCompletionDeclines pins the offer-as-oracle rule: a
// completing fill whose offer finds the armed attendant deaf declines the
// demand — no wake outstanding, the balance lendable — and later
// evaluations pass it over rather than re-offering; each capital
// round-trip through the still-deaf party costs exactly one refused offer.
func TestNotify_DeafCompletionDeclines(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(3)
	l := &tp.ledger

	chk.Equal(3, tp.TryReserve(3))
	x := NewDemand()
	xAtt := &countingAttendant{deaf: true}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 2, 0, 0)
	tp.ReleaseReserved(2)
	chk.True(x.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load(), "the completing fill makes the offer")
	chk.Equal(int64(0), xAtt.landed.Load())
	chk.True(x.declined, "a deaf completion is a decline")
	chk.False(x.wakeOutstanding)

	// Evaluations pass a declined party over: no re-offer.
	l.ForwardWake()
	chk.Equal(int64(1), xAtt.fired.Load(), "no re-offer while declined")

	// A live junior borrows the parked capital and runs.
	z := NewDemand()
	zAtt := &countingAttendant{}
	z.attendant = zAtt
	tp.Register(z, accountPool.Get(), 2, 0, 0)
	l.ForwardWake()
	chk.True(z.Satisfied())
	chk.Equal(uint64(0), x.account.reserved.Load())
	chk.Nil(tp.ClaimRegistered(z))
	z.Free()

	// The junior's release refills x at quiet — one more refused offer.
	tp.Release(2)
	chk.True(x.Satisfied())
	chk.Equal(int64(2), xAtt.fired.Load(), "one refused offer per round-trip")
	chk.Equal(int64(0), xAtt.landed.Load())
	chk.True(x.declined)
	tp.check(t, 1)
}

// TestNotify_LandingClearsDeclined pins declined's second exit: when the
// attendant is live again, the very next completing fill's offer lands and
// converts the demand straight to motion — no owner-side re-presentation.
func TestNotify_LandingClearsDeclined(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(2)
	l := &tp.ledger

	chk.Equal(2, tp.TryReserve(2))
	x := NewDemand()
	xAtt := &countingAttendant{deaf: true}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 1, 0, 0)
	tp.ReleaseReserved(1)
	chk.True(x.declined)

	// The attendant comes back to life; a junior borrows and returns.
	xAtt.deaf = false
	z := NewDemand()
	zAtt := &countingAttendant{}
	z.attendant = zAtt
	tp.Register(z, accountPool.Get(), 1, 0, 0)
	l.ForwardWake()
	chk.True(z.Satisfied())
	chk.Nil(tp.ClaimRegistered(z))
	z.Free()
	tp.Release(1)

	chk.True(x.Satisfied())
	chk.False(x.declined, "a landing is re-attendance")
	chk.True(x.wakeOutstanding, "straight to motion")
	chk.Equal(int64(1), xAtt.landed.Load())
	tp.check(t, 1)
}

// TestDeliver_FillsDeclinedLast pins the delivery tiers: a release serves
// presented shortfalls in seat order before any declined one, however
// senior; declined parties are refilled only at quiet.
func TestDeliver_FillsDeclinedLast(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(2)
	l := &tp.ledger

	chk.Equal(2, tp.TryReserve(2))
	x := NewDemand()
	xAtt := &countingAttendant{deaf: true}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 1, 0, 0)
	tp.ReleaseReserved(1)
	chk.True(x.declined)

	// z borrows x's unit and runs; x is a declined senior, short.
	z := NewDemand()
	zAtt := &countingAttendant{}
	z.attendant = zAtt
	tp.Register(z, accountPool.Get(), 1, 0, 0)
	l.ForwardWake()
	chk.Nil(tp.ClaimRegistered(z))
	z.Free()

	// y registers behind x. z's release serves the presented y, not the
	// senior declined x: x sees no offer at all — the unit was never its.
	y := NewDemand()
	yAtt := &countingAttendant{}
	y.attendant = yAtt
	tp.Register(y, accountPool.Get(), 1, 0, 0)
	offersBefore := xAtt.fired.Load()
	tp.Release(1)
	chk.True(y.Satisfied(), "the presented junior is served first")
	chk.Equal(uint64(0), x.account.reserved.Load(), "the declined senior waits")
	chk.Equal(offersBefore, xAtt.fired.Load(), "no offer to the declined senior: delivery never filled it")

	// At quiet — y gone — the next release refills the declined party.
	chk.Nil(tp.ClaimRegistered(y))
	y.Free()
	tp.Release(1)
	chk.True(x.Satisfied(), "declined is filled last, not never")
	chk.True(x.declined)
	tp.check(t, 1)
}

// TestForward_ShortDemandStaysPresented pins the forward's decline as the
// GRANT's, not the demand's. x is funded whole and its wake lands; before its
// owner's attempt can claim, a returning parked party recalls the unit, so x
// is short again. The owner's attempt then misses, re-presents, and forwards
// the wake it held: x must not come out declined — its owner is attentive and
// there is no standing grant to lend — else the walk skips it and delivery
// serves it last for as long as anyone ahead absorbs refills (the daneel
// still of 2026-09-12, seed 6923660203858).
func TestForward_ShortDemandStaysPresented(t *testing.T) {
	chk := require.New(t)
	tp := newTestPool(1)
	l := &tp.ledger

	// The unit is out privately; x registers short and the unit returns: x
	// is funded whole and its wake lands.
	chk.Equal(1, tp.TryReserve(1))
	x := NewDemand()
	xAtt := &countingAttendant{}
	x.attendant = xAtt
	tp.Register(x, accountPool.Get(), 1, 0, 0)
	tp.ReleaseReserved(1)
	chk.True(x.Satisfied())
	chk.Equal(int64(1), xAtt.fired.Load())
	chk.True(x.wakeOutstanding)

	// A returning parked party claims at the front and recalls x's unit
	// before x's owner attempts: x is short again.
	returner := accountPool.Get()
	cl := tp.ClaimParked(returner, 1, 0)
	chk.NotNil(cl)
	claimed, err := tp.AwaitClaim(cl, nil)
	chk.NoError(err)
	chk.True(claimed, "the recall repays the returner from x's grant")
	chk.False(x.Satisfied())

	// x's owner attempts, misses, re-presents, and forwards the held wake.
	x.SetAttendant(xAtt)
	xAtt.last.Forward()
	chk.False(x.wakeOutstanding, "the forward settles the wake")
	chk.False(x.declined, "a short demand whose owner just re-presented is not declined by the forward")

	// The returner finishes: delivery serves the presented x first.
	tp.Release(1)
	chk.True(x.Satisfied())
	chk.Equal(int64(2), xAtt.fired.Load())
	l.mu.Lock()
	chk.True(x.wakeOutstanding)
	l.mu.Unlock()
	chk.Nil(tp.ClaimRegistered(x), "whole: the claim converts at once")
	tp.Release(1)
	x.Free()
}
