# Borrowable capital: the pot stays open behind the head

Status: built (4d8ffd2, 197c80d, 03427f9), then changed by `order-entitlement.md`. Removal of the
anchor and the claimant count is not ruled (`TODO.md`, Q11).

*Draft 2026-09-16, from PN's proposal in conversation the same day; the
five questions ruled the same day and folded in. Not built. The
reference design is `directed-delivery.md` (the money model this amends)
and `pot-at-park.md` (the invariant it keeps); the settlement protocol for
the completion wake (`../notification-conservation.md`) is untouched.*

## The problem

Directed delivery closes the permit pool's lock-free fast path whenever any
shortfall stands: **the pot is nonempty only when no shortfall exists in
either queue** (`directed-delivery.md` §Spill and the anchor, the
pot-empty invariant). Every release then delivers under `ledger.mu` into
the front-most shortfall, and a returning parked body — a claimant, once
its reclaim misses — is repaid by delivery order from later releases.

Under a workload that runs at capacity this never reopens. The hints step 4
tail-latency campaign (`.claude/bench-2026-09-16/`) found the
MultiLimiter subwave cells bimodal on an 88-core server, and a sampler on
both trees (`WORKING_NOTES.md` 2026-09-16) showed two modes present in
the control as well as the change:

| per 100 ms | guarded mode | fast mode |
|---|---|---|
| private draws | ~0–100 | ~30k |
| registrations | ~1.5k | 0 |
| park-bracket claims, all missing | ~3k | 0 |
| claimant waits | ~3k | 0 |
| guarded releases | ~4.7k | 0 |

The executor ramp empties the pot once; one dispatch registers; from then
on every released unit is delivered to a registered demand or a claimant,
never back to the pot, so every returning parker misses its reclaim and
waits in the claimant tier, and the pool cannot leave the mode until no
party waits at all — which, at capacity, is never. The trap is a
hysteresis in the settled design, older than hints; hints made it easier
to enter. Throughput in the trap is a tenth of the fast mode's.

## The concept

Units the workload still needs but no party can be completed with are
**borrowable**: an atomic count beside the pot, distinct from it, drawn
lock-free by any claimant, and only the release that would complete the
head takes the lock. The pot is the resource's free capacity, what new
arrivals draw; borrowable is capital checked out of the resource and held
by the framework for parties that will come back for it — parked bodies,
a joint set's converted ranks, declined reservations, and released units
while a head stands. The head's outstanding need is published in one
atomic, the **sentinel**; a release compares borrowable plus its own units
against it and enters the mutex only when the comparison says the head is
whole.

The invariant that replaces pot-empty: **no unit rests borrowable while it
could complete the head.** Below the head's need borrowable is open to
every claimant.

## Vocabulary

- **borrowable** — an atomic count of units checked out of the resource
  and committed to no party: what the workload still needs, held by the
  framework. Fed by parks, conversions, declines, and releases made while
  a head stands; drawn lock-free by claimants; drained under the lock into
  the head's reservation when a release completes it. Distinct from the
  **pot**, the resource's free capacity, which only new arrivals draw and
  which borrowable is flushed to when no head remains (ruled 2026-09-16,
  Q5).
- **head** — the party the sentinel names: the front claimant when a
  claimant stands, else the front demand. Nil when neither queue holds a
  shortfall.
- **sentinel** — the head's outstanding need, an atomic the ledger writes
  under its mutex whenever the head or its need changes; zero for no head.
  It is the barrier gate and the release guard in one word.
- **overtake** — an atomic count of the units that may still barge past
  the head before a release must serve it: the resource's checked-out
  units less the head's weight when the party became head, decremented by
  every unit a party outside the covered prefix draws from borrowable
  (ruled 2026-12-09; it was every unit a release deposits, 2026-09-18). A
  head with overtake above zero is **barged**; at or below zero it is
  **overtaken**.
