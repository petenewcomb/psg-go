# Working notes

The state of the work now. At most 300 lines, rewritten and not added to. What else is where: `DEVELOPMENT.md`,
"Working documents".

*Last rewritten: 2026-12-27. Branch `combiner`, d4b271b, 23 commits ahead of `origin/combiner`. Nothing pushed.*

## Now

**The funnel rebuild** (`TODO.md`, A1 to A5 and A20). Accumulates will run on the goroutine of their submit, `NewFunnel` will
have one instance for each wave, and `NewMultiFunnel` many. Funnels lose their limits. No code yet.

1. Settle Q1: is `Flush` called only at a deadline or when the wave closes?
2. Merge the designs into one: `docs/plan/inline-accumulate.md` leads; `docs/plan/funnel-instances.md` and the rulings
   of 11-27 (A4) are fitted to it. To design: how a submit waits for the only instance of a `NewFunnel`, and what
   happens if the running accumulate waits for something that the waiting submit must provide; where idle instances of
   a `NewMultiFunnel` are kept.
3. Take worktree `after` apart (U1): what stays goes to `combiner` first, in separate commits, with a full gate. The
   shards and step 2 of the serial order do not.
4. Build. It cures B1, B2, B3 and B10. Look at B7 with it.

## Working tree

Not committed on `combiner`:
- the simulation's checks for late flushes (U2: `internal/sim/{funnel,plan,run}.go`, `simulation_test.go`). Do not
  commit before B2 is cured;
- edits to `.claude/skills/sim-trace-debugging/SKILL.md`, for PN's review;
- the reorganization of these documents (2026-12-27).

`.ai.code.files/` is not ours: never commit it.

Worktrees under `.claude/worktrees` that hold work: `after` (U1), `skimreg` (U3), `kwait` (U4), `nbcq-stack` (U6),
`partb` (the diagnostic for Q10a). `intake` and `line` are earlier forms of `after`. About 100 others are old controls;
ask PN before removing any. Branch `inline-funnel`: U5.

## Rules in force that more than one document needs

- **Order** (PN 12-26): any serial fan-out order is kept from the view of any serial fan-in, for each skimmer (one
  pump) and each funnel instance, with or without limits. It holds for `Accumulate`, not for `Flush`. Skimmer queues
  are not split for now. `docs/plan/serial-order.md`.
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
