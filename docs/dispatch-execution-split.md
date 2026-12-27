# Dispatch/Execution Split

Status: built. Its permit parts are superseded by `docs/plan/directed-delivery.md`.

**Status when written: design, not yet implemented.** This document records the
dispatch/execution architecture arrived at through design discussion: a clean
separation of the goroutines that run blocking user bodies (**executors**) from the
goroutines that own admission, queues, and scheduling (**managers**). It supersedes
the goroutine-level block-and-help and the *eager* limiter suspend/reclaim protocol
of `limiter-suspend-resume.md`. The permit *allocation* model that rides on this
split — caches, the locality-ordered acquire, idle-stealing, cache-don't-return — is
specified separately in `permit-core.md`; this document covers only how the split
shapes, and is shaped by, that model. It deliberately keeps the load-bearing
constraints of the limiter design (intake/drain split; the narrowed skim-cycle rule
— you cannot skim a wave you are part of) and its scheduler/resource layering.

## The problem it solves

Every intermittent nested-drain deadlock we have chased traces to one conflation:
**a single goroutine does both the framework bookkeeping (admission, permits,
queue management) and runs the blocking user body.** A pool worker pulls a body,
the body re-enters the framework — `Launcher.Submit`, a synchronous
`CloseAndSkimAll` on a sub-wave — and *blocks*. Because that goroutine was also
the thing draining queues and admitting work, blocking the body blocks the
dispatcher too, and the system can wedge with every worker parked inside a body
and nobody left to make progress.

The symptoms we kept patching — block-and-help and its hand-scoped re-entrancy
rule, the nil-demand skim queue's starvation, the spawn token pinned across a
blocking body, the vacate/replacement subtleties — are all downstream of that one
conflation.

## The split: managers and executors

Two pools, separated strictly by concern:

- **Executor pool** — runs user bodies and *nothing else*. An executor is
  *allowed* to block: that is its job. It scales on demand for ready bodies.
- **Manager pool / scheduler** — owns the work queues, admission, permits, and
  scheduling, and **never runs user code**, so it never blocks indefinitely.

Flow: a body submits new work to the managers; a manager, when it has work that
is *ready* (admitted — permits and governor satisfied), hands it to the executor
pool.

**The always-live-dispatcher invariant.** Because managers never run user code,
there is always a goroutine making progress admitting ready work, no matter how
many executors are parked inside blocking bodies. The old deadlock was only
possible because dispatch and execution shared goroutines; separating them makes
that class of deadlock impossible by construction. Demand-driven executor scaling
remains — "ready body, no free executor → spawn" — but its demand signal is now
produced by an always-live source, so it can never be lost the way it was when the
producers were themselves blockable.

block-and-help does not vanish so much as become *safe by construction*: a
goroutine draining wave W only ever skims W's own queue, while W's bodies run on
the executor pool. It can never wander into the global executor queue and
re-enter itself, because it never touches that queue.

## Submits and backpressure

Skimmers **must** run serially, and they run **on the draining goroutine** — the
one that called `Skim`/`SkimAll`/`CloseAndSkimAll` for that wave. Keeping skim
there preserves the ordering contract and a free backpressure channel: the
goroutine that submits top-level work also skims as it goes, so a producer
literally *is* its own consumer and cannot outrun it. There is exactly one serial
skim consumer per wave.

*(Amended 2026-08-23, PN: goroutine identity is not the contract. A wave's
skim bodies may run on any goroutine that calls into the wave from outside
it — a `Skim`/`Drain` caller or a `Submit` caller relieving backpressure —
and a goroutine inside one of the wave's own bodies is never eligible.
Serialization is guaranteed only when the caller ensures a single such
goroutine; `programming-model.md` §"Who runs a skim body" is the current
statement. The backpressure channel described here is unchanged.)*

Three kinds of submit, differing in where they block:

- **Top-level submit** (from the draining goroutine): skims-as-it-goes and hits
  the governor/permit gate. Blocks the draining goroutine, which keeps skimming.
- **Nested same-wave submit** (a body scattering more work into its own wave):
  **queues** to the manager, non-blocking; the body races on, the manager admits
  it when the governor and permits allow. Backpressure on these is applied at
  *admission* (held un-admitted), not by blocking the executor.
- **Sub-wave drive** (a body creating and draining a sub-wave): a *top-level
  submit with respect to that sub-wave* (the executor becomes that sub-wave's
  serial skimmer) and merely a *blocked executor* to the parent wave, which the
  parent's executor pool scales to cover.

