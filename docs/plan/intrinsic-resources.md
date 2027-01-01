# Intrinsic resources: the pacer

Status: partly built: the gate for the network poller and the paced start of work are in
`internal/pacer`. Memory pacing is not designed (`TODO.md`, A8).

*Rulings 2026-09-26 and 2026-09-27 (PN), in a design walk-through that
followed the unlimited-path measurements of those two days (UNL5–UNL26 in
`WORKING_NOTES.md`; data under `.claude/bench-2026-09-26/`). The problem was
first confirmed on 2026-09-20 (`WORKING_NOTES.md`, "THE KERNEL-BODY
'RUNAWAY' IS GO POLLER STARVATION"). The mechanisms were measured as
test-copy probes; the design as ruled places them differently (see "Where
the pacer acts"), with further rulings at the build on 2026-09-27/28. Built:
the netpoll gate (a8ea8be) and start pacing in the executor; the design as
built is not measured yet. One point is open: the lag tolerance is still a
hardware-dependent constant.*

## The problem

Go's runtime services its network poller (netpoll) only when a processor
(a P) runs out of runnable goroutines. In `findRunnable`
(`runtime/proc.go`, Go 1.27.1) a P looks at its local run queue, then the
global run queue, and only then calls `netpoll(0)`. Otherwise netpoll runs
only when a thread finds no work at all and blocks in it, or when sysmon
finds that nobody has polled for 10 ms. So while every run queue stays
non-empty, a goroutine whose descriptor is ready — a socket
read, a timer file, anything that waits through netpoll — stays parked until
sysmon's 10 ms backstop finds it.

An unlimited pool makes that condition easy to reach. A producer that
submits work in a loop and never waits on anything outside the process keeps
its P busy, and every submit adds a runnable goroutine for the worker that
takes the task. Nothing in the pool stops the producers, because an
unlimited pool has no bound to apply. The measurements:

- With producers that never wait (`bench`, lighttail, kernel-timer bodies
  that end through netpoll), body overshoot at 88 processors reached p99
  17–41 ms and goroutine counts grew tenfold (UNL5). At 1 processor the
  tree's overshoot was 1.2 s (UNL8).
- A goroutine-per-task baseline was worse still (mean overshoot 0.93 s at 88
  processors), so this is not a defect of the pool's hand-off.
- When each producer waited 10 µs on a kernel timer before each submit, the
  tail disappeared in every system tested, and throughput under overload
  rose (UNL6). A producer that waits through netpoll lets its P run out of
  work, and the P then polls.
- A probe goroutine waiting through netpoll (the netpoll canary, below)
  measured the starvation directly: p90 lag of 10–78 ms in every cell where
  producers kept the processors busy, with the 10 ms sysmon cycle visible in
  the distribution (UNL7). Sleep bodies do not show it in their own numbers
  because the runtime checks timers on every scheduling pass, but anything
  else in the process that reads a socket would.

The pool's existing answer to "let existing work run before adding more" was
one `runtime.Gosched` per top-level dispatch (`ctxmeta.go`, `wait`). It does
not help netpoll — the yielding goroutine goes onto the global run queue,
which `findRunnable` checks before netpoll — and it is expensive: each call
takes the runtime's `sched.lock`, and at 88 processors it accounted for
42–52% of all runtime lock delay (UNL5 profiles). Heavy `sched.lock`
traffic has a second cost: a thread that has collected ready goroutines from
netpoll can wait about 12 ms for that lock before it can make them runnable
(`.claude/bench-2026-09-26/unl7/n88/`, measured with an instrumented
runtime).

## The concept

**Limiters model external resources**: a downstream service's capacity, a
rate agreed with someone else, a budget for body memory that stands for an
outside constraint. They cannot model what is intrinsic to the process
itself.

**The unlimited path guards the intrinsic resources itself**, with no size
or rate set by the user:

1. **Scheduler availability**, including netpoll. Netpoll starvation is the
   sharp symptom of a more general condition: new work displacing the
   completion of work already admitted.
2. **The pool's own memory** — state held across bodies, which a limiter
   cannot model and which the runtime already accounts for (`GOMEMLIMIT`).
   Not designed yet (below).

A limiter is never the fix for an intrinsic resource: a bound the user did
not ask for defeats the reason for an unlimited path.

**The guard only delays.** Refusing work is the application's decision,
expressed through `TrySubmit` with a deadline and through context
cancellation. Every wait the guard adds must honor both; that work is
scheduled after this design is built (see "Follow-ups").

The component that implements the guard is **the pacer**: the package
`internal/pacer`. The package is the entity — there is one per process —
and in prose it is "streampool's pacer" wherever Go's runtime GC pacer could
be meant. Its first part is **scheduler pacing**: start pacing, the netpoll
canary, and the netpoll gate. Memory pacing is to be folded into the same
package later.

## Where the pacer acts

What uses the scheduler is runnable goroutines, so the pacer acts at the
moment the pool **adds a runnable goroutine**: when a hand-off wakes a parked
worker, and when counted demand spawns one. That point is the same for every
submit path — top-level submits and submits from inside bodies, launchers
and funnels, limited and unlimited waves — and it has nothing to do with
permits.

- **The goroutine about to add a runnable goroutine waits there** (start
  pacing, then the netpoll gate), and **nothing is exempt** (ruled
  2026-09-27): the pacer is what keeps the process live. The wait lives in
  `internal/execpool`, the executor's hand-off and spawn, and it is **per
  intent** (ruled 2026-09-29): one hand-off call (`Executor.Accept`,
  `Executor.PushBack`) intends to make one goroutine runnable, so it waits
  **once, before its first attempt, holding no worker**. An attempt that
  claims a parked worker records its start and sends at once (the claim
  seam); a spawn the call then makes follows at once and does not wait
  again — nothing about scheduler or netpoll health has changed since the
  call's wait, unless the caller was preempted. Blocking stays bounded by
  starts either way: each goroutine made runnable leaves one pending start,
  received at most once.
  - *History:* waiting after the claim (ruled 2026-09-27) hid the claimed
    worker from every other sender: they missed, parked, and spawned, and
    the workers queued on the parked senders' single lock
    (`Handoff.inboxWaiters`) — sleep overload at 88 processors, max
    dispatch 43–131 ms against the tree's 6–13 ms (`WORKING_NOTES.md`,
    MEAS1). A wait before each attempt (measured 2026-09-29, MEAS2) cut
    that to 10–31 ms; the per-intent form replaced it.
  - *A new worker's successor* (`establish`) is the one spawn that waits
    on its own: it runs on another goroutine, at another time. It waits
    only after the new worker has given its own start signal, so it never
    waits for itself, and after the wait it checks unmet demand again; if
    an existing worker met it meanwhile, no goroutine is started.
- **Liveness:** a waiter may only wait for a goroutine that already exists,
  or that its waker is certain to make runnable without waiting for
  anything. Waking a claimed worker and a `go` statement are both certain.
- **Scheduler workers** (ruled 2026-12-17). A spawn of a scheduler worker
  is new work, so it waits for the pacer. A scheduler worker that waits for
  the pacer with its item in hand is backpressure, and the pool does not
  answer it with a spawn that the pacer did not order. So the pool has one
  rule for the scheduler and the executor: a new worker waits for the pacer
  before it spawns its successor. Without that wait, with one processor, a
  worker that secured an item spawned its successor and then waited in the
  body executor's `pace` with the item; the successor ran from `runnext` and
  did the same. One burst made a worker for each item (about 5,000 alive
  together on plan `0xef6302bdb7bad5f1`, traced 2026-12-16), and goroutines
  that the netpoller had made runnable waited 120 to 350 ms behind the
  chain. With the wait, a burst of N items makes about √(2N) workers (63 for
  2,000): each new worker still adds one successor for each pacer round
  while items wait.
- **A spawn at a registration is not paced.** `RegisterUnmetDemand` spawns
  with no wait: its caller is to have waited. The body executor's callers
  do (`pace`). The scheduler's callers register inside a notification, and
  one of them inside a resource's mutex section (the relay's `stash`), where
  a pacer wait would block permit operations. Holding permits across a
  pacing pause is fine; blocking permit operations is not (ruled
  2026-09-28).
