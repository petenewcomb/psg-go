# Pot at Park

Status: built (de3fbfd). Where returned units go was changed later by `borrowable-capital.md`.

**Status when written: design settled 2026-08-08 with PN; built 2026-08-10 (the strip
pass and the cut).** This design
supersedes park-as-reserved — the 2026-07-22/23 rule that a parked or
postponed party's units stay held in its own reservation — and with it the
discovery apparatus that rule required: the idle-account listings, the
chain-margin walk's discovery role, the loan ledger, and the account
forest's structural edges. It builds directly on directed delivery
(`directed-delivery.md`, settled 2026-07-26), whose queues and delivery
discipline are what make it sound; the passages of that document that
assumed park-as-reserved are amended under "What this retires." The
derivations review of build 3 (WORKING_NOTES, four derivations flagged
2026-08-03) is mooted by this design rather than resumed: its items either
survive vacuously or lose their referent, as noted at the end.

## Vocabulary

Inherited unchanged from `directed-delivery.md`: **reservation**,
**holder**, **claimant**, **demand**, **shortfall**, **delivery**,
**spill**, **service order**, **drain**, **beneficiary**, **pot**,
**anchor**, **account**.

Terms this design narrows or retires:

- **parked** — a body that is absent: blocked pumping a wave, or on
  backpressure, standing in no permit queue. A parked body holds no units.
- **waiting** — a party standing in a permit queue (a registered demand or
  a claimant). A waiting party holds units in its queued reservation.
- Retired outright: **park-as-reserved**, **episode**, **registration
  attachment**, **idle account** (and the IdleAccounts family), **lent**
  and the receivable vocabulary, **absentia lending**. Each retirement is
  argued below; the terms survive only in historical notes.

## The invariant

One sentence carries the whole design:

> **Idle units live in the pot or in queued parties' reservations — never
> in the hands of an unqueued party.**

A body that parks returns its units through the ordinary release path; a
party that waits keeps its units in the reservation its queue entry names.
Nothing else holds capacity. Every consequence in this document — the
dissolution of discovery, of lending, of the forest's edges — follows from
the fact that once this invariant holds, every idle unit in the pool is
already visible at the one place everyone looks: the pool's own queues and
pot, under the pool's own mutex or behind its lock-free anchor gate.

## The premise history

Park-as-reserved was the right design against the alternative it was
settled against, and the record must show why that alternative no longer
exists. Three settlements, in sequence:

1. **2026-07-22 (park-as-reserved settled).** A parked holder's units stay
   reserved, creditable only down-chain; the fairness principle was "lend
   exactly as far as liveness requires, no further." At that date, units
   not held in a reservation fell into undifferentiated free capacity,
   where the only assembly mechanism was the wake–retry–miss re-gather
   loop and the only protection the implicit head-of-line barrier.
   Holding units was the only way a parked holder's capacity survived its
   absence.

2. **2026-07-23 (absentia).** A stranger cycle constructible from ordinary
   shapes forced parked holders' units to be lendable pool-scope at the
   escalation tier. Ownership was reduced, in the settlement's own words,
   to *recall priority, not exclusivity*. Reachability of parked units
   became total; what park-as-reserved still provided was structured
   priority over who reaches them first, guaranteed recall of unstarted
   borrowers, and the running-borrowers-only settlement wait.

3. **2026-07-26 (directed delivery).** Priority moved into queue order
   (claimants outrank demands; front-first spill), protection into durable
   reservation state assembled by delivery rather than defended by
   holding, and recall into the no-exclusions drain discipline.
   Revocability was generalized from loans to *all* backing of
   not-yet-started admissions, however funded — which quietly surrendered
   the "below-ranks never surrendered" promise of progress monotonicity.
   Directed delivery itself retired the chain-scoped repayment, the
   claimant counters, and the freeze rules that had made reservations the
   locus of safety.

After step 3, a parked holder's standing reservation provided nothing the
claimant queue does not: its units were reachable by anyone (step 2), its
return priority was queue order (step 3), and its recall guarantee was the
drain discipline (step 3). What remained was the *cost* of the standing
reservation: because a parked holder is absent — there is no wake path to
a party that is not waiting — its units could only be found through
discovery structures built eagerly, under the pool mutex, on every park.
This design removes the standing reservation and keeps everything that
replaced its functions.

