# Folding the Skim Buffer — Deleting `rdvq.Queue`

Status: built (2026-09-07).

**Status when written: design settled 2026-09-02 with PN; built 2026-09-07 as steps 3a and
3b of `workq-split.md` (this document's steps 2–4); step 5, measure and tune,
completed 2026-09-09 as `workq-split.md` item G: the census re-run found the
governor inert behind the yield, and the governor, its threshold, and the
census were retired instead of tuned — the yield (pump to empty, then add)
is the wave's sole backpressure. Two statements are superseded by `workq-split.md` (2026-09-06),
noted in place below: the enqueue-access resolution, and the funnel flush
path. Settled at build: a nested skim submit calls `Governed.Accept` on the
target wave directly from the submitting goroutine (no scheduler hop — an
accept never blocks, so the reason nested dispatches go through the scheduler
does not apply); a top-level skim submit goes through the dispatch seam like
every op (yield, gate, then a one-line `skimPostWork` whose Execute is the
accept), which is all that survives of `skimPostWork`.** This design removes
the separate per-wave skim-result buffer (`skimQueue`, an `rdvq.Queue`) and
routes skim results onto the wave's existing work queue, letting the governor
be the sole backpressure. `skimQueue` is the only `rdvq.Queue` instantiation,
so the change deletes `internal/rdvq/queue.go`, `internal/rdvq/outbox.go`, and
the outbox design docs (`rdvq-outbox-reclamation.md`, `rdvq-outbox-recovery.md`)
outright. It supersedes the uncommitted duty-cycle outbox change (WORKING_NOTES
2026-08-23 / 2026-09-01), which is reverted rather than completed.

## What `skimQueue` is, and the two-hop it imposes

A wave routes completed results to its skimmer through two structures. The
**work queue** (`workq.Accepted`, `wv.workQueue`) is the wave's pump: a
selection pass drains `fresh`, then `postponed`, then accepts new work, and a
worker with nothing to do parks on the queue's `waiters`. The **skim queue**
(`wv.skimQueue`, `rdvq.Queue[boundSkimWork]`) is a separate bounded rendezvous
buffer between result-producers and the pump.

A result travels both. A body that `Submit`s a value creates a `skimPostWork`,
queued on the work queue (`fresh`) or run inline. When the pump runs it,
`skimPostWork.Execute` pushes the underlying `skimWork` into `skimQueue`
(`TryPushBack`). The pump's own `addWorkFn` then pulls that `skimWork` back out
of `skimQueue` (`wave.go:616`, `skimQueue.PopFrontFunc`) and runs the skimmer
handler. So a result makes two hops through two queues — post, then handle —
and the skim queue exists only to buffer between them, with bounded capacity
and backpressure of its own.

That bounded rendezvous is where the cost lives. When a producer cannot post
(no waiting pump, buffer full) it postpones and retries, re-driven by the
queue's `outboxFreed` listener walk. A trace-and-census investigation
(2026-09-01) attributed roughly **90% of all doomed retry attempts** in the
simulation to exactly this: skim-queue-space misses retrying. The buffering
machinery underneath it — the generation-stamped outbox pool, the hint
protocol, `reclaimProbe`, the blocking pacing tier — is `rdvq`'s most intricate
lock-free code, and it is carried for this one buffer.

## The realization: skim wants buffering, not admission-limiting

`rdvq.Queue`'s bounded handoff exists to **limit admission by refusing** — a
producer that cannot rendezvous is pushed back so it does not outrun the
consumer. That is the wrong instrument for skim. The result of an
already-running body is not something to refuse; the body has already been
admitted, and its result must land. What should be throttled is the admission
of *new* bodies when results pile up — and the wave already has the mechanism
for that: the **governor**, which gates a wave's intake while its downstream
(results awaiting skim) is saturated.

So the design inverts the discipline for skim: **buffer results freely, and let
the governor apply backpressure by gating intake.** The bounded buffer, the
refusal, the postpone-and-retry, and the re-drive all disappear; the governor's
downstream counter — today an overflow proxy (it counts producers that could
not post) — becomes the real depth (it counts results awaiting handling), which
is a more honest signal for the same gate.

## The deadlock-freedom invariant

Buffering freely is not merely an optimization here; it is required for
liveness, and the requirement is what forbids a bounded buffer.

A top-level submit is very often made by the goroutine that is also the wave's
sole pump (a `Submit` caller that skims as it goes). Such a submitter first
**pumps until the governor is clear** — draining pending results, decrementing
the depth — and only then adds its own result. A direct-to-skimmer submit works
the same way. The load-bearing property: *once the submitting pump has drained
all it can and found no more skim work, its own add must succeed.* A bounded
buffer could refuse it — full, but there is nothing left to pump to make room,
and no other goroutine will drain it — and the sole pump wedges. An unbounded
buffer never refuses, so the deposit-after-drain always succeeds.

This does not need the add and the drain to be one atomic action. It needs only
that the add is never prevented after the drain decides there is no skim work.
An unbounded FIFO satisfies that by construction.

The submitter-is-not-the-pump case (a pool worker producing a result while a
separate goroutine pumps) needs no special handling: its add also always
succeeds, and the governor gates that worker's *body admission* upstream, not
its result post.

## The design: skim results ride the work queue's `fresh`

There is no need for a second unbounded queue: the work queue already is one.
Route skim results onto `wv.workQueue`.

- A skim result (`skimWork`) is already a `workq.Work` whose `Execute` runs the
  handler (`skimmer.go:341`). Enqueued on the work queue, the pump handles it in
  place — the post/handle two-hop collapses to one.
- Results **enter on `fresh`, not `postponed`.** `postponed` has a precise
  meaning — work that was attempted and could not start, retried each pass; it
  is written only by the requeue door and holds gated work waiting on a
  resource. A skim result arriving to be handled is not retrying, so it enters
  on `fresh` (new work), which preserves `postponed`'s single meaning. If the
  handler is *ungated* it starts on first execution and is done. If it is
  *gated* — a limited skimmer, or a handler whose own downstream submit cannot
  proceed — it returns unstarted and postpones from `fresh` onto `postponed`
  like any gated work; that is correct, because a gated skim handler *is* gated
  work. What never postpones anymore is the skim **post** (below), not the skim
  handler.
- The pump attempts `postponed` (attempted-and-waiting work) before `fresh`
  (new work), as the engine always has, so a gated retry is re-attempted
  before a newly arrived result is handled. (Corrected 2026-09-07: the
  original text had the order backwards, and the difference was
  load-bearing — see the amendment below.)
- The pump's `addWorkFn` loses its `skimQueue` pull and collapses to just the
  park; `skimSelect` (`wave.go`) drops its inbox and outbox cases, keeping the
  work-wait, block, done, and ctx cases.

Backpressure lives entirely in the governor. Its downstream counter becomes the
count of skim results awaiting handling: **increment when a result is enqueued,
decrement when the pump starts its handler.** While the count is at or above a
threshold `N`, the governor gates a wave's top-level submit (and queued
admission); a top-level submitter that is the pump pumps the count down first.
Already-running bodies' results always land regardless of the count — total
depth stays bounded by `N` plus the in-flight body count, exactly the bound the
old model held, minus the retry storm.