- **A gate turn is paced with one processor only** (ruled 2026-12-12). A
  party that ends its turn at a gate (`backlog.endTurn`) sends a
  notification that makes the next waiter runnable, and that waiter is a
  producer. With one processor the party first waits in
  `pacer.WaitToNotify` — a `Gosched`, then the netpoll gate — and it has
  the turn while it waits. With more than one processor it does not wait.
  This is the one written exception to "nothing is exempt"; "A gate turn
  with one processor" below gives the reason and the cost. No other
  notification that makes a parked party runnable is paced: not the count
  decrement that opens a backlog, not the scope's notification of a new skim
  value, and not those the permit ledger sends inside its mutex section,
  where a wait would block permit operations.
- **A submit from a body always waits for scheduler capacity.** After the
  pacer, the work goes to the executor if its permits are held, or rests at
  the pool if they are not, exactly as today. Waiting in the pacer is not
  waiting for executor capacity or for permits, so it does not conflict with
  what a body must not do. `Execution.MayBlock` keeps its meaning: a body
  must not run skim work while blocked (block-and-help) and must not hold a
  body open for permits.
- **Running skim work stays top-level only** (the yield).
- **The top level still blocks on executor availability**, as today (the
  blocking hand-off in `taskPostWork.Execute`).

The probes that produced the measurements in this record ran the pacer's
mechanisms at top-level submit entry instead (in `wait()`). The design moves
them to the addition point and extends them to every submit path, so the
design as built needs its own measurement ("Verification").