- **still / stillness** — the ledger's proof that a shortfall is
  unservable from anything inside the system (`discount.go`). Consolidated
  term: the records' "at rest", "proven rest", and "rest-time" all mean
  this and are replaced by "still", "proven still", and "at stillness"
  (ruled 2026-09-16; `heldPermit.rest`, the joint set's other ranks, and a
  queue's "rest state" at Reset are other concepts and keep their names).

## The rules

### Who draws from the pot

- **A claimant draws lock-free from borrowable**, whether or not a head
  stands, and from the pot when borrowable is short and no head stands.
  A returning parked body is a claimant from the moment it returns: it
  draws its weight, and only if borrowable is short does it register as a
  claimant in the queue, which makes it the head and moves the sentinel to
  its need. Claimants already outrank demands (`directed-delivery.md`
  §The delivery order), so the open count changes nothing in the order and
  only removes the mutex from the common case.
- **A new arrival draws from the pot, lock-free, only when no head
  stands** — the barrier gate as today, now a sentinel load instead of the
  anchor's. With a head standing it registers behind it. Letting arrivals
  draw borrowable would starve a weighted head behind a stream of singles,
  the 09-11 starvation class; the pot itself is dry while a head stands,
  since the head registered because it was.
- **The head is completed under the lock**, by the release whose units,
  with borrowable, cover the sentinel. Nobody else delivers.

*Ruled 2026-09-16 (Q1): borrowers are claimants, lock-free, and the head,
under the lock. Nobody else.*

### The release

A release of `w` units runs a lock-free loop:

1. Read the sentinel `need` and the borrowable count `b`.
2. If `need == 0`: release `w` to the pot (the resource's own release) and
   return — nobody in the workload is waiting.
3. If `b + w < need`, or the head is barged: add `w` to borrowable with
   one CAS. A barged head covered by the deposit is woken by the section
   that follows (the bound, above); otherwise return — no lock, no
   delivery.
4. Otherwise draw `need − w` from borrowable with one CAS. On failure (a
   concurrent claimant's draw or another release moved it), loop.
5. Holding `need` units, take the mutex. Re-read the head and its need
   under the lock. If the head is the same party and `need` covers it,
   deliver the units into its reservation, set the sentinel to the next
   head's need, fire the head's attendant, and unlock. If no head remains,
   flush borrowable to the pot in the same section.
6. If the head is gone or now needs more than is held (a claimant arrived
   and became the head, a departure, a refusal), unlock, return the held
   units to borrowable, and loop.

*Ruled 2026-09-16 (Q4): the failure arm returns the held units to
borrowable before retrying.* It costs a second CAS and can never lose a
unit; carrying them into the retry would leave units in a releaser's hands
across an unlock, invisible to a concurrent claimant's draw. A loop that
returns and retries is bounded by the number of head changes during it.

The flush in step 5 is this draft's inference from "borrowable is what the
workload still needs": once no party waits, nothing in the workload needs
the residue, and new arrivals draw only the pot. It runs under the lock at
the sentinel's transition to zero, so no claimant can be mid-draw against
a count that is moving to the resource. To be confirmed at the build
walk-through.

### The bound: a barged head, then handoff

*Ruled 2026-09-18.* The probe run of step 1 (below, "Result of the
step-1 probe run") showed that head-first delivery is itself the burst
window: a unit handed to a parked head sits in its reservation for a
scheduling delay while a parker that could have run on it registers
behind, and in a closed loop of workers the queue's length is then a
zero-drift random walk. The pool therefore switches discipline on a
bound, as Go's mutex does between its normal and starvation modes, with
the bound derived from the resource rather than a constant.

- **The bound is one turnover of the other units.** When a party becomes
  head, the units that may legitimately be out beside its own share are
  the resource's checked-out units less the head's weight, and under pure
  FIFO the head would be served by the time each of them had come back
  once. That number is the head's allowance; each unit a party outside
  the covered prefix draws from borrowable spends one of it (ruled
  2026-12-09: actual bargings are counted, not releases — a release
  nobody takes passes nobody, and the guarantee is that nobody passes the
  head more than its allowance). A head that needs
  the whole resource gets zero and is never barged. Checked-out units are
  the resource's to report (`HoldableResource.CheckedOut`): the ledger
  cannot count them, because whole private reservations are invisible to
  it and are most of what is out during a burst, and a resource that takes
  units back keeps what is out in some form already.
- **A barged head is woken, not delivered to.** While the allowance
  lasts a release deposits and never delivers. When the deposit covers the
  head the release runs an ordinary section, whose tail (`publish`) offers
  the head the ledger's wake instead of delivering — a wake naming the
  ledger, not the demand: no completion is owed, its forward is the
  ledger's re-evaluation, and it records nothing on the demand. The head
  takes the capital itself, **looking first and drawing in its claim**:
  its gate re-check (`Demand.Claimable`) reports gate-ready when the
  reservation is whole or the ledger has offered this demand the cover
  and borrowable still holds its shortfall, and the claim's own section
  draws. A claim that finds a parker took the capital first waits in the
  claimant tier, as a drained claim does, still head with what remains of
  its allowance. **The look is the head's alone** (ruled 2026-09-18): an
  atomic on the ledger names the offered demand, and the claim's draw
  checks head identity under the mutex, so a demand registered behind the
  head cannot take the capital in its re-check — that would be arrivals
  drawing borrowable. Claimants and returning parked bodies draw as
  ruled. Nothing rests unlooked at, and no unit sits in a reservation
  across a wake latency. One offer per cover: the sections that follow do
  not offer again until the cover is broken and restored (a repeated
  offer to an attendant with an attempt in flight would make that attempt
  re-present once per offer, a storm measured at seven offers per head).
  **A cover whose offer does not land is delivered in the same section**
  (ruled 2026-09-18): no party will come for it on its own, so resting it
  only starves the head. The allowance is untouched — it counts units
  that passed the head, and a refused offer is not one — so the next cover
  is offered afresh and decided on its own report. (The first form zeroed
  the allowance to reach the delivery branch, which wrote "a turnover has
  gone by" when none had.) A wave queue with no driver parked
  refuses the relay and postpones the item with the attendant's count
  held, the census's refusal path; measured on the trap cell, such heads
  were served only by handoff after a turnover while arrivals registered
  twenty times faster, a window worse than the control's.
- **An overtaken head is served head-first**, exactly as step 1 delivers:
  the release whose units with borrowable cover it enters the mutex and
  completes it.
- **The head's identity is its account**, so a demand whose claim misses
  into the claimant tier keeps its allowance as the claimant it becomes.

In a burst that ends, the queue drains at the barging rate and can only
shrink, since a parker served from a deposit never joins it. Under
sustained overload nobody starves (2026-12-09): a draw from borrowable
by a party outside the covered prefix — a returning parked body, or a
claimant at its finish that is neither the head nor offered — spends the
head's allowance; every other draw is the head's own or a covered party's,
in service order, and passes nobody — except the fund walk's draw for the
evaluating owner past an uncoverable present head, which runs only at rest
with nothing in use (docs/plan/capital-movement.md, rule 1) and is not
counted. So the head is passed by at most one
turnover of the other units, and then the next release that covers it
delivers. A release nobody takes passes nobody: the head is offered its
cover and takes it itself, and a cover whose offer does not land is
delivered.

### What the head waits for

A demand head assembles nothing while it waits: its reservation is empty
until one release completes it whole. A claimant head likewise. The
partial balances of `directed-delivery.md` — front-loaded assembly, the
anchor as spill target and drain entry point — do not exist. Every
reservation is whole from the moment it exists.

Consequence for a weighted demand head: while any claimant stands, the
pot's units go to claimants, and the demand head's need is met only
between claimants. Today the head's partial accumulates between claimant
recalls; under the sentinel nothing accumulates for it. A steady stream of
returning parkers can therefore hold a heavy demand at zero for as long as
the stream lasts.

*Ruled 2026-09-16 (Q2): accepted.* A claimant is at the run boundary and
already holds everything else it needs; a demand has not started. The
pool prefers finishing over starting, which is what claimants-outrank-
demands already says. No principled bound protects the head without
reintroducing assembly.

### Declines, motion, and patient capital

A satisfied reservation is whole and its owner has been offered the wake.
While the wake is outstanding the reservation is in motion and nobody
touches it (`../notification-conservation.md`, the motion premise). A
**decline** — the wake forwarded unconverted, or the offer refused —
returns the whole reservation to borrowable at once: the demand stands
short again with its full need, seat kept, and re-presents by re-arming,
as today. There is no lendable declined balance because there is no
balance; patient capital *is* borrowable.

*Ruled 2026-09-16 (Q3): whatever is borrowable today stays borrowable.*
Today's patient capital — a satisfied entry not in motion, a declined
balance, a converted rank's reservation — is drainable; here it does not
sit in an account to be drained, it sits in borrowable from the start.
The one class that is not borrowable today and not here either is the
reservation in motion. A satisfied demand whose wake was consumed at its
start and whose claim is pending holds a whole reservation for that brief
window; it is not drained, and the claim gate's fall-through to the
claimant tier stays as the backstop for a reservation moved by a decline
racing the claim.

### Joint admissions and the conversion rule

A rank that registers short converts the joint set's lower ranks' private
draws into registered satisfied demands at their own pools
(`pot-at-park.md` §Postpone, the conversion rule), so a waiting party's
units are visible and drainable. Under this design a converted rank's
units go to that pool's borrowable: the rank stays registered, seat kept,
holding nothing, and reclaims its weight at the run boundary exactly as a
returning parked body does — lock-free from borrowable, or as a claimant
if short. A waiting party's units are therefore borrowable by every
claimant, which is what "borrowable today stays borrowable" requires, and
the pot-at-park invariant reads as before: every idle unit is in the pot,
in borrowable, or in a whole reservation in motion. The stamp order
across pools is unchanged (`../decisions/weighted-acquisition.md`).

### Stillness

The proof (`discount.go`) restates in the new terms: nothing in use, no
claimant standing (a standing claimant is the head and is served by
returns), borrowable short of the head's need, the pot dry, and every
reservation whole and in motion. The "drained reservations" premise has
no object. The consult's ask is the head's need less borrowable; the
accounted sum is borrowable plus every whole reservation.

**The walk at stillness survives for one case** (ruled 2026-09-16): when
the pool is still and the head is uncoverable, the front-most coverable
junior is completed from borrowable, under the lock, as `fundWalk` does
today.
Without it an idle pool with capital and demand both present would hold
the capital behind a head whose returns, at stillness, never come. This is
the only time a unit reaches a party other than the head, and it happens
only when nothing is in use.

## Prefix offers (2026-09-19 — questions ruled; built, uncommitted)

### Why

Three measurements on daneel's subwave underload cell after step 1b
(`.claude/bench-2026-09-16/probe-1e/`, `probe-1f/`):

- **Offers are serial.** One section offers one party, the head. The head
  stays head until its own claim runs, so the party behind it is offered
  only by that claim's section, one wake latency later, while the capital
  that covers it rests unused.
- **The closed-pot mode.** While a head is barged every release deposits
  all its units into borrowable. Free capacity collects there, where only
  claimants and the head may draw. Arrivals draw only the pot, find it
  empty, and register; a head therefore stands almost continuously, the
  flush to the pot never runs, and the state sustains itself at about 40
  percent of normal throughput with roughly nine mutex sections per task.
  Step 1 could not enter it (borrowable stayed below the head's need).
- **Sections that do nothing.** A release whose deposit covers an
  already-offered head takes the mutex to find the offer standing.

The principle (2026-09-19): **the mutex is the scarce thing; a section
must do all the work the capital at hand allows, and a release must not
enter unless a section has work to do.**

### The concept

The queue's front, in service order, is a **covered prefix**: the longest
run of waiting parties whose needs, summed, the capital at hand covers.
This is the front-loaded shape of `directed-delivery.md` (§ the demand
queue at rest: "a satisfied prefix") applied to cover instead of to
reservations: the prefix is covered by capital resting in borrowable, not
by units placed in its members' reservations, so a returning parked body
can still take a unit during a member's wake latency.

One section serves the whole covered prefix. The first party the capital
does not cover is the only party anyone waits for, and its position is
what the ledger publishes.

### Vocabulary

- **offered** — a mark on a waiting party (not one pointer on the ledger):
  the ledger has woken it for cover resting in borrowable, and its look
  may count borrowable. Set and cleared under the mutex; read lock-free
  by that party.
- **threshold** — what the sentinel becomes: the borrowable level at
  which the first uncovered party would be covered, that is, the needs of
  the offered parties still unclaimed plus the first uncovered party's
  need. Zero when no uncovered party stands.
- **surplus** — capital beyond what every waiting party needs. It belongs
  in the pot.

### The rules

1. **The walk.** A section's tail walks the waiting parties in service
   order (claimants, then presented demands, then declined ones, as the
   anchor scan orders them) with a running total against the capital at
   hand. Each party the total covers is served: a barged party is
   offered; a party whose offer does not land, or whose allowance is
   spent, is delivered to, and the walk goes on. The walk stops at the
   first party the total does not cover and publishes the threshold. No
   party behind an uncovered one is served: no queue jumping.
2. **The release.** Unchanged in shape: deposit with one CAS; enter the
   mutex only when the deposit brings borrowable to the threshold, which
   is exactly when the walk has a new party to serve. With threshold
   zero the units go to the pot.
3. **One entrant per crossing.** Many releases can see borrowable at or
   above the threshold before the section that answers the crossing has
   published a new one. Only one of them may enter: the release that wins
   a CAS raising the threshold to a value no deposit can reach. The
   others see the raised threshold and only deposit; the section's walk
   publishes the true threshold when it ends (question 1). The raised
   value is the threshold negated (ruled 2026-09-19): a marker no trace
   or probe can mistake for a legal threshold, which keeps the old value
   readable and lets the model check assert that the sentinel is never
   negative at a section tail. The sentinel thus has three states — zero,
   no uncovered party; positive, the threshold; negative, a section is
   answering a crossing — and the release reads it once and tests its
   sign first. The pot arm and the arrival gate test for non-zero, so
   both treat a crossing in progress as a party standing. Before it
   publishes the true threshold the walk re-reads borrowable, and walks
   again if the count already reaches the value it was about to publish:
   deposits made during the section told nobody. Borrowable and the
   sentinel stay signed, so that under- and overflow show.
4. **The claim.** An offered party's claim draws its need in its own
   section. If a claimant took the cover first, the claim misses into the
   claimant tier, as a drained claim does today.
4a. **A broken cover is looked at by whoever broke it** (found at the
   build, *to be ruled*). The draft said a threshold made stale by a
   claimant's draw "corrects itself" at the next crossing. It does not:
   the threshold is cumulative, so after a lock-free draw takes an
   offered party's cover the threshold stands too high, and that party is
   not covered again until the capital also reaches the *next* party's
   need — a light party waiting on a heavy one's capital. The ledger
   therefore publishes the **floor** (the covered parties' outstanding
   needs) beside the threshold, and a lock-free draw that leaves
   borrowable below the floor runs a section, whose walk finds the party
   uncovered, clears its mark, and publishes the threshold that covers
   and offers it afresh. Store-then-read on both sides: the draw reads
   the floor after it draws, the section reads borrowable after it
   publishes. The model check fails at once without this rule.
5. **Surplus goes home.** At the end of a walk with no uncovered party,
   whatever borrowable holds beyond the offered parties' needs is
   released to the pot. The lock-free flush in the release's no-head arm
   goes: with offered cover resting in borrowable it would flush capital
   that is spoken for.
6. **The barrier follows the threshold.** An arrival may draw the pot
   when no uncovered party stands (the sentinel is zero). It jumps
   nobody: every waiting party's cover is set aside in borrowable, which
   arrivals cannot draw. A claimant that takes an offered party's cover
   leaves that party waiting while arrivals pass; the bound's allowance
   limits that wait (question 2).

### What it retires

The single `offered` pointer and `headWoken`; head identity as the
permission to draw at a claim; the refusal remembered per section (it
becomes per party, which also removes a defect: today a section that has
one offer refused delivers to every later head without offering); the
section a covering deposit runs for a head that is already offered.

### Questions (all ruled 2026-09-19)

1. **Exclusive entry.** Two ways to let one release in per crossing.
   (a) *Drain*: the entering release takes all of borrowable with its
   CAS, so later releases see an empty count and only deposit; under the
   mutex it walks with exactly the units it holds and puts the offered
   cover back. It has an exact snapshot, but for the length of the
   section returning parked bodies find borrowable empty and fall to the
   mutex, where they register as claimants. (b) *Raise*: the entering
   release wins a CAS on the threshold itself, to a value no deposit can
   reach; borrowable is untouched, so claimants keep drawing lock-free
   during the section, and the walk tolerates those draws as `publish`
   does today. *Ruled 2026-09-19: (b), raise.* The drain would put most
   of what it took back before the section ends, and would close the
   lock-free path to returning parked bodies for the section's length.
2. **The barrier gate.** *Ruled 2026-09-19: the gate moves to the
   threshold.* Today an arrival is refused the pot while any
   queued demand is unsatisfied. With offers, a fully covered queue still
   has unsatisfied demands until they claim, so arrivals would go on
   registering beside a pot that holds surplus — the closed-pot mode's
   engine. The draft moves the gate to the threshold: an arrival may
   draw the pot when no uncovered party stands. It jumps nobody, since
   every waiting party's cover is already set aside. This changes
   `tryReserve`'s rule and the model's pot-empty invariant (to: the pot
   is empty while an uncovered party stands).
3. **Whose allowance.** *Ruled 2026-09-19: the front party only.* The
   bound's allowance belongs to the first unclaimed party in service
   order; a party behind it gets a fresh allowance when it reaches the
   front, and an offered party that loses its cover to a claimant waits
   to be covered again. A count per offered party was rejected: the
   prefix is short whenever capital is scarce, which is the only time
   covers are lost, so depth costs little; and a per-party bound would
   hand units into more reservations sooner, holding permits that another
   limiter on the same resource could use meanwhile.
4. **A heavy party at the front.** *Ruled 2026-09-19: the walk stops at
   the first uncovered party.* Lighter parties behind a heavy uncovered
   front wait, as they do today. A walk that skipped the front would let
   them draw the capital as it accumulated, so borrowable would never
   reach the front's need and the front would starve for as long as
   lighter parties kept arriving (the 09-11 class). The allowance would
   not help: it chooses between offering and delivering, and delivery to
   a heavy front still needs the capital to reach its need. Light work
   keeps its outlet, since returning parked bodies draw what rests.
5. **Joint admissions.** *Ruled 2026-09-19: a forwarded offer marks its
   party declined, as a forwarded grant does.* An offered rank whose
   admission cannot start (another rank is short) forwards its wake.
   Under step 1b that is rare (2 to 4 per sim run) and does nothing: the
   offer wake names only the ledger, so the party stays offered, its need
   counted in the threshold, while it cannot use the cover. With a longer
   prefix it will happen more. The existing tool for "the owner cannot
   use this now" is the decline: the party's need drops out of the walk's
   running total, the cover is offered to the next party, the declined
   party is fed last, and a landing or a fresh arm lifts the mark. The
   offer wake therefore names the demand and its generation, as a
   completion wake does, and the forward's decline is guarded the same
   way. An offer records no outstanding wake: nothing was granted, so
   nothing is in motion for the stillness proof to defer to.

### Built, 2026-09-19 (uncommitted)

Steps 1 and 2 of the sequence below went in together: a threshold of
zero with offered parties still unclaimed is exactly the state in which
releases go to the pot and arrivals draw it, so the walk, the surplus
rule, the removal of the lock-free flush, and the gate cannot be told
apart in a working tree. What the build settled beyond the rulings:

- **The release never delivers.** It deposits and, on winning the entry,
  runs a section; every delivery is the walk's, by CAS against
  borrowable. The release holds no units across the mutex, and the
  serve arm and its failure arm are gone.
- **Publish, then re-read** — not re-read, then publish, as first said.
  The section stores the threshold and the floor and only then reads
  borrowable again; a release deposits and only then re-reads the
  sentinel. With the other order a deposit between the re-read and the
  store is seen by nobody.
- **A declined party is delivered to, never offered.** Offering it would
  loop: the offer lands, the owner forwards it again, the party declines,
  and the section's own tail offers once more. Delivery follows the
  standing rule (an absent party is fed last, and the landing of its
  completion re-attends it).
- **A claimant whose wake does not land counts as offered.** It is
  between its registration and its park and looks for itself when it
  parks.
- **A mark means cover resting for that party now.** The walk clears the
  mark of any party made whole by other means (a delivery, the walk at
  stillness) and of every party behind the first uncovered one; the
  model check found a stale mark surviving a fill and a later drain.
  That is a scan of the queues per section, as the stillness proof
  already is.
- **Two published words lost their last production reader**: the anchor
  (the arrival gate reads the sentinel) and the claimant count (the
  release's guard is the sentinel). Both remain for tests; removal is
  to be ruled.

### After the first campaign, 2026-09-19 (uncommitted)

The first build cleared the daneel cell and lost 67 to 84 percent of
throughput wherever permits were scarce. Five changes followed, each
measured on a nested overload cell and a plain heavy-overload cell.

- **The reserve** (ruled; *retired 2026-12-09*, below): a party behind the front is covered only by
  capital beyond the front party's remaining allowance. Those units are
  what bargers, who outrank every demand, may still take before the
  front must be served; offering them to queued demands let woken demands
  take what returning parked bodies needed. The front, and a party
  already offered, are covered by any capital. The reserve shrinks with
  every deposit and is gone when the front is handed its cover, at which
  point the walk starts again by the new front's allowance.
- **Only the entrant replaces its negated threshold** (ruled). Every
  section published a positive threshold while it still held the mutex,
  over the mark of a release already waiting to enter; the next deposit
  then entered too, for work the running section's own tail already did.
  Measured: 68 percent of entries served nobody, each after 147 µs of
  mutex wait.
- **The boundary pointer** (ruled) replaces the sweep of offer marks. The
  offered parties are a prefix of the service order, so one pointer to
  the last of them says who they are. The per-party mark is demoted to a
  hint that nothing sweeps: the look reads it lock-free, and the claim's
  draw is decided under the mutex by the party's standing at or before
  the boundary. Lost cover moves the boundary back in one store; regained
  cover is offered to whoever stands past it. The sweep had cost 27
  percent of CPU on the plain cell, all of it under the mutex.
- **A gate-ready offer is not forwarded** (*found at the build, to be
  ruled*). The blocking submit forwards its held wake when it becomes
  gate-ready, to settle a completion's outstanding mark through the
  driving window. For an offer that forward meant "could not use it" and
  declined the party, so its claim arrived unhinted and missed: all but
  3 of some 3,400 claims per 100 ms on the nested cell. The pool cannot
  tell the two forwards apart, so the holder says which: `Wake.GateReady`
  settles a completion by forwarding it and leaves an offer alone.

### The reserve retired, 2026-12-09

Ruled by PN: the bound counts actual bargings, and the reserve goes. The
order defines the entitlement: borrowable covers the parties in service
order, and nothing is held back from a party behind the front. The reserve
held capital for bargers that need not exist; with the permit-wait count
and the barging regulator gate, a heavy-tailed CPU-bound cell at 88
processors (no body parks) held 22–37 of 44 units in borrowable while 2–4
parties waited (ledger sampled), at half the fair gate's throughput.
Counting bargings and dropping the reserve, medians of three on daneel:
that cell 25.6k → 55.9k tasks/s, p99 91 → 36 ms under heavy overload. The
pinned bench of the whole change set (permit-wait count, barging gate,
counted bargings; 6 rounds against e573030; .claude/bench-2026-12-09-count/)
is in WORKING_NOTES.md, 2026-12-09.
A follow-on design topic is open: one store for every checked-out unit not
in use, with entitlement derived from the order alone.

### A caution on every laptop throughput figure in this record (2026-09-20)

The bench body is a sleep, and a short sleep ends when the Go scheduler
services its timer — sooner when the admission pattern keeps the
scheduler busy, up to a millisecond late when admissions are bunched
(`docs/plan/bench-body-fidelity.md`). The variant series that closed this
investigation showed it directly: releasing every covered waiter at once
left time-to-start unchanged and lost 35 percent of throughput, all of it
sleep overshoot, while its idle gap per permit cycle was the *smaller*
one (43 µs against 73 µs). So the laptop's verdict against serving the
covered prefix, the reserve's measured benefit on plain cells, and 1b's
gain over step 1 on plain lighttail are not yet evidence about permit
mechanics. The counters, the daneel pathologies, and the dispatch-latency
columns stand. No design conclusion is drawn from the laptop's throughput
until the harness measures body time and a kernel-event body agrees.

### Build sequence (after the questions)

1. The offered mark per party and the walk in `publish`, threshold
   published in place of the head's need, entry exclusive per question 1;
   model check: no uncovered party while borrowable reaches the
   threshold at a section tail; offered needs plus the first uncovered
   need equal the threshold.
2. Surplus to the pot, the no-head arm's flush removed, the barrier per
   question 2.
3. Gates: model check, `-race` suites, sim gate with an interleaved job
   list, the daneel trap cell with file timelines (closed-pot rounds
   expected: none), the pinned laptop campaign.

## What this retires (each check re-justified)

- `ledger.anchor` and anchor exactness: the sentinel is the barrier gate
  and the release guard. `guarded()` and `waitingClaimants` fold into
  "sentinel nonzero".
- `deliver` and spill: no delivery fills more than one party, and it fills
  it whole.
- `fundOne`, `recallToFront`, `distribute`, the drain discipline and its
  source ordering: nothing is drained. `fundWalk` survives as the
  stillness walk for the uncoverable-head case.
- `sweepPot` and the registration-side sweep that closed the draw/register
  race: a registration that lost the race to a release finds the release's
  units in the pot, and the release loop that runs after the sentinel is
  published completes it. The race is closed by the sentinel write
  happening under the lock before the registration's own re-read of the
  pot, to be shown at build.
- `Account.reserved` as a partial balance; `TryAcquireUpTo`'s partial draw
  for registration (a short arrival registers with its full need and its
  partial goes to borrowable — or it draws all-or-nothing; build decides
  which is the cheaper CAS).
- `Demand.declined` as "lendable balance": a decline returns units to
  borrowable; the bit keeps its other meaning, "out of the allocation game
  until re-presented", which the sentinel walk skips.
- The pot-empty invariant and the front-loaded shape in the model check,
  replaced by: no unit rests borrowable while it could complete the head;
  borrowable is zero when no head stands; no partial reservation exists;
  at stillness with an uncoverable head, no coverable junior stands.

Kept: the demand queue and its order, the claimant queue and its rank,
claim-only retirement, the completion wake as a value with one holder and
its settlement, the attendant, stamps, the discount consult's verdicts.

## Rejected en route

- **Letting new arrivals draw from the open pot.** Starves a weighted head
  behind singles.
- **A bound on how long claimants may hold a demand head at zero.** No
  principled value; would reintroduce assembly.
- **Carrying held units across the release loop's unlock.** Invisible to
  concurrent claimants; returning them to borrowable costs one CAS.
- **Borrowable as the pot itself.** The pot is the resource's free
  capacity, which new arrivals may draw; borrowable is capital the
  workload still needs, which they may not. One counter cannot gate the
  two differently, and a returning parker's units belong to the workload,
  not to whoever arrives next.
- **Keeping partial balances for the head only.** Reintroduces spill,
  drain, and the anchor for one party's benefit; the head is completed
  from the pot in one step instead.

## Questions, all ruled 2026-09-16

1. Who borrows: claimants lock-free; the head under the lock.
2. The heavy demand head behind a claimant stream: accepted.
3. Whatever is borrowable today stays borrowable: a converted rank's
   units, a declined reservation, and every patient balance live in
   borrowable, not in an account.
4. The release loop's failure arm returns its held units to borrowable
   and retries.
5. Borrowable is separate from the pot: it is what the workload still
   needs, checked out of the resource; the pot is free capacity for new
   arrivals. (The flush to the pot when no head remains is this draft's
   inference, to confirm.)
6. *2026-09-18; amended 2026-12-09: the allowance counts bargings, not
   releases (The bound, above).* The pool may switch discipline on a bound if the bound
   is principled: one turnover of the units that may be out beside the
   head's share, read from the resource's checked-out count, which goes on
   the holdable interface (not tracked in the ledger: a duplicate counter
   on the fast path; not capacity: a holdable resource need not have an
   intrinsic one). A barged head is woken by an ordinary section, not
   delivered to; the release may take the mutex for that, the scheme
   reduces contention rather than eliminating it.

## Built so far

*Step 1, 2026-09-16.* The borrowable count and the sentinel on the
ledger; the sentinel computed in the anchor's single scan (the delivery
order's next shortfall: the first claimant short, then the first
presented demand short, then the first declined — a whole claimant
waiting to finish is not a head, and a declined party is fed last); the
release loop; the claimant's lock-free draw in `claimParked`; the walk
at stillness draws borrowable as its first source; `publish` after the
stillness evaluation serves the head from borrowable and flushes when no
head remains. Four corrections the gates forced, each a place where a
premise of the old design was silently carried over:

- A whole claimant waiting to finish its claim is not a head (the model
  check: borrowable flushed while a demand stood short).
- The head skips declined demands, as delivery does (gate19: six clean
  stills, a declined front named by the sentinel while the presented
  party behind it starved with borrowable holding its need).
- Borrowable is a source of the stillness walk (the same stills: the
  walk called a junior uncoverable with its need in borrowable).
- The consult's partial gather can now complete the front, because
  borrowable is fed lock-free and a unit can arrive between the walk's
  coverage check and the gather; a completion there fires the wake like
  any other (gate20 and cap4: the front whole, attended, never woken).
- The root's park-bracket return handles a lock-free claim
  (`ClaimParked` returning no claimant), which the benchmark harness
  found before the sim did.
- A release that deposits into borrowable and thereby idles the pool runs
  the stillness proof once, so a head no capacity can cover is still
  refused.

*Step 1b, 2026-09-18.* The bound: `HoldableResource.CheckedOut`;
`ledger.head` (the party, compared by account) and `ledger.overtake`, set
in the anchor's scan when the head changes; the release loop's barged arm
(deposit, then a section when the deposit covers the head; a barged
release never delivers); `publish` wakes a barged head once per cover
(`headWoken`), delivers the cover itself when the offer does not land, and
delivers to an overtaken one; `Demand.Claimable` is the root's gate re-check for a
registered hold (a look; `ledger.offered` names the demand it may count
borrowable for); the head's registered claim, the returning parked
body's claim, and the claimant's finish draw the shortfall from
borrowable in their own sections, a waiting claimant trying its finish
when borrowable covers it; `takeBorrowable` is the one lock-free draw.
The release loop's go-around runs the section when borrowable covers a
barged head with nothing in hand (units it returned when the head
changed under it would otherwise rest unlooked at). Six wrong turns, each
measured or read before it was replaced:

- The head took only capital "seen rested by the next release", a rule
  nobody had ruled; the permits suite hung on it within a second (a
  claimant head waiting for a release that never comes).
- The wake was delivered lock-free from the release; the release takes
  the mutex to wake, the scheme reduces contention rather than removing
  it.
- The woken head could not take its capital: the root's acquire asked
  only whether the reservation was whole, so the producer re-armed and
  parked once per section until a second release delivered by handoff.
  Plain cells lost 8 to 12 percent throughput and a quarter of their
  median; the nested cells' gains came from that second-release handoff,
  not from the wake.
- The barged head's wake was offered by every section while the cover
  held, and a head whose relay was refused was never served until
  overtaken: on the trap cell the window came back worse than the
  control's (round 1 at 46k tasks/sec against the control's 80k).

- The head drew before the mutex and added the units to its reservation
  in a section of its own (`Demand.Satisfy`): one mutex section more per
  head than step 1, which cost the plain cells up to 46 percent of their
  median and 78 percent of their p99 at overload; and the draw was open
  to any registered demand, not the head alone. Look-then-claim removed
  both: against step 1 the pinned campaign shows MultiLimiter geomeans
  tasks/sec +26%, p50 −20%, p99 −12%, max −7%, the nested overload cells
  +40 to +94% throughput with p99 −26 to −40%.
- The release loop's go-around returned at once for a barged head
  without checking the cover. Gate23 (the draw-then-lock tree) had two
  clean stills in the gated family, a claimant waiting with nothing
  running; the hole was found by reading, and 64 seeded replays on the
  look-then-claim tree, with and without the fix, all ran green, so the
  fix is not proven to be that still's cause.

The model check's "borrowable below the head's need" holds for an
overtaken head only; a claim the look called gate-ready converts
(sequentially exact); its "granted-and-awaited entries keep their balance"
counts completion wakes only, since the barged head's wake names the
ledger. A satisfied head that drew for itself is in the unprotected
driving window, as any self-completion is.

## Verification (to write at build)

The model check (`TestPermitsModel`) gains the three invariants above and
loses pot-empty and front-loaded shape; the sim gate with control as for
every concurrency change; the tail-latency campaign re-run on the laptop
and daneel with the probe timeline, expecting the guarded mode to be
absent in every round; the census re-run is unaffected (the attendant and
the queues are unchanged).

*Result of the step-1 probe run, 2026-09-16.* The expectation was not
met. On the subwave underload cell (daneel, P=44, D=88, four rounds in
one process, control 8f19c40 alongside) round 1 still shows a 200 ms
window in which every arriving parker registers and every release
completes the head under the mutex; borrowable never accumulates (one
draw, no deposits), because a head of weight 1 is always completable and
the release rule gives it the unit. Acquisitions inside the window run at
about a fifth of the steady-state rate with the same live worker count:
the units are in transit to parked goroutines, not scarce. The control
shows the same window as guarded mode. Later rounds are clean on both
trees. The rule "no unit rests borrowable while it could complete the
head" is, for light heads, the pot-empty invariant under another name,
and the self-sustaining state is FIFO handoff itself, not the drains.

Ruled the same day: accept the window as the price of FIFO under a
transient burst and land step 1 on its tail merit (p99 and max dispatch
on that cell fall by more than half in every round; median and
throughput worsen). Open: whether the pool can leave the window sooner
once the burst is over. Two shapes named, neither ruled: releases always
deposit to borrowable and claimants barge (a light head starves under
sustained load, beyond the accepted heavy-head case); or head-first
delivery only after the head has waited some bound (mechanism not in
this record).

*Result of the step-1b probe run, 2026-09-18.* With the bound the window
is closed on that cell: round-1 registrations fall from about 1,600 per
100 ms (control) and 450 to 670 (step 1) to about 50, lock-free draws
stay above 11,000 per 100 ms through the ramp, and later rounds run 5
percent above step 1. One thing the runs show and do not explain: the
executor brings up twice the workers during the round-1 ramp. The sim
gate's per-family timings looked 25 to 50 percent slower on the change;
a wait probe with the same seeds on both trees (2026-09-19) showed equal
wall time, equal head waits, and equal registration waits, idle and
under the gate's parallelism, so that gap is the gate script's job
order, not the change.

## Build sequence (to settle after the questions)

1. The borrowable count and the sentinel beside the anchor, written
   wherever the anchor is; parks and releases made while a head stands
   feed borrowable; the claimant's lock-free draw from it: the trap breaks
   with the delivery machinery still present. Gate: model check, `-race`
   suites, sim batch with control, the probe timeline on the subwave cell.
2. The release loop and whole-only reservations; conversions and declines
   feed borrowable; the drain discipline, spill, and the anchor retired.
3. The stillness restatement and the surviving walk; docs; the model
   check's invariants; the campaign re-run.
