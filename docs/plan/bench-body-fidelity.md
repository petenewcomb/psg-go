# Benchmark body fidelity: what a task's blocking step measures

Status: partly built. The kernel bodies, the measured body time and the sweeps are in `bench/`. The
throughput ceiling it gives for limited cells is out of date.

*2026-09-20. Status: findings recorded; plan agreed in outline; nothing
built. Evidence lives under `.claude/bench-2026-09-16/` (`sleeptest/`,
`waketest/`, `timerfd/`, `variants/`).*

## The concept

A benchmark task stands for blocking work: it holds its permit, waits for
something outside the program, and releases. The wait must therefore end
when an **outside event** says so, at a time the system under test cannot
move. If the end of the wait depends on what the system under test is
doing, the benchmark measures that dependence and reports it as the
system's throughput and end-to-end latency.

The bench harness's body is `time.Sleep` (`bench/harness_test.go`,
`benchTask.do`). A sleep does not end on an outside event. It ends when
the Go scheduler services its timer, and how promptly that happens is a
function of how busy the scheduler is — which is a function of the
admission pattern of the system under test.

## What was found

### A short sleep overshoots by up to a millisecond, on any machine

The Go runtime's poller converts the delay to the next timer into a wait
in whole milliseconds and rounds anything under one millisecond up
(`runtime/netpoll_epoll.go`, `netpoll`: `else if delay < 1e6 { waitms = 1
}`; read in go1.27.1). When the runtime has nothing to run, the thread
that waits for the next timer therefore blocks for at least a
millisecond. When some processor is busy scheduling, it checks timers as
it goes and sleeps fire sooner.

Mean overshoot of `time.Sleep(100µs)`, no library involved:

| sleepers | laptop (8 cores) | daneel (88 cores) |
|---|---|---|
| 1 | 1013 µs | 1026 µs |
| 8, independent | 475 µs | 664 µs |
| 8, in lockstep | 1024 µs | 1080 µs |
| 8, independent, one goroutine kept busy | 967 µs | 993 µs |

It is not idle-state exit latency and not the laptop's frequency pin: the
figure is the same on a server whose deepest enabled idle state is 133 µs,
and a busy core does not help. (That premise was asserted during the
investigation with no measurement behind it; the measurement refuted it.)

### A kernel event wakes a goroutine in tens of microseconds

A goroutine blocked in a read is woken when its descriptor becomes ready,
which interrupts the poller's wait. Wake latency, writer's stamp to
reader's return, bracketed by a stamp before and after each write so that
an interrupted writer is visible:

| | laptop: mean / p50 / p99 | daneel: mean / p50 / p99 |
|---|---|---|
| pipe | 56–58 / 52–54 / ~445 µs | 38–40 / 15–17 / 89–90 µs |
| TCP loopback, uninterrupted writes | 82 / 73 / 204 µs | 34 / 28 / 76 µs |
| channel receive (scheduler wake only) | 108 / 120 / 248 µs | 91 / 92 / 114 µs |

The laptop has a reader-side tail the server does not (pipe p99 near
0.45 ms with a clean writer); it has not been attributed.

### The admission pattern moves the sleep, and the sleep moves throughput

On the plain balanced cell (8 producers, 8 permits, lighttail bodies
asking 113.5 µs on average) the time from enqueue to body start was the
same whether the library released one waiter at a time or every waiter
the capital covered (224 µs against 237 µs). End-to-end differed by more
than a factor of two, and all of the difference was the sleep:

| | sleep asked | overshoot | tasks/sec |
|---|---|---|---|
| one waiter released at a time | 113.5 µs | 130 µs | 25.3k |
| every covered waiter released at once | 113.5 µs | 336 µs | 16.3k |

Releasing several waiters together makes their bodies run and sleep in
step; the runtime then has nothing to run and the timers fire late. A
one-at-a-time chain staggers the bodies and keeps some processor awake.

### Normalized, the ranking reverses