## The netpoll canary and the netpoll gate

**The netpoll canary** is one goroutine per process that waits in a read on
a lossless descriptor through the runtime's netpoll. The descriptor is
**armed** by making it ready, which happens at once; the arm time is
recorded. The canary is **serviced** when it runs after an arm, and the time
from arm to service is its **lag**. The canary is late exactly when netpoll
is starved, because it cannot run until somebody polls and gives it a P.

The descriptor must be lossless, because the gate below waits for the
canary: a lost arm would leave it waiting forever. Loopback UDP was rejected
for this reason — the kernel can drop a datagram under memory pressure or by
packet filtering on the loopback interface. The descriptor is:

- **Linux:** an eventfd.
- **Other Unix:** a pipe (`os.Pipe` is netpoll-backed on Unix).
- **Windows:** an overlapped named pipe wrapped with `os.NewFile`, which
  associates an overlapped handle with the runtime's I/O completion port
  (`os/file_windows.go`, `internal/poll/fd_windows.go`). `os.Pipe` on
  Windows makes an anonymous pipe, which never goes through netpoll. Guards:
  `FILE_FLAG_FIRST_PIPE_INSTANCE`, a single instance,
  `PIPE_REJECT_REMOTE_CLIENTS`, and connecting the client end at once.
  **Designed, untested.** Also unverified: that Windows' completion-based
  netpoll starves the same way.

**The netpoll gate** is a two-state switch the canary sets:

- **Open** when the canary's last service was on time (lag below the lag
  tolerance) and the canary is not now armed for longer than the lag
  tolerance.
- **Closed** otherwise. A late service does **not** open the gate: the
  canary keeps it closed and re-arms at once. Only an on-time service opens
  it. The gate thus needs demonstrated responsiveness to open.

While the gate is open, the first goroutine to find the canary serviced
arms it again. While it is closed, the canary re-arms itself after each
late service, because the goroutines that would arm it are waiting.

A goroutine that finds the gate closed registers on an `rdvq.Waiters` and
waits (register, then confirm the gate is still closed, then park). **The
notification chain** reopens them: on every on-time service, the canary
notifies one waiter. Each woken waiter always passes — it uses the
notification — and, while the gate is still open, forwards the notification
to the next waiter. When the gate has closed again, the chain stops; the
remaining waiters stay parked until the next on-time service starts a new
chain. A waiter whose confirmation finds the gate open after a
notification already reached it receives that notification late and is a
woken waiter like any other. Here
**forward** is the general verb for passing a notification on.

