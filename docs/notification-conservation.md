# Notification Propagation

**Status: settled design, 2026-07-19; amended 2026-08-19 through 2026-09-06.**
This document specifies the notification model that the work queues
(`internal/workq`), the rendezvous queues (`internal/rdvq`), and the permit
pools (`internal/permits`) share. It superseded the token-conservation model
settled here on 2026-07-16 (see History), and the amendments recorded below
— directed delivery as the reserved-resource mode's final form, and the
settlement protocol for the conserved completion wake — were each ruled in
conversation and pinned by the tests named under Verification. The
obligations the model imposes are distributed across every wake-handling
site in the codebase, which is also the main reason `workq` and `rdvq` must
never be exposed as public packages: using them correctly requires honoring a
contract the compiler cannot check.

## Why notifications exist at all

Two principles come first, because they scope everything a notification is *not*
responsible for:

1. **Liveness rests on workers arriving, never on a notification.** A worker
   (any goroutine advancing a queue — polling for work and acting on what it
   finds: a user goroutine inside a `Skim` call working its wave's queue, a
   scheduler goroutine, an executor goroutine) must attempt and fail every
   potentially executable work item before it blocks. So a worker that arrives
   for any reason at all sees, on its own, any work that capacity already makes
   executable. Notifications exist **only to unpark a goroutine that is
   otherwise waiting**.

2. **A parked goroutine cannot sleep through executability.** The park protocol
   is register-then-confirm: the goroutine registers its wait *before* its
   final retry or re-check, and only then blocks. A parker may still park just
   after an enabling event — the re-check and the event can interleave — but
   because registration preceded the re-check, the event's delivery finds a
   registered wait, so the parker is guaranteed to wake again promptly.

*Amendment 2026-09-13 — the first principle is scoped to fresh work.* A
worker still attempts every fresh item before it blocks. Postponed work is
different: an item rests there only because a gating resource turned it
away, and it can become runnable only when that resource's state moves — an
event whose delivery reaches the queue's relay. So a sweep that attempted
every postponed item and started none proves the queue idle at the event
epoch (`workq.Accepted.idleEpoch`), and no later pass sweeps postponed work
until the epoch moves. For postponed work, liveness therefore rests on the
guarantee that **every enabling event bumps the holding queue's epoch**
(Registration semantics), not on the sweep re-attempting; a dropped enabling
notification is a liveness bug there, by design (PN, 2026-09-02; the audit
that closed it is in `docs/plan/skim-buffer-fold.md`).

Given these, most notifications are small things: a nudge that ends a park,
carrying nothing, because the state it announces is durable and the woken
party re-derives it. One kind is not small. A permit pool's **completion
wake** — "your reservation is whole" — is minted for one party, and while
that party is being counted on to act, the pool keeps capital idle on its
behalf. That wake is a **value**: exactly one party holds it at any moment,
and the holder settles it by outcome. The rules for the nudge come first;
the settlement protocol for the value is the section after.

## The delivery rule

A **capacity event** is anything that could make postponed or blocked work
executable: a permit released to a pool, a concurrency limit raised, executor
capacity freeing. Each resource owns a
**notification domain**, whose shape depends on whether the resource reserves:

- an **unreserved resource** (executor capacity) owns a general
  `rdvq.Notifier` — a `Listeners` set plus a `Waiters` set;
- a **reserved resource** (a permit pool) owns its two queues — registered
  demands, each carrying its attendant, and claimants, each carrying its
  waiter — and moves the capacity itself under its own mutex. A pool has no
  notifier of its own: no fallback set, no unregistered population to reach.

Delivery is **never gated by consumption**. Whether an event has been
"satisfied" is a global predicate over concurrently changing registrations —
undecidable at any single site — so no recipient's local judgment ("my sweep
started something", "I spawned a worker") may narrow delivery. The only sound
narrowing is a proof by the resource itself, under its own lock, about its own
reservation state — which is exactly what directed delivery below is.

### Reserved resources: directed delivery

A permit pool delivers units, not signals (`docs/plan/directed-delivery.md`,
built at the 2026-08-15 cut). Under `ledger.mu`, released or newly raised
capacity flows in **service order** — claimant queue front to tail, then the
demand queue front to tail — into the reservations standing short, and the
residue goes to the pot. A party's wake fires exactly once, when a fill
completes its reservation (`ledger.fill`). Because every unit is placed under
the mutex with both queues visible, "who can gather" is decided by the
resource's own proof about its own state, never by a recipient's guess. The
consequences for notification:

- **A completion wake is never futile on the reserve side.** The woken retry
  finds its reservation whole unless a drain moved the units after the wake —
  the drain discipline's accepted race, repaid by delivery order with a fresh
  completion wake on each re-completion.
- **A claimant's wake is a plain nudge**: a claimant stands at the run
  boundary, its state is its reservation, and its retry re-derives wholeness
  (`ledger.awaitClaim`). The wake carries the ledger only; forwarding it asks
  the pool for a re-proof and nothing more.