## The design

### Park

A body that parks releases its units through `ledger.release`
(`internal/permits/ledger.go`): the in-use debit comes off and the
units flow by the delivery order — claimant queue, demand queue, pot
(the overdraft excess tier died with the overdraft model; see the
Discount amendment below). In the quiet case (no anchor, no waiting claimants) this
is the existing lock-free fast path: two atomics and the guard re-check.
The park frame records only the weight it must reclaim. No account is
touched, no listing made, no mutex taken. If shortfalls exist, the parked
body's units go to the front-most of them immediately — delivery, not
lending: no receivable is recorded, because the pot-empty invariant and
delivery order owe the returning holder its units by queue position, not
by pairwise debt.

*(Amended 2026-09-24.)* Where the bracket opens follows from what the call
does. A call that waits — `Skim`, `SkimAll`, block-and-help, a blocking
dispatch — opens it before the wait. A call that may run no handler at all
— `TrySkim`, `TrySkimAll`, the backpressure yield — opens it at its first
handler, through the queue's first-body hook, and closes it after its last,
so a try that finds nothing releases and reclaims nothing, and a try that
finds several pays one park for all of them.

*(Amended 2026-12-28, replaces the paragraph above.)* A body holds its units
whenever its goroutine runs user code, and lends them whenever the framework
makes it wait. The skim handlers that it runs as a pump are its own code: with
no limits on skimmers, its units are what covers a resource that such a handler
uses. So the bracket opens at each wait and not before, a handler takes the units
back before it runs, and `TrySkim`, `TrySkimAll` and the backpressure yield, which do
not wait, open none. The pump counts as absent while it reclaims, so units
reserved for a submit that it waits for can be recalled for it. A pump that
cannot reclaim, because its context ended, runs the handler without the units.
If several goroutines of a body pump, the units stay lent while any of them waits
(PN 2026-12-28: documented, not changed): they are the body's, no goroutine has its
own, and the framework cannot see plain code that another one runs.

### Return

A returning parked body reclaims through the same two-tier shape every
arrival uses:

- **Quiet case:** `tryReserve` (`internal/permits/claim.go:19`) — one
  anchor load, one atomic draw, then `claimPrivate`. Lock-free. The
  pot-empty invariant means the units are present unless someone
  legitimately took them.
- **Contended case:** the body registers as a **claimant** with an empty
  reservation and a full shortfall — `claimParked`/`gateClaim`
  (`claim.go:83,93`) already implement exactly this; nothing about them
  assumes a nonzero starting balance. It joins at the claimant queue's
  tail: behind earlier claimants, ahead of every demand. The next release
  of anyone in the pool lands on the claimant queue front-first, and
  `recallToFront` reaches every queued reservation with no exclusions.

The anchor is what routes between the tiers, and this is deliberate: a
returning holder and a fresh arrival race the same lock-free draw when the
pool is quiet, and separate into their service classes (claimant vs
demand) exactly when scarcity makes the distinction matter.

### Shared body contexts

*(Ruled 2026-09-24.)* A body's context is shareable across goroutines: any
goroutine running under it may submit, skim, drive a subwave, or block at
a dispatch, and every such framework park brackets the same hold. The
bracket therefore counts. The first park releases the body's units and the
last return reclaims them; between the two the body holds nothing, whether
the brackets nest on one goroutine or run concurrently on several. The
bracket's state is the one place the handle is touched concurrently, and
it carries its own lock; the last return's reclaim waits outside that lock
under a reclaiming mark, so a park that arrives during the wait counts and
releases nothing, and the reclaim releases again on landing if that park
is still open.

What this costs, stated plainly: the bound "at most N bodies run on this
limiter" holds exactly only while every goroutine of a body is inside the
framework whenever any of them is parked. A goroutine of the body that
runs user code, or waits outside the framework, while a sibling is parked
runs unpermitted, and the library cannot see it. The exact alternative is
not available even with full knowledge of the participants: withholding
the units until every goroutine is parked deadlocks the moment one of them
waits, outside the framework, for the parked one. Liveness forces the
rule; the exact bound of a single-goroutine body is its special case.