**Lag tolerance** is the constant that decides "on time". Measured on
daneel (88 processors, two sockets), kernel-body tails scale with it (p99
overshoot 1.0 / 2.3 / 14 / 20 ms at 1 processor for 0.5 / 1 / 2 / 4 ms,
UNL17), while below 0.5 ms the gate trips so often under overload that the
park-and-wake cost dominates (−25% throughput in 88-processor sleep
overload at 0.1–0.25 ms, UNL18). **0.5 ms is daneel's knee, and it is an
open problem, not a design value**: the knee depends on how fast a
park-and-wake round trip is and how large a healthy lag is, both of which
scale with the machine. A constant tuned on one machine cannot be validated
on all others. The follow-ups list a candidate rule that needs no such
constant. Until then the constant is `netpollLagTolerance`. The sweeps
(UNL17, UNL18) ran with an earlier form of the gate, which reopened on any
service; the gate as ruled stays closed until an on-time service, so its knee
has not been measured.

## Start pacing and runnext eviction

**Start pacing** replaces the `Gosched`. Its rule: *do not add a runnable
goroutine until a previously added one has started.*

- The **start signal** — a channel with a buffer of one, taken from a pool
  of empty channels — belongs to the **goroutine made runnable**, not to a
  task (ruled 2026-09-27): a spawn cannot know which task its worker will
  take. It rides the delivery to a woken worker, or is handed to a new
  worker's goroutine.
- The waker records it in a `sync.Pool` of **pending starts** just before
  the act that makes the goroutine runnable (nothing between the two can
  block or fail).
- The worker signals it **as soon as it runs**: on receipt of a delivery
  (every delivery, including one that sends it to the backlog or arrives as
  it withdraws), or first thing on a new goroutine. So every pending start
  is signaled exactly once, and before the worker touches permits: what the
  pacer protects is scheduler availability, not permit availability. The
  probes signaled at the body's first action instead, a few instructions
  later for an executor worker.
- A goroutine about to add a runnable goroutine first takes one pending
  start from the pool (none: no wait) and receives from it, blocking if that
  goroutine has not run yet, then returns the channel to the pool of empty
  ones.

A `sync.Pool` keeps items per processor in practice, so a pending start is
usually the one this processor added. That is an approximation: a `Get` can
take another processor's pending start (the goroutine then waits for one
other unstarted launch), and pending starts can queue on one processor. A
variant with one slot per processor, which prevents both, measured the same
in 17 of 18 cells (UNL26), so the simpler form was chosen.

Parking on a channel, unlike `Gosched`, does not take `sched.lock`. At 88
processors, runtime lock delay fell 5–26 times compared with the tree
(UNL10: sleep 816 s → 31 s, kernel 1032 s → 202 s per profiled run).

