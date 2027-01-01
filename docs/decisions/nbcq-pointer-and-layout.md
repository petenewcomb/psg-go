# nbcq: the two-step write of a pointer, and where Head and Tail are

Status: built, `internal/nbcq/aptr.go` and `internal/nbcq/nbcq.go`.

Status when written: implemented, `internal/nbcq/aptr.go` and `internal/nbcq/nbcq.go`
(ruled 2026-12-12 to 2026-12-16).

## The concept

`nbcq` is the Michael and Scott queue. Its pointers carry a count, so each is a
128-bit word (`a128`) that the queue swaps atomically. The garbage collector
cannot see a pointer held in such a word, so `atomicPointer` keeps a second,
ordinary pointer beside it (`np`) for the collector.

That makes a write two steps: the swap of `a128`, then the write of `np`.
Between the steps the two words name different nodes. `np` has no count.

Three decisions follow from that, and this record holds all three:

1. What a reader does when it finds a write between its steps.
2. What a writer can do with a pair whose `np` write is not done.
3. Where Head and Tail are in memory.

## How the numbers here were measured

- **The machine** is daneel: 2 sockets, 44 cores, 88 hardware threads, pinned
  to 2 GHz. Each comparison ran alone, with its arms interleaved in rounds and
  its base run the same day. "Noise" is the base against itself.
- **Skim cells** are the unlimited-skim cells of `BenchmarkDispatch` in the
  bench module. They go through the public API, and they decided each
  question below.
- **The one-queue benchmark** has every goroutine push to and pop from one
  queue. It is an extreme: at 88 processors 63 to 69% of its loads meet a
  writer, against 1 to 2% in the skim cells, and it loses 5 swaps for each one
  that succeeds, against 0.02. On three questions it gave the opposite answer
  to the skim cells (the place of the `np` check, a yield at each look, the
  size of a node). It is cited only where it shows a mechanism.
- **Each number names the code it measured.** The tree changed between
  measurements; a number from an earlier form is not evidence for a later one.

## Decision 1: `Load` spins, then yields

### Problem

`Load` reads `np` and `a128` and returns only when they name the same node.
Until then it read again, in a loop with nothing else in it.

So `Load` waited for one particular writer. If that writer was preempted
between its steps, every reader of the pointer spun until the writer ran again.
With one processor the reader itself kept the writer from running: it held the
processor until the runtime preempted it, 10 ms or more later, and the next
reader then did the same.

Measured at b350a50 without the race detector: one simulation plan
(`0xfd6f2d0a03837f50`, one processor) gave waits 0.6 to 88 seconds late. In a
traced run, 8.41 of 8.46 seconds were 288 runs of scheduler workers in
`Queue.TryPopFront` that spun until preemption, about 29 ms each, while one
goroutine sat preempted between the two steps of its swap.

### Decision

`Load` looks `spinLooks` times. If the words still differ it calls
`runtime.Gosched`, and then it looks `spinLooks` times again. Without
parallelism (`gomaxprocs.MaxParallelism() == 1`) it yields after each look.

`spinLooks` is a variable with the default 64. The environment variable
`PSGSPINLOOKS` sets it.

### The reason for each part

- **The yield** lets a writer that is off its processor run. It is what
  removes the waits of seconds (see "Verification").
- **The spin before the yield.** The first form (2026-12-12) yielded at each
  look. A writer that is running finishes within a few looks, and a yield
  there gives the processor away. Skim cells, native 128-bit path, tree of
  2026-12-14, 6 rounds, a yield at each look against a spin: at 8 processors
  throughput 0.925 [0.916..0.936], p99 dispatch 1.075 [1.068..1.086], maximum
  dispatch 1.29; at 88 processors throughput 0.969 [0.955..0.987] (noise
  0.980..1.021).
