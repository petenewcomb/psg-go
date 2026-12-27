# Notification Propagation

Status: built. The current model.

**Status when written: settled design, 2026-07-19; amended 2026-08-19 through 2026-09-15.**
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

*Amendment 2026-09-13, restated 2026-09-15 — the first principle is scoped
to fresh work.* A worker still attempts every fresh item before it blocks. An
item a gating resource turned away is different: it can become runnable only
when that resource's state moves, so it does not go back to its queue. It
rests at the resource, registered, and the resource's completion wake
carries the item back to the queue's relay, whose taker attempts that item
and nothing else (`docs/plan/hints.md`). For such an item, liveness rests on
the delivery reaching a party bound to attempt it, never on a sweep; a
dropped delivery is a liveness bug there, by design (PN, 2026-09-02). The
sweep, and the event epoch that once made skipping it sound, are retired.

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

- an **unreserved resource** (executor capacity) refuses nothing and so
  owns no domain: an admitted body that misses the executor's rendezvous is
  pushed onto the executor's own backlog as counted demand, and an executor
  comes for it (`docs/plan/hints.md`, "the executor is a backlog", built
  2026-09-13). Until then it owned a general `rdvq.Notifier`, a `Listeners`
  set plus a `Waiters` set, whose delivery rule is kept below as a record;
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
  fill offers it to the demand's attendant; a landing is written into the
  demand's state at once (its outstanding wake), and a deaf report writes
  nothing (`ledger.notifyCompletion`; `docs/plan/capital-movement.md`,
  rule 4).
- **Present parties before second-tier ones.** The demand pass runs in two
  tiers, seat order within each (`ledger.deliver`): demands whose owners are
  present, then the second tier — demands the offer marker declined (defined
  below), or whose owner is known absent (`docs/plan/capital-movement.md`,
  rule 3). A second-tier party is fed only when no present party is short, so
  capital parks there only at quiet and never cycles through it under load.
  The pot-empty invariant — no unit rests in the pot while any shortfall
  stands, second tier included — is unchanged.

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

> **Retired 2026-09-13** (`docs/plan/hints.md`, build step 1). No unreserved
> resource refuses any longer — the executor is a backlog — so nothing
> plants a listener and `rdvq.Notifier`/`Listeners` are deleted. The rule
> is kept as the record of how a resource that cannot prove anything about
> its own reservations must deliver.

Every capacity event is delivered once, at mint time, to every place in the
domain that could be enabled by it (`rdvq.Notifier.NotifyAll`):

- **Every registered listener is relayed.** A listener is a work queue's proxy:
  its action is to wake **one** parked worker of that queue, because a queue's
  workers are interchangeable — any one of them sweeps the whole queue (with
  the event epoch making this true while a sweep is in progress; see
  Registration semantics). A relay that finds no parked worker reports not
  landed, harmlessly (on a spawn-capable queue it spawns a worker as a side effect).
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
  writes motion: `wakeOutstanding = true`. A landing is re-attendance —
  whatever verdict stood before, an attempt is now coming.
- **Deaf** (`Notify` false on an armed attendant): nobody is engaged to take
  it. The wake dies with the report — no copy is kept anywhere — and the
  report changes nothing: the capital stays, a present owner's own re-check
  takes it, and an absent owner's balance is lendable
  (`docs/plan/capital-movement.md`, rules 2 to 4). The seat is kept.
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
live evaluation, so the responsibility stays at the source. Its walk stops at
a present owner and passes only an absent one (`docs/plan/capital-movement.md`,
rules 1 and 4).

### The obligation and the motion premise

`Demand.wakeOutstanding` is the demand's whole attendance record, one bit
(the three-state taxonomy of the 08-24 conversation collapsed to it on
08-25). A satisfied entry with a wake outstanding is **in motion**: an
attempt is imminent, so `ledger.stillness` defers — no fund walk, no
consult, no bystander evaluation can move its reservation. A satisfied entry
without one is **patient capital**: the drain discipline may borrow it for a
party ahead of it, repaid by delivery order with a fresh completion wake, and
for a party behind it only while its owner is known absent
(`docs/plan/capital-movement.md`, rule 2).