**Runnext eviction.** A goroutine woken by a channel send goes into the
sender's processor's `runnext` slot. The start signal would therefore put the
waiting goroutine behind the very body that woke it, and with CPU-bound
bodies each producer kept only about one body in flight (−31% throughput at
8 processors, UNL9; traced with `.claude/bench-2026-09-26/unl12/spinbal.py`). So right
after the start signal, the body starts an empty goroutine. It takes
`runnext` and evicts the woken goroutine into the processor's regular run
queue, from which idle processors steal at once; stealing from `runnext` is
delayed and comes last. That removed most of the loss (−2 to −7%, UNL14).
The goroutine costs no heap allocation in steady state (descriptors and
stacks come from the runtime's per-processor free list).

This relies on runtime behavior Go does not document: that a new `runnext`
occupant evicts the old one to the tail of the regular queue, and that
stealing from the regular queue is immediate. A change in either would show
up in the spin-balanced benchmark cells. Under `-race`, the runtime skips
`runnext` at random (`randomizeScheduler`), so the eviction is partly a
no-op there; that affects performance only.

**One processor** (ruled 2026-10-01). With one processor, the local run queue
already orders work correctly once the producer yields: a `Gosched` puts the
producer on the global queue, which the processor reads only after its local
queue — the goroutines added earlier. The lock it takes is uncontended there.
So while `GOMAXPROCS` is 1, `pacer.Wait` is a `Gosched` followed by the netpoll
gate, and no starts are tracked (`NewStart` returns nil, and a nil start is
nothing to pend or signal). Skipping only the eviction instead was measured
and rejected: the woken producer and the worker then hand the processor back
and forth through `runnext`, which inherits the time slice, and netpoll
starved (canary above 1 ms in about half of all cycles with kernel and spin
bodies). Measured at 1 processor (`WORKING_NOTES.md`, MEAS8), against start
pacing: sleep bodies 191 → 214 thousand tasks/s (the tree: 227), and the
canary as healthy or better.

`GOMAXPROCS` can change while the program runs: the program can set it, and the
runtime updates it at most once a second when the container's CPU limit
changes. The pacer reads it from `internal/gomaxprocs`, a copy at most about a
second old, refreshed by a one-second timer only while it is in use (reading it
from the runtime takes `sched.lock`). A change can therefore land between
recording a start and signaling it. Every recorded start is still signaled by
its goroutine, and a launch made while the copy said 1 records none, so no
waiter waits for a start that nobody gives. The pins:
`TestExecutor_StartsAcrossGOMAXPROCSChanges` (changes placed between recording
and signaling), `TestExecutor_GOMAXPROCSSoak`, the simulation's `Procs`
dimension, and `BenchmarkDispatchProcSwitch` for the cost of changes.

**A gate turn with one processor** (ruled 2026-12-12). The one-processor rule
rests on the local queue holding only goroutines added earlier. A gate's turn
broke that. A party that ended its turn made the next waiter runnable, then
did its own dispatch, and at the `Gosched` of that dispatch the processor ran
the waiter — the next producer — and did not read the global queue. The
waiter did the same, down the whole queue of waiters. Traced in the simulation
(`WORKING_NOTES.md`, the 2026-12-12 block): hundreds of turns in a row, during
which the processor took a goroutine from the global queue three times in
350 ms and no party reached the netpoll gate, which follows the `Gosched`. In
the race build that plan failed the bound of that day, 150 ms, in 15 runs of
40.

Without the race detector another plan (`0xfd6f2d0a03837f50`) gave kernel
waits 0.6 to 88 seconds late. Those seconds had a different cause: readers of
the lock-free queue spun on a writer that was preempted between the two steps
of its write (`docs/decisions/nbcq-pointer-and-layout.md`, Decision 1). The queue
change removes them, and the chain of turns is what stays: with the queue
change and without the wait below, that plan was 49 to 71 ms late in nine
runs of ten, against a bound of 50 ms.

So with one processor the party waits before it ends its turn
(`pacer.WaitToNotify`, called by `backlog.endTurn`). At that `Gosched` no
waiter of the backlog is runnable, so the processor reads the global queue
once for each turn. Measured on 2026-12-12: the first plan, race build, no
failure in 40 runs and a run 39% shorter (that run also applied the netpoll
gate above one processor). Measured on 2026-12-15 on the tree with the queue
change, with the wait against without it: the first plan, race build, 20
runs of 20 inside the bound against 12 of 20; the second plan, 10 of 10
(19 to 30 ms late) against 1 of 10.

The cost falls on the skim path with one processor. In overload nearly every
skim submit gets in through a turn, and each turn now takes one scheduler
round, with the turn held for all of it: in the worst cell a waiting party
held the turn for about 82% of the run, and the throughput was the turn rate.
Pinned bench at one processor, 6 rounds, against the same build without the
wait: unlimited-skim cells −17% throughput and +23% p99 dispatch (kernel
bodies −35%, sleep −11%, CPU-bound unchanged); nested cells +16% p99
dispatch; limited cells +6% throughput; unlimited and elastic-pool cells
unchanged. In the overloaded skim cells the number of goroutines then grows
for as long as the overload lasts (2026-12-16, one processor, daneel): with
kernel bodies in heavy overload the peak was 22,000 after 1.5 s and 84,000
after 6 s, against 130 without the wait at both lengths; with sleep bodies
in overload 6,400 and 25,000, against 105. Each task then costs 15
allocations and 1,550 bytes, against 0.18 and 6. One trace of the first
cell shows the body executor's pool spawn a worker for 12,828 of about
17,000 tasks, while bodies that submit to the skimmer wait at their turn
end. With more than one
processor the wait is not made; a pinned bench of the unlimited-skim cells
at 8 and 88 processors, the one group where a wait above one processor had a
cost, showed no difference from the build without it.

## Costs, and what they buy

Measured against the tree as it was (UNL19, UNL26; lock delay UNL15–16):

1. **88-processor sleep and spin overload tails are above the tree's** (p99
   end-to-end about 5 ms against 2 ms for sleep, 1.4–1.6 ms against 0.8 ms
   for spin; sleep max 13 ms against 6 ms). The bodies in those cells gain
   nothing. What it buys is netpoll health for the rest of the process —
   the tree starves netpoll there (canary p50 11.6 ms in sleep overload, 16
   ms in spin, UNL7) — and lower runtime lock traffic; both are inferred for
   these cells, not measured. The traced cause of the tail is contention on
   the wave's shared counters, not the pacer (see "Follow-ups"). The same
   mechanism in the kernel overload cell, whose bodies do need netpoll: p99
   end-to-end 42 → 6 ms, max 71 → 10.5 ms, throughput +27% to +132%.