- **The value 64** is the least constant that showed no slowdown at each
  processor count. Skim cells, native path, 4 rounds, throughput against a
  long spin:

  | Processors | 1 look | 2 | 4 | 8 | 16 | 32 | 64 | Noise |
  |---|---|---|---|---|---|---|---|---|
  | 8 | 0.920 | 0.958 | 0.966 | 0.977 | 0.984 | 0.991 | 0.999 | 0.985..1.015 |
  | 16 | 0.932 | | 0.985 | | 0.985 | 0.992 | 1.000 | 0.989..1.011 |
  | 22 | 0.960 | | 0.994 | | 0.990 | 1.001 | 1.012 | 0.996..1.004 |
  | 44 | 0.978 | 1.009 | 1.014 | 1.009 | 0.992 | 0.992 | 1.011 | 0.986..1.014 |
  | 88 | 0.965 | 0.999 | 0.991 | 0.993 | 0.986 | 0.993 | 0.985 | 0.980..1.020 |

  At 1 and 2 processors no value from 1 to 64 differed from another. Why the
  need is 32 to 64 looks at 8 to 22 processors and 2 looks at 44 and 88 is
  not known.
- **The count starts again after a yield.** In the skim cells at 88
  processors, with a limit of 256 looks, at most 8 loads in 100,000 came to
  the yield, and such a load yielded 1.0 to 1.15 times: the writer was
  running, and the looks had not covered it. Without a new count, each look
  after the first yield is a yield (up to 17 in one `Load`).
- **No spin without parallelism** (ruled 2026-12-15): with one processor a
  look cannot succeed while the reader has the processor. The skim cells
  cannot show a cost or a gain for it: at 1 processor every constant from 1
  to 64 gave throughput 1.001 to 1.003 of a yield at once.
- **A variable, not a constant** (ruled 2026-12-15): the default comes from
  one machine and one architecture. `./bench.sh spinlooks` runs the sweep
  above (`BENCHMARKING.md`, "Calibrating the Queue's Spin").

### With the mutex fallback

Under the race detector, and on every architecture but amd64, `a128` goes
through a mutex (`PSGNATIVEA128=0` forces that path). Skim cells, tree of
2026-12-14, 6 rounds:

- The fallback against the native path: throughput 0.55 at 8 processors and
  0.45 at 88; p99 dispatch 1.58 and 2.14.
- The form of the spin makes no difference there: 16 looks for each other
  processor, a yield at each look, and 256 looks were within 0.98 to 1.01 of
  each other.

### Rejected alternatives

- **A yield at each look** (built 2026-12-12, replaced): the cost above. The
  one-queue benchmark showed it 2 to 4 times faster at 44 and 88 processors.
- **A number of looks for each other processor** (16 x (processors - 1);
  built 2026-12-13, replaced 2026-12-15): equal to a constant in the skim
  cells, and more to explain.
- **A limit in time.** In a harness with pinned points the time to a match
  grew 25 times from 4 to 88 processors and the looks 14 times: a look slows
  down together with the writer, so the count is the steadier unit.
- **A value that the queue adjusts while it runs.** The sample it would use
  is cut off at its own limit, and the update is a shared write on the path
  that is already contended. Not built.
- **One reader yields and the others park.** In the skim cells at most 18 of
  88 processors were at the yield together, and a load yielded about one
  time. Not built.

## Decision 2: no write on a pair before its `np` write

### Problem

`np` has no count. An address that comes back to a pointer cannot be told
from its earlier visit by `np` alone, and that has two effects:

- `Load` can return a pair before the `np` write of that pair: a reader that
  read `np` during an earlier visit of the address, and was then delayed,
  finds `a128` with the same address again.
- A writer that swaps on such a pair gets past the first writer. The first
  writer's late `np` write then succeeds on the repeated address, and the two
  words stay different. Every later `Load` of that pointer then spins and
  yields without end.

This was found on 2026-12-13 by an internal test harness (since removed) that
swapped a pointer between two nodes on a pair from one `Load`. It hung on
daneel. The queue itself did not call the type that way: by an argument made
by hand, site by site, its four public methods made no write on such a pair.
Controls for that argument, on the code of that day: in 163 million swaps on
a real queue no writer met another writer's `np` write; with yields forced
between the steps, 37,971 calls of `Load` in 21 million pushes returned a pair
before its `np` write, and no write was made on one; the simulation gate with
a build that panics on such a write ran 30 seeds in each build with no hit.