*Amended 2026-10-17 (PN):* the 08-24 ruling's second amendment left the
window between an owner's own re-check and its claim unprotected, so a
present owner's balance was drainable there, "more lending liquidity for
bounded claim-miss churn". Rule 2 reversed it on 2026-10-11: the churn was
not bounded (the one-processor livelock). A present owner in its driving
window is never drained backward. A claim that finds its reservation drained
still falls to the contended tier — the claimant queue, where
`recallToFront` repays it at the front of service order — and the claim gate
stays the backstop.

### One obligation, one holder

A landed completion wake is held by exactly one party at every instant, and
the only settle is `Forward` (or the conversion the wake asked for). The
holders, and where each settles:

| holder | consumes (the attempt converted) | forwards (it did not) |
|---|---|---|
| a parked gate owner (`blockAcquire`, root) | never at the gate — see the gate-ready exit below | before every re-park; on a refusal or walk-away; **at the gate-ready exit** |
| a claimant's park (`ledger.awaitClaim`) | the conversion (`finishClaim`) | before every re-park; on a refusal |
| a work queue's driver (`workq.controller`) | the start of the item the wake **carries** | the carried item's decline, after the item let go of its delivery; an errored attempt (the resource already retired the demand: inert) |
| the work queue itself (`accepted.heldWakes`) | — | the queue's `Reset` only: a held wake is taken by the worker it spawned |
| the transport (`rdvq.Waiter`, `rdvq.Waiters`) | — | never: a delivery that lands as its owner withdraws is received late (`WaitFunc`), and the owner settles it as any received wake (Held wakes, below) |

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
deep. So the exit forwards: the bit clears, and through the driving window
the owner is present, so its capital does not move backward
(`docs/plan/capital-movement.md`, rule 2, which reverses the amendment that
made it drainable); the claim gate backstops it exactly as it backstops
every other driving window (`TestBlockAcquire_GateReadyForwardsHeldWake`).