In a saturated cell every permit is always inside a body or waiting for
the next one, so `tasks/sec = permits / (actual body time + idle gap)`.
The **idle gap** — the time from one body's end to the next body's start
on that permit — is the system's own cost, independent of the body.
Measuring actual body time gives it by subtraction, and **normalized
throughput** is `permits / (asked body time + idle gap)`.

| system | raw tasks/sec | overshoot | idle gap | normalized |
|---|---|---|---|---|
| channel semaphore | 15.1k | 405 µs | ~10 µs | ~65k |
| naive worker pool | 15.2k | 414 µs | ~0 µs | ~70k |
| streampool 197c80d | 24.1k | 149 µs | 69 µs | 43.8k |
| working tree, one offer at a time | 25.3k | 130 µs | 73 µs | 43.0k |
| working tree, whole covered prefix offered | 16.3k | 336 µs | 43 µs | 51.3k |

Raw, the library beats the channel semaphore by 60 percent; that win comes
from keeping the scheduler busy enough that sleeps end on time.
Normalized, the semaphore is ahead, because its handoff gap is near zero.
And the design that releases every covered waiter has the *smaller* idle
gap: its whole raw loss is sleep overshoot.

Caveats: arithmetic on means from single short runs; a first-order model
(more handoffs per second could raise the gap); the first two rows are
from `BenchmarkDispatch` and the rest from `BenchmarkMultiLimiter`; the
noise floor is about ten microseconds (one gap came out slightly
negative). Dispatch latency under overload cannot be corrected by
arithmetic: longer bodies lengthen the queue, so that contamination is
systemic.

### The kernel-timer body's tail on daneel is the Go poller, not the test

Step 1 of the plan, 2026-09-20 (`.claude/bench-2026-09-16/timerfd/
sweep.go.txt`, `echotest/`). A body that arms a one-shot `timerfd` and
blocks in a read showed an 11 ms p99 at 64 bodies on daneel. What the
discriminating runs established:

| run, daneel, 100 µs body | overshoot mean | p99 | samples over 2 ms |
|---|---|---|---|
| poller path, 8 bodies | 31 µs | 64 µs | 0 |
| poller path, 16 bodies | 35 µs | 95 µs | 16 of 234k |
| poller path, 32 bodies | 187 µs | 6.6 ms | 3,690 of 222k |
| poller path, 64 bodies | 389 µs | 12.4 ms | 6,804 of 260k |
| 64 bodies, GOMAXPROCS 8 / 16 | 105 / 118 µs | 0.22 / 0.56 ms | 0 |
| 64 bodies, GOMAXPROCS 32 / 64 / 88 | 184 / 314 / 387 µs | 2.7 / 7.8 / 12.2 ms | thousands |
| 64 bodies, garbage collection off | 374 µs | 11.7 ms | 7,063 |
| 64 bodies, **blocking reads, no poller** | **8 µs** | **16 µs** | 6 of 1.17M |
| 64 bodies, body 200 µs / 400 µs / 1 ms | 331 / 177 / 32 µs | 10.3 / 4.8 / 0.075 ms | 6,251 / 4,787 / 0 |
| 64 bodies, go1.24.4 / go1.26.7 / go1.27.1 | 336 / 345 / 392 µs | 11.1 / 11.2 / 12.0 ms | ~7,000 each |

- The kernel timers are exact: read with plain blocking system calls
  they overshoot by 8 µs with a 16 µs p99.
- The tail exists only on the path through the Go runtime's poller, only
  with about 32 processors or more, only with about 32 bodies or more,
  and only at a high event rate (it fades between 200 µs and 1 ms
  bodies). It is not garbage collection and not new: three toolchains
  show the same figures.
- Real sockets show it too. Bodies that are Unix-socket round trips to a
  separate completion process (which times its replies with blocking
  kernel timers) have the same 10 ms p99 at 64 bodies whenever that
  process runs with 88 processors. Which side's poller produces it could
  not be separated: limiting either side's processors also lowers the
  event rate.