Nothing pots at a postpone. A postponed admission is *waiting* — a
registered demand — and waiting parties keep queued reservations. Its
partial draw at the registered pool becomes its reservation's starting
balance, exactly as `register` (`claim.go:42`) already does.

The one new rule is the **below-prefix conversion**. A joint admission
fills its ranks in canonical order; a rank filled by a whole `tryReserve`
draw is private — no account, no queue entry — which is licensed only by
bounded absence (the same license as the executor-handoff window: spawn
resolves it). The moment the admission registers a shortfall at rank k,
its absence becomes unbounded, and a private holding would violate the
invariant. So: **on registering at rank k, the admission converts each
private below-prefix draw into a registered, satisfied demand at its own
pool** — `register` called with the draw as a whole starting balance,
entering at that pool's tail. Each rank's holding is then visible in that
rank's own queue, under that rank's own mutex, drainable by that pool's
own discipline. No cross-pool discovery exists because none is needed.

A satisfied entry does not arm the anchor (`refreshAnchor`,
`ledger.go:92`, stores the head-most *unsatisfied* demand or nil), so
converted entries leave their pool's happy path fully open: queue
membership does not gate the fast path; only shortfall does. And
`register`'s existing idling distribution keeps the front-loaded shape at
the conversion seam — a converted entry registering into a pool with
standing shortfalls surrenders immediately rather than sitting satisfied
behind the anchor.

At the run boundary the admission claims per rank in canonical order
(`claimRegistered`); a rank drained in the interim blocks into that pool's
claimant queue and is repaired front-first. Mid-sequence abort remains the
existing per-rank departure settlement.

### The joint crux, and progress monotonicity relitigated

The one waiting-holder class that keeps units by design is the
mid-assembly joint admission: filled rank j, queued at rank k. Potting the
filled rank would defeat assembly — each rank's fill would evaporate while
waiting at the next — so it stays, as a queued recallable reservation.
This is not an exception carved out of the invariant; it is the invariant:
the admission is *waiting*, and waiting parties hold queued reservations.

Deadlock: permit-queue waits point up-rank only — canonical order makes
"holding k while queued at j<k" unconstructible — so waits that hold
capacity form no cycle. Waits that are not permit waits (governor parks,
wave-drain parks) hold nothing under this design, so they can appear in a
cycle without taking capacity hostage. This closes, with no machinery at
all, the hole that retired keep-in-use on 2026-07-23: a governor edge is
not an up-order edge, but a governor-parked holder's hands are empty.

Starvation: a drain may regress a mid-assembly admission's filled rank —
but only to serve a more-senior beneficiary that then completes, and the
regressed entry keeps its queue position and is repaired front-first by
delivery; the final claim gets per-rank claimant priority. Delay, bounded
by seniors' completions; never re-gather. This explicitly relitigates the
2026-07-22 progress-monotonicity settlement, and the record should be
precise about what was already decided where: of its three promises, *no
re-gather races* survives in queue-position form (a drained party never
re-runs the acquisition; the re-fill is pushed to it), *no heavy-demand
starvation* survives via protected front-first assembly and claimant
priority, and *below-ranks never surrendered* was already surrendered by
directed delivery's revocability generalization
(`directed-delivery.md` §What this retires: "all backing of
not-yet-started admissions, however funded") — this design changes the
repair path, not the promise.

### Liveness

Settlement-waits-on-running-bodies-only re-derives without the
revocable-loan rule. A returning claimant's missing units are,
exhaustively: in the pot (delivered to it front-first immediately); in
queued parties' reservations (reachable by `recallToFront`, no
exclusions); or in-use by running or spawn-bound bodies (private draws go
straight to execution; repaid at completion, and every release lands on
the front claimant before any demand). Every class either recalls now or
repays by a completion. The three-party wedge that drove
registration-attached lending dissolves the same way: the postponed
senior's cross-pool holdings sit *in the junior's own pool's demand
queue*, where the ordinary drain discipline finds them — the wedge needed
a discovery channel only because park-as-reserved created holdings that
stood in no queue.