The funnel flush path posts downstream through the same governor
(`funnel.go:1092`, `DownstreamWork`), so it folds identically: a flush result is
enqueued on the target wave's `fresh` with the same inc/dec accounting.

> **Superseded 2026-09-06** (`workq-split.md` §C). The site at funnel.go:1092
> registers a flush *body* waiting for an executor hand-off, not a result; it is
> the same overflow proxy the fold retires for skim and is dropped. Flush results
> reach the wave through Submit and the skim door like any other. Top-level
> funnel submits are gated by the governor at the ctxMeta seam, which they were
> not before.

## Amendment 2026-09-07: a nested dispatch's miss lands on `postponed`

*Superseded 2026-09-08 (`workq-split.md` item F): a nested dispatch's miss
is postponed on the scheduler; nothing but skim work lands on a wave's
queue.*

Found by the 3b gate (a stillness; `WORKING_NOTES` 2026-09-07). A skim
handler's nested dispatch runs one registration-free inline try; a miss used
to land on the driving controller's `fresh` queue, with its demand registered
and unattended, to be attempted — and attended — by the driver's next pass.
The old skim queue gave that miss priority over new skim work as a side
effect: results lived in a separate buffer consulted only after `fresh` and
`postponed` were exhausted. With results on `fresh` in arrival order, a skim
item ahead of the miss starts a handler first, that handler can park the
driver (a subjob's blocking submit), and the miss's demand — reserved by a
later fill but never attended — reads to the pool as "owner cycling" and is
never lent to the deeper wait.

Ruled (PN): the miss lands on **`postponed`**. It was attempted and could not
start, which is exactly what `postponed` holds, and the pass retries
`postponed` before it starts any new work. `controller.Queue` is the second
writer of `postponed` beside the sweep's requeue door; the pull's added item
keeps its own fresh door. Rejected: arming the attendant at the nested try
(an inline try carrying the driving controller's listener), which keeps
`fresh` but changes the registration-free posture of the nested try.

## What the fold does to `postponed` (precisely)

The fold does not move skim results off `postponed` — results were never there;
they lived on the separate `skimQueue`. What it removes from `postponed` is the
skim **post** retry. Today a `skimPostWork` that cannot post (skim buffer full)
returns unstarted, so the controller requeues it onto `postponed` and retries
it — the queueSpace doomed-attempt class. Under the fold the post always
succeeds on first try (an unbounded `fresh` never refuses), so skim **posting
ceases to be work** at all: there is no `skimPostWork` to postpone.

Skim **handling** is a different matter and is untouched: `skimWork` is still
work, it enters on `fresh`, and a *gated* skim handler (a limited skimmer, or a
handler whose own downstream submit cannot proceed) still postpones onto
`postponed` like any gated body — correctly, not as churn. What the fold removes
is the skim-*post* retry specifically.

The fold's role in the larger arc below is therefore this: it makes `postponed`
mean *only* "gated work waiting on a resource" — permit-gated bodies and gated
skim handlers alike — with no speculative skim-post retries mixed in. That is
the precondition the follow-on steps reason against.

## The `fresh`-enqueue access — the one open API point

> **Resolved 2026-09-06** (`workq-split.md`). Neither `ForceFresh` reuse nor a
> sibling on `Accepted`: the engine becomes unexported with one `Accept` door, and
> the wave's queue becomes `workq.Governed`, whose `Accept` counts the push toward
> the governor's backlog. The counter's semantics are settled there as the wave
> queue's *backlog* (both fresh doors increment, the engine's post-start Free
> decrements), replacing the "results awaiting handling" framing below. The rest
> of this section is kept as the reasoning that led there.

`fresh` is written today by the controller's own `queueFresh` (intentionally
unexported — the controller owns the accepted-work bookkeeping) and by two
Accepted-level entry points that push directly and wake a worker:
`ForceFresh` (funnel end-of-work flushes) and `Expedite` (due scheduled work).
A skim-result producer runs on an arbitrary goroutine and must enqueue onto the
*target wave's* work queue, so it needs one of these Accepted-level entry
points, not the controller-scoped `ex.Queue`.