- **A demand's wake is the conserved value** the next section is about. The
  fill offers it to the demand's attendant, and what the offer reports —
  landed, or deaf — is written into the demand's state at once
  (`ledger.notifyCompletion`).
- **Presented parties before declined ones.** The demand pass runs in two
  tiers, seat order within each (`ledger.deliver`): demands whose owners are
  presented, then demands marked declined (defined below). An absent party is
  fed only when nobody live is short, so capital parks at declined holders
  only at quiet and never cycles through them under load. The pot-empty
  invariant — no unit rests in the pot while any shortfall stands, declined
  included — is unchanged.

**Every mutex section ends with an evaluation.** This generalizes the
cascade rule of the 2026-07-19 model (a head retiring or withdrawing was
itself a capacity event). Every transition that can make idle capital
servable — a registration, a claim (hit or miss), a departure, a refusal
commit, a capacity change, a forward, an owner arming its attendant — runs
inside `ledger.mu` and finishes with `ledger.stillness`, whose demand branch
is the **fund walk** (`ledger.fundWalk`): at proven rest (nothing in use, no
wake outstanding, no claimant standing) it walks the demand queue once, front
to tail, completing each coverable shortfall from the queued patient capital
and offering the completion wake; it stops at the first offer that lands.
The walk is bounded (each entry visited at most once) and, on an unchanged
queue, idempotent. A front claimant preempts it: `ledger.recallToFront` drains
every reservation behind the front claimant toward it, deepest first, and
wakes the claimant when whole. Admissions therefore cascade one per section,
each paid for by actual progress, exactly as before — the difference is that
the cascade is now every section's tail rather than a rule about heads.

### Unreserved resources: full delivery

Every capacity event is delivered once, at mint time, to every place in the
domain that could be enabled by it (`rdvq.Notifier.NotifyAll`):

- **Every registered listener is relayed.** A listener is a work queue's proxy:
  its action is to wake **one** parked worker of that queue, because a queue's
  workers are interchangeable — any one of them sweeps the whole queue (with
  the event epoch making this true while a sweep is in progress; see
  Registration semantics). A relay that finds no parked worker declines
  harmlessly (on a spawn-capable queue it spawns a worker as a side effect).
  The walk continues past every listener regardless of what the relay did.
- **Every parked waiter is woken.** Waiters are blocked parties in the
  resource's own waiter set, not interchangeable with each other: all re-check,
  those still blocked re-park (their registration renewed by the park
  protocol).

A set walk fires the domain's valueless wake (`rdvq.Nudge` on the transport's
own channels; the zero `permits.Wake` on the queues the root package
instantiates). After delivery the event is spent: there is no circulating
token, no forwarding obligation, no exhaustion fallback. A domain that
delivered to nobody simply had nobody parked, and principle 1 covers everyone
running.

### Amendment 2026-09-06: the governor is a counted threshold, released by chain

> **Retired 2026-09-09** (`docs/plan/workq-split.md` item G). The governor is
> deleted: the top-level yield, which pumps the wave queue empty before every
> admission, is the wave's sole backpressure, and no unreserved resource with
> a threshold remains. The amendment is kept as the record of the chain
> release ruling.

Ruled with the workq split (`docs/plan/workq-split.md`); built 2026-09-07
(`workq.Governed`). The wave's governor gates top-level
admission on the wave queue's **backlog** (work queued on the wave's own
queue that has not yet run) against a threshold. Its parked waiters are
top-level submitters, each seeking one admission — not interchangeable
workers of one queue, and the rule above was written for those. And the
"satisfied" predicate that is undecidable elsewhere is decidable here: the
gate is one counter against one threshold, and a woken party's re-check is
the very predicate the minter evaluated. So the governor moves to the
reserved side of the table: one admission per released unit.

Delivery: the decrement that crosses back below the threshold wakes **one**
parked submitter. Every exit from the gate after a wake — the party admits,
or leaves on error — wakes one more; a woken party that finds the gate
closed again parks and forwards nothing, ending the chain. Admission is
therefore threshold-exact, one body per check, where a broadcast admitted
every parked submitter at once (the herd the retired gradual-release arm
existed to soften). The chain carries the obligation at the gate, not on
the value: the governor's notification stays the zero value.

The governor keeps no listener set: nothing plants in it (a top-level
dispatch enters the gate only where it can block, so the postpone-with-
registration branch was unreachable and is deleted).

## The settlement protocol: the completion wake is a value

