# TODO

One entry for each thing that is not finished, checked against the code on 2026-12-27 (`combiner` at d4b271b; 12-28: 46d7e7b). An
entry leaves when the work is committed or the decision is withdrawn. "Record" is where it was decided or found.
The list before this one is `docs/journal/2026-12-todo.md`.

1. [Questions for PN](#questions-for-pn)
2. [Agreed, not built](#agreed-not-built) — **read this before you tune, fix or extend a component**
3. [Built, not committed](#built-not-committed)
4. [Open bugs](#open-bugs)
5. [Owed: tests, measurements, documents](#owed-tests-measurements-documents)
6. [Ideas, not agreed](#ideas-not-agreed)

# Questions for PN

- **Q3. May a submit fail with the error of another item's handler?** It does today (B4), and the comment on
  `Launcher.Submit` says so. The ruling of 07-15 says it must not (`docs/journal/2026-07.md:1411`).
- **Q5. Does a follow-up see that its pool was cancelled?** Ruled yes on 10-24 (`docs/journal/2026-10.md:1295`); the code shields it. The
  context work of 12-21 describes the shield and does not mention the ruling.
- **Q6. `Funnel.Flush(ctx)` and `FlushTo(ctx, wave)`: build, or drop?** Part of the locked surface of 06-21, never
  built. The user guide describes them as if they exist. Record: `docs/decisions/API_DESIGN.md`.
- **Q7. Must try pumps still wait for the permits of values that already exist?** Agreed 10-18 (`docs/journal/2026-10.md:492`) as a
  condition for sharing limiters between pools. The Regulator replaced the other half of that text since.
- **Q8. A skim submit to an outer pool: does it wait on no pool's skim backlog?** It follows from the ruling of 12-08
  (`docs/journal/2026-12.md:3128`). See U3.
- **Q9. A body that cannot get its permits back: does it go on without them?** It does today, also when its context is
  cancelled. On 07-04 the direction was to abort the body (`docs/journal/2026-07.md:2505`); in August "resumes unpermitted" was
  settled without a word on that (`docs/journal/2026-08.md:3021`).
- **Q10. Two trades of the pacer.** (a) Must a spawn at a registration wait for the pacer? Half the spawns, but later
  kernel waits in the race build (`docs/journal/2026-12-todo.md:108`). (b) Keep or revert the one-processor turn wait, d47ee34 (`docs/journal/2026-12-todo.md:190`)?
- **Q11. Remove `ledger.anchor` and `waitingClaimants`?** Only tests read them; the first costs a queue scan
  (`internal/permits/ledger.go`). Left "to be ruled" 09-19 (`docs/journal/2026-09.md:1665`).
- **Q12. An item heavier than its limiter's whole capacity: refuse, or let it run alone?** Today it is refused. The
  second way (a "discount") was designed on 08-09 and put off (`docs/journal/2026-08.md:2886`).

# Agreed, not built

## Funnels: one rebuild

A1 to A5 and A20 to A22 change the same code and belong in one build. The design is `docs/plan/funnel.md`, written
12-27 and reviewed with PN 12-28 and 12-29. They replace most of `funnel.go`, including the hand-off to an
executor, and make `funnelshard.go` in worktree `after` pointless.

- **A1. An accumulate runs on the goroutine of its submit; a funnel adds no concurrency** (12-27). With it: a
  value submitted up its own chain waits in a list. Waits for: the structure for idle instances, fewer writes to the wave's shared counts (O1). Record:
  `docs/plan/funnel.md`.
- **A2. `NewFunnel` has one instance for each wave; `NewMultiFunnel` has many** (10-25 to 11-01). Today `NewFunnel` has
  many. Its doc, and the resequencers, use a limit of 1 to get one, which does not guarantee it (B1). Record:
  `docs/plan/funnel.md`.
- **A3. Funnels and resequencers take no wave at construction, and get `In(wave)`** (11-01), as launchers and skimmers
  have. Same record. Reverses decision D1 of 07-13.
- **A4. Which accumulate a flush belongs to** (11-27): the first one that set the deadline in effect, for parent,
  origin and cancellation. Record: `docs/plan/funnel.md`, "Whose context".
- **A5. Smaller parts of the funnel API** (10-25, 12-29): `ConfirmFlush`, an optional method that a flush at a deadline asks first; remove `NewFnFunnel`, `NewErrFunnel`, `NewErrAccumulatorFactory`, `FuncErrAccumulatorFactory` and
  `FuncAccumulatorFactory`. Record: `docs/plan/funnel.md`, `docs/journal/2026-10.md:2035`.
- **A29. A resequencer offers a value that its handler refused once more when the wave closes** (12-29). Changes `resequenceWindow.Flush` and the docs
  (`resequencer.go`). Goes with: the funnel rebuild. Record: `docs/plan/funnel.md`, "The resequencer".
- **A30. `ContinueFlow(pinned)`, an option of `WithFlow`, and the resequencer on it** (12-29): the handler sees the flow of its own value, and follow-ups no longer wait
  for the wave. Changes `flow.go`, `resequencer.go`. Cures B18 for resequencers. Goes with: the funnel rebuild. Record: `docs/plan/funnel.md`, "The resequencer".
- **A21. `Flush` only at a deadline or the close of the wave; `Accumulate` returns a result that can discard its
  instance** (12-27). With it: what is submitted from `Accumulate` carries the tags of the whole batch. Today it
  carries the flow of the current value, so follow-ups of earlier values can run too soon. Changes the public
  `Accumulator`. Record: `docs/plan/funnel.md`.
- **A22. One flush task for each wave, which runs the due flushes one after the other** (12-27) and takes each instance
  only when its turn comes. Replaces a hand-off to an executor for each instance (`funnelInstance.Execute` and `Run`,
  and the sweep at the close of a wave). Record: `docs/plan/funnel.md`.
- **A20. Funnels have no limits** (12-27): `WithLimits`, `WithFlushLimits` and the other limit methods of `Funnel` go.
  Limits belong to launchers, and to `Run` and runners (A24; skimmers: aa4da7e). Replaces the funnel half of `docs/plan/gated-drain-side-ops.md`. Not before
  A2, since a limit of 1 is today's way to ask for one instance. Record: `docs/plan/funnel.md`.

## Contexts, limiters, pools

- **A23. `WithPool` becomes `streampool.Run(ctx, fn)`, and what is now called a pool is a "scope"** (12-27). There is one
  streampool for the process; a scope holds waves, the skim queue, cancellation and a lifetime. Changes the public name,
  `poolScope`, and the README, `doc.go` and glossary. `WithFlow` keeps its name and gives up the
  word "scope". Four words (PN 12-27): a *body* is a function that the framework calls with a context; its *extent* is how
  long that context is valid; a *scope* is what `Run` creates and waits for; a *flow* follows the work. Only the body of
  `Run` may pump its scope. Goes with: A24. Record: `docs/journal/2026-12.md`, "NAMES".
- **A24. A gate at the entry of `Run`, `TryRun(ctx, deadline, fn) (bool, error)`, and the op `Runner[T]`** (12-27, 12-28). All three take limiters (12-29). New work waits outside while
  work inside sibling scopes waits, at the bottlenecks that calls from the same place have met. The time to the top of `fn` is the
  sign of saturation. Changes `WithPool` (`scope.go`), `gate.go`, `regulator.go` and `internal/pacer`. A prototype exists; parts of the design
  are proposed or open, for PN's review. Waits for: nothing in the code. Record: `docs/plan/entry-gate.md`; measurements `docs/journal/2026-12.md`, "ENTRY GATE".
- **A26. Classes for new work at the entry gate, each with a rank and a share** (12-28; first noted 10-21, `docs/journal/2026-12-todo.md:1144`). Among the waiting classes within
  their share the highest rank goes first, then by arrival. Shares count admissions and can be changed at
  run time. Open: how a call names its class. Waits for: A24.
  Record: `docs/plan/entry-gate.md`, "Classes".
- **A25. `streamhttp` measures how long its requests wait at the entry gate, and sheds load** (12-27, 12-28; later). The core gets no API for it.
  The rule for shedding is measured in part, the shedding not tried. Waits for: A24. Record: `docs/plan/entry-gate.md`, "Saturation is the server's matter".
- **A6. A chain of tasks that each submit the next must not keep every earlier context record alive** ("meta-chain",
  07-26). Memory grows with the length of the chain. Changes `newBorrowedMeta` (`bodyctx.go`) and `ctxmeta.go`.
  The plan is older than the context redesign of 12-21 and must be derived again first. Record: `docs/plan/meta-chain.md`.
- **A7. A rate limiter, and limiters whose units are spent and not returned** (07-02, 07-27). Only the unused interface
  `EphemeralResource` exists. The July contract no longer fits the ledger, and the retry is not designed. Record:
  `docs/decisions/limiter-resource-classes.md`, `docs/plan/directed-delivery.md`.
- **A8. Slow the start of work when memory runs short** (GOMEMLIMIT, direction 09-26, not designed). Several rulings
  name it as the only bound on parked bodies and on unlimited work that feeds itself. Would live in `internal/pacer`.
  Idle workers should also leave sooner then. Record: `docs/plan/intrinsic-resources.md`.
- **A9. Make the shapes that have no bound visible** (12-06): signals, not restrictions. Not designed. Record: `docs/journal/2026-10.md:3632`.
- **A10. A cancelled pool visits only its own demands at a limiter** (10-24). Today it walks all of them, under the
  limiter's mutex (`Pool.VisitAttendants`): N pools on one limiter cost N squared. Record: `docs/journal/2026-10.md:1478`.
- **A11. The pacer's waits take a context and a try's deadline** (09-27). `pacer.Wait()` takes neither. Record: `docs/journal/2026-09.md:622`.
- **A12. A weigher may return 0, which skips that limiter; a negative weight panics** (07-02). See B5. Record: `docs/journal/2026-07.md:4184`.
- **A13. Signed quantities in the permit ledger** (09-19), so that an underflow is detected. Mechanical. Record: `docs/journal/2026-12-todo.md:449`.

## Names, packages, benchmarks

- **A14. The noun is "notification"; "wake" is only a verb** (09-03, 09-27): `permits.Wake`, `heldWakes`,
  `wakeOutstanding`, the glossary and more. Best after the funnel rebuild. Record: `docs/journal/2026-09.md:861`, `docs/journal/2026-12-todo.md:860`.
- **A15. Callback parameters are interfaces** (12-07): `rdvq.Listener`, and the function parameters of `Listen` and
  `WaitFunc`. Also the
  weigh function of `NewWeightLimiter`, which is kept and called on every submit. A function may stay where it is called only
  before the API returns and does not escape to the heap (12-28, `DEVELOPMENT.md`): check each. Record: `docs/journal/2026-12-todo.md:215`.
- **A16. "Pool" means only the scope; the workers need another word** (10-18, none chosen). `doc.go` and the README use
  it for both. Record: `docs/journal/2026-10.md:276`.
- **A17. `streamotel` replaces `otpsg`** (07-08): a guide, examples and at most one helper; `metrics.go`, `logging.go`
  and `instrumented.go` go. What it waited for is built. Record: `docs/decisions/otel-tracing-on-flows.md`.
- **A18. Reference systems for the benchmarks** (10-01): a computed bound, naive, standard, standard tuned for each
  cell, competing libraries. Also bodies that wait several times in one task (10-02). Record: `docs/journal/2026-10.md:4077`, `docs/journal/2026-12-todo.md:300`.
- **A19. Measure resource saturation in the simulation** (09-16). It would test the library's main promise. Record:
  `docs/plan/hints.md`, `docs/journal/2026-12-todo.md:483`.

# Built, not committed

- **U1. What is left in worktree `after`**, superseded: `funnelshard.go` and step 2 of `docs/plan/serial-order.md` (by A1), `skimshort.go` (by
  aa4da7e). The rest is on `combiner` (aa4da7e to 46d7e7b). To do: PN's word that the worktree can go.
- **U2. The simulation checks for late flushes** (main tree: `internal/sim/{funnel,plan,run}.go`,
  `simulation_test.go`). Held back by B2: with it, 17 of 82 runs hang.
- **U3. A skim submit to an outer pool waits on that pool's backlog, not the submitter's** (ruled 12-08), in worktree
  `skimreg`: `gate.go` and one test. Not in `after`. Waits for Q8.
- **U4. Kernel waits in the simulation are real poller waits**, in worktree `kwait` (`internal/sim/selftime_linux.go`).
  `File.Fd` makes the read blocking. `bench/body_linux_test.go` has the same line and is not in the fix, so
  kernel-body results may not measure what they say. Record: `docs/journal/2026-12.md:3130`.
- **U5. Branch `inline-funnel` (d4fcb21)** holds the first fix of B2 with its test. Its
  opt-in inline accumulate is superseded by A1.
- **U6. `docs/decisions/nbcq-pinning-and-reclamation.md`**, only in worktree `nbcq-stack`; two committed documents cite
  it. Commit it or fix them. The lock-free stack beside it is rejected.
- **U7. `streamhttp` with one pump** (12-27): a trial for the rule "one goroutine at a time at a pool's top level". PN 12-28: no such rule; several
  pumps stay allowed. What is left of value: the fix of B16. The HTTP server is a task, each WebSocket connection has its own pool.
  `lifetime_test.go` needs B15. To decide: keep the trial, or only fix B16.

# Open bugs

- **B1. A resequencer can lose values without an error.** Confirmed 12-27, 3 of 3. If the handler waits inside the
  framework, it lends out the funnel's one permit; the next value gets a second window that starts again at the first
  number. Cure: A2. Test: `.claude/evidence-2026-12-27-survey/zz_survey_test.go`.
- **B2. Deadlock between a scheduled flush and an accumulate that share a limiter** (`funnelInstance.Run`,
  `funnel.go`). The flush claims permits and then waits for the instance; the accumulate holds the instance and waits
  for permits. Found and fixed on 11-26 (U5), lost, found again 12-26. `after` cures it through the shards. A1
  replaces the code; if `combiner` ships first, it needs a fix of its own.
- **B3. A flush that is due at once ignores `WithFlushLimits`** (`funnel.go`, the inline flush in `accumulate`). Two ran
  at once on a limit of 1. The simulation avoids the case. Cure: A20. Record: `docs/journal/2026-12-todo.md:539`.
- **B4. A submit that waits can fail with the error of another item's handler**, and its own item never runs.
  Confirmed 12-27. `blockAcquire` (`permithandle.go`). Depends on Q3.
- **B5. `Submit` panics if a weigher returns 0 and it must wait at another limiter**: "Register weight < 1". Confirmed
  12-27. Cure: A12.
- **B7. A funnel's flush sees the flow value of one item.** Confirmed 12-27, 20 of 20. A value must not cross a
  fan-in. `flowBoundaryAboveWave` (`flow.go`) takes the first item's chain for the enclosing one. Known since 07-05
  (`docs/journal/2026-07.md:3775`). Cure, agreed 12-29: `Flush` sees the values that all
  its items share (`docs/plan/funnel.md`, "Flows"). Test for B4, B5, B7: `.claude/evidence-2026-12-27-survey/zz_recheck_test.go`.
- **B9. A burst of N items still adds about sqrt(2N) scheduler workers** (63 for 2,000), against the rule that
  schedulers do not scale up. Record: `docs/journal/2026-12-todo.md:118`.
- **B10. Factories whose accumulators share state** (`FuncErrAccumulatorFactory`, `accumulator.go`). Cure: A5.
- **B11. The scheduler only traces the error of a refused item** (`schedulerWorker.Wait`,
  `internal/workq/scheduler.go`); ruled 09-13 that it goes to the wave's pump (`docs/journal/2026-09.md:3374`). NOT CONFIRMED: in two
  tries on 12-27 an oversized submit from a skim handler got its error back.
- **B12. One mutex for all scheduled flushes of the process** (`internal/delayq`): with deadlines of 0.1 ms at 88
  processors, p99 0.18 to 0.29 s. Not measured again since. A22 changes what is
  scheduled. Record: `docs/journal/2026-10.md:3034`.
- **B13. The cost of the ledger's walks grows with the queue at one limiter**: 315 us for each item at 1,000 waiting,
  479 at 16,000. Put off until a benchmark with many streams shows it matters. Record: `docs/journal/2026-12-todo.md:225`. Seen again 12-28 as part of late waits on one processor: each registration of a demand sums the shortfall of all that wait (`ledger.sweepPot`, `totalShortfall`), 8 to 12 ms in each of two profiled waits of 40 and 49 ms (`.claude/evidence-2026-12-28-steps/pfan.txt`). The funnel rebuild removes the funnels' part; it stays for launchers with limits.
- **B14. Text that describes what does not exist or is no longer so.**
  README: a global rate limit; GC-aware limiters. User guide (`docs/programming-model.md`): `Flush` and `FlushTo`,
  "structured events", flows as not built, `Skim`. Also `limiter.go` ("per-wave Cache"), the reason in the comment
  of `pacer.Wait` (`docs/journal/2026-12.md:2622`), `docs/decisions/API_DESIGN.md` on waves, funnels and `WithLimits`, and
  `docs/glossary.md` on pump, skim and wake.
- **B15. A pool whose context was detached with `context.WithoutCancel` and then given a new cancellation is still
  cancelled with the old context** (`internal/ctxpool/ctxpool.go:82`: `up` is kept although the parent's Done channel is
  another). Every `net/http` request context has this shape when `BaseContext` is a detached body context. Seen 12-27 by
  `TestShutdownLetsRequestFinish` (`streamhttp`). A fix of two lines passes in an overlay; not applied.
- **B17. Late waits on one processor in the simulation** (bound 40 ms): the end of a wave, where all flushes go to the scheduler at once (A20 to
  A22 cure it) and B13; and a GC that frees the stacks of many ended goroutines, slow on daneel (NUMA balancing). Open: two late waits with the
  memory bound to one node. Record: `docs/journal/2026-12.md`, "LATE WAITS 12-28".
- **B18. Follow-ups registered per item make a funnel instance quadratic** (12-29). `collectFlowTags` (`flow.go`) searches the whole list for each new one. A resequencer, whose instance lasts as
  long as its wave: 2,000 values 0.5 s, 16,000 values 30 s, against 1 s with one shared tag (laptop, one run). None of them fires before the wave closes.

- **B16. `streamhttp`: a reply that fails after its client left ends the connection of the next client** (12-27). The
  next upgrade's submit pumps the pool and gets the error. Fixed in the trial (U7).

**Seen, not explained:** one lost skim value in a simulation run of 09-20 (`docs/journal/2026-12-todo.md:424`); waits over the simulation's
bounds (`docs/journal/2026-12-todo.md:94`, `docs/journal/2026-12.md:367`); a 90 s hang of one experimental build (`docs/journal/2026-12.md:320`); one peak of 1,536 goroutines in
`after` (`docs/journal/2026-12.md:282`); limited cells 31 to 37% slower than before the pacer, not measured again (`docs/journal/2026-09.md:220`);
nested cells at 88 processors 1 to 4% slower (`docs/journal/2026-12-todo.md:205`); p99 of unlimited skim that jumps between 2.4 and 4.8 ms
(`docs/decisions/context-extent.md`).

# Owed: tests, measurements, documents

- **O1. Scaling that is close to linear** (PN's goal, 12-26): each value now changes the wave's reference count 6
  times and its work counts 8 times. Candidates measured, none agreed: one reference and one unit of work for each
  value; counts for each processor while the wave is open. Record: `docs/journal/2026-12.md:314`.
- **O2. New work against old work** (PN 12-25): look through the whole framework at what holds back each. Partly
  answered in `after`. Record: `docs/journal/2026-12-todo.md:10`.
- **O3. Simulation:** all permits are home at rest, for each pool; a chain of relays with a bound on live records
  (`docs/journal/2026-08.md:3098`); follow-ups of coalesced tags (`docs/journal/2026-07.md:3825`); submits between waves; goroutines and pools return to a
  baseline after a lull; every accumulate runs inside its own submit (with A1);
  no flush waits for another flush of its wave (with A22).
- **O4. Unit tests:** an error out of a submit or pump, after which the pool goes on (`docs/journal/2026-07.md:1349`); the inline side of
  "every registered rank is armed" (`docs/journal/2026-09.md:3888`); `AccumulatorFactory.Close`; both late confirms of the cancel sweep
  (`docs/journal/2026-10.md:3717`); the timing-dependent `testPopFrontFunc` in `rdvq`; goroutine leaks. The older list: `docs/journal/2026-12-todo.md:895`.
- **O5. Benchmarks:** bodies that make garbage (PN 12-18, `docs/journal/2026-12-todo.md:83`); bodies over 10 ms; tree crawls, and recursion
  without I/O at several cutoffs (with A1); the length of the list when a fast skim
  handler feeds a slow funnel (with A2); a limiter whose bound never binds (step 2 of PN's order of 09-24,
  `docs/journal/2026-09.md:3017`); scheduler workers counted apart from executor workers; today's tree against one from before December,
  not only against the commit before; `-cpu` with a list gives cells of the wrong size.
- **O6. User documentation agreed in October and December:** a long production loop belongs in a task, not in a skim
  handler; do not wait outside the framework on your own pool; one pool is one backpressure domain; which wave and pool
  a follow-up's context has; a serial source stays in order at a serial sink. Records: `docs/journal/2026-10.md:467`, `docs/journal/2026-10.md:762`,
  `docs/journal/2026-10.md:868`, `docs/plan/serial-order.md`. Check each against today's code first.
- **O7. A second look at decisions that rest on the old queue's cost** (PN 12-13): the waiter list in `rdvq`, atomic128,
  leaving nbcq. Record: `docs/journal/2026-12.md:1376`, `docs/decisions/nbcq-pointer-and-layout.md`.
- **O8. PN's review** of the comments and tests of 17ea549..aa400f5 (12-18), and of the edits to
  `.claude/skills/sim-trace-debugging/SKILL.md`.
- **O9. Clean-up:** `conservationProbe`, marked temporary since August; `internal/ttrk` (no user);
  `funnel_legacy_bench_test.go` (does not compile); `PathCountShrinkDivisor` (unused); fires and unlimited flushes pass
  through the scheduler for nothing (`docs/journal/2026-12-todo.md:19`); `yield` makes a context before it looks for a handler (`docs/journal/2026-12-todo.md:44`);
  about 15 code comments name an entry of `WORKING_NOTES`, which is now in the journal, and should name a design
  document;
  `TryAddRef` should not be exported (`docs/journal/2026-08.md:3399`); more than 100 old worktrees. The July list of names, dead code and
  file layout, not checked again: `docs/journal/2026-12-todo.md:709`.
- **O10. Before a merge to main:** the simulation family `upward,allflow` under `-race` with its bound on (`docs/journal/2026-10.md:3739`);
  README, examples and CHANGELOG; the rest of the old list, `docs/journal/2026-12-todo.md:1067`.
- **O11. Proofs and models** of notification conservation. The record names code that is gone: `docs/journal/2026-12-todo.md:1173`.

# Ideas, not agreed

- Launch at a future time (PN 07-26, again 12-26, and 12-29 for retries of a resequencer's handler and sentinels to a `NewFunnel`: worth having, after the order work), or when the wave closes (PN
  12-27). How it holds back its submitters is open. `docs/journal/2026-12-todo.md:691`
- A Regulator that keeps task starts and ends in balance, like congestion control (PN 12-18). `docs/journal/2026-12-todo.md:160`
- A line of values before the limiters, to keep order at a limited skimmer. `docs/plan/serial-order.md`, step 3
- One resource behind several limiters. `docs/journal/2026-09.md:2855`
- A limiter whose permit is kept while the body waits, such as a pooled connection (PN 07-14). `docs/journal/2026-07.md:1736`
- Change a weighted limiter's capacity. `NewWeightedSemaphore(0)` can never be raised today. `docs/journal/2026-07.md:2627`
- Admission without a worker pool of its own. `docs/journal/2026-12-todo.md:24`
- A slot for a body's next launch, without a hand-off. `docs/journal/2026-10.md:3815`
- Merge an instance at its deadline in place of a flush (PN 11-23). `docs/journal/2026-10.md:3899`
- Pump until one of my own sources is ready (PN 10-24). `docs/journal/2026-10.md:1394`
- Managing a set of keyed funnels; `iter.Seq` for results; helpers for common aggregations. `docs/journal/2026-12-todo.md:1139`
- What `OriginFlow` reports in a follow-up and in a skim handler (PN 11-30, "not now"). `docs/journal/2026-12-todo.md:233`
- The spin limit of the queue's `Load` on other machines (PN 12-13, "later"). `docs/journal/2026-12-todo.md:178`
- Rename the `permits` package. `docs/journal/2026-12-todo.md:1063`
- Report the Go poller starvation upstream. `docs/journal/2026-09.md:1971`
- Drop the atomic128 fork. `docs/journal/2026-07.md:2004`
- A poem, a logo, a mascot. `docs/journal/2026-12-todo.md:1205`