## The lock-freedom inversion

Park-as-reserved's costs were mandatory and eager; this design's are
contention-gated. The comparison, against the machinery build 3 landed:

- Park-as-reserved: every park pays `p.mu` twice — `addParkedAccount` at
  park and `removeIdleAccount` at unwind
  (`internal/permits/idleaccounts.go:96,123`, both "mu must be held") —
  and the return path `claimParked` takes the mutex even when the
  reservation converts whole. The listing cannot be lazy: a parked holder
  cannot learn the pool went dry (no wake path to a party that is not
  waiting), so discoverability must pre-exist the need.
- Pot at park: the quiet-case park is `release`'s lock-free arm, the
  quiet-case return is `tryReserve`. The mutex appears exactly when a
  shortfall or claimant exists — when contention is real.

The "natural amortizer" argument for wave-granularity reservation
(reservation-mechanics settlement, 2026-07-22) described an atomics-only
park↔claim cycle touching only per-account words. That cycle stopped
existing on 2026-07-23, when absentia made the eager listing mandatory;
the mutex it requires dominates the shared-word contention it saved. What
the amortizer wanted survives as a possible future optimization (see Open
points); what it cost is gone.

## What this dissolves

Each item verified against the tree at a3df940; every consumer named here
was checked to have no other caller.

- **The idle listings.** `internal/permits/idleaccounts.go`,
  `idleaccountslist.go`; root wiring `waveImpl.idleAccounts`
  (`wave.go:161`, sealed `:329`, reset `:351`) and
  `ctxMeta.waveIdleAccounts` (`forest.go:81`). Consumers: the walk's
  `markIdle`/`borrowIdle` and the teardown asserts — nothing else.
- **The chain-margin walk's discovery role.** `borrowFor`'s discovery
  half (`internal/permits/walk.go`: chain ascent, hop collection, the
  `marked` scratch, `borrowIdle`, sever-on-walk, the normalization
  unwind). The queue sweeps survive, lose their reach filter — under full
  fungibility any queued source at the pool serves any beneficiary — and
  merge into the `recallToFront` family as same-pool sweeps.
- **The stamps and the cross-lifetime door.** `Account.idleAccounts`
  (`account.go:66`, with the observed-open-under-mutex dereference
  contract) and `ctxMeta.waveRef` (`ctxmeta.go:44`). Both exist solely to
  route discovery through home waves.
- **Distribution as lending.** `distribute` (`ledger.go:260`) pushes a
  newly-idled balance to shortfalls as loans. A park is now `release`
  (plain delivery); a postpone's surrender is a plain drain. The
  front-loaded-shape enforcement survives as delivery; the loan
  bookkeeping under it dies.
- **The loan ledger.** `Account.lent`, `Pool.loansOutstanding`,
  `lend`/`repay`/`shiftDebt` (`ledger.go:324-367`), `repay`'s hook in
  `fill`, `settle`'s receivable abandonment, and the `loansOutstanding`
  term of the release guard — `guarded()` reduces to anchor plus waiting
  claimants. The receivable concept has no referent when every holder of
  idle units is queued.
- **The forest's structural edges.** `Account.parent`, `structure.go`
  (splice/sever), `ensureAccount`'s chain install and prefix
  materialization (`forest.go:29`), and the parent-edge reference
  choreography. An admission keeps only its own per-pool accounts, flat;
  an account exists exactly while its party is queued at that pool.

What survives — and was verified already loan-free and chain-free: the
two queues, `deliver`/`fill`/spill, the anchor and `tryReserve` gate,
`sweepPot` and the release fast-path race pair, `recallToFront`, the
claim family (`claim.go`) with `claimParked` as the contended return path,
departure/exit settlement minus receivable abandonment, and the build-3
tripwires minus `lent`'s. `Account` reduces to `pool`, `reserved`,
`standing`, `closed`. `AccountList` survives as the admission's per-pool
settlement anchor. *(Amended 2026-08-09: "overdraft as delivery tier 1"
originally stood in this list; the overdraft model was then retired
wholesale — parks release, so no transferable fund is needed — and its
policy seam re-landed as the `DiscountingResource` stillness consult,
with the delivery order reduced to claimants → demands → pot. The
settlement is recorded in WORKING_NOTES, overdraft → Discount,
2026-08-09.)*

