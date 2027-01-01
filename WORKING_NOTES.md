# Working notes

The state of the work now. At most 300 lines, rewritten and not added to. What else is where: `DEVELOPMENT.md`,
"Working documents".

*Last rewritten: 2026-12-27, brought up to date 2026-12-30. Nothing pushed since `origin/combiner`.*

## Now

**The funnel rebuild** (`docs/plan/funnel.md`) is committed, up to the comparison of idle pools (`TODO.md`, A31).
Accumulates run on the goroutine of their submit, `NewFunnel` has one instance for each wave, funnels have
no limits, and a wave's flushes run one after the other in one task. A resequencer's handler sees the flow of its own value.

Its gate on daneel (12-29, control 4ccccd5): no hang, race or panic. Two of 30 large `upward,allflow` runs had kernel
waits 34 and 39 ms late (bound 30 ms). The cause is B20, which 4ccccd5 has too.

1. PN goes on through "As built" in the design; points 1 to 4 and 6 are done. The flow rules at funnels (12-30: the scope's flow, options of `Partition`, `EndFlows`, a scope in an accumulate) are
   committed. Gate on daneel (`~/scratch/funnelgate/g4`, control 5e8fd55): 269 of 270 simulations; sequence 5016 has a late kernel wait with both.
2. B20: submits that rest at a gate go round between gates. Needs a design.
3. A31: idle pools, then the wave's shared counts (O1).

**The gate at the entry of `Run`**, with `TryRun` and `Runner`, is built: `docs/plan/entry-gate.md`. It is for v0.2.0. Next: `streamhttp`, then scheduled tasks (PN 12-31). The known bugs of `streamhttp` are fixed (01-01); each
WebSocket connection has its own scope, and the HTTP server is a task. How its requests use the gate is not designed.

## Working tree

Work goes on `main` since 12-31; `combiner` is merged and deleted.

`.ai.code.files/` is not ours: never commit it.

Worktrees under `.claude/worktrees` that hold work: `skimreg` (U3), `nbcq-stack` (U6),
`partb` (the diagnostic for Q10a). `after` (U1), `intake`, `line`, `steps` and `step1` are no longer needed. About 100 others are old controls;
ask PN before removing any. Local tag `archive/inline-funnel`: U5.

## Rules in force that more than one document needs

- **Order** (PN 12-26): any serial fan-out order is kept from the view of any serial fan-in, for each skimmer (one
  pump) and each funnel instance, with or without limits. It holds for `Accumulate`, not for `Flush`. Skimmer queues
  are not split for now. `docs/plan/serial-order.md`. Several pumps stay allowed: they lose the order without a report,
  and must be safe otherwise (PN 12-28).
- **Limiters are for external resources only.** Memory and goroutines are guarded by the pacer. `docs/plan/intrinsic-resources.md`.
- **Gates:** a body may pass an open gate ahead of those that wait, a top-level submit may not. The bar is lower for
  old work than for new. In `after`; not on `combiner`.
- **A submit always waits for its permits; a try is the same submit with a deadline** (9d69dd0).
- **No allocation in steady state**, whatever the workload.
- **Speed:** close to linear scaling across processors is the goal (PN 12-26), but it is not fair to ask it of the
  framework alone. The fixed cost of each accumulate and each skim value matters most. Correctness comes first.
- **Tree walks are a core use**: crawling a tree of files is what the library was made for.

## Measurements to know

Daneel, December 2026; the inline rows come from a campaign copied before its last round. Evidence: `.claude/evidence-2026-12-24-handler/`.

| Quick accumulates submitted from bodies, 1,000/s | 1 proc | 8 | 44 | 88 |
|---|---|---|---|---|
| shards (`after`) | 206 | 462 | 448 | 449 |
| inline, prototype | 736 | 842 | 800 | 739 |
| inline, and wave counts for each processor, prototype | 923 | 6,092 | 30,621 | 34,354 |
| plain Go, one goroutine for each value | 954 | 3,415 | 8,330 | 8,151 |

- So the inline accumulate cuts the fixed cost, and the wave's shared counts are what stops the scaling (O1).
- Fixed cost with one processor (laptop): accumulate 2.25 us on `combiner`, 0.63 inline, 0.49 with the counts; a skim
  value about 2.2 us; a task about 3 us; a Go channel 0.05 us.
- CPU time a body needs for 90% of ideal speed: about 0.2 ms at 44 processors, 0.4 to 0.7 ms at 88.
- `after` against `combiner`, slow skim handler: 125 goroutines against about 19,000; 52 to 55,000 tasks/s against 21
  to 31,000. With shards, funnels with limits had worse tails at 88 processors (p99 1.48 against 0.20 s).

## How to check a change

- `GOTOOLCHAIN=go1.26.7` for every Go command and commit.
- `.githooks/pre-commit` tests the whole worktree and refuses files that are staged in part. To commit a part of the
  tree, commit it in a clean worktree and move the branch with a mixed reset.
- A change to concurrent code needs a large `TestBySimulation -race` gate, with a control of the unmodified tree on
  the same day: `.claude/scripts/sim-gate.sh`. Seeds are recorded there.
- Benchmarks: `BENCHMARKING.md`. p99 and the longest wait come first, then throughput.
- A control worktree needs a copy of `go.work` with absolute paths.