`ForceFresh` is precedent for exactly this shape (`q.fresh.PushBack(w)` then
`wakeOrSpawn`), and its own comment already frames it as "backpressure-neutral —
the item already passed admission." A skim result has the same standing: its
producing body was admitted under the governor. **Resolution to settle at
build:** either route skim results through `ForceFresh` as-is, or introduce a
single Accepted method (a `ForceFresh` sibling, or a rename that covers both
uses) that pushes to `fresh`, wakes a worker, and carries the governor
increment — so the depth accounting is minted at the one enqueue seam rather
than bolted on at call sites. The unexported `queueFresh` stays unexported; this
is a new deliberate entry point on `Accepted`, justified by the same discipline
`ForceFresh` already asserts.

## What this deletes

- `internal/rdvq/queue.go` and `internal/rdvq/outbox.go` — `skimQueue` is the
  sole `rdvq.Queue` instantiation, so with it gone the type and its whole outbox
  pool (generation-stamped hints, `reclaimProbe`, the blocking pacing tier,
  `BufferedFunc`) have no users.
- `docs/rdvq-outbox-reclamation.md` and `docs/rdvq-outbox-recovery.md`.
- The uncommitted duty-cycle outbox change and its `fullOutboxCount` counter
  (measured inert on the current tree — it was redundant with the outbox
  machinery it was meant to replace; here that machinery is deleted, not
  patched). Reverted, not completed.