2. **1-processor sleep throughput is 13% lower.** Unexplained; the likely
   cause is start pacing's park-and-wake replacing a cheaper `Gosched`. In
   the same runs, kernel bodies went from 35k to 113k tasks/s and their
   overshoot from 1.2 s to 1 ms. Nothing was measured that it buys for sleep
   bodies.
3. **88-processor spin balanced is 2–8% lower.** It buys runtime lock delay
   256 s → 30 s; tails are unchanged.

The pattern: the costs fall on bodies that do not wait on netpoll, and the
gains on bodies that do and on the process as a whole. That is the
intrinsic-resource concept at work, but the process-wide gain has not yet
been measured directly with the pacer in place.

## Rejected alternatives

- **A limiter as the fix.** It puts a user-visible bound on the unlimited
  path, which defeats its purpose.
- **Sampling runtime metrics** (`/sched/goroutines/runnable`,
  `/sched/latencies`) to decide admission (2026-09-20). A read takes the
  global metrics lock and `sched.lock` and walks every processor (16–24 µs
  at 88 processors); the thresholds needed tuning; producers that slept on a
  shared tick woke together and saw each other. `/cpu/classes/idle` is
  updated only at the end of a GC, and netpoll's own state is private.
- **Loopback UDP for the canary.** Lossy; one lost datagram hangs the gate.
- **A broadcast reopen** (closing a channel all waiters wait on). Closing
  readies every waiter onto the canary's processor, where they and the
  workers they hand to queue for 13–15 ms (traced, UNL14), and it allocates
  a channel per cycle.
- **`Waiters.NotifyAll`.** The same pile-up without the allocation. It also
  keeps notifying until nobody is registered; its much higher park fraction
  in overload suggests that goroutines registered for a later closure are
  released too, but that reading is unverified (UNL16).
- **Checking against the newest arm after a notification.** A woken waiter
  that ran later than the lag tolerance found a newer overdue arm and parked
  again; one producer starved for 260 ms (UNL11).
- **Start pacing through netpoll** (the start signal written to a descriptor
  the waiting goroutine reads through netpoll, so the runtime routes it to
  an idle processor). It gave the lowest kernel tails, but cost 19–47%
  throughput in sleep and balanced kernel cells and the most lock traffic,
  because every signal became two system calls and a netpoll round trip
  (UNL13).
- **Start pacing without runnext eviction.** −20 to −31% in CPU-bound
  balanced cells (UNL9–UNL10).
- **A `Gosched` when the pending start is not ready** instead of eviction.
  Nearly every admission then yields, which restores the lock cost and the
  tree's overload behavior (UNL10).
- **The gate plus the `Gosched`**, without start pacing. About 1.6–1.8 times
  the tree's lock traffic, and −49% throughput in 88-processor kernel
  overload before the gate's wait rule was fixed (UNL8, UNL10).
- **One slot per processor for pending starts.** No measurable gain over the
  plain pool (UNL26).
- **A lag tolerance of 0.1–0.25 ms.** Overload cells lose up to a quarter of
  their throughput (UNL18).