- The mechanism inside the runtime has not been identified. What the
  second round of digging (2026-09-20) established and ruled out:
  - The stall is **not a fixed 10 ms**. Its p99 is 2.7 ms at 32
    processors, 7.8 ms at 64, 12 ms at 88: it grows with the processor
    count. At 88 the slow samples pile up at 9–12 ms with a second bump
    near 20 ms, which looked like a runtime constant and is not one.
  - An execution trace splits the slow bodies into **two different
    stalls**: for about 60 percent the runtime marks the goroutine
    runnable late (the ready descriptor is harvested ~10 ms after expiry,
    by a processor's non-blocking poll in the scheduler, in batches of
    about 14 goroutines); for about 40 percent it is marked runnable on
    time and started ~12 ms late, by a *different* processor that started
    a median of 53–57 other goroutines while this one waited.
  - **Ruled out by rebuilding the test against modified runtime copies**:
    the background monitor's 10 ms network-poll backstop, its 10 ms
    longest sleep (each alone and both together), the 10 ms forced
    preemption slice, and the every-61-ticks global run queue check — none
    moves the peak. **Ruled out by measurement**: the kernel's CPU
    scheduler (threads spent 26 ms in total waiting for a CPU against
    ~70 s of accumulated stall), the kernel tick (both machines HZ=1000,
    same kernel config), garbage collection, the Go version (1.24.4,
    1.26.7, 1.27.1 alike).
  - About 40 runtime threads spin throughout, burning some ten cores.
  - **Go issue tracker**: nothing describes this. #65064 (closed, fixed
    for Go 1.25: kernel time in `epoll_wait` on a 192-core machine with
    thousands of sockets; its fix made the scheduler's non-blocking poll
    single-threaded) is neither the cause nor a cure — go1.24.4 shows the
    same tail. #28808 (open) is about the CPU cost of work stealing at
    high GOMAXPROCS. #56060 (open) is about a background sweeper not
    yielding to poller-readied goroutines. The test program
    (`.claude/bench-2026-09-16/timerfd/sweep.go.txt`, one file, no
    dependencies) and the trace analyzer (`tracean.go.txt`) would serve
    as the reproducer for an upstream report.

So it is a fact about short blocking waits in Go on a many-core machine,
which the library's users live with, and not a defect of the test. On the
laptop the picture is the reverse: the poller path is clean at 64 bodies
(75 µs mean, 0.23 ms p99) and blocking reads are not (64 threads on 8
cores: 6.9 ms p99).

Consequences for the kernel-event body: it is sound as a real-world
check, and on a many-core machine with sub-millisecond bodies it will
show this tail in every system under test alike — a floor to report, as
the lone-sleeper figure is for sleep, not a reason to reject it. It also
gives the body-duration sweep a second reason: at 1 ms bodies both wake
paths are clean on both machines.

### First result of the new harness: the library's saturated throughput does not scale

2026-09-20, daneel, lighttail, balanced cells, one `-cpu` value per run
(`.claude/bench-2026-09-16/scaling/`). Tasks per second:

| processors, body, capacity | channel semaphore | naive pool | streampool | streampool idle gap |
|---|---|---|---|---|
| 8, spin, 4 | 33.7k | 34.8k | 17.6k | 114 µs |
| 32, spin, 16 | 135k | 139k | 20.4k | 671 µs |
| 88, spin, 44 | 371k | 377k | 20.7k | 2011 µs |
| 8, sleep, 8 | 12.8k | 13.2k | 26.5k | 150 µs |
| 32, sleep, 32 | 98.9k | 105k | 28.2k | 986 µs |
| 88, sleep, 88 | 273k | 271k | 25.6k | 3275 µs |