- `wv.skimQueue` and the wave's skim-post dance: `skimPostWork`'s postpone
  branch, its top-level block-and-help-to-post loop, and the `outboxFreed`
  re-drive.
- The census/gauge instrumentation added during the 2026-09-01 investigation.

`rdvq` keeps `Handoff` (the scheduler→executor rendezvous), `Waiters`,
`Listeners`, `Notifier`, `Waiter`, and the inbox machinery — none touched.

## Backpressure re-derivation

The governor threshold `N` is the old bounded-buffer capacity made explicit and
moved to where backpressure belongs. Two behaviors need re-deriving against
depth rather than the postponed-producer proxy:

- **The gate predicate.** Today `upstreamShouldWait` gates while
  `downstream > 0`. With depth as the counter, `> 0` throttles the instant one
  result is unhandled — twitchy where the old ~1–4 buffer gave slack. The gate
  becomes `depth ≥ N`, with `N` a tunable set by measurement.
- **The release.** Today `decrementDownstream` fires `NotifyAll` upstream at
  `count == 0` and on the even-count gradual-release arm. With depth, the
  release fires when the count crosses back below `N` (or a low-water mark, if
  hysteresis proves needed); the gradual-release arm is re-evaluated against the
  new semantics (it was tuned to the dead count).

Expected effect on the measured cost: the ~90% queueSpace doomed-attempt class
disappears at its source (no skim post ever refuses, so none retries), and a
captured pump's undrained results sit quietly in `fresh` rather than
postpone-storming.

## Follow-on simplifications (recorded, not to build past the fold yet)

The fold is the first of three nesting simplifications of the pump's queueing,
each superseding the last. Only the fold is settled to build; the rest are
recorded so the destination is on record, and each is built and measured before
the next is considered.

**1. Epoch-gate the postponed sweep.** Postponed work can only become runnable
when its gating condition changes, and every such change delivers a
notification that bumps the queue's event epoch (`workq.Accepted.epoch`). So a
sweep whose epoch has not moved since the last one that found nothing runnable
may skip `postponed` entirely and do no more than pop one item from `fresh`; a
per-queue watermark (highest epoch swept-and-found-nothing) gates the skip, and
the existing park-commit epoch check backstops the skip-then-epoch-moves race.
This directly retires the gated-retry sweep churn (the other large census
class).

The premise it flips, stated for the record: the conservation model's pillar 1
holds that liveness rests on workers arriving and attempting everything, with
notifications an optimization and a *dropped* notification tolerated because the
sweep re-attempts. Epoch-gating retires the sweep-as-backstop *for `postponed`*
— a dropped enabling notification becomes a liveness bug. Crossing that line is
deliberate (PN, 2026-09-02) and safe only if the guarantee is airtight, which
must be verified, not assumed: an audit that **every** postponed-enabling event
bumps the epoch of the holding queue, with the state change ordered
happens-before the bump (permit completion wakes, governor clears,
`Pool.NotifyCapacity` raises, the scheduled-timer fire, the executor-fallback
re-drive). Any enabler that changes gated state without routing through
`wakeOrSpawn` is a hole. `fresh` keeps pillar 1 unchanged (always attempted);
only `postponed`'s backstop is retired.