The **governor** (retired 2026-09-09 — the top-level yield is the wave's sole
backpressure; `plan/workq-split.md` item G) survives unchanged in purpose: it
shuts down top-level submits when the pipeline is clogged — at skimming capacity, or blocked waiting for
permits. Its mechanism is the existing downstream backpressure counter; the only
change is that the relief path (consuming skim) is guaranteed by the always-live
managers feeding executors, not by the blocked producer helping.

## Permits: managed off the executor, allocated per `permit-core.md`

The split's rule for permits is simple: **the executor never manages them.** It
requests the permits its body needs, runs, and parks; all allocation logic — the
caches, the locality-ordered acquire, idle-stealing, the cache-don't-return flow —
lives below that request interface and is specified in `permit-core.md`. That
document carries the model and its central result: the permit core is
**deadlock-free per-limiter, with no cycle graph and no global coordinator**, so
this split can lean on "a ready body's permits resolve without a cross-cutting
wedge" without itself reasoning about permit cycles. (It is what retired the
earlier draft's hold-through-park-plus-cycle-breaker machinery; that history lives
in `permit-core.md`.)

What *this* document owns is how the split **drives** that acquire, in two modes
that differ only in what they do on a miss:

- **Manager-side, at admission — non-blocking.** A manager makes a body *ready* by
  running the acquire without its waiting step (own cache → ancestor → free Resource →
  steal): on success the body is handed to an executor; on a miss the work is held
  un-admitted and retried when a permit frees. The manager never blocks, so the
  always-live-dispatcher invariant holds.
- **Executor-side, mid-body — blocking.** A driving executor that parked (lending
  its permits while blocked-waiting on a sub-wave) must **reacquire** to resume
  computing — to run a skim handler, or to return from the drive. That reacquire is
  the full acquire *including* the waiting step: the executor may block, which is
  exactly what executors are for, and the pool scales another executor to cover the
  parent wave. (See `permit-core.md`, "Driving is an alternation.")

So one primitive is *postponing* on the manager and *blocking* on the executor —
the routing the eager design tangled into `ExecuteOrWait`, now cleanly divided by
which pool runs it.

## Cross-limiter joint admission (no user-facing coordinator)

The permit core needs **no global coordinator for deadlock-freedom** — idle-stealing
is per-limiter and local (`permit-core.md`). Joint admission of a multi-limiter
`WithLimits` set splits by discipline:

- **Ordered (default, no object).** Acquire the set in a single **global canonical
  order** (a process-wide limiter sequence) — deadlock-free by lock-ordering, fully
  automatic, no per-set or per-group object, and no user-facing coordinator. This is
  the only discipline v1 needs.
- **Prioritized (deferred).** Cross-op priority + starvation-avoidance (withholding)
  is the one thing that needs a central decision-maker, because it must see all
  pending demand. It is a single **internal global arbiter**, never a user-constructed
  type.

When the prioritized arbiter is built it must not become a global lock per acquire:

- An **uncontended acquire/release** touches only *that limiter's own* per-limiter
  state — its cache counters, the per-wave governor counter, a push to the executor
  queue. It scales per-limiter and never serializes across limiters or cores.
- Only **cross-limiter** work — the multi-limiter atomic-fit (the prioritized
  whole-vector grant) — routes through the arbiter, and only under saturation, which
  scales with permit pressure, not core count. Disjoint vectors never meet in the fit
  decision, so one global arbiter needs no user-defined grouping.

So the part that wants to be **single-writer** is the prioritized coordinated state
(the atomic-fit, the withholding policy): one owner turns locks-and-races into plain
sequential code, and it is **not** the dispatch hot path. Route only blocked
multi-limiter *prioritized* admissions to it; let per-limiter and ordered acquires
run in parallel.

## Infeasible demand: never hang on it

A permit demand that can never be satisfied is just another silent deadlock, so it
gets the same treatment as everything else here — surface it, do not wait on it.
Two cases, opposite answers:

- **`W > total capacity`** (can never fit, any amount of waiting). Detected at
  admission (the scheduler knows capacity and computes the demand). If the weight
  is **static** (fixed per op), it is a misconfiguration — **panic**, ideally
  caught at op construction like the `WithLimits` checks. If the weight is
  **data-dependent** (e.g. bytes from the work item), it is a runtime condition —
  **fail the unit with a distinct error** so the caller can reject/split/route the
  oversized item; panicking on bad input would make the library brittle. Never
  "allow anyway" — overcommit silently breaks the guarantee the limiter exists to
  provide.