- **For the gate turn (2026-12-12), with more than one processor:** the
  netpoll gate before the turn end cost 4% of the unlimited-skim cells'
  throughput at 8 and at 88 processors and gained nothing measured. At 8
  the cost is the turn held across a park at the gate: ending the turn
  first removed it. At 88, arming the canary on each turn cost about as
  much by itself, so the netpoll gate after the turn end cost 5% there
  (cause not traced; free hardware threads did not remove it).
- **For the gate turn, with one processor:** the netpoll gate after the turn
  end was worse than no wait (5 runs of 24 over the bound against 1 of 12,
  and a longer run). A `Gosched` without the netpoll gate removed the late
  waits as well and cost the same in the bench, but two plans ran longer
  with it (63 s against 43 s; 78 s against 64 s).
- **Keeping the turn until the party's effect on the count is known** (not
  built). It does nothing for a turn that ends in a move to another
  member's queue, and it needs the turn to leave `regulate`.
- **Evicting the woken waiter from `runnext`** (an empty goroutine after
  each notification). More gate seeds failed with it than without (11 of 27
  against 3 of 27): the evicted waiter is still in the local queue.
- **A start for each notification**, signaled by the woken party. Not
  measured: it needs a protocol of its own.
- **Pacing every notification that makes a parked party runnable.** In one
  traced run the gate's turns were about three quarters of them; of the
  rest, the permit ledger's are sent inside its mutex section and cannot
  wait.
- **From 2026-09-20:** a package mutex around the top-level yield (bounded
  the runaway only by serializing producers; livelocked as a loop), an echo
  goroutine (a serial point at width one), a channel semaphore (the slowest
  door), and waiting for the dispatch's own body to start without eviction
  (the one-body-in-flight loss). See `WORKING_NOTES.md`, the 09-20 block.

## Memory pacing

Not designed. The problem is recorded: an unlimited pool can admit until the
process runs out of memory, and live state held across bodies reaches that
point before it shows up as garbage-collection CPU. The pacer is to delay
admission so the process does not overshoot `GOMEMLIMIT` before the
collector acts. It will join scheduler pacing in `internal/pacer`.

## Verification

Each pin is shown red against a mutation of its site before it counts.

1. A worker gives the start signal of each delivery it receives before the
   task runs (`TestExecutor_WorkerSignalsBeforeRun`), including a delivery
   that sends it to the backlog or arrives as it withdraws
   (`TestHandoff_BacklogWakeCarriesClaimedValue`,
   `TestHandoff_LateDeliveryReachesReceivedFn`); a hand-off call waits
   for the pacer once, spawn included, and holds no worker meanwhile
   (`TestExecutor_CallWaitsOnceHoldingNoWorker`).
2. A late canary service keeps the netpoll gate closed, and the canary
   re-arms.
3. An on-time service opens the gate and starts the notification chain;
   woken waiters pass; the chain stops when the gate closes; the next
   on-time service starts a new one.
4. A waiter that receives a notification late (its confirmation found the
   gate open) forwards it as a woken waiter does.
5. An establishing worker's spawn waits for the pacer, and starts no
   goroutine if an existing worker met the demand meanwhile
   (`TestExecutor_EstablishSpawnRechecksDemandAfterWaiting`).
6. A submit from a body waits in the pacer; afterwards, work whose permits
   are missing still rests at the pool.
7. The top level still blocks on executor availability.
8. With one processor, a goroutine that becomes runnable while the turn
   passes from waiter to waiter runs within a few turns
   (`TestBacklog_TurnChainLetsARunnableGoroutineRun`; without the wait
   1,000 turns pass first, 8 to 13 under the race detector).
9. With one processor, a burst of items whose workers wait for the pacer
   with an item in hand does not make a worker for each item
   (`TestPool_BurstWithOneProcessorDoesNotSpawnForEachItem`: 63 workers for
   2,000 items; without the paced successor spawn, 1,858).