This section records the rulings of 2026-08-19 (the outstanding-wake settle),
08-21 (the value revived), 08-24 (attendance and motion), 08-28 (one
obligation, one holder), 08-29 (the wake names its demand; declined), 08-31
(the offer is the oracle; the gate-ready exit forwards), and 09-01 (per-copy
generations; retirement invalidates). The protocol lives in three layers,
each requiring exactly what it uses: `rdvq.Notification` is the transport's
constraint (`Forward()` — settle unused); `workq.Notification` adds
`Conserved()` (is anyone owed a settle?); `permits.Wake` is the concrete
value — a completion wake names the demand it completed and the registration
generation it was minted at, a claimant wake names the ledger, and the zero
value is the valueless wake. It is a four-word struct copied through channels
unboxed; nothing is pooled and nothing is recycled.

### Why a value

The problem a nudge cannot solve: a pool that has just completed a demand's
reservation is holding capital idle for that demand's owner. If the owner is
coming, moving that capital would be theft (the 2026-08-16 motion premise —
"a satisfied registration is motion"). If the owner is *not* coming, holding
it is a wedge (the 2026-08-19 specimen: a filled reservation whose owner was
captured down-stack, freezing the pool forever). No pool-local predicate
distinguishes the two. The token model tried to make recipients judge; the
07-19 model made delivery unconditional and trusted attendance to mean
"will act". Both failed on the same fact: **attendance is not a promise to
act**. The value dissolves the question. A landed wake is an obligation held
by a specific party; the pool protects the capital exactly while someone
holds the value; the holder settles it by outcome, and the outcome — not any
inspection of the holder — is what moves the capital.

### The offer is the oracle

Every completing fill makes the offer: `ledger.notifyCompletion` fires the
demand's attendant with a fresh `Wake{d, gen}`. There is no attendant
inspection and no liveness oracle. The attendant's report is the only fact:

- **Landed** (`Notify` true): a parked waiter took it, or the relayed queue
  woke a parked worker or holds it for the worker it just spawned. Landing
  writes motion: `wakeOutstanding = true` and `declined = false`. A landing
  is re-attendance — whatever verdict stood before, an attempt is now
  coming.
- **Deaf** (`Notify` false on an armed attendant): nobody is engaged to take
  it. The wake dies with the report — no copy is kept anywhere — and the
  demand is marked **declined**: its owner is not coming until it
  re-presents. (Registration itself is unaffected: the seat is kept.)
- **Cycling** (attendant nil): the owner's goroutine is between attempts —
  running its gate loop, or an inline one-shot try whose re-presentation is
  its own attendance. Not a landing, not a decline: the balance stays
  patient and the owner's next re-check reads it.
- **Self** (`d == self`): the evaluating goroutine is the demand's own owner
  — arming, registering, or forwarding — and its re-check follows this very
  section. Landed by construction, fires nothing, records nothing: nobody
  holds a value for it, and the re-check-to-claim window is the unprotected
  driving window below.

A false report never forwards: the pool holds its mutex and its walk *is* the
live evaluation, so the responsibility stays at the source, whose verdict is
the decline.

### The obligation and the motion premise

`Demand.wakeOutstanding` is the demand's whole attendance record, one bit
(the three-state taxonomy of the 08-24 conversation collapsed to it on
08-25). A satisfied entry with a wake outstanding is **in motion**: an
attempt is imminent, so `ledger.stillness` defers — no fund walk, no
consult, no bystander evaluation can move its reservation. A satisfied entry
without one is **patient capital**: the drain discipline may borrow it,
repaid by delivery order with a fresh completion wake, whether its owner is
parked, pumping some other work, or driving toward its claim right now.