- **`W ≤ capacity` but unsatisfiable right now** (blocked by contention).
  *Not* a failure case — the permit core gets there (free → steal idle → wait, per
  `permit-core.md`; withholding/ordering when the deferred multi-limiter coordinator
  is in play). Failing or panicking here would turn solvable contention into a
  spurious error. Wait; rely on the deadlock-free machinery. The only thing
  forbidden is silently waiting forever.

(The "satisfiable only alone" request — `W ≤ C` but needing the whole Pool — is not
an allow-over-capacity case; it is the prioritized scheduler's withholding/
anti-starvation path granting it once everything else clears.)

## Relationship to the limiter design, and what changes

This design **keeps**, unchanged and load-bearing:

- **Permits are held by bodies, never by a scheduler.** Every body kind may carry
  limits (`docs/plan/gated-drain-side-ops.md`, 2026-09-12, which retired the
  earlier "limiters gate intake, not drain" rule): the gate runs on the dispatching
  side and the permit crosses to the body, so a scheduler worker never waits on one
  — which is what the always-live-managers story leans on.
- **You cannot skim a wave you are part of** (narrows the former blanket skim-gather
  ban): a body may not skim its own wave or any ancestor (its `parentWaves`) — the
  single condition that closes a skim-drive cycle (a reentrant self-wait, or a
  cross-goroutine ancestor cycle). A skim handler *may* now drive an independent
  sub-wave (which it is not part of); concurrent drives of independent waves are
  allowed (the caller must keep skimmers concurrency-safe). `Try*` is unrestricted.
- **The scheduler/resource layering**: schedulers are the closed set (direct,
  ordered, prioritized) carrying the protocol; resources are the open extension
  point (semaphore, memory, rate, weighted), each a small accounting object.

This design **changes**:

- **Eager suspend/reclaim → the hierarchical permit cache** (`permit-core.md`). The
  two-class park rule and its bracket/reclaim machinery on the body path are retired;
  permits are held through parks and cached idle rather than suspended, and the only
  give-back is an idle *steal* by a cache that genuinely needs the permit — no
  suspend, no eager release, no cycle-breaker.
- **Per-op / per-domain scheduler → a per-limiter permit core, no coordinator.** The
  core is deadlock-free per-limiter on its own; `WithLimits`'s "all limiters resolve
  to one scheduler" applies only to the **deferred** multi-limiter joint-acquisition
  feature, where a single coordinator (process-global or per-group) owns the
  atomic-fit.
- **Terminology.** That doc's "reservation" is a *PriorityScheduler withholding
  policy* and is unrelated to anything here; this design speaks of *caches*
  (`held`/`inUse`) and *deltas*, never a "reservation," to avoid the collision.

## What this deletes

- the goroutine-level **block-and-help drive loop** and its re-entrancy rule;
- the **eager suspend/reclaim** body-path protocol (bracket, re-entrancy no-op,
  help-shaped reclaim) — replaced by the permit core's cache-and-steal flow
  (`permit-core.md`), which never suspends;
- the **nil-demand skim queue's** starvation case (always-live managers feed
  executors, so the relief path is never unfed);
- the **spawn-token-through-body** hazard and the vacate/replacement subtleties —
  executors are *meant* to block, and the pool scales under an always-live producer;
- **cross-cutting permit coordination on the deadlock path** — there is none; the
  per-limiter core is deadlock-free, and the only coordinator (for the deferred
  joint-acquisition feature) is off the hot path entirely.

## Open / next

- The permit core (caches, acquire, idle-steal) is specified and has its own
  build/model-check plan in `permit-core.md`, "Open / next". This document's
  remaining work is the **dispatch side**:
- Map the **manager and executor pools** onto the existing `worker.Pool` +
  `workq.Queue`: who admits (manager, non-blocking acquire) versus who runs and
  reacquires (executor, blocking) — the two drive modes above — and how demand-driven
  executor scaling reads its signal from the always-live managers.
- Place the **governor's per-wave gate** around the manager admission path (it
  shuts down top-level submits when the pipeline is clogged at skim or permit
  capacity).
- Sequence the migration off the live eager code in `limiter.go`
  (`directRequest`/`reclaimRequest`/`suspendForEpisode`) without a flag day.