## The behavioral change, stated honestly

One observable semantic changes. Under park-as-reserved, a fresh arrival
needing a parked holder's units had to register: it was queue-visible, and
its backing was recallable until it started. Under pot at park, the same
arrival takes the potted units through the happy path — invisible, and
once running, unrecallable; the returning holder may wait for a completion
where it previously could recall from a not-yet-started borrower. The wait
is bounded (claimant priority; every release lands front-first) and the
capacity was genuinely idle — but this is a fairness-shape change, not a
pure simplification, and it is the deliberate one: admission of work onto
idle capacity stops being taxed to preserve an absent party's option, and
the absent party's protection is its service class at return.

## The handoff window

One interval remains where capacity is neither in the pot, nor
queue-reachable, nor in use: a happy-path admission's private draw, from
`tryReserve` at arrival through the executor rendezvous to the
run-boundary claim. It is licensed by bounded absence — the rendezvous
resolves by spawn regardless of permit state — and it is not a liveness
gap: no wait's liveness can require those units, and the registered
variant of the same window is covered by the demand entry
(`directed-delivery.md` §Queue membership and retirement).

It is also not the steady-state cost it first appears to be, for two
reasons settled in the adopting session:

- **It self-extinguishes.** The window is long only when the rendezvous
  finds no idle worker, and that blocking is what grows the executor
  pool — the cause removes itself. Under sustained load the window
  shrinks to bare rendezvous latency; the long form recurs only at load
  onset and after idle scale-down, exactly the moments admission pacing
  is wanted.
- **It is load-bearing backpressure.** The arrival draw is what makes
  permits bound *in-flight plus running* work rather than only running
  work. Moving the draw to the run boundary — the naive way to close the
  window — would let an arrival burst during spawn lag pass the gate
  unmetered and pile into dispatch, bounded only by producer speed; with
  the draw at arrival, at most capacity-worth of work exists between the
  gate and completion, and admission during executor growth is throttled
  to the spawn rate. The bound is structural; whether workloads depend on
  it in practice is unmeasured, and the verification probe below is how
  it would be seen. (This is the permit-side instance of the TODO item
  on governor coverage for bounding in-flight work.)

The window's dwell has one more component beyond spawn: the readied
worker's scheduling latency. A rendezvous send readies the parked worker
onto the sender's P (its runnext slot); with an idle P or a promptly
yielding sender the start is near-instant, but under full CPU saturation
the worker waits for a scheduling opportunity, bounded by the runtime's
preemption fairness. This is the same backpressure one resource deeper:
admission is paced by whichever downstream supply is actually binding —
pool capacity at the gate, executor-goroutine supply at spawn, CPU
supply at scheduling — and bodies in blocking syscalls release their Ps,
so the scheduling dwell concentrates exactly in CPU-bound saturation,
where pacing admission to real throughput is the correct behavior.
Because the claim runs on the worker after it is scheduled, this dwell
is spent entirely in the handle-local private draw — no registration
exists anywhere on this path — and never in in-use: in-use ⇒
genuinely-executing stays exact even at P saturation, where a
dispatch-side claim would have counted run-queue sitters as running.

The window is therefore the irreducible seam between backpressure at
arrival and the claim at the run boundary — and deliberately kept, not
merely tolerated. Making it reachable (an account per happy admission)
would re-create the eager-visibility cost this design deletes, to cover
a spawn-bounded interval whose opacity is doing admission-control work.

## Rejected en route

- **Retaining park-as-reserved.** The premise history above: each of its
  load-bearing justifications was superseded by a later settlement it
  predates; what remained was its cost.
- **Potting the below-prefix too** (re-assemble every rank at the final
  claim): defeats assembly — reintroduces per-rank re-acquisition races
  and heavy-demand starvation for joint admissions, the exact failure
  progress monotonicity was coined against.
