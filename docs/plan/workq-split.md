# The workq Split — Two Queues Over One Engine

Status: built (708db9d).

**Status when written: design settled 2026-09-03 through 2026-09-06 with PN; build in
progress — step 1 (B) landed 2026-09-06 (e82855c), step 2 (D + E's driver
items) 2026-09-07 (4dae93b), step 3a (the governor, C without the fold)
2026-09-07 (29d73bc), step 3b (the fold: skim work through `Accept`,
`rdvq.Queue` and the outbox pool deleted) 2026-09-07, with one amendment
found by its gate — a nested dispatch's miss lands on `postponed`
(`skim-buffer-fold.md`, amendment 2026-09-07).**
This design reshapes `internal/workq` so that it exports exactly two queue
types, each shaped for its one owner, over one unexported engine. It grew out
of the skim-buffer fold (`skim-buffer-fold.md`): that design needed a place to
put the fresh-enqueue seam and the governor's new counter, and the search for
that place showed that the package's one exported queue, `Accepted`, was
carrying the union of two owners' needs plus a gate stack built for one caller.
The split resolves the fold's open API point and supersedes two of its
statements (the funnel flush path and the enqueue-access resolution), noted in
place there.

The rulings recorded here were made one seam at a time, in the order of the
sections below. The date on each is the date it was settled.

## The concepts

**The engine.** A work queue in this package is a pump over two nbcq queues,
`fresh` and `postponed`, with a waiter set for workers that find nothing to do.
A selection pass drains fresh, then postponed, and parks. Everything about
notification conservation — the relay listener, held notifications, the event
epoch, the settle rules in the controller — lives in the engine and is not
changed by this design. The engine is what both owners share.

**Two owners with disjoint needs.** There are exactly two instantiations. The
*scheduler's* queue admits work: its new work arrives through a rendezvous
intake, and it owns the only *timed* work in the system, funnel flushes with
deadlines. The *wave's* queue is the wave's pump: its new work is skim
handling, and it owns the only *governor*, the gate that holds a top-level
submitter while the wave's own backlog is high. Neither owner uses any of the
other's features. That disjointness is the reason for the split: an engine
that carries both carries dead weight in every instance, and an API that
exposes both lets either owner reach a feature that is not its own.

**The driver contract.** A work item runs under a *driver* that tells it what
it may do when a resource it needs is busy. There are two drivers: the
engine's controller, which postpones and retries, and an inline one-shot
driver, which either reports failure or blocks. The contract a work item sees
is one interface with two questions — may I register, may I block — and the
work answers by its own resource (see D for why it is two questions and not
one enum).

**Backlog.** The governor's quantity is the wave queue's backlog: work queued
on the wave's own queue that has not yet run. After the fold every item on that
queue is such work, so the count is kept at the engine's doors and its one
exit, with no cooperation from the work items.

**Release by chain.** The governor's waiters are top-level submitters, each
seeking one admission against a counted threshold. They are released one at a
time: the crossing wakes one, and each admitted or departing party wakes the
next, until a woken party finds the gate closed again and parks. This is an
amendment to the notification model's unreserved-resource rule, recorded in
`docs/notification-conservation.md` (2026-09-06).

## The shape

```
workq (exported)                      workq (unexported)
──────────────────────────────        ──────────────────────────────
Scheduler ─── owns ───► accepted      accepted: fresh, postponed,
  Accept, Postpone (the doors)          waiters, relay, held
  delayq + timer (timed family)         notifications, epoch,
  ForceFresh, Reschedule,               controller pool, spawn hook,
  ClaimForFlush                         nil-able backlog counter
                                      controller: the pass, the
Governed  ─── owns ───► accepted        conservation protocol,
  upstream Waiters (blocked             implements Execution
  submitters), threshold
  Admit (the gate), Accept            Inline: the one-shot driver
  (the counted push)                    (Run may block, Try may not)

Execution (interface: MayBlock, Listener)   Work   AddWorkFunc / AddWorkResult
```

*Amended by item G (2026-09-09): `Governed` is gone. The engine is exported
as `Accepted` and is the wave's queue as it stands; its postpone push is
unexported, so `Scheduler.Postpone` is the only postpone door.*

## A. The pull interface and the engine's boundary (2026-09-03)

### Old

The engine asked its owner for new work through `AddWorkFunc`, a four-parameter
callback (`ctx, queueFn, waiters, confirmWaitFn`) with two calling modes: a nil
waiter set meant "probe without blocking", a non-nil one meant "park here". A
second type, `TryAddWorkFunc`, served the non-blocking entry point
`TryExecuteOne`. Items reached the engine through the `queueFn` parameter, the
controller's `queueFresh`, which was also installed as `ex.Queue` for nested
dispatches.