**The carried item** (`Item` of `workq.Notification`, ruled 08-29 as the
announced work, delivered 2026-09-15): a driver's held wake carries the item whose demand it
completed, and the driver attempts that item before anything else, as the
delivery's owner. Its start consumes; its decline forwards at once, after the
item has let go of the delivery at its attendant. No stranger ever holds the
wake across its own start: the delivered attempt is the first thing a pass
does. The old rule (any postponed start consumes) settled wakes by a
stranger's start and left their demands in motion forever (traced
2026-08-29); the rule between (the announced work, identified by its demand
among a sweep's items) went with the sweep.

### Forward is a request for a re-proof

`Wake.Forward` is not a token passed to the next waiter. For a completion
wake it re-takes the minting pool's mutex, checks the generation, clears the
demand's outstanding bit, and runs the standard evaluation tail — the pool
re-proves, under its own lock, what its capital should do now. A forwarded
*offer* recorded no bit: it declines its party instead (below). For a
claimant wake it runs the tail alone. The token
model's post-mortem holds: no recipient narrows delivery; the source's
predicate terminates the walk.

**Declined** (`Demand.declinedAt`) is the offer marker
(`docs/plan/capital-movement.md`): an offer — cover resting in borrowable,
made to a party past the front — that its owner forwards marks its party,
keyed to its own pool's capacity epoch. While the mark stands the party is
second tier, is not offered again, and is not funded by another party's
evaluation (its own re-presentation, as self, still is); new capacity at
that pool ends it. Without it the next evaluation would offer the same party
again and its owner would forward again: a wake and an attempt per turn with
no new information.

*Amended 2026-10-17 (PN):* the decline of 08-29 and 08-31 — a deaf report or
a forwarded completion wake took the owner out of the allocation game, its
balance lendable to any junior — was replaced on 2026-10-11 (ec98443) by
told absence (`docs/plan/capital-movement.md`, rules 2 to 4): it let capital
cycle between waiting holders that could not convert. The ping-pong it
prevented, between two peers at one pool each blocked at some other pool,
cannot start now, because a present owner's capital never moves backward
(`TestFundWalk_PresentPeersDoNotPingPong`).

Why the miss is not routed anywhere else (08-31): the wave queue is the
wave's backpressure ledger and the encoding of the eligibility invariant
(work of wave W is ineligible on any goroutine inside a W handler and on
every non-W driver), so a per-goroutine queue or a hand-off to the scheduler
would let a top-level producer queue unbounded permit-waiting chains; and
blocking in a drain-side handler would capture the goroutine instead of the
queue. The cost accepted: while no session of the wave queue is outside a
body, its items' owners are absent and their capital is lendable
(`docs/plan/capital-movement.md`, rule 3).

### Per-copy generations; retirement invalidates

A wake carries the registration generation it was minted at, per copy.
`Demand.gen` is bumped under the pool mutex at registration **and at every
retirement** (the claim's removal, departure, the refusal commit), and
`Forward` compares before touching any owner-side field. So a copy still in
flight when its seat ends — held by a driver mid-sweep, drained late from an
abandoned wait — is inert the moment the seat ends, and a copy from a past
registration can never settle a live one. The earlier shared, re-minted
struct aliased in-flight copies to the newest generation and let a stale
forward decline a live registration (the R1 race the full `-race` gate found
on 2026-08-31); per-copy generations make "a stale wake is inert" true per
copy, and there is nothing to recycle, so a duplicate forward is a
generation-checked no-op.

### Held wakes and the spawn arm

`workq.Accepted.deliver` is the listener of the queue's relay
(`workq.Relay`). It offers the wake to a parked worker; on a miss, what
happens depends on whether the queue mints workers (`Accepted.keep`):

- **Spawn-capable queue** (the scheduler): the conserved wake is kept in
  `accepted.heldWakes` as one unit of counted unmet demand on the pool, and
  the worker that comes for it takes it and attempts the item it carries.
  Reported **landed** — a worker is bound to come, and the balance the wake
  announces stays protected until that attempt. Every landing has a holder:
  an inbox, or the held-wake queue. (A nudge instead of counted demand was
  the hole gate13 found, 2026-09-13: the pool can refuse a nudge while a
  departing worker holds its single spawn slot.)
- **Wave queue** (no spawn; the user's own goroutines drive it, any of which
  may be captured for an unbounded time): no copy of the wake is kept.
  Reported **not landed**, which changes nothing at the source
  (`docs/plan/capital-movement.md`, rule 4). Keeping a copy here
  double-booked the wake — held *and* not landed — and piled tens of
  thousands of dead copies on a captured pump (traced 2026-08-31). The
  **bare item** is kept instead, on the queue's `postponed` queue, owed one
  attempt by the next pass, which attempts it as the delivery's owner; the
  item's attendant keeps its count held meanwhile, so the item is kept at
  most once (ruled 2026-09-14).

A delivery that lands in a registration as its worker withdraws it — the
park's confirm found something else to attempt, or the park ended — is
**received late**: the transport hands it to the worker (`WaitFunc`), which
holds it and attempts its item first in its next pass. A park that ended
in an error ending its advance with no further pass delivers it to the queue
again, exactly as its resource's delivery (`Accepted.deliver`): another
parked worker takes it, else the queue keeps it as a miss and the worker
forwards the wake where the keep does not land it. Forwarding it, as the
transport did until 2026-09-15, lost the item the wake carried (traced,
seed 3180625191); from 2026-09-15 the waiter set handed it to an owner's
orphan handler, which kept it as a miss; from 2026-09-27 it is received
late (PN); from 2026-10-17 the leaving worker delivers it again, because a
keep with no wake left a worker already parked on the queue asleep beside
the postponed item (traced, plan 0x806896e774e5fea3; PN).

## Registration semantics

- **Registration is durable.** A short arrival registers and stands until its
  claim retires it (or a departure or refusal does) — claim-only retirement,
  `docs/plan/directed-delivery.md`. No attempt withdraws a demand; nothing
  postponed is ever unregistered, so a pool has no unregistered population
  to reach and needs no fallback notifier.
- **Registered demands carry their attendant.** The attendant is the owner's
  wake target: the parked owner's `rdvq.Waiter`, or the admission's own
  attendant (the root package's `hintAttendant`, one per admission on the
  head handle, shared by every rank), which wraps the pool's wake with the
  item beside it and relays it through its queue's relay (`workq.Relay`),
  and tells the owner absent while that queue is not responsive.
  It is **owner-written**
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
  the re-check that follows, so it fires nothing and rolls nothing away.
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
  truth, since no goroutine is engaged to take a wake — and its session, in a
  body, tells it absent (`docs/plan/capital-movement.md`, rule 3). The confirm
  (`heldPermit.blockConfirm`) arms the waiter as attendant and re-checks, so
  a wake that lands after the confirm wakes the select and one that landed
  before it is caught by the re-check.
- **A refused item is delivered, never swept** (2026-09-13 through 09-15,
  `docs/plan/hints.md`). The item stays registered at the resource that
  refused it and rests nowhere else; the queue that would have swept it
  holds only fresh work and what the resource delivers. So workers of one
  queue are interchangeable again — no sweep holds items out of anyone's
  sight — and the queue keeps no event epoch and no idle proof, which
  existed to make a sweep observe events it could not see. One attempt at a
  time runs under one delivery: the admission's attendant counts attempts
  (a signed `atomic.Int32`) — an offer that finds nobody attempting wins
  and relays; any other offer is refused — a deaf report, which changes
  nothing at the pool — and the attempt in flight decrements at its decline
  and re-attempts while the result is nonzero, one re-attempt per refused
  offer. A boolean flag cleared at the decline stranded a rank that filled
  after the attempt had re-checked it (ruled 2026-09-14).
- **A nested dispatch registers from the dispatcher's goroutine.** Its
  one-shot try (`workq.Registering`) arms the scheduler's relay and, on a
  miss, leaves the item resting at the pool; nothing is postponed and no
  door exists for it (ruled 2026-09-15).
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
  exactly then, and the owner's session, executing the helped body, tells
  it absent, so its capital lends toward the nested park that needs it
  (`docs/plan/capital-movement.md`, rules 2 and 3).
- A wave queue's relay is backed by nobody in particular. The wave's
  workers are its user's goroutines: a `Skim` caller, or a `Submit` caller
  relieving backpressure by running skim handlers inline (`waveImpl.yield`).
  Every one of them may be captured below its own pump, and the queue cannot
  mint another. So a wave-queue relay lands only on a parked worker. A miss
  is a deaf report: it changes nothing while a session of the queue is
  outside a body, and while none is, the item's owner is absent
  (`docs/plan/capital-movement.md`, rules 3 and 4).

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
postponed item: a gated skim item postponed on a wave queue arms that
queue's relay as its demand's attendant, and an offer that finds no pump
parked is refused, which changes nothing at the pool; the bare item waits on
the wave queue's postponed queue and the next pass attempts it as the
delivery's owner, which re-presents it.

## Bounds

- **Reserved resources**: one offer per completing fill; a landed offer is
  followed by exactly one settle. A fund walk funds the head (or self) and
  passes beyond it only when the head's owner is known absent; a deaf offer
  to a present head stops it with nothing moved, so with every owner present
  the pool rests (`TestFundWalk_DeafPresentHeadKeepsCapital`). A forwarded
  offer marks its party until new capacity at its pool, so a party forwards
  at most one offer per capacity epoch.
- **Unreserved resources**: one wake per queue with a registered listener plus
  one wake per parked waiter. Each wake costs one retry sweep or one re-check.
- **Attempts per start.** A delivered attempt is not speculative — the
  resource said the item is ready — so the wasted attempts that remain are
  the joint-admission ones: a fill at one rank while another rank stands
  short, and a rank refused during an attempt (one re-attempt each). The
  postpone-reason census (`docs/plan/hints.md`, 2026-09-13) measured the
  sweep it replaced at ~2 attempts per start on the biased families, 11–15%
  of them announced attempts that still declined; the re-run against the
  delivered form is a step 4 obligation.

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
  reports it. Since 2026-10-11 the capital then stays with a present owner
  and lends only from one known absent (`docs/plan/capital-movement.md`).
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
- **The postponed list as the queue's own re-presentation** (every gate
  miss requeued; every pass sweeps it; the epoch and idle proof to make the
  sweep sound and cheap): retired 2026-09-15 by hints. The list existed to
  find an item whose resource had moved; the resource's own wake now
  carries the item. What survives under the name `postponed` on a wave's
  queue holds only a refused delivery's bare item, owed one attempt.
- **The missed-notification balance** (`conservation-rework.md` §Amendment,
  2026-07-26; a counter, later a queue of values, on `rdvq.Waiters`
  recording misses for the next parker): retired 08-28. The transport keeps
  nothing; a work queue that mints workers holds its own misses, and a queue
  that does not reports the miss to the source. Storing misses in the rendezvous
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
event epoch made the assumption true rather than adding a delivery rule,
and the idle proof (2026-09-13) then made the sweep skippable while the
epoch stood.

### From the sweep to the delivered item

The epoch answered "did an event happen while I could not see the item"; the
question it could not answer was "which item", so every relayed wake still
bought a sweep of the whole postponed list (~2 attempts per start on the
biased families, the 2026-09-13 census). Hints (`docs/plan/hints.md`,
ruled 2026-09-13, built in three steps through 2026-09-15) let the resource
answer it: the wake carries the item, the taker attempts that item alone,
and the list is gone. Three rulings at the build each closed a way the item
could be lost once it rode only on the wake: the attendant's attempt
counter, for a rank that fills after an attempt re-checked it (09-14); the
bare item kept on a wave's queue when no driver is parked to take the
delivery, since a captured pump makes "landed" a lie there (09-14); and the
orphaned delivery kept by the queue rather than forwarded by the transport
(09-15, traced). The executor stopped refusing first (step 1): an admitted
body is a backlog entry, not a hint.

## Verification

The checkable claims, each pinned by a test that was shown red with its site
reverted:

- The offer's report — a deaf offer changes nothing and keeps no copy; a
  forwarded offer declines its party; delivery fills absent parties last
  (`TestNotify_DeafOfferChangesNothing`,
  `TestLedger_ForwardedOfferDeclinesItsParty`, `TestDeliver_FillsAbsentLast`,
  `internal/permits`).
- The fund walk serves the front-most demand, passes only absent heads, and
  stops at a deaf present head with the capital kept
  (`TestFundWalk_FrontMostFirst`, `TestFundWalk_RollsPastAbsentHeads`,
  `TestFundWalk_DeafPresentHeadKeepsCapital`); a present senior never lends
  backward and an absent senior's partial does
  (`TestFundWalk_PresentSeniorDoesNotLend`,
  `TestFundOne_DrainsAbsentPartialAhead`); an arming owner is funded as self
  (`TestFundWalk_ArmingFundsOwnerFromJuniors`); two blocked present peers
  rest instead of ping-ponging (`TestFundWalk_PresentPeersDoNotPingPong`).
- The motion premise — a landed entry behind the anchor is motion, a
  never-landed one is drainable; a bystander defers until the owner forwards
  (`TestLedger_WakeLandedEntryBehindAnchorIsMotion`,
  `TestLedger_SatisfiedEntryBehindAnchorIsDrainable`,
  `TestOutstandingWake_BystanderDefersUntilForward`).
- The carried item — the delivered start consumes, the delivered decline
  forwards exactly once after the attempt, the delivered item is attempted
  before fresh work, a declined item is not re-attempted by the queue, and
  a missed delivery is held as counted demand on a spawning queue and
  postponed as a bare item (no copy of the wake) on a wave's queue
  (`TestController_DeliveredStartConsumesWake`,
  `TestController_DeliveredDeclineForwardsWake`,
  `TestAccepted_DeliveredWorkAttemptedBeforeFresh`,
  `TestAccepted_DeclinedWorkRestsAtItsResource`,
  `TestAccepted_MissedDeliveryOnSpawningQueueIsHeldAsDemand`,
  `TestAccepted_HeldWakeForwardedOnDeliveredDecline`,
  `TestAccepted_RefusedDeliveryPostponesItem`,
  `TestScheduler_DeliveryBringsUpWorker`, `internal/workq`).
- A late delivery is received, never dropped or settled by the transport
  (`TestWaiter_LateDeliveryIsReceived`, `TestWaiters_LateDeliveryIsReceived`,
  `internal/rdvq`); the worker attempts it, and a leaving worker delivers it
  to the queue again, where another parked worker takes it or the queue
  keeps it as a miss (`TestAccepted_LateDeliveryIsAttempted`,
  `TestAccepted_LateDeliveryOnLeavingReachesParkedWorker`,
  `TestAccepted_LateDeliveryOnLeavingIsKept`, `internal/workq`).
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