- **Keeping the listings for parks only** (pot only on postpone): keeps
  the eager mutex on the hot park path and the whole discovery apparatus
  for the one class whose reachability the pot serves trivially; inverts
  no cost.
- **Retaining private below-prefix holdings** (skip the conversion):
  violates the bounded-absence license — an unbounded invisible holding
  is the stranded-capacity shape absentia was invented to fix, minus the
  fix.
- **A distinct fast path or exemption for returning holders**: needless —
  the anchor already routes the quiet case to the lock-free draw and the
  contended case to the claimant queue; a separate mechanism would
  duplicate the service-order distinction the queues already encode.

## Verification

Carried forward unchanged from `directed-delivery.md`: delivery-order
conformance, the pot-empty invariant, anchor exactness, claim-only
retirement's partition, the convergence claim (every release lands on the
front claimant while one stands), the sim mint/consume accounting, and
the regression gates. The conservation identity tightens: with `lent`
gone, checked-out == Σ reserved + in-use with no receivable overlay —
held accounting can no longer exceed physical capacity.

New with this design:

- **The no-unqueued-holder tripwire:** at rest (outside a mutex section),
  an open account with `standing == standingNone` has `reserved == 0`.
- **Conversion conformance:** a registered admission has no private
  below-prefix draws — every filled rank of a queued joint admission is a
  queued satisfied demand at its pool.
- The rapid model check re-bases: the deadlock-freedom premise "a parked
  holder's permit is idle, hence borrowable" (`doc.go`) becomes "a parked
  holder's permit is in the pot or a queued reservation, hence
  deliverable" — a strictly smaller state machine (no lend/recall
  transitions).
- **The handoff-window probe:** the sim's per-pool mint/consume
  accounting carries the in-flight private-draw quantity — checked-out
  minus queued reserved minus in-use — and its dwell time. Its magnitude
  is the handoff window made observable: evidence for the
  self-extinguishing claim above, and the trigger data for the
  standing-reservation amortizer open point if phantom scarcity ever
  shows up as more than a transient. The quantity is diagnostic beyond
  verification — its shape says which supply is binding (near zero with
  high in-use: the pool itself; onset spikes that decay: spawn;
  sustained elevation: CPU) and its dwell is a component of
  admission-to-start latency, a leading indicator for tail latency. It
  must stay **derived**, computed on demand under `p.mu` — counting it
  inline would put a shared-word update back on the two-atomic happy
  path. Term sourcing: in-use is the pool atomic; queued reserved is an
  on-demand queue walk (`totalShortfall`'s shape); checked-out exists
  nowhere in the code today — `HoldableResource` deliberately exposes no
  count and the ledger keeps no shadow — and is reconstructed at the
  Resource boundary: by the sim's mint/consume instrumentation (exact in
  its deterministic world), by test resources that know their own
  counts, and in production by a resource-side read — the intended
  destination: this quantity is wanted as a public operational metric
  and possibly a governor input (see Open points). Outside the sim the
  snapshot is racy (checked-out and in-use move lock-free under the
  observer); that is acceptable for a trend signal and is why the probe
  lands sim-first, with the production surface a separate decision.
- The checkpoint-exception obligation on the quiet-family sim hang
  (WORKING_NOTES, build-3 evidence block) is unaffected and still binds
  before build 4 is called done.

## Build sequencing

Build 4 was the atomic cut: wire the root package's park frames, episodes,
and install walk onto the new engine, then delete the old Cache forest
(`permits.go`). Under this design it shrinks on both sides, and the
gut-before-removing convention gives the order:

1. **Strip pass** (internal/permits only): remove the dissolved items —
   walk discovery, listings, loans, `structure.go`, the stamp field —
   reduce the sweeps, adjust tests and tripwires, re-base the model
   check. Land green on the package gates.