The scheduler's probe was a no-op (its intake Handoff has no non-blocking pop).
The wave's probe popped one item off `skimQueue`; its park nested the skim
queue's pop inside the waiter registration inside, optionally, a block point
with a deadline timer, threading eight parameters through
`addWorkWhileMaybeBlocking` to a select over seven channels.

### The pivot

After the fold the wave's `skimQueue` is gone, so its probe has nothing to pop.
Both probes are then no-ops: the engine never gains work from a probe, only
from a park, and only the scheduler's park can produce an item. The pull has
one live mode.

### New

The owner supplies only the select body. Registration on the engine's waiter
set and the confirm (`shouldStillWait`) are the engine's own business.

```go
// AddWorkFunc is the owner's select at the engine's park. It receives the
// notification channel of the registration the engine just made and
// reports what ended the park.
type AddWorkFunc[N Notification] func(ctx context.Context, notificationCh <-chan N) AddWorkResult[N]

// AddWorkResult is what ended a park; the zero value is "nothing happened"
// and the engine sweeps again.
type AddWorkResult[N Notification] struct {
    added        Work[N]
    notified     bool
    notification N
    err          error
}

func (r *AddWorkResult[N]) Added(w Work[N])  { r.added = w }
func (r *AddWorkResult[N]) Notified(n N)     { r.notified, r.notification = true, n }
func (r *AddWorkResult[N]) Failed(err error) { r.err = err }
```

*(Item F, 2026-09-08, deleted `Added` and the `added` field: no park produces
work.)*