Pin 8 is a test of the root package's `backlog`. Pin 9 is a test of `internal/execpool`. Pins 2–4 are black-box tests of `internal/pacer`; 1 and 5 are tests in
`internal/rdvq` and `internal/execpool` (execpool's through test hooks,
nil in production, because the pending starts' `sync.Pool` cannot be
controlled from a test). 6 and 7 are behavior the pacer does not change:
a body's submit reaches the pacer through `Executor.Accept` (pin 5's
path), and the existing suites cover the rest. The concurrency gates:
lint, `go test -short ./...`, the package suites under `-race` (root,
`rdvq`, `execpool`, `workq`, `pacer`), and a seeded `TestBySimulation -race`
batch run alone with a same-day control on the unmodified tree.

Measurement of the design as built: all unlimited cells against the tree,
the limited cells (the pacer now covers them and nothing has been measured
there), and an independent netpoll canary to measure netpoll health
directly with the pacer in place. daneel has intermittent episodes of
whole-process stalls of 16–85 ms at 88 processors that hit every variant,
including the tree (UNL20–UNL25); maximum latencies are compared only
within interleaved runs, and a cell whose arms differ by an outlier is
repeated.

## Follow-ups

- **Lag tolerance without a hardware-dependent constant.** Candidate:
  compare the netpoll canary's lag with the lag of a timer probe. Timers are
  checked on every scheduling pass, so a timer probe measures the
  scheduler's general responsiveness on this machine and at this load,
  without netpoll starvation; the gate would close when netpoll lags far
  beyond it. Caveats: the comparison rule could become a constant of its
  own; it adds a second probe; and when every processor is idle, the
  runtime rounds a sub-millisecond `netpoll` delay up to 1 ms
  (`runtime/netpoll_epoll.go`), so a timer probe reads up to 1 ms on an idle
  machine — harmless, since netpoll is not starved then, but the rule must
  not read it as starvation. Another candidate: a multiple of the canary's
  own recent lowest lag.
- **Context and deadline in every wait the pacer adds.** Extra select cases
  cost even when they never fire (every case's channel is locked; a shared
  cancellable context's `Done` channel is contended; a deadline needs a
  timer), and `context.Background()` hides that cost because its `Done`
  channel is nil. Measure with a shared cancellable context, per-producer
  contexts, and `TrySubmit` deadlines.
- **Permit backpressure for submits from bodies**, by suspending the body's
  permits across a blocking nested dispatch — the park bracket of
  `pot-at-park.md` already does this around the top-level blocking
  dispatch. The comment on `ctxMeta.ShouldBlock` says a blocking nested
  dispatch "would pin its permit"; that premise has not held since
  pot-at-park, and the check needs a new justification.
- **Contention on the wave's shared counters** (`omnipool.WeakRefCounter` on
  `waveImpl`, the wave's work and in-flight counters): the cause of the
  remaining 88-processor overload tails.
- **The cost of the one-processor turn wait on the skim path** (above).
- **Turns that admit nothing.** In the traced plan about nine turns in ten
  went to a party that found another member of its gate closed, gave the
  turn on and waited there: one notification and one switch for each, and no
  admission.
- **The permit ledger's walk at rest** (`ledger.unplaceByOrder`). A
  registration walks every party in the queue while nothing is in use, so in
  a chain of turns the cost of one pass grew with its position: about 0.3 ms
  more for each 100 passes in the race build.
- **The canary at 88 processors.** Arming it on each gate turn cost 4–5% of
  the unlimited-skim cells' throughput there and under 1% at 8; the
  hand-offs arm the same canary. Not traced.
- **Waits just over the bound with more than one processor**, without the
  race detector: about one gate seed in eight, sleep waits of 20 to 41 ms
  against a bound of 20 ms, with or without the turn wait. Not traced.
- **CPU-bound unlimited bodies longer than a time slice.** Start pacing
  waits for a start, not for a finish, and a preempted body has started: the
  tasks in flight grow with the body time (measured: one more for each 20 ms
  or so with one processor; throughput unchanged). The bench's `long`
  workload has not yet been run against the bounded dispatchers to see what
  that does to tail latency.
- **Terminology:** the noun is *notification*; "wake" and "settle" as nouns
  are to be removed from the glossary, the conservation document, and
  identifiers.
- **The daneel stall episodes**, watched separately.