2. **The cut** (root package): park sites become `release` + return
   pairs; postpone sites become `register` plus the below-prefix
   conversion; the claim moves to the run boundary on the worker; the
   `DiscountingResource` wait/refuse arms land (the stillness consult —
   the overdraft model's replacement, settled 2026-08-09); delete the
   old engine and the `forest.go` chain install. The full sim gate
   binds here, per the standing obligation.

Doc obligations at build: `forest-severability.md` is superseded (its
account-word and memory/refs material survives only as far as the reduced
`Account` needs it); `directed-delivery.md` is annotated where it assumed
park-as-reserved — the inherited-vocabulary paragraph, the
claimant-queue-never-front-loaded observation (claimants now arrive
empty-handed; junior claimants cease to be a drain-source class, and the
drain discipline's source list loses "parked bodies"), and the parked-body
service-position sentence (unchanged in effect: claimant-queue tail);
the glossary retires episode, registration attachment, park-as-reserved,
and the idle-account family; the WORKING_NOTES entity map redraws without
the forest edges, stamps, and listings.

## The derivations review, disposed

The four build-3 derivations flagged for review (WORKING_NOTES,
2026-08-03): (1) receivable-iff-unqueued becomes receivable-never — no
unqueued lenders exist; content survives vacuously. (2) `queueStanding`
survives as load-bearing state; its motivating case (an account unqueued
at one pool while its demand stands at another) is precisely the class
the conversion rule empties. (3) The exposed-account attachment arm loses
its referent — the cross-pool arm *is* a registered demand now. (4) The
walk shape dissolves into the unconditional queue sweeps. The review is
mooted; items 1–2 as already reviewed stand as historical record.

## Open points

- **The standing-reservation amortizer as a future optimization**: if a
  measured workload shows pot-word contention from a wave cycling
  admissions at high rate, a wave-scoped standing reservation could be
  reintroduced *as a queued party* (a standing satisfied demand, visible
  and drainable) rather than as park-as-reserved. Deferred until
  measured; tail latency is the signal that would justify it.
- **`Account` refcounting**: with parent edges and listings gone, the
  owner's lifetime ref may be the only reference; reduction from
  `WeakRefCounter` to plain ownership is a candidate follow-up after the
  strip pass settles the surviving reference shape.
- **Barrier exemption classes** (`exemptFromBarrier`, old engine): the
  open point inherited from `directed-delivery.md` restates again here —
  with no chains, "chains through the head's body account" has no direct
  translation; whether any exemption class is still needed is settled at
  the cut, when the old engine's callers are walked.
- **SUPERSEDED 2026-09-27 (PN):** the governor this point assumed was retired
  on 2026-09-09 (`workq-split.md` item G), and the in-flight metric is
  dropped. Its premise that the window is "intrinsically self-regulating
  (spawn, then CPU pacing)" does not hold for work that waits through
  netpoll; see `intrinsic-resources.md`. Kept below as history.
  **The in-flight metric as a public surface** (direction stated
  2026-08-08, PN; design not settled): expose in-flight work as a
  per-pool operational metric, possibly feeding a governor that bounds
  it. In-flight has two populations, and both are wanted: the private
  residual (the handoff window, happy path) and satisfied-but-unclaimed
  registered demands (the contended path — the population the existing
  governor TODO was conceived for; queue-visible by claim-only
  retirement, so its sensing needs no new sourcing). The split between
  the populations is itself diagnostic — pre-contention pressure versus
  contention-side dispatch lag — and both are admission-to-start dwell:
  a depth-watching governor throttles while a spike is still
  pipeline-depth latency (admission-to-start) rather than
  work-completion latency, the form the tail metrics score.
  Three decisions before build: (1)
  checked-out sourcing — a read accessor joins `HoldableResource` (one
  atomic load; an interface-surface change to the settled taxonomy) —
  a public pool metric rules out the operator-wrapper alternative; (2)
  whether the queued-reserved term becomes a pool-level aggregate
  maintained under `p.mu` (every queued-account `reserved` mutation is
  already mutex-side; the happy path would never touch it), making the
  metric three lock-free loads — governor-grade — instead of a
  mutex-held walk; (3) whether a governor is warranted at all: the
  window is intrinsically self-regulating (spawn, then CPU pacing), so
  a controller is justified only by probe evidence of a regime the
  intrinsic pacing mishandles — sim-first supplies that evidence before
  the controller exists. Root-package API shape settles with the
  governor conversation.