### Decision

The type keeps the rule (ruled 2026-12-13):

- `CompareAndSwap` returns false when `np` is not the pointer of `old`. A
  false result is the same to a caller as a lost swap.
- When a swap keeps the address it makes no `np` write.
- If the `np` write of a swap fails, `CompareAndSwap` panics: that state
  shows a write against the rules of the type.
- `Store` makes its two writes with no check. Its caller must be the only
  writer for the time of the call. The queue has one such call, and the
  comment at it gives the reason that it is safe.

The doc comment of `atomicPointer` in `aptr.go` has the argument: while
`a128` holds a pair, `np` is the address before it or the address of the
pair, so `np` equal to the pair's address shows that the `np` write is done;
then, by induction on the order of the swaps, no writer can change `a128` or
`np` between the two steps of another.

### Cost

Skim cells, tree of 2026-12-13 (before the layout change), 6 rounds, against
the tree without the check:

| | 8 processors | 88 processors | Noise at 88 |
|---|---|---|---|
| Throughput | 0.999 | 1.003 [0.995..1.009] | 0.996..1.004 |
| p99 dispatch | 1.001 | 0.986 [0.975..1.010] | 0.979..1.022 |

### Rejected alternatives

- **A rule for the callers, in words.** Two forms were tried. "A node is
  never in the queue and a new value of a write at the same time" does not
  hold for the Head and Tail swaps, whose new value is the successor. "The
  identity of a node stays the same for its address while a count value
  lives" is met by the harness that broke the pointer.
- **The check in `Load`** (read `np`, `a128`, then `np` again). It gives the
  same guarantee. In the skim cells at 88 processors it cost throughput 0.989
  [0.981..0.997] and p99 dispatch 1.037 [1.016..1.064], with 19 of 24 cells
  above the base; a second run was less clear (0.996 and 1.026, noise
  0.974..1.026). The skim cells make about 12 loads for each swap, so a check
  at each load costs more than a check at each swap. The one-queue benchmark,
  with 2.3 loads for each swap, ranked the two forms the other way.
- **Keeping the retry loop of the `np` write** (the old `updateNodePtr`).
  With the check in place its body cannot run, and it was the code that left
  the words different when writers did overlap.
- **One `np` write with its result ignored.** A broken rule would then pass
  with no sign.
- **A store for the `np` write.** No faster than the swap (0.98 to 1.01 in the
  one-queue benchmark on a 4-core machine), and it loses the check.

## Decision 3: Head and Tail each in two cache lines of their own

### Problem

`Queue` held Head and Tail side by side. A push writes Tail and a pop writes
Head, so each write of one took the cache line from the users of the other.

### Decision

`Queue` holds two pointers to `end` objects. An `end` is one `atomicPointer`
padded to two cache lines, and `Init` allocates both with `new` (ruled
2026-12-13 and 2026-12-14). A node has no padding (ruled 2026-12-16).

The start of each `end` at a multiple of its size rests on the allocator, not
on the language. A wrong start would lose part of the gain and would not make
the queue wrong, so `Init` does not check it; a test does.

### Measured

Skim cells, 6 rounds, against the old layout. These arms had nodes padded to
64 bytes:

| | Head and Tail in one 128-byte block | Two `end` objects | Noise |
|---|---|---|---|
| 88: throughput | 1.068 | 1.063 [1.038..1.070] | 0.995..1.005 |
| 88: p99 dispatch | 0.880 | 0.860 [0.839..0.948] | 0.98..1.02 |
| 88: maximum dispatch | 0.838 | 0.821 [0.781..0.924] | 0.93..1.08 |
| 8: throughput | 1.015 | 1.015 [1.005..1.028] | 0.99..1.01 |
| 8: p99 dispatch | 0.983 | 0.989 [0.979..0.999] | 0.99..1.01 |

