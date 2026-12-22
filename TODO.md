# TODO

# Zero allocations, continued (2026-12-20) — before the 12-18 list below

PN 2026-12-19: the library must make no allocation in steady state, whatever
the workload; an allocation is not ranked by how rare its path looks. Changes
1 to 7 of that work are committed (see `WORKING_NOTES.md`, current state).
Evidence: `.claude/evidence-2026-12-18-alloc/` and
`.claude/evidence-2026-12-20-hang-d6ce578/` on the laptop.

1. **A derived context leaks in `ctxpool`** (fixed in 3d09ebd, 2026-12-22;
   the decision that this item calls open was settled 2026-12-21: an idle
   context answers as a cancelled one). As found 2026-12-19: `ctxpool.WithValue` keeps one cache for each parent
   context in a global map, and only the parent's cancel removes it. A
   context that a user derives with `context.WithValue` and submits with
   has no cancel of its own: one long pool whose submits each use such a
   context keeps 1.1 KB for each submit, for as long as the pool's context
   lives. Measured with `fresh_test.go`/`derived_test.go` in the evidence
   directory. Also: under contention the cache moves its idle children into
   a `sync.Pool`, which drops them at a collection, and a dropped child's
   own cache stays in the map (103 caches after 12 collections where 17 are
   needed).
   **Agreed direction (PN 2026-12-19): a child context type of our own,
   whose parent is set at each borrow.** One global pool serves every
   parent; no map, no per-parent cache, no `AfterFunc`. Built in
   `.claude/worktrees/exp-child-type` (on change 7, without change 8):
   `ctxpool.go` 197 -> 67 lines, the leak gone, unlimited cell 184,300 ->
   192,400 tasks/s on the laptop at 8 processors (+0.4% at 88 on daneel),
   nested-pool cell 31.4 -> 2.9 allocations per task. It has an
   `AfterFunc` method, so the standard library does not start a goroutine
   that reads the child after its `Free` (a crash in valid code without it:
   a parent whose `Done` channel is not the library's). **Open decision
   (PN):** a body that makes a context with `context.WithTimeout`, never
   calls its cancel and ends, makes the timer's goroutine read the freed
   child: a nil-pointer panic that ends the process (today harmless). My
   recommendation: accept it, under the CTX EXTENT ruling (2026-10-20),
   with a clear panic message.
2. **`WithPool`'s cancel context (change 8, not committed).** Agreed
   (2026-12-19): drop the cancel at `WithPool`'s end, keep the pool's
   context registered with its parent, and use it again under the same
   parent. Built in `.claude/worktrees/stack-8`. **It must not land as it
   is:** the cancel at the end also cleaned `ctxpool`'s map, and without it
   a pool per call under a derived context keeps 1.7 to 4.0 KB per call.
   With the child type (item 1) the children no longer need the map, but
   the reused cancel contexts still need a store for each parent, and a
   parent that is new for each call (an HTTP request's context) still
   allocates. Needs design. Also measured: `internal/idlepool` as the store
   for children costs about 0.5 us per child in the unlimited cell (two
   token `sync.Pool` operations per take and per return); the child type
   makes that store unnecessary for children.
3. **`yield` makes a skim context before it looks for a handler.** Each
   submit calls `yield` (`wave.go`), which borrows a skim meta and a child
   context and frees them, also when no handler is ready. A task uses three
   children: its body's, the submitter's top-level one, and this one. An
   optimization independent of items 1 and 2 (PN 2026-12-20); the check that
   panics when the caller's context does not allow a skim must still run.
4. **Allocations still left**, measured 2026-12-19: `WithPool` 3 per call
   with the child type (the cancel context), 6 under a parent that is new
   each time (plus the parent's own); overloaded skims 1.4 to 2.7 per task
   (goroutine growth: see "Goroutines grow with no limit" below); worker
   start and stop churn 0.05 to 0.2 per item at 8 processors.

# Next session (laid out 2026-12-18, PN) — in this order

The evidence for each item is in `WORKING_NOTES.md` (the 12-16..12-18 log)
and under `.claude/evidence-2026-12-12-chain/` on the laptop.

1. **A blocking wait allocates nothing** (done 2026-12-18).
   `TestAllocsFunnelSubmitSteady` measured 6.00 allocations for
   each submit. The wait itself always cost 6, also at 0f4b725; what
   ec98443 (2026-10-11) changed is how often that test waits: 0.3% of its
   submits before, 99.8% after. With one processor a submit runs before the
   worker of the previous submit has claimed its permit. Before ec98443 the
   new submit took that reserved permit (a present owner's capital, moved
   backward), so two items were admitted on one permit; rule 2 of
   `docs/plan/capital-movement.md` ended that, and the submit now waits. Now:
   `blockAndHelp` takes a `blockPoint` (an interface), and the park's inputs
   and results live in the pooled `blockingWorkAdder`: 0.00.
2. **A wave's cycle allocates more** (done 2026-12-19). `TestAllocsWavePerCycle` (a funnel
   with 4 inputs): 32 before item 1, 14 after it (three waits of 6 in each
   cycle); 21 at 2026-10-01. Of the 14, 5 are the test's own closures and
   accumulator state, 4 its limiter and binding, and 5 were the wave's and the
   funnel's. Those 5 are gone (2026-12-19): the wave's done channel and a
   method value, and the funnel's instance queue with its key and entry in the
   wave's map.
3. **The floor tests did not catch items 1 and 2** (done 2026-12-18). Each
   ceiling is the floor itself (0, 0, 14), and `TestAllocsBlockedSubmitSteady`
   measures a submit that it has shown to wait. Not covered: the wait at a
   Regulator's gate, which shares `blockAndHelp` with the permit wait. A
   handler's submit that rests at a gate is covered since 8ac79f9
   (`TestAllocsRestedSubmitSteady`).
4. **Bench workloads that allocate outside the framework.** No bench body
   allocates, so the bench shows the collector only when the framework
   itself makes garbage. Add workloads whose bodies make garbage and hold
   live memory, to see what the collector costs when the framework adds
   nothing to it. What to expect, from the sim (Go 1.27.5): while the
   collector marks, a sleep can wait 10 to 30 ms. A processor with nothing
   to run runs an idle mark worker; that worker stops for the run queues and
   the netpoller (`runtime.pollWork`) but not for a timer on its processor,
   so the timer waits until the worker is preempted (`runtime.retake`: a
   10 ms slice that starts at the monitor thread's first look, and the
   monitor sleeps up to 10 ms between looks).
5. **The sim's overshoot bound with more than one processor (20 ms, no race
   detector) measures the collector, not the pacer.** Over 11,000 plans the
   largest sleep wait of a plan is 20.6 ms, with a pile at 18 to 20 ms; five
   of 270 gate sequences were at 23 to 32 ms. With the collector off inside
   a run (`GOGC=off`; the sim still calls `runtime.GC` before each run) the
   99th percentile of a plan's largest sleep wait goes from 15.9 to 3.9 ms,
   and with one processor from 29.9 to 8.9 ms. Most of the sim's garbage is
   its own (`testify` assertions with formatted messages, plan code,
   logging). Decide how the sim keeps the collector out of what it measures;
   the bound then gets a value from the pacer's own numbers. Not ruled: PN
   asked for a reason behind any new number, and 22 ms had none.
   **Separate bounds for sleep waits and kernel waits (PN 2026-12-18).** The
   sim records each kind by itself (`selfTimeStats[kind][oneProc]`) and
   reports them, but `overshootBound` has one value for all kinds of a
   profile (`[oneProc][raceEnabled]`). A sleep is a timer and a kernel wait
   comes through the netpoller, and they have different limits: see item 4
   and item 6.
6. **Kernel waits with more than one processor are late without the
   collector too:** the largest of a plan is up to 16.7 ms with the
   collector on and 24.5 ms with it off; the 99th percentile is 9 ms in
   both. Not traced. This one is the pacer's.
7. **The spawn at a registration is not paced** (see "pace the scheduler
   pool" below, and `docs/plan/intrinsic-resources.md`). Measured: a
   diagnostic that waits for the pacer at the scheduler's fresh door halves
   the scheduler spawns of a run (657 to 311) with the same peak and the
   same waits on plan `0xef6302bdb7bad5f1`, and raises the largest kernel
   wait on the turn-chain plan `0x5b13d1d1893c00fc` in the race build (median
   48 to 83 ms in one run, 55 to 70 in another). The cost is not the second
   wait of a turn end. Callers that hold a lock at the door: the permit
   ledger's delivery (`Accepted.keep`), and a flow's last reference inside
   `funnelInstance.flush` (under the instance's mutex). A trade for PN.
8. **The scheduler pool still scales with a burst, as sqrt(2N)** workers for
   N items (63 for 2,000): a new worker adds one successor for each pacer
   round while items wait. PN's principle is that schedulers do not scale
   up.
9. **The one-processor turn wait (d47ee34): keep or revert** — the item
   "Goroutines grow with no limit" below. Not ruled.
10. **PN's review** of the comments and tests of 17ea549..aa400f5.

# A try submit does not wait for its deadline (found again 2026-12-18) — needs design

`forever.go` and `docs/decisions/API_DESIGN.md` say that `TrySubmit`,
`TrySubmitErr`, `TrySubmitResult` and `TryStart` wait until a future deadline,
and that `Forever` waits until success. Both attempt once and return `(false,
nil)` (`ctxMeta.TryExecuteNow`). Measured with the only permit held for 50 ms:
a deadline 500 ms away and `Forever` both fail in less than 0.1 ms. The only
test of a try deadline passes the zero value.

Until 169d065 (2025-08-12) a top-level try did wait, but not only until its
deadline: one of 10 ms returned after 50 ms, with success. 96798e7
(2025-09-02) ended the wait. The gap was recorded as "Thread C" on 2026-06-01
and deferred until the pool and the work queue were consolidated, which has
happened. `blockAndHelp` still takes a `blockDeadline` and has its timer;
every caller passes zero.

Open:
- `blockAndHelp` ends with `errBlockWaitSignaled` for a fired timer and for a
  wake alike, and returns nil for both, so a loop that retries (`blockAcquire`,
  `helpAtGate`) would spin once the deadline has passed.
- What a try from a body does: a body may not pump its wave while it waits.
- The waits of one submit that share the deadline: the yield, the Regulator
  gate, each limiter, the hand-off to the executor (`taskPostWork` is given a
  deadline and drops it).

# A Regulator that keeps task starts and task ends in equilibrium (PN 2026-12-18) — needs design

A Regulator should find and keep an equilibrium between task starts and task
ends. The case to guard against: an operation, likely an external one, gets
backlogged; its latency rises; and the framework then holds a glut of waiting
tasks that do no good. It is congestion control, of the kind of TCP Vegas or
Gradient2.

Today a Regulator holds a submit while a bottleneck that it has learned is
saturated (more than one unit waits there, `regulator.go`, `backlog.go`). It
does not look at how long an operation takes.

Related records: `docs/decisions/adaptive-combiner-pool-sizing.md` rejected
gradient methods that perturb the system to measure it, for the sizing of a
pool. The item "Goroutines grow with no limit" below and "Memory pacing" in
`docs/plan/intrinsic-resources.md` are about the unlimited path's own bound,
which is a different guard.

# Come back to the spin limit of the queue's Load (PN 2026-12-13) — later

`spinLooks` in `internal/nbcq/aptr.go` is how many times `Load` looks before
it yields to a writer between its two steps; default 64, set at run time with
`PSGSPINLOOKS`. It was calibrated on the skim cells of the Dispatch benchmark
(daneel, native 128-bit path): the least number of looks with no slowdown
against a long spin was any at 1 and 2 processors, 32 to 64 at 8, and 2 at 44
and 88. With the native path off the number made no measurable difference.
`Load` yields at once when no other goroutine can run at the same instant.
Open: other architectures and machines (the variable is the way out if 64
does not hold; the sweep is `./bench.sh spinlooks`).

# Rename Err*Panicked to Err*Terminated (PN 2026-12-22)

`ErrTaskPanicked`, `ErrFunnelPanicked`, `ErrFunnelFlushPanicked` and
`ErrFunnelFactoryPanicked` (`errs.go`) are also what a body that calls
`runtime.Goexit` reports: each is set before the user's call and cleared only
when the call returns. `Terminated` covers both, and matches
`ErrPoolTerminated` (settled 2026-12-21, context redesign step 4). Give each a
doc comment and a text that says so, for example "task terminated by a panic
or runtime.Goexit". Add a Goexit test for each: no test calls Goexit today.
Do it with step 4, which adds `ErrPoolTerminated`. The "task" or "launcher"
question (D4) touches one of the names: settle it first, to rename once.

# Goroutines grow with no limit in a one-processor skim overload (found 2026-12-16) — needs design

With one processor a party waits for the pacer at the end of its gate turn
(d47ee34), so a gate passes one waiter for each scheduler round. In an
overloaded unlimited-skim cell every body waits for a turn at the pool's
skim gate, and the producers are not checked at any gate: an unlimited op
has no Regulator. Bodies then queue at the gate for as long as the overload
lasts. Measured on daneel, one processor, kernel bodies in heavy overload:
22,000 goroutines after 1.5 s and 84,000 after 6 s, against 130 without the
turn wait; half the throughput. Without the turn wait the turn chain comes
back: one-processor waits 50 to 270 ms late on two sim plans, 360 to 740 ms
in the race build. The missing part is the unlimited path's own bound on
bodies that wait (`docs/plan/intrinsic-resources.md`, "Memory pacing": not
designed).

# WithPool contends on the parent context's mutex at many processors (found 2026-12-16) — needs design

`WithPool` makes `context.WithCancelCause(ctx)` (`scope.go:38`). That
registers the child with its parent under the parent `cancelCtx`'s mutex
(`propagateCancel`), and the cancel removes it under the same mutex
(`removeChild`). When many tasks open a pool on one shared parent, every
processor meets at that one `sync.Mutex` two times for each task.
`ctxpool.newChildPool`'s `context.AfterFunc` is on the same path. Measured
in the nested bench cells (`BenchmarkMultiLimiter`, `limits1-subwave`, 88
processors) with `perf record -e context-switches -c 1 --call-graph fp`,
medians of 4 runs of one cell: 51 thread sleeps through that mutex for
each 1,000 tasks at b350a50, 71 and 82 with the queue of 2026-12-15 and
nodes of 48 and 64 bytes, of 612 to 687 in all. It was the only call path
that differed between the two node sizes.

Not verified: that these sleeps are the cause of the 1 to 4% of throughput
that those cells lose at 88 processors with the new queue. Related design
in progress: items 1 and 2 of "Zero allocations, continued" above (the
reused cancel context registers with the parent only when it is made). A mutex profile
of the cell, or a bench body whose pools do not share one parent, would
show it.

# Sweep: callback parameters take interfaces (PN 2026-12-07) — later

Apply the DEVELOPMENT.md rule (callbacks are interfaces; a function wrapper
or a func-taking variant is optional) across the repo. Found so far:
`rdvq.Listener` (a struct around a `func(N) bool`), and the `confirmFn` /
select parameters of `Listen` and `WaitFunc`. Done: `Waiters.Listen`
takes an `rdvq.Recipient` (pool scope step 4, item 1); `blockAndHelp` takes
a `blockPoint` (2026-12-18), whose `WaitFunc` still takes two functions and
changes with `rdvq`'s.

# Bench: many streams on one shared limiter (PN 2026-12-03)

The trigger for fix (b), the permit ledger's walks that grow with the
queue (WORKING_NOTES "FIX (b) DEFERRED"). Shape: N independent streams (a
wave or pool each, one task each) on one shared limiter of a few permits;
measure the cost per item as N grows. Scratch probe, 12-03: 315 / 338 /
479 us per item at N = 1k / 4k / 16k with a 2-permit limiter.

# Review the origin of fire and skim-handler contexts (PN 2026-11-30) — not now

`OriginFlow` reports no origin for a follow-up fire's context (`origin.go`,
the `m.fire` case): the fire is treated as the last carrier's continuation,
with nothing behind it. Come back to whether that is right, or whether a
fire's origin should be its carrier (or the carrier's origin). Review the
skim handler's origin at the same time: today it is the causal parent, the
drive meta (the pumping goroutine's), not the context the item was submitted
from. Context: the upward-submit experiment (2026-11-30) made the fire marker
explicit (`ctxMeta.fire`) and gave unexecuted skim items their submit meta
as the fire's carrier.

# NEXT: build the pacer (design record committed 035bdd4, 2026-09-27)

Record: `docs/plan/intrinsic-resources.md`. Limiters model external
resources; the unlimited path guards the intrinsic ones through the pacer
(`internal/pacer`, one per process): start pacing + runnext eviction, the
netpoll gate set by the netpoll canary (notification chain on rdvq.Waiters),
acting where the pool adds a runnable goroutine, on every submit path.
- [x] step 1: internal/pacer canary + netpoll gate — a8ea8be
- [x] foundation F: late deliveries received, orphans out of rdvq — 9523642
- [x] step 2: start pacing + execpool wiring, wait() removed — 4c2cdf3;
      per-intent waits (one per hand-off call; establish spawn waits) — next commit
- [ ] open regressions vs the tree (WORKING_NOTES "I COMMITTED"): unlimited
      overload tails at 8/88; limited cells -31..-37% throughput; sleep at 1
      proc -15..-20% throughput
- [ ] measure the design as built: unlimited + limited cells vs the tree, an
      independent netpoll canary for netpoll health; stop the daneel watch
- [ ] lag tolerance without a hardware-dependent constant (candidate: timer
      probe vs netpoll canary); the 0.5 ms knee was measured on W's gate, not B's
- [ ] memory pacing (GOMEMLIMIT), later, in internal/pacer
      - [ ] (2026-10-25) does pacing count the state of idle live funnel
            instances (memory that work-in-process bounds miss), and may a
            pacer lower a funnel lifecycle layer? (WORKING_NOTES "SCOPES")
- [x] amend limiter-resource-classes.md (memory section) — 035bdd4
- [ ] NEXT DESIGN ITEM (PN 09-27): permit backpressure for in-body submits by
      suspending the body's permits across a blocking nested dispatch (the
      pot-at-park park bracket already does this at top level); re-justify
      ShouldBlock (its "would pin its permit" premise is stale since pot-at-park).
      Proposal 2026-10-24 (WORKING_NOTES "PROPOSAL FOR THE 09-27 ITEM"): a
      nested miss at a limiter that has a backlog registers, then parks until
      delivered; the queue is then bounded by the number of bodies.
      Worked through 2026-10-25 (WORKING_NOTES "THE PARK, CANDIDATE A" and the
      entries after it): design agreed, not built. Follow-ups: the funnel
      instance cap (and its submit wait), memory pacing (bounds parked
      bodies, 5a), the bench item (flat vs tree shapes).
- [ ] ctx + TrySubmit deadline in every guard wait — AFTER the guard design is
      committed; measure with cancellable shared/per-producer ctx.
- [ ] stall episodes on daneel (environmental; watch running, see notes).
- [ ] benchmark scheduler workers (PN 09-27): count scheduler vs body-executor
      workers separately over the bench cells (unlimited + limited) and some sim
      plans. Never measured; the only figure (WORKING_NOTES 09-12 gate8 full_2
      dump, "90 executors + 138 schedulers idle" of "91 goroutines") is
      self-contradictory. First count, 2026-12-16 (one sim plan, race build,
      one processor, traced): under 100 scheduler workers alive for the whole
      run, then about 5,000 in one burst; about 100 with the paced successor
      spawn of 2026-12-17. The bench cells spawn no scheduler worker through
      a first commit, so they do not measure this.
- [ ] pace the scheduler pool (PN 09-28; ruled again 12-17: "spawning a new
      scheduler goroutine is new work"). Done 12-17: every pool is paced
      (Pool.paced is gone), so a new worker waits for the pacer before it
      spawns its successor. Open: a spawn at a registration
      (RegisterUnmetDemand) does not wait. Its callers at the scheduler's
      door register inside a notification; Accepted.stash is reached from
      ledger.serve's attendant Notify, under the ledger mutex. Holding
      permits across a pacing pause is fine; blocking permit OPERATIONS is
      not.
- [ ] bench reference types (PN 10-01; WORKING_NOTES "BENCH REFERENCE TYPES"):
      (1) bound: per-body calibration (each body alone in a loop on P goroutines,
      no dispatcher) and a computed bound line per cell; (2) naive = unbounded;
      (3) standard: chan-semaphore, the fixed worker pool (rename naive-pool),
      elastic-pool, + x/sync errgroup SetLimit and semaphore.Weighted;
      (4) oracle-tuned standard: standard with per-cell swept tuning;
      (5) competing: ants, pond (bench module only). Align names + bench/doc.go.
- [ ] bench bodies (PN 10-02): bodies that wait several times (sleep/kernel
      read repeated within one task), so waits "stack" in the scheduler; later,
      mixed workloads combining operation types (work + waits).
- [ ] terminology sweep (PN 09-27): the noun is NOTIFICATION, never "wake"
      ("wake" only as a verb); fix the glossary retirement entry (750f6cb),
      notification-conservation.md, plan docs, identifiers (permits.Wake,
      heldWakes, wakeOutstanding, "completion wake", ...); drop "settle"
      (rdvq doc.go/notification.go/waiter(s).go, glossary); "forward" = the
      general verb for passing a notification on.
The admission design being settled replaces the `wait()` Gosched (agenda in
WORKING_NOTES "ADMISSION DESIGN — SETTLING").

# DONE 2026-09-26: build the hand-off registry as a growable array of stacks (settled 2026-09-25)

PN's order stands: (1) the UNLIMITED path, (2) the unbounded-limiter case,
(3) the bounded limiter. The registry design is settled (WORKING_NOTES
"SESSION 2026-09-25"): mutex+dll stacks in doubling segments, no capacity;
width W grows when all W are locked; pushes random in the lower half,
spill zone above; pops walk pairs spill-first; exact miss by flag scan;
stamp at emptying via time.Since(epoch); shrink the top after T = 10 ms,
cascading.
- [x] build B in rdvq (pins at the collection level, package rdvq: Handoff cannot force the timings)
- [x] build C (shrink off) and the width-trace test copy (NOT in the tree)
- [x] measure per the plan (unl2: B alone regressed sleep/kernel tails at 88 -> unl3/unl4 found the backlogWaiters serial point -> D)
- [x] -race gates before commit (laptop gate2: 36/36, D vs HEAD)
Second thread, unranked: the `wait()` Gosched is a sched.lock serial point
at 88 with kernel (poller-wake) bodies — findRunnable 48% + goschedImpl 40%
of mutex delay; A/B it. Third: the 1-proc per-task floor (blocking bodies
at ~40% of goroutine-per-task) wants a CPU profile.


---

# Directed delivery — reservation model phase 2 (2026-07-26) — BUILT (2026-08-15 cut; settlement protocol amended through 2026-09-01)

**Record: `docs/plan/directed-delivery.md`** (vocabulary, delivery order,
spill + anchor, claim-only retirement, drain discipline, Resource taxonomy,
verification obligations). Settles the last open piece of the reservation
design — the agenda is complete end to end. Phase-1 records:
`docs/plan/forest-severability.md` and `docs/plan/conservation-rework.md`
(+ §Amendment). Build covers phases 1 and 2 together; the phase-1 details
this supersedes (chain repayment, the root-lender hint, the claim-gate
freeze machinery) are listed in the plan's "What this retires." Built at
the cut (`de3fbfd`); the wake-side rulings that followed are recorded in
`docs/notification-conservation.md` (2026-09-01 revision). Remaining:
the post-build completion checks listed in WORKING_NOTES' next-session
block (the doc's Verification section names the live pins).

---

# Gate design: a full `-race` run can spend its whole budget on one plan (2026-09-22)

- [x] BUILT 2026-09-22: `SubjobConfig.PathCountShrinkDivisor` narrows each
      subplan level (path count halved, beside the existing length halving);
      `simulation_test.go` sets it to 2 when `raceEnabled`, depth stays 3. At 200
      checks the largest narrow depth-3 draw was 2.7 s against 33.5 s for a
      depth-2 bound and 77 s unbounded. Race families re-running (race28).
      SUPERSEDED 2026-09-23: the sim generator is off rapid (seeded
      `sim.Rand`, median-honouring Min/Med/Max, true probabilities); the test owns its
      loop (`-sim.sequence/plan/checks/width/repeat/parallel`), seeds survive
      every failure mode. Narrowing REVERTED in `simulation_test.go` 2026-09-23 (knob kept,
      unused); draws made median-honouring (log space for durations): sequence
      777 x 200 now plain 24 s / max 1.9 s, race 57 s / max 4.3 s. Lull steps
      (root plans only; `Config.Lull`) built 2026-09-23 for long-lived coverage:
      workers verified to scale to zero mid-plan and return. Forests built
      2026-09-23 (`Config.Forest`: trees are disjoint top-level waves aliasing
      the forest's limiters; testifylint go-require disabled, it loops on the
      recursive runner). Pumps built 2026-09-23 (`Config.Pump`, wave roots only: extra goroutines
      share a plan's top-level steps and skim; pumps on subjob plans hit the
      single-goroutine park bracket, two panics, 3/3). RULED 2026-09-24: body
      contexts are shareable; park bracket now COUNTS (`heldPermit.parks`,
      lock, reclaiming window; pot-at-park.md §Shared body contexts); subjob
      pumps on; ruled 2026-09-24: no warning, documented on `Limiter` with pointers
      on Submit/Skim; try-skims and the yield bracket lazily (first handler to
      last, `lazyPark` via `workq.Securer`); vet deleted; Submit warning fixed.
      Seams 1-4 committed 2026-09-24 (3f05a21, 378b197, f7b2b2d, f142123);
      gate29 green on laptop (126) and daneel (250), 0 races; seam 5 awaits
      commit. Then: limiter comment fixed, variants as `-sim.variant`, Inherit 0.5
      (uncommitted). Open: the Skim->Pump/Drain rename sweep
      (conservation-rework item 6); a resource behind several limiters. Open: a resource behind several limiters (library
      design item: constructor, cross-pool capacity events, stillness proof);
      resource-return baselines at width 1; self-time weights; rebase the famA variant patch
      onto the reshaped `simulation_test.go`; decide the narrowing knob's fate.
      Original item:
- [ ] gate27's one timeout (laptop `chg_full_2`, seed 19595192242118) was check 73:
      a 37-subplan draw that takes 215 s PLAIN on both trees and over an hour
      under `-race` on both — its CPU profile is 64% inside the race
      detector's stack depot (`__sanitizer::StackDepotBase::Put`), no library
      frame in the top 25: deep subjob nesting makes long distinct stacks that
      tsan hashes on every recorded access. Not a library defect. Options: a longer timeout for
      the full family, a per-check size cap in the sim config for the race
      family, or accept and classify such timeouts by plan size. `-rapid.v` gives
      per-check seeds (base + iter·(iter+1)/2), so a slow check is re-runnable alone.

---

# Fixed: per-worker done channel cancelled in-flight flush bodies (2026-09-21)

- [x] **FIXED 2026-09-21** (verified 6/6 under the reproduction; the broken
      tree failed 6/6 in the same run): the worker's stop signal is a bare
      channel closed by a `context.AfterFunc` on the pool context, deferred-stopped
      at worker exit, and `Worker.Wait` takes `(poolCtx, done, idle, establish)`.
      A channel cannot be derived from, so its life may end with the worker's;
      the pool context, which admitted work descends from, is untouched.
      The defect it replaced: the per-worker done channel in
      `execpool.Pool.runWorker` (`context.WithCancel(poolCtx)` + `defer cancel()`)
      cancels work that descends from a worker's context. A scheduler worker
      borrows a due funnel flush's body context from the admission ctx
      (`funnel.go:530`) and hands the body to an executor asynchronously; when
      that scheduler worker idles out, the cancel kills the in-flight body and
      everything it dispatched. Reproduces 6/6 under `-race` with two runs in
      parallel; passes 4/4 with the cancel removed. The old ctxpool child had
      `Done() == poolCtx.Done()` and its comment said "No independent cancel".
      A fix must keep the private Done channel (a performance device) without
      giving it cancel semantics over derived work — needs a design call.
      Original report follows.
- [ ] **Unattributed sim failure (2026-09-20)**: one `TestBySimulation` run on
      the laptop failed `Plan#14 Skimmer#138 min invocations (got 15, want >=17)`
      — lost skim work after `CloseAndSkimAll` returned (check at
      `internal/sim/run.go:283`). rapid could not reproduce it (interleaving,
      not plan). 36 seeded daneel runs + 18 seeded laptop runs across three
      tree variants all passed (`.claude/bench-2026-09-16/simctl/`). Seed
      17398084796938932158, fail file under `testdata/rapid/TestBySimulation/`.
      rapid reports the FAILING CHECK's seed (each check uses baseSeed+iter),
      so `-rapid.seed=S -rapid.checks=1` runs exactly that plan in ~18 s.
      Watch for a recurrence; do not treat the tree as cleared.

---

# Benchmark body fidelity (2026-09-20) — CURRENT, `docs/plan/bench-body-fidelity.md`

The sleep body's wake is a scheduler artifact whose lateness depends on
the system under test. Order (PN): (1) resolve the kernel-timer body's
11 ms p99 at 64 bodies on daneel; (2) measure body time per task and
report overshoot, idle gap, normalized throughput in every cell; (3) body
duration as a sweep axis; (4) the kernel-event body beside sleep;
(5) "within reason" against the channel semaphore in the same cell;
(6) a design conclusion needs both bodies to agree. The borrowable-capital
work (prefix offers, uncommitted) waits on this.

---

# Signed quantities in the permit ledger (2026-09-19) — follow-on, mechanical

The ledger's counters that can go wrong (in-use, borrowable, the
sentinel) are signed; the quantities they are compared with (weights,
reservations, shortfalls) are unsigned and detect nothing — a reservation
is debited by adding the negation of an unsigned value, which works by
wrap-around and would wrap silently on an underflow. Make the quantities
signed throughout: weights enter as validated ints, so int64 holds them
without loss and the boundary conversion goes too; the wrap-around debits
become plain subtractions; the model check asserts no reservation or
count is ever negative. It removes nearly all of the package's 54 integer-
conversion lint suppressions. Separate from prefix offers (PN 2026-09-19:
signed is the point — it detects under- and overflow; do not make
borrowable unsigned to save conversions).

---

# Leaving the FIFO window sooner (2026-09-16) — DONE 2026-09-19 as borrowable step 1b (the bound; `docs/plan/borrowable-capital.md` "The bound")

Borrowable capital step 1 (`docs/plan/borrowable-capital.md`, "Result of
the step-1 probe run") did not remove the burst window on the subwave
underload cell: while a head stands, every release completes it under the
mutex and every arriving parker registers behind it, and the state
sustains itself for ~200 ms at about a fifth of steady-state throughput
because each unit spends a wake latency in transit to a parked goroutine.
Accepted as the price of FIFO under a transient burst. The question is
whether the pool can snap out once the burst is over. Candidate shapes
(none ruled): releases always deposit to borrowable so claimants barge
(starves a light head under sustained load); head-first delivery only
after the head has waited some bound. Evidence:
`.claude/bench-2026-09-16/probe-final/`.

---

# Saturation measurement in the sim (2026-09-16)

The promise "bounded only by the most constrained resource" says one
resource per dependency chain is saturated in steady state. Its local
invariants (pot-at-park; pot-empty plus delivery liveness) are asserted;
the global form is a measurement, not an oracle. Build a fixed-interval
sampler in `internal/sim` (pool in-use/capacity, executor active workers,
runnable goroutines/GOMAXPROCS) reporting per plan the saturated fraction
per resource and the co-saturation fraction per chain. Recorded in
`docs/plan/hints.md` step 4; build after the tail-latency campaign.

---

# Scheduler postpone door and missed relays still spawn by nudge (2026-09-13) — DONE 2026-09-15 (hints step 3)

The postpone door is gone and a missed relay holds the wake as counted
demand; `Spawner.Nudge` and `execpool.Pool.Nudge` are deleted. An orphaned
delivery is stashed by the queue's own orphan handler (`rdvq.Waiters.Init`).
Original item text follows for the record.

`Accepted.postpone` and a relay that finds no parked worker spawn through
`Spawner.Nudge`, which the pool can refuse while a departing worker holds the
single spawn slot, and a zero wake that lands on a departing worker's
abandoned registration is dropped (the Waiters contract text says the
abandoner re-checks; the scheduler worker does not). The fresh door and the
executor backlog are counted demand (`docs/plan/hints.md`, build step 1).
Candidates: count held wakes (register at hold, unregister at the sweep
confirm's forward) and a final pass at idle exit; or wait for hints step 3,
where a held wake is one item a worker takes. Unruled.

---

# Lock-free receiver stack for the executor handoff (2026-09-11) — SUPERSEDED 2026-09-25

PN rejected a lock-free stack (a Treiber stack cannot unlink from the middle)
in favour of mutex+list stacks multiplied by TryLock: `rdvq.inboxStacks`.

`rdvq.inboxStack` (`internal/rdvq/inboxonly.go`), the LIFO receiver
collection behind `Handoff`, is a mutex-guarded slice. It was off the hot
path while outboxes buffered the scheduler→executor hand-off; with outboxes
gone every `TryPushBack` and every executor registration takes the lock.
Replace it with a lock-free stack (an nbcq-style generation-stamped
structure), keeping the atomic empty flag the confirm-as-probe peek reads.
Measure first (BENCHMARKING.md methodology; P99/max under contention).

---

# Gated drain-side ops (2026-07-26) — DONE 2026-09-12 (`docs/plan/gated-drain-side-ops.md`)

Skimmer and funnel-accumulate get the launcher's full binder family; funnel
flush gets the plain half (`WithFlushLimits`, `WithFlushLimiterSet`). D3 folded
in. The weighted-instance concept is parked with its analysis in the plan doc.
Two deadlock families found by the sim and fixed with it: the park's confirm
only confirms (`Execution.MayStart`/`Ready`), and every registered rank of a
postponed admission is armed. Original item text follows for the record.

## The inline past-deadline flush skips the flush limits (found 2026-10-25)

When `Accumulate` returns a past deadline, `accumulate` claims the
instance and calls `fi.flush` directly on the accumulate's goroutine
(`funnel.go:698-704`). It takes no flush permits: only
`funnelInstance.Execute` gates them (`funnel.go:518-532`). But
`WithFlushLimits` says "whose flushes acquire a weight-1 permit from every
given plain Limiter before they run" (`funnel.go:164-166`), and
`docs/plan/gated-drain-side-ops.md` has no exemption for the inline
flush. Not ruled: an intended exemption (then document it), or a gap
(then the inline flush gates, e.g. the registering try that the
PostponeFlush wake trip uses — WORKING_NOTES "WHERE PostponeFlush RUNS").
Designed for the single-instance kind (PN 2026-11-01, WORKING_NOTES
"ITEM 5"): the inline flush makes the instance unreachable, then acquires
and claims the flush permits by the registering try. The multi-funnel
too (WORKING_NOTES "MULTI-FUNNEL INLINE FLUSH"). Not built.

## The resequencer redelivers a value after a handler error (found 2026-11-01)

`resequenceWindow.Accumulate` returns on a `Handle` error before it
deletes the entry and advances `next` (`resequencer.go:149-163`), so the
next `Accumulate` calls `Handle` again for the same value. The doc
promises each value is delivered "exactly once" (`resequencer.go:12-14`).
Not ruled: delete and advance before returning the error, or document a
retry.

## Funnel waits in today's code (found 2026-11-01)

Two waits that the agreed instance design (WORKING_NOTES "ITEM 5")
removes; trace them only if today's code ships before the build:
- the scheduled flush claims its flush limits and then waits for `mu`
  with no park bracket (`funnel.go:565`, `:579`); can it deadlock?
- the sweep's `inst.mu.Lock()` (`funnel.go:388`) can wait on the drain
  transition goroutine for a user `Flush` (a deadline-driven flush keeps
  its instance cached and holds `mu` through `Flush`, `:441-445`,
  `:579-582`); can it deadlock?

## Per-P intrusive instance stack (design item, 2026-11-01)

The multi-funnel's idle pool: per-P LIFO (the cut), intrusive and doubly
linked so a flush can unlink an instance from the middle, a lock per
stack, the instance recording its stack (WORKING_NOTES "MULTI-FUNNEL
SCHEDULED FLUSH"). Replaces the cache queue as a whole; design before
the build.

## The err accumulator factory shares state across instances (found 2026-10-25)

`FuncErrAccumulatorFactory` copies the same two functions into every
instance (`accumulator.go:198-200`), so instances have no state of their
own; `TestNewErrFunnel` needs a mutex around a shared slice. Ruled (PN):
remove `FuncErrAccumulatorFactory`, `NewErrAccumulatorFactory` and
`NewErrFunnel`; also drop `NewFnFunnel` and `FuncAccumulatorFactory`
(`NewAccumulatorFactory` returns `AccumulatorFactoryFunc[T]`). Keep
`NewErrAccumulator` and the intent aliases; fix their docs, the test,
`CHANGELOG.md:31` and `docs/decisions/API_DESIGN.md:384-402`. Lands with
the funnel instance cap's API (WORKING_NOTES "CONVENIENCE CONSTRUCTORS").

## Gated drain-side ops — original item

Directed delivery removes the structural obstacle to permit-gating
drain-side work: episodes and reservation lending cover the deadlock cycle
that forced the old prohibitions (funnel bodies are the existing proof),
and claim-only retirement serves inline execution on the pumping goroutine.
Revisit together, as one family: the Skimmer `WithLimits` prohibition
(`docs/limiter-suspend-resume.md:404`, now re-marked contingent rather than
axiomatic), limits for funnel flushes ("flush unlimited"), and D3's funnel
multi-limiter unification (below).

History trail (recorded 2026-07-31). The prohibition was axiomatic under
the suspend/reclaim engine — its two-class park taxonomy is sound only if
drain never waits on a permit (`docs/limiter-suspend-resume.md:404-410`) —
and the split design carried it forward as load-bearing ("limiters gate
intake, not drain", `docs/dispatch-execution-split.md:179-182`, which the
always-live-managers story also leans on). Phase 2b then demoted the axiom
to a default: `WithFlushLimits` / skimmer `WithLimits` designed as opt-in
gating, "a limited handler/flush acquires its own limiters … just another
limited body" (`docs/plan/dispatch-execution-split-phase2b.md:185-200`),
scheduled as C3 — drain limiting (same doc :299-302) and never built; the
ungated flush in today's code (`funnelInstance.Execute`, CP-B1b commit
5766fda) implements that default, not the old axiom. Open when this is
taken up: (1) default vs opt-in — phase 2b settled opt-in with free drain
as default, so gating by default argues against that reference; (2) API
shape — `WithFlushLimits` as designed, or folded into D3's unification;
(3) departure semantics of a gated flush admission — a departed flush is
an undelivered batch, and the per-instance wave barrier must still drop;
the adjacent precedent is fires' "must run even when the request that
spawned the flow was canceled" (`flowinst.go:624-626`).

Rulings 2026-09-09 (design conversation in flight; see WORKING_NOTES.md):
(a) a gated skim handler's miss postpones on the wave queue through the
sweep's requeue door; the yield never parks and always sweeps postponed;
the parking drives are the skim drain and block-and-help; the inline claim
on the pump may block. (b) Flush limits are plain concurrency limiters
only; the claim takes no done channel, so departure is impossible and the
barrier drops as today. (c) PARKED: weighted instance holding (charge per
input at accumulate, hold through the flush) — deadlock-prone by
construction (release waits on the wave's future) and, more generally,
weights cannot bound memory across a queue boundary (the queued value is
uncovered between the producer's release and the consumer's claim).
Limiters model resources used only DURING a body's execution, not along a
flow; flow-oriented limiters are a separate future concept. DOC
OBLIGATION: state this in the limiter documentation.

---

# Meta-chain relay pinning (2026-07-25) — DESIGN SETTLED 2026-07-26, needs build

**Record: `docs/plan/meta-chain.md`** (the construction rule — pooled
children always build on their user base, never stack; exit-splice with the
greedy shared skip test; the step protocol for async walkers; accounting
table and verification obligations). The item text below is the original
problem statement, kept for context.

**The law:** a fire-and-forget relay (each body dispatches its
successor from its body context and exits) pins O(relay length) `ctxMeta`s: the
live generation's meta transitively holds every ancestor meta back to the
origin, all freed in one iterative `unrefMeta` cascade only when the last
hop completes. Happy (uncontended) relays included — no permit accounts
involved. Invisible to `TestCtxMetaConservation` (the hook balances at
quiescence, after the cascade has already run).

**Origin:** the 2026-07-08 parent-refcount fix
(`docs/decisions/ctxmeta-parent-refcount.md`). Before it, `borrowBodyContext`
severed `parent` at async boundaries — relay chains could not form; the sever
was quietly doing the same bounding job on the meta chain that the old
wave-level cache conflation did on the permit forest. The fix removed the sever's
lifetime role (keeping only its isolation role, `permitRoot`) to close the
`borrowSrcCtx` use-after-free — trading a ~1/400 race for an unbounded pin
under this one workload shape.

**Why the ref is forced to lifetime (the real problem):** a body context is
`ctxpool.WithValue(srcCtx, m)` — it *descends from* the dispatch context, so
every `Value`/`Done`/`Deadline` lookup on the body's context (and anything
derived from it) traverses `srcCtx`'s chain for the body's entire lifetime.
The meta ref exists to keep that chain pool-valid. Releasing it early is not
an option; the fix must sever the **context descent itself** at async
boundaries.

**Constraints any fix must preserve:** the body's context must still supply,
from bounded sources — cancellation and deadlines (a submitter's ctx deadline
applying to the body is a user-visible contract today), flow riders (already
copied pointers with their own refs), and the body's own meta. Touches the
07-08 decision record, the "driver-link" tracing plans (which wanted the
walkable chain), and ctxpool descent semantics.

**Consequence elsewhere:** under `docs/plan/forest-severability.md`, permit
accounts are memory-backstopped by a meta-held lifetime ref, so contended
relays' accounts currently ride this same curve. Fixing the meta chain
improves the account memory curve with zero changes to the forest design.

---

# Scheduled Submits (2026-07-26) — FEATURE CONSIDERATION, needs design

Allow a Submit to be scheduled for a future time rather than admitted
immediately. Machinery candidates exist: the workq timed/due path and
`internal/delayq` already serve deferred flushes on the scheduler queue
(spawn-capable, so due-time wakes conserve). Design questions to work
through: where gating happens (admission gate at schedule time vs at due
time — presumably due time, so a scheduled item is not yet a registered
demand); backpressure semantics (Submit's blocking contract moves to the
due-time worker); wave lifecycle (does a scheduled-not-yet-due submit pin
the wave Open, and what do Close/CloseAndSkimAll/cancellation do with it);
context semantics (submitter ctx cancellation/deadline before due time —
note this holds the dispatch meta pinned for the delay, interacting with
"Meta-chain relay pinning" above); API shape (attributive `With*` config on
the op builder per naming conventions).

---

# Phase 3 cleanup audit (2026-07-13) — CURRENT

Compiled from a four-dimension smell audit (naming, public-API consistency, test
structure/coverage, design/vestigial/doc-gaps) run after the DEVELOPMENT.md guideline
tightening + repo-wide comment sweep (commits `5c545be`, `cc43813`). Effort S/M/L; risk
low/med/high. Items tagged `[tracked]` restate/supersede an item in the historical
sections below. Everything below this block predates the combiner reshape and is
partially stale — treat as historical reference.

## Sequencing (decided 2026-07-13, w/ PN)

Order: **Tier 3 → Tier 4 → Tier 5 → D3 → Tier 6**, then (later) **D2, Tier 1, Tier 2**.
D1 is DECIDED (below) and folds into Tier 4. Tier 2 is deferred and reframed — see its note.

### Progress (2026-07-13)
- **Tier 4 doc reconciliation (incl. D1): DONE** (commit `53103a6`) — doc.go/pin/hold/
  wavepermits/wave/funnel/accumulator/sim godoc moved to the shipped surface. Label-anchoring
  sub-item: filed (needs PN — homeless labels, see below). Design-doc (.md) reconciliation
  deferred to the tracked post-consolidation pass.
- **Tier 3 op-receiver rename: DONE** (commit `f5cd6a3`) — g/c/r → s/f/lc (+ funnelInstance
  `fi`, errAccumulator `a`), via gopls.
- **Tier 3 trace-region label fix: DONE** — `funnelInstance.funnel` → `.accumulate`.
- **Tier 3 "Task noun" rename: BLOCKED on D4 (below)** — attempted taskContext→launcherContext
  and ErrTaskPanicked→ErrLauncherPanicked, then REVERTED: `taskContext`'s stringer feeds a
  user-facing panic message ("Start called from task context…", task.go:38), and "Task" is
  LIVE public vocabulary — so this is a UX/vocabulary decision, not a mechanical rename.
- **Remaining Tier 3 (needs naming targets confirmed before mass-rename):** "Scatter"→PostWork;
  the Accumulator Func-naming (exported, exact target names); opaque locals (hbc/protoBB/fn/
  poolWork); D4. **Tier 5 (tests): not started.**

- **D4 — "Task noun" internal vocabulary.** `Task`/`TaskLauncher`/`TaskFunc`/`NewTask*` are
  live, deliberate PUBLIC API, so "task" is NOT a retired name like Gather/Combiner/Runner.
  But internally `taskContext`, `ErrTaskPanicked`, `taskWork`, `taskPostWork`, `boundTask`
  mix "task" with "launcher". `taskContext.String()` and `ErrTaskPanicked` surface in
  user-facing panic/error text ("task context", "task panicked"). **Decide:** keep "task" as
  the internal body-noun (it aligns with the public Task concept), or align internals to
  "launcher" (changes the two user-facing strings, needs the sibling-symmetry with
  skim/funnelContext). PN's call — affects user-visible wording. Effort M, risk med. NEW.

## Decisions

- **D1 — Reconcile the wave-agnostic / zero-value-Wave model with the shipped surface.**
  **[DECIDED 2026-07-13: the shipped code IS the intended target — `NewWave()` is required
  (a zero-value `Wave{}` has a nil handle and every method short-circuits to `ErrWaveDone`),
  `In` is by-value (`op.In(w)`), and the two-op-category split (Launcher/Skimmer
  wave-agnostic; Funnel/Resequencer wave-bound at construction) is intended. Fix the DOCS,
  not the code. Folded into Tier 4.]**
  `doc.go:9-36` (and `pin.go:32`, `hold.go:26`, `wavepermits.go:49`) advertise the
  `docs/plan/zero-value-wave.md` target — "zero-value Wave, no constructor, bind with
  `op.In(&w)`, no `NewWave`" — which that plan marks **LANDED 2026-06-23**. The code
  diverges: `type Wave struct{}` with `func NewWave() Wave` (`wave.go:47`) still present
  and used everywhere, and `In(wave Wave)` is **by value** (`launcher.go:119`,
  `skimmer.go:56`), so the `op.In(&w)` examples do not compile. Separately, the "ops
  carry no wave at construction / wave-agnostic op" claim (`doc.go:25,32`) holds only for
  Launcher/Skimmer — Funnel, Resequencer, RangeResequencer bind their wave at
  construction and have no `In()`. **Decide:** re-land the zero-value/pointer-`In` target
  and make all ops wave-agnostic, OR reconcile docs to the shipped `NewWave()` / value-`In`
  / two-op-categories reality. Gates most of Tier 6 and the doc reconciliation. Effort L,
  risk med. NEW.

- **D2 — [DEFERRED 2026-07-13: dig in later, after Tiers 3-6.] Extract the internal packages the internal-tests are signaling** (the
  DEVELOPMENT.md "complex internals → extract a capability" principle). The 7 in-package
  test files sort as: `internal/wavestate/inflight_internal_test.go` = trivial black-box
  flip (all methods already exported); `limiterset_internal_test.go` = small
  `export_test.go` shim; the rest are extraction candidates — `limiter` +
  `weightedlimiter` reach a shared hidden layer (the `semaphoreResource` /
  `weightedSemaphoreResource` permit adapters + `Overdraft` + raw `maxConcurrency`) that
  wants to become a **permits-backed semaphore package**, leaving `streampool.Limiter` a
  thin typed front; `bodyctx` + `ctxmeta` reach a **context / permit-scope subsystem**;
  `flow` reaches a **coalescing union-find with refcounted shared nodes**. Two audits
  reached the extraction conclusion independently. **Decide:** which extractions to do and
  in what order (limiter-family is the cleanest first). Effort L, risk med. `[tracked]`
  (WORKING_NOTES phase-3 backlog item 1).

- **D3 — [DONE 2026-09-10 with gated drain-side ops: Funnel AND-composes like Launcher, plus the weighted and set binders.] Funnel multi-limiter policy.** `Funnel.WithLimits` panics on more than one
  limiter (`funnel.go:131`, "Only a single limiter is supported") while `Launcher.WithLimits`
  AND-composes N deadlock-free; a funnel body takes weight-1 permits so joint composition
  is mechanically identical. **Decide:** unify (Funnel AND-composes like Launcher, add
  `Funnel.WithLimiterSet`) or keep single and document why. Effort M, risk med. NEW /
  partially `[tracked]` (§5 per-op combiner limits).

## Tier 1 — Pool/workq consolidation (highest leverage; already the branch's next major piece)

One pass retires the most findings. Confirmed scope from the audit:
- `taskPostWork.Execute` (`wave.go:910`) and `funnelPostWork.Execute` (`funnel.go:1036`)
  are now near-identical (differ only by the funnel permit gate + Waiting/releasePermit);
  `skimPostWork.Execute` (`wave.go:691`) is a third variant; none use
  `workq.ExecuteOrWait`. Extract a shared executor-handoff helper. Effort M, risk med.
  `[tracked]` (§Implementation improvements, lines 153/170).
- Vestigial params fall out here: `boundTask.Execute` passes `group` that the sole
  implementor discards (`launcher.go:353` `_ = group`, and it already stores `wk.group`);
  `newTaskPostWork` accepts a `deadline` it never stores (`wave.go:990`). Effort S each.
  (deadline `[tracked]` line 151.)
- File-org sprawl this pass can resolve: `wave.go` (~1056 lines: Wave API + waveImpl +
  taskWork + skim/taskPostWork + poolWork), `funnel.go` (~1118), `ctxmeta.go` (712, mixes
  ctxMeta with an unrelated `executionEnvironment` family → `exenv.go`). Effort M.
  `[tracked]` line 160.
- Fold in the low-risk correctness items: `ctx.Err()` → `context.Cause(ctx)` at
  `wave.go:667`, `workq/accepted.go:314,330,358`, `rdvq/waiters.go:31`, `rdvq/queue.go:102`,
  `rdvq/handoff.go:140` `[tracked]` line 172; `wavestate/inflight.go` `atomic.Int64` →
  `Int32` `[tracked]` line 182.

## Tier 2 — Dead-code disposition pass (deferred to run with D2 / Tier 1)

**REFRAMED 2026-07-13 (PN): "currently dead" does NOT mean "drop."** Each item below needs a
per-case verdict — some are genuinely deletable gut-to-no-op leftovers, but others may be
reserved API to WIRE UP, or a signal that a caller is missing. Do NOT bulk-delete; triage
each. Deferred to run alongside D2 / the Tier 1 consolidation (which will clarify what's
truly orphaned vs pending-integration). Candidates to triage (verify with a deadcode pass):
- `internal/ttrk` — entire package, zero importers. Effort S. NEW.
- `internal/execpool/executor.go:85-86` — `Acquire`/`Release` one-line delegators, zero
  callers. Effort S. NEW.
- `internal/trace/trace.go:89,116,159,168` — `Log`/`LongLogf`/`NewTask`/`Task.End`, no
  callers outside the package (code uses StartRegion/Logf). Effort S. NEW (decide: delete
  vs reserved API).
- `internal/omnipool/struct.go:181` — free `Clone`, unreachable. Effort S. NEW.
- `funnel_legacy_bench_test.go` — does not compile even under its `psg_wave3_legacy_bench`
  tag (`streampool.Task[T]` no longer exists). Port to current API or delete file+tag.
  Effort S. `[tracked]` (lines 140-147). NB the tag name itself is retired terminology.
- `internal/sim/run.go:585-586,612,643`, `plan.go:361` — dead ignored locals/params.
  Effort S, low value (test infra). NEW.

## Tier 3 — Finish the op-trio rename (internal terminology retirement)

The public rename (Gather/Combiner/TaskRunner → Skim/Funnel/Launcher; job → wave) never
reached the internals. Biggest single naming smell:
- **Receiver letters re-encode the retired names**: every Skimmer method uses `g` (Gather),
  every Funnel `c` (Combiner), every Launcher `r` (Runner) — root + `internal/benchapp` +
  `internal/sim`. Rename to `s`/`f`/`l`. Effort M, risk low. NEW.
- **"Scatter" is the internal verb for the public "Submit/dispatch"** and splits the
  decorator family: `launcherScatterWork`/`limiterScatterWork`/`newScatterWork`
  (`launcher.go:288,423`, `limiter.go:157`) vs the sibling `*PostWork` (funnel/skim/task).
  Unify on `*PostWork`. Effort M, risk med. NEW.
- **Accumulator adapter family is incoherent**: `FuncAccumulator*` prefix (`accumulator.go:38,97,150,190`)
  fights the codebase-wide `*Func` suffix (HandlerFunc/TaskFunc/...); `AccumulatorFactoryFunc`
  vs `FuncAccumulatorFactory` are two names for one idea 7 lines apart. Effort M, risk med. NEW.
- **"Task" half-retired body noun breaks trio symmetry**: `ErrTaskPanicked` (vs
  `ErrFunnelPanicked`, `errs.go:8`); enum `taskContext` (vs `skimContext`/`funnelContext`,
  `ctxmeta.go:26`); launcher pipeline mixes `newTask`→`launcherWork`→`taskPostWork`. Effort
  S-M, risk med. NEW.
- Comment/trace leftovers: "gather"=Skim in `ctxmeta.go:210-222` comments; `funnelEngine`
  (removed) in `accumulator.go:61` and public godoc; mislabeled trace region
  `"funnelInstance.funnel"` inside `accumulate` (`funnel.go:594`); `funnelWork.Funnel(ctx)`
  method reads as verb-as-noun. Effort S. NEW.
- Opaque locals/fields: `hbc`→`inst` (`funnel.go:870`), `protoBB`→`blockBehavior`
  (`wave.go:150`), `fn Funnel[T]`→`funnel` (`funnel.go:785`), `poolWork`→`baseWork`
  (`wave.go:959`, "pool" is loaded). Effort S. NEW.
- **Decide fold-in of the already-tracked renames**: `ErrJobDone`→`ErrWaveDone` (line 114),
  `permits`→`pforest` (line 119), `Free`→`Recycle` + Recycler interface (lines 166-167).
  These are the same "finish the rename" theme — do them in this pass or keep separate?
- `internal/sim` is a self-contained pre-rename vocabulary island (subjob/StartTask/scatter).
  Effort L. `[tracked]` (lines 41-43, 156 sim rationalization).
- **"wake" → "notification" in the generic layers** (ruled 2026-09-03 with the workq
  pull redesign: `AddWorkResult.Notified(n)` / `.notification`, `notificationCh`). Inside
  `workq` and `rdvq` the value is a `Notification`; "wake" is the permits instantiation's
  name (`permits.Wake`) and the older wave-code vocabulary (`workWoken`/`blockWake`,
  `wakeOrSpawn`, `heldWakes`, `wakeCh`, "wake relay"). Scrub everywhere, permits included
  (`permits.Wake` → `permits.Notification`, `ForwardWake`, the demand's "wake outstanding"
  bit), the root package's driver code, and the docs that use "wake" for the value
  (notification-conservation.md is the reference; it already leads with "notification").
  Effort M, risk low. NEW.

## Tier 4 — Doc reconciliation + label anchoring

- Reconcile `doc.go` + `pin.go`/`hold.go`/`wavepermits.go` to the shipped API (blocked on
  D1): the `op.In(&w)` examples don't compile; "there is no constructor" contradicts
  `NewWave`. Effort M once D1 is decided. NEW (generic reconcile `[tracked]` line 245).
- Public godoc leaks internal vocabulary/mechanics: `waveImpl` doc-links on Wave methods,
  refcount/generation language on `NewWave`, "funnelEngine drain" on Accumulator,
  phantom `[Funnel.Start]`/"Start or TryStart" references on Funnel (`funnel.go:21,29` —
  methods that don't exist). Effort S. NEW / `[tracked]` line 245.
- `internal/sim/doc.go:16` advertises a "probabilistic mode" (per-invocation draws, Max
  bounds) that the runtime doesn't implement — `drawDuration`/`rollProb`/`shouldReturnError`
  are constant/threshold stubs (`run.go:750-764`). Drop the prose or implement. Effort S. NEW.
- `docs/decisions/backpressure-and-reentrancy.md:512` documents an `Accepted{deferred,
  upstream}` struct that no longer matches `accepted.go`. Effort S. `[tracked]` line 243.
- **Label-anchoring pass** (needs PN — requires knowing what each label denotes; NOT
  auto-fixed to avoid fabricating citations). Investigated 2026-07-13:
  - **Genuinely homeless (defined in no doc — write a definition or a labels glossary):**
    "Design B" (used in workq comments; the one docs hit, limiter-resource-classes.md:215,
    only *references* "Design B precedent of the queue owning its deadline timer" — never
    defines it); "resolution (c)" (permithandle/permits, no docs hit); "CP-B1b"
    (`pool.go:29`, no docs hit).
  - **Have a home doc but not cited beside the use (mechanical once confirmed):** "CP-F7",
    "Phase 2b", "Decision 1-4" (weighted-acquisition et al.). Add an inline `(see <doc>)`.
  Effort M, risk low. NEW.

## Tier 5 — Test coverage gaps

- `rdvq` `testPopFrontFunc` (`internal/rdvq/inboxonly_test.go:168-183`) is timing-dependent:
  a sender sleeps 5 ms before pushing and the select body waits 10 ms before abandoning,
  and the test asserts the value arrived late inside that window. Under CPU contention (the
  full `go test -race ./...`) the sender can miss it: seen 2026-10-11, failing in
  `InboxQueueQueue/PopFrontFunc` on a change that touches no `rdvq` code. Replace the sleeps
  with an explicit handshake. Effort S.

- `AccumulatorFactory.Close` firing at funnel refcount zero — **no test** (an orphaned
  comment describing one was deleted from funnel_test.go). Easiest win. Effort S.
  `[tracked]` (WORKING_NOTES backlog).
- Goroutine-leak harness — no `goleak` (or NumGoroutine-delta) anywhere; add to TestMain for
  root + key internal pkgs, gate drain/cancel/shutdown. Effort M. `[tracked]` line 206.
- Wave-level scale-to-zero — only the executor pool is covered
  (`internal/execpool/pool_test.go:102`); no Wave/global-worker/funnel-pool test. Effort M.
  `[tracked]` line 204.
- Panic-through-framework — no test drives a user panic through dispatch; assert it
  propagates verbatim, accounting stays sound, and a user-body `recover()` leaves the wave
  usable. Effort M. `[tracked]` line 207.
- Shutdown-sequence / resource-cleanup asserts (pins/permits/contexts released) after cancel
  and after normal drain. Effort M. `[tracked]` line 209.
- Optional: a `limit ∈ {1,2,3}` deadlock sweep over a fan-out/nested-drain shape as an
  explicit unit test (today only the sim exercises this systematically). Effort S. NEW.
- Test-hygiene: sleep-based synchronization in `limiter_internal_test.go:98,154` (replace
  with an observable parked-count signal); the ~11k-line skipped golden fixture in
  `internal/sim/plan_test.go` (regenerate against current Plan vocab or assert structural
  properties instead). Effort S/M. NEW (fixture `[tracked]` sim rationalization).

## Tier 6 — API completeness (mostly gated on D1/D3)

- Complete the Fn/Err/Task constructor matrix + void-T aliases: it is complete only for
  Launcher — no `NewTaskSkimmer`/`NewTaskFunnel`, no `Err*`/`Try*`/`SubmitErr` on
  Resequencer/RangeResequencer (which expose only Submit + SubmitResult). Consider a
  table-driven/generated per-op surface. Effort M, risk low. NEW.
- Weighted-limiter surface: a paused (ceiling-0) `NewWeightedSemaphore` is constructible but
  has no exported raise; `SetMaxConcurrency` is a panicking free function keyed to plain
  Semaphore only. Give WeightedLimiter a symmetric adjuster; prefer a typed handle over the
  panicking free function. Effort M. `[tracked]` (WORKING_NOTES step-4 typed Semaphore handle).
- Thread-safety contracts: the task-context dispatch-prohibition caveat lives only on
  `Launcher.Submit` (add to Skimmer/Funnel Submit or state "safe here"); `Wave` has no
  type-level thread-safety statement though every op does. Effort S. NEW / `[tracked]` line 135.
- Funnel receiver shape: `*Funnel[T]` pointer receivers on Submit/TrySubmit (no field
  mutation forces it) vs value receivers on Launcher/Skimmer — imposes addressability on
  callers. Convert to value. Effort S, risk low. NEW.
- `Forever` docstring (`forever.go:8`) lists TrySubmitResult twice and names only TryStart;
  generalize to "all Try* methods". Effort S. NEW.
- Label `streamgrpc`/`streamhttp` as example packages so their app-shaped surface isn't read
  as a canonical wrapper API. Effort S. NEW.

---

## Pre-existing nested-drain `-race` hang (~1/120) — needs the dispatch/execution split (2026-06-24)

`TestBySimulation -race` wedges intermittently (~1 in 120 runs at default config) in a
nested-drain deadlock: pool workers all parked inside blocking bodies (nested
`CloseAndSkimAll`, or a funnel accumulate blocked in the wave governor while holding the
instance mutex), so the innermost subwave's relief path (a flush or skim) starves of
workers. **This is pre-existing** — confirmed at the same rate on the pre-`combiner`
baseline (whose dump shows `funnelEngine.flusher`/`cpWorker` + nested `CloseAndSkimAll`).
It is the dispatch/execution **conflation** (a pool worker both dispatches and runs
blocking user code), which `docs/dispatch-execution-split.md`'s manager/executor split is
designed to eliminate. Not introduced by the funnel-engine removal (that cut is at
baseline parity after fixing two spawn regressions; see `docs/plan/funnel-engine-removal.md`).
Resolve as part of the executor/manager split.

## streampool.Wait should clear ctxpool caches (2026-06-23)

`streampool.Wait()` joins the global pool's worker goroutines on definitive teardown.
After that join it should also clear all cached child contexts in `internal/ctxpool`
(the process-wide parent-ctx→childPool map): with no live workers there are no
borrowers, so the reuse caches only pin contexts (and their values) until their parent
ctx is GC'd via AfterFunc. Needs a `ctxpool` "clear all" entry point (it currently only
evicts per-parent on AfterFunc) wired into `Wait` after the worker join.

## Sim generalization / rationalization (post-B3-hang, 2026-06-23)

Surfaced while hunting the B3 cutover hang (`internal/sim`): the harness is hard to
*target* — fine for broad random coverage, awkward for reproducing a specific scenario.
After the hang is fixed, generalize:

- **Op-mix / topology controls.** Generation is `Count`/`MaxDepth` + structural DAG
  wiring only (funnels→shallower sinks, fan-out from bodies). No knob to dial the op
  *mix* or force a specific shape (e.g. a funnel under a subjob, a particular fan-out).
- **No cross-wave op submits.** Subjobs only inherit limiters (`run.go` `ensurePools`);
  the generator never exercises child→parent or parent→child op submits, though the API
  supports it (ParentExposedOps). Coverage gap *and* a missing control.
- **Deterministic hand-built `Plan` path.** Everything routes through `rapid` + the
  generator; add a clean "construct a fixed `Plan` literal and run it via `sim.Run`"
  entry point for repro/debugging (would have saved much of the hang hunt).
- **Stale bits from the rename/cutover:** `extract-sim-*.sh` markers (see the
  sim-trace-debugging skill — they grep pre-rename strings); commented diagnostic knobs
  in `simulation_test.go` use stale names (`planConfig.streampool.Task...`).

## Refactor status (2026-06)

The combiner branch has progressed substantially beyond its original scope. See `WORKING_NOTES.md` for the live status of the in-flight reshape. Highlights of what's complete on the branch as of `aab904c`:

- Thread A: Handler[T] unification + op trio rename (`Gather`→`Skim`, `Combiner`→`Funnel`, `TaskRunner`→`Launcher`) + Launcher arity collapse + Submit/SubmitErr/SubmitResult dispatch family.
- Thread B: wave-at-construction with nil-sentinel resolution + worker plumbing so nil-wave ops dispatch correctly from inside any op body + factory pass through psgwf / otpsg wrappers.
- psgfn folded into top-level psg; AccumulatorFactory is an interface with `Close() error`; full convenience constructor surface (`NewFn*` / `NewTask*` / `NewErr*`) per op; void-T type aliases.
- Thread C v0.1: `Forever` sentinel + dispatch `(bool, error)` refactor. Full Try* honoring deadlines: see "A try submit does not wait for its deadline" above.

The next major piece is **Pool/workq consolidation** (merge TaskPool + FunnelPool into one Pool, rationalize workq integration).

### wave-5b: per-wave cancellation/teardown — SUPERSEDED by the 2026-06-21b Wave lifecycle (see WORKING_NOTES top banner)
- **The framework-force-abort design is retired.** The original plan here (Wave
  holds `waveCtx = WithCancel(poolCtx)` + an **nbcq pool of per-execution
  contexts**; workers run user code under a borrowed wave-exec ctx so a cancel
  reaches permit-holding producers) is rejected by the finalized lifecycle:
  **cancellation = the drive ctx, pure — NO framework force-abort.** Its premise
  is also now false — workers belong to the GLOBAL pool, not a per-wave Pool
  (Pool was folded into Wave, `5bf2e7c`), so the "cancelled subwave can't reach a
  producer in another pool → teardown deadlock" path no longer exists. In-flight
  work runs under its own submit ctxs; cancel those (usually the same ctx) to
  stop it. No goroutine leak: `streampool.Wait()` joins idle global workers. The
  reclaim "never abandon / no unpermitted resume" correctness moves to
  **permit-core** (`docs/permit-core.md`, thread C2).
- **Still a live regression target:** the committed sim coverage
  (`Subjob.CancelProb` + shared limiters) that reproduced the old teardown
  deadlock + reclaim over-admission must stay green through the lifecycle (B) and
  permit-core (C2) cutovers.
- **Trim excessive build-up of nbcq reuse caches.** (Independent of the
  cancellation design.) The `instanceQueue` (`funnel.go:318`, an
  `nbcq.Queue[*funnelInstance[T]]` of spent flush shells) leaves a high-water
  pool of idle shells after peak-concurrency bursts; permit-core's per-pool
  permit caches have the same shape. Worth a shared trim/cap mechanism over the
  nbcq reuse-cache pattern rather than bespoke ones.
- **Revisit the joined-context adapter when tackling Flows.** RESOLVED (2026-07-03):
  the converged flow design (`docs/decisions/flow-design.md`) derives no cancellation
  from flow values and never merges cancellation scopes — a request ctx enters as a
  consultative flow *value*, never a parent of framework ctx derivation — so no
  adapter is needed. (Original question: a framework-native alloc-free / mutex-free
  `AfterFunc`-equivalent hook would only have been needed if Flows had to merge two
  *genuinely independent* (non-ancestor) cancellation scopes.)

The sections below are the original pre-refactor TODO. Many items are now stale or superseded; treat them as historical reference and consult WORKING_NOTES + CHANGELOG for current scope.

## Limiter / livelock investigation follow-ups (2026-06-14)

> **REFRAMED (2026-06-20) — see `docs/dispatch-execution-split.md` + WORKING_NOTES.**
> The limiter-livelock approach pivoted: the partial spawn-token fix (`6d77ce2`)
> closed the dominant case, and the recurring deadlock *class* is now targeted by
> the dispatch/execution split + the hierarchical permit cache (eager suspend/reclaim
> → cache-and-steal; deadlock-free per-limiter, no global scheduler — see
> `docs/permit-core.md`). The `acquireOrWait` block-loop follow-up below is in code
> that redesign retires; the `ErrJobDone`→`ErrWaveDone` rename stands regardless.

- **`acquireOrWait` error-path latent permit leak (defensive — NOT the proven
  livelock cause).** In `acquireOrWait`'s block loop, `if err != nil { return
  false, err }` discards a permit that `confirmFn` may have already latched
  (`b.held`). If `blockFn` (`Pool.block`) ever returns a real error
  (`ErrJobDone` / ctx cancel) coincident with a `confirmFn` grant, the caller
  (`limiterScatterWork` / `funnelWork`) returns on the error without running the
  gated work and is requeued (not freed), so the handle's `Free` release
  backstop never runs and the HELD permit leaks. **This is NOT what fails the
  `TestBySimulation -race` gate** — disproven 2026-06-14: a log-only variant
  (postpone-on-latched-error disabled, branch instrumented) hung 4× with
  **zero** occurrences of the latched-error branch, so it never fires in the
  repro. But it's a real latent hazard; close it defensively (postpone the
  latched permit before returning the error) once the actual livelock fix
  lands. See WORKING_NOTES for live root-cause status.

- **Rename `ErrJobDone` → `ErrWaveDone`.** Legacy "Job" vocabulary; the
  user-facing sink is now a Wave. ~12 usages (errs.go, funnelpool.go,
  limiter.go, job.go doc comment). Fold into the broader Job→Pool/Wave naming
  reconciliation with the other deferred combiner-era renames.

- **Rename the `permits` package → something like `pforest` (PN, 2026-07-10).**
  The package is the permit-cache forest, not the permits themselves; fold into
  the same naming-reconciliation pass as the item above.

## Combiner Branch Pre-Merge Tasks (original list — partially stale)

Items to complete before merging to main branch.

### 3. Documentation updates
- Complete review and update of doc comments for all new/modified public APIs
- Update README with information about the new combining architecture
- Add a Combiner example to the README Features section
- Create a playground example for the new combining architecture
- Ensure that examples do not use any internal packages (e.g. exmpclk)

### 5. API finalization
- Review and document thread-safety guarantees for remaining public APIs
- Add a way to force creation of a new work group
- Maybe remove psg prefixes from psg-go subfolders, but leave the prefixes in the package names?
- should combiner concurrency limits be specified per-combineop instead of or in addition to the combiner pool?

### Wave 3 follow-ups
- **Migrate the combiner throughput benchmark to the Wave 3 API.** The
  pre-Wave-3 benchmark in `combiner_test.go` was lifted out to
  `combiner_legacy_bench_test.go` behind the `psg_wave3_legacy_bench`
  build tag because the value-returning Task shape is gone. Per
  REFACTOR_PLAN.md (combiner-benchmark requirements session), this
  needs a dedicated design pass — what metrics we still want to track
  in the new model — before being brought back online.

### 6. Implementation improvements
- **Change `rdvq.RenotifyFunc` to a `Renotifier` interface** so the infrastructure can free pooled renotifier objects in all cases (not just when invoked). The remaining workaround is in `wrappedRenotify` (rdvq/notifier.go) which self-frees inside its renotify callback — works on invocation, leaks on replacement/discard. Less urgent now that the orphan task queue and `orphanedTaskRenotify` are gone. See WORKING_NOTES "Renotifier lifecycle". Files: `internal/rdvq/notifier.go`, `internal/rdvq/waiters.go`, all `Notify()` callsites.
- **Make sure that calls to Gosched are interleaved with checks for deadline/cancellation**
- **Consider refactoring `taskPostWork.Execute()` to reduce duplication with `workq.ExecuteOrWait`** — about 80 lines of similar try/subscribe/block logic. Has unique requirements (custom TryPushBack, demand-registration side effects, blocking via PushBackFunc + BasicPushSelect) so not trivial. Evaluate if a `TryPostBehavior` abstraction is worth the complexity. See WORKING_NOTES "ExecuteOrWait duplication".
- Improve detection of top-level vs. child tasks to prevent adding new top-level tasks after Close() (use ctxMeta to allow new scatters only to finish workflows already started)
- Rebuild otpsg module as v2 on flows: span carried as a FlowKey value, span.End() as a follow-up firing at the flow's true end; delete propagation.go/tracing.go (subsumed), keep metrics.go/logging.go as op-instrumentation (CP-R7)
- consider removing combiner goroutines' doneCh and dedicated goroutine now that select on it happens only in the slow path
- profile (memory, cpu, blocking) again after all the recent refactoring, see if there are any more obvious targets or low-hanging fruit
- review again for readability
- make sure all exported functions emit trace regions
- reorganize code within large files like job.go
- re-review tracing guidelines in DEVELOPMENT.md
- figure out what to do about trace.IsEnabled everywhere (if, how)
- review and understand processing and waiting aggregation throughput and speedup graphs
- enable cyclo and fix issues
- can we integrate taskWork into combineTask and gatherTask?
- rename Free to Recycle, add Recycler interface from which other things can derive
- Expose all user code integration points as interfaces with Recycle (Recycler), then add convenience functions that use pooled objects to wrap implementation-by-closure; perhaps reserve psgfn for the convenience functions and add a separate package for the integration interfaces?
- ~~Make sure job.governor is really necessary~~ — it was not: retired 2026-09-09 (`docs/plan/workq-split.md` item G)
- Add Deadline to workq.Execution and make sure that it's set and respected everywhere, especially when blocking
- Abstract logic in *PostWork and perhaps make it extend from workq.ExecuteOrWait?
- Consider an addition to omnipool to codify the pattern in which a monotonic ID field is used to guard against reuse of a object that has already been pooled.  it's a form of weak reference.
- Always return context.Cause(ctx) instead of ctx.Err()

## Post-Merge Enhancements

Items that can be deferred to GitHub issues after the combiner branch is merged.

### Implementation improvements
- fix LockAndSetQueueFunc ugliness
- fix addWork ugliness
- fix inconsistencies between refcounting (and pooling) implementations: semantics re locking, naming, etc.
- consider whether any atomic.Int64s should instead be atomic.Int32 (e.g. InFlightCounter, concurrency tracking in sim/run.go)
- consider whether to use hierarchical timing wheels to avoid O(log n) heap overhead of go-native Timers, esp. for Flush.
- consider where and what kind of additional governors might be needed to avoid having more work in-flight than actually required: permit exhaustion, memory exhaustion

### Performance Optimizations
- DEFERRED (PN 2026-11-03) until a real use case needs it. The multi-funnel already gives affinity of state (one instance for each P). Deferred with it: placing work by op, wave or key; goroutine sets per pool (Go binds goroutines to cores only by making them threads); cohort scheduling beyond funnel usage patterns (a pickup policy changes the order of service). Analysis: WORKING_NOTES.md "OPERATION AFFINITY DEFERRED". The item as written before: Explore operation affinity for worker goroutines to improve cache-line efficiency (generalizes the older "combiner goroutine ↔ combiner instance affinity" idea to all op types). Motivation sharpened by the ultrapool analysis (ARCHITECTURE_COMPARISON.md §6): its random shard pick deliberately trades cache locality for load spreading; psg could plausibly get both. Today rdvq's LIFO inbox stack gives *worker-temporal* locality (the most recently active worker picks up the next item) but is op-blind — work from different ops interleaves through the same queues. No affinity key is plumbed (the per-work `GroupID` was removed 2026-10-02 as unused); what's missing is a key and a pickup policy that prefers same-key work per worker, with a fallback so affinity never starves throughput. There are several candidate affinity dimensions to weigh, not one: per-instance (the original funnel idea — accumulator state is the hottest win), per-op, per-wave, and key-based (would compose with the "keyed combine and reduce" enhancement below). Dimensions can conflict with each other and with LIFO scale-down; choose by measurement, not principle. Sequence after the Pool/workq consolidation — the pickup paths are exactly what that pass restructures.
  - Funnel idle pools per P (PN 2026-10-25): sync.Pool's sharding trick (per-P private slot + shared
    list, steal on miss) for the instance cap's idle pool. Not sync.Pool itself: it
    drops items at GC, and an idle instance holds unflushed state. A take must steal from other Ps
    before reporting none (the pool must not hide an idle instance), and the sweep's take-until-empty
    covers every shard. SUPERSEDED IN PART (PN 2026-11-01): LIFO only (the cut), and intrusive and
    doubly linked so a flush can unlink from the middle — see "Per-P intrusive instance stack".
- Adapt psg to ultrapool's cross-library benchmark suite (`maurice2k/ultrapool` `benchmark/`) — ready-made fire-and-forget workloads with adapters for ants/pond/gammazero/fasthttp already written; supplies the cross-library numbers ARCHITECTURE_COMPARISON.md calls for before the README comparison table is published. Extend with latency percentiles (P99/max are primary; the suite measures throughput only). See POSITIONING_RESEARCH.md "Addendum: ultrapool".

### API Enhancements
- Support QoS/prioritization at admission (top-level submit). Context (2026-10-21, WORKING_NOTES "YIELD UNDER A PRODUCER TASK" and "ONE BACKPRESSURE DOMAIN PER POOL"): work in process goes before new work, and one pool is one backpressure domain, so a limiter used by one entry point's skims holds admission for every entry point in the pool. Admission order is where entry points sharing a pool could be given different priorities.
  - Pump-callback idea (PN 2026-10-22, not settled). Today a top-level submit fixes its choice before the wait: the work is built (launcher.go:259), then the yield serves work in process (ctxmeta.go:347-366), then admission waits for permits and an executor (wave.go:866-884); a higher-priority request arriving during the wait cannot overtake. Basic shape: a package-level call on the poolCtx (e.g. `Admit(poolCtx, choose)`) yields first with no work built, then calls `choose(ctx)`, which submits the best work given current state; its submit's own yield finds almost nothing. Fixes the stale choice across the yield. Does NOT fix the permit wait: calling `choose` when admission is possible needs the work's limiter before the choice (the same problem that ruled out a count per limiter); a narrower form could call it when an executor would take a body (worker supply only). Related need: a multiplexing goroutine must wait for input (select over its entry points) while it pumps; today it can only alternate the package-level TrySkim with its select — a "pump until one of my sources is ready" call would serve that shape better.
- Make sure that launching into a parent wave is indeed not possible to support
- Evaluate an `iter.Seq`/`iter.Seq2` interop surface for result consumption (e.g., ranging over skimmed results). The 2026-06-12 competitor sweep (POSITIONING_RESEARCH.md "Competitive landscape sweep") found Go 1.23 iterators becoming the result-streaming substrate across new entrants (rill, firetiger-oss/concurrent, samber/lo) — the most likely leapfrog vector if psg lacks an interop story. Design direction (PN, 2026-06-12): a natural layer built over a Skimmer — range-over-func iterators are push-style (the loop body is the `yield` callback) and a Skimmer's handler is already a serialized push callback, so the adapter is nearly shape-preserving (handler → yield; `iter.Seq2[T, error]` for the error flow). The design crux is the early-termination contract: what breaking out of the range loop means for the wave (stop consuming vs. cancel vs. drain) must be pinned down explicitly.
- Consider adding helper methods for common combining operations (e.g., counting, grouping, mapping)
- Add keyed combine and reduce functionality. PN 2026-10-25: a keyed funnel is just a funnel with its
  own identity (one per key); what may be worth supporting is MANAGING A SET of keyed funnels (create a
  key's funnel on first use, retire it, route by key). A different thing from the funnel instance cap's
  idle pool, whose take never sees the input (WORKING_NOTES "FUNNEL INSTANCE CAP", c1).
- Consider making it possible to positively close and release task and combiner pools without shutting down the overall job?
- Add generic hooks in core PSG for key lifecycle events
- Add metrics hooks for pool resource utilization (in-flight tasks, queue depth)
- Add hooks for job-level monitoring and statistics
- Create standard interfaces for instrumentation providers
- debug mode that runs everything in a way that makes logic easy to debug, ideally in a single goroutine
- consider publishing generally-useful internal packages as standalone projects
- consider adding environment variable-based configuration of PSG default tuning parameters 
- consider adding https://github.com/glycerine/gown annotations and supporting Gown analysis of application code

### Additional Tests and Examples
- Make sure that combiner pools scale down to zero
- Test automatic flushing behavior based on timeout settings somewhere other than just benchmarks
- Ensure no goroutine leaks in any scenario
- Test and ensure correct ongoing behavior when user code recovers from panics that propagated through the framework
- Test edge cases with cross-job context propagation
- Add tests verifying proper shutdown sequence and resource cleanup
- Test multithreaded gathers

### Design Documentation
- Update and refine design docs to make them more readable and less AI-fueled dumps of bullet points
- Add documentation that compares rdvq.Waiters, workq.Watchers, and workq.Waiters with condition variables
- Better establish the theoretical basis of notification conservation and find a way to measure and verify it (the "Formal verification & foundations" items below are the concrete follow-through on this)

### Formal verification & foundations

Defer until after the Pool/workq consolidation lands — formal models rot against a moving design, and these protocols are exactly what that pass restructures. Ordered by ROI.

- **Write up the invariants + happens-before contracts as adversarial prose first** (cheapest, survives refactors better than a model, often finds the bug before any tool). Two highest-value targets:
  - rdvq's register → recheck (`confirmFn`) → block → notify path. Enumerate every interleaving of the race window flagged at `internal/rdvq/queue.go:339` (confirmFn consuming an outbox value while a parallel sender pushes) and argue no item is lost and no waiter blocks forever. Files: `internal/rdvq/queue.go`, `internal/rdvq/waiters.go`.
  - delayq's CAS-min `nextDeadline` with pre-snapshot republish — the "Schedule lowers the deadline between my snapshot and my CAS, so the loser re-surfaces on next Drain" argument. Files: `internal/delayq/delayq.go:172-185, 285-290`.
- **One small TLA+/PlusCal (or Spin/Promela) model of the wakeup protocol**, checking deadlock-freedom + "every pushed item is eventually received." Keep it abstract — model the protocol, not the Go. Be explicit that this proves the *design*, not the binary: translation fidelity is the main gap. Weak memory is a smaller gap than it looks: the Go memory model (Go 1.19+) makes `sync/atomic` operations sequentially consistent and gives data-race-free programs sequentially consistent semantics, so TLA+'s sequential-consistency assumption holds for race-free code. The `-race` gates check race freedom only on the executions they observe.

#### Ranked verification risk targets (where a proof is most likely to surface something or fail to close)

Findings from an adversarial read on 2026-06-06. NB: no concrete bug was proven — these are ranked *risk* assessments, ordered by where to spend verification budget first. Some overlap with the items above/below; treat this as the prioritized "where to look" index.

1. **`aptr.go` `np`/`a128` reconciliation — bespoke, off-paper, highest risk** (`internal/nbcq/aptr.go`). Two separate obligations, both resting only on a comment:
   - *Progress*: `Load` looks, and yields, until `addr(np) == a128[0]`. Found 2026-12-13: the retry of the old `updateNodePtr` did not converge when a writer swapped on a pair before the `np` write of that pair (an ABA on `np`, which has no count), and the words stayed different for good. `CompareAndSwap` now refuses such a swap and panics if its `np` write fails; the type comment in `aptr.go` has the argument, made by hand (`docs/decisions/nbcq-pointer-and-layout.md`, Decision 2). A model checker should confirm that argument, and the one `Store` in `nbcq.go` that the type does not check.
   - *GC keep-alive*: the invariant "a node held in `a128` only as a raw `uintptr` is also kept alive by `np` or a live `pointer[T]` local" is invisible to the type system; the `:71-72` comment is the entire proof. A refactor that returns from the break path while the node is reachable only via the uintptr is a use-after-free **the race detector will not catch** (reachability bug, not a data race). Existing item below ("Targeted `-race` stress on the aptr.go GC-shadow-pointer seam") is the cheap first cut; this is the case for going further.
2. **Renotify conservation discharge — most likely to fail a *no-deadlock* proof** (`internal/rdvq/notifier.go:49-56, 89-94`). `wrappedRenotify` only fires `wrappedFn` / returns to pool **when `renotify()` is actually invoked**. Benign reading = pool leak (already filed under "Implementation improvements"); malignant reading = if an enqueued listener entry can be discarded without invocation, a real wakeup is **lost** → deadlock. The "if I don't consume, I re-propagate" obligation is *conditional on invocation here*, not unconditional. Open question to settle: is the discard/replace path actually reachable? This is the author's own acknowledged soft spot (`WORKING_NOTES.md:736`) — strong signal.
3. **delayq `wake` ↔ park handshake — cross-module, adversarial-scheduler-sensitive** (`internal/delayq/delayq.go:179-181, 194-196, 285-291` + workq park side). delayq's CAS-min republish is internally clean, BUT in the Schedule-during-Drain race `republishNext` returns the heap min, which can be *later* than the deadline a concurrent `Schedule` just installed in the atomic; the caller arms its timer off that returned value. Correctness then depends entirely on `Schedule`'s `wake()` reaching a worker before it commits to sleeping on the stale-late timer. delayq explicitly punts this ("may or may not be observed… call Drain again"), so **the no-lost-wakeup obligation actually lives in workq, across the wake/park boundary** — classic notify-before-park, split across two modules. Also: `Yield`'s unconditional `Store(MinInt64)` (`:300`) clobbers a concurrent CAS-min — benign for its purpose but widens the interleaving space.
4. **ABA-tag axioms spanning multiple sites — won't "fail," but can't be claimed "proven" without stating them** (`internal/nbcq/nbcq.go:52-55, 75-78, 185-194`). The per-node `next.count` reuse trick deviates from the textbook freelist: `next.count` is **never reset** across pool reuse and the safety claim needs two explicit axioms a checker would force you to state — *never reset* and *never wraps (uint64)*. Both practically unbreakable, but "never reset" is one well-meaning `Reset()` cleanup away from silent breakage. **Action: add guard comments at all four sites** (Init, Reset, D19, and the omnipool-reuse assumption) tying them together so the invariant isn't accidentally severed; and write any eventual theorem as "correct assuming no 64-bit wrap."
5. **rdvq `PopFrontFunc` at-most-one-value invariant — provable, but has a track record** (`internal/rdvq/queue.go:312, 318, 336-342`). The `panic` guards assert `ok` is set at most once across `confirmFn` / `processOrphanFn` / `selectFn`; the waitInbox-before-stack-inbox registration flip is what makes double-delivery impossible. Probably correct as written, but this is the exact spot that already produced a real dropped-notification bug (`WORKING_NOTES.md:59-61`) — delicate enough to model-check rather than trust. (Overlaps with the adversarial-prose item above.)
- **Make the "notification conservation" claim defensible** (currently the boldest unproven foundation; see `docs/backpressure-and-reentrancy.md:469-544`). The doc states it as one invariant but it's really a conjunction of three, and only the first is argued:
  1. *No loss* (safety) — an actionable wakeup is never dropped. The conservation primitive is `if !w.Notify(rf) { rf() }` (`internal/rdvq/waiters.go:93-94`) plus the stranded-renotify handler (`:90-96`).
  2. *No inflation* (safety) — wakeups don't multiply without progress (avoid renotify storms / livelock). Note `NotifyAll`'s mint loop (`waiters.go:145`) and `NoopRenotify` coalescing mean this is NOT a literally conserved quantity.
  3. *Termination / convergence* (liveness) — the cross-system cascade actually stops. **This is the missing piece**: the doc asserts convergence but gives no well-founded variant. "Cross-resource borrowing" (A's notify runs B's work, B's readyFn re-triggers A) is the livelock-prone topology. Find a measure that strictly decreases per round (candidates: total outstanding postponed work; outstanding-token count bounded by waiter count).
  - Scope split: the single-`rdvq.Waiters` version is local and provable; the cross-system version is a *per-node proof obligation* (each integrator must guarantee "if I don't consume, I re-propagate"), only as strong as the weakest integrator. State that contract explicitly so Governor/pools/future systems can be checked against it.
  - Known soft spots / historical counterexamples to address: the fixed drained-as-orphan + outbox-wait lost-notification bug (`WORKING_NOTES.md:61`) and the `wrappedRenotify` leak-on-replace/discard (`WORKING_NOTES.md:736`, conservation violation in the other direction).
- **Fix stale conservation doc before proving anything.** `docs/backpressure-and-reentrancy.md:512-517` documents an `Accepted{ deferred, upstream nbcq.Queue[WorkReadyFunc] }` that no longer exists — current code is `fresh / postponed / waiters / listener / scheduled / unmetDemandFn` (`accepted.go`), and `upstream` moved into `Governor` (`governor.go:16`). The claim can't be proven against a spec that doesn't match the code.
- **Full write-up: the conservation trust boundary as a foundational principle.** API_DESIGN.md principle 7 is only a summary. The full treatment is more fundamental and deserves its own design doc: the conservation invariant is inductive over participating nodes; `internal`-ness closes the induction (clause 1: no user-authored nodes); the bracketed-leaf rule protects users (clause 2: every user callback carries zero propagation duty and is fully bracketed by its surrounding node regardless of blocking/panic/reentry/spawn). Show how the existing reentrancy constraints (task-scatter prohibition, `ctxmeta.ShouldBlock` nil for task contexts, queued-not-recursive skim) are instances of clause 2, and derive the bracketed-leaf test that every future plug-in/hook must pass. The trust boundary is goroutine participation, not module ownership — so otpsg/psgwf hooks are in scope too.
- **Full reconciliation of all documentation against current code** (`doc.go` and everything under `docs/`). The stale `Accepted` struct in `backpressure-and-reentrancy.md` is one symptom; the combiner-branch reshape (op-trio rename, Handler unification, psgfn fold-in, wave-at-construction, pending Pool/workq consolidation) has almost certainly left other docs describing the pre-refactor architecture. Audit each doc for terminology drift (Gather/Combiner/TaskRunner → Skim/Funnel/Launcher), struct/field names, and removed concepts (orphan task queue, etc.). Best done as one pass after the Pool/workq consolidation lands, so docs aren't reconciled twice.
- **Targeted `-race` stress on the aptr.go GC-shadow-pointer seam** (`Load`'s spin and the two-step write in `CompareAndSwap` and `Store`, `internal/nbcq/aptr.go`). This is the one part of nbcq *not* covered by published Michael-Scott linearizability proofs — it's Go-specific glue keeping a GC-visible pointer consistent with the uint128 tagged pointer. Do NOT re-prove MS itself; the version-counter+double-width-CAS ABA scheme is textbook and already proven.
- Note (not a task): "no contention" is a *performance* property — it belongs to benchmarking/profiling (bench.txt, charts), not to a proof. Lock-/obstruction-freedom is the closest provable analogue and is a progress guarantee, not a contention bound.

## Art projects

- Compose a poem of some kind (haiku? limerick? doesn't have to be a specific form) that weaves the purpose and metaphor of the library together to produce a pleasing and memorable feeling of elegant and optimal control of complex, high-volume, and low-latency application flows.  Example image that comes to mind: waves of work launched through a permit forest, creating flows of data that funnel down to the results skimmed from their tops.
- Design brand assets: a logo, perhaps a mascot, a theme that fits the metaphor and ideally gets usefully woven through examples, tutorials, and presentations.