The engine's park becomes one call: `waiters.WaitFunc(shouldStillWait,
func(ch) bool { r = addWork(ctx, ch); return r.notified })`, then `queueFresh`
on any added item. `TryAddWorkFunc`, `TryAddNew`, and the nil-waiters mode are
deleted; `TryExecuteOne(ctx)` takes no callback and is just the pass;
`ExecuteOne(ctx, addWork, onSecure)` keeps its shape with the new type. A nil
`addWork` ends the drive with `ErrEndOfWork` when the pass finds nothing, as
today.

The scheduler's select has four cases (inbox, notification, idle, ctx). The
wave's skim drive selects over the notification, wave done, and ctx; its
block-and-help nests the block point's registration inside the select body
exactly where it sits today, keeping the register order (work waiters outer,
block point inner). `addWorkWhileMaybeBlocking` and the `PushQueueFunc` around
it go; `blockingWorkAdder` survives only as the carrier of the block point's
three values.

**Why `notified` is a bool and not `IsZero` on the notification.** The bool is
`rdvq.Waiters.WaitFunc`'s inbox bookkeeping: it decides whether the inbox is
marked emptied. The zero notification is a legitimately delivered value —
every nudge is `wakeOrSpawn(*new(N))`, and `rdvq.Notification` defines the zero
value as the valueless wake — so a received nudge and no wake are the same
value. `Notified(n)` sets both fields together so the two-field truth cannot
drift, and the bool never appears in a signature.

**Vocabulary.** `Notified` and `notification` pair with the sender's verb
(`Waiters.Notify`) and the value's type (`Notification`). "Wake" is the
permits instantiation's name and the older wave-code word; the scrub of the
rest of the code, permits included, is a TODO item (Tier 3), not part of this
design.

### The engine's boundary

The engine keeps: the two nbcq queues, the waiter set, the relay listener, held
notifications, the epoch, the spawn hook, the controller pool. It keeps `Init`,
`Reset`, `ExecuteOne`, `TryExecuteOne`. It gains one exported door for pushes
made outside a drive, which both owners need (the scheduler for forced and due
flushes, the wave for skim work) and which is today's `ForceFresh` body:

```go
// Accept queues w as fresh work and wakes a parked worker, or spawns one on
// a spawn-capable queue. Backpressure-neutral: w already passed whatever
// admission its owner applies.
func (q *accepted[N]) Accept(w Work[N])
```

The controller's `queueFresh` stays as the in-drive door with the excess-fresh
rule (wake only past the first item, because the running worker takes that
one); it serves the scheduler's added item, nested-dispatch misses through
`Execution.Queue`, and nothing else once item B lands.

The engine is unexported (`accepted`). Its only external references were the
two that become `Governed`, and every workq test is in-package.

## B. The timed family moves into the Scheduler (2026-09-03)

### Old

`Accepted` carried a delayq of `ScheduledWork`, a queue-owned timer with its
mutex, and eight methods. Live callers outside the package: `ClaimForFlush`
(funnel.go), `Reschedule` (funnel.go), `ForceFresh` (flowinst.go, funnel.go).
`Schedule`, `Remove`, `Expedite`, and `DrainAllScheduled` had test callers
only. The engine's pass drained due items at three points (`ExecuteOne` and
`TryExecuteOne` at pass start, `shouldStillWait` before the park); the timer
did not drain, it woke a worker to drain.

### New

The Scheduler owns the delayq, the timer, and its mutex, and **the timer
drains**: its callback pops the due items, calls `Accept` on each, and re-arms
for the next deadline. `Reschedule` and `ClaimForFlush` delegate to the delayq
as now; `ForceFresh` is `accepted.Accept`. The engine knows nothing about
time: `drainScheduled`, `scheduledScratch`, `wakeScheduled`,
`armScheduledTimer`, `scheduledDeadlineFired`, and the scheduled state leave
it, and the four dead methods are deleted with their tests retired or moved.
`timed.go`'s `ScheduledWork` types stay as the Scheduler's API.

Why nothing is lost at the three drain sites:

- *Pass start.* A due item now waits for its timer rather than for whichever
  worker sweeps first. That is Design B's own intent (workers carry no
  deadline timers); the in-pass drain was a second path to the same item.
- *Pre-park re-drain.* It guarded a deadline that became due between the
  pass's drain and the park's registration. With the timer as the only drain
  that case is an `Accept` racing a park, which register-then-recheck
  covers: `Accept` notifies, and the parking worker's confirm sees fresh.
  *(Since 2026-09-13 `Accept` does not bump the epoch — the epoch counts
  events that can make postponed work runnable, and fresh work is attempted
  by every pass; the confirm's fresh pop under the registration is the
  cover.)*
- *Batch spawn.* Due items went through `queueFresh`, so a batch tripped one
  excess-fresh spawn. Through `Accept` each due item fires its own
  wake-or-spawn — the parallel sweep the old comment asked for, at one wake
  per item. Flush bursts are not the hot path.

Cost: the drain runs on the timer's goroutine. It is a delayq pop loop and
nbcq pushes, no user code. The Scheduler is never reset, so `Reset`'s
scheduled-work assertion goes with the family (to be verified at build).

## C. Governed (2026-09-06; retired by item G, 2026-09-09)

### Old

`Governor` held an upstream `rdvq.Notifier` (waiters plus listeners) and a
downstream counter. Its `Execute` wrapped `ExecuteOrWait` with a `WaitBehavior`
built from the wave's cached `protoBB`; `ExecuteOrWait` looped while
`ShouldWait`, with three exits: CanListen false returned unstarted; a nil
block function planted the listener and returned unstarted; otherwise it
blocked against the governor's waiters and looped. `blockConfirmer` re-checked
and fired `ex.Blocking` once. The single caller, `launcherScatterWork`,
called `ShouldBlock` itself first and entered the governor only when it
returned a block function, that is, only for a top-level dispatch on the
wave. Downstream registration was `DownstreamWork.Waiting` at the skim-post
miss and before the funnel's blocking executor hand-off; `Close` at Free.

### The pivot facts

1. **The plant-and-postpone branch was dead by construction.** The launcher
   entered the governor only when `ShouldBlock` returned non-nil, and
   `ExecuteOrWait` asked the same function with the same context. The short
   simulation census agreed: zero governor postpones against 44,028 pool
   postpones. No one ever planted in the governor's listener set.
2. **Two live outcomes.** CanListen false (the TrySubmit path) returned
   "cannot" at once; CanListen true (top-level Submit) blocked and helped.
3. **One gate, one caller, one shape.** The behavior structs and the
   function-returning function made `ExecuteOrWait` generic over a case with
   one instantiation.
4. **Only the launcher was gated.** A top-level funnel `Submit` got the yield
   but never the gate; the funnel touched the governor only to add pressure
   while its flush body waited for an executor (funnel.go:1092). The fold
   design's statement that this site "folds identically as a flush result"
   was wrong: it registered a body waiting for an executor, not a result.

### New

One exported type composing the engine by explicit delegation, exposing
`Init`, `Reset`, `ExecuteOne`, `TryExecuteOne`, and two governed doors. The
wave's separate governor field and `protoBB` go.

```go
type Governed[N Notification] struct {
    accepted  accepted[N]
    upstream  rdvq.Waiters[N] // blocked top-level submitters; no listener set
    threshold int32           // tunable; the gate closes at backlog >= threshold
}
```

**The gate.** Amended at build (2026-09-07, PN): the gate is only a gate.
At its one call site, the top-level branch of the ctxMeta seam under the
inline driver, the post work is never queued (a miss blocks or reports), so
`Admit` needs nothing of the work; `ex.Blocking` is a no-op on `Inline` and
"may block" is known at the seam (true for `Run`, false for `Try`); and
today's `ExecuteOrWait` ran the work only after its loop ended and never
re-gated. So the seam reads: yield, `Admit`, then `driver.Run` or `Try`. A
nil block means "do not block". No deadline: only `TrySubmit` carries one and
it never parks, so the blocking path parks with a zero deadline as before.

```go
// Admit holds a top-level submitter while the gate is closed. With a nil
// block it reports at once; otherwise it parks at block, the caller's park
// in the upstream waiter set, re-checking after each notification, and
// after a park every exit — admitted or error — wakes the next parked
// submitter (release by chain).
func (g *Governed[N]) Admit(ctx context.Context, block BlockFunc[N]) (admitted bool, err error)
```

The park's confirm is `backlog.gated` itself, a method value on the queue,
so the pooled confirmer is gone with the rest of the gate stack. `WorkFunc`
is deleted; its doc comment (the register-then-confirm contract, "call
Starting only if you will run") belongs on `Work.Execute`. The permit gate
stays a `Work` decorator (`limiterScatterWork`) because on the scheduler
route — a nested submit posted from an executor body — the post work *is*
queued and postponed, and that decorator rides with it.

**Where the gate is called.** Not from a per-op wrapper. All three ops reach
the top-level branch of `ctxMeta.ExecuteNowOrQueue`, which already knows the
dispatch is top-level and already runs the yield there; `Admit` is called at
that seam, gating launcher, funnel, and direct skimmer submits uniformly, and
`launcherScatterWork` is deleted. `TryExecuteNow` makes the same call with a
Return driver, so a gated TrySubmit reports "cannot" at once. The record for
gating the funnel: the comment at funnel.go:1031 states the intent that
"funnel backpressure is unified with the rest of the wave's sources"; the
registration at 1092 was the proxy for it and is dropped. A flush is user code
and may submit any number of values to a skimmer, so a funnel submitter drives
backlog as unboundedly as a launcher does, and the yield alone does not cover
it (it runs only ready work, so gated skim handlers leave a backlog it cannot
clear). The fold design already states the rule for every top-level
submitter: pump until the governor is clear, then add, and names the direct
skimmer submit as working the same way.

**The counted push.**

```go
// Accept queues w for handling on fresh, counts it toward the gate, and
// wakes a worker.
func (g *Governed[N]) Accept(w Work[N])
```

Plain `Work`, no marker interface. The backlog count is kept inside the
engine: every entry door (`Accept`, the pull's fresh door, and the
controller's postpone door for a nested miss — `skim-buffer-fold.md`,
amendment 2026-09-07) increments when the engine's nil-able counter is set, the engine's single post-start `Free`
decrements, and `Reset` asserts zero — the teardown check the fold asks for.
A gated handler that postpones stays counted until it runs, which is correct:
it is still backlog. `DownstreamWork`, `Waiting`, `boundSkimWork`, and the
governor half of `boundFunnelWork` go.

**Release.** Gate at `backlog >= threshold`. The decrement that crosses back
below wakes **one** parked submitter; every exit from `Admit` after a wake
wakes one more; a woken party that finds the gate closed again parks and
forwards nothing. The even-count gradual arm is retired: it softened the herd
a broadcast created, and the chain admits one body per check instead.
Hysteresis, if the tail-latency benchmark asks for it, is a low-water field
beside `threshold`.

**Why chain and not broadcast.** With K submitters parked, a broadcast admits
all K at once (overshoot K); retiring the gradual arm while keeping broadcast
would make the herd worse than today. Wake-one *alone* can stall: if the one
admitted body submits nothing to a skimmer, no decrement comes and the other
K-1 sit parked with an empty queue. The chain closes that by making the
forward part of the gate's every exit — the same forward-on-every-exit
discipline the conserved-wake protocol uses, applied at the gate rather than
on the value, since the governor's notification is the zero value. The
deviation from the unreserved-resource rule is justified in the amendment:
the governor is the one case where "satisfied" is decidable at the site (one
counter against one threshold), and its waiters are distinct admissions
competing for a counted allowance, the reserved-resource shape.

## D. The driver contract (2026-09-06; amended 2026-09-07)

### Old

`Execution` was a by-value struct of two callbacks (`Blocking`, `Starting`),
two registration fields (`Listener`, `CanListen`), a door (`Queue`), and a
hidden started-flag reader. The controller filled it from cached closures
(`controller.Init`); the inline `Executor` filled it through `BaseEx`. Two
fields encoded three situations, and every consumer decoded them with the
same branch:

| CanListen | Listener | Situation | A busy work does |
|---|---|---|---|
| false | any | inline try, or an opportunistic controller sweep | return unstarted; the caller decides (report, or postpone) |
| true | set | the controller's pre-park confirm sweep | arm the relay, re-check, return unstarted |
| true | nil | a top-level dispatch | call Blocking, block |

`ShouldBlockOrPostpone` was `CanListen` under a name describing one column.

### The amendment (2026-09-07): two questions, not one enum

The table above was wrong in one row. The consumer survey at build time
showed that the two consumer families read the (CanListen true, Listener
set) state — the controller's listen-capable confirm pass — differently:

| CanListen | Listener | permit acquire | executor hand-off (task, funnel post) |
|---|---|---|---|
| false | nil | return | return |
| false | set | arm the relay, re-check, return | plant in the fallback set, re-check, return |
| true | set | arm the relay, re-check, return | **block** on the hand-off |
| true | nil | block and help | block |

Two consequences. `CanListen`'s doc was wrong: it said an opportunistic
sweep's miss leaves the demand unattended, but both families register on
that pass whenever a Listener is set (permithandle.go said so in its own
comment). In effect `CanListen` meant only "you may block" and a non-nil
Listener meant "you may register". And the confirm-pass choice is per-work
policy, not the driver's: a permit wait is unbounded, so the acquire
registers; the executor hand-off's wait is bounded by block-as-demand
spawning an executor, so it blocks a scheduler worker deliberately. A
three-way enum could not say "register, or block if your wait is bounded"
without a fourth value or a footnote.

Ruled (PN): the interface asks the two questions and the works keep their
policies — no behavior change. The `BusyAction` enum is not built.
Rejected: keeping the enum with `Block` meaning "blocking permitted" and a
possibly non-nil Listener under it (the same two bits with a footnote); and
unifying the policy so the hand-off registers on the confirm pass (a
protocol change on the scheduler's block-as-demand path, which needs its own
ruling and gate).

### New

```go
// Execution is what a running Work may ask of the driver executing it.
type Execution[N Notification] interface {
    Starting()                   // confirms the work runs; before running, never after a miss
    Started() bool
    Blocking()                   // the work is about to block; once, before the first block
    MayBlock() bool              // blocking is permitted
    Listener() *rdvq.Listener[N] // registering is permitted when non-nil: the relay to arm
    Queue(Work[N])               // lands a nested dispatch's sub-work on the driving queue
}
```

*(Item F, 2026-09-08, deleted `Queue` and the driver stack: a nested
dispatch's miss goes to the scheduler, not to a driving queue.)*

Two implementations. The controller implements it on its pointer: no cached
closures, no by-value copy per attempt, `BaseEx` gone; `MayBlock` is the pass
flag, `Listener` the queue's relay. The inline driver, today's `Executor`,
renamed `Inline`: a started flag and a `mayBlock` set by which of its two
methods drives the work — `Run` (top-level Submit: may block, asserts
started-or-error, frees) or `Try` (one shot: may not block, reports whether
it started, leaves an unstarted work to the caller). `Blocking` is a no-op,
`Listener` nil, `Queue` panics as unreachable.

Consumers ask the two questions in their own order: the permit acquire
registers whenever it may, blocks only when it may block and cannot register;
the task and funnel posts block whenever they may, register when they may
not block. The skim post and the gate's copy are deleted by items B and C.

Knock-on: the meta's queue-function stack becomes a stack of `Execution`
values (the driver itself), so the skim handler pushes the driver rather than
the method value `ex.Queue` (an allocation per handler run), and the nested
branch calls `driver.Queue(work)`. `QueueWorkFunc` disappears. The nil check
on `ex.Queue` in the skim handler is dead after the fold — skim work runs only
under the wave's controller — and goes.

## E. Leftovers (2026-09-06)

- **`ExecuteNowOrQueue` on the queue types** touched no queue state (execute,
  panic if neither started nor errored, free). Both execute-check-free
  sequences become methods of the inline driver: `Inline.Run(ctx, w)`
  asserting started-or-error, `Inline.Try(ctx, w) (bool, error)` reporting it
  (built with D, 2026-09-07).
  The queue-level methods go; `topLevelExEnv` loses its `workQueue` field, its
  last reference to the wave's queue; the execution-environment interface's
  method becomes `Dispatch`, which is what both implementations do with a
  top-level work (run it here, or hand it to the scheduler). `ctxMeta.
  ExecuteNowOrQueue` keeps its name; its nested branch does exactly that.
- **`Accepted.Listener()`**: no caller outside the package; the relay reaches
  work through `Execution.Listener()`. Deleted (2026-09-08, with
  `Governed.Listener()`; the engine unexported as `accepted` the same day).
- **Aliases.** `Pending` and its select-function aliases (one user, gone with
  the fold); `Listeners`, `Waiters`, `Notifier` (the wave already uses rdvq's
  names two functions away). Deleted; the wave says `rdvq.`.
- **Stats and Census** stay through the measurement phase (same axes for the
  fold and each follow-on) and are removed before the final commit; the sites
  in wait.go and governor.go die with item C.
- **`workq/doc.go`** is rewritten to this document's story.

## F. Nested dispatch routes by the work, not by the context (2026-09-08)

### Old

A dispatch that does not block — every dispatch made from inside a body —
was routed by where it came from. Under a driving controller (a skim
handler), the meta's driver stack named that controller: one
registration-free inline try, and a miss landed on the controller's queue
(`fresh` until the 2026-09-07 amendment, `postponed` after), to be retried
by whoever next drove that wave. Not under a driver (a task, accumulate, or
flush body on an executor), the dispatch went straight to `Scheduler.Post`:
no try, a rendezvous with a parked scheduler worker or a bounded park with a
worker spawned toward it.

So a wave's queue held two kinds of item: skim work, and permit-gated
admissions (task and funnel posts) that a skim handler had dispatched into
the wave and that had missed. The second kind is what a wave drive's park
registration received conserved permit wakes for.

### The defect that exposed it

A trace on the baseline (`WORKING_NOTES` 2026-09-08, "registration capture")
showed the stillness family the 3b and step-4 gates had been hitting. The
wave queue's park registers its inbox, then runs the controller's confirm
under that registration, then selects. The confirm retries postponed work
and starts fresh work, and on a wave the fresh work is skim handlers, whose
bodies are unbounded (a subjob drain). A completion wake for one of the
wave's own postponed admissions, delivered during the confirm, sits unread
in the registered inbox for as long as the started handler runs; the pool
reads the demand as in motion and protects its reservation; the handler's
subjob needs that unit; cycle. The principle `blockAcquire` already states
for the block point — while a helped item runs, no wait is in flight — was
violated by the queue registration, and only a wave drive could violate it:
a scheduler worker's confirm never runs a user body.

### The pivot

What decides the route is the kind of work, not the kind of context it is
dispatched from. Nested skim work belongs to its wave and is accepted onto
the wave's queue at the submit (already so since the fold). Nested non-skim
work — a task or funnel post, permit-gated, its body destined for an executor
— belongs to the scheduler.

### New

Every non-top-level dispatch of non-skim work: one registration-free inline
try (the fast path — a free permit starts the admission on the dispatching
goroutine, no scheduler hop, and the demand takes its ledger seat in program
order); on a miss, the work is **postponed on the scheduler** through a new
engine door, `Accepted.Postpone` (push to `postponed`, wake a parked worker
or spawn one), exposed as `Scheduler.Postpone`. Postponed, not fresh: it was
attempted and is waiting, and the scheduler's pass retries postponed before
any fresh admission. The demand registered by the try travels with the work;
the scheduler's retry arms its attendant.

Consequences, all deletions:

- `Execution.Queue`, `controller.Queue`, and the governor's Queue door. A
  wave's backlog counts skim work only.
- The meta's driver stack (`Driver`/`PushDriver`/`PopDriver`) and the push
  in the skim handler.
- `Scheduler.Post` and the `incoming` rendezvous Handoff: no producer posts
  to the scheduler any more, so its park selects over the notification
  channel, execpool's idle, and the context only. `workerExEnv.Dispatch`,
  `topLevelExEnv.Dispatch`, and the `Dispatch` method of the execution
  environment: a top-level dispatch runs `Inline.Run` directly.
- `AddWorkResult.Added`: no park produces work. With it the controller's
  `queueFresh`, its excess-fresh rule, and the `SupplyExcessFresh` census —
  the open point recorded under item A.

A wave drive's park registration now receives only valueless nudges. A
nudge captured during a confirm strands nothing: it landed in the
registration, so the park's select receives it at once and the drive
sweeps again. *(Until 2026-09-13 the nudge's epoch bump was credited; the
bump is gone with the idle proof, and the landing itself is the cover.)*

### Rulings this reverses

The 2026-08-31 ruling that a nested miss must not route to the scheduler
("backpressure kills routing the miss to the scheduler"; "W1 work is
ineligible on every non-W1 driver"): the backpressure argument concerned
top-level producers, and a nested dispatch is a body's routing of
already-admitted work, bounded by admission; the eligibility rule was
already contradicted by body posts, which the scheduler has admitted since
the task seam. The 2026-09-07 amendment (nested miss on `postponed` of the
driving queue) is superseded: there is no driving-queue landing at all.

### Verification

Pins: `TestScheduler_PostponeRetriedBeforeFresh` (workq; red with the door
pushing to fresh) and `TestNestedPost_MissRetriedByScheduler` (root, black
box: a task started from a skim handler while its permit is held runs after
the release with nobody driving the wave; red on the old routing, where it
waits for a skim that never comes). The biased family repro
(`zerodelay,skimsubjob`) and the full `-race` gate, against the same-day
control at 5bb7115.

## G. The governor retires (2026-09-09)

### Old

Item C's `Governed`: the wave's queue counted its backlog at both doors and
released it at each item's post-run free; `Admit`, called at the top-level
seam after the yield, parked a submitter in block-and-help while the backlog
was at or above a threshold (4, a placeholder the fold's tail-latency
benchmark was to set) and released parked submitters one at a time by chain.

### What the census showed

Step 6's census re-run (2026-09-09, six runs on 6b4d977, default and
`zerodelay,skimsubjob`): zero governor refusals and zero to two chain exits
per run, while the backlog crossed back below the threshold 1500–2000 times
per default run and 335k–449k times under bias. Every release wake was
minted into an empty waiter set. The gate never closed for anyone.

### Why: the yield had already become the governor

At the top-level seam the yield runs before the gate, and the yield pumps
until the wave queue is empty. Before the fold, "skim immediately-available
results" was bounded by the outbox capacity, so the yield drained at most a
buffer's worth and the governor did the rest. After the fold the
immediately-available set is the whole unbounded fresh list, and the yield
silently became the backpressure the governor was designed to be — the
governor's rule with the threshold at zero. Two mechanisms, one job.

The rule stands as the yield enforces it (PN): **no launcher or funnel
submit proceeds while a skim backlog exists.** Nobody but the pump handles
a wave's backlog — wave queues mint no workers — so leaving results waiting
while the submitter adds more helps no one's latency; pump to empty, then
add, is the best policy for skim latency, and its cost is the submit-side
wait, which is the backpressure by design.

What the governor covered that the yield does not: a backlog the submitter
cannot clear itself, which needs skim handlers that cannot run when ready.
No skim handler was gated on this tree at the time. *(Skimmer limits landed
2026-09-12, `gated-drain-side-ops.md`. Ruled then: the yield still never
parks — it polls and returns once nothing can start immediately, so the rule
reads "no submit while an immediately runnable skim backlog exists"; a gated
backlog waits for a parking drive, which already exists. No blocking pump
was needed. A wave's queue holds postponed work again — gated skim items,
through the sweep's own requeue door — so item F's "nothing but skim work
lands on a wave's queue" still holds while "the wave never holds postponed
work" does not.)*

### New

`Governed`, `Admit`, `BlockFunc`, the backlog counter and its release chain,
`governorThreshold`, and the wave's `block` are deleted. The engine is
exported as `Accepted` — the wave's queue as it stands — with its postpone
push unexported: `Scheduler.Postpone` is the only postpone door, so a wave's
queue cannot receive postponed work, and item F's "nothing but skim work
lands on a wave's queue" holds by construction. The seam reads yield, then
`driver.Run` or `Try`. The census (`workq.Census`, `workq.Stats`, the sim
print) is removed with it; the fold's threshold benchmark has nothing to
set and is retired.

### Rejected alternative

Yield pumps only while the gate is closed, making the threshold the real
setting: rejected because the threshold buys nothing while the pump is the
only handler of a wave's backlog (above), and because it keeps two
mechanisms for one job.

### Deferred

Collapsing fresh and postponed into one list. The wave never holds a
postponed item after item F, and the scheduler's fresh list is only a
first-pass ordering (whatever a pass does not start is requeued to
postponed regardless of origin), so the two-list split has one remaining
consumer: the postpone-before-fresh order on the scheduler, pinned by
`TestScheduler_PostponeRetriedBeforeFresh`. Left for the hints follow-on
(`skim-buffer-fold.md`, "Follow-on simplifications"), which deletes the
postponed list outright, so the collapse happens there by consequence; the
epoch-gating follow-on needs the distinction in the meantime *(built
2026-09-13: the idle proof, `skim-buffer-fold.md`; the list deleted
2026-09-15, `hints.md` step 3 — the scheduler holds only fresh work and
delivered wakes)*.

### Verification

Quick gates, the biased family repro (`zerodelay,skimsubjob`), and the full
`-race` gate against a same-day control at 6b4d977.

## Rejected alternatives

- **`Accepted` without `ForceFresh` and `Governed` with it** (the first
  split floated). Inverted against the use: `ForceFresh` and the whole timed
  family belong to the ungoverned scheduler queue, and the wave queue called
  none of them. The dividing line is timed versus governed, and the two sets
  are disjoint.
- **The governor folded into a single `Accepted`.** Every wave would carry a
  delayq and timer it never arms; the scheduler would carry a governor it
  never consults; and either owner could reach the other's feature.
- **The increment at the wave** (`skimWork` calling `Waiting` before
  `ForceFresh`, no new workq API). Workable, but it keeps the governor a
  separate object beside the queue and the count a cooperation of work
  items; PN preferred folding the governor into workq completely.
- **`IsZero` on the notification instead of the `notified` bool.** The zero
  value is a delivered nudge (see A).
- **A four-value return from the pull**, and the name `ParkFunc`. The struct
  with outcome methods keeps the bool out of every signature; `AddWorkFunc`
  describes the scheduler's version exactly and the wave's is the degenerate
  case.
- **Keeping `DownstreamWork` and the "result" vocabulary.** Handlers no
  longer return values; a skim item is a submitted value awaiting its handler,
  ordinary work on the wave's own queue. Counting at the engine's doors
  needs no cooperation from the item.
- **An in-pass hook for draining scheduled work** (keeping the engine's pass
  aware of time). The timer draining itself removes the coupling entirely
  (see B).
- **Broadcast release** (the record's unreserved-resource rule). Admits every
  parked submitter at once; the retired gradual arm existed to soften exactly
  that (see C).
- **A per-op gate wrapper for the funnel** mirroring `launcherScatterWork`.
  The three ops share the ctxMeta seam; gating there deletes the wrapper
  instead of adding one.

## Verification

Per seam, at each checkpoint: `go vet`, gofmt, lint clean, the workq, rdvq,
permits, and execpool suites under `-race`, root `-short`. The pins that
name a deleted mechanism are replaced by pins on the new one (the timer
drain, the chain release with a stall pin for the wake-one-alone case, the
backlog conservation at Reset, the ctxMeta gate on a funnel and a direct
skimmer submit, the two-question branch at each consumer). This is
concurrency-sensitive work throughout: a large `TestBySimulation -race`
batch at the full configuration must be green before any commit
(DEVELOPMENT.md; the checkpoint exception is retired), paired with a
same-day control on the unmodified baseline.

## Build sequence

Interleaved with the fold's steps (`skim-buffer-fold.md` "Build sequence");
each step lands green on the checkpoint gates, and the full gate binds before
each commit.

1. **B — the timer drains.** Independent of the fold. Timed family into the
   Scheduler; the engine's pass loses `drainScheduled`; the dead four deleted.
2. **D + E's driver items — the `Execution` interface.** `MayBlock` and
   `Listener`, the controller and `Inline` as the two drivers, the consumers' switch, the
   meta's driver stack, `Inline.Run`/`Try`, `Dispatch`, the queue-level
   `ExecuteNowOrQueue` gone. Mechanical; independent of the fold.
3. **C + the fold's steps 2–4 — the governor seam, wrestled once.** The
   fold's counter redefinition *is* the governor redesign, so they land
   together: `Governed` with `Admit` (chain release, threshold) and `Accept`
   (backlog at both doors, decrement at the engine's Free, zero at Reset);
   skim work routed through `Accept` from the submit site (whether a
   `skimPostWork` survives at all is decided here — with a push that never
   refuses there is likely nothing left for it to do); the gate moved to the
   ctxMeta seam and `launcherScatterWork` deleted; the funnel registration
   dropped; `governor.go`, `wait.go`, `skimQueue`, `rdvq.Queue`, `outbox.go`,
   and the outbox docs deleted; `Accepted` unexported. Largest step; if it
   must be split, gut `skimQueue` to a vestigial no-op first.
4. **A — the pull collapses.** Possible only now: the wave's probe is dead.
   *(Item F followed on the same checkpoint, 2026-09-08, before the commit:
   the nested routing, built as the fix for the stillness family the gate
   surfaced.)*
   `AddWorkFunc`/`AddWorkResult`, `TryExecuteOne(ctx)`, the eight-parameter
   adder and its `PushQueueFunc` gone (built 2026-09-08; the engine's park is
   `waiters.WaitFunc(shouldStillWait, park)` with the owner's function as the
   select body, its result kept on the controller; the wave's block-and-help
   park is `blockingWorkAdder.addWork`, the plain skim park `waveImpl.addWork`).
5. **E's remainder.** Aliases, `Listener()`, `doc.go` (built 2026-09-08; the
   aliases were already gone).
6. **The fold's step 5 — measure and tune.** The census re-run, the skim
   tail-latency benchmark (from a census-free worktree) to set `threshold`
   and decide hysteresis, then the census removed and the full `-race` gate.
   *(Built 2026-09-09 as item G: the census re-run found the governor inert,
   the governor and threshold were retired instead of tuned, and the census
   was removed with them.)*

## Open points

- ~~`threshold`'s default and whether a low-water mark is needed~~ — the
  governor is retired (item G, 2026-09-09).
- ~~The excess-fresh rule in the controller's `queueFresh`~~ — gone with item
  F (no park produces work; `queueFresh` is deleted) (2026-09-08).
- ~~Whether `skimPostWork` survives step 3~~ — nested skim submits accept
  directly; the top-level post survives as the one-line Work the seam runs
  after the gate (2026-09-07).
- ~~The pooled confirmer in `Admit`~~ — gone: the confirm is the gate's own
  method (2026-09-07).