The baselines scale with the processors; the library stays near 20–28k
whatever the machine, so its idle gap grows in proportion to the
capacity, and at 88 processors its p99 dispatch latency is 5.9 ms against
0.15 ms. Committed 197c80d shows the same ceiling (15.1k spin, 24.5k sleep
at 88), so it is not the uncommitted work. Pinned to one socket's 22
physical cores, to its 44 hyperthreads, and to 44 physical cores across
both sockets, the picture is the same (20–35k against 54–189k).

With **no limiter bound** (dispatcher `streampool-unlimited`, PN
2026-09-20) the same dispatch machinery does 155k to 195k tasks per
second at 88 processors, seven to ten times the limited figure, on the
committed tree and the working tree alike: the permit pool is the
bottleneck. There is a second, lesser ceiling in the machinery itself:
with sleep bodies the unlimited figure *falls* from 311k at 8 processors
to 158k at 88. The executor bounds goroutines as designed (a peak of a
few hundred against the unbounded baseline's 50k to 180k).

Against a **no-limiter control with backpressure** (`elastic-pool`: a
task channel buffered to GOMAXPROCS, drained by demand-spawned,
idle-exiting workers — the executor's shape without the library; PN
2026-09-20) the unlimited library is level on throughput up to 8
processors, 12 to 30 percent behind at 22, and 40 to 50 percent behind at
88, where the control itself has stopped scaling near 300k. Its p99
dispatch latency is ten to fifty times better than the control's at
every size (with spin bodies at 88 processors: 2.3–2.8 ms against
84–131 ms). On one processor with sleep bodies it is eleven times
faster, because its bodies sleep on time (10 µs overshoot against
1041 µs). So the machinery's own ceiling is about a factor of two at 88
processors; the permit pool's is seven to ten.

Under the **kernel body** (added 2026-09-20, `bench/body_linux_test.go`)
the limited library shows the same ceiling — 5.9k, 22.9k, 23.2k, 22.9k
tasks per second at 1, 8, 22, 88 processors against the channel
semaphore's 7.4k, 53.8k, 124k, 250k — so all three bodies agree on it.
They do **not** agree on the unlimited library. With kernel bodies its
bodies complete absurdly late (mean overshoot 0.8 to 1 s on one
processor, 11 to 41 ms elsewhere, against the elastic pool's 17 µs to
5 ms), where with sleep bodies they were on time to 10 µs. The stated
reason, not yet verified by trace: with no limiter the library applies no
backpressure, so the producers never block, the busy processors rarely
poll the network, and kernel-event completions wait while admitted bodies
pile up; busy processors do service sleep timers. The kernel body is the
one that resembles real I/O, so the favourable reading of the unlimited
machinery above holds for dispatch latency only.

Once every arrival registers, admissions are serialized — the ledger
mutex and its several sections per task — at some 30 to 60 µs per task.
A bare channel semaphore does none of what the library does (joint
admission, borrowing, parking, fairness between parties), so it is a
floor for what a handoff can cost, not a competitor; the finding is the
*scaling*, which a feature-equivalent baseline would not change. Eight
permits on the laptop hid it, and so did every campaign that compared
the library only with itself.

## What this contaminates in earlier records

Every laptop throughput and end-to-end comparison in
`docs/plan/borrowable-capital.md` between designs that differ in how
bunched their admissions are — step 1 against step 1b (1b's "unexplained"
+42 to +59 percent on plain lighttail is very likely this), prefix offers
against 1b, and the variant series of 2026-09-20. Dispatch-latency columns
and the probe's counters are not affected in the same way. The daneel
closed-pot mode and worker overshoot are pathologies seen in counters and
timelines, not throughput rankings, and stand.

## Requirements (PN, 2026-09-20)

1. The library must perform well in any environment: laptop or server,
   one core to a hundred and more, pinned or not.
2. Late completion of blocking bodies is something backpressure should
   keep in check, within reason. "Within reason" is to be quantified, and
   tests are to control for it.
3. A sleep's wake is a scheduler artifact, not a real-world event, so the
   benchmark must not rely on sleep alone.

## Plan (agreed in outline; order per PN)

1. **Resolve the kernel-timer body's tail first** — *done 2026-09-20;
   see the finding above: the Go poller on many processors at a high
   event rate, real sockets included; mechanism not identified.* A body that arms a
   one-shot `timerfd` and blocks in a read on it needs no writer (a
   spinning in-process writer would contend with the system under test in
   a real benchmark), and wakes through the same path as a socket. Its
   overshoot for a 100 µs body is 14–77 µs mean at 1 to 64 bodies on the
   laptop and at 1 to 8 on daneel — but at 64 bodies on daneel its p99 is
   11 ms with a 42 ms maximum, cause unknown. If the cause is the test,
   fix the test. If it is the Go poller under many waiting descriptors on
   many cores, it is a fact about real I/O in Go that the library's users
   live with, and the benchmark should show it.
2. **Measure actual body time per task** and report, in every cell, the
   mean and p99 overshoot, the idle gap, and the normalized throughput
   beside the raw figures.
3. **Make body duration a sweep axis** (100 µs, 1 ms, 10 ms medians), with
   windows scaled to keep sample counts. An effect that appears only at
   100 µs and is gone by 1 ms is a timer effect; one that persists is the
   design's. Longer bodies alone are not enough: at 10 ms the overshoot
   swing is still up to 9 percent of a permit's cycle, throughput goes
   blind to the library's 40–70 µs gap, and eight permits complete only
   800 tasks per second.
4. **Three bodies, not two** (PN, 2026-09-20): sleep, **spin**, and the
   kernel-event read. The spin body is the legacy funnel benchmark's
   "processing" workload (`funnel_legacy_bench_test.go`, `burnCPU`): it
   ends when its own clock says so, through neither the timer path nor
   the poller, so it is exact but for preemption by the operating system.
   It needs spare cores — with as many permits as processors the bodies,
   producers, and workers oversubscribe the machine — so its cells take
   half the processors as capacity; and it keeps the scheduler busy, so
   it stands for CPU-bound tasks beside the other two, not in their
   place. Each body fails differently: the sleep rides the scheduler's
   timer servicing, the kernel event rides the poller and its many-core
   tail, the spin rides nothing but needs free cores. The legacy benchmark
   also carried a *nominal* duration through each task to read results
   against; the harness uses that word for what a body was asked to take.
   *Amended 2026-10-02 (PN):* the spin body is replaced by **work**, a fixed
   amount of computation (the same loop step), calibrated once per process to
   take its nominal duration on an idle processor. A wall-clock body does less
   work the longer it waits to run, so a system that delays its bodies got
   cheaper ones, and CPU per task was not comparable across systems or widths;
   real CPU-bound tasks do a fixed amount of work. A work body that is
   descheduled or slowed takes longer and does the same work, so its overshoot
   measures the delay. The calibration follows the processor's clock, which can
   change during a run unless the operating system pins the frequency; each
   cell reports the rate (work-iter/us). Two duration workloads join the sweep:
   short (median 2 µs), where the framework's own time dominates, and long
   (median 20 ms), where CPU-bound bodies are preempted and resume across time
   slices.
4a. **GOMAXPROCS=1 is a particularly important case** (PN, 2026-09-20).
   The sweep scales producers and capacity from GOMAXPROCS, so
   `go test -cpu 1` runs it; every campaign includes it. Under one
   processor a spinning body holds the only processor until the runtime
   preempts it, so its cells there measure the runtime's time slicing as
   much as the system under test, and are read with that in mind.
5. **"Within reason"** is judged against the channel semaphore in the
   same cell and run, which cancels the environment; the lone-sleeper and
   lockstep figures above are this runtime's floor and ceiling.
6. **A design conclusion needs the bodies to agree**, or a stated reason
   why they differ: one that holds under all three is about the library;
   one that holds under a single body is about that body's wake path.