That last case is deliberate (the 08-24 ruling's second amendment): the
window between an owner's own re-check and its claim is unprotected. A claim
that finds its reservation drained falls to the contended tier — the claimant
queue, where `recallToFront` repays it at the front of service order. Motion
protection is exclusively wake-backed; the trade is more lending liquidity
for bounded claim-miss churn. The claim gate is the backstop, and it is why
the whole protocol can tolerate every honest "not coming" verdict.

### One obligation, one holder

A landed completion wake is held by exactly one party at every instant, and
the only settle is `Forward` (or the conversion the wake asked for). The
holders, and where each settles:

| holder | consumes (the attempt converted) | forwards (it did not) |
|---|---|---|
| a parked gate owner (`blockAcquire`, root) | never at the gate — see the gate-ready exit below | before every re-park; on a refusal or walk-away; **at the gate-ready exit** |
| a claimant's park (`ledger.awaitClaim`) | the conversion (`finishClaim`) | before every re-park; on a refusal |
| a work queue's driver (`workq.controller`) | the start of the work the wake **announced** | the announced work's postpone, at once; any *other* work's start, before its body runs; the park-commit after the retry sweep; the drive's teardown (`Reset`) |
| the work queue itself (`accepted.heldWakes`) | — | the next driver's park-commit, after the sweep that was their attempt; the queue's `Reset` |
| the transport (`rdvq.Waiter.Finish`, `Waiters.WaitFunc`'s orphan drain) | — | a delivery that landed in a wait the owner had already left |

**The consume taxonomy** (ruled 08-31): a wake is consumed only where the
announced attempt *converted* — the announced work's start, the claim
retiring the seat, and the self landing (where no value exists). Every other
holder ends its attempt unconverted and forwards. Forwards are bounded by
landings (one settle per value, no amplification), and duplicates are
harmless (below).

The gate-ready exit is the case that makes the rule visible. `blockAcquire`'s
loop guard can find the reservation whole while a wake it received in the
park window is still in hand. Consuming it there would leave
`wakeOutstanding` asserting a holder that no longer exists — the pool frozen
on a claim that may be ranks away and, for a pumping owner, arbitrarily
deep. So the exit forwards: the bit clears, the demand stands declined
through the driving window (drainable, as the amendment ranks it), and the
claim gate backstops it exactly as it backstops every other driving window
(`TestBlockAcquire_GateReadyForwardsHeldWake`).

**The announced work** (`workq.Announced`, ruled 08-29): a driver's held wake
names the demand it completed, and only the work owning that demand can
convert it. So the announced work's start consumes; its postpone forwards at
once, not at the park (the sweep may start other work first); and a stranger's
start forwards before the body runs — after the requeue, so the source's
resumed evaluation sees every item back in the postponed queue. The old rule
(any postponed start consumes) settled wakes by a stranger's start and left
their demands in motion forever (traced 2026-08-29). The driver snapshots the
answer before the work executes (`controller.currentAnnounced`): a started
work may hand itself off and be recycled while the driver is still returning.

### Forward is a request for a re-proof

`Wake.Forward` is not a token passed to the next waiter. For a completion
wake it re-takes the minting pool's mutex, checks the generation, clears the
demand's outstanding bit, marks the demand **declined**, and runs the
standard evaluation tail — the pool re-proves, under its own lock, what its
capital should do now. For a claimant wake it runs the tail alone. The token
model's post-mortem holds: no recipient narrows delivery; the source's
predicate terminates the walk.

**Declined** (`Demand.declined`, ruled 08-29 and 08-31) is the settle's
verdict made durable: the owner is out of the allocation game until it
re-presents, seat kept. The fund walk and the consult pass a declined demand
over; its balance — whole or partial — is patient capital any junior may
borrow (`fundOne` drains a declined senior's partial, since a declined party
is not assembling; 08-30); delivery fills it last. It exits by
re-presentation (`SetAttendant`, registration strength) or by a landing.
Without it, two peers at one pool, each blocked at some other pool, hand a
unit back and forth — a landing, a failed attempt, a forward, the forward's
walk lending the now-patient unit to the peer, another landing — a busy wait
for as long as the other pool stays held
(`TestFundWalk_ForwardPingPongBetweenBlockedPeers`).

Why the miss is not routed anywhere else (08-31): the wave queue is the
wave's backpressure ledger and the encoding of the eligibility invariant
(work of wave W is ineligible on any goroutine inside a W handler and on
every non-W driver), so a per-goroutine queue or a hand-off to the scheduler
would let a top-level producer queue unbounded permit-waiting chains; and
blocking in a drain-side handler would capture the goroutine instead of the
queue. The cost accepted is one refused offer per capital round-trip through
a still-deaf party — a valid attempt, and the standing probe that converts
the demand back to motion the moment its attendant is live again.

### Per-copy generations; retirement invalidates

A wake carries the registration generation it was minted at, per copy.
`Demand.gen` is bumped under the pool mutex at registration **and at every
retirement** (the claim's removal, departure, the refusal commit), and
`Forward` compares before touching any owner-side field. So a copy still in
flight when its seat ends — held by a driver mid-sweep, drained late from an
abandoned wait — is inert the moment the seat ends, and a copy from a past
registration can never decline a live one. The earlier shared, re-minted
struct aliased in-flight copies to the newest generation and let a stale
forward decline a live registration (the R1 race the full `-race` gate found
on 2026-08-31); per-copy generations make "a stale wake is inert" true per
copy, and there is nothing to recycle, so a duplicate forward is a
generation-checked no-op.

### Held wakes and the spawn arm

`workq.Accepted.wakeOrSpawn` is the queue's relay. It offers the wake to a
parked worker; on a miss, what happens depends on whether the queue mints
workers:

- **Spawn-capable queue** (scheduler, executor): the conserved wake is kept
  in `accepted.heldWakes` and a worker is spawned. Reported **landed** — the
  spawnee's sweep is the attendance and it now holds the wake, forwarding it
  at its park-commit if the sweep did not convert. Every landing has a
  holder: an inbox, or the held-wake queue.
- **Wave queue** (no spawn; the user's own goroutines drive it): no copy is
  kept. Reported **not landed**, and the source declines. Keeping a copy
  here double-booked the wake — held *and* not landed — and piled tens of
  thousands of dead copies on a captured pump (traced 2026-08-31).

The epoch (Registration semantics) is bumped before the offer either way, so
a driver already mid-sweep re-sweeps instead of parking past the event.

## Registration semantics

- **Registration is durable.** A short arrival registers and stands until its
  claim retires it (or a departure or refusal does) — claim-only retirement,
  `docs/plan/directed-delivery.md`. No attempt withdraws a demand; nothing
  postponed is ever unregistered, so a pool has no unregistered population
  to reach and needs no fallback notifier.
- **Registered demands carry their attendant.** The attendant is the owner's
  wake target: the parked owner's `rdvq.Waiter`, or the `rdvq.Listener` of
  the queue holding its postponed work. It is **owner-written**
  (`Demand.SetAttendant`, before the final re-check that precedes parking —
  the race-closing order of every park) and cleared only by recycling
  (`Demand.Reset`). An armed attendant is live for the whole registration and
  answers each offer honestly — landing or deaf. Nil means the owner is
  cycling. There is no "stale attendant": a stash surviving into a later
  registration costs one generation-guarded spurious wake.
- **Arming is a transition.** `SetAttendant` on a registered demand runs as a
  mutex section with the evaluation tail (08-25/27): a grant that reached
  this demand while it had no attendant did not land — it was rolled onward
  or rests as patient capital — and the moment the owner becomes attentive is
  the first moment a fresh evaluation can serve it. The evaluation knows the
  arming demand as its own (self): a completion it produces is observed by
  the re-check that follows, so it fires nothing and rolls nothing away. The
  arm is also a fresh attempt, so it lifts a standing decline.
- **Attendance bounds nothing but the offer.** The 2026-07-19 rule read "a
  demand may stand registered only while something attends it", and its
  planted-relay arm assumed a relay landing meant a worker would act. Neither
  holds. Registration is durable regardless of attendance, and attendance
  promises only that an offer can be made — whether it *lands* is the
  offer's report, per offer. A relay is backed by an engaged goroutine only
  on a spawn-capable queue; on a wave queue it lands only if a worker is
  parked. A waiter is engaged only while its owner is at its select. The
  next section states what a landing may therefore assert.
- **The park is the block.** A gate owner's wait is in flight only inside
  `rdvq.Waiter.WaitFunc` (register → confirm → select → finish), which the
  block-and-help pump places immediately before its select and finishes
  immediately after (08-27, restoring the 2026-06-25 reference shape). While
  a helped work item runs, no wait is in flight and the owner is deaf — the
  truth, since no goroutine is engaged to take a wake. The confirm
  (`heldPermit.blockConfirm`) arms the waiter as attendant and re-checks, so
  a wake that lands after the confirm wakes the select and one that landed
  before it is caught by the re-check.
- **Queue-interest listeners cover postponed work gated on an unreserved
  resource.** A queue holding work postponed on executor capacity
  keeps a listener planted with that resource's notifier (`ex.Listener.AddTo`)
  — a coarse per-queue interest bit, planted before the postponing attempt's
  final re-check, so an event interleaving with the postpone cannot fall
  into silence.
- **Listeners are one-shot.** A walk pops every listener it relays; the queue
  re-plants at its next retry. The gap between a pop and the re-plant is
  covered by the pillars: the woken (or spawned, or next-arriving) worker
  attempts everything before parking, and its final pass re-plants before its
  last re-check.
- **A sweep observes every event of its queue.** Workers of one queue are not
  interchangeable while one of them sweeps: the sweep holds its items out of
  the postponed queue, so a relayed event may wake a peer whose retry finds
  nothing, or be held with no worker parked, while the sweeper's own attempts
  all predate it. The queue keeps an event epoch — a counter every event
  that can make postponed work runnable advances (`workq.Accepted.epoch`):
  a relayed wake, a postpone from outside a drive, and a requeue that
  returns work the pass did not prove idle (below). A fresh acceptance is
  not one — fresh work is attempted by every pass, and one accepted during
  a pass is found by the park's confirm under its registration. A worker
  reads the epoch before its sweep pops the first item and compares at
  park-commit; a change means an event arrived during the sweep, and the
  worker sweeps once more instead of parking, keeping any held wakes for
  that sweep, which is their attempt. This is what makes the previous
  bullet true as written: the final re-check re-derives queue content,
  which cannot reflect a capacity event at another resource, so the epoch
  makes relayed events part of what the re-check observes.
- **A postponed item is re-attempted only after an event.** A sweep that
  attempted every postponed item and started none, with the epoch unmoved
  since it began, records that epoch as the queue's idle proof
  (`workq.Accepted.idleEpoch`, at park-commit or at the end of a poll);
  a pass begun while the epoch still stands there skips the postponed
  queue and attempts fresh work only. The proof is what makes the pump's
  polling cheap: a wave's yield polls its queue before every submit, and
  a gated skim backlog no longer costs a full re-attempt per poll. Two
  requeues return items the pass did not prove idle, and each bumps the
  epoch: one the park's confirm found Ready (it now rests in postponed,
  where only a bump makes a pass look), and one held across an event — a
  peer that swept while the item was held found nothing and may have
  proven the queue idle at that event's epoch, so the item's return is
  announced again. Every conserved wake arrival bumped the epoch, so a
  sweep that holds a wake is never one the proof skips.
- **Waiter registrations are park-scoped**, renewed by each park confirm.

## Attendance and motion

The principle behind the protocol (PN, 2026-08-24): **a landing may assert
motion only as strongly as the attendance behind it promises an engaged
goroutine.**

- Relay attendance on a spawn-capable queue is backed by an elastic pool: a
  woken or spawned worker's sweep is guaranteed, so landed means motion at
  once.
- Waiter attendance is backed by one specific goroutine, and is honest only
  while that goroutine is engaged at its select. A blocking top-level gate
  pumps its wave while it waits (`blockAndHelp`), and a pumped work item —
  a skim handler — may nest arbitrarily: a subjob's drain, a nested top-level
  submit, another gate. For the whole of that nesting the outer owner is not
  engaged; a wake landing on its waiter then would be a landing on a lying
  attendance, and the pool would hold capital for a party that cannot come
  until the very work it is holding the capital from completes (the
  2026-08-19 wedge). The park-is-the-block placement makes the waiter deaf
  exactly then, so the fill's offer reports deaf, the demand declines, and
  the capital lends toward the nested park that needs it.
- A wave queue's relay is backed by nobody in particular. The wave's
  workers are its user's goroutines: a `Skim` caller, or a `Submit` caller
  relieving backpressure by running skim handlers inline (`waveImpl.yield`).
  Every one of them may be captured below its own pump, and the queue cannot
  mint another. So a wave-queue relay lands only on a parked worker, and a
  miss is a decline.

Nesting is covered without special machinery: the whole capture depth lives
inside one helped work item of the outermost pump, and every level's park
follows the same protocol.

## Spawning

Liveness rests on workers arriving. Spawn signals therefore ride the
work-supply path — excess fresh work wakes a parked worker or spawns one — and
a relay on a spawn-capable queue that finds no parked worker spawns one,
holding the conserved wake for it. A spawn never substitutes for delivery and
never stops a walk: it supplies a worker, it does not consume an event. Wave
queues cannot spawn; their attendance contract is the abandonment rule — a
wave queue holds only skim work, and a wave nobody is pumping admits no new
work (every top-level admission pumps its runnable backlog empty first), so
nothing on it can await the user's return — and, for completion wakes, the
decline: a gated skim item postponed on a wave queue arms that queue's relay
as its demand's attendant, and an offer that finds no pump parked is refused
and the demand declined, re-presented by the next sweep.

## Bounds

- **Reserved resources**: one offer per completing fill; a landed offer is
  followed by exactly one settle. A fund walk makes at most one offer per
  unsatisfied, non-declined entry and stops at the first landing; with every
  owner deaf, successive evaluations decline each party once — the capital
  migrating to the next completable candidate each time — and then rest
  (`TestFundWalk_AllDeafDeclinesEachOnce`). A declined party costs one refused
  offer per capital round-trip through it while its owner is away.
- **Unreserved resources**: one wake per queue with a registered listener plus
  one wake per parked waiter. Each wake costs one retry sweep or one re-check.
- **Retry sweep size** stays small because postponed work has strict priority
  over accepting new work, so postponement is self-limiting. Measured
  2026-08-29 (`workq.Stats`, six zero-delay sim passes): sweeps driven by a
  named completion wake were ~2% of all sweeps; the epoch's re-sweeps were
  ~12% of sweeps in one counted pass. Whether a named sweep should attempt
  only the named work (selectivity) is an open measurement question, not a
  liveness one.

FIFO admission order (arrival-order reservation, stamp order for joint
admissions) is unchanged by this model and is specified in
`decisions/weighted-acquisition.md`.

## Rejected alternatives

- **Token conservation** (mint → forward → consume-or-forward → exhaustion
  fallback, with probe-on-consumption): the predecessor model, settled
  2026-07-16, superseded 2026-07-19. See History.
- **Addressed delivery as a universal mechanism** (each waiting demand carries
  its own notifier and the resource routes every capacity event to the head
  demand's). Twice attempted on the `combiner` branch, twice the root of
  traced deadlocks: the deaf addressee, patched with auxiliary machinery
  (suspension flags, displacement walks, spawn-on-wake guarantees). Directed
  delivery is the honest resurrection of the idea for reserved resources
  only: the pool moves units under its own lock, so a fill is never futile,
  and the deaf addressee is no longer patched around but *named* — the offer
  reports it, the demand declines, and the capital lends elsewhere.
- **Attendant inspection or a liveness oracle** (the pool deciding whether an
  owner is coming by looking at its attendant, its goroutine, or a mark):
  rejected 08-31 for the offer itself. Every such oracle re-creates the
  recipient-judgment class; the offer's report is the only fact the pool may
  write.
- **Routing a deaf wave-queue miss elsewhere** (to the scheduler, or a
  per-goroutine queue): rejected 08-31 — it breaks the wave queue's role as
  the backpressure ledger and the eligibility invariant (above).
- **Skipping declined demands in delivery entirely** (instead of filling them
  last): rejected 08-31 — filled-last keeps the pot-empty invariant, the
  anchor, and the release fast path exactly as ruled, and costs nothing under
  load.
- **Whole-set or below-prefix forwarding at a gate miss** (settle every rank's
  wake when one rank misses): rejected 08-28 — an attempt settles the one
  wake that woke it; other ranks' wakes are held by whoever received them
  and settled there.
- **Re-offering the held wake at every start, or forwarding it at every
  start** (instead of the announced-work rule): the first roughly doubles
  sweep load (one extra delivery and full postponed sweep per wake-driven
  start); the second declines the starter's own demand before its
  run-boundary claim and lets the tail lend its reservation away (08-29).
- **The missed-notification balance** (`conservation-rework.md` §Amendment,
  2026-07-26; a counter, later a queue of values, on `rdvq.Waiters`
  recording misses for the next parker): retired 08-28. The transport keeps
  nothing; a work queue that mints workers holds its own misses, and a queue
  that does not lets the source decline. Storing misses in the rendezvous
  was "too cute" — it hosted a domain concept in the transport and, on a
  wave queue, kept copies nobody would ever take.
- **The suspended-demand state** (2026-08-16: an owner-set bit marking a
  demand "temporarily not in effect", cleared by resume): collapsed 08-25.
  Under the wake-as-value protocol every writer kept landed ⇒ attended, so
  the bit was write-only; `wakeOutstanding` alone carries motion.
- **Per-unit minting for weighted events**: weights are unbounded; directed
  delivery fills reservations directly, so the question no longer arises.
- **Full-herd broadcast** (wake every parked worker of every queue): a queue's
  workers are interchangeable, so waking more than one per queue buys nothing
  but contention. Reserved for genuinely global condition changes (shutdown,
  the unlimited/unknown-headroom flip such as `SetMaxConcurrency(-1)`). Also
  rejected 08-25 as the cure for the sweep-occlusion window, in favor of the
  epoch (as was a per-relay credit, which the trace showed order-fragile).

## History

### The token-conservation model

The 2026-07-16 model treated each capacity event as minting one conserved
token, propagated hop by hop until a "productive consumption" (a postponed item
starting), with death only at domain exhaustion into a terminal fallback, plus
a probe-on-consumption debt added 2026-07-19. Building it out produced three
traced deadlocks on the `combiner` branch, each a different site exercising the
same flaw — a local judgment terminating propagation the rest of the domain
still needed:

1. **Unattended registration** — a one-shot admission miss left a demand
   standing head with no listener, waiter, or cycling worker attending it.
2. **Cross-resource consumption stranding** — a pool's final token was consumed
   by starting an item postponed on *queue space*; the pool's parked head
   claimant, reachable only by the walk the consumption terminated, slept
   forever. Patched by probe-on-consumption; the patch treated a symptom.
3. **Spawn-claims-consumption** — a queue listener with no parked worker
   spawned one and reported the token consumed; the pool's parked head
   claimant, next in the very walk the claim terminated, slept forever.

The baseline (`6b4750c`) itself carried a latent form of the same flaw: its
notifier attached the re-circulating forward only to listener deliveries, so a
waiter delivery was a terminal sink. Under unconditional delivery the entire
class is structurally impossible: no recipient can terminate a walk, because
the walk owes every registrant delivery before it ends.

### From mode-directed nudges to the settled value

The 2026-07-19 model kept the nudge and directed it: head-of-line reservation
made non-head delivery provably futile, so a capacity event woke the head's
attendant and nothing else, with a fallback listener set for the unregistered
and an attendance rule to guarantee a hearing head. Directed delivery
(settled 07-26, built at the 08-15 cut) replaced the nudge-to-the-head with
the units themselves; durable registration removed the unregistered
population and the fallback set with it.

What remained was the question a nudge cannot answer — is the party the pool
holds capital for coming? The 08-16 motion premise said a satisfied
registration always is; a traced pool frozen behind a captured owner (08-19)
said sometimes not. The suspended-demand bit tried to let the owner say so
in advance and was found write-only. The wake became a value again on 08-19
(the eee5322 lineage: the old controller held its received wake across its
whole retry sweep and forwarded it iff nothing postponed executed), first as
a pool-side bit, then (08-21) as a value on the wire carrying its source, then
(08-28) as one obligation with one holder and one settle. Each later ruling
closed a traced hang by removing a place where a judgment other than the
offer's report or the holder's outcome had crept in: an unattended
completion counted as landed (08-28), a bystander's start consumed a named
wake (08-29), a deaf fill's copy was kept on a queue nobody drove (08-31),
the gate-ready exit destroyed the value it should have returned (08-31), and
a shared re-minted wake let stale copies impersonate live ones (09-01). With
the last of these the full-configuration `-race` simulation gate — carried
as an unbound obligation since 2026-08-16 — passed (12 batches at 400
checks, one at 2000, two in full mode, zero failures).

The 2026-07-19 covering argument for one-shot listeners assumed every
postponed item is visible to whichever worker a relay wakes. It is not: a
worker's sweep holds its items in a private buffer, and a traced hang
(2026-08-21) had the capacity event delivered in full to a peer that could
not see the item, while the holding worker's attempt had already run. The
event epoch (Registration semantics) made the assumption true rather than
adding a delivery rule.

## Verification

The checkable claims, each pinned by a test that was shown red with its site
reverted:

- The offer is the oracle — a deaf completion declines and keeps no copy; a
  landing clears a standing decline; delivery fills declined parties last
  (`TestNotify_DeafCompletionDeclines`, `TestNotify_LandingClearsDeclined`,
  `TestDeliver_FillsDeclinedLast`, `internal/permits`).
- The fund walk stops at the first landing, rolls past deaf owners,
  declines each deaf party once and then rests, and re-serves a deaf-rolled
  owner when it arms (`TestFundWalk_FrontMostFirst`,
  `TestFundWalk_RollsPastDeafOwners`, `TestFundWalk_AllDeafDeclinesEachOnce`,
  `TestFundWalk_ArmingRefundsDeafRolledOwner`); a declined senior's partial
  is drainable (`TestFundOne_DrainsDeclinedPartialAhead`); the ping-pong
  between blocked peers ends in a decline
  (`TestFundWalk_ForwardPingPongBetweenBlockedPeers`).
- The motion premise — a landed entry behind the anchor is motion, a
  never-landed one is drainable; a bystander defers until the owner forwards
  (`TestLedger_WakeLandedEntryBehindAnchorIsMotion`,
  `TestLedger_SatisfiedEntryBehindAnchorIsDrainable`,
  `TestOutstandingWake_BystanderDefersUntilForward`).
- The announced-work rule — the announced start consumes, a stranger's start
  forwards, the announced postpone forwards at once, the park-commit forwards
  the unused wake exactly once, and an event during a sweep re-sweeps
  (`TestController_ConsumesWakeOnAnnouncedStart`,
  `TestController_ForwardsWakeOnStrangerStart`,
  `TestController_ForwardsWakeAtAnnouncedPostpone`,
  `TestController_ForwardsUnusedWakeBeforeRepark`,
  `TestController_ResweepsOnEventDuringSweep`, `internal/workq`); a wave-queue
  miss keeps no copy (`TestWakeOrSpawn_WaveQueueMissKeepsNoCopy`).
- The idle proof — a poll skips a proven-idle postponed item and retries it
  after an event, postponed before fresh; a Ready decline and an
  epoch-moved decline re-sweep without announcing; a release of items held
  across an event, from a drive or at a poll's end, is announced (`TestAccepted_TryExecuteOne_ProcessesPostponed`,
  `TestAccepted_TryExecuteOne_PostponedRetriedBeforeFresh`,
  `TestController_ResweepsAfterReadyDecline`,
  `TestController_EndingDriveAnnouncesOwedSweep`,
  `TestController_StartAfterDeclineKeepsOwedSweep`,
  `TestController_AnnouncesReleasedItemsHeldAcrossEvent`,
  `TestAccepted_TryExecuteOne_AnnouncesItemsHeldAcrossEvent`,
  `internal/workq`).
- The transport settles orphans — a late delivery into an abandoned wait is
  forwarded, never dropped (`TestWaiter_FinishDrainForwards`,
  `TestWaiters_AbandonedDeliveryForwards`, `internal/rdvq`).
- The gate-ready exit forwards; a claim miss converts the admission's higher
  ranks before parking (`TestBlockAcquire_GateReadyForwardsHeldWake`,
  `TestClaimMiss_ConvertsRanksAbove`, root).
- The sequential model (`TestPermitsModel`, `internal/permits`) holds the
  conservation, pot-empty, anchor, and front-loaded-shape invariants across
  park/return/claim/depart/deafen/forward operations, with landings counted
  separately from offers.
- The concurrent gate: `TestBySimulation` under `-race`, at the full
  configuration, in large batches (DEVELOPMENT.md). A standing satisfied
  demand with a wake outstanding whose holder no longer exists — the state
  every traced still of this arc shared — is a bug by definition, and the
  temporary conservation probe (`ledger.conservationProbe`, trace-gated)
  reports each pool's checked-out/reserved/in-use at every section tail for
  reading one off a capture.