No allocation cost: allocations for each task were equal in every arm.

The node padding, the whole tree against b350a50, 6 rounds (throughput / p99
dispatch):

| Cells | 64-byte nodes | 48-byte nodes |
|---|---|---|
| Skim, 88 processors | 1.070 / 0.867 | 1.067 / 0.850 |
| Skim, 8 processors | 1.035 / 0.984 | 1.018 / 0.990 |
| Nested, 88 processors | 0.969 / 0.979 | 0.987 / 0.991 |

### What rests on the one-queue benchmark only

- **Two `end` objects, not one block.** In the skim cells the two are equal.
  In the one-queue benchmark the two objects took 0.65 to 0.87 of the block's
  time from 4 to 88 processors. The choice also rests on the plainer code:
  `Queue` reads like the paper's `queue_t` again.
- **Two cache lines for each `end`, not one.** One line each took 0.82 to 1.04
  of the block's time. The probable cause is the processor's fetch of the
  second line of an aligned pair together with the first. That is not
  verified, and one-line ends never ran in the skim cells.

### Rejected alternatives

- **One block for both ends:** above.
- **Nodes padded to a cache line.** No gain in the skim cells at 88
  processors, 1.7% of throughput at 8 at the edge of the noise, a third more
  memory for each node, and a lower throughput in the nested cells at 88 (see
  "Not known").
- **A panic in `Init` for a wrong start:** a wrong start is not a wrong
  queue.
- **A pool for the `end` objects.** The first node in `Init` does not come
  from a pool either, and the long-lived queues are initialized one time.
- **A write in one step** (nodes in slabs, an index and a count in one 64-bit
  word). Dropped 2026-12-13: the Go runtime may get atomics on a pointer with
  an integer, which would remove `np` and `unsafe` here. `atomicPointer` hides
  the representation behind `Load`, `Store` and `CompareAndSwap`, so that
  change stays in `aptr.go`.

## Verification

Tests, each seen red without the code it holds:

- `TestAtomicPointer_LoadYieldsToWriterBetweenSteps`: with one processor a
  reader that finds a writer between its steps returns within a millisecond
  of the writer's second step. Red without the one-processor rule in the
  normal build (6.8 ms); in the race build it is not red without it.
- `TestAtomicPointer_CompareAndSwapRefusesAPairBeforeItsNPWrite`.
- `TestAtomicPointer_SwapThatKeepsTheAddressWritesNoNP`.
- `TestQueue_HeadAndTailHaveCacheLinesOfTheirOwn`.

No test holds the panic by itself, the new count after a yield, or the
environment variable.

The simulation gate of the whole change, with the one-processor turn wait
(`docs/plan/intrinsic-resources.md`, "A gate turn with one processor"),
against b350a50 run the same day (2026-12-16, on the code as it is):

| Stage | b350a50 | The change |
|---|---|---|
| Plan `0xfd6f2d0a03837f50`, no race detector | 0 of 10 | 10 of 10 |
| Plan `0x5b13d1d1893c00fc`, race detector, bound 150 ms | 12 of 20 | 20 of 20 |
| 30 seeds, no race detector, bound on | 26 of 30 | 29 of 30 |
| 30 seeds, race detector, bound 150 ms | 25 of 30 | 27 of 30 |
| Livelock plan, one processor | 100 of 100 | 300 of 300 |
| 110 seeds, race detector, bound off | 110 of 110 | 110 of 110 |
| `gateddrain` sequence for one hour | | 871 of 871 |

No data race, timeout or panic in any run. The failures of the change are
all of the overshoot bound:

- Without the race detector, one plan (`0xcbbf1278e1f4f0aa`) at 20.02 and
  20.08 ms against 20 ms, with more than one processor. That plan again, 20
  runs for each arm, while race builds of other plans ran on the same
  machine: the change passed 16 (kernel waits of 30 to 48 ms in the other 4)
  and b350a50 passed 20. Again, 40 runs for each arm, with only that plan on
  the machine: the change passed 37 and b350a50 35, and the largest waits
  were 21 to 27 ms in both. So the two runs disagree, and the larger one
  shows the plan at that bound with or without the change.
