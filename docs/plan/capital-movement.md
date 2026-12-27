# Capital movement: who may receive, who may lend

Status: partly built (ec98443), then changed by `order-entitlement.md`. Try pumps that wait for
permits are not built (`TODO.md`, Q7).

*Draft 2026-10-09, settled with PN point by point through 2026-10-11, from the
one-processor livelock investigation (WORKING_NOTES.md, "LIVELOCK AT ONE
PROCESSOR 10-03" onward). Built on the combiner branch after 0f4b725. This
note revisits four settled rulings and says why for each.*

## The problem

At one processor the simulation hangs in a busy loop that the control
(1ad45fe) shares: a pool's walk funds a waiting item, the offer finds its
owner deaf, the item is declined and the units go to the next door, the next
item is deaf too, and the first item's owner re-presents and takes the units
back. No body runs and no capacity arrives, yet every step counts as an event,
so the cycle never ends. Every probe that added signalling around this cycle
(queue clocks, held declines, availability, landing on refusal) moved the
cycle somewhere else. The cycle is capital moving between waiting holders who
cannot convert.

## The concepts

**New information** is capacity that was not already reserved by a waiting
holder: a release, a capacity raise, a departing holder's units. Moving
capital between waiting holders is never new information.

**Presence** is whether a demand's owner will come back to it without a
further event. The pool must be *told* presence, not infer it from one deaf
offer, which only says nobody took that offer at that instant and cannot tell
"between attempts" from "captured".

**Direction.** Capital moving toward the front of the demand queue (from a
junior to a senior) cannot cycle. Capital moving backward (from a senior to a
junior) can, unless the senior's owner is known absent.

## The rulings this revisits

1. **The 08-16 head-only fund** (WORKING_NOTES.md:6395-6422) made rotation
   inexpressible: the only beneficiary was the front-most unsatisfied demand.
   Its weakness was a head whose owner is away, which holds everyone behind.
2. **Amendment 2** of the capture design (WORKING_NOTES.md:5484-5492) made a
   satisfied demand in its driving window drainable, "more lending liquidity,
   bounded churn". The churn this investigation traced is not bounded.
3. **ed78e21 (08-27)** collapsed the *suspended* bit, so every satisfied
   demand became drainable whatever its owner's state, and turned the fund
   into a walk that "knocks on the next door when a wake lands deaf". That
   door-to-door step is the first livelock's step.
4. **08-29..08-31 (7fa1cb4, fb36042, 713b35c)** made a declined demand's
   balance lendable and fed it last; one flag covers both an absent owner and
   a present owner that cannot use its grant.

## The rules

1. **Beneficiary.** Every active reassignment — the fund walk and the gather
   of partials toward the front shortfall (discount.go) — funds the head (the
   front-most unsatisfied demand that is not declined, by the offer marker
   below), or the
   evaluating owner itself (`self`), and passes beyond the head only if the
   head's owner is known absent. The claimant recall moves capital to the
   front of service and needs no exception.
2. **Sources.** A walk may drain juniors behind its beneficiary (toward the
   front), and seniors ahead only if their owner is known absent
   (simplified PN 10-10: a present owner's capital never moves backward, so
   consistent stamps give every contested pair one senior that can always
   complete from its juniors). A present senior — assembling, in motion, or in
   its driving window — is never drained. This reverses amendment 2.
3. **Absence is told**, and the pool reads it lazily through the demand's
   attendant (`Absent()`), with no list and no push:
   - a wave-queue item is absent while its queue is not responsive: no
     session on the queue (`workq.Session`) is outside a body. Every pump
     that waits does so in a session: `Skim`, `SkimAll`, block-and-help,
     and a try pump (`TrySkim`, `TrySkimAll`, `yield`) that finds a value
     waiting for permits. A session that opens closes only after a body
     runs in it, after no unskimmed value is left, or when its ctx ends, so
     every change of the queue's responsiveness that makes an owner present
     again either follows progress or comes from an outside event. The
     item's attendant reads it through the queue's relay
     (`workq.Relay.Responsive`);
   - a block-and-help owner is absent while its own session executes a
     helped body (`workq.Session.Responsive`): its wake goes to its own
     waiter, which no other session can take;
   - an item relayed to a queue with a spawner is never absent: a spawner
     never makes a delivery wait for a body to end;
   - the evaluating owner (`self`) is present whatever its attendant says,
     except when it arms an attendant that says it is absent (PN 2026-12-24):
     its attempt then ends with no further evaluation, so this one must
     already count it as absent.

   A change of presence in **either** direction is new information: becoming
   absent makes the owner's capital lendable, becoming present makes it a
   beneficiary again. Each change runs an evaluation at the pools concerned:
   a wave queue's changes of responsiveness (its count of ready sessions
   leaving or reaching zero) at the pools its items armed ranks at (a
   per-queue set of pools, bounded by the pools in use, not a list of items);
   a block-and-help owner's session, at each edge of a helped body, at its
   own ranks' pools.

   *Amended 2026-10-17 (PN):* rule 3 in the terms of workq's sessions and
   responsiveness (R1, S1 and B3 of the ec98443 clean-up). The away bracket
   closes when the helped body returns, not when its drive ends.

   *Amended 2026-10-18 (PN):* try pumps wait in a session for the permits
   of values that exist (see Open); the earlier text ("try pumps run in
   none, so every change of the queue's responsiveness involves a body")
   was literally false, since `Session.Begin` and `End` change
   responsiveness with no body. Not yet built.
4. **A deaf offer to a present owner changes nothing**: the capital stays, the
   walk stops, and the owner's own re-check takes it — the cycling-owner rule
   (docs/notification-conservation.md:240-243) extended to every present
   owner. The deaf decline is deleted.
5. **No forward decline** (deleted PN 10-10). A probe keyed a decline to the
   pool where an attempt missed; with backward moves only from absent owners
   a waiting whole rank is never a beneficiary and never lendable, so the
   mark had nothing left to do, and its lendability drove a rotation
   (traced: two items each whole at one pool, re-keying on every miss).
**The offer marker.** An offer (cover resting in borrowable, made to a
   party past the front) that its owner cannot use comes back by forward.
   Without a mark the next evaluation would offer the same party again, its
   owner would forward again, and so on — no capital moves, but a wake and
   an attempt per turn with no new information. So a forwarded offer marks
   its party, keyed to its own pool's epoch: while the mark stands the party
   is second tier, is not offered again, and is not funded by another
   party's evaluation (its own re-presentation, as `self`, still is); new
   capacity at that pool ends it. One word plus the pool.
6. **When the walk runs** is unchanged: at rest, nothing in use, so no release
   is coming. The blanket premise "every standing satisfied entry's owner has
   stopped being its attendance" (discount.go:114-124) is replaced by the
   per-demand checks of rules 1 to 5.

## Every path that moves capital

Inventory of internal/permits at 1ad45fe (2026-10-10), and the rule each
path is held to. "Backward" means from a party earlier in service order to a
later one.

| Path | Moves | Rule |
|---|---|---|
| `fundWalk` (ledger.go:850) | reassignment to demands front to tail | rule 1 (head or `self`, past absent heads only); a present head ends the walk |
| stillness gather (discount.go:137) | partial reassignment to the front shortfall | rule 1, same as the walk |
| `fundOne` (ledger.go:888) | borrowable, then every junior, then seniors | rule 2: seniors only if their owner is known absent (at 1ad45fe: satisfied or declined) — the only party-to-party backward move |
| `deliver`/`fill` (ledger.go:425) | new capacity (release, sweep, settle) in service order | no reassignment; second tier = declined (the offer marker) and absent parties, fed only when no present party is short |
| `serve` (ledger.go:531) | borrowable to parties past the front, as offers | borrowable is unowned new capacity: no backward move; a deaf offer places, and the placed party is lendable only under rule 2 |
| `distribute`/`give` (ledger.go:1017) | a registering party's balance to parties ahead | forward only: no change |
| `recallToFront` (ledger.go:766) | every demand and later claimant to the front claimant | forward in service order: no change |
| `settle` (claim.go:418) | a departing holder's units, re-delivered | new capacity: ticks the pool's epoch, then `deliver` |
| `notifyCompletion` (ledger.go:968) | — | rule 4: a deaf report declines nothing |
| claim draws (`takeBorrowable`, `drawBorrowable`, `gateClaim`) | borrowable or reserved into use | no reassignment: no change |

Service order has two tiers (PN 10-10): present parties first, then
second-tier parties — declined by the offer marker, or owner known absent — fed only when
no present party is short. `deliver`, `eachParty` (and through it `serve`,
`measure`, the anchor), `within` and `retreat` all use these two tiers; `self`
is always first tier. The walk, the gather and `fundOne` apply rules 1 and 2
directly.

## Why it cannot cycle

Capital returns to a holder without new capacity only by moving backward away
from it and toward the front back to it. A backward move needs the holder's
owner known absent; returning needs it present again. So each turn needs a
change of presence, and every change of a session's responsiveness involves
a body executing — progress. A party the offer marker declines is not
offered again, nor funded by another party's evaluation, until new capacity
at its own pool.

## Evidence

- The one-processor repro (plan 0x1fbee620a4110a36, zerodelay,noprocs,
  GOMAXPROCS=1) hangs on every control run and passes on every run of the
  change.
- A seeded TestBySimulation -race batch of 56 per tree (24 full, 12 zerodelay,
  8 allprocs, 12 oversubscription runs): change 56/56, control 54/56, both
  control hangs the livelock this note removes.
- The final tree's gate: change green throughout; control one allprocs hang.

## Try pumps and the progress guarantee

*Settled with PN 2026-10-18; not yet built.* A gated skim value makes
eventual progress, and its producer is balanced against it, whenever its
wave is pumped:

- **Every pump** (`Skim`, `SkimAll`, block-and-help, `TrySkim`,
  `TrySkimAll`, `yield`) that finds a value waiting for permits waits for
  them in a session. The items are then present, first tier, and senior to
  new outside demands, so the pump gets capital against any competition,
  including competition from other pools that share the limiter. A
  top-level submit's `yield` returns only when no value is left unskimmed,
  so a top-level producer runs as fast as its skims get permits.
- **A task or funnel body's work submit** parks while its wave has more
  than 1 unskimmed value, counted across its pool (the pool's waves share
  one consumer). Its in-flight work then finishes, and the next pump runs
  the values.

A value is unskimmed from its accept onto its queue until its handler
starts. Between pumps a try pump's items stay absent and lendable
(rule 3): a skim handler runs only while its producer is inside a framework
call, so between pumps they cannot be served, and no capital is reserved for
them.

Outside the guarantee: a pump bounded by a ctx or deadline that has passed;
a skim handler that loops submitting work (documented: a handler is a
consumer); a top-level goroutine that waits outside the framework on its own
pool's tasks (documented: a deadlock the user can cause).

## Open

- A decline that goes stale lazily changes service order without updating the
  ledger's boundary or published floor until the next evaluation.