*Built 2026-09-13 (the idle proof, `workq.Accepted.idleEpoch`); retired
2026-09-15 with the postponed sweep it gated (`docs/plan/hints.md`, step 3).*
The audit
ran twice: on the scheduler's queue (2026-09-09; one hole, the two flush
kinds postponed with no plant, closed the same day) and again with the wave
queue as a party once gated skim items rested there (2026-09-13; no hole —
every enabler of a gated skim item, a fill by release, fund grant,
distribution, or capacity raise, a refusal, and a forwarded wake's
re-evaluation, reaches the wave queue's relay through the demand's armed
attendant, and the relay bumps before it offers). Rulings at the build:

- *The wake door is split.* `Accept` wakes without bumping — fresh work is
  attempted by every pass, and a fresh arrival during a pass is found by
  the park's confirm under its registration — so a stream of acceptances
  no longer defeats the skip. The relay and `postpone` bump, then wake.
- *The yield's poll is gated too.* The 09-09 note that the poll "always
  sweeps postponed" had no recorded basis; the concern it could have
  covered (a declined completion re-presented by the next sweep) is met by
  the relay's bump preceding the decline. One rule for every pass.
- *A release announces items held across an event.* A shared proof says
  only what its sweeper could see: a peer that swept while this drive held
  an item found nothing and may have proven the queue idle at the very
  epoch of the event that enabled the item. So a drive that hands its held
  items to whoever sweeps next — it starts other work, blocks, ends, or was
  a poll — bumps the epoch when the epoch moved since its pass began
  (`releaseBuffer`). Without it an item enabled while held strands behind
  the peer's proof; the pins are
  `TestController_AnnouncesReleasedItemsHeldAcrossEvent` and
  `TestAccepted_TryExecuteOne_AnnouncesItemsHeldAcrossEvent`, red without
  the bump.
- *A drive that goes around again owes the sweep itself.* A park declined
  because the epoch moved, or because the confirm found an item Ready,
  requeues without announcing and leaves the drive owing a postponed sweep
  (`controller.resweep`): its passes look past the proof until one of them
  proves the queue idle, and a drive that ends still owing pays the debt
  as one bump. The debt cannot be discharged by merely beginning a pass —
  a pass that starts work first has not attempted everything it held, and
  the confirm stops at the first Ready item, so a second enabled item may
  rest beside it unprobed (the seeded still of 2026-09-13, scheduler item
  6841). This was first built as a bump at the decline (cd86a02); the
  census showed it tripled the epoch-triggered re-sweeps, because a bump
  reaches every peer mid-sweep while only this drive needs the sweep.
  Ruled and rebuilt as the local debt the same day (PN, 2026-09-13); the
  pins are `TestController_EndingDriveAnnouncesOwedSweep` and
  `TestController_StartAfterDeclineKeepsOwedSweep`.
- *The proof is written at park-commit and at a poll's end*, as the epoch
  read before the pass's first pop, so a bump during the pass is never
  hidden by it; it only advances.

Rejected: a held-items count to withhold a peer's proof (racy without a
generation of its own); announcing every requeue (defeats the skip, since
every empty sweep ends in a requeue).