- With the race detector, three plans at 167 to 267 ms against 150 ms.
  b350a50 failed the same three plans. A sequence stops at its first plan
  over the bound, so that stage does not show the rest of those three
  sequences. The same 30 seeds in full, in the stage with the bound off: the
  largest overshoot of a sequence was 160 ms with the change (29 of 30 under
  150 ms, 30 of 30 under 200 ms) and 732 ms at b350a50 (27 under 150 and
  under 200 ms, 29 under 250 ms). Over all 110 seeds of that stage the
  largest was 160 ms with the change. The bound of the race build is 250 ms
  since 2026-12-16; see "Not known" for the one plan that can be over it.

Pinned bench of the code as it is, 2026-12-16, 6 rounds, throughput / p99
dispatch against b350a50:

| Group | 1 processor | 8 | 88 |
|---|---|---|---|
| Limited | 1.04 / 1.07 | 1.00 / 1.00 | 1.01 / 1.01 |
| Unlimited | 1.01 / 1.00 | 1.02 / 0.99 | 1.00 / 1.01 |
| Unlimited-skim | 0.83 / 1.26 | 1.02 / 0.99 | 1.08 / 0.86 |
| Nested | 1.03 / 1.14 | 0.98 / 1.02 | 0.98 / 1.00 |

The one-processor column is the cost of the turn wait, not of the queue
(`docs/plan/intrinsic-resources.md`).

## Not known

- **Why the nested cells lose throughput at 88 processors** (1 to 4% with the
  change; the cells are `BenchmarkMultiLimiter`, `limits1-subwave` and
  `limits2-subwave`). Measured: the cache-miss counters do not differ by node
  size; every build with the change uses about 4% less processor time for
  each task than b350a50; thread sleeps through the mutex of the parent
  context that `WithPool` registers with are 51, 71 and 82 for each 1,000
  tasks (b350a50, the change with 48-byte nodes, with 64), the one call path
  that differs by node size. That those sleeps are the cause is not verified
  (`TODO.md`, "WithPool contends on the parent context's mutex").
- **Why one plan is over 200 ms more often in the race build with the
  change.** Plan `0xef6302bdb7bad5f1`, race detector, one processor, kernel
  waits, 100 runs for each arm on daneel:

  | | b350a50 | The change |
  |---|---|---|
  | Median | 124 ms | 115 ms |
  | Runs over 150 ms | 34 | 32 |
  | Runs over 200 ms | 8 | 21 |
  | Runs over 250 ms | 5 | 11 |
  | Runs over 300 ms | 1 | 4 |
  | Largest | 303 ms | 385 ms |

  What makes such a wait late is traced, and it is in both arms and not in
  this change: a chain of scheduler workers, one spawned for each item
  (`docs/plan/intrinsic-resources.md`, "Scheduler workers are not paced
  yet"). In 17 traced runs for each arm the two did not differ (3 runs over
  200 ms in each). Why the untraced runs differ is not known.
- **Why two lines for each `end` are faster than one** in the one-queue
  benchmark.
- **Why the spin that is needed has its highest value at 8 to 22
  processors.**

## Follow-ups

- **The default of `PSGSPINLOOKS`** on other machines and architectures
  (`TODO.md`, "Come back to the spin limit of the queue's Load").
- **The mutex fallback** costs about half of the skim cells' throughput. It
  is what the race build measures, and what arm64 would run.
- **Earlier conclusions that rested on the queue's cost at many processors**
  were measured before this change and have not been measured again: the
  waiter list in `rdvq` (2026-09-20), the `nbcq` reference in the idle pool
  comparison (2026-11-22), and the ruling of 2026-11-26 that dropped
  lock-free stacks for the idle pool.