**2. Hints at the gating resource — dropping `postponed` entirely.** *(Amended 2026-09-13: ruled and recorded in `hints.md`, which supersedes the three-resource list below — the postpone-reason census found the permit pool the only feeder, the governor is gone, and the executor becomes a backlog rather than a hint. Built 2026-09-13 through 09-15, `hints.md` build sequence.)* The strong
form of epoch-gating: instead of a notification telling a worker to go scan
`postponed`, the notification *carries the specific work item* and delivers it
straight to a worker (onto `fresh`). Then there is nothing to scan and no
central queue to hold gated work — it waits *at the resource that gates it*, and
that resource delivers it when it can proceed. This is the parked
fact-carrying-wake design (2026-08-16, prototyped on the `fact-wakes` branch
through `21799ca`, parked with the note "re-apply only as a measured
optimization"), generalized past the permit pool.

The principle (PN, 2026-09-02): **every gating resource owns its own waiters as
hints.** The permit pool already does this — a gated body registers a demand
*at the pool*, delivered when capacity frees. `postponed` exists as a central
queue only because the other gates re-drive by "wake a worker to re-scan"
rather than "the resource that unblocked delivers the specific work." Put the
hint (or a queue of hints) at each gating resource and the central queue
dissolves:

- Permit-gated → the permit pool's demand (already so).
- Governor backpressure → a hint at the governor's `upstream` notifier.
- Executor hand-off → a hint at the executor's `Handoff.Fallback`.

Each of these resources already owns a notifier; the change is to make its
delivery carry the specific work as payload and land it on `fresh` (the fold's
enqueue seam, now universal: new work, skim results, and re-enabled gated work
all arrive the same way). The `fresh`/`postponed` two-tier collapses to `fresh`
+ park, and the retry-priority tier retires with it — priority-over-new-work was
compensation for *speculative* retry, and targeted hints are not speculative
(the resource says exactly when the work is ready). Cross-admission fairness
stays where it always lived, the permit arbitration stamps.

Two care-points, both known shapes:

- **Multi-resource gating (joint admission).** A body waits at several pools at
  once; it is hinted at each, whichever unblocks delivers it, it re-checks, and
  if still short elsewhere it re-attaches to the still-short resource — one
  bounded wasted attempt per premature delivery (the 08-16 bound). This is
  already how joint retry works; hints only make each attempt targeted.
- **Lifetime.** A body held only by hints at its resources, not by a central
  queue, must stay reachable and pooled-alive across the wait — held by its
  handle, referenced by each resource's hint. The watertight-refcounting
  discipline, and where the 08-16 prototype's care went.

**Sequencing.** Build the fold first and measure (census re-run + skim tail
latency). Then epoch-gate and re-measure the gated-retry churn. Then, only if
the residual warrants it, hints-at-resources — gated by a postpone-reason census
*after* the fold that confirms which gates still feed `postponed` and that each
is made hint-deliverable by placing its hints at the resource. Each step
supersedes the last, so a later step may delete machinery an earlier one added.
## Rejected alternatives

- **A bounded buffer sized by a duty-cycle counter** (the 2026-08-23 change):
  keeps the refusal/postpone/re-drive machinery and only re-sizes it. Measured
  behaviorally inert on the current tree (identical capacity, allocations, and
  speed to the old gate across 1–8 consumers, burst, and serial workloads),
  because the counter was redundant with the outbox pool it was meant to
  supersede. The right move is to delete the pool, not tune it.
- **A single atomic-pointer slot (capacity 1)**, CAS-in / Swap-out: viable and
  far simpler than the outbox pool, and it does make the buffer pollable. But it
  is still a bounded buffer with its own backpressure, still a second structure
  beside the work queue, and capacity 1 makes the governor twitchy. Folding into
  the existing `fresh` needs no new structure at all.
- **A bufferless `Handoff`**: breaks `TryPump`. The non-blocking skim drain polls
  for a produced-but-unhandled result; in a pure rendezvous a result exists only
  while a producer is *blocked* mid-handoff, but skim producers never block (they
  postpone), so there would be nothing to poll. Buffering is load-bearing for the
  poll semantics.
- **A separate unbounded `nbcq` skim buffer**: correct but redundant — the work
  queue is already an unbounded `nbcq` buffer with a pump, waiters, and
  register-then-recheck. A second one duplicates all of it.

## Verification

- **Deadlock-freedom**: the sole-pump submitter always deposits after draining —
  a pin at minimal concurrency (a single goroutine that is producer and pump)
  submitting past the governor threshold; it must not wedge.
- **Governor accounting is watertight**: every enqueued skim result is matched by
  exactly one handle-time decrement, including teardown (a wave torn down with
  results still in `fresh`) and cancellation. The Done-implies-queues-empty
  contract must extend to cover a nonzero skim-result depth being drained or
  settled at teardown. Model the inc/dec as a conserved quantity checked at
  quiescence (depth == 0 when the wave is Done).
- **The census re-run**: on the folded tree, the queueSpace doomed-attempt class
  should collapse. Re-run the sweep census (default and `zerodelay,skimsubjob`)
  and compare against the 2026-09-01 baseline.
- **Tail latency**: the primary signal. A skim benchmark — cross-goroutine
  produce/consume on realistic scatter-gather shapes — comparing the folded tree
  against the current outbox-pool tree, p99/max primary, throughput secondary. It
  also sets `N` (the governor threshold) and the release hysteresis. Pinned
  protocol per `BENCHMARKING.md`.
- **The full `-race` simulation gate**: this is concurrency-sensitive work; a
  large `TestBySimulation -race` batch at the full configuration must be green
  before commit (DEVELOPMENT.md; the checkpoint exception is retired).

## Build sequence (gut-first, checkpointed)

1. **Clear the tree for the fold.** The duty-cycle outbox change, its
   `fullOutboxCount` counter, and its pins are reverted (done 2026-09-02) —
   they are inert and sit in `queue.go`, which this design deletes. The census
   instrumentation (`workq.Census`, `rdvq.Stats`, the sweep/postpone/mint
   counters, the sim print) is **kept live through the measurement phase** so
   the fold and each follow-on can be measured on the same axes, and removed
   only before the final commit. It must be absent for the pinned tail-latency
   benchmark (its hot-path atomics pollute the primary metric): run that from a
   census-free worktree.
2. **Add the enqueue seam**: the Accepted-level `fresh`-enqueue entry point
   (ForceFresh sibling or generalization) carrying the governor increment; wire
   the handle-time decrement at the controller's start seam. Governor gate
   predicate → `depth ≥ N`, release → below-`N`. Unit-test the accounting.
3. **Route skim results through it**: `skimWork` enqueues on the target wave's
   `fresh`; `skimPostWork` collapses to enqueue/inc/Starting/done — delete its
   postpone and block-and-help-to-post branches. Fold the funnel flush path the
   same way. Gut `skimQueue` to a vestigial no-op first if it eases the seam,
   then remove it.
2 and 3 land green at each checkpoint on package suites and root `-short`.
4. **Delete `skimQueue`, `rdvq.Queue`, `outbox.go`, and the outbox docs** once no
   references remain; drop `skimSelect`'s inbox/outbox cases and the pump's
   `addWorkFn` skim pull.
5. **Measure and tune**: the census re-run, the skim tail-latency benchmark to
   set `N` and hysteresis, then the full `-race` sim gate. Commit only when the
   gate binds. *(2026-09-09: the census re-run retired the governor instead;
   `workq-split.md` item G.)*

## Open points

- ~~The `fresh`-enqueue access resolution~~ — resolved by `workq-split.md`
  (2026-09-06): `Governed.Accept`.
- ~~`N` and the release hysteresis~~ — the governor is retired
  (`workq-split.md` item G, 2026-09-09).
- ~~The gradual-release (even-count) governor arm~~ — retired with the
  governor.
- ~~Whether `skimPostWork` survives at all~~ — settled 2026-09-07: nested
  submits enqueue directly; the top-level post survives as the one-line Work
  the dispatch seam runs after the gate.

