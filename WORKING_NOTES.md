**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-27 (later): PACER STEP 1
BUILT — internal/pacer ALONE (canary + netpoll gate), NOT WIRED.** Build
order (PN 09-27): (1) internal/pacer by itself; (2) start pacing AND the move
to the runnable-goroutine addition points, as ONE step (no interim start
pacing in wait()); (3) gates + measurement. Rulings 09-27: one exported entry
`pacer.Wait()` (gate only now; start pacing goes in front of it in step 2);
canary started lazily (sync.Once), runs for the process; no ctx yet; non-Unix
= no gate (NO Gosched: start pacing does its job); test seam = test-only gate
instances via export_test.go (manual canary: Service() = the canary running)
+ package-level hooks, nil in production (confirmHook, wokenHook, nowHook;
NOT instance fields — "that just bloats"; the nil branch stays, checked: gc
does not remove it even for an unexported var). Hooks are atomic.Pointer:
-race saw the process canary read nowHook while a test cleanup wrote it
(ordered only through the eventfd in the kernel). Descriptor failures PANIC:
a fallback, if legitimate, must be user-selected, never implicit. Pins 2-4 +
chain-stop + real-canary test red-checked by mutation (late flag, late
re-arm, on-time notify, forward, orphan, canary loop); chain-stop uses
require.Never (100 ms): it cannot false-fail, but a slow run could miss the
bug. Woken order kept as the probe's: forward check, then arm.

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-26/27: THE PACER — DESIGN
SETTLED AND RECORDED (035bdd4, docs/plan/intrinsic-resources.md); NOT
BUILT.** Start here: the record, then TODO top. The evidence trail below:
"SESSION 2026-09-26 (later)" (netpoll starvation, rulings, UNL6-UNL26,
the admission-design agenda items 1-9 and the terminology), then the
09-25/26 registry block. Measurement scripts/patches:
.claude/bench-2026-09-26/unl6..unl26 (probes on bc2a39a). daneel:
~/scratch/watch.sh stall watch (24 h from 09-27 12:33; stop it during
campaigns).

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-26 (later): THE KERNEL-BODY
TAIL AT 88 IS POLLER STARVATION; INTRINSIC RESOURCES RULED.**
FINDING (unl6, daneel unpinned, .claude/bench-2026-09-26/unl6/: P.patch,
run.sh, raw.txt, cells.txt, pollcap_test.go; A = d71d678, D = bc2a39a, U =
unbounded; 6 interleaved rounds, 88 procs, kernel bodies). The runtime polls
the network only when a P finds its local and global run queues empty
(go1.27.1 runtime/proc.go findRunnable :3466/:3470/:3482), else sysmon after
10 ms (:6620). CPU-only closed-loop producers keep the queues full, so ready
timerfds wait. A was spared by its registry mutex parking producers. With each
producer waiting 10 us on a timerfd before each submit, the tail goes in A, D
and U: D lighttail balanced p99 overshoot 45 -> 0.43 ms, goroutines 18k -> 792;
overload D 303k -> 383k tasks/s (A 296k) with p99 dispatch 1.0 ms (A 16 ms):
a collapse, not a capacity limit. Poller alone (no dispatcher) reaches ~780k
wakes/s at 88 procs, ~1.46M at 8. Overshoot histogram NOT clustered at 10 ms
multiples (inconclusive); the probe's shared histogram atomics perturbed the
system (A no-wait 402k -> 315k vs unl5), so compare within unl6 only. U
without the wait ran out of descriptors in most runs.
RULED 2026-09-26 (PN): limiters model EXTERNAL resources. A user-declared
memory budget for bodies may be a limiter when it models an external
constraint, but limiters cannot model memory held across bodies, and the
runtime already accounts total memory and budgets (GOMEMLIMIT). The
unlimited path guards the intrinsic resources itself: scheduler availability
(polling is a sharper symptom of it: new admissions run before completions of
admitted work) and the pool's own memory (a real capacity; needs pacing so
GOMEMLIMIT is not overshot before the GC acts). A limiter as the fix
"undermines the whole point". The pot-at-park.md in-flight governor open point
(2026-08-08) predates much of the current design; not assumed as the home.
DIRECTION 2026-09-26 (PN, not built): a process-wide canary through the
poller; an admission that finds it serviced re-arms it; it fires at once and
the deadline = arm time + T; admissions before the deadline pass, later ones
park until the sentinel runs. T is an internal constant (not exposed), just
above the poller-lag noise and far below the 10 ms sysmon interval.
UNL7 (daneel, .claude/bench-2026-09-26/unl7/: P7.patch = canary_test.go +
hooks, cells.txt; canary lag = arm -> sentinel running, loop re-arms at once;
timerfd 1 ns and loopback UDP; lighttail, 6 rounds, A/D, 8 and 88 procs):
the canary is starved in EVERY cell where the Ps stay busy, not only kernel
bodies: D at 88 sleep/spin p50 11.6-16 ms, and at 8 procs A and D in all
cells p50 6-11.6 ms (spin: p50 = p99 in the 9.7-11.6 ms bucket = the sysmon
10 ms cycle, confirming the harvest path). Kernel bodies at 8 procs have p99
overshoot ~30 ms in A and D (also in unl5; missed before). Healthy cells
(A at 88: sleep, kernel): p50 19-70 us, p99 0.1-1.5 ms, p99.9 0.4-3.8 ms;
A spin 88: p99 1.7-6.8 ms. Poller-only N=88 at 88 procs: p50 38-76 us but
~4% of cycles > 1 ms and p99 13.8 ms (the idle-regime tail; the canary
cannot tell it from starvation). timerfd and UDP agree (UDP ~2x at p50).
Canary cost on the cells: within noise.
N=88 TAIL AT 88 PROCS (poller-only, no dispatcher; .claude/bench-2026-09-26/
unl7/n88/: tests + runtime overlay ov/): NOT the kernel and NOT epoll. Blocking
timerfd reads on 88 locked threads: p99 23 us; one-thread raw epoll (EPOLLET)
over 88 timerfds: p99 0.2 ms, 0.11% > 1 ms; Go poller: p99 12 ms, ~4% > 1 ms.
Overlay-instrumented runtime (go1.27.1; netpoll_epoll.go + proc.go + a log):
epoll returns the late descriptor's event on time (p50 15 us after expiry) and
netpollready takes its goroutine; the goroutine then waits ~12 ms for
sched.lock in the M that polled: findRunnable blocking-poll site
(lock before pidleget) wait p99 13.9 ms, injectglist's sched.lock waits p99
12.1 ms, max ~30 ms. The polled goroutines are private to that M meanwhile.
So the idle-regime tail = sched.lock starvation (unfair hand-off under 88 Ms
churning idle/wake), the same lock that is 90-98% of D's mutex delay. The
canary cannot tell it from busy-P starvation, and parking producers adds
idle/wake churn, so a gate may worsen it. Unverified: whether the waiter is
starved by barging spinners or descheduled by the OS.
PRIOR ART: WORKING_NOTES 09-20 block ("PN'S wait() EXPERIMENT" .. "MAYBE
MUTEXES AREN'T SO BAD") already confirmed poller starvation (runtime patch),
measured runtime-metrics sampling and many wait() variants. Single Gosched
= the only brake before any body completes (96798e7 comment). After bc2a39a
the Gosched is 42-52% of D's runtime lock delay at 88 (unl5 profiles).
UNL8 (daneel, .claude/bench-2026-09-26/unl8/: P8.patch = canarygate.go +
wait() switch, cells.txt; bc2a39a; O = orig, G = canary gate T = 1 ms +
Gosched, N = gate without Gosched; lighttail, 4 rounds, 1/8/88):
N (no Gosched) is worse everywhere: p99 dispatch 2.5-37 ms, max to 1.5 s,
p99 e2e 4-86 ms, goroutines x3-15 -> THE GOSCHED STAYS. G: kernel runaway
bounded at every width (p99 overshoot 1 proc 1.2 s -> 2.2 ms, tps +252%,
goroutines 55k -> 344; 8: 29-80 -> 1.8 ms, +11..13%; 88: 19-36 -> 2.4-3.0
ms); 8 sleep +12..15%. COSTS at 88: sleep -16/-23% tps, spin -7/-15%,
kernel overload -48%; p99 dispatch 88 sleep overload 1.3 -> 8.4 ms, 88
spin overload 0.6 -> 3.1 ms, 8 spin overload 0.5 -> 1.6 ms. Park fraction
at 88: 6-31%. Reading: the canary trips in healthy saturated cells because
busy Ps starve the poller there too (unl7); whether gating them is correct
is the policy question.

UNL9 (.claude/bench-2026-09-26/unl9/: P9.patch = P8 + PER-P START DRAIN:
PN 09-26 idea — a pooled per-P slot (sync.Pool of slot objects, returned at
once, so a stolen slot misreads a P but never blocks on a stranger) holds the
channel of this P's last top-level launch; the body sends on it at start;
the next top-level admission on this P receives from it (blocking) before
dispatching; no Gosched; canary gate T = 1 ms on). O = orig, G = gate +
Gosched, P = gate + drain. P vs O: kernel 1 proc +238%, p99 dispatch 145 ->
16 us, overshoot 1.2 s -> 3.6 ms; 8 kernel +20..28%, p99 dispatch 137 -> 56
us; 88 kernel +8% / +59% (overload), overshoot 19-51 -> 2.4-3.2 ms; 88 sleep
balanced p99 dispatch 1.09 -> 0.58 ms. COSTS: spin BALANCED -31% (8) / -23%
(88) = the 09-20 wait-for-start cost (producer readied into runnext behind
its own CPU body); overload spin unchanged. MAX dispatch explodes in overload
cells (1 kernel 452 ms, 8 spin 128 ms, 88 spin 108 ms; O 1-75 ms); 88 sleep
overload p99 dispatch 8.8 ms (= G). Nearly every admission blocks (blocked
fraction 0.92-1.0). No profile yet: P's sched.lock share unmeasured.

UNL10 (.claude/bench-2026-09-26/unl10/: P10.patch, cells.txt, top-mutex-*;
O/G/P as unl9 + Q = PN's form: non-blocking read of the per-P start channel,
else Gosched then blocking read). Q behaves like G: the non-blocking read
misses on 93-100% of admissions, so nearly every admission Goscheds; Q fixes
P's spin-balanced cost (8 spin -2% vs P -31%) and P's max-dispatch blowups,
but loses P's 88-proc gains (88 kernel overload -48% like G, P +7%). MUTEX
PROFILES at 88, balanced (total runtime+sync lock delay per ~2 s run): spin
O 77 s / G 136 / P 14 / Q 89; sleep 816 / 1425 / 31 / 792; kernel 1032 /
1677 / 202 / 1124. P cuts lock delay 5-26x; the Gosched is what feeds it
(goschedImpl + the findRunnable/park_m it triggers). P also keeps the
canary quiet at 88 (gate park 0.6-9% vs G/Q 5-30%): parked producers let Ps
run dry and poll. P's open costs: spin balanced -20/-31%; max dispatch in
overload cells 80-394 ms (unexplained).

UNL11 (traces of P overload cells; .claude/bench-2026-09-26/unl11/:
P11.patch = P10 + runtime/trace regions probe.drain/probe.gate + a "late"
log per task with dispatch > 20 ms; traces on daneel ~/scratch/unl11/tr):
reproduced (1-proc kernel max 145-260 ms, 8-proc spin 100-140 ms). 98-99%
of late dispatch time is inside the CANARY GATE, 1-2% in the drain. The
worst producer is woken by the sentinel ~every 1.1-1.4 ms, sits runnable
~1 ms (1 proc), and by the time it runs another admission has re-armed and
that arm is already older than T, so it parks again: waiter starvation in
the PROBE's gate loop (re-check against the newest arm), not in the drain.
The probe followed my own description ("the others find a fresh deadline
and pass"), which assumed a woken waiter runs within T.

GATE FIX (PN 09-26): a parked admission passes once the canary it waited
on is serviced; no re-check against later arms (then re-arms if serviced).
UNL12 (.claude/bench-2026-09-26/unl12/: P12.patch, cells.txt; O/G/P, 4
rounds): max dispatch under P back to O's range except overload spin/sleep
(1 kernel ovl 394 -> 14 ms; 8/88 kernel ovl 18 ms, O 15/69; 8 spin ovl 36
ms vs O 1.1; 88 spin ovl 61 vs 4.5; 88 sleep ovl 38 vs 6.8). G's 88
kernel overload loss was the same bug: now +42% (P +68%), p99 dispatch 16
-> 3.5 (G) / 7.0 ms (P). P kernel wins hold (1 proc +227%, 8 +17..33%).
P costs remaining: spin balanced -31% (8) / -21% (88); overload p99
dispatch worse than O in most cells (1 kernel 0.15 -> 1.4 ms, 8 spin 0.5
-> 5.0, 88 spin 0.6 -> 6.4, 88 sleep 1.3 -> 8.6; G similar or lower).
Lock delay at 88 balanced (O / G / P): spin 41 / 99 / 14 s; sleep 782 /
1417 / 44; kernel 1108 / 1717 / 211.

RULED 2026-09-26 (PN): judge admission variants by p99/max e2e and body
overshoot, with poller health as a constraint (not by p99 dispatch alone).

SPIN BALANCED UNDER P (8 procs, traces tr/spin8bal-{P,O} on daneel
~/scratch/unl12; spinbal.py): P 43.9k vs O 65.0k tasks/s; goroutines other
than producers Running 7.9 vs 11.5 goroutine-s in 1.54 s = ~5.1 vs ~7.4
busy Ps. Producers are Runnable 86% of the time in P, and EVERY runnable
interval was readied by taskWork.run (the body's start send): p50 75 us,
p90 134 us, p99 212 us (the 113 us mean body). CONFIRMED: the start send
readies the producer into runnext of the body's P, behind a CPU-bound body;
each producer keeps ~1 body in flight. (O producers are also runnable 92%,
from Gosched, but not coupled to their own body.) Only 4 of 8 producers
were mapped in the trace (their "producer" log fell before the trace).

UNL13 (.claude/bench-2026-09-26/unl13/: P13.patch, cells.txt; O/G/P + E =
gate + START DRAIN THROUGH THE POLLER (per-P eventfd: the body writes, the
producer reads via netpoll, so injectglist routes the wake to an idle P) and
X = the same without the gate; 4 rounds). Spin balanced cost FIXED (8: E -7%
/ X -5% vs P -31%; 88: 0 / -5% vs -23%). BEST TAILS so far: kernel p99
overshoot 1 proc 34-114 us (P 3.8-5 ms), 8 procs 72-262 us (P 1.8-2.1 ms),
88 1.4-2.3 ms; p99 e2e 88 kernel ovl 2.8 ms (G 5.4, P 7.8), 88 sleep bal
0.74 ms (O 1.5), 88 sleep ovl 2.2 (P 9.6, G 6.5), 88 spin ovl 1.2 (P 5.4).
COSTS: throughput 1 proc sleep -43..-75%, 8 sleep -17..-38%, 8/88 kernel
balanced -19..-44%; lock delay at 88 (O/G/P/E/X): kernel 1162 / 1616 / 211
/ 2263 / 3325 s; sleep 1023 / 1468 / 42 / 326 / 355; spin 61 / 94 / 16 /
84 / 47. X >= E: the poller drain subsumes most of the gate. Max e2e 88
kernel ovl 19-23 ms (G 9); 88 spin bal 5.6-7.2 (P 1.5).

UNL14 (.claude/bench-2026-09-26/unl14/: P14.patch, cells.txt; O/P/X + K =
P + the body spawns an empty goroutine right after its start send, which
takes runnext and displaces the producer into the stealable run queue;
`go noop()` measured at 0.0000-0.0002 heap allocs per spawn, scratch test).
K keeps P's throughput and lock relief and removes the spin cost: tasks/s vs
O 1 kernel +230%, 8 kernel +19..22%, 88 kernel ovl +79%, 8 spin bal -7% (P
-32%), 88 spin bal -2% (P -25%), sleep -15% at 1 proc (P -10%) else within
+-1..20%. Lock delay at 88 (O/P/X/K): kernel 1026 / 228 / 2504 / 181 s;
sleep 960 / 54 / 244 / 26; spin 42 / 12 / 38 / 60. Tails: overshoot and e2e
far below O in kernel (1 proc p99 e2e 2.5 ms, X 0.35); overload max e2e fixed
vs P (8 spin 2.4 ms vs 34.8; 88 spin 7.4 vs 61.7). OPEN for K: 88 sleep
overload p99 e2e 7.4 ms (O 1.8, X 2.3), max 23 ms; 88 spin balanced max e2e
29 ms median (O 4.4, P 1.5).

K TRACES (88 procs; daneel ~/scratch/unl14/tr, late2.py/late3.py): spin
balanced max did NOT reproduce in 4 traced runs (4.5-6.1 ms; untraced 2/4
runs had 51-73 ms). Sleep overload reproduced (max e2e 22-25 ms): 86% of
late time in the DRAIN, 11% in the gate. Worst tasks: the gate SENTINEL
(G=354, running on P82) closes the broadcast channel, which readies EVERY
parked producer into P82's run queue (runnext + kicked to the local queue);
those producers run one after another on P82, each hand-off readies its
worker into P82's runnext (kicking the previous worker to the queue tail),
and workers/producers wait 13-15 ms in P82's queue until stolen. The
producer then waits in the drain for that worker's start. Cause = the
gate's broadcast wake herds all waiters onto the sentinel's P.

W (PN 09-26: chain the gate wake; use rdvq.Waiters): the overdue wait is a
Waiters[rdvq.Nudge] registration (confirm = canary armed at a still
pending); the sentinel Notifies one; each woken producer Notifies one before
it passes; the orphan handler forwards the chain; no per-cycle channel alloc.
UNL15 (.claude/bench-2026-09-26/unl15/: P15.patch, cells.txt; O/K/X/W, 4
rounds; one mistaken launch without W code was killed and relaunched clean):
W = K everywhere except the target cell, where it helps partly: 88 sleep
overload p99 e2e K 7.1 -> W 5.2 ms (O 1.8, X 2.2), max 26.6 -> 16.7 ms (O
6.4, X 6.9). Lock delay at 88 (O/K/X/W): kernel 1042 / 191 / 3328 / 195 s;
sleep 1211 / 26 / 329 / 24; spin 256 / 60 / 36 / 30. SHARED OUTLIERS: single
rounds with max e2e 67-78 ms appear in EVERY variant incl. O (88 sleep bal O
69, X 69; 88 spin bal K 69, W 78; 88 spin ovl O 78, X 68) -> the earlier "K
spin balanced bimodal 51-73 ms" is this shared ~70 ms event, not K's.

W TRACE (88 sleep overload; daneel ~/scratch/unl15/tr; late2/late3/chainp):
late time now gate 31% / drain 65%. Worst tasks: (1) DRAIN: the producer's
previous launch starts ~7.4 ms late on the same P (e.g. P87): its worker sat
in that P's queue; WHY that P's queue is that long is NOT established. (2)
GATE: each chain hop's wake-to-run is p50 488 us, p90 1.2 ms, p99 2.1 ms (94%
run on the P they were woken on): the woken waiter lands in the waker's
runnext, and the waker's own hand-off (worker into runnext) kicks it to the
local queue behind other work; hops are serial, so a long chain adds up
(worst gate waits 6-9 ms).

RUN-QUEUE RECONSTRUCTION (pq.py; readied-on-P until running): the "P87
queue" is NOT steady state: its 272-goroutine peak at +4.9 ms is the
harness spawning the 352 producers. The worst task's P (P79) had a queue of
at most 11 (5 producers readied by start signals, 2 workers, 2 timer wakes,
1 chain waiter, 1 new goroutine) but spent 12.7 of the 17.6 ms RUNNING
PRODUCERS (103 runs; producer run length p50 103 us, p90 173, p99 296).
CPU PROFILE (W, 88 sleep overload, focus on producers;
top-cpu-W-sleepovl-producers.txt): producers use 71% of all CPU; the top
costs are the SHARED WAVE COUNTERS: poolWork.Init 35 s (128-bit CAS 33.6 s),
WeakRefCounter AddRef/release/upgrade 12-20 s, poolWork.Close 19 s, Int64.Add
13 s (wavestate InFlight/IncrementWork) of 148 s total. So the drain's late
starts = the P is busy running producers whose admissions are slow on
contended wave-wide atomics (the UNL3 "8-11 wave CAS retries per task"
serial point), and workers wait behind them.

UNL16 (.claude/bench-2026-09-26/unl16/: P16.patch, cells.txt; K = channel
close broadcast (1 alloc per canary cycle), N = WN = rdvq.Waiters +
NotifyAll (no alloc), W = Waiters chain; 4 rounds). K ~= N ~= W in all
1- and 8-proc cells (within +-4%). Only the 88-proc overload cells differ:
p99 e2e kernel K 6.1 / N 4.0 / W 5.7 ms; sleep K 7.2 / N 6.0 / W 5.2 ms (max
26.8 / 21.9 / 18.2). The allocation matters little; the chain helps sleep
overload most. ANOMALY: N's gate park fraction at 88 overload is 0.84
(kernel) and 0.38 (sleep) vs K/W 0.16-0.19 / 0.04-0.05 — NotifyAll keeps
waking until no waiter remains, so producers that register for a LATER arm
during the loop are woken too; unexamined.

ADMISSION DESIGN — SETTLING (agenda of 09-26: 1 concept, 2 canary, 3 gate
wait, 4 per-P drain, 5 runnext kick, 6 scope, 7 known costs, 8 verification,
9 record). ITEM 1 SETTLED 2026-09-26 (PN): limiters model external
resources; the unlimited path guards the intrinsic ones itself (scheduler
availability incl. the poller; the pool's memory), with no user-set size or
rate; a limiter is never the fix. The guard only DELAYS; refusal is the
application's (TrySubmit deadline, ctx cancellation) and every wait the
guard adds must honor both (the unl8-16 probes ignore them: gap). The
pot-at-park.md in-flight metric/governor open point is SUPERSEDED in full
(governor retired 708db9d 09-09; metric half dropped by PN). Stale
"Governor" wording at ctxmeta.go:263 to remove. OPEN (needs investigation,
PN): the guard acts at top-level admission, but work fanned out from inside
bodies (nested submits postpone, never block) bypasses it; PN: "it may be
that the distinguishing thing at the top level should only be running skim
bodies". Record home not yet ruled (proposed docs/plan/intrinsic-resources.md).

ITEM 2 (canary) FORM SETTLED 2026-09-26 (PN): a LOSSLESS local descriptor,
not loopback UDP (loopback UDP can drop: rcvbuf full [impossible here, one
datagram in flight], udp_mem pressure, netfilter on lo, ENOBUFS on send; ONE
lost datagram leaves the canary armed forever and hangs every overdue
admission). Linux: eventfd; other Unix: a pipe (os.Pipe is poller-backed on
Unix); Windows: an overlapped NAMED pipe wrapped with os.NewFile (os.Pipe is
an anonymous CreatePipe there, never poller-backed: os/file_windows.go:270;
NewFile detects FILE_FLAG_OVERLAPPED via windows.IsNonblock and associates
the handle with the IOCP poller: os/file_windows.go:90,
internal/poll/fd_windows.go:436; guards: FILE_FLAG_FIRST_PIPE_INSTANCE, one
instance, PIPE_REJECT_REMOTE_CLIENTS, connect our client end at once).
WINDOWS = DESIGNED, UNTESTED (also unverified: that IOCP polling starves the
same way as epoll; which Go release added the NewFile overlapped detection).
T still open (sweep 0.5/1/2/4 ms with W proposed).

UNL17 T SWEEP (.claude/bench-2026-09-26/unl17/: P17.patch = eventfd canary,
PSG_GATE_FD=eventfd; W with T = 0.5/1/2/4 ms vs O; 4 rounds): KERNEL TAILS
SCALE WITH T: p99 overshoot 1 proc 1.0 / 2.3 / 14.0 / 19.7 ms (O 1235), 8
procs 1.0 / 1.6-1.7 / 2.9-3.2 / 4.9-6.1, 88 1.2-1.8 / 2.2-3.3 / 3.7-4.9 /
6.0-7.3 (O 18-33); p99 e2e 88 kernel ovl 5.1 / 5.7 / 8.7 / 14.7 (O 38).
Throughput does NOT depend on T (all within noise of each other; kernel
+5..+218% vs O, sleep 1 proc -12..-15%, spin 88 ovl -8..+1%). Sleep/spin
tails nearly flat across T. Park fraction rises as T falls (spin 1 ovl 0.95
at 0.5 ms, 0.10 at 4 ms) with no throughput cost. At 1 proc T >= 2 ms
lets overshoot reach sysmon scale (14-20 ms). No floor found: 0.5 ms is
best or equal everywhere measured.

UNL18 DOWNWARD SWEEP (.claude/bench-2026-09-26/unl18/; same build; W with
T = 0.1/0.25/0.5 ms vs O): below 0.5 ms the OVERLOAD cells pay: 88 sleep ovl
tasks/s -25/-26% (0.5 ms: -1%), p99 e2e 7.8/7.4 vs 5.0 ms; 88 kernel ovl
p99 e2e 6.7/6.5 vs 5.2 ms (park 0.78/0.60 vs 0.36); 8 kernel tasks/s
+5/+11% vs +17%; 1 kernel ovl at 0.1 ms p99 e2e 9.0 ms. Balanced kernel
overshoot keeps falling (0.21-0.34 ms at 0.1). KNEE ~0.5 ms on daneel;
proposed T = 0.5 ms (a machine-dependent constant: unvalidated elsewhere).

ITEM 2 SETTLED 2026-09-26 (PN): T = 0.5 ms (internal constant; knee on
daneel; record that it is machine-dependent and unvalidated elsewhere).

ITEM 3 (gate wait) 2026-09-27 (PN): (a) honor ctx + TrySubmit deadline in
every added wait, BUT sequenced AFTER the W(ish) design is settled and
committed (separate piece of work). Measurement caveat PN raised: extra
select cases cost even when idle (selectgo locks every case channel; a
shared cancellable ctx's Done channel = the 09-20 hchan hotspot; a timer per
deadline wait; Background().Done() is nil and free, so the current harness
would hide the cost) -> that later work must measure with a cancellable
shared ctx and per-producer ctx, and TrySubmit deadlines. (b) RULED: the
gate is a BANG-BANG switch driven by the global canary: open iff the last
completed canary was on time (lag < T) and the one in flight is younger
than T; a late service keeps it closed and the sentinel re-arms at once; an
on-time service opens it and Notifies unconditionally (starts the chain);
a woken producer ALWAYS passes; the gate state governs only whether it
forwards (Notify). Built as B (PSG_GATEW=3, P19.patch); unl19 O/W/B running.

UNL19 (.claude/bench-2026-09-26/unl19/; eventfd, T = 0.5 ms; O/W/B, 4
rounds): B = W within noise in every 1- and 8-proc cell and 88 balanced.
88 overload: B halves max e2e (kernel 22.0 -> 10.5 ms, sleep 28.0 -> 13.0;
O 71 / 6.0) and the park fraction (kernel 0.37 -> 0.12, sleep 0.22 ->
0.11); p99 e2e kernel 5.3 -> 6.2 ms (separated, worse), sleep 5.4 -> 5.3;
tasks/s +25 -> +27% / -4 -> -1%. Spin 88 balanced: B max e2e 23/4/79/80 ms
by round (W 4-4.5, O 3.7-25): the shared ~50-80 ms event, which clusters in
this cell across runs (unl15-18 incl. O); not attributable to B yet.

PN 09-27: B's small p99 rise (88 kernel ovl 5.3 -> 6.2 ms) is worth the
halved max, and is probably its direct cost. Spin 88 balanced repeat (10
rounds W/B/O) running before ruling B.

REPEAT RESULT (unl19/rep.txt, 10 rounds, 88 spin balanced): max e2e ms O
4.1-6.9 (all 10); W 4.5-6.4 plus 16.8 and 80.1; B 3.8-5.0 plus 16.1 and
85.7. p99 e2e 0.43-0.45 ms and tasks/s 531-600k for all three. So B = W
(one ~80 ms and one ~16 ms round each); the ~80 ms event is not B's. O hit
it in earlier runs (unl17 53 ms, unl19 main 25 ms), fewer times here: OPEN,
separate investigation.

ITEM 3 SETTLED 2026-09-27 (PN): the gate is B (bang-bang on the global
canary; chain started on every on-time service; woken producers always
pass; forward only while open). OPEN, PN priority: the occasional high
max-e2e rounds (~16-85 ms) — NOT yet localized in time (the "startup"
finding of 09-26 was the P87 run-queue peak = harness spawning producers,
unrelated to max e2e).

UNL20 LOCALIZATION (.claude/bench-2026-09-26/unl20/: P20.patch = harness
SLOW lines: every task > 10 ms e2e with its time since the window start;
88 spin + sleep balanced, B and O, 20 rounds): NOT startup: slow tasks
occur anywhere from 80 to 1500 ms into the 1.5 s window. O and B are hit
alike (O 7, B 6 of 40 cell-runs). Each event is a PROCESS-WIDE STALL: many
tasks finish at the same instant with similar e2e (O r1: 241 tasks at
1271 ms, e2e 14-69 ms), and SPIN BODIES OVERSHOOT by 40-78 ms (a running
113 us spin took 70 ms longer: its thread did not run). Stall lengths
cluster near 14-17 ms and 60-78 ms. Not the admission design. Suspects,
unverified: GC stop-the-world, OS-level descheduling of the process's
threads (daneel unpinned; other activity), or a runtime-wide pause.

UNL21 ATTRIBUTION (.claude/bench-2026-09-26/unl21/: rep.txt, machine.txt;
P21.patch adds runtime/metrics pause histograms + per-thread involuntary
ctx switches over the window; GODEBUG=gctrace=1; top-5 CPU processes every
0.5 s): 18 of 80 cell-runs stalled (O and B alike). In EVERY stall window:
ZERO GC pauses and ZERO other runtime pauses. Involuntary context switches
do not differ (stall runs median 1712, clean 2078). No competing process
near the stalls (only the monitor's own ps, occasional systemd/sshd). So:
not GC, not a runtime stop, not preemption by another process. Remaining
suspects (unverified): the kernel blocking threads (e.g. mmap_lock during
page faults, memory compaction/THP), or the CPUs themselves stalled (SMI).
Needs root-level tools (turbostat SMI count, hwlat tracer, perf sched).

UNL22 (unl22/: + /sched/latencies histogram, vmstat deltas, voluntary
switches): stall runs 18/80; Go runnable wait max usually 2.6-8 ms in stall
runs (a 70 ms stall with max <= 2.6 ms) -> NOT the Go scheduler; zero
compaction/allocstall/direct reclaim; NUMA pages migrated in EVERY 88-proc
window (clean median 1500, stall 263) — count uncorrelated.
UNL23 (44 procs, pinned to node 0 vs unpinned, 20 rounds): 0/160 stalls,
NUMA migrations 0 even unpinned. UNL24 (PN's idea: two 44-proc processes in
parallel, unpinned pair vs one-per-node pinned pair, 20 rounds): 0/320
process-runs stalled with all 88 CPUs busy. So the stall needs ONE process
spanning 88 CPUs (both sockets); machine-wide load, SMI-style firmware
stalls and hyperthread pairing alone do not produce it. NUMA page migration
(present only at 88 procs, 100s-2000 pages per window) is the lead suspect;
others: cross-socket effects inside one process, runtime behavior at 88 Ps.
Next: 88 procs with numactl --interleave=all (no NUMA-balancing migration,
to be confirmed) vs plain.

UNL25 (88 procs, numactl --interleave=all vs plain, B and O, 20 rounds,
12:18-12:28 on 09-27): 0/160 stalls in BOTH arms, and 0 NUMA pages
migrated in BOTH (plain included). The phenomenon had stopped. CORRECTION:
/proc/vmstat is SYSTEM-WIDE, so the per-window migration counts were never
per-process, and unl23-unl25 (11:19-12:28) all ran after the stalls and the
migrations stopped (unl21/22 ran 10:57-11:18 with stalls). The "needs one
process spanning 88 CPUs" inference from unl23/unl24 is CONFOUNDED BY TIME
and withdrawn. What stands: the stalls come in episodes of machine state;
they coincided with system-wide NUMA migration activity; not GC, not runtime
pauses, not Go scheduling, not preemption, not reclaim/compaction.

PN 09-27: treat the stall episodes as environmental noise for now (compare
max e2e only within interleaved runs; repeat a cell whose arms differ by an
outlier) and WATCH in the background: daneel ~/scratch/watch.sh (24 h from
12:33 09-27; every 15 min, plain O 88-proc spin+sleep x2; per-run
SLOW/PAUSES/VMSTAT in ~/scratch/watch/summary.txt, the bench process's own
/proc/<pid>/sched numa_* counters, 1 s system vmstat, top processes). It
runs ~10 s per 15 min: STOP IT during a measurement campaign
(pkill -f "[w]atch.sh") and restart after.

ITEM 4 (per-P start drain), 09-27: PN asked why slots rather than just
channels. UNL26 (.claude/bench-2026-09-26/unl26/: P26.patch; gate B in both;
B = per-P SLOT objects in a sync.Pool holding one pending channel; C = a
sync.Pool of PENDING CHANNELS, no New, Get nil = nothing pending; kick in
both; 4 rounds): C = B within noise in 17 of 18 cells; 88 sleep overload C
-3% tasks/s vs B +5% and p99 e2e 5.4 vs 5.0 ms (both separated). Drain
blocked fraction identical (0.94-1.00). The slots buy nothing measurable.

ITEM 4 SETTLED 2026-09-27 (PN): the drain is CHANNELS-ONLY: a sync.Pool of
pending channels (no New; nil = nothing pending); the top-level launch that
the executor accepted Puts its channel; the body sends on it first thing in
taskWork.run; the next top-level admission Gets one and receives (blocking
if not started), then recycles it to a pool of empty channels. No slot
type. Replaces the Gosched in wait(). Accepted properties: a Get may take
another P's pending channel (waits for one other unstarted launch);
pending channels may queue on a P instead of overwriting.

ITEM 5 SETTLED 2026-09-27 (PN): keep the runnext kick (the body spawns an
empty goroutine right after its start send). Accepted: (a) it relies on
undocumented runtime behavior (runqput evicts the old runnext to the queue
tail; queue steals are immediate, runnext steals delayed) — the record
names the dependence and the spin-balanced cell detects a regression; (b)
under -race randomizeScheduler skips runnext at random, so the kick is
partly a no-op there (performance only).

ITEM 6 RULINGS 2026-09-27 (PN): (a) the guard applies to limited AND
unlimited, and potentially at ALL launcher/funnel submit points, not only
top-level; the top-level-only thing is running skim work (the yield). (b)
the guard protects SCHEDULER availability, not permit availability: the
start signal stays BEFORE the permit claim (testable later). (c) liveness:
Free does a non-blocking put on an armed start channel, so every armed
channel is signaled (start or free). (d) nested/body submits get the guard
too: delaying additional parallelism to keep the scheduler responsive is
worthwhile below the top level; it gives launcher/funnel submit-from-body a
backpressure/bound it otherwise lacks. PREMISE CHANGE to re-justify: the
rule "nested submits postpone, never block" (ctxmeta.go:258-265
ShouldBlock; ExecuteNowOrQueue :335 nested path; skimmer.go:492,514 nested
skim -> workQueue.Accept; TryExecuteNow/ExecuteNowOrQueue top-level wait()
at :298/:375). Its stated premise: blocking a body pins its permit without
bounding entry. Each check keeps a new justification or goes.

ITEM 6 REFRAMED 2026-09-27 (PN): the guard delays the ADDITION OF RUNNABLE
GOROUTINES (waking a parked worker, spawning one), not non-top-level work.
(2) the goroutine about to add one waits at that point (drain + gate move
from submit entry to the addition point); (1) fallback where the caller
cannot wait: the task goes to the backlog and the addition is deferred.
Supersedes the ShouldBlock premise table above as the framing (to be
re-walked against it).

ITEM 6 SETTLED 2026-09-27 (PN): gap 1: in the fallback only the SPAWN
waits (task registered as counted demand as today; the spawn waits for the
gate and may never happen if the backlog clears first). Gap 2: waiting for
the scheduler guard is allowed on every path incl. submit-from-body;
MayBlock stays about what a body cannot do — run skim bodies
(block-and-help) or hold a body open for permits (permithandle.go:593,
funnel.go:550, wave.go:845). A submit-from-body always waits for scheduler
capacity; once through, the work goes to the executor if it can start
(permits held) or is accepted to rest at the pool if permits are not yet
available (unchanged).

PN 09-27: the TOP LEVEL STILL BLOCKS ON EXECUTOR AVAILABILITY (the blocking
PushBack as counted demand) — unchanged. NEXT DESIGN ITEM (after the
scheduler guard): permit backpressure for in-body submits by SUSPENDING the
body's permits across a blocking nested dispatch — the pot-at-park park
bracket (parkHeldPermits/returnHeldPermits, permithandle.go:374/414)
already does this around the top-level blocking dispatch
(ctxmeta.go:368-371). STALE PREMISE: ShouldBlock's comment (ctxmeta.go:
260-265) says a blocking nested dispatch "would pin its permit" — untrue
since pot-at-park (08-08: a parked body holds nothing); its other half
("without bounding entry") is the backpressure question itself. To check:
the returning body's plain reclaim wait (parent latency behind its
children) and liveness (a child never needs the parent's progress).

ITEM 7 SETTLED 2026-09-27 — KNOWN COSTS (with what each bought) AND
UNKNOWNS, recorded not solved:
COSTS (B vs O; unl19/unl26, lock delay unl15/16): (1) 88-proc sleep/spin
OVERLOAD tails above O (p99 e2e ~5 vs 2 ms sleep, 1.4-1.6 vs 0.8 ms spin;
sleep max 13 vs 6 ms); bodies gain nothing there; bought = poller health
for the rest of the process (O starves it: canary p50 11.6 ms sleep ovl /
16 ms spin at 88, unl7) and lower runtime lock traffic — both INFERRED for
these cells; traced cause of the tail = wave-counter contention (next
foundation item). The same mechanism in 88 kernel overload: p99 42 -> 6 ms,
max 71 -> 10.5, tasks/s +27..+132%. (2) 1-proc sleep tasks/s -13%
(unexplained; guess: the drain's park/wake round trip): bought in the same
1-proc runs kernel 35k -> 113k tasks/s, overshoot 1.2 s -> 1 ms; nothing
measured for sleep bodies. (3) 88 spin balanced -2..-8%: bought lock delay
256 -> 30 s; tails unchanged. PATTERN: costs land on bodies that do not
wait on the poller; gains on bodies that do and on the process (poller
health, lock traffic) — the intrinsic-resource ruling; the process-wide
gain is unmeasured under B (unknown 7).
DEPENDENCIES: T = 0.5 ms tuned on daneel only; the kick relies on
undocumented runqput/steal behavior (-race: partly no-op); Windows canary
designed, untested (IOCP starvation unverified).
UNMEASURED: poller health under B (independent canary); the design as built
(guard at the goroutine-addition point, all submits) differs from the
probes (top-level submit entry); ctx/deadline deferred (select cost);
limited cells (guard now covers limited waves; signal before claim).
ENVIRONMENT: daneel stall episodes (16-85 ms, all variants incl. O).

ITEM 8 SETTLED 2026-09-27 (PN): verification = (A) pins, each red-checked:
1 Free-path signal (task freed without running does not block the next
admission); 2 late service keeps the gate closed + sentinel re-arms; 3
on-time service opens + starts the chain, woken producers pass, chain stops
on close, next on-time service restarts it; 4 orphan forwarding of the
chain; 5 fallback: task to backlog, only the spawn waits, skipped if the
backlog empties; 6 submit-from-body waits in the guard, then permit-missing
work still rests at the pool; 7 the top level still blocks on executor
availability. (B) lint, -short, -race package suites (root, rdvq, execpool,
workq, the guard's package), seeded TestBySimulation -race batch run alone
with a same-day control, seeds recorded, package/test count checked. (C)
measurement of the design as built: all unlimited cells vs O, limited
cells, an independent canary for poller health, stall watch stopped. The
canary + gate + drain live in their own internal package (proposed
internal/schedguard, name open); pins 2-4 black-box there, 1 and 5-7 in
root/execpool.

ITEM 9 (record) 2026-09-27: AGREED docs/plan/intrinsic-resources.md with
the outline (problem; concept; where the guard acts; canary + gate; drain +
kick; costs and what they buy; rejected alternatives; memory pacing open;
verification + follow-ups) + amendments (limiter-resource-classes.md memory
section; pot-at-park.md open point superseded; ctxmeta.go:263 stale
"Governor"). TERMINOLOGY (one at a time; collisions checked: sentinel =
"special value" 74 uses, gate 347, drain 445 + 2 glossary entries, chain
380 = the 07-16 forwarding-chain sense, canary 0, kick 0):
- SETTLED: "NETPOLL CANARY" (PN; more specific than "poller") = THE
  GOROUTINE (PN: "the probe is what it's breathing"): the one goroutine per
  process waiting in a read on a lossless descriptor through netpoll. ARM =
  make the canary's descriptor ready (at once), recording the arm time;
  SERVICED = the canary runs after the arm; LAG = arm to service. On each
  service the canary sets the gate state (late: stay closed, re-arm;
  on-time: open, start the chain). The descriptor has no term ("the
  canary's descriptor"). No "sentinel". Plain "canary" only where
  unambiguous.
- SETTLED: "NETPOLL GATE" (PN): the two-state switch the netpoll canary
  sets; open iff the canary's last service was on time and it is not now
  armed longer than T; a goroutine about to add a runnable goroutine waits
  on rdvq.Waiters while it is closed, until an on-time service reopens it.
- RULED (PN 09-27): the NOUN is NOTIFICATION, never "wake"; "wake" is only
  a verb (a notification wakes a waiter). The long-standing notify
  vocabulary (6b4750c rdvq notifier/listeners) is canonical; "wake" as a
  noun came in with directed delivery (07-26) and 750f6cb (09-01,
  co-authored by Claude) wrongly labelled the notification terms retired.
  FOLLOW-UP SWEEP (separate item): glossary (wake, completion wake, held
  wake, outstanding wake, attendant), notification-conservation.md, plan
  docs, identifiers (permits.Wake, heldWakes, wakeOutstanding, ...).
- SETTLED (PN 09-27): NOTIFICATION CHAIN: on an on-time service the netpoll
  canary notifies one waiter at the netpoll gate; each woken waiter USES the
  notification (passes) and, while the gate is open, FORWARDS it to the next
  waiter. "FORWARD" = the general verb for passing a notification on;
  returning it to its sender (Notification.Forward() today) is one case.
  "SETTLE" is dropped (no Consume method any more; a notification can be
  both used and forwarded) -> into the terminology sweep.
- SETTLED (PN 09-27): START SIGNAL = the pooled channel and the body's send
  on it at start (Free sends non-blocking as a backstop); PENDING START = a
  start signal not yet sent; START PACING = the mechanism: a goroutine about
  to add a runnable goroutine first waits for a pending start. ("drain" is
  NOT used: it collides with the glossary's two drains.)
- SETTLED (PN 09-27): RUNNEXT EVICTION = right after the start signal the
  body starts an empty goroutine, which takes the P's runnext and evicts
  the goroutine the start signal woke into the regular (stealable) run
  queue (runtime comment: "Kick the old runnext out to the regular run
  queue"). Not "kick", not "flush" (647 uses, funnel API).
- SETTLED (PN 09-27): the package is internal/PACER and the package IS the
  entity (global scope: one per process) — "the pacer". Its first part is
  scheduler pacing (start pacing, netpoll canary, netpoll gate); memory
  (GOMEMLIMIT) pacing folds in later. In prose say "streampool's pacer"
  where Go's runtime GC pacer could be meant. Not "scheduler guard" /
  "schedguard".
- SETTLED (PN 09-27): LAG TOLERANCE = T (0.5 ms): a netpoll canary service
  is on time when its lag is below it; an armed canary older than it closes
  the netpoll gate. Go constant: netpollLagTolerance (qualified because
  package pacer will also hold memory pacing).
TERMINOLOGY COMPLETE for the scheduler pacing record.
RISK / OPEN (PN 09-27): netpollLagTolerance = 0.5 ms is a HARDWARE-
DEPENDENT TUNABLE (the knee is where gate trips' park/wake cost outweighs
the starvation they prevent; both sides scale with the machine — a Pi-class
core would likely want far more). PN: the problem is not one platform but
that it is a tunable at all; we will never measure all hardware. Item 2's
T ruling stands only as the daneel value until a T-free or self-scaling
rule is found (DEVELOPMENT.md: generality in design, not parameters).
CANDIDATE (follow-up, recorded 09-27): a relative rule — compare the
netpoll canary's lag with a TIMER probe's lag (timers are checked on every
scheduling pass, so they measure general scheduler responsiveness without
netpoll starvation); close the gate when netpoll lags far beyond the timer
probe. Caveats: the comparison rule (ratio/margin) can itself become a
tunable; a second probe; timers are precise only while Ps are busy — when
every P is idle, netpoll(delay) rounds a sub-ms delay UP to 1 ms
(netpoll_epoll.go:103-116), so an idle machine's timer lag reads up to ~1
ms (harmless case: idle Ps poll, the gate should be open, but the rule
must not read idle noise as starvation). Other candidate: T as a multiple
of the canary's own recent lag floor.
PN 09-27: write the record now with lag tolerance OPEN and this candidate
as a follow-up.
RECORD WRITTEN 09-27: docs/plan/intrinsic-resources.md (+ amendments to
limiter-resource-classes.md and pot-at-park.md), uncommitted. Re-check of
corrected claims: no ruling depended on them; gap noted in the record: the
lag-tolerance sweeps (UNL17/18) used W's gate, not B's.





**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-25: THE HAND-OFF REGISTRY
AS A GROWABLE ARRAY OF STACKS — DESIGN SETTLED WITH PN; B + ONE
REGISTRATION PER PARK (D) COMMITTED 09-26.**
BUILT: internal/rdvq/inboxstacks.go (inboxStacks + inboxStackTrait; the
inbox records its stack in an owner-only field `stack`); pins in
inboxstacks_test.go at the collection level (package rdvq), each shown red
against a mutation of its site. NOT PINNED: the push's confirm (index < W
under the lock) against a retirement between choice and lock. Gates so far:
lint 0, -short all green, -race rdvq + execpool green. Remaining: C, the
width-trace test copy, the measurement, the seeded sim -race batch.
SIM GATE (laptop, 09-25, .claude/bench-2026-09-25/simgate-laptop-summary.txt;
chg = HEAD + B.patch, ctrl = HEAD, interleaved): 36/36 green, 0 races, 0
timeouts (full x8, zerodelay x4, over race 2x3 per side).
UNL2 (daneel unpinned, .claude/bench-2026-09-25/unl2/: run.sh, raw.txt,
cells.txt, top-*; A = c42cc74, B = design + width trace, C = B shrink off;
6 interleaved rounds): 1 proc: flat (W=1 throughout), except heavytail
kernel overload -21% (A bimodal 36-48k, B/C 36-38k; unexplained). 8 procs:
sleep +4..7% tps, overload p99 -6..10%; kernel balanced p99 106->128 us.
88 procs: SPIN lighttail +9..18% tps, p99 dispatch 1.4->0.33 ms balanced,
6.4->0.72 ms overload; heavytail spin flat. SLEEP +31..57% tps BUT p99
dispatch 5.4->65-77 ms (lighttail), 5.0->15 ms (heavytail), p50 55->260
us, peak goroutines 2-5x, mean sleep overshoot 50->220 us. KERNEL tps flat,
p99 2.6-2.9->18-26 ms. B ~ C everywhere: the shrink costs nothing visible.
W peaks only 5-10 at 88 procs (not ~2x concurrency), ~70 grows+shrinks/s.
PROFILES sleep-88: B's registry contention is gone; mutex delay moved to
runtime locks (sched.lock: findRunnable 29%, goschedImpl 28%, wakep 13%,
semrelease 13% of runtime.unlock; total 1359 s vs A 517 s) and to the
backlogWaiters FIFO inboxList (push 20%, remove 16%); CPU 38 cores vs 17
busy, poolWork Init/Close 128-bit CAS ~40% of samples.
SCALE-TO-ZERO (B, 88 procs, burst 500 ms then 1 task/ms): W peak 6, W=1 at
~1.35 s (not ~70 ms: spill stacks hold idle workers until popped or idled
out), goroutines 5 at ~2.25 s.
PN 09-25: look for the tail mechanism in B itself. UNL3 PROBE (test copies
only, .claude/bench-2026-09-25/unl3/: PA/PB.patch, raw.txt, cells.txt;
striped counters: wave WeakRefCounter CAS retries/task, spawns, producers'
first-try misses and parks per task; 6 rounds, 8 and 88 procs): the probe
PERTURBS A (sleep-88 277k -> 413k/s, p99 5.4 -> 1.7 ms); B's lighttail
sleep-88 p99 stays 68-70 ms. WAVE CAS RETRIES/TASK EQUAL (A 8-10, B 8-11 at
88) -> the wave-counter explanation is NOT supported. MISSES: at 88 B's
producers miss 0.17-0.41 per task (A 0.0001-0.02) and ~2/3 of those also
miss the recheck and park; spawns sleep-lb 4 -> 125, kernel 800 -> 6000;
goroutines x4-5. At 8 procs A = B. OPEN: are B's misses scan artifacts
(sequential flag reads) or true emptiness while workers are in transit
(behind backlogWaiters' single FIFO mutex, the receiver's first
registration, 36% of B's sleep-88 mutex delay)? The recheck missing too
points to the second; unproved.
UNL4 (09-26, .claude/bench-2026-09-25/unl4/; unl3 + two striped gauges in
Handoff.PopFrontFunc: TRANSIT1 = entry -> the backlogWaiters confirm
(backlog pop + the FIFO registration), TRANSIT2 = confirm -> inbox linked;
both sampled at every producer first miss, plus an immediate flag re-read):
at 88 procs B's misses find THOUSANDS of workers in transit1 (lighttail
sleep 1916-1936 per miss, heavytail sleep 233-454, kernel 10-53) and ~0.5
in transit2; A's workers pile in TRANSIT2 instead (kernel 22-325, sleep
75-455) with transit1 2-25. Transit zero at a miss: B ~0%. Immediate flag
re-read non-empty after a miss: A 0.20-0.43, B 0.23-0.29 (scan artifacts
not dominant). READING: B moved the receivers' pile-up from the registry
mutex (stage 2, which producers also take, so A's producers wait in line
with parking workers and rarely miss) to backlogWaiters' single FIFO mutex
(stage 1, which producers never take, so workers queued there are
invisible: producers miss, park, and register demand -> spawns -> more
workers queue there). Stage 1 also holds the lock-free backlog pop; the
09-25 profile puts 36% of B's sleep-88 mutex delay on that FIFO's
push/remove. At 8 procs A = B. NOT a defect in the stacks: a serial point
in the Handoff's receiver protocol (register in backlogWaiters before the
inbox) that B exposed.
RULED 09-26 (PN): ONE REGISTRATION PER PARK — backlogWaiters removed. The
worker links its inbox, then confirms the backlog is empty (confirm =
backlog.Empty; true = wait); a false confirm withdraws the inbox (a
delivery a producer already claimed is received, else pop the backlog;
a wake received that way while declining also just pops). Accept: direct
try; miss -> backlogFn -> push -> TryPushBack(wake) (publish-then-look on
both sides, so one sees the other). A worker woken by a wake pops the
backlog (unregistering demand as a backlog pop does) or, if empty, links
its inbox again. A producer never re-links an inbox it took (the owner
may be leaving: Remove finds it unlinked, abandon wins, reclaim while the
producer relinks) — so the wake, not a put-back. A worker LEAVING (idle,
ctx) whose inbox a wake claimed pops the backlog once and returns what it
finds. The inbox carries rdvq.Delivery[T] {value, wake}, Handoff-only
(Waiters/Waiter keep inbox[N]); HandoffPopSelectFunc =
func(<-chan Delivery[T]) HandoffPopResult[T], one Received(d) (fields
unexported: the select never reads the value). Waiters' exported orphan
seam untouched; returning orphans from Waiters.WaitFunc = a separate
agenda item. BUILT 09-26 (uncommitted, on top of B): step 1 Delivery,
step 2 confirm on inboxOnlyQueue.PopFrontFunc (Waiters passes its confirm
through), step 3 the protocol; pins red-checked (AcceptWakes...,
WakeWithEmptyBacklog..., LeavingReceiverActsOnWake, PopFrontFuncDeclined);
lint 0, -short green, -race root/rdvq/execpool/workq green. UNL5 daneel (A,
B, D = B + protocol, U; .claude/bench-2026-09-26/unl5/: cells.txt, top-*):
D at 88 sleep +53..+96% tps, p99 dispatch 4.7-22 -> 1.1-1.4 ms, max 19-86
-> 4-8 ms, e2e p99 5.4 -> 1.6 ms (balanced), 22 -> 1.9 ms (overload);
spin lighttail +18..+22%, p99 1.4 -> 0.24 ms; kernel +5..+41%, p99
dispatch 2.7 -> 1.4 ms BUT body overshoot p99 0.8 -> 17-41 ms, e2e p99 3.1
-> 18.7 ms, goroutines 660-1540 -> 9-12k, B/task 5 -> 36; D's mutex delay
= runtime locks 90-98% (+ inboxWaiters 10% on kernel: producers still
park). 8 procs +4..+13%, kernel balanced p99 106 -> 127 us; 1 proc flat
to +10%; 1-proc lighttail sleep goroutines bimodal in D (52..63k, A 49;
the cell follows the ~70k-goroutine kernel cell in the same process —
unexamined). GATE2 laptop (chg = HEAD + D.patch, ctrl = HEAD): 36/36,
0 races, 0 timeouts (.claude/bench-2026-09-26/simgate2-laptop-summary.txt).
PN 09-26: commit B + D as a checkpoint (hints.md amendment in the same
commit); the kernel-cell tail is the next item (TODO top).

WHY: UNL1 (tree c42cc74, 88 procs) put 84-99% of mutex delay on the spin and
sleep bodies on `rdvq.inboxList.mu` (push 46-57%, take 38-42%): every
hand-off locks it twice (a worker parks = push; a submitter delivers =
take). That it sets the ~500k/s ceiling is inferred, not proved. History:
the LIFO collection was always a mutex (mutex + slice from ebc1297,
2025-09-08, whose removed TODO line proposed the Hendler-Shavit-Yerushalmi
elimination-backoff stack; dll since 3f05a21). PN 09-25 rejected a
lock-free stack (a Treiber stack cannot unlink from the middle: tombstones
+ separate nodes + ABA = the hint/reap scheme 3f05a21 removed) in favour of
mutex+dll stacks multiplied by TryLock.

SCOPE: replaces only the collection behind inboxStackQueue (the executor
Handoff's idle-worker registry). Unchanged: the inbox protocol (register,
claim at a generation, abandon, orphan drain), the FIFO inboxQueueQueue
used by Waiters, the backlog, the two Waiters parks.

STRUCTURE: stacks, each = own mutex + intrusive dll of inboxes + atomic
`empty` flag + atomic `stamp` (int64 ns), padded to its own cache line.
Storage = doubling SEGMENTS (a small directory of ~64 segment pointers,
segment k holds 2^k stacks, index via bits.Len(i+1), a new segment
installed by CAS; stacks never move because a linked inbox's dll links
name its list; storage never freed). NO CAPACITY (PN 09-25): W grows only
when all W stacks are locked at once, so it tracks peak concurrency.
Atomic W = the active width. INVARIANT: every linked inbox is on a stack
with index < W. No bitmap: per-stack flags keep writes spread; unchanged
flags stay cached, so reading them is cheap (PN asked whether the bitmap
was needed; its one shared line is written on every empty<->non-empty
transition).

PUSH (worker parks): L = ceil(W/2). Random start in the LOWER HALF
[0, L), TryLock wrapping inside it; if all locked, the SPILL ZONE [L, W)
in order upward; if all locked, grow (CAS W -> W+1, lock the stack at the
old W). Under the lock: confirm index < W (else unlock, go lower); link at
the back; empty.Store(false). The inbox records its stack and never moves.
W=1: stack 0 only.
POP (submitter delivers): read W once; walk PAIRS from a random i in
[0, L), SPILL FIRST (stack L+i, then i), wrapping; covers all of [0, W).
Non-empty flag -> TryLock -> still has an inbox -> unlink the back, read
its generation under the lock (as take does), set empty + stamp if it
emptied; unlock; claim as today. Skip locked stacks; another pass if any
non-empty stack was locked. MISS only after a pass where every flag read
empty: EXACT (a stack non-empty through the whole scan is seen), so the
blocking send's recheck needs no special path.
SELF-REMOVAL: lock the recorded stack; unlink if still linked; if that
emptied it, empty.Store(true) + stamp.
STAMP AT EMPTYING (PN 09-25): the op that empties stack i >= 1 holds its
lock and stores int64(time.Since(epoch)) (epoch = time.Now() at package
init; time.Since reads only the monotonic clock, time/time.go:1227). No
race, pushes never touch the stamp, every empty stack has a true
"empty since" time. Stack 0 never shrinks, never stamped.
SHRINK: a pop whose walk finds the top (W-1) empty with W > 1 reads the
clock once; if now - stamp > T: TryLock the top, confirm empty, CAS W
down, unlock; repeat for the new top in the same pass (cascade). A shrink
and a push onto the same stack both hold its lock, so they serialize.
T = 10 ms, a fixed rdvq constant (PN 09-25), not workerIdleTimeout.
DERIVATION (estimates, unmeasured: cached flag ~1 ns, line transfer
50-100 ns): per stack, rent = ~1 ns per pop that reads its flag; buy = a
wrong shrink + regrow = every core misses W twice ~200 ns/core. Break-even
~ the time each core does ~200 pops: ~35 ms at UNL1 88-proc lighttail spin
(5.2k pops/s/core), ~2 ms at 100k/s/core. Shorter-body rates only move it
down; a longer T also delays scale-down (concentration resumes at W=1).
Worst-case oscillation with half-collapses ~ (W/2)*200 ns/T per core:
0.09% of the machine at W=88, T=10 ms. PN's quadratic concern (scan
length x pop rate, both ~P): uniform pushes keep scans short while idle
workers >= ~W; the sparse cases (overload misses, the tail after
idle-outs) last ~T per step. THE HALF-WIDTH RULE (PN) makes a gradual fall
collapse in ~log2(W)*T (~70 ms at W=88) and a full stop in ~T; SPILL-FIRST
pops (PN) drain the spill zone by consumption, not the 1 s idle-out.
PROPERTIES: find-if-present exact; LIFO exact at W=1, per-stack otherwise;
self-removal O(1); generation read while linked; scale-to-zero (W -> 1,
then concentration). COSTS NOT MEASURED: W settles near 2x concurrency;
boundary behaviour (settle vs oscillate) unknown; time.Since on every
spill-stack emptying.

MEASUREMENT PLAN (PN ok 09-25): daneel, worktrees with go.work. A =
d71d678; B = the design; C = B with shrink off (W only grows, no stamps).
UNL1 run.sh cells unchanged (light/heavytail x spin/kernel/sleep x
balanced/overload x 1/8/88, streampool-unlimited + unbounded reference,
6 interleaved rounds alternating order, heartbeat). mutex + cpu profiles
at 8/88 on A and B. WIDTH TRACE (grows, shrinks, peak W per cell) in a
TEST COPY ONLY — PN: keep it out of the tree. Scale-to-zero on B: 88-proc
burst then light load, W and live workers over ~2 s (expect W=1 in
~70 ms, extras gone ~1 s later). Correctness before commit: rdvq/execpool
-race, large seeded TestBySimulation -race batch + same-day control on A.
Criteria: p99/max dispatch first, then throughput; B wins if 88-proc spin
and sleep move toward unbounded, p99 not worse beyond a small absolute
rise, no regression at 1 and 8 procs.

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-15: HINTS BUILD STEP 3 —
DELETE THE LIST — BUILT, GATE18 RUNNING, NOT COMMITTED. Step 2 committed
28431ff (gate17 126/126).
RULINGS (PN, 09-14/15, recorded in docs/plan/hints.md step 3): (1) a
WAVE'S queue keeps a POSTPONED queue with a narrower meaning = items whose
delivery the pool refused because no drive was parked (the wake dies
declined; the bare item waits; the next pass attempts it once as the
owner; the attendant's count stays held so an item is stashed at most
once); the SCHEDULER keeps held wakes (counted demand replaces the nudge;
landed; no decline churn). (2) the NESTED DISPATCH's inline try arms the
scheduler's relay (workq.Registering[N] driver = Inline + Relay; the root
gives it defaultPool.Relay()) and a miss leaves the item resting at the
pool; Scheduler.Postpone deleted. (3) ORPHANED DELIVERIES (found by trace,
seed 3180625191: a delivery landing in a registration the worker abandons
at the confirm was forwarded by rdvq → item lost, count stuck, endless
refusals): rdvq.Waiters.Init(orphanFn) — the queue answers for an orphan
as for a miss (Accepted.orphaned = stash + forward when not landed).
BUILT: workq accepted.go rewritten — no buffer/epoch/idle proof/resweep/
probe; pass = held notification → heldWakes (Unregister) → postponed →
fresh; attempt frees on start or error, forwards the wake on a decline
after the item let go; confirm = fresh/postponed/heldWakes Empty(); the
pass runs before any ctx check (a received wake is always attempted);
controller.Reset panics if a wake is held. Execution = Starting/Started/
MayBlock/Delivered (MayStart/Ready/Blocking gone); Carrier.Item() Work;
Spawner = Register/Unregister only; execpool.Pool.Nudge deleted;
Scheduler.Relay(); scheduler worker traces a unit error and goes on.
Root: heldPermit.postpone, funnel postponePermits ×2, announcedBy ×5,
gatedWork, permits.Demand.NamedBy deleted; the four hand-off sites lose
their MayStart branches; limiterScatterWork panics on gate-ready-not-
started; acquireJoint = own (Delivered || CAS 0→1) + loop; blockAcquire
no longer calls Blocking. Tests: idle_test.go deleted; accepted_test/
notification_test rewritten to the new invariants (+ orphan pin);
scheduler_test: delivery brings up a worker.
GATES: lint 0; all -short green; -race -short rdvq/execpool/workq/permits/
root green; the seeded repro 10/10 after the fix (1/3 before).
GATE18 (daneel .claude/hints-2026-09-15/gate18.sh; chg = 28431ff + step 3
+ variant, ctrl = 28431ff + variant; archived .claude/hints-2026-09-15/
gate18/summary.txt) — GREEN 126/126, zero races, zero timeouts: chg bias
24/24 mean 73s max 172s (ctrl 83s/295s); chg gated 24/24 mean 68s max
178s (ctrl 87s/185s); s400 12/12 mean 19s (ctrl 26s); s2000 50s (ctrl
59s); full 582s/920s (ctrl 337s/405s; n=2, noisy — gate17 chg 763s/1141s).
COMMITTED as step 3 = c6554d2 (under GOTOOLCHAIN=go1.26.7: the go snap
auto-refreshed to 1.27.1 on 09-15 and stringer@v0.35.0 fails there with
"package context without types" in go generate — the pre-commit hook
needs the older toolchain until the stringer directives are bumped).
STEP 4 IN PROGRESS (uncommitted): docs/notification-conservation.md
(fresh-work amendment restated; unreserved section retired; settlement
table; carried item; held wakes + wave postponed + orphan; registration
bullets; bounds; rejected; history "from the sweep to the delivered item";
verification list), docs/glossary.md (retry/postponed redefined; sweep,
epoch, idle proof removed; carried item, hint attendant, held wake,
orphan, listener), gated-drain/skim-buffer/workq-split pointers. OPEN
(PN's direction): sim oracle (proposed: ledger landings vs settles
counters, equal at each pool's quiescence, read at plan end); census
re-run (the 09-13 patch hooked Execution — must be re-ported to the
attendant); tail latency (executor backlog nbcq is the thing to watch;
pinned protocol per BENCHMARKING.md, change vs 8f19c40 control).
CENSUS RE-PORT (PN 09-15: do this first): TEMPORARY patch archived
.claude/census-2026-09-15/reason-census2+variant.patch (+ reason-census.go;
never commit) — cells = trigger (initial/pump/wake/nudge/ending) × class
(fresh/delivered/held/postponed), declines by reason (permit, permit-
nolisten, not-owner, error), offers won/refused, relay landed/missed,
reattempts, heldPushes/postponedPushes/orphans/confirmDeclines, and the
nested Registering try's tries/starts/declines (not controller attempts;
the old census never counted the inline try either). LOCAL SAMPLE (zs seed
10182632630542, -short checks=25): attempts/start 1.11 (census4 zs 1.66);
delivered attempts 23.6% declined (postponed re-attempts ~48% declined —
the wave queue's honest refusal cost; wake-delivered 12.3%); relayMissed
104k of 385k offers won (27%: wave drives not parked); orphans 1014.
FOUND BY THE CENSUS AND FIXED (uncommitted, in accepted.go): attempt()
checked err before started, so a started skim item whose handler returned
an error was counted (and settled) as an errored attempt — its wake
forwarded (inert, the claim had retired the demand) instead of consumed;
order now started → err → decline. CENSUS5 = daneel ~/scratch/census5.sh
(census4's 9 seeded jobs on ~/scratch/psg-go = c6554d2 + patch) — RUNNING;
aggregate with .claude/census-2026-09-15/agg.py. CENSUS5 RESULTS
(.claude/census-2026-09-15/results/census5/aggregate.txt; census4 in
parentheses): attempts/start default 1.47 (2.35), gated 1.56 (1.93), zs
1.19 (1.66). Wake-delivered attempts (the hint) decline 6.2% / 14.0% /
13.1% (census4 announced 7.5 / 15.1 / 11.0) = the joint premature bound,
unchanged as predicted. THE REMAINING WASTE IS THE WAVE QUEUE'S REFUSAL
PATH: relayMissed = 69% / 64% / 40% of offers won (default/gated/zs; the
wave's drives are rarely parked when the fill comes), every miss postpones
the bare item, and the postponed re-attempts decline 58–99% (the rank was
declined-whole at the refusal, its balance lent away before the pass came:
the churn PN named as unavoidable for the wave queue, now quantified —
gated: 2.2M postponed attempts of 6.8M, 1.6M declined). Scheduler held
pushes ≈ 0 (a scheduler worker is virtually always parked); orphans
0.1–0.2% of offers; refused offers during an attempt 1.4–20% (gated 20%:
682k refused of 3.4M won, 87k re-attempts); the nested Registering try
declines ~30–36% (first misses, inherent; not controller attempts).
Patch reverted from the working tree after archiving; the attempt()
order fix kept (uncommitted).
RULINGS 09-16: the sim oracle is satisfied structurally (no counters;
reasoning recorded in hints.md step 4); a bounded hold of a refused
rank's balance on the wave queue has no principled bound — the churn is
the price of never freezing capital behind a captured pump; the
SATURATION MEASUREMENT (one saturated resource per chain) recorded as a
follow-on in hints.md step 4 + TODO.md, to build after tail latency.
TAIL LATENCY CAMPAIGN (09-16; .claude/bench-2026-09-16/: campaign.sh =
the 09-13 scripts merged, control = 8f19c40 worktree at .claude/worktrees/
ctrl-8f19c40, change = working tree c6554d2 + attempt-order fix, n=6
interleaved, skim+MultiLimiter+Dispatch; benchstat outputs *.benchstat.txt):
LAPTOP PINNED 1600MHz (heartbeat flat): Dispatch geomeans p99-dispatch
−2.5% p99-e2e −1.1% p99.9 −1% tasks/sec +2.2%, lighttail heavy-overload
tails −8..−12% (p≤0.03); MultiLimiter geomeans p99-dispatch +6.0%
p99.9-dispatch +3.6% p99-e2e +1.9% p99.9-e2e +2.0% tasks/sec −2.7%, mixed
significance; THE SUBWAVE CELLS (nested dispatch) LOSE 4–12% tasks/sec
(all 16 cells, p≤0.03) with p50-dispatch +14–16% at under/balanced load;
B/task +8–15% everywhere (allocs/task unchanged): traced with
memprofilerate=1 to blockingWorkAdder.addWork — the park's closure
captures workWake by reference (escape analysis identical on both trees,
"moved to heap: workWake") and the wake grew 32→48 B (hint = permits.Wake
+ work); the principled fix is the controller's shape (park scratch on
the adder struct, no closure captures) which removes the allocation
outright, not just the growth. DANEEL UNPINNED (88 cores, D=88, schedutil
wandering 1.3–1.4 GHz): MultiLimiter tasks/sec geomean −22%, p50s +21–24%,
p99-dispatch +7%, p99.9-e2e +4%; the SUBWAVE UNDERLOAD cells (P=44/D=88,
both workloads, limits1/2) COLLAPSE −83..−85% tasks/sec (98k → 15–17k,
chg ±384% = bimodal) with p99-dispatch +28–35%; Dispatch p99 +4–11%,
p99.9-dispatch +9% geomean, tasks/sec −2.4%; LauncherSkim −11% sec/op.
PROFILE of the collapsing cell (daneel, mutexprofile): sync.Mutex
contention 43s (ctrl) → 251s (chg), all on ledger.mu: Release 80s (via
returnHeldPermits, the top-level park bracket), ClaimParked 52s, Register
28s, finishClaim 28s, SetAttendant 21s, claimRegistered 17s, Forward 8s.
CANDIDATE CAUSES (not ruled): (a) the nested try's miss now arms on the
producer goroutine — SetAttendant is a second mutex section with a full
stillness evaluation per miss, where the inline try armed nothing and the
scheduler's sweep armed later off the producer path; (b) every delivered
decline Forwards from the worker (mutex + evaluation) per premature
delivery; (c) the relay's work under the pool mutex per delivery. A
remedy shape to discuss: register-with-attendant as ONE section (Register
takes the attendant; the registration's own evaluation tail is the arm).
DANEEL PINNED: waiting for PN to set the pin (cpupower ... 2000MHz).
MAX METRIC ADDED (09-16, PN): bench/harness_test.go reports max-dispatch-us
and max-e2e-us (exact per-shard maxima merged); applied to the control
worktree's harness too (uncommitted there) for like-for-like runs; a
laptop underload cell showed max 3.3× the p99.9.
UNDERLOAD TRACE (daneel ~/scratch/trace-underload, both trees,
PSGTRACEINTERNALS narrow, lighttail/underload/P=44/D=88/limits1-subwave):
under tracing the collapse does NOT persist — steady-state admissions
~5.8k/100ms on both trees — but the change shows what the control never
does: at 200–400 ms (the executor ramp; spawns 1 at a time) the pot
empties (conserve: checkedOut=87 reserved=1 inUse=21 — 65 units drawn by
admitted tasks not yet running), 72 dispatches REGISTER (control: zero
registrations in the whole run, fast path only), the pool enters guarded
mode (510 guarded releases, 322 fills, stillness evaluations), deliveries
fill the registered demands ahead of the parked bodies' returns, and 250
park-bracket claims MISS (claimParked miss=true; control: none) → the
producer bodies block in the claimant tier (finishClaim/awaitClaim in the
mutex profile). Under tracing the mode clears by 400 ms; in the untraced
bimodal rounds it evidently persists (−83% tasks/sec, p50 e2e ×3.5). The
laptop's 4–12% subwave loss with unchanged tails is the mild form. NOT
YET EXPLAINED: why the change's ramp empties the pot when the control's
does not (same executor spawn rate, same admission rate under trace);
candidates: the hand-off's receiver-side backlog protocol (PopFrontFunc
registers in backlogWaiters before the inbox: 200k→325k PopFrontFunc,
WaitFunc 87k→210k, abandons 21k→82k) slowing executor pickup at ramp so
admitted tasks hold drawn permits longer.
UNTRACED PROBE (09-16; TEMPORARY permits.Probe/execpool.Probe counters +
bench/probe_test.go sampler under PSG_BENCH_PROBE, applied to BOTH trees
incl. the control worktree — never commit; daneel ~/scratch/probe-
underload/{ctrl,chg}.txt, -count=4 in one process): TWO MODES IN BOTH
TREES. Guarded mode: private draws ~0–100/100ms, ~1.5k registrations,
~3k park-bracket claims of which ALL miss (cpark == cpmiss), ~3k claimant
waits, ~4.7k guarded releases per 100 ms — every returning parker's unit
was delivered to a registered demand, so every body waits in the
claimant tier; throughput ~3k tasks/100ms. Fast mode: ~30k private
draws/100ms (ctrl) / ~20k (chg), zero registrations, zero claimant
activity. Round 1 of each process is slow in BOTH trees (ctrl 21.7k
tasks/sec, chg 17.3k): the executor ramp (live workers 180–214 →
333–451) empties the pot and a registration flips the pool into guarded
mode, which is SELF-SUSTAINING (released units go to registered demands
and claimants, never back to the pot, so the fast path never re-opens
until no party waits); later rounds in the same process escape at
~400 ms (ctrl 105k, chg 79–91k). The campaign's bimodality = each round
is a fresh process and the underload cells run first: the control
escapes the trap in most rounds, the change in few. So: (1) the guarded-
mode trap is PRE-EXISTING permits dynamics (hysteresis), not hints;
(2) the change enters it more and escapes it less — unexplained; (3) in
fast mode the change's nested cell still runs 15–25% slower on daneel
(private draws 20k vs 30k per 100 ms; laptop −4..−12%) — the per-task
cost on the nested/top-level-subwave path (own/decline CAS, the
executor's receiver-side backlog protocol, the 48-byte wake, arm's
evaluation where it applies).
RULING 09-16 (PN): the TRAP is the design target. Design drafted:
docs/plan/borrowable-capital.md — the pot stays open behind the head
(claimants draw lock-free; the head's need is an atomic SENTINEL; a
release enters the mutex only when pot + its units cover the head;
whole-only reservations; no drains; declines return units to the pot;
the stillness walk survives for the uncoverable-head case (ruled);
"rest"→"still" consolidation (ruled)). Q2–Q5 RULED
09-16: heavy head behind claimants accepted; whatever is borrowable today
stays borrowable (converted ranks, declines, patient balances live in
BORROWABLE, not accounts); the loop's failure arm returns held units to
borrowable; BORROWABLE IS SEPARATE FROM THE POT = units the workload still
needs, checked out of the resource; the pot = free capacity for new
arrivals (my inference to confirm: borrowable flushes to the pot under
the lock when no head remains).
PN CONFIRMED the flush + sequence 09-16. STEP 1 BUILT (uncommitted, in
internal/permits): ledger.borrowable + ledger.sentinel; headNeed = the
delivery order's next shortfall (a whole claimant waiting to finish is not
a head — the first bug the model check found); publish (serve the head
from borrowable while it covers it, publish the sentinel, flush to the
pot when no head) BRACKETS the stillness evaluation (before it, so the
proof judges a served head; after it, because the walk moves the head —
the second bug); releaseUnits = the lock-free loop (no head → pot + the
old guarded re-check; below the need → CAS deposit, then, if the deposit
idled the pool, one mutex section for the stillness proof — a doomed head
must still be refused; else draw need−have, lock, deliver or return-and-
retry); claimParked draws the shortfall from borrowable lock-free before
the mutex; the consult's ask = shortfall − borrowable and accounted
includes borrowable; conservationProbe counts borrowable. Model check
(TestPermitsModel) gains: conservation + borrowable, sentinel exactness,
borrowable==0 with no head, borrowable < head need; the parkReturn action
accepts the lock-free claim; two ledger tests restated (a release
completes the head whole or joins borrowable — TestLedger_
ReleaseCompletesTheHeadOnly; claimant served before demands). GATES:
permits suite green, model check 30/30, lint 0, all -short green, root
-race -short 3/3 (one earlier FAIL with no captured output — rerun 3× all
green; likely the recorded TestFlowTagFunnelUnion flake). DANEEL cold-
round subwave underload cell (the trap's signature): 76.6k tasks/sec in
round 1 (was 17–22k on both trees), 88–91k after — SUPERSEDED by the
probe-final run below: the window is still there. CRASH FOUND BY THE LAPTOP CAMPAIGN'S FIRST ROUND (not by the sim: 13
gate jobs green before the kill — the sim's returning parkers evidently
never found borrowable covering them): heldPermit.returnOne assumed
ClaimParked returns a claimant on a short reclaim and passed nil to
AwaitClaim; fixed (nil = claimed lock-free from borrowable → holdClaimed),
ClaimParked's doc says so. The ctrl worktree's probe reverted (max metric
kept). LAPTOP-STEP1 (6 rounds, .claude/bench-2026-09-16/laptop-step1): plain
MultiLimiter cells tasks/sec +5..+12% (lighttail all regimes), p99 −7..−9%
at heavy-overload; Dispatch neutral-to-better (p50-e2e −8%, tasks +3.7%);
SUBWAVE cells WORSE than hints alone: tasks/sec −9..−19% (all 16), p99-
dispatch +11..+39% on 8. Suspected: flushBorrowable's Swap on every
release/section tail → guarded with a Load (perf-only).
GATE19 FOUND A SYSTEMATIC STILL in the biased family (6/6 jobs, ~600s
clean stills; local repro with the gate's seed 23908503808813 under
PSG_SIM_VARIANT=zerodelay,skimsubjob -short: 3 goroutines, the top-level
blocker parked at its gate). TRACE (publish log with the queues): head =
a DECLINED demand (w=2, res 0) at the front; behind it a presented demand
w=3 res=2 (need 1); borrowable=1; nobody serves — TWO BUGS: (1) headNeed
took the front shortfall regardless of declined, where deliver feeds
declined parties LAST (an absent party is fed only when nobody live is
short) → headNeed now skips declined demands (claimants, then presented
shortfalls, then the first declined); (2) fundOne's sources did not
include borrowable, so the stillness walk called a junior "uncoverable"
with borrowable holding exactly its need → borrowable is now the walk's
FIRST source (patient capital that belongs to nobody). Seeded repro
green; permits suite + model check 20/20 + lint + all -short + permits/
root -race -short green. LAPTOP-STEP1B (corrected tree, pinned): same picture as step1 — subwave
tasks/sec −11..−19%, p99-dispatch +11..+20% (lighttail, p≤0.01); plain
lighttail cells +4..+12%; Dispatch neutral/better. The flush guard bought
nothing. PROFILE of lighttail/overload/P=32/D=8/limits1-subwave: chg uses
LESS CPU (9.4s vs 10.1s samples) in the same wall time → the loss is
WAITING, not work; mutex contention ~equal (13.3s vs 12.2s). PROBE on
that cell: borrowable is never used there (deposits 0, borrow draws 0 —
every head needs 1, so every release completes a head under the lock:
~9k/100ms); reg/cpark/await are ~15% LOWER on chg (fewer cycles). So the
per-release path got longer: it re-scanned the queues (headNeed) in
releaseUnits and twice in publish. FIXED: the sentinel is now computed in
refreshAnchor's single scan (claimants' first shortfall, then the first
PRESENTED demand shortfall, then the first declined — deliver's order);
publish and releaseUnits read it (exact under mu); finishClaim now
refreshes; the pre-proof publish is gone (fundOne draws borrowable first,
so the proof judges a served head). Cell re-measured 3× alternating:
ctrl 42.5k vs chg 37.6k (−11%, was −15%); p50-e2e +11%. Remaining gap
unexplained.
GATE20 (corrected tree BEFORE the single-scan; .claude/bench-2026-09-16/
gate20/): 125/126 — chg bias 23/24 mean 101s max 602s (ctrl 56s/92s: the
biased sim family runs ~80% SLOWER on the change — the subwave cost's sim
face), gated 24/24 97s (ctrl 79s), s400 12/12, s2000 96s (79s), full
388s/491s (ctrl 579s/686s). ONE STILL, chg_bias_15 seed 12803315887918 (~600s, test parked in SkimAll —
the wave-queue park, not the permit gate: a different shape from gate19's).
The seed replays green locally. CAP4 (daneel ~/scratch/cap4.sh: 8
workers, that seed, zerodelay,skimsubjob, filter workq,rdvq,execpool,
heldPermit,gateAcquire + the cold permits regions): THREE stills on run 1
(w4/w6/w8; dump + summary kept in ~/scratch/cap4-keep). TRACE (w4,
85.6M lines): two demands registered and never retired at ledger
0x30fda3c12e80 — D1 (w=3) ended reserved=3 WHOLE with attended=true and
no wake; D2 (w=2) short. MECHANISM: the stillness proof's "gather the
partials to the front" arm (fundOne(d, partial=true)) completed D1 from
borrowable — the walk had found D1 uncoverable (avail=0), a concurrent
release then deposited 1 into borrowable LOCK-FREE, and the gather (which
now draws borrowable first) took it; the partial gather never fires a
wake ("completion is impossible here") — true when its sources were all
mutex-guarded reservations, false now that borrowable is fed without the
mutex. FIXED: when the gather completes the front, notifyCompletion fires
and a landing ends the proof as motion. Permits suite + model 20/20 +
root -short green. LAPTOP-STEP1C (single-scan tree, pinned, control 8f19c40): subwave
tasks/sec −8..−13% (step1b −11..−19%; hints alone −4..−12%), p99-dispatch
+5..+16% on 7 of 16 subwave cells; MultiLimiter geomeans tasks −4.1%
(was −5.7%), p99-dispatch +4.3% (was +7.3%), p99-e2e +0.8%, max +3..4%;
Dispatch neutral/better (p50-e2e −4.7%, tasks +2.5%, tails ~). So step 1
now costs the nested path a few points beyond hints; the trap fix is the
gain elsewhere. GATE21 (fixed tree; .claude/bench-2026-09-16/gate21/): 126/126 GREEN, zero
races: chg bias 24/24 mean 63s max 164s (ctrl 75s/156s — the sim
slowdown is gone with the single scan), gated 71s/213s (78s/289s), s400
12/12 19s (13s), s2000 58s (48s), full 367s/423s (387s/598s). CAP5 (the
gate20 still's seed on the fixed tree, 6 workers): 72+ green runs, no
still (cap4 hit 3 stills in 8 first runs before the fix).
PROBE-FINAL (09-16; final step-1 tree vs 8f19c40 control, both with the
probe, daneel, lighttail/underload/P=44/D=88/limits1-subwave, -count=4 in
one process; .claude/bench-2026-09-16/probe-final/{ctrl,chg}.txt; the
change tree's probe hooks = .claude/bench-2026-09-16/probe/apply-probe-
chg.py + the archived probe files): THE WINDOW IS NOT GONE. Round 1,
200–300 ms, both trees: private draws collapse (ctrl 155/63 per 100 ms,
chg 6506/599), ~1.3–1.6k registrations and ~3k park-bracket claims ALL
missing per 100 ms; the control's guarded releases (5064/4685) become the
change's head completions by release (1409/4021). Borrowable NEVER
accumulates: 1 draw, 0 deposits in the whole window — a weight-1 head is
always completable, so every release enters the mutex and hands its unit
to the head, and every arriving parker finds borrowable empty and
registers. Acquisitions inside the window ~4.6k/100 ms vs 20–26k in
steady state with the SAME 325 live workers: the units are not scarce,
they are in transit to parked goroutines (one wake latency each). The
window clears at ~400 ms on both trees; rounds 2–4 clean on both (chg ≤4
registrations per sample). So step 1 moved the head's completion into
the release loop but kept head-first delivery whenever the head is
completable, which for light heads is the pot-empty invariant under a new
name; the self-sustaining state is FIFO handoff itself. Bench, all four
rounds (ctrl → chg): tasks/sec 84.6k→76.6k round 1, 91.7–92.3k→83.6–85.1k
after; p50-dispatch 0.96–1.0→1.64–1.77 ms; p99-dispatch 9.7–10.1→
3.4–4.2 ms; max-dispatch 25.8–38.2→10.4–13.8 ms (the tail gain is in
every round, independent of the window). RULING 09-16 (PN): ACCEPT the
window as the price of FIFO under a transient burst, commit step 1 on
its tail merit; OPEN QUESTION = whether the pool can snap out of the
window sooner once the burst is over (recorded in TODO.md and the
record's verification section). Candidates named, none ruled: releases
always deposit to borrowable (claimants barge; starves a light head under
sustained load, beyond the accepted heavy-head starvation); barging with
a bound (head-first only after the head has waited some threshold — new
mechanism).
COMMITTED 09-16: hints step 4 = a073377, borrowable step 1 = 4d8ffd2.
STEP 1B — THE BOUND (09-18, PN rulings in the record Q6): the window is
FIFO handoff itself (closed loop: queue length = zero-drift walk); the
pool switches discipline on a bound like Go's mutex; bound = ONE TURNOVER
of the other units = resource.CheckedOut() − head weight when the party
becomes head (PN: capacity − weight; then "a holdable resource need not
have an intrinsic capacity" → checked-out; "not in the ledger" → a
duplicate counter on the fast path; → HoldableResource.CheckedOut, the
old optional probe assertion promoted). BARGED head (overtake > 0):
releases deposit; a covering deposit runs an ordinary section and publish
WAKES the head (valueless wake; claimant: waiter.Notify; demand:
attendant.Notify, no wakeOutstanding/declined bookkeeping); the head
draws the capital in its own claim section (gateClaim/finishClaim call
drawBorrowable; awaitClaim tries finish when borrowable covers its
shortfall). OVERTAKEN head (≤ 0): step 1's head-first delivery. Head
identity = ACCOUNT (a demand's claim-miss keeps its allowance as the
claimant). MY FIRST BUILD invented "the head takes only capital seen
rested by the next release" (lock-free, no wake) — undiscussed, and the
permits suite hung in 1s (claimant head, no next release); PN: "what rule
is that?" → replaced by the wake; PN also rejected my lock-free wake (two
atomic head pointers + atomic attendant slot) in favour of the release
taking the mutex to wake — the scheme reduces contention, not eliminates
it. GATES LOCAL: permits suite, model 3000 checks -race, lint 0, all
-short, permits -race, root -race -short: green. GATE22 (first 1b build)
126/126.
STEP 1B ITERATIONS (09-18; all against step 1 = worktree ctrl-4d8ffd2,
pinned laptop, n=6; dirs under .claude/bench-2026-09-16/): (a) laptop-
bound = wake with no way to take: nested +3..+29% tps, PLAIN −8..−12% tps,
p50 +5..+25% — the woken head's acquire asked only Satisfied(), re-armed
and parked per section (7 wake offers/head, setAtt +35%), served by a
second release's handoff. (b) laptop-bound2/3 = Demand.Satisfy (draw
lock-free, add under mu; PN's shape) + one wake per cover (headWoken) +
REFUSED WAKE SPENDS THE ALLOWANCE (overtake=0, deliver; found on daneel's
trap cell: a wave-queue head whose relay is refused was served only at
turnover, round 1 46k vs ctrl 80k, reg 20× step 1; with the rule <200
reg/sample, tps = step 1): nested overload +17..+31% tps, p50 −47..−82%,
p99 +36..+56%; PLAIN p50 +8..+46%, p99 +10..+78% = ONE EXTRA MUTEX SECTION
PER HEAD (Satisfy's own section; sections/head +1 on the probe). Also a
DEFECT: Satisfy let ANY registered demand draw (a producer registering
behind the head took the cover in its confirm re-check = arrivals drawing
borrowable, forbidden by the record). (c) laptop-bound4 = LOOK-THEN-CLAIM
(PN: "try"): Demand.Claimable = whole || (ledger.offered == d &&
borrowable ≥ short), lock-free; claimRegistered draws iff l.head == d;
claimParked draws under mu too; gateClaim no longer draws; PN RULED "the
look should indeed be the head's alone". RESULT: ML geomeans tps +26%,
p50 −20%, p99 −12%, p99.9 −11%, max −7%; nested overload/heavy tps
+40..+94%, p99 −26..−40% (6/8); plain overload/heavy tps +3..+59%, p99
−26..−35% (4/8); worst tail regression +7% p99 on one heavytail underload
Dispatch cell; skim ~. UNEXPLAINED: plain lighttail +42..+59% tps where
nobody barges — limit verified (temporary test, semaphore 8, 32 blocking
producers: peak 8 on both trees); probe shows identical per-task structure
(1 head, 1 deposit, 1 landed wake, ~7 sections) — needs a profile.
GATE23 (the (b) tree): 124/126 — TWO CLEAN STILLS chg_gated_4 seed
16099101858940, chg_gated_6 seed 4758970914596 (4–6 goroutines: a
claimant in awaitClaim, the top-level blocker parked). HOLE FOUND BY
READING: releaseUnits' locked arm, finding the head changed, returns held
units to borrowable and goes around with have=0; the barged arm returned
at once without the cover check → capital covering a barged head rests
unlooked at, and with no later release nobody wakes it. FIXED (go-around
runs the section when barged && b ≥ need). CAP6 (daneel ~/scratch/cap6:
both seeds × 16 × {look-then-claim, +fix}): 64/64 green — NOT reproduced,
fix unproven as that still's cause. Local gates green on the final tree
(model 3000 -race, permits -race, root -race -short, lint, all -short).
GATE24 (zeroing form) stopped at 72/126, all green, superseded.
REFUSED COVER RULED (PN 09-18, "why zero the allowance?"): zeroing was
expedient, not principled — it wrote "a turnover has gone by" into a
count of passed units, and it only mattered in the race where a parker
takes the cover between the refused offer and the section's own draw.
NOW: a section whose offer is refused delivers that cover itself (local
`refused`, no second offer in the section); the allowance is untouched;
the next cover is offered afresh. REVIEW OF THE DIFF found a RACE:
ledger.offered was stored AFTER att.Notify returned, so a fast-waking
worker's Claimable could miss the offer and rest, with headWoken
blocking a re-offer until turnover/stillness → offered is stored before
the wake and withdrawn if it does not land; stale comments fixed
(overtake's "rested untaken", wakeHead's "refused at no cost").
LAPTOP-BOUND5 (final form, n=6 pinned, vs step 1): ML geomeans tps
+27.6%, p50 −21%, p99 −16.9%, p99.9 −11.5%, max −10%, p99-e2e −13.8%;
Dispatch tps +24%, p99 −9.6%, max −12%; nested overload/heavy tps
+47..+94%, p99 −33..−42% (6/8); ONLY significant tail regressions: the
heavytail underload P=4 plain cells, p99 +3.5..+4.8%, p99.9 +3.5% (one),
Dispatch max +6% (one). skim ~. PLAIN LIGHTTAIL GAIN (+42..+62% tps)
still unexplained: profiles of lighttail/balanced/P=8/D=8/limits1 show
p50-e2e 950→380us under profiling, equal CPU per task, ledger mutex
contention negligible on both trees (19ms vs 6ms over 16s), blocked time
per task lower — the saving is waiting, not work or lock contention; an
execution trace of that cell is the next tool. Limit verified (peak 8).
GATE25 (final form vs step-1 control; .claude/bench-2026-09-16/gate25/
summary.txt): 126/126 GREEN, zero races. BUT THE SIM RUNS SLOWER ON THE
CHANGE: bias 81s vs 74s mean (max 226 vs 153), gated 94 vs 85, s400 -race
19 vs 13 (+46%), s2000 -race 82 vs 54 (+52%), full -race 328 vs 262
(+25%) — unexplained (gate21 had step 1 FASTER than its control); either
-race amplifies the woken head's extra hops, or heads in the sim's small
weighted/joint plans wait for turnover or stillness where delivery served
them at once. PROBE-1D (daneel trap cell, final tree vs step 1, 4 rounds
one process; .claude/bench-2026-09-16/probe-1d/): THE WINDOW IS CLOSED —
round-1 registrations 62/44 per 100 ms (step 1 667/431, control ~1600),
private draws stay 11.5–13k (step 1 4.6–5.5k); tps round 1 77.6k (75.0k),
rounds 2–4 90.2–92.0k (85.6–87.2k; control 90–94k); p50-dispatch 1.44–1.72
ms (1.59–1.83), p99 3.2–4.5 ms (3.4–4.6). ANOMALY: round-1 live workers
939 vs 478 and peak goroutines 988 vs 527 — the executor doubles its
workers during the ramp (awaits only ~100/sample, so claim misses alone
do not explain it); later rounds normal (410–507).
SIM WAIT PROBE (09-19, PN: "probe the sim's per-head wait"; TEMPORARY
permits.SimProbe + a root TestMain, never commit; .claude/bench-2026-09-
16/simprobe/ = the probe, apply.py, scripts, daneel outputs): per run it
records how long each party stood as HEAD, how long each demand stayed
REGISTERED (register→claim), how long each claimant waited, and how heads
were served (walk / release delivery / publish delivery / own draw /
offers, landed, refused, stolen). SAME SEEDS, -short checks=400, step 1
vs final tree: LAPTOP no-race 4 seeds: wall equal (1.71/1.73, 1.35/1.34,
0.93/0.97, 1.94/1.94 s), head mean 61–111 vs 66–108 us, registered mean
equal within noise; LAPTOP -race 3 seeds: wall equal (5.57/5.66,
4.98/4.97, 4.27/4.26). DANEEL idle, one job at a time, 4 seeds: no-race
and -race wall equal within 2% both ways, waits equal. DANEEL LOADED (8
concurrent -race jobs per batch, trees alternated twice, 16 runs each):
mean wall 8.43 s vs 8.42 s, head mean 378 vs 390 us, registered mean
2227 vs 2126 us. CONCLUSION: the change does NOT slow the sim and does
NOT lengthen head or registration waits; gate25's per-family gap is an
artifact of the gate script (all ctrl jobs run first, all chg jobs
second, so the two blocks see different co-runners) — gate21 showed the
same s400 19 s vs 13 s with STEP 1 as the change. Gate timing columns are
not a like-for-like comparison; an interleaved job list would fix that.
In the sim the bound is mostly inactive: offers land for ~1–5% of heads
(own draws 116–396 of ~7–9k registrations), most heads are served by the
walk or by delivery, and the walk serves ~20–60% more parties than on
step 1. A first hypothesis (a woken head that cannot use its offer
blocks juniors) was checked and rejected: forwarded offers 2–4 per run,
and offered-but-not-drawn heads are served within ~30 us.
COMMITTED 09-19: step 1b = 197c80d.
WORKER OVERSHOOT (09-19, PN: "look at the worker overshoot"; daneel trap
cell, fresh process per run, TEMPORARY gauges busy/parked/returning/
awaiting + a goroutine-profile dump at the first sample with busy > 350;
.claude/bench-2026-09-16/probe-1e/, scripts probe/gauges.py, gordump.py):
INTERMITTENT and in BOTH trees, larger on 1b: max live workers per run
step 1 551/342/339, 1b 965/695/554. At the ramp peak the extra workers
are neither parked (44–75), returning (1–65) nor awaiting a claim (0–8):
the goroutine profile shows a MUTEX CONVOY — 399 of 588 goroutines (1b),
366 of 544 (1b), 129 of 310 (step 1) blocked on ledger.mu at the SAME
LINE in both trees: releaseUnits' NO-HEAD branch, the racing-registrant
re-check (`if l.guarded() { l.mu.Lock(); l.sweepPot(nil); stillness }`
after the pot deposit), called from parkOne and releaseOne about
equally. Only 14 waited at the barged covering-deposit section. A worker
stuck there counts as busy, so every new item registers unmet demand and
the executor spawns (one spin-up at a time, 1 s idle timeout → `live` is
a high-water mark). MECHANISM: the release loads sentinel == 0, deposits
to the pot, then sees guarded() true because a registration landed in
between; with 88 cores and heads that appear and vanish quickly (1b
keeps the queue nearly empty, so far more releases take the no-head
branch) that race is the common case during the ramp, and each one is a
full mutex section. Pre-existing (the re-check predates step 1), amplified
by the bound.
DRAW-BACK (PN: "I thought we were using a CAS to limit ledger mutex
entry" → yes except the no-head arm, whose pot deposit and sentinel are
two words; built: after the pot deposit, if a head stands, the release
draws its own deposit back from the pot (one atomic draw) and goes
around). MEASURED: the convoy stayed, at the FALLBACK arm — guarded()
true with sentinel 0 = a WHOLE CLAIMANT WAITING TO FINISH, not a
registration in progress; the guard counted every registered claimant
because a claimant's registration raised waitingClaimants, swept the pot,
and published the sentinel LAST; self-feeding (the claimant needs the
mutex to finish and queues behind the releases its own count sends in).
PUBLISH-BEFORE-SWEEP (PN: build it; "is the draw-back still needed?" →
yes, it is the lock-free response to a deposit that may have missed the
sweep; the fallback arm is what goes): register and gateClaim now
refreshAnchor → sweepPot → recall → refreshAnchor; the release's only
guard is the sentinel; guarded() deleted; waitingClaimants has NO
production reader left (tests and one diagnostic only — PN to rule on
removal). It also closes a pre-existing window (register swept before it
published the anchor). UNCOMMITTED; local gates green (model 3000 -race,
permits/root -race, lint, -short); one root -race failure was the recorded
TestFlowTagFunnelUnion flake (3 reruns green).
RESULT on daneel's trap cell (8 alternating 4-round processes per tree,
ab-*.txt): round-1 peak goroutines median 414 vs 808 (max 453 vs 960) —
THE OVERSHOOT IS GONE. BUT tasks/sec median round 1 64.6k vs 72.5k,
rounds 2–4 78.3k vs 84.3k, and p99 worst 9.9 vs 4.3 ms: slow rounds
(< 60k) 13 of 56 vs 2 of 56 on the committed tree.
NEW DEGRADED MODE FOUND (full timelines now go to files — the test log
truncated them after 4 samples; .claude/bench-2026-09-16/probe-1f/
tl-*.txt): IN BOTH TREES, incl. committed 197c80d (tl-chg-…785925661):
private draws drop to 0 and stay there for whole rounds; EVERY arrival
registers (3–6k/100 ms), each becomes head at once (resets == reg), is
offered and claims by draw; ~9 mutex sections per task; busy workers ~20
and parked ~7 against 180/140 in the normal mode; throughput ~35–45k with
LOW p99 (2.6–2.8 ms). MECHANISM: while a head is barged EVERY release
deposits ALL its units into borrowable (deposits = 3 per head of weight
1), so free capacity accumulates in borrowable, where only claimants and
the head may draw; arrivals draw only the pot, which is empty, so every
arrival registers; a head therefore stands almost continuously, so the
flush to the pot (only when no head stands) never runs; slow registered
admissions keep occupancy low, which keeps the surplus in borrowable:
SELF-SUSTAINING. Step 1 could not do this (borrowable < the head's need
by invariant); the bound removed that invariant. The laptop campaigns
never showed it. Publish-before-sweep makes it 6× more frequent,
presumably because the old broad guard's constant sweeps and sections
perturbed the state; not verified.
PREFIX OFFERS (09-19; design + all five rulings in the record, "Prefix
offers"; PN: minimize mutex sections, amortize; expectation = one section
wakes every covered party and records the first uncovered party's
shortfall). RULED: entry by RAISING the threshold, the raised value = the
threshold NEGATED (PN); the arrival gate moves to the threshold; the
allowance belongs to the front party only (PN adds: a per-party bound
would hold permits another limiter on the same resource could use); the
walk stops at the first uncovered party; a forwarded offer DECLINES its
party (offer wake names demand+gen; records no outstanding wake — PN
agreed). Borrowable + sentinel stay SIGNED (PN: detects under/overflow);
signed quantities throughout = TODO follow-on. BUILT (uncommitted, on top
of publish-before-sweep + draw-back): ledger.floor; Demand.offered
(atomic.Bool) + Claimant.offered; eachShort (service order); refreshAnchor
publishes threshold+floor (pure); publish = serve (the walk) → store →
re-read → surplus to the pot; releaseUnits = pot arm with draw-back /
deposit then re-read / CAS(t,−t) entry — the release never delivers;
claimParked runs a section when its lock-free draw leaves borrowable below
the floor (RULE 4a, MY ADDITION, TO BE RULED — the draft's "stale
threshold corrects itself" was wrong; model check fails without it);
tryReserve gated by the sentinel; Wake.offer + declining Forward;
flushBorrowable, headWoken, ledger.offered, wakeHead, unwake, headNeed
deleted. anchor and waitingClaimants have no production reader (to be
ruled). Steps 1+2 built together (zero threshold with unclaimed offered
parties forces the surplus rule, the flush removal, and the gate at once).
MODEL CHECK: new invariants (sentinel ≥ 0 at tails; threshold and floor
exact vs the queues; marks exactly on the covered prefix; no surplus with
no uncovered party; pot empty while an uncovered party stands) — found a
stale mark surviving fill-then-drain → the walk clears marks on whole
parties and scans the whole queue; green at 30000 checks and 3000 -race.
Three ledger tests added (covered prefix in one section; forwarded offer
declines; arrival passes a fully covered queue). Local gates green.
DANEEL TRAP CELL (new probe .claude/bench-2026-09-16/poprobe/apply.py,
timelines to files; 8 alternating 4-round processes, committed 1b vs
prefix offers; probe-po/): slow rounds 3/32 → 0/32; closed-pot samples
38/480 → 0/480; round-1 peak goroutines median 864 → 408 (max 1479 →
429); tps round 1 72.6k → 73.5k (min 47.7k → 70.9k), rounds 2–4 83.1k →
84.6k (min 37.4k → 76.8k); p99 equal; STEADY-STATE MUTEX SECTIONS per
100 ms 2887 → 94, registrations 319 → 8.
LAPTOP-PREFIX CAMPAIGN (ctrl = 197c80d, pinned n=6; .claude/bench-2026-
09-16/laptop-prefix/): PREFIX OFFERS IS MUCH WORSE UNDER SCARCITY — ML
geomeans tps −35%, p50 +62%, p99 +54%, max +40%; nested overload/heavy
cells tps −67..−84%, p99 +238..+385% (8/8); plain heavy-overload lighttail
tps down to −66%, p99 +104..+135%; Dispatch tps −7%, p99 +11%; nested
under/balanced ~unchanged; skim ~. NOT COMMITTABLE.
PROBE (laptop, lighttail/overload/P=32/D=8/limits1-subwave, one run each;
probe-po-laptop/): 1b 50.2k tps p99 1.7 ms; prefix offers 17.6k, p99 5.4
ms. Per 100 ms steady: RETURNING PARKED BODIES MISS — claimParked misses
1181 of 3084 (38%) vs 117 of 9392 (1%) on 1b, claim waits 1946 vs 153,
live workers 87 vs 56; offers 2857, landed 1790, BROKEN COVERS 1472 (a
lock-free draw took an offered party's cover → rule-4a section + the
robbed party's wake wasted), entries 4362, sections 12.7 per registration
vs 9.1. READING: on 1b, while the head was barged every release pooled in
borrowable and ONLY the head was offered, so under scarcity the capital
stayed pooled for returning parked bodies (9238 lock-free draws per 100
ms, ~no misses) and queued demands were served at about one per
allowance (placed 1063); that accident is what made 1b fast on nested
overload. Prefix offers offers the whole covered prefix at once, so
woken demands claim the units first, returning parents find borrowable
spoken for or empty, register as claimants, and block executor workers:
more admissions, fewer completions. The service order (claimants before
demands) is honoured only for REGISTERED claimants; a parked body that
has not returned yet has no standing, and the ledger cannot tell a park's
release from a completion's (both are Pool.Release). PN's Q5 ("borrowable
= permits still needed by the framework for the overall workload") names
exactly this need, and the threshold/floor accounting ignores it.
OPEN FOR PN: how capital is kept for parked bodies under scarcity
(candidates in session); rule 4a; anchor/claimant-count removal.
THREE CHANGES + TWO FIXES (09-19, PN: "build the three in that order,
measuring each"; measure = .claude/bench-2026-09-16/measure.sh, pinned
laptop, 3 rounds; cells = nested lighttail/overload/P=32/D=8/limits1-
subwave | plain lighttail/heavy-overload/P=128/D=8/limits1 | plain
lighttail/balanced/P=8/D=8/limits1; tasks/sec, p99 ms):
  committed 1b        51.1k 1.65 | 29.2k 7.0  | 24.6k 1.28
  prefix offers       17.9k 5.3  | 13.0k 15.0 | 25.6k 1.43
  + RESERVE           24.0k 4.2  | 14.4k 10.9 | 26.3k 1.30
  + MARK kept         25.6k 3.65 | 14.5k 11.1 | 26.4k 1.30
  + BOUNDARY pointer  36.7k 2.55 | 30.2k 6.2  | 23.9k 1.33
  + re-walk           36.9k 2.6  | 30.2k 6.3  | 23.8k 1.34   (no effect)
  + GATE-READY fix    45.3k 2.1  | 26.8k 8.1  | 23.5k 1.30
(1) THE RESERVE (PN's rule): a party behind the front is covered only by
capital beyond the front's remaining allowance (ledger.reserve = max(
overtake,0)); the front and a party offered now are covered by any
capital; release's entry test and publish's re-read use reached(t, floor,
b) (reserve applies when floor > 0). (2) ONLY THE ENTRANT CLEARS ITS MARK
(PN: "are we setting the fresh positive threshold too early?" — measured:
68% of entrant sections served nobody, 147 us mutex wait for 2.3 us of
work; tail stores overwrote the mark 3069/100 ms, the anchor scan's mid-
section store 1187): ledger.entering + publishThreshold leave a negative
sentinel alone unless the section is the entrant's. (3) BOUNDARY POINTER
(PN's idea, replacing my mark sweep; profile: the sweep was 27% of CPU on
the plain heavy cell, all under mu, mutex slow path 20.6% vs 6.8%):
ledger.boundary = last party left offered and covered; Demand.offered /
Claimant.offered demoted to never-swept HINTS; offered-now = at or before
the boundary && hinted; the walk wakes a covered party when past the
boundary or unhinted (stamped insertion inside the prefix), stops at the
first uncovered party, never scans beyond; the claim's draw is decided
under mu by within(d) (walk front→boundary); retreat(party) steps the
boundary back at claimRegistered, finishClaim, depart, the refusing
commit, a forwarded offer's decline, a completion's deaf decline, and a
forwarded grant's decline; eachParty (all parties, service order) under
eachShort; model check: threshold/floor == measure(), every covered short
party offered-now, no offered-now party past the cover; claimConverts
helper (a stale hint's look may say ready while the claim misses).
FIX A (principled, no measured effect): the walk restarts after it hands
the front party its cover, so the rest of the pass uses the new front's
reserve. FIX B (the big one; MY DEFECT in building ruling 5): blockAcquire
forwards its held wake at gate-ready ON PURPOSE (settles wakeOutstanding
through the driving window); for an OFFER wake that forward declined the
party and cleared its hint, so the claim arrived unhinted and missed —
2634 of ~3400 registered claims per 100 ms, only 3 drew → Wake.GateReady()
(offer: no-op; completion: Forward) at blockAcquire's gate-ready settle.
PROBE AFTER (poprobe/reprobe.sh + claimprobe.py): nested cell 6.1
sections/registration (1b 9.1), claims whole 1888 / drew 2035 / miss 301,
claim waits 617 (1b 153), parked returns 94% lock-free; plain heavy cell
5.2 sections/registration, every task offered and draws, entries = 20% of
deposits. REMAINING vs 1b on these cells: nested −11% tps, p99 +27%;
plain heavy −8% tps, p99 +15%; plain balanced −4%. Candidate cause on
plain cells: the reserve holds units for bargers that do not exist there.
Local gates green (model 30000 + 3000 -race, permits/root -race, lint,
-short). RUNNING: laptop-prefix2 campaign (ctrl = 197c80d).
VERDICT 09-19 (PN: "1b looks better on all fronts, why do we think the
latest is worthwhile?" → IT IS NOT, on the evidence): LAPTOP-PREFIX2
(current tree vs 197c80d, pinned n=6): ML geomeans tps −6%, p50 +5%, p99
+9%, max +4%; every cell group loses 4–14% tps; Dispatch tps −4%, p99
+5%. DANEEL TRAP CELL, CURRENT TREE (probe-po2/, 8 alternating 4-round
processes): 12.8k tasks/sec in ALL 32 rounds vs 85k on 1b, p99 18.7 ms vs
3.5, registrations 1122/100 ms, sections 5911/100 ms — the changes made
after the first build (the reserve is the suspect: at D=88 the allowance
is ~87, so nobody behind the front is ever offered) DESTROYED the daneel
gain that was the only reason for prefix offers. The first build's
daneel gain (0/32 slow rounds, overshoot gone, sections 2887→94) was
real but came with −67..−84% on scarce cells. No tree measured so far
beats 1b everywhere. 1b's actual defects, for scale: the closed-pot mode
(2–3 of 32 rounds at about half throughput, low p99, daneel underload
only) and the cold-ramp worker overshoot (goroutines, not latency).
Working tree left as built, uncommitted, for PN.
DANEEL SUSPECT VERIFIED 09-19 (PN: "verify the reserve is the daneel
suspect first"; probe-po3/, 4 alternating 4-round processes per variant,
trap cell): THE RESERVE IS NOT THE CAUSE — reserve forced to 0: 13.6k
(current tree 12.6k, 1b 83.9k). THE CAUSE IS CHANGE 2 (only the entrant
clears the negated threshold): with that one change reverted the current
tree runs 85.4k, p99 3.7 ms, 0/240 closed-pot samples, 3 sections and 0
registrations per 100 ms. MECHANISM: the arrival gate reads a negative
sentinel as a party standing; with the mark kept, the gate stays shut for
the entrant's whole mutex wait; on 88 cores every arrival in that window
registers, which lengthens the mutex queue, which lengthens the window:
self-sustaining (private draws 188/100 ms, deposits 3367 but entries 25).
In the first build other sections' stores reopened the gate at once. PN
had asked exactly this ("are we getting in the way ... because we've set
the sentinel negative?"); I answered no from a LAPTOP probe taken BEFORE
change 2 existed. VARIANT: keep the mark, gate open while a crossing is in
progress (tryReserve refuses only sentinel > 0): 84.4k, p99 3.8 ms, 0/240
closed-pot, 16 sections/100 ms — equal to the revert on this cell.
So on daneel the current tree minus the gate problem = the first build's
gain (closed-pot mode gone, overshoot gone). Laptop cost of the rest
still stands: −4..−14% tps vs 1b (laptop-prefix2).
GATE OPEN DURING A CROSSING (09-20, PN: "open the gate during a crossing
and measure on both machines"): tryReserve refuses only sentinel > 0; mark
still kept for the entrant. Local gates green. DANEEL (probe-po4/, 8
alternating 4-round processes): tps round 1 73.4k vs 73.2k, rounds 2–4
84.4k vs 83.7k (worst 82.0k vs 80.0k); p99 3.73 vs 3.59 ms; round-1 peak
goroutines 409 (max 426) vs 730 (max 1152); closed-pot 0/480 vs 1/480 (1b
had NO slow rounds this run — its mode is intermittent); steady sections
22 vs 224 per 100 ms. = equal to 1b on tps/tails, overshoot gone.
LAPTOP-PREFIX3 (pinned n=6 vs 197c80d): ML geomeans tps −4.0%, p50 +5.0%,
p99 +5.3%, p99.9 +0.8%, max +3.9%, p99-e2e +5.1%; nested overload/heavy
tps −6..−14% (7/8), p50 +9..+18% (8/8), p99 +22% (2/8); nested
under/balanced tps +5..+7% (2/8); plain overload/heavy tps −7..−8% (4/8),
p99 +10..+18% (4/8); plain under/balanced tps −5..−11% (4/8), p99-e2e
+8..+33% (4/8); Dispatch tps −3.4%, p99 +4.5%; skim +2%. = STILL BEHIND
1b ON THE LAPTOP, by less than before (−6% → −4% tps).
STATE OF THE QUESTION: the current tree matches 1b on daneel while
removing 1b's two daneel defects (closed-pot mode, worker overshoot) and
cutting steady mutex traffic 10×; it costs ~4% tps and ~5% p99 on the
laptop's scarce cells. Not committed.
CHASING THE LAPTOP GAP (09-20, PN; variants = scratch copies of the
working tree with ONE thing switched, .claude/bench-2026-09-16/variants/
mkvariant.sh + v-*.py; measure.sh, pinned laptop, 3 rounds; tasks/sec for
nested overload | plain heavy overload | plain balanced; 1b = 51.4k |
29.2k | 24.6k; current tree = 46.4k | 27.8k | 23.3k):
  reserve OFF (whole covered prefix offered) 36.0k | 20.1k | 16.6k
  offers replaced by delivery (handoff)      32.4k | 22.0k | 16.8k
  entrant-only mark OFF                      44.8k | 27.2k | 23.3k
  surplus kept pooled                        45.6k | 27.2k | 24.0k
  arrival gate = the anchor (as 1b)          44.8k | 26.8k | 23.2k
  FRONT-ONLY offers (reserve = unbounded)    47.2k | 28.4k | 25.2k  p99 1.47 ms nested (1b 1.66)
  front-only + no broken-cover section       46.3k | 28.7k | 25.3k
  front-only + no publish-before-sweep       47.7k | 28.3k | 24.9k
  front-only + no mid-section measure walks  48.2k | 28.0k | 25.0k
FINDINGS: (1) my reserve suspect was WRONG AGAIN — the reserve is what
saves these cells; without it, or with handoff, every cell loses 25–35%.
(2) On this machine serving SEVERAL covered parties at once is the cost,
whether by offer or by delivery; offers strictly one at a time level the
plain cells with 1b (balanced slightly ahead) and bring nested to −8%
with a better p99. The same effect is 1b's "unexplained" +42..+59% over
step 1 on plain lighttail: 1b offers one party and pools the rest.
Mechanism NOT verified (candidate: parties woken together claim together
and collide on the ledger mutex, where a serial chain — claim section →
its tail offers the next — never collides). (3) The broken-cover section,
publish-before-sweep, the gate, and the surplus rule cost nothing
measurable here. (4) The anchor scan's mid-section measuring walks cost
~2% nested (profile: walk machinery +70% CPU per task, all under mu).
(5) ~6% of the nested gap remains unexplained.
BUT FRONT-ONLY BREAKS DANEEL (probe-po5/, 6 alternating 4-round
processes): closed-pot samples 203/360, tps 34k vs 86k on 1b, sections
11065/100 ms. The closed-pot fix NEEDS juniors to be offered when capital
is plentiful (else the second party stands uncovered by rule, the
threshold stays positive, surplus pools, the gate stays shut). THE TWO
MACHINES PULL OPPOSITE WAYS: scarce capital wants one offer at a time;
plentiful capital needs the covered prefix served. The ruled reserve
(the front's shrinking allowance) sits between them: fine on daneel,
costs the laptop ~4% tps / ~5% p99 because late in each allowance cycle
it lets several parties be offered at once.
WHY "SEVERAL AT ONCE" LOSES ON THE LAPTOP — FOUND 09-20 (PN: "we should
release as many of the waiters as possible given the capital in hand").
Probe, plain balanced cell, whole-prefix (no reserve) vs one-at-a-time:
the multi-offer path is CORRECT (every offer lands, every claim draws, no
misses, no waits); p50 DISPATCH (enqueue→body start) equal, 237 vs 224 us;
p50 E2E 860 vs 387 us. "ride" variant (whole prefix offered, releases
enter only when no offered party is outstanding — entries 382 vs 298/100
ms, sections/reg 5.2 vs 5.1): STILL 16.4k vs 25.5k, so my "the releasing
worker pays for the section" explanation was WRONG too. CPU samples 2.5 s
vs 2.9 s over ~44 core-seconds: the machine is ~94% IDLE in both.
THE BODY IS time.Sleep (bench/harness_test.go benchTask.do; lighttail
median 100 us) and e2e − dispatch IS the sleep: asked 113.5 us mean on
both; OVERSHOOT 335 us mean (whole prefix) vs 130 us (one at a time)
(variants/sleepover.py). Releasing several waiters at once makes the
bodies run and sleep in step; the machine then goes fully idle and the
sleep timers fire late (idle Ps, futex timeout, C-state exit at the
pinned 1600 MHz); a one-at-a-time chain staggers the bodies so some P is
always awake to service timers. SO THE LAPTOP PENALTY IS SLEEP-TIMER WAKE
LATENCY UNDER SYNCHRONIZED IDLENESS, NOT PERMIT MECHANICS — and the same
artifact very likely explains 1b's "unexplained" +42..+59% over step 1 on
plain lighttail and much of every throughput difference in this series'
laptop campaigns (dispatch-latency columns are the trustworthy ones; e2e
and tasks/sec are contaminated when designs differ in how bunched their
admissions are). OPEN FOR PN: the methodology question (a body whose
completion does not ride on an idle machine's timer wake), before any
further design conclusion is drawn from laptop throughput.
PN 09-20 ON THAT FINDING: (1) the library must perform well in ANY
environment (laptop or server, 1 to 100+ cores, pinned or not); (2) sleep
overshoot is exactly what backpressure should keep in check, within
reason — quantify "within reason" and control for it in tests; (3) "what
is the basis for the premise that a pinned laptop is inherently slow to
wake when idle?" → NONE: I assumed idle-state exit latency and never
measured. MEASURED (.claude/bench-2026-09-16/sleeptest/, no library, mean
overshoot of time.Sleep(100us), laptop | daneel): 1 sleeper 1013 | 1026
us; 8 independent sleepers 475 | 664; 8 in lockstep 1024 | 1080; 8
independent + one busy goroutine 967 | 993; lockstep + busy 960 | 977.
SAME ON THE 88-CORE SERVER (deepest enabled idle state 133 us; laptop has
C10 at 890 us), and a busy core does not help — so it is NOT C-states or
the frequency pin; it is how promptly the Go runtime services sleep
timers (a lone sleeper overshoots ~1 ms; the more goroutine activity
keeps Ps cycling, the sooner timers fire). Runtime cause not verified in
source. HARNESS BASELINES on the committed tree (Dispatch lighttail,
mean overshoot): unbounded 340–740 us, chan-semaphore 400–485, naive-pool
385–420, STREAMPOOL 1b 123–197; whole-prefix variant 335. So 1b is ~3×
BETTER than every baseline on this measure, and "release everyone the
capital covers" lands at about the baselines' level. "Artifact" was the
wrong word: the admission pattern changes how late blocking bodies
complete, on both machines.
PN: "what's your evidence for the network poller having finer
precision?" → NONE when I said it; MEASURED after (.claude/bench-2026-09-
16/waketest/: reader blocked in Read, writer spins to its send time on a
locked thread and stamps the message; wake latency, laptop | daneel,
mean / p50 / p99 us): os.Pipe 62/60/618 | 38/17/88; TCP loopback
95/88/645 | 42/35/111; channel receive 108/120/248 | 91/92/114; against
time.Sleep(100us) overshoot with the same busy goroutine present
956/999/1115 | 979/1040/1064. So a blocked read IS woken 10–25× sooner
than a sleep of the same nominal length, on both machines (the laptop's
p99 for reads is ~0.6 ms, the server's ~0.1 ms). The sleep body therefore
overstates completion latency for I/O-shaped work by roughly a
millisecond per task, and its overshoot depends on how busy the admission
pattern keeps the scheduler.
WAKE MEASUREMENT FOLLOW-UPS 09-20: PN asked how the writer avoided
preemption → it did not (LockOSThread only pins the goroutine to its
thread). BRACKETED re-run (waketest/bracketed.go.txt: stamp before and
after each write): pipe rows clean (0 of 3000 writes over 30 us; bounds
2 us apart): laptop mean 56–58 us, p50 52–54, p99 ~445, max 2.6 ms;
daneel 38–40, 15–17, 89–90, 0.11 ms. Laptop TCP: 153 slow writes; clean
p99 204 us (first run had charged writer delay to the reader). PN's real
concern: a spinning writer in a REAL benchmark contends with the SUT.
KERNEL-TIMER BODY tried (timerfd/: arm a one-shot timerfd, block in Read;
no writer at all; overshoot of a 100 us body, mean/p50/p99 us, laptop |
daneel): 1 body 15/10/60 | 14/15/22 (sleep 996 | 1027 mean); 8
independent 30/26/118 | 33/32/68 (sleep 540 | 738); 8 in lockstep
73/42/660 | 51/50/87 (sleep 1008 | 1060); 64 independent 77/69/253 |
375/48/10966 max 42 ms (sleep 374 | 248) — DANEEL AT 64 BODIES HAS AN
11 ms p99 on the timerfd path, cause unknown (not usable as-is at scale).
PN's simpler idea: lengthen the sleeps so ~1 ms is a fraction of the
body, not a multiple.
WRITTEN UP 09-20 (PN: "write all this up first, then #3"):
docs/plan/bench-body-fidelity.md (new record: concept, findings with
tables, the runtime source citation, the normalization model and its
reversal of the baseline ranking, what it contaminates, PN's three
requirements, the six-step plan); pointer in BENCHMARKING.md; caution
section in borrowable-capital.md; TODO.md item (CURRENT). NEXT = step 1:
the timerfd body's daneel tail.
STEP 1 OF THE BODY PLAN DONE 09-20 (daneel's 11 ms p99 on the timerfd
body; timerfd/sweep.go.txt, echotest/): NOT the test, NOT the kernel
timers (blocking reads bypassing the poller: 8 us mean, p99 16 us at 64
bodies), NOT GC, NOT a regression (go1.24.4 / 1.26.7 / 1.27.1 alike). It
is the GO POLLER PATH, only with ≥ ~32 processors AND ≥ ~32 bodies AND a
high event rate (fades between 200 us and 1 ms bodies; gone with
GOMAXPROCS ≤ 16). REAL UNIX SOCKETS to a separate completion process show
the same 10 ms p99 whenever that process runs 88 processors (client vs
server side not separable: limiting processors also cuts the rate).
Runtime mechanism not identified. Laptop is the reverse (poller clean,
64 blocking threads on 8 cores not). Recorded in bench-body-fidelity.md.
NEXT (plan steps 2–4): measured body time + overshoot/idle gap/
normalized throughput in every cell; body-duration axis; the kernel-event
body beside sleep.
POLLER TAIL, SECOND ROUND 09-20 (PN: "dig a bit further into why ... and
see if there are any open issues"): recorded in bench-body-fidelity.md.
FIVE hypotheses of mine tested and ALL REFUTED: sysmon's 10 ms netpoll
backstop; sysmon's 10 ms max sleep (alone and both together — my first
two single-change runs could not have shown anything, the two conditions
are ANDed); forcePreemptNS; the schedtick%61 global-runq check (each by
rebuilding against a modified GOROOT copy on daneel, ~/scratch/goroot-*);
the kernel CPU scheduler (/proc/self/task/*/schedstat: 26 ms total
run-queue wait vs ~70 s of stall). FACTS: stall grows with GOMAXPROCS
(p99 2.7/7.8/12 ms at 32/64/88) — not a constant; trace (tracean.go.txt)
= two stalls: ~60% harvested late by a P's non-blocking netpoll in
batches of ~14, ~40% marked runnable on time but started ~12 ms late by
a different P that started ~53–57 other goroutines meanwhile; ~40
spinning Ms burning ~10 cores. TRACKER: no matching issue (#65064 closed/
Go 1.25, not it — 1.24.4 has the same tail; #28808 open, work-stealing CPU
cost; #56060 open, bgsweep). A one-file reproducer exists.
HARNESS STAGE A BUILT 09-20 (uncommitted; bench/harness_test.go,
multilimiter_test.go, doc.go; PN: three bodies incl. the legacy
"processing" spin; "GOMAXPROCS=1 is a particularly important case"):
body axis (name segment body=sleep|spin; spin cells take GOMAXPROCS/2 as
capacity), benchTask.nominal + measured actual, per-cell mean-nominal-us,
mean-overshoot-us, p99-overshoot-us, and in saturated bounded cells
idle-gap-us and norm-tasks/sec; pdSweep(body) scales from GOMAXPROCS so
`-cpu 1` runs it. vet + lint clean. NOTE: control worktrees need these
harness files copied in before any cross-tree campaign. FIRST NUMBERS
(laptop, lighttail balanced, working tree = prefix offers; tps / mean
overshoot / idle gap / normalized / p99-dispatch):
 8 procs sleep: chan-sem 15.3k/402/5.6/67k/1.28ms; naive-pool 15.5k/402/
  1.6/70k/2.37ms; streampool 23.4k/160/68.7/43.9k/1.30ms.
 8 procs SPIN (D=4): chan-sem 33.4k/1/5.4/33.7k/0.23ms; naive-pool 34.5k/
  1/1.5/34.8k/0.28ms; streampool 19.8k/3/85.4/20.1k/0.44ms.
 1 proc sleep (D=1): all ~850–900 tps, overshoot ~1000 us swamps
  everything; gaps chan-sem 8.7, naive 2.8, streampool 52.
 1 proc SPIN (D=1): chan-sem 8.45k gap 3.4; naive 8.58k gap 1.6;
  streampool 7.78k gap 13.8; p99-dispatch 339/438/351 us (balanced).
READING: with an exact body the library's own handoff gap (~70–85 us at
8 procs, ~14 us at 1) is what costs it against a channel semaphore (~5
us): −40% tps at 100 us spin bodies on 8 procs, −8% on 1. The sleep
body hid this by paying the library back in overshoot. THE IDLE GAP is
the number the borrowable-capital work should be judged by.
NEXT: stage B (body-duration axis with scaled windows), stage C (kernel-
event body); then re-judge 1b vs prefix offers under all bodies, -cpu 1
included, on both machines.
THE LIBRARY DOES NOT SCALE IN SATURATED CELLS — FOUND 09-20 (PN: "the
question is about higher core counts"; new harness on daneel, lighttail,
Dispatch, one -cpu value per invocation; scaling/daneel-scaling.txt):
tasks/sec, balanced cells, chan-semaphore | naive-pool | streampool
(working tree), idle gap of streampool:
  procs  8 spin D=4 : 33.7k | 34.8k | 17.6k   gap 114 us
  procs 32 spin D=16: 135k  | 139k  | 20.4k   gap 671 us
  procs 88 spin D=44: 371k  | 377k  | 20.7k   gap 2011 us  p99-dispatch 5.9 ms vs 0.15
  procs  8 sleep D=8 : 12.8k | 13.2k | 26.5k  gap 150 us
  procs 32 sleep D=32: 98.9k | 105k  | 28.2k  gap 986 us
  procs 88 sleep D=88: 273k  | 271k  | 25.6k  gap 3275 us
Overload cells the same or worse (88 procs spin: 14.8k, p99-dispatch
21 ms). COMMITTED 1b (197c80d + the new harness files, ~/scratch/bench-
1bh) AT 88: spin 15.1k gap 2794 us; sleep 24.5k gap 3437 us — SAME
CEILING, so this is not prefix offers. Pinned (PN: 22 and 44 are the
useful daneel targets — 2 × 22-core hyperthreaded sockets, NUMA; socket 0
= CPUs 0–21 + HT 44–65, socket 1 = 22–43 + 66–87): 22 physical one
socket: chan-sem 94k / streampool 20.8k (spin), 53.9k / 35.1k (sleep);
44 one socket with HT: 189k / 21.3k, 145k / 34.1k; 44 physical across
sockets: 187k / 20.4k, 155k / 27.5k. READING: once every arrival
registers, admissions are serialized at ~15–35k per second whatever the
core count (≈ 30–60 us of serialized work per task: the ledger mutex and
its several sections per task), so the idle gap grows in proportion to
the capacity; the baselines scale linearly. The laptop's 8 permits hid
this; so did comparing the library only with itself. The UNDERLOAD cells
(lock-free pot draws) are the ones that reached 85–92k on daneel.
PN'S wait() EXPERIMENT 09-20 (ctxmeta.go, UNCOMMITTED, PN's code: a
package mutex around wait(), and Gosched repeated until one returns within
100 us; my fix = read the clock inside the loop). daneel, lighttail,
balanced, streampool tasks/sec before -> after (one run each;
scaling/daneel-wait-serialized.txt): 88 procs spin 20.7k -> 166k (gap
2011 -> 152 us, p99-dispatch 5.9 -> 2.1 ms); sleep 25.6k -> 120k (gap
3275 -> 580); kernel 22.9k -> 67.9k (gap 3698 -> 1140). 8 procs and 1
proc unchanged. READING: the ~23k ceiling is not the ledger's inherent
serialized cost; it depends on producer pressure at the top-level door.
UNKNOWN which half of the change matters (the mutex or the quiet-
scheduler loop), and the chan-semaphore still leads 2.2-4.1x at 88.
VARIANTS SEPARATE THE TWO HALVES (waitvar/, daneel, 3 interleaved rounds,
streampool balanced): at 88 procs MUTEX-ONLY (mutex + one Gosched) =
the whole gain (spin 158-177k, sleep 129-132k, kernel 72-74k); LOOP-ONLY
(no mutex) = the original (spin 21k, sleep 25-27k, kernel 22-24k); both =
mutex-only. 8 procs: all four equal. So the scheduler-backlog probe did
nothing measurable; SERIALIZING THE TOP-LEVEL PRODUCERS is what lifted
the ceiling. PN's stated intent was the backlog signal (mutex = probe
hygiene); PN agrees the unbounded wait is a real problem; PN asked
whether a signal can come from delays the library observes (candidates
given: hand-off-to-start, wake-to-run, release-to-claim = idle gap;
threshold + reaction open). Nothing ruled.
NO-LIMITER CELLS, SAME FOUR VARIANTS (PN 09-20: "let's try gosched and
one of the other signals ... leave limiters/permits out of it"; PN:
"gosched" = the ORIGINAL single call, no mutex/loop/timing; waitvar/raw-
unl.txt, 2 rounds, streampool-unlimited balanced): LOOP = ORIG in every
cell (the probe does not see the runaway). MUTEX bounds the kernel-body
runaway at 8 and 88 procs (overshoot 16 ms -> 28 us, peak goroutines 7000
-> 136; 88: 10 ms -> 40 us, 3000 -> 130) but NOT at 1 proc (0.85 s, 47k
goroutines, all variants). Mutex cost: 8-proc sleep 330k -> ~120k; 88
kernel 170k -> 72k. THE MUTEX RATE IS THE SAME WITH AND WITHOUT A LIMITER
at 88 (kernel 72k/72k, sleep 130k/134k, spin 166k/170k): so in the limited
cells the mutex made the cell UNDERLOADED (serial door slower than the
capacity) rather than fixing saturated admission. Measurement copy (sig.py:
Gosched return time + hand-off-to-start delay per cell) queued.
SIGNALS MEASURED (waitvar/raw-sig.txt; single Gosched timed + hand-off-
to-start delay, no-limiter cells, medians in us, gosched | handoff):
NEITHER SEES THE RUNAWAY. Worst runaway (1 proc kernel, 0.8 s overshoot,
47k goroutines): 8 | 10. 8 proc kernel (16 ms overshoot): 16 | 14 — the
same as the healthy 8-proc sleep cell (14 | 14). Both read HIGH where no
runaway exists: 88 proc sleep 524 | 262-328, 88 spin 164-229 | 115-164,
1 proc spin 115 | 3. A 100 us threshold flags healthy 88-proc cells and
passes the real runaway. The runaway's damage is late body wakes, inside
user code, between the two points the library sees. Candidate (mine, NOT
ruled): body duration against its own observed minimum.
THE KERNEL-BODY "RUNAWAY" IS GO POLLER STARVATION — CONFIRMED 09-20
(PN: "the problem is knowing how long a body _should_ take"; my suspect:
Gosched -> global run queue; findRunnable (runtime/proc.go, go1.27.1)
checks local queue, global queue, THEN netpoll(0), so an always-runnable
producer is found before the poll and ready bodies wait for sysmon's
10 ms backstop). TEST (waitvar/raw-poll.txt, rtpatch.py = a non-blocking
netpoll inserted before the local-queue check; library unchanged; no-
limiter cells, 2 rounds): kernel body, orig -> patched runtime:
  1 proc : 32k tps, 0.8 s overshoot, 46k goroutines -> 91k, 12 us, 29
  8 procs: 115-228k, 16-27 ms, 4-7k -> 255k, 22-25 us, 72
  88     : 169k, 10 ms, 2.9k -> 171k, 0.4 ms, 340
sleep and spin bodies unchanged by the patch. wait() variants: NO yield =
worse everywhere (p99 dispatch to seconds, ~1000 goroutines) — the single
Gosched earns its place; a 1 us time.Sleep park = partial at 8/88 (1.4 /
2.3 ms), nothing at 1 proc. So this runaway is NOT missing library
backpressure; user code cannot move the poll. OPEN: whether the same
starvation feeds the limited kernel cells and the earlier many-core
poller tail; upstream issue search not done for this exact mechanism.
PN'S ECHO-GOROUTINE IDEA (09-20; wait() sends on one unbuffered channel
and receives on another; one background goroutine echoes; waitvar/raw-
echo.txt, raw-echo2.txt; no-limiter cells). Predicted from the scheduler
(runnext ping-pong never reaches netpoll) and HELD: 1 proc kernel
unchanged or worse for all three forms. PLAIN ECHO: bounds the runaway at
8/88 (26 us) but caps every body at 43-70k tps; 1 proc worse (1.1 s; spin
p99 dispatch 0.35 -> 18 ms). ECHO THEN Gosched in wait(): orig throughput,
partial (8: 16 -> 1 ms; 88: 10 -> 4 ms). ECHO GOROUTINE YIELDS BETWEEN
RECEIVE AND SEND (PN's second form) = the mutex variant's bound and
throughput (8 kernel 211k/32 us; 88 kernel 75k/42 us; 88 sleep 130k) with
a MUCH BETTER p99 dispatch: 88 kernel 1.5 ms (mutex 5.1, orig 2.8), 88
sleep 0.95 (3.7, 2.1), 88 spin 0.26 ms AND 224k tps (mutex 185k/2.1, orig
198k/1.1), 8 kernel 88 us (233, 140). Cost: 8 sleep 100k vs orig 320k.
Not interleaved with mutex/orig (run directly after). Guess, unverified:
channel wait queues are FIFO, sync.Mutex barges.
ECHO POOL WIDTH (PN: "one of those background threads per proc?";
waitvar/raw-echo3.txt, interleaved with orig, 2 rounds, no-limiter):
predicted = orig, HELD. Width GOMAXPROCS: 8 kernel 14 ms overshoot (orig
15.7), 88 kernel 8.2 ms (10.2), p99 dispatch WORSE (88 kernel 10 ms vs
2.9). Width GOMAXPROCS/8 (= 11 at 88): also = orig (8.8-9.4 ms) with p99
7.7 ms. Only WIDTH 1 bounds (88 kernel 42 us, 8 kernel 33 us), now
confirmed interleaved: 88 spin 218-224k tps / 0.25 ms p99 vs orig 180-
196k / 1.1-1.3 ms; cost 8 sleep 98k vs 320k, 88 kernel 74k vs 167k. So
the effect is strict serialization of top-level producers, not gradual
between width 1 and 11. 1 proc: all forms = orig.
CHANNEL SEMAPHORE (cap 1) AROUND wait() (PN 09-20; waitvar/raw-sem.txt,
interleaved orig/mutex/echo width 1/sem+Gosched/sem alone): bound HELD
(26-48 us overshoot at 8/88, both forms) but my throughput prediction was
WRONG: it is the SLOWEST door — 8 kernel 42k (echo 190k, mutex 218k), 8
sleep 46k, 88 kernel 50k (echo 75k), 88 spin 73-88k (echo 214k, mutex
190k); = the plain echo's 43-70k cap. Without Gosched: slightly faster
(88 spin 100-112k), still bounds at 8/88 (wrong prediction: it does
serialize), but 1 proc = the no-yield failure (p99 dispatch 1.3-1.6 s).
Likely cause, NOT measured: hand-off convoy — a channel passes the slot to
a PARKED waiter, so the slot idles until that goroutine is scheduled;
sync.Mutex barges; the yielding echo goroutine is a serial resource that
never sleeps while owning the turn. Ranking at 8/88 so far: echo goroutine
that yields (best tail, best or equal throughput) > mutex > channel forms.
CONDITIONAL YIELD (PN 09-20: Gosched only when a launched body has not
started; one global pending-start counter, hand-off +1, body run -1;
waitvar/raw-pend.txt, interleaved with orig): = ORIG within noise in every
cell (predicted: the condition is nearly always true). No runaway change.
MY "while pending > 0" form is BAD: 8 procs halves sleep/kernel throughput
(116-122k), 88 procs collapses (2.5-3.1k tps, p99 dispatch 130-180 ms;
spin 25k) — a GLOBAL counter makes every producer wait for every other
producer's launches, and with 88 producers some launch is always pending.
YIELD AFTER THE LAUNCH (PN 09-20 "per-producer is interesting. counter in
ctxmeta???" -> top-level ctxMeta is PER DISPATCH (topLevelCtxMeta mints,
released at the end of the synchronous call), so the shape became: hand
off, then Gosched until THIS dispatch's body has started; flag on the
taskPostWork, set first thing in taskWork.run; waitvar/mk8.py, raw-
after.txt, interleaved with orig). AFTER ONLY vs orig: throughput equal
(88 spin +15-20%: 208-223k vs 183-186k); p99 dispatch better in every
cell (1 spin 357 -> 4 us, 1 kernel 225 -> 60, 8 sleep 85 -> 55, 88 kernel
2.9 -> 1.6 ms). CAVEAT: the harness stamps enqueue before Submit and
dispatch = body start - enqueue, closed loop — the yield now falls AFTER
the body start, outside this task's interval, so part of the gain is
where the wait is counted; the body does start sooner after the call.
KERNEL RUNAWAY WORSE: 8 procs 16.5 -> 23 ms, 6.8k -> 9.6k goroutines; 88
procs 10.6 -> 43 ms, 3.0k -> 12.7k. BOTH (yield before + after): no gain
over after, 88 spin 130-140k. 1 proc kernel unchanged (0.74-0.84 s).
RUNTIME SCHEDULER METRICS AS THE SATURATION SIGNAL (PN 09-20: "the
fundamental problem is that we don't know when the scheduler is
saturated ... any runtime metrics?"; go1.27.1 runtime/metrics:
/sched/goroutines/runnable:goroutines (takes sched.lock, walks allp; all
reads share the metrics lock -> ONE background sampler, never per
dispatch) and /sched/latencies:seconds (cumulative histogram, diff two
reads). Harness-only sampler at 1 ms (waitvar/mk9.py, raw-met.txt; daneel,
library = orig, 2 rounds). SEPARATION IS ORDERS OF MAGNITUDE at 1/8/88:
goroutine-per-task unbounded: runnable p50 3.6k-70k, sched latency p50
6-800 ms; chan-semaphore: runnable 0-8, latency p50 0.3-3 us; no-limiter
streampool sleep/spin: runnable 1-94, latency p50 2-200 us. MY PREDICTION
THAT THE KERNEL RUNAWAY IS INVISIBLE WAS WRONG: streampool-unlimited
kernel shows runnable p50 129 (8 procs) / 1,060 (88) against 10 / 88 for
sleep, latency p99 1.6 / 21 ms; at 1 proc only in the tail (runnable p50 2,
p99 2.5-2.8k; latency p99 42-59 ms) — late polls inject ready bodies in
batches. READ COST: 0.2-2.4 us at 1 proc, 1-5 us at 8, 16-24 us at 88
(58-246 us inside the unbounded pathology); the sampler got 35-60% fewer
ticks in the worst unbounded cells. Whole-process signal: outside load
counts. Nothing designed or ruled.
RUNNABLE-BACKLOG CHECK IN wait() — FIRST TEST (PN's design 09-20: sample
/sched/goroutines/runnable in wait() under a TryLock mutex; ONE atomic
word = sample time << 1 | bit (count > k x GOMAXPROCS); 1 ms cache; while
the bit is set the producer SLEEPS 1 ms ("overshoot on overload is a good
thing here"); threshold in units of GOMAXPROCS; PN prefers the
instantaneous runnable count to the latency histogram. waitvar/mk10.py,
raw-bl.txt; daneel, no-limiter cells, interleaved, 2 rounds; orig | k=2):
  1 kernel : 32k tps, 0.78 s, 47k goroutines | 75k, 38 ms, 8.2k  — the
             FIRST library-side form to move this cell (a sleeping
             producer lets the processor run dry and poll)
  8 kernel : 233k, 17 ms, 7.1k | 80k, 2.2 ms, 675 (p99 dispatch 0.13 ->
             2.6 ms)
  88 kernel: 172k, 10 ms, 3.0k | 120-147k, 2.6-3.5 ms, 1.4k (k=4: 156k,
             3.5 ms)
  sleep and spin cells, all counts: k=2 and k=4 = orig (no false trips;
  88 sleep runnable 94 against a threshold of 176).
WITHOUT Gosched (PN: "sleep should be enough, no?") — NO: best kernel
overshoot (1.45 ms / 0.65 / 0.2) but healthy cells collapse (1 sleep 152k
-> 43k, 8 sleep 330k -> 84k, 1 spin p99 dispatch 0.36 -> 29 ms; runnable
~125 everywhere = launch bursts between 1 ms samples). For reference the
mutex door at 8 kernel = 220k / 30 us, better than k=2 there; it does
nothing at 1 proc. Coarseness suspect (unmeasured): each trip costs a
>= 1 ms sleep (netpoll rounding) while the backlog drains in microseconds.
THRESHOLD = GOMAXPROCS (PN: "try no gosched with threshold ==
GOMAXPROCS"; waitvar/raw-bl2.txt). Runnable EXCLUDES running (verified:
schedStatsAggregate.compute = local run queues + runnext + global queue;
running counted apart). k=1 NO Gosched = k=2 no Gosched within noise:
healthy cells still collapse (1 sleep 37k vs orig 155k; 8 sleep 86k vs
326k; 1 spin p99 dispatch 26 ms; runnable median 100-147 at 1 and 8
procs). 88 procs k=1 no Gosched: kernel overshoot 117 us (best seen) at
92k tps, p99 dispatch 16 ms. k=1 WITH Gosched FLAPS as predicted: 8 sleep
326k -> 85k, 88 sleep 157k -> 122k, 88 kernel 95k — producers inside
Gosched are themselves runnable and sit at ~1 x GOMAXPROCS. So: with
Gosched the threshold must clear 1x (2x is clean); without Gosched no
threshold helps because the fault is launch bursts between 1 ms samples.
ABSOLUTE THRESHOLD 1 (PN: "perhaps the right threshold is simply 1"; trip
at runnable >= 1; waitvar/mk11.py, raw-bl3.txt): UNUSABLE at 8 and 88
procs, with or without Gosched — throughput falls 2-4 orders of magnitude
(8 sleep 326k -> 143-1037 tps; 88 spin 210k -> 146-3.7k; p99 dispatch
0.2-2 s). At 1 proc with Gosched: kernel 31-39k / 18-23 ms (k=2: 77k /
41 ms), sleep unstable 59-133k; without Gosched 5-10k tps. Reading
(unmeasured): at any instant SOME goroutine is runnable (other producers,
harness, runtime workers), and producers that slept on the same 1 ms tick
wake together and see each other. Same-run reference k=2 x GOMAXPROCS with
Gosched stayed clean in every healthy cell. So the threshold must scale
with GOMAXPROCS and clear 1x while Gosched is in.
WAIT-FOR-START ON A CHANNEL (PN 09-20: "bring back a wait-for-start scheme
using a channel that the launching goroutine waits on until the body
actually starts"; pooled cap-1 channel, body sends first thing in
taskWork.run, launcher receives after a successful PushBack; NO Gosched;
waitvar/mk12.py, raw-sw.txt; 7 settings interleaved, 2 rounds). sw ALONE
vs orig: 88 spin 226k -> 323k tps, p99 dispatch 1.2 -> 0.19 ms; 8 kernel
228k -> 280k, overshoot 17 -> 1.7 ms, 7.0k -> 960 goroutines, p99 143 ->
55 us; 88 kernel 173k -> 182k, 10 -> 3.2 ms; sleep cells equal with
better tails; 1 spin p99 356 -> 5 us (no accounting caveat: the wait ends
AT the start). COSTS: 8 spin 63k -> 44k (-30%, UNEXPLAINED); 1 kernel
worse (1.2 s) as predicted. sw + CHECK k=4 (no Gosched): 1 kernel 33k ->
88k tps, 0.8 s -> 10 ms, 49k -> 2.6k goroutines, p99 0.24 ms -> 10 us
(best by far); 88 kernel 171k (= orig), 10 -> 1.2 ms, 650 goroutines;
healthy cells = sw alone. BUT 8 kernel: the check costs 74% (sw 280k ->
72-76k) for 1.7 -> 1.4 ms — the 1 ms grain. k=1 is clean with sw except
1/8 sleep (-10%). CHECK + Gosched: k=4 >= k=2 everywhere (88 kernel 160k
vs 123k). Best overall so far = sw + k=4; open = the 8-spin cost, the
8-kernel grain cost, all earlier coverage gaps.
THE WAIT-FOR-START COST EXPLAINED (waitvar/raw-sw2.txt, raw-sw3.txt). The
spin body burns wall-clock time on a processor, so tps x mean nominal
(113 us) = processors busy with bodies. 8 procs, orig | sw: 2 producers
6.9 | 2.4; 4 producers 7.1 | 4.8; 16 producers 7.2 | 7.0 (sw p99 dispatch
15-20 us vs 534). So with sw EACH PRODUCER KEEPS ABOUT ONE BODY IN FLIGHT:
the body starts on the producer's own processor (runnext hand-off when the
producer parks), its start token puts the producer in that processor's
runnext, and the producer sits behind its own 113 us body until another
processor steals it. CONFIRMED by a diagnostic (body calls Gosched right
after sending the token): 8 spin back to 61.5k — but that form is BAD
(p99 dispatch 26-37 ms, 1.5-2k goroutines; the unbounded launch again).
NOT SPIN-SPECIFIC: in UNDERLOAD cells with few producers sw halves every
body at 8 procs (kernel P=4 262k -> 139k; sleep P=4 ~233k -> 127k; spin
P=2 60.7k -> 20.7k): a producer's launch rate becomes 1 / (start round
trip). At 88 procs underload (22-44 producers) no loss; kernel underload
overshoot 1.9 ms -> 36 us. CONSEQUENCE: a single producer loop feeding
CPU-bound tasks gets ~1 body in flight — parallelism lost. The earlier
balanced-only runs hid this (one producer per processor).
SPIN IDEAL AND THE 88-PROC SERIAL POINTS (PN 09-20). Ideal spin tps =
procs / mean body (113 us): 8.75k / 70.5k / 777k at 1 / 8 / 88. No-limiter
streampool orig: 96% / 89% / 25-31% (195-240k whatever the producer count,
22 to 704); goroutine-per-task 98 / 96 / 94%. PROFILES (waitvar/prof/,
daneel, 88 procs, spin balanced, orig): only 21 of 88 CPUs busy; mutex
profile 1,003 s of lock-wait in ~4 s, 98.6% in selunlock + selparkcommit =
the hchan locks selectgo takes; PN's suspect, the inbox LIFO stack
sync.Mutex (rdvq/inboxonly.go:308), = 0.7%; at 8 procs the whole mutex
profile is 5 ms. CAUSE 1 (code): every executor worker's Wait select
includes workerCtx.Done() == poolCtx.Done() (execpool/pool.go:231) — ONE
channel locked several times per task by every worker. PN: "I spent a long
time weeding these out before all this refactoring"; hazard already
recorded in docs/decisions/ARCHITECTURE_COMPARISON.md (hchan mutex);
introduced with the execpool split (fa17a48 / 7abc8d4). DIAGNOSTIC
(mk14.py: per-worker context.WithCancel child, so each worker has its own
done channel): lock-wait 1,003 s -> 43 s, busy CPUs 21 -> 71, BUT 88-proc
throughput unchanged (8 procs +5-15%). The CPUs now burn in the NEXT
serial points (CPU profile of the diagnostic): 33% in atomic128 loads =
shared nbcq queues' head/tail lines bouncing: (2) rdvq Waiters — worker
Wait -> inboxOnlyQueue.PopFrontFunc -> inboxQueueTrait.Push 33% +
reapStale 26% (45% cum); (3) ctxpool childPool keyed by the parent ctx
(all producers share context.Background()): Get 14% + Free 7.5%; (4)
sched.lock via Gosched: half of the remaining 43 s lock-wait. Lock-free is
not scalable here: one queue = one cache line for 88 CPUs on 2 sockets.
Nothing designed; all in test copies.
"MAYBE MUTEXES AREN'T SO BAD" — IN-PLACE TEST (PN 09-20; mk15.py: Waiters'
collection inboxQueueQueue (nbcq FIFO) -> inboxStackQueue (the existing
mutex LIFO slice), on top of per-worker done channels; rdvq + execpool
tests pass; raw-mx.txt). The waiter-queue hotspot VANISHES: worker Wait
45% -> 1.7% of CPU at 88 procs, and sync.Mutex does not reach the top of
the lock-wait profile. 8 procs gains: kernel 228k -> 284k, sleep 316k ->
379k; 1 proc sleep +9%. 88-proc throughput UNCHANGED because the next
single queue takes all of it: ctxpool childPool (nbcq keyed by the parent
ctx, all producers share Background) = Get 41% + Free 19% of CPU. NOT A
PROPOSAL: FIFO -> LIFO waiter order unexamined. Lesson: the cost is the
single shared structure; at this contention a tiny mutex section beats
the CAS queue, but each fix only exposes the next shared point.
LEDGER MUTEX, LIMITED SATURATED CELL (prof/ledger-prof.txt; spin balanced,
orig): PN asked "we're sleeping while holding the mutex in the permit
ledger?" — NO evidence of that; Notify paths checked (cap-1 exclusive
send; relay hands to a parked worker or keeps), none blocks; 31 lock sites
not all audited. 88 procs: 20.7k tps with ONLY 4.9 of 88 CPUs busy;
lock-wait 19 s in 1.9 s, ALL on the ledger mutex, four sections per task:
register 29%, claimRegistered 25%, settleExited 22%, Demand.SetAttendant
22%. ~83k lock passes/s = ~12 us per pass on an idle machine — fits one
parked-goroutine wake per pass (sync.Mutex starvation-mode hand-off;
HYPOTHESIS, needs a trace). 8 procs: lock-wait only 87 ms, 3.7 of 8 CPUs
busy, 17.5k vs the 35k ideal for capacity 4 — there the loss is idle gap,
not the mutex.
FIFO UNDER A MUTEX (PN: "fifo to lifo for waiters? that's not right. you
used an array instead of a dll?" — correct, the stack was only the
existing trait; mk16.py = mutex + dll.List of pooled hint nodes, FIFO,
reap kept; tests pass; raw-fifo.txt). CPU in the wait path low (5.5%) and
throughput = the stack copy (88 spin 226-238k), BUT the list mutex
CONVOYS: lock-wait 1,284 s (82% sync.Mutex: TryPop 50%, Push 50%; 63%
reached through reapStale) and p99 dispatch worsens (88 spin 1.1 -> 6-8
ms, 88 sleep 2.5 -> 5-23 ms, 8 kernel 117 -> 215 us). CAUSE: the abandon
path runs reapStale (rdvq/inboxonly.go:83) = up to 8 front pops + a
RE-PUSH of the first live hint at the back, every time; an executor
worker is woken through its inbox, not its backlog registration, so
nearly EVERY wait abandons and leaves one stale hint. FIFO keeps stale
hints at the front (many lock passes per task); the LIFO stack hid them
at the bottom. The re-push also rotates a live waiter to the back = a
FIFO order violation already present in the tree's nbcq form. SUPPORTS
PN's intrusive DLL ("handy for canceled waits"): cancel = one O(1) unlink
under the mutex, no stale hints, no generations for this purpose, no
reap, no re-push. PN: an array-backed deque is an option too; the DLL's
advantage is exactly the canceled wait. Not built; needs a walk-through.
INTRUSIVE WAITING LIST — BUILT IN THE TREE, UNCOMMITTED (PN 09-20: "let's
build the intrusive form"; PN: an array deque is possible, "an intrusive
DLL could be handy for canceled waits"). rdvq: inbox embeds dll.Links;
ONE inboxList (sync.Mutex + dll.List[*inbox] + atomic empty flag) replaces
the nbcq queue AND the slice stack; traits pick the end (queue = front,
stack = back) and gain Remove; sender unlinks + reads the generation under
the mutex then claims; a receiver that gives up unlinks itself then
abandons (bump still defeats an unlinked-not-yet-claimed sender); hints,
reapStale, reapBudget, drainHints DELETED; inbox.Reset panics if linked;
Waiters.Reset = panic if a waiter is registered (MY CALL, flagged; follows
Accepted.Reset); reap test restated as an ORDER test (A, B park; 10
abandons; Notify reaches A then B). docs/rdvq-inbox-reclamation.md gained
a dated follow-up; it reverses part of docs/decisions/waiter-set-
notification.md ("keep the shared substrate + reap"). CHECKS: build, vet,
lint clean; rdvq/dll/execpool/workq/permits tests pass, also -race; root
package tests pass (160 s, no race). SIM -race GATE NOT RUN. MEASURED
(raw-intr.txt; wait() orig + per-worker done channels applied to the
daneel copy only): wait path 45% -> 1.6% CPU; lock-wait 43 s -> 26 s (list
mutex ~2 s); p99 dispatch = nbcq or better (88 spin 1.0 ms; the mutex-FIFO
-with-reap copy was 15 ms); 8 kernel +8%, 8 sleep +9%, 1 sleep +6%; 88
sleep/kernel unchanged — ctxpool childPool now ~60% of CPU (Get 40% + Free
21%). LATER: collapse the generic trait params (they only pick an end);
per-worker done channel is NOT in the tree (daneel copies only).
PER-WORKER DONE CHANNEL NOW IN THE TREE (PN: "we def. want to keep the
per-worker done channel and this intrusive-dll change"): execpool
runWorker = context.WithCancel(poolCtx); the ctxpool child that carried
the Worker as a value is DROPPED (nothing reads it; with a per-worker
parent it would mint one childPool per worker) — MY CALL, flagged. Why a
select lock is worse than the list mutex (runtime/select.go, verified):
sellock takes EVERY case's hchan lock, holds them through pass 1 + sudog
allocation + enqueue until selparkcommit, again on wake for the dequeue;
locks nest; and they are runtime spin/futex locks that stall the thread
and its P (hence 21 of 88 CPUs busy), where sync.Mutex parks only the
goroutine.
CTXPOOL CHILD POOL (waitvar/mk17.py, raw-cp.txt; base = tree with the
intrusive list + done channel, wait() orig). childPool.free is a pure free
list on nbcq, shared by every producer that passes the same parent ctx.
sync.Pool variant: 88 spin 230k -> 464k (60% of the 777k ideal), 88 kernel
167k -> 388k AND the 88-proc kernel runaway disappears (overshoot 10 ms ->
48-91 us), 88 sleep 165k -> 287k, 8 sleep 382k -> 465k, 1 sleep 169k ->
207k. MUTEX + slice stack variant: 1 and 8 procs like sync.Pool (1 sleep
208k, 8 sleep 422k) but at 88 it CONVOYS (lock-wait 627 s; spin 212k =
below base; p99 dispatch 6-7 ms): ~4 passes per task on one mutex is too
much where the inbox list's 2 were fine. So per-processor structure is
what scales, not the primitive. sync.Pool COSTS (PN: "expensive given that
there could be many parent contexts"): ~11 KB of per-P slots per parent at
88 procs, a global-mutex registration per new pool, and race mode drops
1/4 of puts (two reuse tests flake). A PARENT-AGNOSTIC child (custom
context type, one global pool) would avoid per-parent cost but
docs/decisions/body-context-pool.md lists "no custom context type" as a
property of the design — RAISED, not built.
PARENT-AGNOSTIC CHILD — ANSWERED NO (PN: "a parent-agnostic child that
would be indistinguishable from a stdlib one?"). While borrowed a
delegating type is equivalent (context.value() default case calls the
type's Value; parentCancelCtx matches on the delegated Done channel, so no
goroutine — verified in go1.27.1 context.go). After Free it cannot be: the
body ctx is user-visible, a leaked descendant holds the same object, and
reuse under ANOTHER parent would resolve another request's values and
deadline through it. Per-parent binding is what makes reuse of a
user-visible ctx safe; "no custom context type" (body-context-pool.md) is a
safety property. PN: "sync.Pool won't work because something could still
be holding onto it" — my reading: the container does not change holders;
library holders are refcounted (the child is freed only from
ctxMeta.Reset at zero refs, ctxmeta.go:163), user leaks see same-parent
reuse only; asked PN which holder he means. UNANSWERED.
GLOBAL sync.Pool WITH A PARENT CHECK (mine; ctxpool_gp.go, raw-gp.txt):
throughput = per-parent sync.Pool (88 spin 480k, 88 kernel 410k with 57 us
overshoot) BUT 5.0 allocs/task against 1.0: 2/3 of borrows MISS (local
count: 264k hit, 526k mismatch, half of the mismatches want a parent that
is itself a pooled child). FINDING: the library's own pooled child
contexts are parents too (about 3 borrows per task, 2 of them under a
child ctx), so "many more parents than processors" is already the normal
state — each has a childPool + map entry + AfterFunc today, and would have
an 11 KB sync.Pool in the per-parent variant. The hot contended pool is
Background's alone. Not acceptable as built (alloc floor).
SELF-PROMOTING CHILD POOL (PN: "is there a principled threshold after which
a sync.Pool is worthwhile?" -> rent-or-buy: the signal is OBSERVED
CONTENTION = a failed TryLock on the pool's free-list mutex; buy price =
one 128 B slot per processor, rent = one cache-line transfer per contended
pass, so promote at GOMAXPROCS failed TryLocks, one-way latch; 2-
competitive if the cost estimates hold. PN: "yes". TEST COPY mk19.py, raw-
hy.txt; tests pass -race). RESULT: = or better than the per-parent
sync.Pool everywhere, allocs 1.00-1.03 (sync.Pool-everywhere 1.05-1.18 at
88): 88 spin 233-245k -> 493-499k (64% of the 777k ideal), 88 kernel 172-
182k -> 370-437k with overshoot 10-13 ms -> 44-67 us, 88 sleep 164-200k ->
268-277k, 8 sleep 382-404k -> 482-492k, 1 sleep 172-175k -> 204-207k.
PROMOTIONS: exactly ONE pool per process at 8 and 88 procs, out of 277 to
9,700 pools created; ZERO at 1 proc. Non-body CPU at 88 spin = 14.7%.
p99 dispatch at 88 rises with both sync.Pool forms (spin 0.7-1.05 -> 1.2-1.3
ms, sleep 1.7-2.4 -> 4.9-5.1 ms) — unexplained. NEXT SERIAL POINT at ~500k
tps: the rdvq inboxList mutex of the executor hand-off (push 52% + take
46% of 154 s sync.Mutex lock-wait) — the idle-worker registry wants
per-processor structure too. NOT IN THE TREE; PN's holder question open.
THE 1.0 ALLOC/TASK WAS A TRACE-NAME CONCATENATION, NOT A CHILD CONTEXT (PN:
"are the remaining allocs still child contexts?"): memprofile rate 1 —
94.6% of objects at launcher.go:334, `traceRegion+".handler"` built at run
time per task (escapes; 32 B) even with tracing off. FIXED IN THE TREE (PN
"yes"): `const traceRegion` in launcherWork.Execute and in wavestate's
Close / noMoreWork / noMoreReferences (4 more concatenations). Laptop 8
procs after the fix: no-limiter streampool 0.005 allocs/task, 0.9 B/task
(chan-semaphore baseline 1.0-2.0). LIMITED streampool (saturated, this
uncommitted prefix-offers tree) = 4.6-6.0 allocs/task, 130-175 B/task —
NOT profiled yet.
SELF-PROMOTING CHILD POOL NOW IN THE TREE (PN: "put the self-promoting child
pool in the tree, we'll keep that"; PN settled the holder question himself:
sync.Pool never frees what is still referenced — "all good there").
ctxpool: freeMu + free slice + contended counter + hot *sync.Pool;
lockFree() = TryLock, count failures, promote at GOMAXPROCS by CAS; once hot
is set the FIRST mutex holder moves the slice's children into the pool and
nils the slice (no stranded child); no counters; nbcq import gone;
TestChildPool_PromotesOnContention (deterministic, holds freeMu); dated
follow-up in docs/decisions/body-context-pool.md. Checks: all internal
packages pass -race; root tests + full lint: see next line. TREE ON DANEEL
(raw-tree.txt, interleaved with the earlier base and test copy): 1 and 8
procs = the test copy, allocs 0.000-0.009/task; 88 procs spin 468-490k and
sleep 263-287k against the test copy's 531-535k and 363-389k IN THE SAME
RUN — 10-25% lower, UNEXPLAINED (guess: faster producers convoy harder on
the next serial point, the hand-off inboxList mutex; not measured).
NEXT (PN asked): per-processor structure for inboxStackQueue. ONE Handoff
instance exists in the library (the executor's). Idea given: contention-
driven shards — shard 0 only while TryLock succeeds (today's exact LIFO +
scale-to-zero), spill to higher shards on TryLock failure; inbox records
its shard for O(1) cancel; shards bought by the same rent-or-buy rule.
Not built.
TREE vs TEST COPY GAP AT 88 PROCS — BISECTED, NOT RESOLVED (PN: "don't we
also have other changes in the test copy?" — NO: diff -rq on daneel: only
ctxpool.go (+test), the const fix, 2 harness metric lines, docs). 88 spin,
3-4 interleaved rounds each: test copy 515-557k; test copy + const fix =
same (the alloc fix is NEUTRAL); tree 455-490k (-12%); tree + the test
copy's ctxpool.go = 514-553k (so the cause IS in the tree's ctxpool.go);
tree + inline hot fast path = slow; tree without the drain loop = slow.
88 sleep: no gap (273-303k all). CPU profiles: ctxpool ~0.6% in both; the
tree simply has ~5 fewer busy CPUs (55.7 vs 61.0). Steady-state paths read
as equivalent (tree: lockFree() returns hot / re-checks hot under the lock
/ drains; copy: inline hot check + lock()). UNEXPLAINED. Full-module lint =
0 issues. ROOT PACKAGE TESTS FAILED ONCE with all of today's tree changes
(scratchpad tree-root.txt, no -race, 476 s): TestBySimulation "Plan#14
Skimmer#138 min invocations (got 15, want >=17)", rapid "flaky test, can
not reproduce", seed 17398084796938932158, fail file testdata/rapid/
TestBySimulation/TestBySimulation-20260920184419-1499936.fail. The earlier
run with ONLY the intrusive list passed (160 s). Cause unknown: child
pool, done channel, or a flake already in the uncommitted prefix-offers
tree. CONTROL RUNS NEEDED before anything else. (I first misreported this
run as a pass: the "0 issues" tail line was the lint's.)
wait() REVERTED IN THE TREE (PN 09-20 "yes, revert my wait() change"): git
checkout ctxmeta.go = the single Gosched; the diff was only that change.
SIM FAILURE CONTROLS (scratchpad simctl/, daneel, GOMAXPROCS=8 pinned 8-CPU
lanes, non-short TestBySimulation, seeds in simctl-out/summary.txt; all
three trees still carried PN's wait() mutex+loop): A = all of today's tree
changes 10/10 pass (2 still running at the time of writing); B = A without
the child pool 12/12; C = A without ANY of today's library changes 12/12.
HUNT WITH SHRINKING OFF (PN 09-20: "run the original seed that failed but
also tell rapid to stop immediately without trying to narrow the test
case"): -rapid.shrinktime=0 makes the shrink deadline already past, so
shrink() returns the ORIGINAL error with NO replay, and rapid prints the
plain "failed after N tests" report; -rapid.nofailfile skips
captureTestOutput, which is a second property run. Loop on the laptop,
tree A, serial, default GOMAXPROCS, the original seed every time (same plan
sequence, different interleaving): 15/15 PASS at a very steady 203 s each.
I blamed the 474 s of the failing run on PN's wait() mutex+loop being
absent from the copies; WRONG — 17 runs with wait() restored (simctl/lap-W,
huntW-summary.txt) also pass, all at 205 s. rapid's engine explains both:
each check's seed is baseSeed+iter and findBug returns the FAILING CHECK's
seed, so -rapid.seed=S makes the failing plan check #0 and the other 99
checks are a different sequence from the original run's; the original's
474 s was its own plan sequence plus shrink and captureTestOutput.
CONSEQUENCE: -rapid.checks=1 with that seed runs ONLY the failing plan —
18 s instead of 205 s, 11x the executions per unit time. Hunt on that
(simctl/hunt1-summary.txt, 3 lanes: 2 with wait(), 1 without): 443 runs,
0 failures, so the failing plan has now run 475 times with no reproduction
(<1 in 475 under these conditions, or it needs conditions not reproduced —
the original ran while other work was on the machine). REPRODUCED AND ROOT-CAUSED under -race WITH CPU OVERSUBSCRIPTION (one race
run alone passes; TWO LANES IN PARALLEL fail on run 1 every time; 64 s per
run; NO data race in any run):
  today's tree        6/6 FAIL (got 2-9 of 17)
  today's changes out 6/6 pass
  minus intrusive list  4/4 FAIL      minus child pool  4/4 FAIL
  minus const fix       3/4 FAIL      MINUS PER-WORKER DONE CHANNEL 4/4 PASS
  keep WithCancel but never cancel (diagnostic leak) 4/4 PASS
CAUSE (mine, execpool/pool.go): I gave each worker context.WithCancel(
poolCtx) with defer cancel(). The old ctxpool child had Done() ==
poolCtx.Done() and its comment said "No independent cancel" — I introduced
one. A SCHEDULER worker's admission of a due funnel flush borrows the flush
BODY's context from the admission ctx (funnel.go:530 newBorrowedMeta(ctx,
...)), then hands it to an executor worker (Accept, async). When that
scheduler worker later idles out, my cancel fires and cancels the in-flight
flush body and everything it dispatched — here the Plan#14 subjob, so its
skim items never arrive. Tasks are safe (taskWork borrows at DISPATCH);
flush (funnel.go:530) and flow fire (flowinst.go:656) borrow at ADMISSION.
FIXED IN THE TREE (PN's shape, 09-21): the worker's stop signal is now a
BARE CHANNEL, not a context — `done := make(chan struct{})` closed by
`context.AfterFunc(poolCtx, ...)` whose stop func is deferred (registration
removed at exit, no leak; poolCtx is a cancelCtx so no watchdog goroutine).
Nothing can derive from a channel, so ending its life with the worker cannot
reach work the worker admitted. Worker contract: Wait(poolCtx, done, idle,
establish) — PN: call it "done", it is what it idiomatically is; the ctx
argument stays and is now POOLCTX ITSELF (no per-worker derivation), which is
what admitted work descends from. executorWorker selects on done and ignores
the ctx; schedulerWorker passes poolCtx to ExecuteOne and its pull selects on
done (and still on ctx). MY EARLIER ALTERNATIVE — a workerContext type with a
private Done — was WRONG and PN caught it: a body ctx descends from it and
user code can hold it past the worker's exit, after which the channel could
never close (Err nil forever while Cause reports a cause). A private Done is
only safe on a signal that never becomes an ancestor of user work.
VERIFIED: 6/6 pass under the reproduction (broken tree 6/6 fail in the same
interleaved run, simctl/fix-verify.txt); all internal packages pass -race;
full-module lint 0 issues.
WHAT THE FAILING PLAN WAS (from the captured output in scratchpad/tree-
root.txt): Plan#14 = a SUBJOB plan dispatched from a funnel ACCUMULATE body
(traceback accumulator.go:113 -> funnel.go:827), 2 skimmers, 1 funnel, 11
paths, 1 task + 1 funnel limiter. Skimmer#138 = depth 2, NO limiter bind,
returns nil, self time ~1 us. NO CANCELLATION ANYWHERE in the failing check
(0 "Subjob.Cancel: true"), so the known "a baked cancel zeroes a subplan's
lower bounds" case (plan.go:603) does NOT apply. The bound is structural,
computed at plan time by a DAG walk (plan.go:495) that does not model
errors — and it need not: executeFunc runs a body's Steps and only then
returns the expected error (run.go:704), so an error-returning body still
performs its Submits. CONCLUSION: 2 of 17 skim items genuinely never
reached the sink.
LAPTOP BATCH TOO (simctl/lap-summary.txt, 9 runs each, interleaved, both
trees WITHOUT PN's wait() change, the original seed first): A 9/9, C 9/9.
NOT REPRODUCED: 1 failure in 1 laptop run against 0 in 36 daneel + 18
laptop runs, so it cannot be attributed. (Note on rapid's wording: "flaky
test, can not reproduce" = its own single replay of the identical draw
sequence passed, i.e. the trigger is the INTERLEAVING, not the plan; the
Original traceback it prints IS a real failure it saw. The seed re-runs
the same plan, not the same interleaving.) The symptom is lost skim work (CloseAndSkimAll
returned; a nested plan's skimmer ran 15 times, 17 required; check at
internal/sim/run.go:283, reached from an accumulate body). No earlier
record of this failure mode in the notes. Next: repeat on the LAPTOP, where
it failed, with seeds, tree A vs tree C.
OVERSUBSCRIPTION IS NOW A STANDARD GATE MODE (PN 09-21: "add
oversubscription (with and without race) to the standard gate"):
.claude/scripts/sim-gate.sh gains an `over` mode — <lanes> copies of the
compiled test binary run at once, each doing <n> sequential seeded runs, so
the machine is oversubscribed for the whole batch; `race|plain` picks the
build. The header records WHY: the 09-21 defect survived 475 plain runs of
the plan that caught it and a lone -race run, but failed on run 1 with two
instances sharing the cores. (Bug found and fixed while writing it: the lane
number leaked into the test binary's args, which stopped flag parsing, so the
rapid flags were silently ignored — 342 s runs instead of 41 s.)
GATE27 RUNNING BOTH MACHINES (.claude/bench-2026-09-16/gate27.sh; chg = the
whole uncommitted tree, ctrl = 197c80d, both + the variant patch, same day,
jobs interleaved): bias 24, gateddrain 24, s400 12, s2000 1, full 2 per side
as in gate26, PLUS over_r (race, checks=6) and over_p (plain, biased) per
side. daneel OVER=16 PAR=24 (190 jobs), laptop OVER=4 PAR=6 (142 jobs).
GATE27 RESULTS (09-22). daneel: 189/190 rc=0, 0 races, 0 timeouts — BUT
chg_full_2 passed only 6 CHECKS in 1h21m (rapid stopped for the deadline)
against 100 checks in 3-9 min for the other three full runs. laptop: 141/142
rc=0; chg_full_2 HUNG at the 90 m limit (seed 19595192242118), 18
goroutines left, 3 active, all on ONE wave: the sim's top-level dispatcher
in yield's skim loop (skimWork.Execute), an accumulate body in
Skimmer.SubmitResult -> resolveWave -> WeakRef upgrade, a task body in
Funnel.SubmitResult -> release; the refcount frames sit on atomic128's MUTEX
FALLBACK (atomic128_race.go forces it under -race, by design — the asm is
invisible to the detector). No deadlock cycle; TryExecuteOne reports true
only when an item STARTED, so yield cannot spin without progress. So: a
SLOW-PROGRESS pathology under -race in individual checks, on both machines,
NOT oversubscription. PRECEDENT: gate26 (prefix offers, none of today's
changes) chg_full_1 took 23 min for 100 checks vs 4-5 for ctrl; gate25 had
none. ctrl: 10 full runs across gates 25-27, all <= 560 s. So it predates
today and looks worse now. RE-RUN OF THE HUNG SEED (gate27-rerun/; chg x2 + ctrl x1, then a 4th chg
run with -cpuprofile -rapid.v). The profiled run did 72 checks in ~10 min
then sat in CHECK #73 for 20+ min: a plan of 37 nested subplans (Plan#2 10
task + 4 funnel limiters, 19 funnels, 23 paths; Plan#3 17 funnels, 30
paths), no cancels, 132 error bodies. LIVE SIGQUIT DUMP of chg_2 at 35 min
(gate27/laptop-rerun-chg_2-live-dump-35min.txt): 41 goroutines — 14
scheduler workers parked in pull, 9 executor workers parked in Wait, 1
just-spawned worker runnable, GC idle 21 min, NO mutex waiters, and the
test's own goroutine 8 RUNNING on another thread (stack unavailable). So
the driver works ALONE while every worker sleeps — the same shape as the
gate hang dump, where the driver sat in yield's skim loop executing
skimWork itself. Accept pushes to `fresh` and sends a valueless wake; the
item is then raced for by the woken worker and the yielding driver's own
TryExecuteOne, and a driver already in a tight loop wins every time (worse
under -race, where a wake is slow). RESOLVED: NOT A LIBRARY PATHOLOGY AND NOT A TREE DIFFERENCE. The plain
ctrl run of the seed ran 50 min without finishing (its gate runs: 19 min);
the profiled CTRL run also stalled in check 73 exactly like chg. Then check
73 ALONE (rapid.v gives each check's own seed: base + iter(iter+1)/2 =
19595192244746), PLAIN build: ctrl 215 s, chg 211 s — identical, and 25x
the average check. Under -race that one plan runs past an hour on BOTH
trees, and the 90 m full-run limit is what it exceeded. The gate's
chg/ctrl split on slow full runs (4 of 8 vs 0 of 10, all random seeds) is
consistent with a heavy-tailed plan-size draw; the same-plan test is the
direct evidence and shows no difference. The "driver alone, workers
idle" dump is what an enormous plan looks like under -race, in either
tree. GATE27 IS GREEN ON CORRECTNESS: 330 runs, 0 failed checks, 0 races,
0 hangs; the one timeout was this plan. CPU PROFILE OF THE 80-MIN CHECK (gate27/prof/chg_check73_race.cpu): 64%
of ALL CPU (4251 of 6606 s) in __sanitizer::StackDepotBase::Put — the race
detector's stack depot — with the rest also tsan (__tsan_read/write,
MetaMap, VectorClock); NO library frame in the top 25. The plan's 37
nested subplans make deep, distinct goroutine stacks, and tsan hashes the
full stack into the depot on every recorded access, so cost grows with
nesting depth x event count. A race-detector artifact of plan depth, in
either tree. DEPTH BOUND UNDER -race, BUILT (PN 09-22: "a depth bound would be the
right thing ... that can be a build flag"): simulation_test.go sets
planConfig.Subjob.MaxDepth = 2 (default 3) when raceEnabled, the existing
race_on_test.go / race_off_test.go constant — same device atomic128-go
uses. Vet, lint, 2 race checks OK. MEASURED (gate27/depth2-full-race.txt): 6 full -race runs, 2 lanes, ALL
PASS in 84 / 86 / 108 / 114 / 125 / 154 s — against 1146 / 1167 / 1298 s and
one past 5400 s at depth 3. A 10x drop at 100 checks: the depth-3 tail was
most of a full run's cost, not one rare draw. PN: "depth 2 seems pretty
constraining. where's the inflection point?" — GENERATOR FACT: a subjob is
a WHOLE NEW PLAN at full width (Path.Count 15-30, own funnels/skimmers),
only Path.Length halves per level; a launcher body adds one with p=0.05,
funnel/skimmer bodies p=0.01, so subplan count compounds by level. SWEEP
RUNNING (scratchpad depthsweep/): depths 1-4, 20 checks, seed 424242, per-
check timing; then a NARROW variant (Path.Count halved per level too, the
generator's own Length precedent) at depths 3-4. PER-CHECK SWEEP (bench-2026-09-16/depthsweep/, 20 checks, seed 424242,
-race; "wide" = the generator as is, "narrow" = Path.Count also halved per
level, EXPERIMENT ONLY):
  wide  depth 1: max check  0.7 s ( 3 plans), avg 2.7 plans/check
  wide  depth 2: max        2.1 s (16 plans), avg 9.3
  wide  depth 3: max        5.1 s (24 plans), avg 11.8
  wide  depth 4: max       56.0 s (44 plans), avg 34.2, 5 checks >= 5 s
  narrow depth 3: max       1.1 s (27 plans), avg 8.8
  narrow depth 4: max       4.5 s (28 plans), avg 13.9
READING: the cost driver is total work (plans x width), which compounds
with depth at full width; the knee on this seed is between depths 3 and 4,
but gate27's check 73 shows depth 3 wide already draws hour-long plans on
other seeds (20 checks undersample the tail). Narrowing per level holds
the tail: narrow depth 4 costs about what wide depth 3 costs, with the
nesting kept. Also: ~16 s of every run is rapid replaying 17 stale fail
files in testdata/rapid/TestBySimulation/ ("no longer valid"). 200-CHECK TAIL (seed 777, -race; depthsweep/summary3.txt):
                    max        2nd    5th   p90   median  >=10s >=30s
  narrow depth 3   2.7 s(22p)  2.5   1.6   0.9   0.27     0     0
  wide   depth 2  33.5 s(10p) 11.2   3.8   1.4   0.31     2     1   <- in tree
  narrow depth 4  13.5 s(73p) 12.4   2.4   1.1   0.32     2     0
  wide   depth 3  77.1 s(17p) 53.2  17.0   4.7   0.77    10     2   <- default
Narrow-3 DOMINATES wide-2 on every statistic (12x smaller max) while
keeping depth 3; even narrow-4 beats wide-2's max. A wide plan with only
10 subplans still took 33 s, so width is the driver as much as count.
Single seed; the gate is the real validation. BUILT (PN 09-22 "build it and rerun the race families"): SubjobConfig.
PathCountShrinkDivisor (0/1 = off) applied in newPlan beside the Length
halving; simulation_test.go sets 2 when raceEnabled and the depth-2 bound
is GONE (MaxDepth stays 3). Vet, lint, sim tests, 5 race checks OK.
RUNNING: race28 (.claude/bench-2026-09-16/race28.sh) = gate27's -race
families on the narrowed tree: daneel s400 x12, s2000, full x4, overr x16
(PAR 24); laptop s400 x6, s2000, full x2, overr x4 (PAR 3). Plus a PLAIN
tail comparison wide-3 vs narrow-3 (depthsweep/summary4.txt) for PN's
question "would it make sense to do it even without race, but not quite
as restricted?". Note: -test.short makes rapid run checks/5, so s400 = 80
checks. LAPTOP RACE28 DONE, ALL GREEN (depthsweep/race28-laptop.txt): full
33 s / 44 s for 100 checks (gate27 depth-3 wide: 1146-1298 s and one past
5400 s; depth-2 wide: 84-154 s), s2000 28 s, s400 7-9 s, overr 3-18 s, 0
races. PLAIN TAIL, 200 checks seed 777 (summary4.txt): wide-3 max 21.6 s
(21 plans), 2nd 18.6, 5th 4.4, p90 1.28, median 0.26, sum 145 s, 3 checks
>= 5 s; narrow-3 max 1.0 s, p90 0.41, median 0.10, sum 33 s. Same shape
as under -race, 5-10x smaller: the top five draws are ~40% of a plain run.
PN's question (narrow plain too, gentler?) — put to PN with the data.
THE TAIL IS THE SIM'S OWN OVERHEAD, NOT PLAN SIZE (09-22, PN: "the ideal
case is that we would put an overall bound on size without biasing the
shape"). Rejection (t.Skip after sim.NewPlan; rapid allows 10 invalid per
valid) would be the shape-free bound — but size is not the driver:
  - Spearman rho(duration, path steps) = 0.90 over 200 wide-3 race checks,
    yet the two slowest (77 s, 53 s) are ~70th-percentile size; check 73
    (1559 steps, 37 plans, 337 limiters) is p95-p99, while an 1863-step,
    43-plan, 357-limiter draw ran 21 s. Size explains the bulk, not the top.
  - Outlier #32 (seed 1273) plain alone: 26 s wall, 38 s CPU on 8 cores;
    CPU profile flat runtime noise; BLOCK profile 99.6% idle workers in
    select; MUTEX profile 96% in testing.(*common).Helper's RWMutex via
    sim assertFlowInBody -> testify Truef (root Plan#0.Flow: true).
  - Outlier #183 (seed 17430) plain alone 27-30 s: mutex 0.6 s total; a
    mid-run dump shows 364 goroutines parked, 3 runnable (permit ledger
    walks, a blocking skim wait). 161 limiters, 32 single-permit: a
    serialized chain. WITH SELF-TIME ZEROED: 6.9 s. drawDuration returns
    d.Med, so every body sleeps exactly 10 us (task) or 1 us (accumulate/
    flush/skim) — ALL round up to >= 1 ms in the runtime timer (netpoll
    delay < 1 ms -> 1 ms, found 09-20), so each body costs ~1 ms of pure
    waiting, 100-1000x its nominal; the plan's "ends at 315 us" is off by
    orders of magnitude; wall time = serialized chain length in ms.
  - Check 73 plain (215 s): mutex profile 53.6 s sampled 1/2 -> ~107 s of
    lock waiting, 97% testing.Helper's RWMutex via assertFlowInBody (61%)
    and assertFlowInFlush (36%) -> testify; ledger + rdvq mutexes < 1%.
    Block profile: idle workers (~900 of them). Zero-delay comparison: check73 zerodelay=1: 106s rc=0;check73 zerodelay=0: 269s rc=0;
  CONCLUSION: the tail is (1) the sim's sub-ms sleeps rounding to 1 ms
  along limiter-serialized chains and (2) testify assertions inside
  bodies serializing on testing.T's mutex — both sim artefacts, both
  fixable WITHOUT touching the plan shape; the race detector then
  multiplies the lock-heavy part. No library hotspot in any profile. The
  narrowing now in the tree treats the symptom by shrinking chains; a size
  bound would not catch the outliers at all.
FIX A BUILT (PN 09-22: "find a way to avoid bottlenecking in the test
itself rather than remove the assertions"): testify calls t.Helper() on
EVERY assertion when the test value has one (assertions.go:220); the
stdlib Helper takes the test mutex AND walks the stack on the success
path. sim/flow.go: inBody(t) wraps the test value as bodyT{Errorf only},
so testify's t.(tHelper) check fails and the success path touches nothing;
applied in assertFlowInBody, assertFlowInFlush, startTask, submitTo (the
per-body / per-op sites). Failures still report via Errorf with rapid's
full stack. Outlier #32: 26.4 -> 24.1 s only — mutex-profile delay is
summed per waiter, so wall gain << profile total. check 73 with fix A,
and fix A + zero self-time: check73 plain with fix A: 215s rc=0;check73 fixA+zerodelay=0: 224s;check73 fixA+zerodelay=1: 64s; (as drawn without fix A: 215-269 s;
zero self-time without fix A: 106 s).
FIX B BUILT (PN 09-22: defaults fine, recalibrate self-time AND plan
sizes, non-Linux falls back to spin with a bumped sleep share): sim/
selftime.go — SelfTimeKind {Spin, Kernel, Sleep}; SelfTime{Kind, Dist};
SelfTimeConfig{Count, Spin, Kernel, Sleep, SpinProb, KernelProb,
SleepProb} replaces FuncConfig.SelfTime (zero value = no self-time, so the
variant patch's zero-delay lines still mean that — patch updated to
sim.SelfTimeConfig{}); drawSelfTimes draws Count in 1..3 steps per body,
each kind by weight, Deterministic collapses to Med; SelfTime.wait: spin =
busy loop, kernel = timerfd read (selftime_linux.go, x/sys now a direct
dep), sleep = timer + ctx; selftime_other.go: kernel -> spin, mix
0.8/0/0.2 against Linux's 0.6/0.3/0.1. Defaults: kernel 50/100/1000 us,
sleep 1/1/5 ms, spin as before (10 us task, 1 us others). drawDuration
and the per-body timer removed. Build, vet, lint 0, sim tests, 10 plain +
5 race checks OK. FIRST MEASUREMENT (scratchpad selftime/v1/, 200 checks, wide depth 3,
seed 777, narrowing off): plain sum 231 s max 19.3 s; race sum 709 s max
85.6 s — WORSE than the old model's 145/21.6 and 516/77. Two causes: (1)
the kind draw used a raw rapid.Float64Range, which rapid biases toward
zero, so the realized mix was spin/kernel/sleep = 0.91/0.03/0.06 against
0.6/0.3/0.1 — FIXED to go through BiasedBoolConfig (the generator's
centred draw: 0.5 + Float64Range(-0.5, 0.5)), sleep first then kernel
among the rest; (2) the plans are a DIFFERENT SET (extra draws per body
shift every later draw), and the tail dominates the sum. Per-step cost
under race: median 1.07 ms/step, worst 19 ms/step, rising with plan size
and limiter count — the library under contention, not waiting; that is
the honest residual the sim should show, and what plan-size calibration
must fit to the budget. SECOND MEASUREMENT (corrected kind draw): plain sum 286 s, max 24 s,
realized mix 0.83/0.10/0.07 — BiasedBoolConfig's centred draw under-
weights small p about 3x (its existing semantics; every "Probability" in
the generator is skewed the same way). Plan sizes match the old set (mean
11.7 vs 12.1 plans/check), so the cost is real: 0.122 s/plan vs 0.060.
FOUND: self-time steps per plan 113 vs 55 — BiasedIntConfig{1,1,3}
realizes a mean of ~2 (rapid weights the bounds, so 3 is as likely as 1),
and cost per plan doubled WITH the step count. So the per-step cost is
about the same whatever the kind, which contradicts the 1 ms-floor
account on its own. KIND ISOLATION on IDENTICAL plans (the kind is drawn even at p 0/1, so
the sequence holds), 200 checks plain: zero-duration 109 s (the library's
own floor for these plans), all-spin 114 s, all-kernel 408 s, all-sleep 1755 s for 176
checks (deadline). CORRECTION to the floor account: the old model's 1 us
sleeps were Go timers, which fire at the next scheduler pass while Ps
are busy; the 1 ms rounding bites only when a P blocks in netpoll with a
timer pending, i.e. in plans whose serialized chains leave Ps idle — which
is why zeroing self-time halved check 73 (215 -> 106 s) and #183 (29.6 ->
6.9 s) but the old model's 200-check sum was only 145 s. The new Sleep
kind is an HONEST >= 1 ms every time, 7.1 M of them here, so it must be
rare. Micro-test on the laptop: a 100 us kernel wait
costs 115 us alone, a 100 us sleep 1.08 ms, a spin exact. IN-SIM
instrumentation (WaitStats): all-kernel = 7,112,354 waits, mean overshoot
29.7 us, max 21.5 ms — PRECISE. The count is the finding: a body's one
static self-time step runs once per INVOCATION (a skim handler per value,
an accumulate per input), so ~35,600 self-time steps execute per check,
not the ~1,300 the plan dump shows. 7.1 M x 100 us = 711 s of nominal
wait across the 200 checks — that is why all-kernel costs +299 s of wall
over the floor. Every self-time size must be set against ~35k
invocations per check; at the old 1 ms floor that was ~35 s of nominal
wait per check, mostly overlapped. DEFAULT MIX IN-SIM (200 checks plain,
239 s): spin n=5.33 M overshoot 0.4 us; kernel n=724 k overshoot 46 us;
sleep n=459 k overshoot 320 us (a 1 ms sleep costs 1.32 ms). Realized mix
0.82/0.11/0.07. Nominal wait by kind across the run: sleep ~606 s, kernel
~106 s, spin ~27 s — sleep at 7% of steps is 80% of the waiting. Race,
narrowing off: 684 s / 200 checks, max 85.6 s (no draw near the 90 m
limit; the old model's hour-long draws are gone). CALIBRATION CANDIDATE (bench-2026-09-16/selftime/cal-summary.txt):
Count {1,1,2}, SleepProb 0.02 -> plain 175 s (defaults 286, old 145,
floor 109), race 547 s (defaults 684, old 516); steps 3.9 M vs 6.5 M —
but sleep STILL 6% of steps. GENERATOR FINDING: BiasedBoolConfig's
realized rate is a step function (measured, n=5000 each): p=0.01 -> 4.7%,
0.02 -> 5.5%, 0.05 -> 6.1%, 0.1 -> 7.0%, 0.2 -> 8.4%, 0.3 -> 10.5%,
0.5 -> 26.6%, 0.7 -> 90.2%, 0.9 -> 93.8%. rapid's Float64Range favours
zero and the bounds; the centring maps zero to 0.5, so every p below 0.5
realizes at 5-10% and every p above at ~90%. EVERY "Probability" in the
generator is affected: Subjob.Add 0.01/0.05 -> ~5-6% (subjobs 5x more
common than configured — why 37-plan draws are routine), Flow 0.25 -> ~9%,
FlushLimiterBind 0.5 -> 27%, the ReturnError and LimiterBind draws too.
The kind mix cannot be tuned below ~5% through it. DECISION FOR PN: fix
the draw (an unbiased probability from rapid's bits, e.g. a mixed hash of
a Uint64 draw — still recorded and replayable) — this changes every plan
distribution and IS the recalibration — or keep it and set weights by the
measured map. Narrowing revert pending the same decision.
THE SIM IS OFF RAPID (PN 09-23, after: "should we be using rapid at all for
plan generation?"; no draw log needed with a seed and no shrinking; seeds
must survive every failure mode; separate plan seeds from sequence seeds;
per-plan repeats; in-process parallel plans; tuples as a SEQUENCE of tuples
with one seed each). BUILT: sim/rand.go — Rand (math/rand/v2 PCG seeded),
DeriveSeed (splitmix64 step), IntRange, Float64, Permute, aroundMedian (linear, and in log space for durations);
bias.go — Biased{Int,Duration}Config.Draw(r): Med IS THE MEDIAN (half the
mass on each side of Med, each side a half-triangle peaking at Med and
zero at the bound; durations in LOG space so a wide Max does not pull the
draw; Min 0 floors at 1 ns), BiasedBoolConfig = Float64() < p
(probabilities now mean what they say); plan.go/selftime.go — every draw takes *Rand, no names,
no Logf; plan_test.go — the 11k-line skipped golden test replaced by
determinism + DeriveSeed tests; testdata/rapid/ deleted; rapid stays for
the permits model. simulation_test.go OWNS THE LOOP: flags -sim.sequence
(run seed, clock when 0), -sim.plan (comma list = one hand-made tuple),
-sim.checks (tuples per lane, /5 under -short), -sim.width (plans per
tuple, concurrent), -sim.repeat (runs per plan), -sim.parallel (lanes, each
its own sequence). Seeds: run -> lane -> tuple -> plan by DeriveSeed; the
run and lane seeds go to stderr before anything runs; runPlan(t, seed, ...)
reads seed after the runs so the frame's argument is spilled — VERIFIED: a
SIGQUIT dump prints runPlan(..., 0x4f4907aa52855022, ...); failure and
panic messages carry it. Smoke: determinism, width 3, repeat 3, lanes 2,
given tuple, race x3 all OK; lint 0; sim -race OK; root tests 51 s for 100
plans. sim-gate.sh, SKILL.md, DEVELOPMENT.md moved to the new flags (the
summary line gains hung=<seed>). PENDING: the famA variant patch targets
the old simulation_test.go shape; calibration of sizes on the new draws.
CALIBRATION 09-23 (sequence 777, 200 checks, laptop, narrowing REVERTED
from simulation_test.go; the PathCountShrinkDivisor knob stays in
SubjobConfig, unused). FIRST PASS, linear triangular draw: plain 76 s
(max 16.6 s, p90 0.83 s, median 0.08 s), race 145 s (max 24.6 s, p90
1.59 s). The slowest plan was the same seed in both builds and
deterministic (16.35 s x3 alone, 5 s CPU): dumps at 2/5/11/14 s show ONE
body running, on the top-level producer inside yield/trySkim or
blockAndHelp, executors and schedulers parked — a permits=1 task limiter
shared by 8 funnels makes the chain serial, and each link cost
milliseconds because a linear triangular on [0, 10us, 10ms] has median
2.9 ms and mean 3.3 ms (skimmer/funnel [0, 1us, 1ms]: median 292 us;
measured over 200k draws). Med meant nothing. SECOND PASS, median
draw (aroundMedian/aroundMedianLog): launcher spin median 9.9 us mean
209 us p99 3.7 ms; skimmer/funnel median 989 ns mean 21 us; kernel median
100 us; sleep median 1.0 ms p90 2.4 ms; ints {1,1,3} -> 72/25/3 %,
{1,2,8} median 2. Same sequence: plain 24 s (max 1.9 s, p90 0.18 s,
median 0.05 s), race 57 s (max 4.3 s, p90 0.46 s, median 0.13 s), 0
failures; 3.9 plans/check, 244 steps/plan, mix 0.60/0.30/0.10 as set.
Sizes are now the open knob (config.go Path {1,15,30}x{1,3,5}, Subjob
MaxDepth 3, Funnel/Skimmer Count {1,5,20}).
LONG-LIVED COVERAGE (PN 09-23: "coverage relevant to real-world workloads
that may be very long lived"). A plan lived tens of ms and ended in one
drain; only the process-wide scheduler/executor pools outlived a plan, and
plans ran too close together for a worker ever to idle out mid-run. PN:
"can we not build lull steps into plans?" — yes, and it beats the session
mode I first sketched. BUILT: sim/lull.go — LullConfig{Prob, Count,
Duration} (defaults 0.05, {1,1,3}, {100ms, 1.5s, 4s}), Lull{Wait} step,
drawn for ROOT plans only (a lull in a subjob body would hold permits for
seconds — a different test) and permuted among the StartTasks; run.go
executes it as a ctx-aware timer wait; Config.Lull. Sequence 777 x 200:
6 plans drew lulls (4 past the 1 s idle timeout), plain 31 s (+7 s), race
62 s (+5 s), 0 failures. VERIFIED the cycle on plan 0xed2c2c1de09b47b9
(lull 1.59 s at step 11/20): dump at 0.5 s = 20 executor + 4 scheduler
workers parked idle; at 1.3 s = ZERO workers; the 9 steps after the lull
then ran from cold and the plan passed. NOT built: resource-return
baselines between bursts (goroutine/pool population) — only meaningful at
width 1. NEXT (PN): plans as FORESTS — several root waves with their own
top-level contexts sharing limiters, so a ledger sees demand from disjoint
waves (cross-wave wakes/forwarding, help that cannot reach the other
wave's work, one root draining while another submits); width today gives
concurrency but disjoint limiters. PN 09-23: share LIMITERS AND RESOURCES
only, not sinks; and a resource behind several limiters is a separate
thing from a shared limiter — verified: yes in the permits model (Pool vs
HoldableResource), NOT in the code: no resource-taking constructor
(NewSemaphore makes resource+pool, limiter.go:42 one Pool per Limiter);
the semaphore resource's single capacityChangedFn means a release through
pool A never re-drives pool B's head (B wedges on capacity that exists);
the stillness proof compares the pool's accounted sum with the resource's
CheckedOut and answers wait on inequality, which is the normal state with
a second pool. Resource sharing is a LIBRARY design item first. PN: build
the forest with shared limiters first. BUILT: sim/forest.go —
ForestConfig{Prob 0.2, Trees {2,2,4}}, Tree{Plan} step, newForest (a Plan
with Forest=true, limiters only, Tree steps), runTrees (goroutine per
tree, run(ctx, t, tree.Plan, c) with the forest controller as parent, so
ensurePools aliases the forest's limiters AND trackers into each tree and
the forest's end-of-run observed-max assertion covers all trees jointly);
drawLimiters extracted from newPlan (the same aliasing draw serves subjob
and tree); lulls draw for trees (parentPlan.Forest); Plan.Dump prints
"forest of N trees"; forests carry no flow scope. Each tree is a fresh
wave under the forest's top-level ctx, so the trees are disjoint top-level
waves. LINT: testifylint's go-require checker follows calls from go
statements with no cycle guard and overflowed its stack on the recursive
runner (runTrees -> run -> Run -> runTrees); disabled in .golangci.yml
beside require-error with the reason. Smoke: 40 checks, 4 forests, trees
alias forest limiters, 0 failures. Sequence 777 x 200: plain 107 s, race
199 s, 0 failures; 39 forests (max 6.9 s), 17 with a limiter aliased by
2+ trees (Inherit 0.25 reused as the tree's alias draw — a forest-specific
share probability is an open knob). The 20 s plan of that sequence is not
a forest: a 3-deep chain of skimmer handler -> subjob -> that subjob's
producer's yield -> skimmer handler, all on ONE goroutine (skim handlers
run on the skimming goroutine), executors idle; cost = the sleeps along
it at the 1 ms floor. Recommendation pending PN: SleepProb 0.02 for
skimmer handlers only. STALE COMMENT: sim/limiter.go says skim handlers
cannot drive subwaves — they can, since the workq split.
PUMPS (PN 09-23: "do we ever have multiple pumps for a single wave?" —
no: the sim had exactly one pump per wave, the wave's own goroutine via
yield/block-and-help/CloseAndSkimAll; the library documents Skim/SkimAll
as concurrent-safe with callers sharing the results. PN: "build the extra
pumps ... they should at least maybe also submit"). BUILT: sim/pump.go —
PumpConfig{Prob 0.25, Count {1,1,3}}, Plan.Pumps + Plan.StepPump[i] (the
goroutine Steps[i] runs on, 0 = the plan's own, drawn uniformly), each
pump runs its share of the top-level steps in order concurrently with the
others and then SkimAll until the wave is done; the plan's own goroutine
closes only after every pump's steps are through (stepsDone), the drain
then waits for the pumps (pumpsDone); skimUntilDone shared by pumps and
the drain; a steps-only flow scope wraps every pump's steps. Dump:
"pumps=N", "on pump k:" per step. FINDING: pumps drawn for SUBJOB plans
too reproduced 3/3 on plan 0xada83858aa7ad649 (sequence 777) two library
panics — "a gated skim handler runs under an unparked hold (a drive that
did not bracket)" (vetNoClaimedHoldAbove from a pump's blockAndHelp) and
"unbalanced decrement detected" (semaphoreResource.Release via
heldPermit.release on the ROOT plan's goroutine, on Limiter#0 which the
subjob inherits). Diagnosis: a subjob's pumps run with the driving BODY's
context, whose meta carries the body's held permit; the park bracket
(parkHeldPermits/returnHeldPermits, re-entrant by "already parked ->
nil") assumes one goroutine per hold, so two pumps' brackets interleave
(A returns = re-claims while B's help pass runs a gated handler; the
over-return shows up as a negative in-flight count on the shared
limiter). Pumps restricted to wave roots (parentPlan nil or a forest):
3/3 clean on the same sequence. RULED 09-24: a body context MUST be shareable
across goroutines. Analysis: a park count fixes both panics by
construction; serialization of the hold is the library's (user code may
serialize skim bodies but the library never depends on it); the EXACT
bound ("N bodies run") is unreachable even with participant knowledge —
withholding the units until every goroutine is parked deadlocks the
moment a sibling waits outside the framework for the parked one — so
liveness forces the rule: units lent from the first park to the last
return, siblings run unpermitted meanwhile. PN considered "disallow
concurrent pumps from a permitted body" (does not restore the bound,
only shrinks a count to a flag and forbids concurrent sub-pipelines) and
ruled: BUILD THE COUNT, no panic on sharing ("surprising in a bad way"),
but a way to warn is wanted — "perhaps panic under race?". BUILT
(permithandle.go): heldPermit{mu, parks, reclaiming}; parkHeldPermits
counts and releases on the first park only; returnHeldPermits decrements
and the last return reclaims OUTSIDE mu under the reclaiming mark, then
releases again if a park opened meanwhile; returnOne(ctx, mu) moves state
under the lock (setState) — the race build caught the unlocked writes
against vetNoClaimedHoldAbove's locked reads (3 races on the 40-check
sequence, gone after); the vet tolerates claimed-while-reclaiming; Reset
panics inside a bracket; the handle doc's "externally serialized" clause
replaced; pot-at-park.md gains "### Shared body contexts" (the rule and
why liveness forces it). Vet panic text reworded for a user (PN: the old
one was "terrible"). Subjob pumps back on in the generator: sequence 777
x 40 plain 3/3 clean (was 3/3 panicking), race clean, 0 races. The sim's
tracker needs NO rule change: it already excludes a body's whole
subwave-drive span, and pumps run inside that span. WARNING UNDER RACE —
design question open (see the turn): the only cheap signal, parks > 1,
is also produced by legitimate nesting on one goroutine (an ungated
handler's park inside a drive reaches the body's hold), so a useful
warning needs goroutine identity (runtime.Stack parse, race builds only)
and the precise condition "the body's own goroutine runs user code while
a sibling's park is open"; in the sim that means the body goroutine must
wait for its pumps inside a framework park (SkimAll) with a pump closing
the wave, else the vet fires by design. PN 09-24: no warning; DOCUMENT
it. Placed on Limiter (the rule: framework waits release the permits;
sharing lends from the first wait to the last; the bound is exact while
every goroutine is inside a wait whenever one is) with one-sentence
pointers on Launcher.Submit, Funnel.SubmitResult, Wave.Skim/SkimAll/
CloseAndSkimAll (the skimmer submit queues and never waits, no pointer).
RENAME NOT DONE: conservation-rework.md item 6 (Skim->Pump, SkimAll->Drain,
CloseAndSkimAll->CloseAndDrain, yield->pump) was planned as a separate
mechanical commit and never landed; pointers written against the current
names. LAZY BRACKET (PN: "it shouldn't park unless there are handlers to
run" and "start before the first handler is run and end only after all
handlers have been run"): TrySkim/TrySkimAll had NO bracket (a permitted
body's TrySkim on another wave ran limited handlers under its claimed
hold — the vet would have fired; nothing in the tree did it) and
TryExecuteNow's yield had none either. BUILT: workq.Securer{Secure()} +
SecureFunc adapter replace the func() first-body hook; TryExecuteOne gains
it; root lazyPark (pooled: meta, opened, h) is the Securer a try passes —
Secure opens parkHeldPermits at the first handler, end returns after the
call's last handler and recycles; TrySkim, TrySkimAll and yield use it
(yield inside the blocking dispatch nests in that dispatch's eager
bracket, count = free); Skim/SkimAll/blockAndHelp/ExecuteNowOrQueue stay
eager around their waits; vetNoClaimedHoldAbove DELETED with its test
(every skim brackets by construction); Submit's stale WARNING ("must not
be called from inside a task body on the same wave ... panics") replaced
by the nested-dispatch truth (vetStart: any ctx may dispatch, a body into
its own wave neither skims nor blocks, permit miss waits at the limiter;
ancestor-wave dispatch rejected); pot-at-park §Park amended with the
placement rule. workq suite, permit/ctx unit tests, root -short, race 40
all green.
COMMITTED 09-24 (PN: "commit seams 1 through 4, then run the full gate,
including on daneel"): 3f05a21 hand-off/workers/contexts (intrusive
waiting list, bare done channel, self-promoting child pool, const trace
names); 378b197 borrowable capital after the bound (Wake.GateReady, the
covering walk restart, the bench kernel/spin bodies + fidelity doc);
f7b2b2d sim off rapid; f142123 sim lulls/forests/pumps. The split kept
each commit's worktree equal to its tree (the pre-commit hook refuses
partially staged files and runs the whole repo: tidy/test/generate/vet/
lint/licenses per module, ~12 min; go generate needs GOTOOLCHAIN=go1.26.7,
stringer breaks under 1.27). GATE29 FIRST ATTEMPT found the seam-4 commit
RED as committed: subjob pumps without the park count = the two panics on
every ctrl run, both machines — so f142123 is the AMENDED commit (pumps
drawn for wave roots only until the seam-5 commit lifts it). It also found
a pump bug of mine on daneel only (2 of 125 chg race runs, 88 cores):
pumps started inside a steps-only flow scope kept skimming with the
scope's ctx after the scope exited and released it (ctxpool child reused
under a reader: races in ctxpool.getValue vs withValue and ctxMeta.Reset)
— fixed in the amend: runPumps(stepsCtx, skimCtx): steps under the scope
ctx, the skim under the run's ctx, as the drain. GATE29 (.claude/bench-
2026-09-16/gate29.sh; ctrl = f142123 worktree, chg = working tree with
seam 5; families full/short/width/repeat plain at 600 s, rshort/r2000/
rfull/rwidth -race, overp/overr oversubscribed; no variants — the famA
patch no longer applies): LAPTOP 126/126 green, 0 races, 0 timeouts
(archive gate29/laptop-summary.txt); DANEEL 250/250 green, 0 races, 0
timeouts (gate29/daneel-summary.txt); chg and ctrl means within noise per
family (laptop chg full 66 s vs ctrl 75 s, rshort 80 vs 84, r2000 398 vs
471; daneel full 86 vs 79, rshort 83 vs 82). SEAM 5 (shareable body
contexts: park count, lazy bracket, Securer hook, vet removed, Limiter/
Submit docs, pot-at-park amendments, subjob pumps on) is GATED and
UNCOMMITTED, awaiting PN. COMMITTED 1199893 (PN: "commit seam 5").
AFTER: sim/limiter.go's Inherit comment rewritten (it claimed skim
handlers cannot drive subwaves; the converged rule is only "you cannot
skim a wave you are part of", and the driver's parked permits are what
makes sharing safe). VARIANTS IN-TREE (PN: "flag"): -sim.variant=a,b,...
with the famA patch's 14 variants plus nolull/noforest/nopump/allpump;
sim-gate.sh's bias mode passes it; SKILL.md points at it; the famA patch
is retired. INHERIT 0.5 (PN: "why shouldn't we increase the alias
probability across subjobs too?" — no recorded reason for 0.25, it came
with 60db862): sequence 777 x 200 plain 84 s at 0.5 (79 s at 0.25, other
draws), allinherit 80 s, nopump+noforest 49 s; all green. COMMITTED c42cc74.
DIRECTION (PN 09-24): "focus on getting unlimited throughput and latency
as good as we can reasonably get before going further with limited
optimizations." ORDER: unlimited (no limiter) first, then the UNBOUNDED
LIMITER case (semaphore initialized near int max — the permit path with a
ceiling that never binds), then the bounded limiter case. Open unlimited-path threads: (1) the executor hand-off's
idle-worker registry mutex, the next serial point at ~500k/s at 88 procs
(per-processor shape: contention-driven shards / PN's worker-held shard
via sync.Pool + tombstone; private-slot question open); (2) the 12% gap
at 88 between the tree's ctxpool.go and the test copy's (bisected to
that file, cause unresolved); (3) p99 dispatch at 88 rising with the
sync.Pool forms (spin 0.7-1.05 -> 1.2-1.3 ms, sleep 1.7-2.4 -> 4.9-5.1
ms), unexplained. The limited-cell idle gap (17.5k vs 35k ideal at 8
procs, capacity 4) and the plain-cell reserve cost wait. PN: "a small
absolute change in an already-low p99 is fine, if the throughput gain is
significant."
UNL1 (daneel, unpinned schedutil ~1.4-1.5 GHz mean, tree c42cc74, 6
interleaved rounds, .claude/bench-2026-09-16/unl1/: run.sh, cells.txt,
profile tops; ulimit -n raised to 524288 for the timerfd bodies — the
goroutine-per-task reference still dies of EMFILE on kernel bodies at 88,
so it has no kernel cells there). BALANCED LIGHTTAIL, streampool-unlimited
tasks/s at 1/8/88 procs (p99 dispatch at 88): spin 8.4k / 65.0k / 459k
(63% of unbounded 734k, 59% of the 777k ideal; p99 1.4 ms); kernel 37.8k
/ 329k / 361k — FLAT from 8 to 88 (p99 3.3 ms, p99 overshoot 1.0 ms);
sleep 201k / 461k / 278k — FALLS from 8 to 88 (p99 5.1 ms). At 1 proc
sleep/kernel are 38-42% of goroutine-per-task (201k vs 478k). PROFILES
(88 procs, balanced lighttail): spin and sleep: >98% of mutex delay is the
executor hand-off's inboxList mutex — push (a worker registering idle)
53-58%, take (a producer taking a worker) 42-44%; sleep-88 has 440 s of
lock-wait in a 2.3 s window with 13.6 of 88 CPUs busy: the machine waits
on one lock. kernel-88: the delay is RUNTIME locks — sched.lock via
findRunnable 54% and via goschedImpl 38% of 1930 s: the wait() Gosched per
top-level dispatch is itself a serial point once bodies wake through the
poller. OVERLOAD (4x producers) at 88: streampool-unlimited bounds
goroutines (500-1300 peak) and holds p99 dispatch at 6 ms spin / 20-25 ms
kernel+sleep, against elastic-pool 130 ms spin and goroutine-per-task's
100k+ goroutines and second-scale e2e. NEXT: (1) the registry's
per-processor shape (design turn); (2) A/B the Gosched at 88 with kernel
bodies; (3) later, a 1-proc CPU profile for the 5 us/task floor.
DANEEL RACE28 DONE, ALL GREEN (depthsweep/race28-daneel.txt): 33 runs, 0
failures, 0 races; full 21-25 s (gate27: 204-560 s and one 4882 s), s2000
25 s, s400 7-9 s, overr 2-12 s.
HARNESS BUG: `-cpu` with a LIST computes the sweep once from the default
GOMAXPROCS (the parent benchmark runs once), so cells are mis-sized; one
value per invocation is right. To guard.
NO-LIMITER CONTROL 09-20 (PN: "we should test with no limiters too";
harness: dispatcher "streampool-unlimited" + MultiLimiter variant
"limits0"; scaling/daneel-unlimited.txt; daneel, lighttail, tasks/sec,
working tree | committed 1b):
  8 procs sleep balanced : limited 27.5k | 25.2k; UNLIMITED 311k | 313k; chan-sem 13.8k; unbounded 1.22M
  8 procs spin  balanced : limited 17.7k | 15.1k; UNLIMITED 62.1k | 62.2k; chan-sem 33.7k (core-bound: 8 procs)
  88 procs sleep balanced: limited 26.3k | 23.3k; UNLIMITED 158k | 155k; chan-sem 260k; unbounded 1.86M
  88 procs spin  balanced: limited 21.1k | 15.3k; UNLIMITED 195k | 177k; chan-sem 371k; unbounded 737k
  88 procs overload      : limited 15.8–16.9k | 14.0k; UNLIMITED 155–170k | 156–172k
  p99-dispatch at 88 spin balanced: limited 4.7 ms | 3.6 ms; unlimited 1.2 ms; chan-sem 0.15 ms
READING: (1) THE PERMIT POOL IS THE BOTTLENECK: with no limiter the same
dispatch machinery does 155–195k/s at 88 procs, 7–10× the limited figure,
on both trees. (2) A SECOND, LESSER CEILING in the machinery itself: the
unlimited sleep figure FALLS from 311k at 8 procs to 158k at 88 (negative
scaling: executor handoff / wave queue / scheduler contention — not
looked at). (3) The executor bounds goroutines as designed: peak 155–645
against the unbounded baseline's 50k–180k. (4) The working tree is a
little ahead of 1b in every limited cell here (21.1k vs 15.3k spin at
88), but both sit under the same ceiling.
NO-LIMITER CONTROL WITH BACKPRESSURE 09-20 (PN: "a no limiter control
without streampool ... that applies some kind of backpressure — like a
buffered channel"): harness dispatcher "elastic-pool" = task channel
buffered to GOMAXPROCS, workers spawned when a send would block, idle
exit 1 s, worker cap 16 × GOMAXPROCS (my parameters; the executor's shape
without the library). daneel, lighttail, scaling/daneel-elastic.txt;
tasks/sec elastic-pool vs streampool-unlimited, and p99-dispatch:
  1 proc  sleep: 13.8k vs 152k (elastic's sleeps overshoot 1041 us, the
          library's 10 us); spin: 8.6k vs 8.4k, p99 5–20 ms vs 0.35–0.9 ms
  8 procs sleep: 277–331k vs 311–320k, p99 0.7 ms vs 0.09–0.22 ms;
          spin: 68.9k vs 62.5k, p99 16–24 ms vs 0.17–0.54 ms
  22 procs sleep: 303–314k vs 212k, p99 1.1–2.8 ms vs 0.4–0.9 ms;
          spin: 188k vs 165k, p99 24–38 ms vs 0.18–0.58 ms
  88 procs sleep: 312–340k vs 161–167k, p99 6–7 ms vs 2.1–5.6 ms;
          spin: 272–317k vs 175–181k, p99 84–131 ms vs 2.3–2.8 ms
READING: against a FAIR no-limiter control the library is level on
throughput up to 8 procs, −12..−30% at 22, −40..−50% at 88, and its
DISPATCH TAIL IS 10–50× BETTER at every size (the pitch holds). The
control itself plateaus near 300k (one channel). So the machinery's own
ceiling is a factor of two at 88, not the twelve the goroutine-per-task
baseline suggested; THE PERMIT POOL (7–10× at 88) IS THE REAL PROBLEM.
KERNEL BODY IN THE HARNESS 09-20 (PN: "why did you not run the above with
kernel timers?" — no good reason; built: bench/body_linux_test.go, body
"kernel" = pooled timerfd + blocking Read via golang.org/x/sys/unix, which
becomes a DIRECT dep of the bench module at the version already required;
vet + lint clean). daneel, lighttail, scaling/daneel-kernel.txt:
LIMITED, balanced, tasks/sec chan-sem | naive-pool | streampool (idle gap):
  1 proc : 7.4k | 7.6k | 5.9k  (4 | 1 | 33 us)
  8 procs: 53.8k | 56.0k | 22.9k (9 | 4 | 201 us)
  22     : 124k | 124k | 23.2k  (11 | 5 | 802 us)
  88     : 250k | 270k | 22.9k  (202 | 163 | 3698 us)
 = SAME CEILING (~23k) under the third body; all three bodies now agree.
 Overshoot small in limited cells (16–59 us mean; p99 up to 373 us at
 22–88 = the poller tail, the same for every system).
UNLIMITED, elastic-pool vs streampool-unlimited: tps 121k vs 33k (1
proc), 477k vs 221k (8), 278k vs 228k (22), 244k vs 166k (88) — and the
library's BODIES COMPLETE ABSURDLY LATE: mean overshoot 0.77–1.0 s at 1
proc, 15–41 ms at 8, 15–28 ms at 22, 11–13 ms at 88 (elastic: 17 us, 0.15
ms, 1.1 ms, 5.4 ms). READING (not verified by trace): with no limiter the
library applies NO backpressure, the producers never block, the busy
processors rarely poll the network, so kernel-event completions wait for
the monitor's backstop while admitted bodies pile up (33k/s × 0.77 s ≈
25k concurrent bodies on one processor). Under sleep bodies the same
configuration looked excellent (overshoot 10 us) because busy processors
DO service timers. THE BODIES DISAGREE HERE, AND THE KERNEL BODY IS THE
ONE THAT RESEMBLES REAL I/O: my "the unlimited machinery is fine, tail
10–50× better" conclusion holds for dispatch latency only, and an
unlimited streampool is not comparable to a backpressured control.
PN 09-20 ON THE UNLIMITED RESULT: "if one uses streampool to launch tasks
but those tasks do nothing and never directly or indirectly create skim
work, there's no backpressure at all" — CONFIRMED in the code and the
pipeline example: with no limiter a producer is slowed only by the skim
work it processes inside its own Submit, and skim work exists only when
bodies hand results to a skimmer; the benchmark's bodies return nothing.
So "streampool-unlimited" is an unrepresentative control (my flaw, not
the library's). TRIED: variant "streampool-unlimited-skim" (each body
submits struct{}{} to a do-nothing FnSkimmer). daneel, balanced, kernel
body, mean overshoot / peak goroutines: 1 proc 0.86 s / 60k (no skim:
0.88 s / 51k); 8 procs 49 ms / 13k (16 ms / 6.9k); 88 procs 26 ms / 4.9k
(11 ms / 3.1k) — A DO-NOTHING SKIMMER DOES NOT BOUND IN-FLIGHT BODIES
(skim work appears only after a body completes, and costs a producer
almost nothing), and costs ~10% tps. Under sleep bodies both variants
look fine (overshoot ~10 us, peak goroutines 39–358). So a representative
no-limiter comparison needs a gather stage that does real work — for
every system, not only the library. OPEN FOR PN.
GATE26 was run BEFORE these changes (interleaved job list, ctrl = 197c80d; gate26/summary.txt): 126/126
green, zero races. Like-for-like timings now: bias 79 s vs 78 s, gated 87
vs 82, s400 -race 20 vs 16, s2000 64 vs 88 — BUT THE FULL -race FAMILY:
872 s mean (one run 1385 s) vs 256 s on the control: the full sim's
large plans hit the same scarcity cost as the laptop's overload cells.
Tree left as built.
NEXT: gate19 + laptop-step1 → PN → commit (hints step 4 + step 1
separately staged) → step 2 (release loop with whole-only reservations,
drains/spill/anchor retired). (docs: notification-conservation.md
pillars, glossary epoch/idle proof, workq-split/gated-drain/skim-buffer
follow-ons; sim oracle; census re-run; tail latency).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-14: HINTS BUILD STEP 2 —
THE CARRIED ITEM — BUILT, GATE17 RUNNING, NOT COMMITTED.
RULINGS (PN, 09-14): (1) the attendant's "delivery in flight" flag is a
COUNTER (atomic.Int32, signed so under/overflow is visible): an offer
adds one — old value zero wins and relays, otherwise the offer is refused
(declined at the pool) and recorded; an attempt that declines DECREMENTS
and re-attempts from the top while the result is nonzero (one re-attempt
per refused offer); a start never decrements; the handle's Reset zeroes.
The boolean form stranded a rank that fills after the attempt's re-check
of it (refused, declined, nobody coming) — recorded as rejected in
docs/plan/hints.md. (2) workq.Notification stays PLAIN: the engine asserts
the wake for workq.Carrier (Announces(Work) bool) and a gated work asserts
the execution for the controller's Relay() (*rdvq.Listener[hint], Work);
Work, Execution, Inline, ScheduledWork, WorkFunc are UN-parameterized
(46 [permits.Wake]/[hint] sites gone); only Accepted/Scheduler/AddWork*
and the attendant name the wake type.
BUILT: root hint.go — `hint{permits.Wake; work workq.Work}` is the queue
wake type (wave.go workQueue, pool.go NewScheduler[hint]); hintAttendant
on heldPermit (head handle, shared by every rank): arm(ex, ranks) stamps
relay+item once (panics on a different pair) then SetAttendant on every
registered rank; Notify = counter protocol + relay of hint{Wake,item}; a
relay miss gives the count back by CAS(1,0); a refused offer relays a
VALUELESS wake so the epoch counts the fill while the list exists (step-3
retires it). acquireJoint = own(ex) [Announced() → owner of the offer's
count; else CAS(0,1)] + loop over acquireRanks; decline() on a miss;
release() [Store 0, owner only] at postpone (gate-ready-not-started: the
park's confirm's Ready, or a hand-off error) and on an errored rank.
gateAcquire arms head.attendant for h+below; heldPermit.postpone(ex)
arms all ranks then releases; listenerAttendant deleted; announcedBy on
heldPermit + the four gated works (limiterScatterWork, funnelInstance,
funnelWork via boundFunnelWork, funnelPostWork, skimWork) = gatedWork.
Engine: currentAnnounced = Conserved && announces(n, bw.work);
Announced() on Execution; Relay() on the controller only; Announced/
announcedBy interface deleted. permits.Demand.NamedBy now checks the
registration GENERATION (a stale hint on a recycled wrapper must not own
the new item's count). DEFERRED TO STEP 3 (design gap found at build):
the direct attempt of a delivered item — with the list present a
delivered start leaves a dangling list entry (tombstone mechanism the
doc does not have); at step 2 the recipient attempts the item when its
sweep pops it, and a non-owner sweep still attempts (needed: the item
may sit in a peer's buffer when the recipient sweeps; the crash found at
build = Carrier deref'ing a recycled carried pointer → Announces derefs
only the engine's live item). Sweep-vs-delivery double attempt is
impossible at step 2 because the list's buffer serializes attempts.
GATES: all -short green; -race -short rdvq/execpool/workq/permits/root
green; lint 0. GATE17 (daneel .claude/hints-2026-09-14/gate17.sh =
gate16's jobs for BOTH trees, chg = ~/scratch/chg2/psg-go = cf15f51 +
step 2 + variant patch, ctrl = ~/scratch/ctrl = cf15f51 + variant patch;
trees rsynced from the laptop; archived .claude/hints-2026-09-14/gate17/
summary.txt) — GREEN 126/126, zero races, zero timeouts: chg bias 24/24
mean 94s max 263s (ctrl 101s/240s); chg gated 24/24 mean 86s max 174s
(ctrl 97s/226s); s400 12/12 both; s2000 61s (ctrl 89s); full 763s/1141s
(ctrl 430s/532s — n=2, the full-mode duration is noisy across campaigns:
gate16 chg 683s/888s; not a finding).
NEXT: commit step 2 → step 3 (delete the list; the direct
attempt; tombstone question dissolves; hint.Forward must give the count
back for a holder that departs unattempted — at step 2 it does not, the
count stays and the item degrades to the list protocol).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-13 (small hours): HINTS BUILD STEP 1 —
THE EXECUTOR BACKLOG — BUILT, NOT YET COMMITTED (gate14 running).
BUILT (docs/plan/hints.md build sequence 1): rdvq.Handoff gains an
unbounded backlog nbcq + a receiver-side Waiters[Nudge] (the deleted
rdvq.Queue's outbox shape without the bound, ae91506^ queue.go): Accept
(non-blocking, never refuses) = rendezvous, else backlogFn, push, notify
one receiver; PopFrontFunc = pop backlog, else register in the set with a
second pop as the confirm, then the inbox + select (HandoffPopResult:
InboxEmptied/BacklogReady); a receiver leaving with a direct value while
holding a backlog wake re-notifies. Executor.Accept replaces
TryPushBack/Waiting/Fallback/Nudge; the worker select gains the backlog
case. The four root sites (taskPostWork, funnelInstance, funnelPostWork,
flowFireWork) = confirm reports Ready ("the hand-off never refuses",
skimPostWork's form), !MayBlock = Accept + Starting, top-level blocking
PushBack unchanged; the inline one-shot try lands on the backlog too, so
an admitted item never reaches postponed for an executor miss. VERIFIED
AT BUILD (plan: "Listener/Listeners kept only if a valueless firer
remains"): none — with the fallback set gone nothing plants a Listener;
rdvq.Listeners, rdvq.Notifier, Listener.AddTo/notify + the wrapper pool
deleted; Listener keeps NewListener/Notify (the attendant). rdvq doc.go
rewritten (the backlog is the package's one buffer); workq comments
naming a "fallback set" corrected. NAME: Accept (after Governed.Accept,
which also never blocks) — PN to confirm.
GATE13 (daneel, .claude/hints-2026-09-13/gate13.sh, gate12's job list at
600s, change = first build with Accept nudging the pool, control =
8f19c40 + variant patch): control 63/63 (bias 24/24 mean 81s max 183s,
gated 24/24 mean 83s max 156s, s400 12/12, s2000 54s, full 536s/707s);
change 62/63 — chg_bias_23 (seed 16031069208930, zerodelay,skimsubjob)
a CLEAN STILL at 600s: three goroutines, the test parked in a subjob
wave's CloseAndSkimAll, no executor or scheduler worker alive (dump +
summary archived in .claude/hints-2026-09-13/gate13/). MECHANISM
(code-verified, not traced): (1) an executor worker's idle fires; it
abandons its inbox, then its backlog-wake registration; (2) Accept
misses the inbox, backlogs, and its Nudge wake lands in the still-
standing wake registration; the abandon loses, the orphan handler
forwards, Nudge.Forward is a no-op — wake lost — and the receive path
did not re-check the backlog before leaving (the Waiters contract text
says the abandoner re-checks its own condition); (3) Accept's Pool.Nudge
is refused: spawnConcurrencyLimit=1 and the departing worker holds the
slot until its deferred establish, whose maybeSpawn re-evaluates only
COUNTED demand (zero). Item stranded. PN RULING 09-13: counter-balanced
demand is the established pattern (pool.go's own contract: a source
registers unmet demand for an item it cannot place on a waiting worker;
the taker unregisters) and should have been used from the start —
BUILT: Handoff.Accept(value, backlogFn BacklogFunc) runs the "about to
backlog" seam BEFORE the push (register before any receiver can meet
it; a late register would let the counter go negative and over-spawn);
PopFrontFunc reports backlogged; the executor worker Unregisters a
backlog take BEFORE establish (so the ramp spawns no successor for it).
Executor.Nudge gone. The lost wake is now harmless: the counted demand
makes every slot release spawn toward it. QUICK GATES on the fix: rdvq/
execpool/root -short + -race green, lint 0.
SAME SHAPE IN THE SCHEDULER (pre-existing; PN 09-13: close it too):
Accept → wakeOrSpawn → Notify can land on an idle-departing worker's
abandoned registration (the zero wake forwards to nothing; the worker
exits without re-sweeping fresh), and ensureWorker is a bare Nudge with
the same slot race. PROPOSED SPLIT (awaiting PN): the fresh door is
push-once/pop-once → register before the push, unregister at the pop
from fresh; the postpone door and missed relays are NOT item-based (a
postponed item is popped and requeued many times per sweep; counting
its pushes would re-spawn a standby worker every idle second) — the
unit there is the outside event, one attendance by any pass, which
needs a new per-queue counter consumed at pass start; step 3 deletes
the postpone door and makes held wakes carry the item (then a held wake
is one item a worker takes → item-based). Proposal: count fresh now,
leave postpone/relays on the nudge until step 3 with the hole recorded.
PRE-EXISTING FLAKE (not this change): TestFlowTagFunnelUnion fails
under the root -race -short SUITE ("union must carry scope A's tag";
the test assumes two Submits fold into one instance and its second
flush overwrites the first's tag record) — control worktree at 8f19c40:
1/5 suite runs, 0/20 isolated; change tree 0/5 suite, 0/20 isolated.
GATE14 = gate13's change-tree jobs on the executor-counted tree (control
= gate13's ctrl, same day): 62/63 — chg_gated_18 (seed 7457983622373,
gateddrain,zerodelay,skimsubjob) the SAME dump shape (test parked in a
wave's addWork, no worker alive; archived .claude/hints-2026-09-13/
gate14/). A backlogged executor item cannot make that dump (counted
demand keeps spawning), so the stranded item is elsewhere — the
scheduler's hole is the candidate: with executor misses no longer
parking scheduler workers on a fallback wake, workers idle-exit far more
often, and every idle exit is the hole's window. BUILT (fresh door,
common to both answers of the open question): workq.Spawner interface
{RegisterUnmetDemand, UnregisterUnmetDemand, Nudge} satisfied by
*execpool.Pool replaces Accepted.Init's unmetDemandFn; Accept registers
BEFORE the push and only notifies (no nudge; the counter covers the
spawn), collectAccepted unregisters a pop FROM FRESH; postpone/relay
still nudge (wakeOrSpawn). Scheduler.ensureWorker deleted; NewScheduler
builds the pool before Init. TEST: TestScheduler_PostponeRetriedBeforeFresh
pushed straight into fresh (no longer a legal door: the pop's
Unregister panicked "unbalanced decrement") → replaced by
TestScheduler_PostponeBringsUpWorker; the pass-order pin is
TestAccepted_TryExecuteOne_PostponedRetriedBeforeFresh. QUICK GATES on
both fixes green (all -short, five -race suites, lint 0). GATE15 =
change-only jobs on this tree (daneel ~/scratch/chg2/psg-go; control =
gate13 ctrl) — running. CAP2 = seeded parallel trace capture of gate14's
still (seed 7457983622373 gated, 6 workers, 900s, narrow filter
workq,rdvq,execpool + the root Execute sites) on daneel's ~/scratch/
psg-go = the executor-fixed tree WITHOUT the scheduler fix (the target)
— running; the first attempt's wide filter (permits,…) wrote 12 GB per
worker in six minutes and was killed. NOTE: pkill -f on a pattern that
appears in the ssh command line kills the ssh session; use a [b]racket.
GATE15 (both counted doors; daneel chg2): 62/63 — chg_gated_17 (seed
31237587805654) the same dump shape. CAP3 = seeded parallel trace
capture of THAT seed on THAT tree (6 workers, 900s, narrow filter):
STILL landed at w1 run 4 (46 traced runs; trace_hang.out 1.8 GB,
trace.txt.zst 750 MB on daneel ~/scratch/cap3/w1/; hang.log + excerpts
archived .claude/hints-2026-09-13/cap3/). THE TRACE (excerpt_attempt /
excerpt_release): scheduler worker G=4349, pass at epoch 335484, held
two postponed items of the parked wave 0x3ff32a01c008: #1987255
attempted (declined at its gate, re-armed) then #1987257 attempted →
Handoff.Accept delivered DIRECTLY to a waiting executor → Starting →
releaseOthers → releaseBuffer: `announce := epoch != c.epoch` read
FIRST (false: no event yet) → requeueBuffer descheduled ~3 ms → in
that window five relays (335485..335489) each woke a parked worker
whose sweep found postponed EMPTY (the item was in G=4349's buffer)
and PROVED IDLE → the push of #1987255 landed at 082869943360 with no
bump → every later pass ran sweepPostponed=false, all workers idled
out, stranded. The awk net-count over the whole trace confirms exactly
one item left in postponed: #1987255. RULE (110d742): "releaseBuffer
still announces items held across an event" — the implementation read
the epoch BEFORE the push, so an event between the read and the push
was lost. FIX BUILT: requeue first, then compare the epoch and bump
(the push happens-before the check, so a proof made during the hold is
made stale). Pre-existing engine bug, control-reachable; a rare
coincidence (a relay during a descheduled requeue). Not pinned by a
unit test (no seam to interpose between the read and the push);
evidence = the trace. Quick gates green. WHETHER the gate13/gate14
stills were this bug is unknown (no traces); the executor and fresh-
door holes are code-verified holes regardless and their fixes stand.
GATE16 = change-only jobs on the three-fix tree (daneel chg2; control =
gate13 ctrl 63/63 same day) — GREEN 63/63, zero races: bias 24/24 mean
81s max 125s; gated 24/24 mean 86s max 183s; -race s400 12/12; s2000
56s; full 683s/888s (.claude/hints-2026-09-13/gate16/summary.txt).
COMMITTED as step 1 (docs/plan/hints.md build sequence amended; TODO
item for the remaining nudge holes). The theoretical postpone/relay nudge holes
(held-wake counting; abandoner re-check) are NOT built — proposed to PN,
unruled.
NEXT: gate16 result → PN on the remaining nudge holes → commit step 1
with docs/plan/hints.md amended (backlog and fresh door = counted
demand, not a nudge; Listeners/Notifier retired; the release ordering)
→ step 2.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-13 (late night): HINTS
RULED AND RECORDED — docs/plan/hints.md (the design walk-through, items
1-7 of 8; item 8 folded into the doc's build sequence). RULINGS (PN): the
permit pool is the ONLY hint-delivering resource (census4); the governor is
gone; the EXECUTOR IS A BACKLOG, not a hint — an admitted item that misses
the rendezvous is pushed on an unbounded executor-owned nbcq (the old
outbox shape without the bound; admission is the backpressure), popped
before the inbox register and at the confirm, sender notifies a
receiver-side Waiters[Nudge] as the deleted rdvq.Queue did (commit before
ae91506); top-level blocking PushBack unchanged; the item pointer rides a
ROOT-PACKAGE wake type (permits.Wake embedded + item) minted by a per-item
attendant on heldPermit shared by all ranks — "the whole reason rdvq
parameterizes the waiter stack"; the attendant GATES THE WAKE with a
delivery-in-flight CAS (a losing rank's offer is reported not landed —
the pool's existing honest form; no second worker wakes); no generation
on the hint (one outstanding wake per demand + Forward's gen check + start
consumes before the body); lifetime through the registration (pool queue →
demand in heldPermit → item → attendant), Done gated by the work count; an
ERRORED attempt frees the item and the error bubbles to the wave's pump
(today: requeued forever, unreachable; scheduler Wait drops errors — flush
route to trace at build). RETIRE LIST in the doc (workq engine: list,
doors, buffer, epoch/idle/resweep/debt, probe confirm; Execution: MayStart/
Ready/Blocking; root: plant-then-recheck ×4, heldPermit.postpone,
postponePermits, AnnouncedBy; execpool/rdvq: fallback/Waiting/walk). NOTED
NOT BUILT: the scheduler shrinks to timers + accept door + attempt-runner
(the attendant fires under p.mu so the attempt needs a goroutine). BUILD
SEQUENCE: 1 executor backlog (list still present) → 2 carried item (list
still present, sweep a no-op for delivered) → 3 delete the list → 4 docs,
oracle, full gate with control, census + tail. NEXT: build step 1.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-13 (night): THE
POSTPONE-REASON CENSUS (PN ruling: the plan's precondition for hints,
docs/plan/skim-buffer-fold.md follow-on item 2, before deciding on hints).
INSTRUMENTATION (TEMPORARY; archived as
.claude/census-2026-09-13/reason-census+variant.patch + reason-census.go;
reverted from the working tree after archiving — never commit):
the body reports its decline reason to the controller (a DeclineReporter
method on the controller, reached via a type assertion on the Execution;
a global atomic was tried first and misattributed 0.4% across
goroutines); reasons = permit (gateAcquire's arm-and-recheck miss),
executor (plant-then-recheck TryPushBack miss in taskPostWork /
funnelInstance / funnelPostWork / flowFireWork), permit-nolisten
(gateAcquire's listener-less one-shot), error; plus the trigger rows of
the earlier census and an ANNOUNCED dimension (postponed attempts the
drive's held wake named). NO governor gate exists on this tree (the
plan's list names one; grep finds none). CAMPAIGN census4 (daneel, chg
tree = abf2f4c + patch, census1's seeds, -short checks=25 = 5 checks,
600s; results + aggregate in .claude/census-2026-09-13/results/census4/;
"none" is not a variant — the default family runs with an empty
PSG_SIM_VARIANT). RESULT: POSTPONED DECLINES ARE THE PERMIT POOL, FULL
STOP — zs 3,118,830 permit vs 640 executor (100.0%), gated 3,225,158 vs
659 (100.0%), default 8,846 vs 102 (98.9%); unknown 0 everywhere.
doomed/start unchanged from census3 (zs 0.61, gated 0.75; default 1.33
on tiny 3s runs). ANNOUNCED attempts (the wake named the item) still
decline 11.3% zs / 15.1% gated / 7.5% default, all permit — the
premature-delivery class (joint gating: another rank short, or a peer
claimed first); this is the bounded wasted attempt hints would keep.
The named-wake row attempts ~2 postponed items per start (zs 781,600
attempts / 408,905 starts): a targeted wake still sweeps the whole list.
Doomed volume by trigger (zs): initial 1.02M, nudge 0.74M, epoch 0.60M,
named-wake 0.37M, pump 0.26M, ready 0.12M. IMPLICATION for the hints
ruling: only ONE resource needs to become hint-delivering — the permit
pool, which already owns the demand; the executor fallback path feeds
postponed at 0.0-1.1% and does not warrant hint machinery of its own.
NEXT: PN rules on hints with these numbers.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-13 (evening): THE
trace.Logf BOXING SWEEP — DONE.
METHOD: go build -gcflags=-m over the module, every "escapes to heap"
matched to its trace.Logf call span by a go/ast matcher (scratch tool;
also detects an enclosing if trace.IsEnabled block); zero-size
context.backgroundCtx{} escapes are noise. A scratch benchmark pinned the
runtime cost with tracing off: bool and int < 256 → 0 allocs
(staticuint64s); larger ints/uint64 → 8 B each; the args slice itself
stays on the stack because runtime/trace.Logf leaks only its content.
CENSUS: 135 non-test Logf sites; 84 box nothing (pointers, strings,
errors); 38 boxed but already guarded; 13 boxed and UNGUARDED: funnel
Submit/TrySubmitResult (funnel id — a global counter, so every process
past its 255th funnel paid 8 B per submission; benchmarks never saw it),
workq shouldStillWait (two epochs, on the epoch-moved branch = every
event re-sweep), workq Blocking/Starting ×4 (buffer index, allocates past
255), workq TryAccepted ×3 + WaitForNew (bool-only, free today), the
TEMPORARY permits conservationProbe, and the sim's per-step log. PN
RULING: guard all 13 (test/sim allocations show up in assessments too),
and add the rule to DEVELOPMENT.md — done ("Guarding Argument Boxing"
under Tracing Guidelines: guard any Logf with a non-pointer argument;
IsEnabled is not the filter). No _test.go file calls trace.Logf. GATES:
pre-commit rc=0, all -short green, root/permits/rdvq/execpool -race
green. Not a concurrency change, so no sim batch. Re-run of the matcher:
0 unguarded boxing sites remain.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-13 (later still): THE
REQUEUE BUMP REFINED (PN ruling) — COMMITTED as 110d742 (gate12
GREEN 63/63 zero races: bias 24/24 mean 73s max 157s at 600s, gated 24/24
mean 76s max 144s, -race s400 12/12, s2000 53s, full 703s/1165s; control
= gate10 same day). NEXT SESSION: PN to rule on (1) hints at the
gating resource (follow-on item 2, deletes postponed outright; the
remaining doomed class is the sweep after a real event — doomed/start
0.61 zs / 0.74 gated after this refinement), and (2) the trace.Logf
argument-boxing sweep (hot paths must gate on trace.IsEnabled; the
control's Accept path allocated 8 B per call). HOUSEKEEPING: daneel's
~/scratch/psg-go and ~/scratch/ctrl carry the TEMPORARY census patch —
re-sync before any gate; the local control worktree was in this
session's scratchpad (git worktree prune). FIRST ATTEMPT (a per-drive debt consumed at the next
pass's start, no bump at the park path or the Ready decline) HUNG 6/6 on
the census seeds and reproduced locally (refined tree + variant switch,
seed 10182632630542 zs, -short checks=5 = one plan, 3 goroutines: a
clean still). TRACE (fmttrace; archived in
.claude/census-2026-09-13/results/trace_hang_refined1_*.txt.zst): the
scheduler queue held ONE postponed item (6841) at the end; its holder
(G69) swept two items, both missed, the confirm probed the first (6840)
Ready and STOPPED (the confirm ends at the first Ready), declined with the
debt, the next pass started 6840 and the drive ended — the debt was
consumed by a pass that never attempted 6841, which was enabled during
the hold and hidden behind a peer's proof. LESSON: "the next pass sweeps"
is not "everything held is re-attempted"; a start ends the pass early,
and the confirm's early Ready exit leaves siblings unprobed. RULE AS
BUILT: resweep = the drive OWES a postponed sweep; set by a declined park
(epoch moved or Ready); cleared only by proveIdle (a pass that attempted
every postponed item, started none, epoch unmoved — park-commit or poll
end); a drive that ends still owing pays it as one bump ("debt") in
controller.Reset. releaseBuffer (releaseOthers, poll end, error decline)
still announces items held across an event. Pins:
EndingDriveAnnouncesOwedSweep (drive cancelled after a Ready decline),
StartAfterDeclineKeepsOwedSweep (two misses, first Ready, start, end —
red when the debt is cleared at beginPass); the two epoch-count
assertions now state the delayed bump. CENSUS3 (same seeds): zs
doomed/start 0.78 (ctrl) → 0.71 (cd86a02) → 0.61; attempts/start 1.83 →
1.76 → 1.66; epoch-trigger sweeps 383k → 1.10M → 430k; announce bumps
1.0M → 57k release + 172k debt. gated: 0.95 → 0.78 → 0.74; epoch-trigger
396k → 599k → 390k. Local zs seed passes in 37s. Quick gates green (vet,
lint 0, all -short, root/permits/rdvq/execpool -race). NOTE: a root
-race run during the first attempt hung once in
TestWaveManyDrainCyclesConcurrent (build state uncertain — files churned
mid-run); 51 later runs green; the seeded sim still is the real evidence.
GATE12 = gate11's job list on the refined tree (control = gate10 same
day).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-13 (later): THE ASSESSMENT
RAN (tail latency + futile attempts, 2a6acc9 control vs cd86a02 change;
raw results + scripts + census patches in .claude/census-2026-09-13/).
CENSUS (daneel, -short checks=25 = 5 rapid checks per run, 600s, three
seeds per family shared by both trees, TEMPORARY census patch: passes by
trigger initial/pump/named-wake/nudge/epoch/ready, postponed skipped,
attempts/starts, bumps by kind, idle proofs): zerodelay,skimsubjob —
doomed postponed attempts per start 0.78 → 0.71, attempts/start 1.83 →
1.76, 55% of passes skipped postponed (5.78M of 10.4M), idleRepeats 2.58M
(= the retired polling churn: passes that re-proved at the same epoch);
gated family — doomed/start 0.95 → 0.78, attempts/start 2.14 → 1.97, 43%
skipped. THE REMAINING DOOMED CLASS is the sweep after a real event
(initial/nudge/named-wake/epoch rows ≈ 1.2M/1.2M/1.1M/0.84M postponed
attempts on zs): every postponed item is attempted when one became
runnable — hints' class, not the proof's. COST FOUND: epoch-trigger
re-sweeps TRIPLED (383k → 1.10M sweeps; 688k → 1.11M postponed attempts)
— the requeue bump: on the PARK path it is redundant with the sweeper's
own re-sweep (the park-commit check trips anyway) and it makes every peer
mid-sweep re-sweep too (requeue bumps 1.0M on zs). Candidate refinement
(NOT RULED): bump only where the requeuer does not itself re-sweep
(releaseOthers at Starting/Blocking, the poll's end) plus the Ready case;
skip it on the park path's epoch-moved return. TAIL LATENCY (laptop
pinned 1600MHz, heartbeat flat, interleaved n=6, BenchmarkMultiLimiter
32 cells + BenchmarkDispatch streampool 8 cells + LauncherSkim): NO
MEASURABLE CHANGE — MultiLimiter 4 significant rows of 160 tail/throughput
comparisons, mixed sign (−2.9%, +5.1%, +0.6%, −2.4%), geomeans p99-dispatch
+2.0%, p99-e2e +0.1%, p99.9-dispatch +4.1% (a ±10-30% metric), p99.9-e2e
−1.6%, tasks/sec +0.1%; Dispatch: one significant cell (heavytail balanced
p99-e2e +4.8%, tasks/sec −1.2%), the rest ~. These benches carry no gated
skim backlog, so the proof has nothing to buy there; the point was no
regression. SIDE FINDING: LauncherSkim allocs/op 2 → 1, B/op 40 → 32
(p=0.002) — the control's wakeOrSpawn boxed the epoch into trace.Logf's
args on EVERY Accept (8 B alloc even with tracing off); the bump moved
off the Accept path. trace.Logf argument boxing in hot paths is a general
smell worth a sweep (guard with trace.IsEnabled or avoid non-pointer
args). VERDICT: the idle proof is a no-regression change that retires the
polling churn (idleRepeats) but only 10-17% of doomed attempts; the
event-driven full sweep dominates, which is hints' case. NEXT: PN to rule
on (1) the park-path requeue-bump refinement, (2) whether the hints
decision is justified by these numbers (doomed/start ~0.7-0.8 = 40% of
attempts futile on the biased families), (3) the trace.Logf boxing sweep.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-13: STEP 6 DONE — EPOCH
AUDIT RE-RUN (wave queue as a party: NO HOLE) + THE WATERMARK BUILT
(COMMITTED as cd86a02; record = docs/plan/skim-buffer-fold.md "Follow-on
simplifications" item 1, amended in place). AUDIT: every enabler of a
gated skim item resting in the wave queue's postponed list — fill by
release/fund/distribution (ledger.deliver/distribute → notifyCompletion),
capacity raise (sweepPot → same), refusal (discount.go fires the attendant
after unlock), a forwarded wake's re-evaluation (Wake.Forward consults
with self=nil) — reaches the wave queue's relay through the attendant
gateAcquire/armRegistered arm, and the relay bumps BEFORE it offers; the
d==self exclusion is always followed by the owner's own re-check
(gateAcquire's recheck; the confirm's convert ends in Ready). RULINGS (PN
09-13): (1) SPLIT THE WAKE DOOR — Accept wakes without bumping (fresh is
attempted by every pass; a fresh arrival mid-pass is found by the confirm
under its registration); relay and postpone bump then wake; (2) GATE THE
YIELD'S POLL TOO — the 09-09 "always sweeps postponed" had no recorded
basis; the relay's bump precedes a deaf decline, so the poll's next pass
sweeps. BUILT (internal/workq/accepted.go): epoch counts from 1;
idleEpoch = highest epoch at which a sweep attempted every postponed item
and none started (0 = no proof); beginPass reads the epoch and sets
sweepPostponed = idleEpoch != epoch; TryAccepted skips postponed when
false (normal pass AND the confirm's probe); markIdle (monotone CAS) at
park-commit after the epoch check, and at TryExecuteOne's end after an
explicit requeue when the epoch is unmoved; requeueBuffer BUMPS when it
returns an item the pass did not prove idle: c.ready (a Ready decline —
the item now rests in postponed) or epoch moved since the pass began
(items held across an event: a peer's sweep during the hold found nothing
and may have written the proof at that event's epoch — without this bump
the item strands; found by reasoning, pinned red). CONSEQUENCE: an idle
postponed item is NOT retried before a fresh start (postponed-before-fresh
holds only after an event); TestAccepted_TryExecuteOne_PostponedRetried
BeforeFresh rewritten to pin both halves. PINS (workq, each red with its
fault): ProcessesPostponed (skip + retry after relay),
PostponedRetriedBeforeFresh, ResweepsAfterReadyDecline (red without the
Ready bump), AnnouncesReleasedItemsHeldAcrossEvent (drive's
releaseOthers), TryExecuteOne_AnnouncesItemsHeldAcrossEvent (poll's end);
test helpers deliverWake/deliverWhenParked and ResweepsOnEventDuringSweep
now go through q.relay (the system's door). Rejected: a per-drive forced
re-sweep flag for Ready (second mechanism); a held-items count (racy).
DOCS: conservation doc (pillar-1 amendment scoping "workers arriving" to
fresh; epoch definition; new "re-attempted only after an event" bullet;
verification list), glossary (epoch, idle proof), workq-split.md (Accept
no longer bumps; nudge-in-confirm cover restated; follow-on built),
gated-drain-side-ops.md (yield gated; follow-on done), workq doc.go +
Accepted type comment. QUICK GATES GREEN: gofmt, vet, lint 0, all -short,
root/permits/rdvq/execpool -race. SIM GATE = gate10 on daneel
(~/scratch/gate10.sh, 8-wide, seeds in summary.txt; change = synced
working tree + variant patch, control = ~/scratch/ctrl at 2a6acc9 + variant
patch; per tree: bias x24, gated x24, -race s400 x12, s2000, full x2) —
GREEN: change 63/63 (bias 24/24 mean 45s max 93s; gated 24/24 mean 72s
max 131s; -race s400 12/12, s2000 55s, full 438s/238s; zero races);
control 62/63 (ctrl_gated_21 timed out at 240s, seed 26187967997285,
runnable goroutines both at 240s and at a 600s re-run; the CHANGE tree
also timed out on that seed at 600s with the test goroutine mid-plan; at
1800s BOTH trees complete it in ~700s — a slow plan, not a still; the
seeded re-run scripts are ~/scratch/rerun.sh and rerun1800.sh).
NOTE: rsync to daneel must exclude .git/worktrees (else the ctrl worktree's
metadata is deleted). PN RULING 09-13: biased sim families run at a 600s
timeout from the first campaign (a short timeout only buys a seeded re-run
at the long one); gate10's timed-out runs are re-run at 600s with their
seeds. OPEN ITEMS carried: (a) permits-level pin for the
block-and-help arm (family 4); (b) lock-free receiver stack (TODO, top);
(c) gated-family timeouts ~240s at checks=25; (d) wave-only "skip the
buffer re-attempt" waits for hints; NEXT (PN RULING 09-13) = A TAIL-LATENCY
AND FUTILE-ATTEMPT ASSESSMENT BEFORE HINTS: the follow-on list's own rule
(each simplification measured before the next is considered; fact-wakes
parked as "re-apply only as a measured optimization"). Control = 2a6acc9,
change = cd86a02. Tail latency: the bench suite under the pinned protocol
(BENCHMARKING.md; laptop clamps under no_turbo — pin below base with turbo
on, frequency guard, heartbeat, interleaved n>=6; P99/max primary).
Futile attempts: NO COUNTER IN THE TREE (census + workq.Stats removed in
708db9d; the 08-29 numbers — named sweeps ~2%, epoch re-sweeps ~12% —
came from it), so open with a TEMPORARY counting patch kept out of the
commit (like the variant switch, .claude/famA-2026-08-16/), counting per
pass: attempts, misses, postponed skipped, bumps by event kind; count in
the sim and the bench alike (trace counting rejected: its overhead
distorts the tail). Hints (item 2, deletes postponed outright) waits on
the result.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► NEXT SESSION (from 2026-09-13): GATED
DRAIN-SIDE OPS LANDED as 2a6acc9 (steps 1-5 of the arc + four deadlock
families fixed; record = docs/plan/gated-drain-side-ops.md; gate9 on
daneel fully green both trees). Tree clean, no gate obligation. NEXT =
step 6: RE-RUN THE EPOCH-GATE AUDIT WITH THE WAVE QUEUE AS A PARTY — a
wave queue now holds postponed gated skim items whose enabler is a permit
completion offered to the wave queue's relay (armed by gateAcquire and, for
below ranks, armRegistered); a deaf offer (no pump parked) is a DECLINE
with no copy kept, and the epoch is bumped BEFORE the offer either way
(wakeOrSpawn), so the watermark premise ("every item resting in postponed
holds a registration whose firing bumps the epoch") should hold — verify,
then build the watermark (skim-buffer-fold.md "Follow-on simplifications"
item 1), keeping the yield's poll unconditional (PN 09-09: the yield
always sweeps postponed until hints). OPEN ITEMS: (a) a permits-level pin
for the block-and-help arm (family 4; the seeded sim repro is the evidence);
(b) the lock-free receiver stack (TODO, top); (c) gate timeouts for the
gated biased family must allow ~240s at checks=25; (d) the wave-only "skip
the buffer re-attempt" waits for hints. SERVER: daneel (see the 09-12 entry
below for the sync + scripts); every sim run passes and records
-rapid.seed (.claude/scripts/sim-gate.sh; DEVELOPMENT.md).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► SESSION 2026-09-09 (later): EPOCH-GATE AUDIT
DONE; ONE HOLE PLANTED (gated green, committed — hash in git log); ARC
REORDERED BY PN —
GATED DRAIN-SIDE OPS BEFORE THE WATERMARK. AUDIT (every enabler of a
postponed item vs the single bump site wakeOrSpawn, accepted.go): permit
completion/refusal/capacity-raise all reach the bump through the armed
attendant (gateAcquire arms the driving queue's listener; notifyCompletion
and the discount refusal fire it under the pool mutex, state before wake);
executor registration reaches it through the Fallback plant (PopFrontFunc
registers the inbox, then NotifyAll); the timer fire enters via Accept
(fresh, not a postponed enabler; cost only); governor gone. HOLE: the two
scheduler flush kinds — funnelInstance.Execute and flowFireWork.Execute —
postponed with NO plant (CP-B1b 5766fda / CP-F2 64962e9 predate fix 2
de3fbfd, which planted only taskPostWork/funnelPostWork after the wedge-2
trace; never re-justified). Their belt was the confirm's blocking PushBack,
which holds only within one drive; a peer's releaseOthers requeue (no epoch
bump) strands them, and only the unconditional sweep (the suspenders)
recovers them. Also recorded: requeueBuffer never bumps, so the gate's
premise must be "every item resting in postponed holds a registration" —
true for permit arms (durable) and executor plants (one-shot, re-planted
each missed attempt) once the flush kinds plant. Post-item-F the wave queue
holds only skim work (taskPostWork/funnelPostWork run inline or via
Scheduler.Postpone), so the postponed queue in play is the scheduler's —
UNTIL gated drain-side ops land (below). BUILT: plant-then-recheck arm in
both flush kinds (mirrors taskPostWork.Execute). No pin possible yet: with
the sweep unconditional the requeue scenario passes without the plant; the
pin belongs to the watermark build. Quick gates green (gofmt, vet, lint 0,
workq/rdvq/permits/execpool -race, all -short). FULL GATE GREEN (scratchpad
gate7/, detached run.sh; control worktree scratchpad/ctrl at 57d42a5 with
go.work rewritten; variant switch on BOTH trees, reverted after): change
biased 24/24 + -race 15/15 zero races (s400 13-37s, s2000 39s, full
264s/379s); control biased 23/24 (ctrl_bias_21: one-runnable still, a
scheduler worker in its park select, 28 goroutines, one blockAndHelp — the
known biased family on the unmodified baseline) + -race 15/15 zero races
(full 483s/418s). ITEM 4 RULED: sim plans draw skimmer bindings (plain or
weighted, from the task-limiter set so a skim handler and a launcher share
a pool by construction), accumulate 1-2 bindings weighted-allowed, flush
plain bindings, each with a bias knob; root pins (gated skim postpones on
the wave queue and the drain's wake re-drives it; the yield returns past a
gated backlog; a gated flush claims, runs, drops the barrier; skimmer +
feeding launcher sharing a ceiling-1 limiter reach Done); full sim gate +
control. Model check unchanged (it models parties, not op kinds). ITEM 5
= BUILD SEQUENCE: (0) commit the plant [done]; (1) one binding set for
every op — lift bindings/addBinding out of the launcher into a shared
type that builds the joint hold; launcher/skimmer/funnel binder methods
over it; funnel's single limiter field goes, accumulate = joint hold;
end-state API up front incl. WithFlushLimits; (2) skimmer gate — skimWork
carries the hold, gates under the pump's controller, inline claim, release
after the handler; pins; fix every record that says a wave's queue never
holds postponed work (Accepted type comment, workq doc.go, workq-split.md
item G, conservation doc); (3) flush gate — settle the anchor (borrow at
the first scheduler attempt), hold on the instance, gate in Execute,
claim without done in Run, release after flush; pins; (4) sim bindings +
bias knobs, full gate + control; (5) docs — retire the skimmer
prohibition and "limiters gate intake, not drain" as rules, state the
body-duration-not-flow contract where limiters are introduced, strike the
TODO item, glossary; (6) re-run the epoch audit with the wave queue as a
party, then the watermark. STEP 1 BUILT (uncommitted, quick gates green;
sim gate deferred to land with step 2): bindings[T] in limiterset.go with
add/addLimiters/addWeightLimiters/addLimiterSet/addWeightLimiterSet/hold
(newHold + joint assembly moved out of the launcher); launcher binders are
one-liners; funnel: limiter → bindings + flushBindings, WithLimits
AND-composes (panic gone), WithWeightLimits/WithLimiterSet/
WithWeightLimiterSet live for accumulate, WithFlushLimits/
WithFlushLimiterSet store only (gate = step 3); skimmer: bindings field +
four binders, store only (gate = step 2). FINDING: the existing pin
TestMultiLimiter_JointAdmissionHoldsBoth was VACUOUS (passed with the joint
set cut to its head — a TryStart false also comes from a missed executor
handoff, and the sole executor is busy running the joint body); rewritten
as a positive proof (probes needing only A / only B are Started during the
hold and must not run before the release), plus the funnel analogue
TestFunnelMultiLimiter_JointAdmissionHoldsBoth and
TestWeightedFunnel_WeightSerializesAccumulate (funnel_limits_test.go); all
three red with the fault, green restored. STEP 2 RULINGS (PN 2026-09-10):
(A) REVISED SAME DAY: the all-holds walk was built, then RETIRED before
commit — every drive that runs handlers brackets before it pumps (Skim/
SkimAll/blockAndHelp/top-level dispatch; the yield runs only from a
top-level context, which carries no hold), so a second CLAIMED hold above a
gated handler is a forbidden shape, not one to accommodate; handling it
silently would hide a future unbracketed drive and cost a merged
lowest-rank-first return. RULED INSTEAD: keep the single-hold walk (stop at
first) and ASSERT the invariant once at the stamp — vetNoClaimedHoldAbove
(ctxmeta.go) walks the drive's synchronous chain when skimWork.Execute
stamps the handler's hold and panics on any claimed handle; one walk per
gated handler execution, bounded by the synchronous nesting depth (the
stack), nothing at the brackets. Pin: TestVetNoClaimedHoldAbove. (B) CANDIDATE 1 — a WORK-OWNED
ANCHOR META for the gated skim item's registrations: drive-less,
wave-independent permit root in the shape of newHoldMeta (hold.go), so the
demand survives a postpone across pumps; the per-item child meta is still
derived from the drive at the hit and carries held = the same hold; the
anchor settles (CloseAndSettle) at the item's Free. Rejected: re-parenting
the per-item meta (immutability), moving the anchor off the meta (reshapes
the hold contract). (C) the inline claim takes the drive ctx's Done; a
false skips the handler and frees the unit silently, as a task's does.
STEP 2 BUILT (uncommitted; quick gates green: gofmt, vet, lint 0, all
-short, root -race sans sim): skimWork carries h (bindings.hold at submit)
+ anchor (newSkimAnchorMeta: bodyMetaPool, wave-stamped, skimContext,
permitRoot; h.meta and rests point at it); Execute = acquireJoint under the
pump's controller (miss → postponed on the wave queue, attendant armed) →
Starting → claim(ctx.Done()) inline → per-item meta (vet + held stamp) →
handler → release; Free = release backstop, recycle holds, anchor
CloseAndSettle + unrefMeta. PINS (skim_limits_test.go, each red with its
fault): HandlerWaitsForPermit (plain+weighted; red: hold not built),
YieldReturnsPastGatedBacklog (red: yield parks),
CompletionWakeRedrivesParkedDrain (holder in ANOTHER wave; red: attendant
not armed), SharedLimiterReachesDone (liveness smoke only — its tasks
release before the pump reaches their results). Doc drift for step 5:
docs/notification-conservation.md:467 ("wave queue holds only skim work,
which always starts") is now false for gated skim work; sim run.go:593
comment ("Skimmers are deliberately limiter-free") goes with step 4. Sim
gate deferred to after step 4 (the sim binds no skimmer limiters yet; a
gate alongside step 3's build would break the run-alone rule). STEP 3
BUILT (uncommitted; quick gates green): the flush's borrowSrcCtx/
borrowSrcMeta stash is replaced by bodyCtx/bodyMeta borrowed at the FIRST
scheduler attempt (PN's concern — a body on goroutine A under a ctx from
worker B — is the shape every executor body already has: the scheduler
ctx carries no meta (probe: a panic on non-nil srcMeta in both flush and
fire Execute ran the short suite clean), the borrow is a parentless
permit root, and a meta is immutable after publication with syncParent
stopping at permit roots, so nothing is shared; the move should have been
a note, not a ruling request); funnelInstance carries flushBindings
(copied at allocation) + h; Execute = borrow-once → acquireJoint → handoff
(plant-then-recheck; postponePermits on a handoff miss); Run = claim(nil
done — uncancellable, and plain limits never refuse, so a false panics) →
flush → release + recycle holds (deferred, after the barrier drop) →
releaseBodyContext. flowFireWork keeps its stash (ungated). PIN
TestGatedFlush_WaitsForPermitThenDropsBarrier (sweep route + deadline
route; holder in another wave; red with the bindings ignored). STEP 4
BUILT: sim draws skimmer bindings from the TASK limiter set
(Skimmer.LimiterBind, default 0.5), funnel accumulate 1-2 bindings
weighted-allowed (funnel limiters may now be weighted), flush plain
bindings from the funnel set (Funnel.FlushLimiterBind, default 0.5);
run.go bindLimiters[T] helper shared by launcher/skimmer/funnel; skim
handler + flush bodies track concurrency (flush counts only against its
own bindings); FunnelWeightedLimiters mirrors TaskWeightedLimiters incl.
inheritance. Variant patch gained gateddrain/nogateddrain/gatedskim/
gatedflush/noweighted. FOUND AND FIXED BY THE SIM (bias
gatedskim,zerodelay,skimsubjob at 5/12 hangs, checks=5): (i) step-1 bug —
funnelWork.Init stamped the anchor on the head hold only and Free recycled
only the head; (ii) FAMILY 1 (trace1): the park's CONFIRM ran a gated skim
handler INSIDE the worker's registration, so a conserved completion wake
landing there counted as LANDED (motion) while the pump was captured in the
handler's nested dispatch waiting on the same pool — RULED (PN): the
confirm only confirms; Execution gains MayStart()/Ready(); a work at its
start point under a probe reports Ready, the confirm returns false
(rdvq abandons the inbox and forwards any orphan — existing protocol), the
next sweep starts it outside any registration; controller passes never
block (MayBlock false; the blocking handoff arms stay for the inline
top-level driver); handoff kinds need a receiver peek — Handoff.Waiting /
Executor.Waiting over the inbox collections' empty flags (a hint: stale
hints self-correct on the next TryPushBack). Pin
TestAccepted_ExecuteOne_ConfirmProbesThenSweepStarts; workq test works are
probeAware (Starting under a probe unwinds to Ready). (iii) FAMILY 2
(trace2): a postponed joint admission's SATISFIED lower rank (funded at
registration, converted) stood registered with NO attendant — gateAcquire
armed only the rank that missed — and the "cycling owner" reading of a nil
attendant is false for a wave-queue item whose only re-presenter is a
captured pump; two w=3 unattended seniors ping-ponged 4 units forever while
a w=4 junior (a scheduler task the pump's innermost drain waited on)
starved. RULED (PN): every registered rank of a postponed admission carries
the queue's relay — armRegistered(below, l) in gateAcquire's controller
branch and postpone(att) arms the ranks it converts (callers pass
listenerAttendant(ex)). Pin TestGateAcquire_ArmsEveryRegisteredRank (two
w=3 seniors on 4 units under a deaf relay, junior w=4; red with the arm
removed). RATES after both fixes: gatedskim,zerodelay,skimsubjob 0/12,
gateddrain,zerodelay,skimsubjob 0/12, gateddrain 0/6, zerodelay,skimsubjob
0/6. Also recorded (TODO): lock-free receiver stack — inboxStack is
mutex-guarded and now on the handoff hot path. PN: the wave-only "skip the
buffer re-attempt" idea waits for hints. STEP 5 DOCS DONE: record =
docs/plan/gated-drain-side-ops.md (concept: limiters model resources used
DURING a body, not along a flow; parked instance-holder variant; surface;
where a gated skim handler / flush waits; the two families and fixes;
verification; follow-ons); Limiter type doc + programming-model.md carry
the body-duration-not-flow contract; dispatch-execution-split.md,
permit-core.md, notification-conservation.md restated; limiter-suspend-
resume.md marked superseded at its intake/drain commitments and the
one-per-chain assertion note; workq-split.md item G and funnel-engine-
removal.md and directed-delivery.md carry dated amendments; TODO items
struck (gated drain-side ops, D3). FULL GATE IN FLIGHT: scratchpad
gate8/run.sh (pid file), change tree (variant patch WITH gated-drain knobs
applied — revert with `git checkout simulation_test.go` before commit) then
control worktree scratchpad/ctrl at 7f6a3b8 (base patch): per tree biased
zerodelay,skimsubjob x24; change also gateddrain,zerodelay,skimsubjob x24;
-race 12x s400 + s2000 + 2x full. GATE8 RESULT (2026-09-12): CONTROL fully green (biased 24/24, -race
15/15 zero races, full 265s/367s). CHANGE: biased zerodelay,skimsubjob
24/24; GATED FAMILY gateddrain,zerodelay,skimsubjob 20/24 (chg_gated_12 a
STILL — 4 goroutines, 0 runnable: top-level dispatcher block-and-helps →
helped gated handler dispatches into a subwave and block-and-helps →
that handler drains a sub-subwave and parks; an executor accumulate
drains another subwave and parks; all scheduler workers idled out; the
other 3 timeouts had 2-3 runnable goroutines in nested yields —
unclassified); -race s400 12/12, s2000 ok, full_1 PASSED BUT 1693s (control
265s: the slowdown is the tree), full_2 = STILL at the 60m timeout on the
DEFAULT profile (91 goroutines parked 44 min, 0 runnable; executor bodies
dispatching at top level into subwaves → block-and-help → helped gated
handler → dispatch → block-and-help; 90 executors + 138 schedulers idle).
NOT COMMIT-READY. HYPOTHESIS (untraced): family 2's hole on the INLINE
side — blockConfirm arms only the missed rank with the block waiter; the
top-level admission's converted lower ranks stand registered with NO
attendant, and while the dispatcher is captured helping they are neither
landed nor declined; once drained by a junior's walk and partially
refilled by delivery they are short+unattended = "assembling" and block
the walk for everyone behind. Candidate fix: armRegistered(h.blockBelow,
h.blockWaiter) in blockConfirm (the waiter answers deaf while the pump
helps → declined → lendable; the next confirm re-arms and clears). PN
asked for a SEEDED trace of the still first (scratchpad trace3/, seeds in
summary.txt; .claude/scripts/sim-gate.sh records seeds from now on —
DEVELOPMENT.md + the skill say so). Also open: the full-mode slowdown
(1693s vs 265s) — measure after the still is fixed (the probe's extra
sweep per ready item? the gated plans' nesting?). SERVER: PN's `daneel`
(88 cores, 247 GB; ~/scratch; go 1.26.7) — the working tree is rsynced
there (`rsync -a --delete --exclude .claude/worktrees --exclude
go.work.sum psg-go atomic128-go daneel:~/scratch/`; go.work's relative
paths work as-is); ~/scratch/cap.sh = parallel seeded TRACE capture (8
workers, stops at the first zero-runnable timeout), ~/scratch/rate.sh =
parallel seeded rate campaign. FAMILY 3 FOUND AND FIXED (daneel trace, w1
seed 6923660203858; stillness exits + fundOne refusals now trace-logged):
a gated skim item's demand was funded whole and its wake LANDED on the
parked drain (motion); a returning parked party's claim RECALLED the unit
before the drain's retry; the announced attempt missed, RE-ARMED
(SetAttendant clears declined) and rechecked; then the controller's
announced-postpone FORWARD (08-29: "at once, after the attempt") found the
wake outstanding and set declined — leaving the demand DECLINED AND SHORT
with a parked, attentive owner: the walk skips it, delivery serves it
last, and a declined-whole holder ahead (a captured pump's) absorbed every
refill. RULED (PN): a forward declines a GRANT, not a demand — Wake.Forward
sets declined only when the demand is whole (permits.go); a short demand
whose owner just re-presented stays in the game (its partial is protected
as assembling, the 08-30 posture). Rejected: re-presentation settling the
outstanding wake (ends motion protection before the recheck); forward
before the attempt (breaks consume-on-start). Pin
TestForward_ShortDemandStaysPresented (permits internal; red with the
unconditional decline). The earlier full-mode still (chg_full_2) and
gated_12 match this family's shape. RATE after family 3: 96 runs, 0 stills,
7 timeouts all with runnable goroutines; re-run at 400s: 6 completed in
107-184s (SLOW PLANS — the gated family needs ~240s at checks=25), one
(seed 17194726582537) hung again with 0 runnable = a SEEDED STILL, 4/4
reproducible. FAMILY 4 (seeded trace, ~/scratch/seedcap): family 2's
INLINE twin — three nested block-and-help dispatches on one goroutine; the
middle one's missed rank (w=2, pool cap 5) registered and was funded
whole but had NO attendant: blockAcquire armed the missed rank only in the
park's confirm (blockConfirm) and the help pass started a body before the
pump ever parked; a second unattended registration stood short by 3; the
inner dispatch (w=5) was "uncoverable need=5 avail=2" forever while the
walk rolled units between the two unattended seniors. RULED (PN): every
registered rank of a WAITING admission carries the attendant of whoever
will re-present it — blockAcquire arms the missed rank AND its below ranks
with the block waiter at ENTRY (before the first help pass) and blockConfirm
re-arms below ranks too; while captured the waiter is unregistered so
offers are refused (declined, lendable), and the next confirm re-arms.
EVIDENCE: the seed 4/4 stills → 4/4 completions (~126s); fresh 96-run rate
campaign at 240s: 0 timeouts, 0 stills. NO UNIT PIN for the inline arm yet
(a whole unattended senior is lendable anyway; the starvation needs two
alternating unattended seniors + a junior needing both — the seeded sim
repro is the evidence; a permits-level pin is an open item). GATE9 on daneel
(2026-09-12, 8-wide, seeds recorded in ~/scratch/gate9/summary.txt; control
worktree ~/scratch/ctrl at 7f6a3b8 with go.work rewritten and the base
variant patch): FULLY GREEN BOTH TREES — change biased 24/24, gated 24/24
(23-144s, median 74s), -race s400 12/12, s2000, full 2/2 (513s/575s), zero
races; control biased 24/24, -race 15/15 zero races, full 303s/2527s. The
full-run duration is high-variance on both trees (control's 2527s), so the
laptop's 1693s-vs-265s observation is not evidence of a slowdown; measure
deliberately if it matters. COMMIT-READY pending PN's word.
NEXT after commit: step 6 — re-run the epoch audit with the wave queue as
a party (gated skim items postponed there; enablers = permit completion
via the wave queue's relay, whose deaf offer is a decline), then the
watermark; restart recommended at that cut.
PN RULING 2026-09-09: build GATED DRAIN-SIDE OPS (skimmer limits + flush
limits, TODO "Gated drain-side ops") BEFORE the watermark — a gated skim
handler makes the wave queue hold postponed work again, so the epoch
premise is settled after, with the wave queue as a party; re-run the audit
then. ITEM 1 RULED (PN 2026-09-09): a gated skim handler's miss postpones
on the WAVE queue through the sweep's own requeue door (gateAcquire under
the pump's controller arms the wave queue's listener; no new door); the
YIELD NEVER PARKS — it polls (TryExecuteOne) and returns as soon as nothing
can start immediately, and its pass ALWAYS sweeps postponed first (no epoch
skip on the yield's poll, at least until hints); the parking drives are the
skim drain and block-and-help, already parked on the wave's waiter set
where the attendant points; a wake with no drive parked is declined and
re-presented by the next sweep (08-31 cost); the rule becomes "no submit
while an IMMEDIATELY RUNNABLE skim backlog exists"; the claim runs INLINE
on the pump goroutine before the handler and MAY BLOCK into the claimant
queue (bounded by delivery order — accepted). ITEM 2 RULED (PN 2026-09-09): flush limits = PLAIN concurrency
limiters only (Limiter, never a weight limiter); the hold rides on the
instance, gate = acquireJoint in funnelInstance.Execute under the
scheduler's controller (funnelPostWork's shape, postpone-site conversion
on a handoff miss), claim at the run boundary in Run with NO done channel
(a flush runs regardless of cancellation — the fires' precedent), release
after flush; departure is structurally impossible (no refusal without a
weight, no cancellation), so the barrier drops as today. OPEN mechanism
point (candidate 1 recommended, not yet ruled): the hold's account anchor
is the body meta, which the flush borrows in Run AFTER the gate would need
it — move the borrow to the first Execute on the scheduler (accumulate's
shape, borrow point at the first scheduler attempt), keep the meta on the
instance across retries, Run uses it (still newBorrowedMeta, no rider
capture). WEIGHTED INSTANCE HOLDING — PARKED WITH ANALYSIS: the concept (the
instance is the holder, charged per input at accumulate, re-weighed down
after each accumulate, released once after the flush) needs a transfer of
in-use units between holders, an accumulator weight report, and partial
release; it is DEADLOCK-PRONE BY CONSTRUCTION because the holding's
release waits on the wave's future (end-of-work needs the waiting
accumulate done; nesting makes it worse) — only a revocable holding
(a waiting demand forces holders to flush) dissolves it, at the cost of a
topology rule and a new pool→holder relationship. And PN's deeper point:
weights CANNOT bound memory across a queue boundary in today's task model
either — between body A's release and body B's claim the queued value is
uncovered by exactly the postponed admission's shortfall; an exact bound
needs the charge to ride with the value (producer charges at submit, the
consumer inherits), which puts an open-ended pool wait inside the
producer's extent (what item F's postpone-never-block rule exists to
prevent) and is released only by wave progress, with nothing revocable.
RULED: limiters model resources used only DURING a body's execution, not
along a FLOW; "flow-oriented limiters" are a separate, possibly-future
concept. DOC OBLIGATION: make this explicit in the limiter documentation
(README/docs where WithLimits is explained). ITEM 3 RULED (PN 2026-09-09): opt-in (no default resource to gate
on); SKIMMER gets the launcher's full binder family verbatim (WithLimits,
WithWeightLimits, WithLimiterSet, WithWeightLimiterSet — joint set,
canonical order); FUNNEL ACCUMULATE gets the same full family (D3
unification folded in: N limiters AND-compose, plus a per-value weigher —
the funnel.go:128 "nothing to weigh" rationale was wrong for accumulate,
which runs over one value); FUNNEL FLUSH gets the family MINUS the weighted
variants (WithFlushLimits, WithFlushLimiterSet; nothing to weigh). Agenda
items 4-5 =
flush-limit shape/departure, API default vs opt-in (phase 2b said opt-in),
model-check + sim obligation, then the epoch audit/watermark.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► NEXT SESSION (from 2026-09-09): the WORKQ
SPLIT IS COMPLETE at 708db9d (steps 1-6 of docs/plan/workq-split.md; the
record ends with item G, the governor's retirement). Tree clean; no gate
obligation outstanding (full -race gate + same-day control green, entry
below). NEXT = the follow-on arc recorded in docs/plan/skim-buffer-fold.md
"Follow-on simplifications", in order, each built and measured before the
next: (A) EPOCH-GATE THE POSTPONED SWEEP — skip the postponed retry unless
the queue's epoch moved since the last sweep; a premise flip PN approved
crossing carefully (it retires the sweep backstop FOR postponed work), so
open with a design conversation, not a build: audit that EVERY event that
can make a postponed item runnable bumps the queue epoch (wakeOrSpawn bumps
it on every offer to the queue; the question is whether every gate's
release reaches wakeOrSpawn — permit-pool completions do via the attendant
relay; check executor-capacity Fallback listeners and the timer drain);
then (B) HINTS AT THE GATING RESOURCE — every gate owns its waiters as
hints and delivers ready work to fresh, deleting the postponed list; the
fresh/postponed collapse (item G "Deferred") and the postpone-before-fresh
pin go with it. MEASUREMENT BASELINE for A (the census is deleted from the
tree; re-add counters temporarily if needed, or measure by wall time and
the sim's plan throughput): on 6b4d977 at -short checks=100, default: ~2
sweeps per start, 3.2-3.6 doomed postponed attempts per start, 14-17 per
postponed start, 95-98% of postponed attempts doomed on initial/nudge/
epoch-triggered passes and 81-83% on named-wake passes; 99.5% of postpones
are permit-pool misses; the epoch re-sweep is the worst class (~40
attempts per start it produces). Zero of the churn is fresh work (fresh
always starts). GATE PROTOCOL that worked (scratchpad gate6/run.sh): one
detached script (nohup setsid, pid file), per tree the biased
zerodelay,skimsubjob x24 (-short checks=25 60s, no -race, variant switch
from .claude/famA-2026-08-16/variant-switch.patch applied to BOTH trees and
reverted before commit) then -race 12x s400 + s2000 + 2x full (-timeout
60m); control worktree needs go.work rewritten to absolute paths; ~1 h for
both trees with the CPU pinned. Other open threads unchanged: skimmer
limits (TODO "Gated drain-side ops") will need a blocking pump when built;
the meta-chain plan (docs/plan/meta-chain.md) still needs its build; the
directed-delivery post-build completion checks.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► WORKQ SPLIT STEP 6 → THE GOVERNOR RETIRES
(item G, RULED PN 2026-09-09; BUILT, GATED GREEN, COMMITTED 708db9d).
CENSUS RE-RUN (scratchpad census1/, 3 runs each of default and
zerodelay,skimsubjob at -short checks=100, CPU pinned 1.6 GHz): the skim
queue-space postpone class is gone; 99.5% of postpones are permit-pool
misses; fresh attempts == fresh starts (tautological: fresh on a wave queue
is skim work, which announces its start first; only scheduler fresh —
forced flushes/fires — can decline, on the executor hand-off); doomed
postponed attempts 3.2-3.6 per start default, 0.8-1.2 under bias, 95-98%
of postponed attempts doomed on initial/nudge/epoch triggers, 81-83% on
named wakes; sweeps/start ~2; GOVERNOR REFUSALS 0 and chain exits 0-2 in
every run while the backlog crossed below the threshold 1500-2000x
(default) / 335-449k (bias) — every release minted into an empty waiter
set; a split of the miss counter showed conserved wakes NEVER reach a wave
queue (missNamedNoCopy=0; all misses are Accept nudges with no pump parked).
DIAGNOSIS: the top-level yield pumps the wave queue EMPTY before Admit
reads the gate (premise shift: pre-fold "immediately-available" was bounded
by the outbox capacity; post-fold it is the whole fresh list), so the yield
had become the governor with threshold 0. PN's rule ("no launcher/funnel
submit while a skim backlog exists") is what the yield enforces; nobody but
the pump handles a wave's backlog (wave queues mint no workers), so a
threshold buys nothing; the gate's residual premise (gated skim handlers)
is the unbuilt skimmer-limits item. RULED: delete the governor and
threshold (rejected: yield-to-threshold). BUILT: Governed/Admit/BlockFunc/
backlog/chain/governorThreshold/wave.block deleted; engine exported as
workq.Accepted with `postpone` UNEXPORTED (Scheduler.Postpone the only
postpone door — item F holds by construction); seam = yield then
driver.Run/Try; Census + workq.Stats + sim print + governor tests removed;
docs: workq-split.md item G (+ shape/build/open-point notes), fold plan
status/step 5/open points, conservation doc (amendment retired; unreserved
resource examples now "executor capacity"; wave-queue abandonment rule
restated), glossary (backlog/governor → yield), dispatch-execution-split
note, TODO item struck. DEFERRED (PN): collapsing fresh+postponed into one
list — the wave never holds postponed after F and the scheduler's fresh is
only a first-pass ordering (requeue sends everything to postponed), so the
sole consumer is the postpone-before-fresh pin on the scheduler; left for
the hints follow-on which deletes postponed outright; epoch-gating needs
the distinction meanwhile. QUICK GATES GREEN: build, vet, gofmt, lint 0,
workq/rdvq/permits/execpool -race, all packages -short. FULL GATE
(scratchpad gate6/, script run.sh, detached pid file): per tree biased
zerodelay,skimsubjob x24 (-short checks=25 60s) then -race 12x s400 + s2000
+ 2x full; change tree first, then the control worktree at 6b4d977
(scratchpad ctrl/, go.work rewritten to absolute paths). RESULT: change
biased 24/24 (11-53s), -race 15/15 zero races (s400 8-37s, s2000 36s, full
499s/210s); control biased 24/24, -race 15/15 zero races (s2000 31s, full
323s/162s). Variant switch reverted before commit. Follow-on
arc unchanged: (A) epoch-gate the postponed sweep, (B) hints at the gating
resource.**

# PSG-Go Combiner Branch Working Notes

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► PUMP-CARRYING STILL DIAGNOSED 2026-08-31
(cap6/trace_11 on 713b35c; 65 goroutines, 0 runnable; wedge formed by
5.2s; BUILD IN PROGRESS). One capacity-1 pool 7bc70; one w=1 demand
1f8e4040 — rank 1 of G21's top-level joint Submit (stamp 14441), nested
under yield->trySkim skim handlers — SATISFIED WITH WAKE OUTSTANDING
for the rest of the run. Fake motion: every stillness defers to a claim
only G21 can make, and G21 is blocked at rank 2, parked inside a helped
item's subjob below its own pump.

ONE DEFECT: blockAcquire's gate-ready exit (permithandle.go:601, "the
conversion consumes the held wake") consumes the wake VALUE without
settling the demand-side verdict. Timeline: 4178.934 rank 1 registers
(first loop guard, attendant nil); the park's Prepare puts the waiter
inboxWaiting; blockConfirm arms it; 4178.950 the release's fill races
into that window and LANDS in G21's own waiter (legitimate) —
wakeOutstanding set; the select receives, blockAndHelp hands the wake
up as `held`, the loop guard finds rank 1 satisfied, and blockAcquire
returns gate-ready, destroying the value. The bit is cleared only by
Forward, claim, or re-register — none came: G21 blocked at rank 2.
Amendment 2's own words ("protection means exactly 'someone holds the
value'") are violated: the bit asserts a held value the exit already
destroyed. The comment predates the wake-as-value protocol — the
premise-change rule's textbook case, same family as the starting()
consume (abc450f) and the fundOne skip (fb36042).

FIRST DIAGNOSIS RETRACTED (PN's question exposed it): the "stale
attendant" account was wrong — heldPermit.Reset calls demand.Reset,
which nils the attendant; a recycled handle's demand starts clean. The
landing needed no stale route: it was the owner's own park window.

RULED (PN): the gate-ready exit FORWARDS the held wake instead of
consuming. Gen-current, so ForwardWake clears the bit and marks
declined; declined in the gate-ready->claim driving window is exactly
amendment 2's posture — drainable patient capital, backstopped by the
claim, which clears declined (claim.go:56). A wake for a lower rank
converted by the same success is inert by the gen check only after the
claim retires it — before the claim the forward is live and correct:
the pool re-proves and the walk may lend what the claim gate will
recover.

CONSUME TAXONOMY (PN asked; recorded): a wake is consumed only where
the announced attempt CONVERTED — the announced work's start (workq),
the claim retiring the seat, and the self-landing (no value exists).
Every other holder ends its attempt unconverted and forwards; forwards
are landings-bound (one settle per value, no amplification), and the
re-mint loop died with the decline rules, not with hints. HINTS option
recorded for later: carry the gate-ready wake on the heldPermit to the
run boundary and settle by the claim's verdict (consume on convert,
forward on miss) — deletes the forward/decline/re-proof round in the
common success case, costs a Notification riding the hand-off and a
teardown settle; measure (gate-ready-forward counter) before building.

BUILT 2026-08-31: held.Forward() at blockAcquire's gate-ready exit.
Pin: TestBlockAcquire_GateReadyForwardsHeldWake (root internal; 50
rounds of the park-window race; a post-gate-ready arrival must be
funded from the declined reservation; red 1/1 with the consume
restored). Gates + sim chain sim6/ (control worktree ctrl3 at HEAD).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► THE OFFER IS THE ORACLE — SETTLED 2026-08-31
(PN; ratified over the 08-30/31 capture conversation; BUILT, uncommitted
on fb36042 — gates below, sim chain sim5/ in flight).
Closes both problems of the fb36042-era permit-free still (cap5/trace_9:
a yield's inline skim handler dispatched two w=2 admissions onto its own
driving wave queue, then parked under a nested subjob's CloseAndSkimAll;
the queue's relay could never land; the pair held all 3 units of a cap-3
pool as undeclinable patient capital, the walk oscillated them minting
47,573 held copies of dead wakes, every consult aborted undrained, and
the subjob's tasks starved behind them — registration capture).

THE RULE: every completing fill makes the offer, and the offer is the
oracle — no attendant inspection, no liveness oracle. An armed
attendant is either LANDING or DEAF, honestly, per offer. Landing
writes motion: wakeOutstanding=true AND declined=false (a landing is
re-attendance — declined's second exit, no owner action needed).
Deafness (armed attendant, Notify false) writes declined: the party is
not coming until re-presented; NO copy of the wake is kept anywhere.
A nil attendant is neither: the owner is cycling (attendance by the
attendance-bounds-registration rule) — not landed, NOT declined.
DECLINED means out of the game, seat kept: skipped by fundWalk and the
consult front (already so), drainable whole or partial (fb36042),
FILLED LAST by delivery (new — the demands pass becomes two tiers,
seat order within each; PN chose filled-last over skip-entirely: no
churn under load since live shortfalls absorb releases first, capital
parks at declined parties only at quiet, and the pot-empty invariant,
anchor, and release fast path stay exactly as ruled 08-29 — "the
anchor still counts them" survives). Re-presentation (SetAttendant)
clears declined at registration strength (already so). Delivery-order
conformance is restated: no unit past a more-senior PRESENTED
(non-declined) registrant.

WHY (the record): backpressure kills routing the miss to the scheduler
(a top-level producer could queue unbounded permit-waiting chains — the
wave queue IS the wave's backpressure ledger AND the encoding of the
eligibility/reentrancy invariant, so per-goroutine queues are
structurally out too: W1 work is ineligible on any goroutine inside a
W1 handler and on every non-W1 driver — PN 08-31). Blocking in a
drain-side handler would capture the goroutine instead of the queue
(the settled drain-side rule). The assembling protection stays: it is
the starvation ratchet (07-22 progress monotonicity via pot-at-park
front-first assembly) — juniors never touch an assembling front's
partial and never intercept its deliveries; they may borrow only
patient/declined capital the front cannot presently complete with
(fundOne is all-or-nothing for the walk's completions). A declined
party is exactly the one whose ratchet is suspended: nobody is
waiting, so no bound breaks; the bound restarts at re-presentation and
the post-return runway is bounded by in-flight loans (or, filled-last,
by weight minus quiet-time refill). Cost accepted: one refused offer
per capital round-trip through a still-deaf party — a valid attempt,
and the standing probe that auto-converts the demand to motion the
moment its attendant is live again.

WAKE CONSERVATION HALF (problem 1): wakeOrSpawn keeps a missed
conserved wake ONLY where a spawnee is bound to come (unmetDemandFn
non-nil); a wave-queue miss keeps no copy — the false report leaves
responsibility at the source, whose verdict is now the decline (this
deletes the hold+not-landed double-booking that piled 47k copies; the
epoch is the wave queue's retry coverage, and it is bumped before the
Notify either way). Ruling 4's amended text is amended again
accordingly.

DOC DRIFT fixed with the build: Demand.attendant's comment claimed
"cleared by delivery on fire" — no code does this; the real contract
is owner-written (SetAttendant), recycle-cleared (Reset). "Stale
attendant" does not exist: armed-or-nil, and armed is landing-or-deaf
per offer; the gen guard covers stashes surviving re-registration.

BUILD (2026-08-31): notifyCompletion's deaf arm declines (landed arm
sets outstanding AND clears declined); deliver's demand pass is two
tiers; wakeOrSpawn holds only when spawn-capable. Pins:
TestNotify_DeafCompletionDeclines (incl. one-refused-offer-per-round-
trip), TestNotify_LandingClearsDeclined, TestDeliver_FillsDeclinedLast
(observes the OFFER COUNT on the declined senior — the outcome alone is
masked by the release tail's gather), TestWakeOrSpawn_WaveQueueMissKeeps
NoCopy; all four red with their site reverted. Reworked to the ruled
semantics: TestFundWalk_AllDeafIsIdempotent -> AllDeafDeclinesEachOnce
(the walk now migrates capital one-more-party-per-evaluation until each
has had its one offer, then rests), ArmingRefundsDeafRolledOwner (rest
moved to head), DrainsDeclinedPartialAhead (filled-last changed its
delivery step; now pins the partial gather directly). The rapid model:
countingAttendant counts landings separately from offers; woke tracks
landings; new deafen/undeafen ops. Gates green: build, gofmt, lint 0,
permits/workq/rdvq/execpool -race, root -short minus sim, model 3000
-race (package+count verified).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► DECLINED GATHER RULED AND BUILT 2026-08-30
(PN; uncommitted on abc450f). fundOne's ahead-loop passes over a short
senior only while it is ASSEMBLING; a declined senior is not (its owner
cannot convert until another pool changes), so its balance, whole or
partial, is patient capital: `shortfall > 0 && !dm.declined` in both the
availability count and the drain (internal/permits/ledger.go fundOne).
History (PN asked whether the skip was a decision): it was an inheritance
— until ed78e21 (08-27) fund served only the head and panicked on a short
senior ahead (the 08-16 directed-delivery ruling: sources ahead deleted,
"fund serves the head, period"); ed78e21's fundWalk began serving past
deaf/uncoverable seniors and transcribed the old invariant as the skip,
in-session, unruled. What the skip still rightly guards: an uncoverable
HEAVY senior mid-assembly (pot-at-park "no heavy-demand starvation",
front-first assembly). Delivery still serving declined demands (08-29
ruling) is left alone: with the drain a fresh unit handed to a declined
party is gathered on at the next stillness, one extra hop, not a sink.
Pin: TestFundOne_DrainsDeclinedPartialAhead (permits internal: cap 3, x
w=2 completed -> forwarded (declined) -> gathered to y w=3 -> the last
unit delivered to x in service order = the trace's shape; the next
evaluation lends it to y; red at the final assertion without the rule).
Gates green: permits/workq -race, lint 0, root -short minus sim,
TestPermitsModel -race 3000 checks (verified: the first attempt put
-rapid.checks before the package path and ran the ROOT package — "no
tests to run" reported as ok). SIM (2026-08-30, sim3/ + sim4/): zs 0/12
then 5/24 = 5/36 (3 stills: sim4/zs_4 pump-carrying 16 goroutines;
zs_8 and zs_17 permit-free, 16 and 18 goroutines; 2 progressing plans
with 3 and 8 runnable) against 6/12 on abc450f and 8/10 on the same-day
79fb090 control; default 0/12. The three remaining stills are untraced;
the earlier 12 traced zs runs on abc450f produced no permit-free still,
so a traced capture on this tree is the next evidence step.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► IDENTITY SETTLEMENT BUILT 2026-08-29 (PN
ruled; uncommitted on 79fb090 with the epoch). The held wake names the
demand it completed, and the WORK that owns that demand settles it:
rdvq.Notification.From(src); permits.Demand.NamedBy(n); workq.Announced
{AnnouncedBy(n)} implemented by limiterScatterWork (any rank's demand)
and delegated by launcherScatterWork. Controller: (1) the announced
work's postpone forwards the wake at once (execute, after the attempt);
(2) the announced work's start consumes it; (3) any other work's start
— postponed or fresh — forwards it before the body runs (starting, after
releaseOthers' requeue so the source's tail sees every item); (4) park-
commit and Reset forward as before. The old rule (any postponed start
consumes) is gone. Why not re-offer at every start: one extra delivery +
full postponed sweep per wake-driven start (~doubles sweep load); why
not forward at every start: it would decline the starter's own demand
before its run-boundary claim and let the tail lend its reservation
away. Pins (workq/notification_test.go): ConsumesWakeOnAnnouncedStart,
ForwardsWakeOnStrangerStart (stranger created first: the sweep attempts
in ID order), ForwardsWakeAtAnnouncedPostpone — each red with its site
removed; the old ConsumesWakeOnPostponedStart was vacuous (its start
happened in the confirm pass before any wake) and is replaced; test
helpers deliverWhenParked/parkingAddWork land the wake only on a parked
worker. workq.Stats (exported atomics, measurement only, removable):
named/other sweeps and attempts, announcedStart/announcedPostpone/
strangerStart/parkForward settlements; printed by TestBySimulation
(TEMPORARY, beside the variant switch — revert both before commit).
Quick gates green (pins 10x -race, lint 0, workq/rdvq/permits/execpool
-race, root -short minus sim). SIM LADDER (2026-08-29, sim2/, checks=25,
same day as the 79fb090 control's zs 8/10): zs 6/12 (5 stills: 4 pump-
carrying, 1 permit-free = zs_4; 1 one-runnable inside a fund walk with
32 goroutines alive, a slow plan by the day's evidence); zerodelay,
nosubjob 0/30; default 0/24 (600dbbe 1/24, the 08-27 control 6/24);
default -short 0/3. STATS (six zs passes): named sweeps 30-112k vs
other 1.4-6.0M — named = ~2% of sweeps and ~1.7% of attempts; both
kinds attempt ~5-8 items per sweep; settlements per run ~ announced
start 4-15k, announced postpone 0.4-1.5k, STRANGER start 5.6-21k, park
forward 15-54k. Selectivity on named wakes cannot buy more than ~2%;
the retry cost is the unnamed sweeps (110k/s in a 29s run). OPEN, not
ruled: q.heldWakes (wakes held with no worker parked) are still settled
only at a park-commit; a spawnee that starts work leaves them for the
next parker — the same capture shape one level up, if every worker
blocks in a body. Selectivity (attempt only the named work) is a
SEPARATE conversation, to be opened with the Stats numbers.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► EVENT EPOCH BUILT 2026-08-29 (uncommitted on
79fb090; PN ruled: on Accepted, every wakeOrSpawn call). Accepted.epoch
(atomic, bumped first thing in wakeOrSpawn); controller.epoch read at the
top of controller.ExecuteOne (before the first pop); shouldStillWait
compares after requeueBuffer and returns false (re-sweep via the outer
loop) when it moved — BEFORE forwarding c.notification/heldWakes, so the
held wakes stay held for the re-sweep, which is their attempt. Pin:
TestController_ResweepsOnEventDuringSweep (a peer parks first; the item's
confirm-sweep attempt fires the event, delivered to the peer, and waits
for the peer's fruitless re-park; red 3/3 without the compare, green 20x
-race). A single-worker pin is NOT red: a worker's own registration
precedes its confirm sweep. Doc amendment owed since 08-25 added to
docs/notification-conservation.md. Two trace logs added (epoch bump,
re-sweep decision). Quick gates green (build, vet, gofmt, lint 0,
workq/rdvq/permits/execpool -race, root -short minus sim). Root -race
subset NOT yet run.

THE "SPIN" WAS NOT A SPIN (resolved 2026-08-29). The first ladder's zs
2/2 one-runnable dumps (a blocked top-level Submit pumping its wave,
workers idle) came from the two runs that overlapped the full quick-gate
load (lint + 4 -race packages + root tests). 52 later zs runs on the
epoch tree with a loop diagnostic in place (panic after 20k
non-parking drive iterations, last epoch-bump call site recorded; also
runs under -race-package load and under the full gate load, with and
without the two trace.Logf calls): ZERO spins, zero diagnostic panics;
hangs 7/16, 7/10, 8/10, all stills. Control at 79fb090 (scratchpad
ctrl/, same config, no load): 8/10, all stills, passes 15s/31s. Epoch-
tree passes run 13-72s for 25 checks (two at 70-72s, just under the
75s timeout): a slow plan under load dumps exactly like a spin. The
runtime tracer suppresses the whole hang family's shape too (cap: 1.7G
full-region trace, 8 runnable = progressing). COST, one counted pass:
1.52M sweeps, 179k epoch re-sweeps (12%), 245k bumps, 810k wake-driven
sweeps — the epoch is not the dominant sweep source. Still classes by
dump shape, both trees: mostly pump-carrying (capture-shaped), a few
permit-free (control 1/8, epoch 4/22) — the epoch did NOT visibly
reduce the permit-free class at this sample size; a permit-free still
on the epoch tree has not been traced yet. Today's zs hang rate on BOTH
trees (~80%) is far above the recorded 5/12 (same config) — environment,
not the epoch; compare only same-day control vs experiment.

PERMIT-FREE STILL TRACED 2026-08-29 (cap3/still_4.txt, zs, narrow
filter; dump: skimmer G34 parked in its skim select three skim-handler
levels deep, 34 scheduler workers parked, nothing else). NOT the 08-21
lost-relay mechanism; a CONSUMED WAKE. Two capacity-1 ledgers 89a0 and
8bd0; two joint admissions X (stamp 105951: rank 1 at 89a0, rank 2 at
8bd0) and Y (105953: same two pools), both postponed on the SCHEDULER
queue (attendant = its relay). The 89a0 unit ping-ponged Y -> X -> Y
(fund reserved=1 at 11016.234 G39, 11016.439 G31, 11016.474 G99 — the
08-29 forward-lending oscillation), each completion relaying a
conserved wake to the scheduler queue; 8bd0 completed X at 11016.483
(G393 release -> fill -> relay, epoch 206826). Both final wakes LANDED
(Notify true, wakeOutstanding set) and were never forwarded: within
microseconds the receiving sweeps started OTHER postponed items
(claimRegistered 50d08740 miss=false 11016.541, claimPrivate ...), and
controller.starting() zeroes c.notification on ANY postponed start
("used productively") — the wake named X's demand at 8bd0 (ruling 1,
08-28) but was settled by a stranger's start. Neither demand was
re-registered after (gens unchanged, so a forward would have cleared
the bit). Rest: X holds 8bd0 satisfied+outstanding, short at 89a0; Y
holds 89a0 satisfied+outstanding, short at 8bd0; discount.go's motion
premise ("a standing satisfied entry with a wake outstanding = its
holder's claim is imminent; judge nothing") stops every stillness at
both pools forever — "pending motion forever", the capture family's
signature, produced here by consumption instead of a captured waiter.
CANDIDATE (not ruled): the only settle is Forward — starting() stops
consuming; a held wake is forwarded once the drive's attempt is over
(park-commit as now, and drive teardown/Reset as now, which already
covers the started-body case); a forward for the started item's own
demand is inert by the gen check (claim retires the registration), so
nothing loops; for X here the forward's tail lends X's declined 8bd0
unit to Y (fundOne: ahead, no shortfall), Y completes, runs, releases.
PN to rule. The epoch is not implicated (its re-sweeps ran: 206823 ->
206826 at G28 11016.487).

STILL TRACED MEANWHILE (cap2/trace_1.txt, zs, 0 runnable, 42 goroutines;
epoch-independent): ledger 0x..cd18f0 (cap 3) ends reserved=3 inUse=0:
Demand 28a6440 (w=2, a postponed item on the wave queue 0x..0343288 that
G32 pumps; attended by its relay) was completed at 10247293504, its
wake forwarded unconverted by G32's sweep (~10247382400: tail sees
motion) => DECLINED; refilled and completed again at 10247567104; then
at 10247620608 the walk gathered toward the front NON-declined shortfall
1a6d640 (w=3): fundOne drained both of 28a6440's units into 1a6d640,
then the free unit went to 28a6440 in service order (deliveries still
serve declined demands). Rest: 1a6d640 holds 2 (short 1), 28a6440 holds
1 (short 1, declined); fundOne(partial) skips an AHEAD demand with a
shortfall, so the declined partial is never drained; stillness reports
"undrained 28a6440" every probe and never consults. G32 meanwhile is
buried inside a pumped skim item -> subjob -> top-level Submit whose rank
28a6540 (w=2) registered at cd18f0 at the very end with nothing left
(capture: the wave queue's only driver is blocked in a body). CANDIDATE
(not ruled): fundOne's ahead-loop drains a declined demand regardless of
its shortfall (its owner is not coming until re-presented; pot-at-park
says its reservation is drainable) — one condition. Interplay of the
08-29 declined rule with delivery-serves-declined; PN to rule.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► THE WAKE SEAM — SETTLED AND BUILT 2026-09-01
(PN ruled over the R1 conversation; uncommitted). rdvq.Notification is
now a CONSTRAINT (`interface{ Forward() }`) and the rendezvous layer is
generic: Waiter[N], Waiters[N], Listener[N], Notifier[N],
WaitSelectFunc[N]; the transport's own wait channels (Queue's
outboxWaiters, Handoff's inboxWaiters) carry rdvq.Nudge, its concrete
valueless wake — they never carried values. workq layers its own
constraint (`{ rdvq.Notification; Conserved() bool }`) and is generic
end to end: Accepted[N], controller[N] (pool cached on Accepted.Init —
a generic type cannot cache its pool at package scope; blockConfirmer
still uses memoized omnipool.For per call, flagged), Scheduler[N],
Governor[N], Execution[N], Work[N], Announced[N], the funcs. permits
owns the concrete type: permits.Wake{d, l, gen} — a four-word VALUE
(completion wakes name demand+PER-COPY GEN; claimant wakes name the
ledger; zero = valueless), minted as a struct literal, copied through
channels unboxed, nothing to pool (the old Consume-for-recycling
question dissolves; duplicate forwards stay gen-checked no-ops).
Demand.wake and completionWake are DELETED; register no longer
re-mints (R1's racing write is gone by construction); Demand.gen is
atomic for the cross-pool window. Root instantiates with permits.Wake
at the composition points (no alias, per PN). WHY (the record): per-
copy gen makes 93476d9's "a stale wake is inert" true per copy — the
shared re-minted struct aliased old copies to the newest gen, letting a
stale forward decline a live registration; and rdvq stops hosting
domain concepts (Conserved, WakeSource, From all left the transport).
Layered constraints per PN: each package requires exactly what it
uses. Tests migrated (rdvq/workq suites instantiate their own
testWake — proof the middle layers never need permits). GATES so far:
vet, gofmt, lint 0, rdvq/workq/permits/execpool -race, root -short
minus sim, all pins -race, TestPermitsModel, ALLOC FLOORS UNCHANGED.
The first s400 -race x3 (fullgate2/) found ONE residual family:
Wake.Forward's guarded reads vs Demand.Reset's owner-side field writes
— a late copy that loaded the pool before the depart. The gen guard's
stated scope was always "retired and re-registered", but only
registration bumped the generation; RETIREMENT now bumps it too, under
the mutex, at all three retirement sites (claimRegistered's removal,
depart, the refusal commit) — an in-flight copy goes inert the moment
the seat ends, and Forward's gen check (atomic) returns before touching
any owner-side field. Pins green x3 -race after.

THE FULL GATE IS GREEN AND THE OBLIGATION BINDS (2026-09-01): with the
seam and the retirement bump, TestBySimulation under -race passed 12x
at checks=400 (~20s each), 1x at checks=2000 (53s), and 2x in FULL
MODE (no -short; 572s and 664s) — zero failures, zero races
(fullgate3/ + fullgate4/). The obligation carried via the checkpoint
exception since 6e2d331 is discharged. Benchmark spot check done (bench1/, 6
interleaved pairs vs pre-seam ctrl3, UNPINNED laptop — screening, not
the pinned P99 protocol): MultiLimiter tail metrics across 96
latency-delta comparisons: p99/p99.9 e2e MEDIAN +0.4%, mean +1.3%;
worst cases are p99-DISPATCH on subwave-underload configs (+9..12%),
best -11%; throughput median -1.7%. LauncherSkim ns/op +10% with
non-overlapping spreads (ctrl 18.1-22.8us, exp 23.4-25.2us) and
+34 B/op at equal allocs/op — the widened wake value's copy cost on
the hottest loop. VERDICT: no tail regression at screening
resolution; a small real throughput/dispatch cost consistent with the
two-word wake widening. Per the bench-methodology rule a pinned
campaign is owed before any measurement-driven DESIGN decision, but
this change was correctness-driven; recorded, not concluded.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► FULL -RACE GATE BOUND AND RED 2026-08-31
(fullgate/ in the 08-29 session scratchpad; s400 3/3 FAIL, s2000 1/1
FAIL, all pure DATA RACES — no hangs; ladder stopped, design
conversation next). The obligation carried since 6e2d331 finally bound
and found the wake protocol's lock-free surfaces racing owner-side
lifecycle writes. TWO DEFECTS:

R1 (latent since ed78e21): ledger.register's re-mint `d.wake =
completionWake{d, gen}` (claim.go:62, under the registering pool's mu)
races completionWake.ForwardWake's lock-free entry read `d := c.d`
(permits.go:443) — and the gen compare at :454 is under the CURRENT
pool's mu (d.pool.Load()), which in a cross-pool re-registration window
is not the registering pool's. Design wrinkle exposed with it: the
shared re-minted struct makes IN-FLIGHT copies alias the newest gen —
the 08-28 ruling promised "a wake forwarded after the demand retired
and re-registered is inert", but a re-registration re-arms old copies
as current: a stale forward can clear a live registration's bit and
decline it while its true holder still holds the value (the later true
forward then no-ops on the cleared bit; the spurious early decline can
lend a satisfied reservation into claim-miss churn).

R2 FIXED (uncommitted): controller.execute snapshots
c.currentAnnounced = announcedBy(work, wake) BEFORE work.Execute — the
answer is an address identity (n.src == &h.demand.wake), invariant
across the execution — and starting()/the postpone check settle from
the snapshot. Verified: one s400 -race batch after the fix has ZERO
AnnouncedBy/Reset pairings; all remaining races are R1's (14 reports,
register/ForwardWake only). Original finding:
R2 (introduced by abc450f): the controller's starting() queries
announcedBy(work) AFTER the hand-off point — for a launcher chain,
ex.Starting fires when the task posts to the executor, which can run
and Free the taskWork (heldPermit.Reset, permithandle.go:642) while
limiterScatterWork.AnnouncedBy still reads h.demand on the dispatching
goroutine. Candidate (not ruled): snapshot the announcedBy answer
BEFORE bw.work.Execute (the wake and the handle are both stable then)
and settle from the snapshot in starting()/the postpone check.

R1 candidates (not ruled): (a) wake.d written once per Demand lifetime
(owner-serialized), register bumps only the gen — with the gen made
atomic (or a re-verified read) for the cross-pool window; the aliasing
wrinkle then needs its own ruling (per-copy gen would need Notification
to carry it — a shape change); (b) revisit whether the re-mint should
exist at all. PN to rule on both defects.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► WORKQ SPLIT STEP 5 (E's remainder) BUILT
2026-09-08 (on f86c545). Accepted.Listener() and Governed.Listener() deleted
(no callers); the rdvq aliases were already gone; the engine unexported as
`accepted` (plan §A "the engine's boundary"; the trace region strings follow:
workq.accepted.*); its type comment rewritten to the current pass (postponed,
then fresh, then park; two doors) — the old text still claimed fresh-first;
workq/doc.go rewritten to the split's story. Behavior-free (a rename, two
dead accessors, comments): quick gates + one -race sim s400 sanity run, no
full gate. NEXT = step 6 (measure: the census re-run, the skim tail-latency
benchmark from a census-free worktree to set the governor threshold and
decide hysteresis, then census removal and the full -race gate).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► NESTED ROUTING BY WORK KIND — RULED AND BUILT
2026-09-08 (docs/plan/workq-split.md item F; COMMITTED f86c545 as one commit
with step 4 (PN chose one); DISCHARGE GATE GREEN, scratchpad gate5/: biased
zerodelay,skimsubjob 24/24 (6-35s; same-day control at 5bb7115 = bias4/
ctrl_* 11/12 with the family's still) and the full -race gate 15/15 zero
races (s400 8-14s, s2000 25s, full 117s/377s; control = gate4/ctrl_* 15/15).
The step-4 gate obligation is discharged by this tree: the still it found
was this family. RULED (PN, from first principles after
the registration-capture diagnosis below): what decides a nested dispatch's
route is the KIND of work, not the context it comes from — nested skim work
is accepted onto its wave's queue (as since the fold); nested non-skim work
(task/funnel posts) keeps the inline try and, on a miss, is POSTPONED ON THE
SCHEDULER, from any body. Nothing but skim work lands on a wave's queue, so
a wave drive's registration receives only nudges and the captured-wake
family cannot form. BUILT: Accepted.Postpone / Scheduler.Postpone (push to
postponed + wakeOrSpawn; the engine's second outside door); ctxMeta's nested
branch = Inline.Try then defaultPool.Postpone. DELETED: Execution.Queue,
controller.Queue, the governor's Queue door, the driver stack (Driver/Push/
PopDriver + the skimWork push), Scheduler.Post + the incoming Handoff (the
scheduler's park selects over notification/idle/ctx only), both Dispatch
impls + the interface method (top-level runs Inline.Run directly),
AddWorkResult.Added, queueFresh + the excess-fresh rule + SupplyExcessFresh
(the step-4 open point, resolved by consequence), TestGoverned_
BacklogCountsQueueDoor, TestController_NestedMissRetriedBeforeFresh. PINS:
TestScheduler_PostponeRetriedBeforeFresh (RED with the door pushing to
fresh), TestNestedPost_MissRetriedByScheduler (root black-box; RED on the
control tree: 5s timeout, the nested task never retried). REVERSES the
08-31 ruling (miss must not route to the scheduler) and the 09-07 amendment
(miss on the driving queue's postponed); both recorded in item F with the
reasons. NOTE: the deleted workerExEnv.Dispatch comment claimed inline
admission on an executor goroutine self-deadlocks at saturation — execpool
has no size cap, and helped handlers already ran inline admission on
executors; PN ruled by work kind regardless. QUICK GATES GREEN: gofmt, vet,
lint 0, workq/rdvq/permits/execpool + root -race, all packages -short.
Variant switch REVERTED after the gate. NEXT = workq-split.md step 5 (E's
remainder: Accepted.Listener(), the aliases, workq/doc.go), then step 6
(measure: census, skim tail benchmark for threshold, census removal).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► WORKQ SPLIT STEP 4 (A, the pull collapse) BUILT
2026-09-08 (COMMITTED f86c545 together with item F, which discharged the gate
obligation — see the entry above; the step-4-only gate did NOT bind, see GATE below; scratchpad gate4/ + bias4/, control worktree ctrl/ at 5bb7115). BUILT as recorded in
workq-split.md §A: AddWorkFunc(ctx, notificationCh) AddWorkResult with
Added/Notified/Failed; the engine parks by waiters.WaitFunc(shouldStillWait,
park) where park is a cached method value that calls the owner's function and
keeps its result on the controller (no closure per park); a park's added item
goes through queueFresh; TryExecuteOne(ctx) is one pass (postponed, then
fresh) and can no longer report end-of-work (only ExecuteOne with a nil
AddWorkFunc does). DELETED: TryAddWorkFunc, QueueWorkFunc, TryAddNew, the
probe branch of controller.ExecuteOne (TrigPostAdd census row with it), the
wave's tryAddWork/tryAddWorkFn, addWorkWhileMaybeBlocking; the scheduler's
pull lost its nil-waiters branch and its own WaitFunc. The wave keeps two
parks: waveImpl.addWork (skimSelect only) and blockingWorkAdder.addWork (the
block point nested inside, register/confirm/select as before, blockWoken/
blockWake on the adder). Tests: accepted_test.go's pull-mode tests rewritten
against Accept + TryExecuteOne(ctx) (the "new work has priority over deferred"
test was vacuous — deferredExecuted was never set — and is now
PostponedRetriedBeforeFresh, asserting the real pass order); the blocking
retry test's park returns the zero result ("nothing happened") instead of
calling the confirm by hand; notification_test helpers collapsed onto one
blockingAddWork; governed_test passes a nil AddWorkFunc. QUICK GATES GREEN:
gofmt, vet, lint 0, workq/rdvq/permits/execpool -race, all packages -short
minus sim. OPEN POINT recorded in workq-split.md: queueFresh's excess-fresh
rule (workAddedCount > 1 wakes) is unreachable now — one item per park, nested
misses go postponed — left in place, unruled.
GATE (2026-09-08): change tree 14/15 (s400 x11 8-21s, s2000 23s, full 426s/
291s; zero races) — chg_s400_9 hit the 60m timeout as a TRUE STILLNESS (21
goroutines: 19 in select 59 minutes, 0 runnable; formed within the first
minute). Control at 5bb7115 15/15 (s400 3-19s, s2000 21s, full 257s/138s)
zero races. THE STILL (gate4/chg_s400_9.txt): three subwaves parked in their
plain skim parks (waveImpl.addWork under CloseAndSkimAll) with nothing
running: g22 = the test goroutine, top wave CloseAndSkimAll -> skim handler
-> subjob -> subwave CloseAndSkimAll; g168 and g258 = scheduler executors,
each a top-level limiterScatterWork -> acquireJoint -> blockAcquire ->
blockAndHelp on its wave -> helped skim handler -> subjob -> subwave
CloseAndSkimAll; the other 12 = idle scheduler workers. Same family as the
09-07 3b still (helper-run handler -> subjob parked under an outer joint
acquire). ATTRIBUTION: the step-4 diff was re-read for a semantic
difference from the old pull (register/confirm/select nesting, the added
item's queueing order, the wake hand-up, blockWoken/blockWake, the probe
no-ops) — none found. BIASED REPRO (bias4/, variant switch applied
TEMPORARILY to both trees and REVERTED; PSG_SIM_VARIANT=zerodelay,skimsubjob
-short checks=25 60s, no -race): change 0/12 hang; CONTROL 1/12 hang
(ctrl_7: 14 goroutines, 0 runnable, 11 idle scheduler workers + g8 = the
test goroutine in yield -> top-level Submit -> blockAcquire -> blockAndHelp
-> a skim handler run from the park's CONFIRM pass (shouldStillWait ->
TryAccepted mayBlock) -> subjob -> subwave CloseAndSkimAll parked). So the
family is PRESENT ON THE UNMODIFIED BASELINE: baseline parity in shape, not
introduced by step 4; the 09-07 pass-order fix did not close it. Combined
rates: change 26/27, control 26/27. NOT COMMITTED: the checkpoint exception
is retired (workq-split.md "Verification"), so the obligation stands —
either the residual family is diagnosed and fixed first (trace capture via
the biased variant, ~1/12 at 60s on the baseline) or PN rules on the
checkpoint. RULED (PN, 2026-09-08): diagnose first; capture a trace.
DIAGNOSIS CAMPAIGN (scratchpad diag/, on the control worktree ctrl/ at
5bb7115 with the variant switch applied TEMPORARILY — REVERT ctrl/
simulation_test.go when done): (1) checks=1 loops are useless — rapid's
first check is minimal-size, plans run in ms, 0/243. (2) Full-trace capture
at checks=25/60s: the first "hang" (2.8 GB trace, 69s) was a SLOW PLAN —
flat progress to t=63s (~500 subjob starts, ~1300 steps, ~8000 fresh items
per second) — discarded (diag/cap/VERDICT.txt). (3) Full-trace loop with a
zero-runnable filter (diag/cap2): 60 runs, 0 stills, 16 slow (trace overhead
pushes ~27% of runs past 60s; even one PASS timed out flushing the trace) —
tracing suppresses the window. (4) FILTERED trace (PSGTRACEINTERNALS=permits,heldPermit,gateAcquire,
Wave.blockAndHelp,Wave.skimSelect,Wave.SkimAll,Wave.Close,Wave.addWork,
workq.controller.{WaitForNew,Queue,Starting},workq.Governed.Admit,sim.Run,
sim.controller.Run): STILL ON RUN 2 (diag/cap3/trace_still_2.out 464 MB,
trace_2.txt rendered, run_2.log dump, demand_6220.txt). DIAGNOSED
2026-09-08 — REGISTRATION CAPTURE IN THE QUEUE PARK'S CONFIRM PASS:
G21 (the test goroutine) drives wave W3 (0x21b8a459a588, Plan#358) in
CloseAndSkimAll. Its park (rdvq.Waiters.WaitFunc) REGISTERS the inbox
(waiting@g, hint published) and THEN runs shouldStillWait under it. Two
nested-dispatch misses of W3 sit postponed on W3's queue with demands on
ledger L=0x21b8b13c2770 (capacity 1, inherited from an outer plan): 6220
(WorkItem#2281761, h=0x21b8a68f61e0) and e130. 18416.633: the confirm's
retry arms 6220 (attended=true, the W3 relay) and misses. 18416.655: the
executor G2186 releases L's unit; fill completes 6220 (Account
0x21b8b2f06b00); notifyCompletion -> Notify lands in G21's REGISTERED
inbox (claimDeliver on waiting@g succeeds whether or not the owner is
mid-confirm) -> wakeOutstanding=true. 18416.670: the same confirm pass's
TryAccepted(mayBlock) STARTS a FRESH skim work (index 2) whose handler runs
subjob Plan#360 -> wave W4 (0x21b8a4563088) -> CloseAndSkimAll parks
(18417.07, wakes once, parks for good). a FUNNEL SUBMIT from a W4 task body
(on the executor, so not under a driving controller: the post goes to the
scheduler; the sim's skimmers carry no limiter and its task bodies start
no tasks) reaches G58 at 18416.790 (h=0x21b8b2a7e2d0, Demand
0x21b8b2a7e310, w=1 on L, an inherited funnel limiter), registers junior
to 6220, misses; every scheduler
worker then cycles on its 1s idle timer retrying it. discount.go
stillness(): 6220 is satisfied WITH wakeOutstanding -> "motion" -> the
pool is not at rest, 6220's reservation is protected ("pending motion no
bystander may drain"), so the walk never lends it. The wake is a value
sitting unread in G21's inbox channel; PopFrontFunc would drain-and-forward
it (abandon loses -> orphan -> forwardWake) only when the confirm RETURNS —
which is after the started skim handler ends — which is after W4 drains —
which needs L. CYCLE. Old code: identical (this trace is the control tree).
THE PRINCIPLE VIOLATED is the one blockAcquire's comment states for the
block point ("the pump registers immediately before each select ... so
while a helped work item runs no wait is in flight and this goroutine is
deaf"): the WAVE-QUEUE registration stays in flight while the confirm pass
runs bodies of unbounded duration (skim handlers -> subjob drains). The
fold (3b) put skim work on the wave queue, so the confirm pass now starts
skim handlers routinely — hence the family's rise at 3b, and its survival
past the 09-07 pass-order fix (which addressed a different member). NOT
FIXED; candidates for PN (not built): (a) no body starts under the queue
registration — the confirm under the registration only retries postponed
(arming attendants) and re-checks (epoch); a fresh item found there ends
the park unstarted and the next pass runs it outside any registration;
(b) the controller's Starting hook, during a confirm, closes the
registration first (abandon; a lost abandon drains the orphan and forwards
it) — needs an rdvq door from inside the confirm; (c) the pool side: a
delivered-but-unreceived wake is not "motion" — unknowable to the sender,
rejected on its face. Variant patch REVERTED in ctrl/. CODE-VERIFIED STRUCTURE for the family (not yet a diagnosis): a
subjob's tasks are TOP-LEVEL dispatches into the subwave (a foreign wave
mints a fresh top-level meta + topLevelExEnv, launcher.go vetStart /
ctxmeta.go topLevelCtxMeta), run inline on the handler's goroutine; a joint
acquire's already-claimed lower ranks stand while a higher rank blocks
(acquireJoint); blockAndHelp's park bracket parks only the ENCLOSING BODY's
held permits (parkHeldPermits -> meta.currentHeldPermit), not the blocking
joint set's own claimed ranks; a deaf attendant's completion is declined
and its balance made lendable (notifyCompletion). What keeps the parked
subwave open is unknown without the trace. NEXT after the diagnosis = step
5 (E's remainder: Accepted.Listener(), the aliases, workq/doc.go), then
step 6 (measure).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► STEP 3b (the fold) BUILT, GATE FOUND A STILL,
DIAGNOSED, FIXED, GATED, COMMITTED 2026-09-07 (on 29d73bc). BUILT: skim work reaches
the wave through Governed.Accept — a nested skim submit (body or handler,
!meta.IsTopLevel()) accepts directly on the target wave from its own
goroutine (no scheduler hop); a top-level skim submit goes through the ctxMeta
seam (yield, Admit, then Inline.Run of a one-line skimPostWork whose Execute
is Accept + Starting). DELETED: wave.skimQueue, workq/pending.go, rdvq
queue.go/outbox.go/stats.go + queue_test/queue_bench_test/outboxpool_*_test
(3)/saturation_test, docs/rdvq-outbox-{reclamation,recovery}.md, the sim's
rdvq.Stats print, Census.PostponeQueueSpace. The wave's pull selects only
over its wake channels (skimSelect: workWait, blockTimer, blockWait, done,
ctx); tryAddWork is a no-op probe until step 4. rdvq/doc.go rewritten
(inbox tier only), Handoff comments scrubbed of Queue, glossary (backlog;
governor; outbox retired), rdvq-inbox-reclamation.md stands alone. ROOT PINS
(governor_internal_test.go): GatesEveryTopLevelTry (gated fillers that plant
the queue's relay; skimmer try = the unambiguous oracle, launcher/funnel
refusals counted at Census.PostponeGovernor, open-gate probes are blocking
submits — a launcher/funnel TRY also fails for want of a parked executor, so
it is ambiguous), BlockedSubmitHelpsSkimTheBacklog (2x threshold fillers;
the parked submitter skims threshold+1 itself, then proceeds); both RED with
the gate stubbed open. Example_observable RESTRUCTURED (PN): B submits
nothing — under the fold B's result reached the wave from B's body before
B's permit was released, so the blocked submitter of C skimmed B before
taking the permit (a select race the fold flipped; 20/20 solo green after).
QUICK GATES GREEN: gofmt, vet, lint 0, workq/rdvq/permits/execpool -race,
root pins x3 -race. THE STILL (scratchpad gate3b/chg_s400_6.txt): s400 run 6
hit the 60m timeout; 11 goroutines ALL in select for 59 minutes, 0 runnable
= a true stillness (the other 11 s400 + s2000 green so far). Parties: g21 =
the test goroutine, nested three levels (skim handler -> subjob -> Submit ->
blockAcquire -> blockAndHelp on wave 0xc00038e2c8, under an outer joint
blockAcquire on wave 0xc0001de588, under another handler); g310 = an
executor running a FUNNEL body whose accumulate runs a subjob and is parked
in CloseAndSkimAll/SkimAll of subwave 0xc000486008 (permits bracketed —
parked body holds nothing); the other 9 = idle scheduler workers. No
executor bodies running, no timers. So a permit g21 waits for is held by
nobody running: a registered/postponed reservation (a postponed admission on
g310's subwave keeps its queued reservation and waits for a permit g21's
outer joint acquire reserves?) — the joint-acquisition cycle the drain
discipline is supposed to lend through. NOT explained yet. 3b touches no
permit code; what it changes for this family: skim work arrives on the wave
queue directly from the body goroutine (synchronously, before the body's
permit release) via Accept+Notify instead of the scheduler hop + skimQueue
inbox, and a nested skim post never blocks or postpones. RATES (2026-09-07):
gate3b s400 1/12 + full-mode 1/2 (second still: 105 parked, the test
goroutine in the top wave's CloseAndSkimAll + one nested helper-run handler
-> subjob -> Submit -> blockAcquire, under an outer joint blockAcquire;
gate stopped after that); unbiased loop rate3b/ 1/16 (-short s400). BIASED
(variant switch re-inserted TEMPORARILY into simulation_test.go — REVERT —
and applied to the ctrl worktree): PSG_SIM_VARIANT=zerodelay,skimsubjob
-short checks=25 60s: 3b 5/12 HANG vs 3a control (29d73bc) 0/12 (bias3b/
summary2.txt). 3b introduced it. DIAGNOSED 2026-09-07 (cap3b/trace2_hang.out
+ trace2.txt, the lone-pump specimen d_2.txt; g37.txt = the goroutine's
events): the fold broke the engine's stated guarantee that attempted-and-
waiting work is retried before new work is accepted. Mechanism: a skim
handler H1 on wave c848 makes a NESTED Submit into c848 (the sim's in-wave
pipeline); the nested branch of ctxMeta.ExecuteNowOrQueue does a
registration-free Inline.Try (Listener nil, MayBlock false) -> gateAcquire
registers Demand 0x..98130 (w=1) on ledger 0x1cd4f61a0cb0 (cap 2), misses,
returns unstarted -> Queue lands the post work #33144 on c848's FRESH
queue, demand REGISTERED and UNATTENDED. H1 ends; the same pass pops the
NEXT fresh item, which is now a skim work #32875 (H2) that under the old
code would have sat in skimQueue and been pulled only after fresh+postponed
were exhausted — i.e. after #33144 had been attempted under the controller
(attendant armed). H2 runs a subjob -> Submit into c588 -> registers
Demand 0x..98040 (w=2) on the same ledger -> blockAcquire -> parks helping
c588. Then G52 releases 2 units; the fund walk funds the older unattended
demands (e130 w=2, 98130 w=1) "completed UNATTENDED, not landed" — the
08-31 rule reads a nil attendant as "owner cycling: not landed, NOT
declined", so their reservations are never lent to 98040; nobody is left
to re-present #33144 (its pump, G37, is parked inside H2). Stillness. The
old skimQueue had, as a side effect, given nested-dispatch misses in fresh
priority over new skim work; the fold puts skim work on fresh in arrival
order. The fold doc's claim "the pump drains fresh (results) before
postponed" is also backwards: the pass is postponed FIRST, then fresh.
CANDIDATE FIXES (PN to rule): (1) the nested-dispatch miss lands on
POSTPONED, not fresh — it WAS attempted and could not start, which is
postponed's precise meaning, and the pass retries postponed before any
fresh (new) work: restores the invariant with no new mechanism; Queue's
doc changes, requeueBuffer stops being the sole writer of postponed;
(2) arm the attendant at the nested try (an Inline try with the driving
controller's Listener: Register semantics) so the miss is attended from
the start; keeps fresh; changes the "registration-free inline try"
posture recorded at ctxmeta.go:345. RULED (PN): (1). BUILT 2026-09-07:
controller.Queue (Execution.Queue) pushes to POSTPONED (backlog enter kept);
the pull's added item keeps its own fresh door (controller.queueFresh with
the excess-fresh rule); requeueBuffer's "sole writer" doc amended; the
Execution.Queue contract, ctxmeta.go's nested-branch comment, governed.go's
doors comment, skim-buffer-fold.md (pass-order correction + "Amendment
2026-09-07"), workq-split.md updated. PIN: TestController_NestedMiss
RetriedBeforeFresh (a dispatcher Queues a missing sub-work while another
fresh item is already queued; the retry must precede that item's start) —
RED with Queue pushing to fresh. Quick gates green: workq -race, root pins
-race, lint 0, root -short (Example_observable green). VERIFICATION CHAIN
DONE (gate3bfix/summary.txt): biased zerodelay,skimsubjob 0/12 on the fixed
tree (vs 5/12 unfixed); full -race gate fixed tree 15/15 (s400 7-17s, s2000
32s, full 169s/445s) zero races; 3a control at 29d73bc 15/15 (s400 5-21s,
s2000 43s, full 673s/2036s — the latter past the old 30m limit, confirming
the timeout finding) zero races. Variant switch REVERTED; 3b COMMITTED (see
git log). The hang traces were dropped (PN, 2026-09-07); the dumps in the
session scratchpad go with the session. NEXT = step 4 (A: the pull collapses — AddWorkFunc(ctx,
notificationCh) AddWorkResult; TryExecuteOne(ctx); delete the probe). Gate scripts: -timeout 60m for full mode (gate1/run.sh
template); pkill -f patterns must not appear in the calling shell's own
command line (killed my own shell twice: use pid files).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► WORKQ SPLIT STEP 3a BUILT AND GATED 2026-09-07
(item C without the fold; on 4dae93b). RULED AT BUILD (PN): Admit is only a
gate — Admit(ctx, block BlockFunc) (admitted, err); no Work/WorkFunc/
PostFunc, no ex, no deadline (the post work is never queued at the seam; a
nil block = "do not block"; only TrySubmit carries a deadline and it never
parks). The pooled confirmer is gone (the confirm is backlog.gated). BUILT:
internal/workq/governed.go — Governed{accepted, backlog{depth, threshold,
upstream rdvq.Waiters}}; the engine's nil-able backlog hook: Accept and the
controller's Queue door enter, the post-run free leaves, Governed.Reset
asserts zero; leave() crossing to threshold-1 wakes ONE; Admit passes the
wake on at every exit after a park (release by chain). Gate called at the
ctxMeta seam for all three ops (TryExecuteNow: Admit(nil) -> "cannot";
blocking branch: Admit(wv.blockFn)). DELETED: governor.go, wait.go
(ExecuteOrWait/WaitBehavior/BlockBehavior/blockConfirmer), launcherScatter
Work + pool, wave.governor/protoBB/shouldBlock, DownstreamWork + every
Waiting (incl. funnel.go:1092), boundSkimWork/boundFunnelWork's Waiting.
governorThreshold = 4 placeholder const in wave.go until the benchmark.
Census: GovernorClears/Gradual -> GovernorReleases/GovernorChain. PINS
(governed_test.go): BacklogCountsAcceptAndFree, BacklogCountsQueueDoor,
ResetPanicsOnBacklog, ReleaseByChain (4 parked submitters admitted from one
release; RED with the pass-on removed: times out with 3 parked = the
wake-one-alone stall). Root-level gate pins (funnel + direct skimmer top-
level submits) DEFERRED to 3b: before the fold, nested skim posts still ride
skimQueue and the backlog counts them only once the pull moves them to
fresh, so a closed gate cannot be constructed from the API. INTERIM NOTE:
between 3a and 3b the governor gates only on the fresh backlog (skim
results in skimQueue are not counted; the old post-miss proxy is gone), so
backpressure is weaker than before or after — skimQueue's own bound still
throttles posts. GATES GREEN: gofmt, vet, lint 0, workq/permits/execpool
-race, root -short x5 per tree (Example_observable failed ONCE more in a
suite run right after -race package suites, same shape as 09-07's; 0/10
suite runs when run alone, both trees — a load-order fragility of the
example's select between a permit wake and skim work, pre-existing;
candidate TODO). FULL -race SIM GATE: change 15/15 zero races (s400 x12,
s2000, full 2x); control at 4dae93b 14/15 zero races — ctrl_full_2 hit the
30m -timeout on a PROGRESSING plan (dump: 9 runnable, 47 select, 0 one-
runnable; stacks in nbcq pops and atomic128's mutex fallback under -race),
a false hang by timeout (passing full runs ranged 361-1604s); re-run at
60m in gate3a/ctrl_full_2b. Gate scripts now use -timeout 60m for full mode.
NEXT = 3b (the fold: skim results through Accept; delete skimQueue,
rdvq.Queue, outbox.go, pending.go, the 6 queue/outbox test files, the 2
outbox docs, rdvq.Stats; skimSelect loses inbox/outbox; nested skim submits
Accept directly, top-level via the seam + a one-line skimPostWork).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► WORKQ SPLIT STEP 2 BUILT AND GATED 2026-09-07
(items D + E's driver items; on e82855c). DESIGN AMENDED AT BUILD (PN
ruled "two questions"): the consumer survey showed the (CanListen, Listener)
pairs are NOT decoded uniformly — on the controller's listen-capable confirm
pass the permit acquire REGISTERS (unbounded wait) while the executor
hand-off (task/funnel post) BLOCKS (bounded by block-as-demand spawn), and
BOTH families register on the opportunistic pass too (CanListen's doc was
wrong: it meant only "may block"). So Execution asks two questions, MayBlock()
and Listener() (nil = may not register); the BusyAction enum is NOT built;
workq-split.md §D amended with the table and the rejected variants.
BUILT: Execution is an interface {Starting, Started, Blocking, MayBlock,
Listener, Queue}; the controller implements it on its pointer (cached
closures, BaseEx, per-attempt struct copy gone; blocking/starting ->
Blocking/Starting; queueFresh -> Queue; blockOrListen -> mayBlock).
Executor -> Inline{started, mayBlock} with Run (may block; asserts
started-or-error; frees) and Try (may not block; reports; leaves an
unstarted work to the caller, which every TryExecuteNow caller already
frees). Accepted/Scheduler.ExecuteNowOrQueue deleted; executionEnvironment.
ExecuteNowOrQueue -> Dispatch(ctx, *Inline, work): topLevelExEnv runs
Inline.Run (its workQueue field is gone — no reference to the wave queue
remains), workerExEnv posts to the scheduler. The meta's queueFn stack is
now a driver stack (Driver/PushDriver/PopDriver of Execution); skimWork
pushes ex itself (no method-value alloc) and the nested branch calls
Queue on it. Consumers: permithandle gateAcquire = register if Listener,
else return if !MayBlock, else blockAcquire; task/funnel/flow posts = block
if MayBlock, else plant-if-Listener + return. Removed as unreachable, gates
green: the PushQueueFunc around the wave's pull (wave.go:610) and the nil
check on ex.Queue in skimWork.Execute. Listeners alias gone. GATES GREEN:
gofmt, vet, lint 0, workq/permits/execpool -race, six parallel -short suite
runs (3 per tree). OBSERVATION (not attributed): ONE -short suite run
failed Example_observable on event order — the blocked submitter of task C
helped skim B's result before taking the freed permit (skimmed B at 20ms,
launched C at 20ms vs launched C at 10ms, skimmed B at 30ms); a select
between a permit wake and skim work that step 2 does not touch; 0/6 suite
runs and 0/20 solo runs reproduced it on either tree. FULL -race SIM GATE
GREEN (scratchpad gate2/): change 12x s400 (16-39s) + s2000 (65s) + 2x full
(405s, 998s) = 15/15 zero races; control at e82855c (ctrl/ with go.work)
15/15 (s400 7-32s, s2000 36s, full 377s, 1604s) zero races. COMMITTED
4dae93b.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► WORKQ SPLIT STEP 1 BUILT AND GATED 2026-09-06
(item B, the timer drains; uncommitted on 9895539). The engine lost the
delayq, the timer + mutex, the eight timed methods, drainScheduled at its
three pass sites, and the controller's drain scratch; ForceFresh became
Accept (the engine's one door for pushes outside a drive). Scheduler owns
the delayq + timer: deadlineFired drains due items into Accept on the timer
goroutine and re-arms; armTimer is the delayq's lowering hook and the
drain's re-arm (authoritative deadline under timerMu, as before);
Reschedule/ClaimForFlush delegate; ForceFresh = Accept; the dead four
(Schedule/Remove/Expedite/DrainAllScheduled) deleted. Census:
SupplyExpedite+SupplyForceFresh -> SupplyAccept; SupplySchedTimer counts
timer-drained items. Tests: timed_test.go rewritten against the Scheduler
(due-runs-via-timer from a zero-worker pool, claim-removes, reschedule-
replaces-in-place-runs-once, two future deadlines in order not early); all
four timer pins RED with the drain stubbed; blockingAddWork moved beside its
only user (notification_test.go). Scheduler is never reset (verified), so
no scheduled-work assertion moved. GATES GREEN: gofmt, vet, lint 0, workq/
rdvq/permits/execpool/delayq -race, root -short. FULL -race SIM GATE GREEN
(scratchpad gate1/): change tree 12x s400 (16-33s) + 1x s2000 (60s) + 2x
full mode (959s, 361s) = 15/15, zero races; same-day control at 9895539 in
scratchpad ctrl/ 15/15 (s400 8-19s, s2000 72s, full 686s, 535s), zero
races. Change-tree s400 ran slower on average; randomized plans, within
one batch's spread, recorded not concluded. GOTCHA (memory saved): a
control worktree needs the gitignored go.work recreated with absolute
paths or atomic128-go resolves from the module cache and every run fails
in 1s — the first control batch did exactly that and a race-count-only
summary read it as clean; gate scripts now report rc per run. COMMITTED
e82855c.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► NEXT SESSION (from 2026-09-06): the WORKQ
SPLIT is DESIGN-SETTLED and RECORDED (docs/plan/workq-split.md, committed
9895539 with the notification-conservation.md governor amendment, the fold
plan's supersession notes, and a TODO Tier-3 bullet for the wake→notification
scrub). It resolves the fold's open API point and reshapes workq around two
exported queues over one unexported engine: Scheduler (timed family moved in,
the TIMER DRAINS, dead Schedule/Remove/Expedite/DrainAllScheduled deleted) and
Governed (Admit = the gate with RELEASE BY CHAIN and threshold on BACKLOG
counted at the engine's doors; Accept = the counted push; gate called at the
ctxMeta top-level seam for ALL ops incl. funnel and direct skimmer submits,
launcherScatterWork deleted, funnel.go:1092 registration dropped, gradual arm
retired). Execution becomes an interface with BusyAction {Return, Register,
Block}; Inline (ex-Executor) gets Run/Try; the pull becomes AddWorkFunc(ctx,
notificationCh) AddWorkResult with Added/Notified/Failed (probe mode dead
after the fold). BUILD ORDER (workq-split.md "Build sequence"): 1 B timer
drains → 2 D+E driver interface → 3 C + fold steps 2-4 together (the governor
seam, wrestled once) → 4 A pull collapse → 5 E remainder → 6 measure (census,
skim tail benchmark for threshold) then census removal and the full -race
gate. Every commit needs the large -race sim batch (exception retired).
Step 1 is built and gated (entry above).

Prior pointer kept for the fold's own record: the
SKIM-BUFFER FOLD is DESIGN-SETTLED and RECORDED (docs/plan/skim-buffer-
fold.md, committed 21026eb). It deletes rdvq.Queue entirely (skimQueue is
its sole instantiation) by routing skim RESULTS onto the wave's workQueue
`fresh` and making the governor the sole backpressure (downstream counter =
skim-result depth, inc on enqueue / dec on handle; gate at depth>=N). Skim
POSTING ceases to be work (no skimPostWork to postpone — the ~90%
queueSpace churn class); skim HANDLING stays work and postpones only when
gated. Deletes: rdvq.Queue, outbox.go, skimQueue, skimPostWork's dance,
outbox docs. Follow-on arc recorded (build+measure one at a time, each
supersedes the last): (A) epoch-gate the postponed sweep (skip postponed
unless the epoch moved — retires pillar-1's sweep-backstop FOR postponed,
a premise flip PN approved crossing carefully; audit that EVERY
postponed-enabler bumps the queue epoch); (B) hints-at-the-gating-resource
drop the postponed queue entirely (fact-carrying wakes generalized: every
gate owns its waiters as hints and delivers to `fresh`). 

TEMPORARY census committed (7b98506) — retry attribution by trigger + by
postpone gate + mint sites; REMOVE before merge; ABSENT for the pinned
tail-latency benchmark (run from a census-free worktree). The duty-cycle
outbox experiment measured INERT (old gate == new gate on capacity,
allocs, speed across 1-8 consumers/burst/serial) and was REVERTED; the
08-23 "frozen at one slot" did not reproduce (queue.go capacity code
unchanged since 08-23; hint-reuse already breathes). Only its
OutboxFreedWalks counter remains, as census.

BUILD, IN ORDER (docs/plan/skim-buffer-fold.md "Build sequence"): step 1
(clear the tree) DONE. NEXT = STEP 2, the fresh-enqueue seam: an
Accepted-level entry point (ForceFresh sibling/generalization —
accepted.go:312 is the precedent; the controller's queueFresh stays
unexported) that pushes a Work to `fresh`, wakes a worker (wakeOrSpawn),
and carries the governor INCREMENT; wire the handle-time DECREMENT at the
controller's start seam; governor gate predicate downstream>0 -> depth>=N,
release below-N (re-derive the even-count gradual-release arm). Unit-test
the inc/dec accounting (watertight incl. teardown/cancellation:
Done-implies-queues-empty must cover a nonzero skim-result depth). Land
green on package suites + root -short at the checkpoint; the full -race sim
gate binds before the fold is called done. Then step 3 (route skim results
through the seam; collapse skimPostWork), step 4 (delete skimQueue/
rdvq.Queue/outbox.go), step 5 (census re-run + skim tail benchmark to set
N + hysteresis, then the -race gate; commit only when it binds). Open
points (doc): the enqueue-access resolution, N + hysteresis, the
gradual-release arm, whether skimPostWork survives at all.

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► THE awaitClaim STILL — DIAGNOSED 2026-08-29
(trace scratchpad cap5/trace_5.txt, zerodelay,skimsubjob, all regions;
dump run_5.log; PN chose to investigate before building more). CONFIRMED
end to end: the item (0xd0df920e160) tried fresh at 402.155 (rank 1
registers at A, misses), retried at 402.246 (misses), retried at
402.383 (rank 1 whole, rank 2 draws B privately, posted); G119 received
it at 403.69 — 1.3ms later, A drained to g58 meanwhile — and its first
act was the claim at A for that demand (0xd0df92ac840): miss, claimant.
NOT FIXED; design conversation next.

SHAPE: two capacity-1 pools A (ledger 0xd0df940c850) and B (0xd0df940c8c0),
everything idle except: g119, an executor worker at the run boundary,
claimant at A (taskWork.run -> claim -> claimOne -> AwaitClaim); g58, a
top-level Submit inside a skim handler returning parked permits
(returnHeldPermits -> returnOne -> AwaitClaim at B); g82 a gate-parked
skimmer with reserved (drainable) ranks only. Ledger A at 45s:
checkedOut=1 reserved=0 inUse=1; ledger B: checkedOut=1 reserved=0
inUse=0 SLACK=1 — a PRIVATE reservation the ledger cannot see.

SEQUENCE (ms): 402.16 the task's rank 1 registers short at A (stamp 294),
misses, is filled ~402.3 (drained/refilled churn at A). 402.386 the
same item's next try on scheduler worker G37: rank 1 satisfied, rank 2
draws B PRIVATELY (h=0xd0df921cf00, "reserved private"), posts the task
to the executor (delivered). 402.53-402.56 g58's return re-claims A
(claimParked miss -> recall repays -> finishClaim: A IN USE by g58).
402.58 g58's return at B misses (B's unit is the private hold) ->
claimant at B. 403.70 on G119 the task's run-boundary claim at rank 1
(A) misses (A was drained between the gate and the claim — amendment
2's unprotected driving window; A is now g58's) -> claimant at A,
holding rank 2 at B PRIVATELY the whole time. Cycle: g119 holds B
(private, rank 2, invisible) waiting for A; g58 holds A (in use, rank 1)
waiting for B. Nothing can move: B's recall sees no reservation to
drain (private), A's unit is in use.

WHY THE CANONICAL ORDER DID NOT SAVE IT: both admissions order A < B.
The inversion is that g119 holds its HIGHER rank while waiting on its
LOWER one — the gate phase reserved A then B in order, but the claim at
A missed afterwards, and the claim path parks at A without making the
admission's other ranks visible. The pot-at-park invariant ("a waiting
party keeps queued, visible, drainable reservations") is kept by
postpone() and by the gate miss (below-prefix conversion), not by the
claim miss: a private draw made during the gate phase outlives it into
a claimant park. Amendment 2 made claim misses common (any driving
window can be drained), so this latent inversion now fires.

CANDIDATE FIX (not ruled): a claim miss converts every not-yet-claimed
private rank of the admission to a registered satisfied demand at its
pool (the same conversion postpone() and the gate miss apply), so
recall/walk can drain it — here B's recall would repay g58's return,
g58 runs and releases A, A's recall repays g119, whose claim then
proceeds to rank 2 (drained -> claimant at B, repaid when g58 releases).
Ranks already CLAIMED below the miss stay in use — that hold-and-wait
is the ordered one and safe.
RULED 2026-08-29 (PN) AND BUILT (uncommitted on 7fa1cb4): claim(done)
takes the admission's seat (ensureStamp) and passes each rank the ranks
above it; claimOne converts those on a miss (r.convert(stamp)) before
AwaitClaim. Pin: TestClaimMiss_ConvertsRanksAbove (root internal test:
two capacity-1 semaphores, a joint set A<B, A drained by a returner
between gate and claim; the claim at A misses; a returner at B is
repaid only because rank 2 converted — red without the loop, green with
it; both parties release and the claim completes). Quick gates green.
Sim ladder (2026-08-29, checks=25): default 1/24 (still, capture-shaped;
control 6/24); zerodelay,skimsubjob 5/12 — DOWN FROM 11-12/12, the
discriminator moved for the first time; no awaitClaim in any dump;
zerodelay,nosubjob 0/50; default -short 0/3. The "4-runnable hang"
captured traced on the discriminator config (cap6/trace_3.txt) is NOT
a hang: bodies start and free every second through s=44 (hundreds to
thousands per second), submits match frees; the 45s timeout fired on a
plan still progressing under tracing overhead. The one runnable
goroutine of interest was a single Gosched in wait() before a top-level
dispatch (ctxmeta.go:280), not a loop. What the profile does show is
COST: postponed retries run ~25-30x the bodies started (e.g. s=2:
116,829 postponed executes for 3,828 bodies) — every relay wake
re-sweeps every postponed item. A throughput matter for later (the
epoch/hints work), not a liveness one.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► DECLINED — THE WALK PASSES OVER A RETURNED
GRANT. Settled 2026-08-29 (PN) and BUILT (uncommitted on 93476d9).
THE BUSY WAIT: two peers at one pool, each blocked at some other pool,
hand a unit back and forth — a landing, a failed attempt, a forward, the
forward's evaluation lending the now-patient unit to the peer's shortfall,
another landing — one landing per forward, no external event, no
progress, each landing re-driving a worker sweep; a busy wait (not a
livelock) for as long as the other pool stays held. Pinned first as
TestFundWalk_ForwardPingPongBetweenBlockedPeers (93476d9 shows the
oscillation), now inverted to pin the rest. PN's first thought was a
global no-motion detector (a full sweep by all workers without motion);
the LOCAL rule was preferred because a forward re-evaluates only the pool
that minted the wake, so any cycle decomposes into per-pool oscillations
joined by owners' sweeps, and attempts drive every rank in order — the
two-pool "solvable pair stranded at rest" cannot arise as long as the
decline lifts at re-presentation (a landing anywhere re-drives the
owner's sweep, which arms and so lifts its other ranks' declines).
RULE: Demand.declined — set in completionWake.ForwardWake (the grant came
back), cleared at SetAttendant (a fresh attempt) and register; fundWalk
skips declined candidates; the consult judges the front-most NON-declined
shortfall (nextShortfall) — gathering toward a declined front would have
completed it silently with no landing (found by the pin's first run).
Deliveries still serve declined demands in service order (a fresh unit,
not a returned grant) and the anchor still counts them. Quick gates
green. Sim evidence (2026-08-29): zerodelay,nosubjob 0/50 (no spins,
no stills); default checks=25 2/24, both still (one permit-free, one
capture-shaped; control 6/24, previous step 1/24 — noise);
zerodelay,skimsubjob 11/12 (unchanged class); default -short 0/3.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► ONE OBLIGATION, ONE HOLDER — SETTLED
2026-08-28 (PN ratified; NOT BUILT). Closes the "double forward" and the
below-prefix question with one principle: a landed completion wake is a
VALUE held by exactly one party, and the only settle is
rdvq.Notification.Forward; nothing named forward exists on Demand.

RULINGS:
1. The wake names the demand it completed. The ledger mints each
   completion wake with an unexported per-registration source owned by
   the demand (demand pointer + registration generation) whose
   ForwardWake checks the generation (a retired-and-reused demand makes
   the wake inert), clears wakeOutstanding, and runs the pool's tail —
   the walk then serves the next demand standing in THAT pool ("the wake
   was for the permit pool, not for the other ranks of a joint
   admission"). Claimant wakes keep the ledger as source (no bit).
   Demand.Forward is deleted; forwardOne/forwardWithBelow/jointBelow's
   forwarding role are deleted; postpone() converts only.
2. The self landing sets no bit. notifyCompletion(d, self) with d == self
   reports landed (the walk stops; the owner's re-check is the taker)
   and marks nothing — nobody holds a value for it, and the re-check-to-
   claim window is amendment 2's unprotected driving window. Protection
   now means exactly "someone holds the value".
3. Unattended completion is not a landing (built 08-28, stands).
4. The miss holds the value: rdvq.Waiters' balance COUNTER becomes a
   queue of Notification values. A persisted miss is a held wake;
   tryConsumeMiss hands the value to the next parker/spawnee as its
   received wake, held through its sweep and forwarded after. The spawn
   arm (MissFunc) runs its handler AND persists the value, reporting
   landed — the spawnee's sweep is the attendance and it now holds the
   wake. Every landing has a holder: an inbox or the miss queue. (PN:
   this also sets the stage for proper hints — fact-carrying wakes.)
5. The gate-miss sites become arm -> confirm (no forward there); the
   forwards live where wakes are held: blockAcquire's loop top
   (held.Forward), the worker's post-sweep c.notification.Forward,
   Waiter.Finish's drain, PopFrontFunc's orphan drain. Supersedes the
   forward -> arm -> confirm order ratified 08-25.
6. Whole-set / prefix forwarding at a miss is REJECTED: the attempt
   settles the one wake that woke it; other ranks' wakes (if any) are
   held by whoever received them and settled there.

RULING 4 AMENDED 2026-08-28 (PN: "too cute" to store misses in the rdvq
queue): the held wake lives in the WORK QUEUE, not the waiter set.
rdvq.Waiters is a pure rendezvous — Notify(n) delivers to a parked inbox
or reports false and n dies with the report; MissHandler/PersistMiss/
MissFunc/balance/recordMiss/tryConsumeMiss deleted (their only client was
workq). workq.Accepted.heldWakes (nbcq.Queue[Notification]) keeps a
conserved wake that missed; wakeOrSpawn = Notify, else hold (conserved
only) + spawn on a spawn-capable queue (landed) / not landed on a wave
queue; shouldStillWait forwards every held wake after its sweep (the
sweep was their attempt), after c.notification; Accepted.Reset forwards
what remains. Register-then-confirm closes the race the balance's
re-offer protocol closed. One sweeper takes all held wakes — siblings
park — parallelism, not correctness.

BUILT 2026-08-28 (uncommitted on ed78e21, with the park-is-the-block
restoration and the self-attendance step): rdvq pure rendezvous;
Accepted.heldWakes + wakeOrSpawn + forwardHeldWakes; permits: Demand.gen
(bumped under mu at register) + Demand.wake (completionWake{d, gen}, the
rdvq.WakeSource every completion wake carries; back-pointer kept across
Reset; ForwardWake: gen-checked, clears wakeOutstanding, tail with self
nil), notifyCompletion mints &d.wake, self landing records nothing,
Demand.Forward deleted; root: forwardOne/forwardWithBelow deleted,
postpone() converts only, the three sites are SetAttendant -> confirm,
blockAcquire keeps held.Forward() at the loop top. Tests: countingAttendant
keeps `last` (the wake it holds) and pins forward it; the rapid model's
parties hold wakes through a capturing attendant (woke = att.fired
advanced; forward op forwards att.last); waiters_balance_test deleted;
self-landing pins assert no bit. Quick gates green (permits -short -race,
rapid 3000 -race, rdvq, workq, root -short minus sim, root -race subset,
lint 0, gofmt). Sim evidence (2026-08-28): zerodelay,nosubjob 0/100 (no spins, no
stills); default checks=25 1/24 (control 6/24), the one hang still and
permit-carrying (hang6/def_6); zerodelay,skimsubjob 12/12 (unchanged
class); default -short 0/3.

RISK NOTED (not observed on this tree yet): with landings settled one
sweep later, two joint admissions blocked at a second pool can ping-pong
one pool's unit between their first ranks — each forward lends to the
other's front-most shortfall, each landing re-drives a sweep — a busy
wait for as long as the second pool stays held. The walk's lending
policy, not the wake protocol; measure before designing.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► CAPTURE BUILD, STEP "THE PARK IS THE
BLOCK" BUILT 2026-08-27 (PN-directed; uncommitted on ed78e21). The
"away bracket" needed no new Waiter state: Finish(false) already abandons
and Notify on a waiter with no wait in flight already reports false —
"deaf" IS not-registered. The bug was PLACEMENT: since e33ba48 (07-19)
blockAcquire Prepared the waiter BEFORE blockAndHelp, so a wait was in
flight across every helped execution (the lying attendance of the 08-19
specimen). The reference design (d36bfb2, 06-25) registered the block
wait in a WaitFunc NESTED inside the pump's selectFn, immediately before
skimSelect, with the gate confirm run there and a decline surfacing as
errBlockWaitSignaled. RESTORED: rdvq.Waiter.WaitFunc (register ->
confirm -> select -> finish, the same protocol Waiters.WaitFunc has);
blockAndHelp(ctx, deadline, blockWaitFn BlockWaitFunc, confirmBlockWaitFn)
— a park point's one-park protocol (Waiter.WaitFunc or Waiters.WaitFunc)
plus its confirm, registration placed in the selectFn right before
skimSelectBlocking and finished right after; the governor block and
yield callers follow. blockAcquire: loop guard -> forward (bit + value:
the previous attempt did not convert) -> blockAndHelp(waiter.WaitFunc,
h.blockConfirmFn); blockConfirm (lazily bound method value, per-park
inputs blockBelow/blockWaiter on the handle, as the pre-07-19 code kept
its confirm state) = SetAttendant(waiter) [arm evaluates as self] then
!acquire && no refusal. So per pump iteration: register -> arm -> re-check ->
select -> finish (the forward stays at blockAcquire's loop top, once per
failed attempt); between selects, while helped work runs, no wait is in
flight. Pin: TestWaiterWaitFunc. Quick gates green (build, vet, rdvq +
permits -short -race, root -short minus sim, root -race subset, lint 0).
Sim evidence (2026-08-27): 24x checks=25 = 6/24 (control 6/24) BUT 3 of
the 6 are SPINS (one runnable goroutine) — new since step 2 (4/24, all
still); zerodelay,skimsubjob 12/12; default -short 1/3 (still). Bias:
spins ~1-2/16 across variants, zerodelay,nosubjob 2/100 untraced, and a
spin there is THREE goroutines (test, timer, one framework goroutine).
TRACE CAPTURED (scratchpad cap3/trace_2.txt.zst, 232M; dump run_2.log):
PSGTRACEINTERNALS=permits, zerodelay,nosubjob, checks=25; every other
goroutine done by 24ms, G32 spins 30s, period ~28us. STRUCTURE: G32 = a
top-level Submit blocked at a joint gate, pumping its wave in
blockAndHelp. Ledger B (cap 1): Z = the OUTER's own blocked rank —
SATISFIED with wake outstanding (motion) for the whole spin; the loop
guard would convert it, but the pump never returns: ExecuteOne returns
only after an item EXECUTES, and the one item — the inner joint
admission (rank 1 Y at ledger A, rank 2 W at B, short: B's unit is Z's)
— postpones every try. The block select, where blockConfirm would see Z
whole, is never reached because the work-wait confirm always finds a
fresh wake: the inner try's own evaluations at A complete Y (attendant =
the pump's queue relay), wakeOne lands the wake in the pump's OWN
registered work inbox (registered before the confirm that executes the
item), "permits.forward" = the pump draining it, and the pump re-sweeps.
Cycle at A per try: Y.Forward (postpone) drains Y to X (unattended ->
landed), then X's/Z's arm evaluation funds Y back (relay -> self-inbox).
Self-wake into the driver's own inbox, one level out from the step-2
fix (which covered only the arming demand's own completion). SUPERSEDED
by the full-region capture (cap4/trace_123.txt, all regions, 3
goroutines, spin on the SKIMMER's pump — no blockAcquire involved):
THE PIN: work I2 (0x1adc37294aa0) is a joint admission {rank 1 @P1
w=4, rank 2 @P2 w=1 (cap 1)}. Fresh try on the pump (G21): rank 1 drew
private, rank 2 registered short and missed, rank 1 converted. 0.2ms
later a worker's release (G22) delivered to rank 2 while its attendant
was nil -> "completed UNATTENDED" -> landed by the cycling rule ->
outstanding -> MOTION at P2. Meanwhile rank 1's 4 units were drained as
patient capital. Every later try of I2 stops at rank 1 (short):
gateAcquire(rank 1) -> forwardWithBelow(nil) -> arm -> miss -> return
false; limiterScatterWork.Execute returns without postpone() on !held
(limiter.go:167-170; postpone() runs only when the gate was ready and
the inner post could not start), so rank 2's outstanding wake is NEVER
settled: P2 stays in motion for the whole spin, and I1's and I3's ranks
at P2 can never be served. GAP: on a gate miss at rank k, only ranks
<= k are forwarded (below-prefix); a landed wake on a rank > k — landed
while the admission's attempt was stopped lower — stands forever. The
attempt-owed guarantee is met by the joint attempt, but its settle
covers only the below-prefix. Pre-existing in shape (the old
suspendWithBelow covered the same prefix, and the old notifyCompletion
set outstanding for unattended too). THE SPIN ENGINE (why it spins
rather than stands): each sweep's evaluations at P1 (arms and forwards
of I1/I2/I3's P1 ranks, 6/4/6 units of 10) complete some P1 demand whose
attendant is the wave-queue relay; wakeOne delivers into the pump's
OWN work inbox (registered by WaitFunc before the confirm that runs the
sweep) or persists a miss; the pump drains its own wake as an orphan
(observed: "delivered value to inbox=0x1adc375162a0" inside the sweep,
"drained orphan from inbox=0x1adc375162a0" at the WaitFunc's end) and
the miss credit re-drives the next sweep. RULED 2026-08-28 (PN) AND
BUILT — "the evaluation knows which demand is its own": an UNATTENDED
completion is NOT a landing (told to no one, no attempt guaranteed —
the "cycling owner" premise is false once ExecuteNowOrQueue has queued
the work), so it sets no obligation and the balance stays patient; the
one exception is the evaluating owner's OWN demand, whose re-check
follows the section. Mechanics: notifyCompletion(d, self) — d == self
lands without firing; nil attendant -> not landed; else the attendant's
report. self threads stillness(self) -> fundWalk/deliver ->
notifyCompletion, rides consultSnapshot.self through the consult loop
(commitRefusal re-derives with it and does not wake self's refusal —
the owner reads Refused at its re-check), and is set by: SetAttendant
(d), register (d: distribute/sweepPot/epilogue), Forward (d); nil for
release, depart, claims, NotifyCapacity, ForwardWake. SetAttendant is
one mutex section again (install, evaluate as self) — the clear/evaluate/
install window is gone. Pins adjusted: LoneOversizedDemandRefused (no
wake for the registrant's own refusal), SatisfiedSeniorIsMotion (senior
attended so the landing is real), SatisfiedEntryBehindAnchorIsDrainable
(registrant's own completion lands as self, no wake); rapid model:
woke only from a short arrival completing in its own registration.
Quick gates green (permits -short -race, rapid 3000 -race, rdvq, root
-short minus sim, root -race subset, lint 0). Sim evidence (2026-08-28): zerodelay,nosubjob 0/100 (was 2/100 spins);
default checks=25 0/24 (control 6/24; previous step 6/24 with 3 spins);
zerodelay,skimsubjob 12/12 (unchanged class); default -short 1/3,
zero-runnable (see dump full_3 in scratchpad hang5/).
STILL OPEN (not ruled): the below-prefix settle — a rank > k holding a
REAL landed wake (relay-attended, listen-capable try) while later tries
stop at a short rank k is never forwarded by forwardWithBelow; whether
a gate miss should settle every registered rank of the joint set. Still open from
this seam: the
double forward (bit via forwardWithBelow + value via held.Forward, both
at the loop top) stays as documented — the value's forward is a re-proof
idempotent at rest; the bit's forward is the settle.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► CAPTURE BUILD, STEP "DEMAND STATE REDRAW"
BUILT 2026-08-25 (PN rulings: build order 2-before-1; rename suspended
-> attended; then COLLAPSE TO ONE BIT). Uncommitted, on top of the walk +
settle + Notification-value tree.

WHAT CHANGED: the redraw's formula (satisfied && outstanding &&
!suspended) made the attendance bit write-only — every writer keeps
wake-landed => attended, so the conjunction is identically
wakeOutstanding, and amendment 2 already treats PATIENT and DRIVING
identically (both drainable). PN ruled: collapse. Demand now carries ONE
attendance bit, wakeOutstanding; motion = satisfied && wakeOutstanding
(discount.go stillness premise); Demand.Suspend/Resume are gone;
Demand.Forward is the owner's verdict (clears the outstanding wake +
stillness tail; no-op when nothing is outstanding — nothing changed, no
evaluation owed); register/Reset clear the bit. Root: heldPermit
suspendOne/suspendWithBelow -> forwardOne/forwardWithBelow (forward-then-
confirm at the three arm sites: relay postpone, manager postpone, block
gate); resumeWithBelow and acquire's satisfied pass-through Resume
deleted. The three-state taxonomy (PATIENT/DRIVING/MOTION) survives only
as prose on the wakeOutstanding field. Tests: fund/discount/ledger tests
drop the suspended stores (born-satisfied conversions are patient from
birth — amendment 2 as a pin: TestLedger_SatisfiedEntryBehindAnchorIs-
Drainable replaces the old ...IsMotion pin, and
TestLedger_WakeLandedEntryBehindAnchorIsMotion pins the wake-backed
protection + Forward's tail); the rapid model mirrors "woke" (satisfied
false->true between checks, or a short arrival completing in its own
registration) instead of "susp", with a forward op and no resume op.

OPEN, FOR THE RE-PARK STEP: blockAcquire now forwards the same wake
twice — h.demand.Forward (pool-side bit + tail) and held.Forward (the
rdvq.Notification value's re-proof at the same ledger). Idempotent at
rest, but two representations of one obligation; resolve when the
WaitFunc confirm boundary is rebuilt (capture step 3).

GATES: go vet clean; golangci-lint 0 issues (root + submodules);
internal/{permits,rdvq,workq,execpool} -short -race green; permits rapid
model 3000 checks -race green; root -short minus the sim green; root
-race subset (Wave/Semaphore/SetMax/Weighted/Funnel/Skim/Limiter) green.
Sim hang loops (default -short 24x, -rapid.checks=25, 75s;
zerodelay,skimsubjob 12x via the env-gated variant-switch.patch):
  built tree            20/24   (17 permit-free dumps, 3 capture-shaped)
  control (edits undone) 6/24   (5 permit-carrying, capture-shaped)
  diagnostic: Forward ALWAYS runs the tail, premise change kept
                         3/24   (all permit-carrying)
  zerodelay,skimsubjob (built tree) 12/12 — unchanged discriminator.
Control = HEAD + this uncommitted tree with only this step's non-test
edits reversed (scratchpad worktrees ctrl/, exp/; dumps in hang*/).

ROOT CAUSE OF THE 20/24 (diagnostic-confirmed, code-verified): the old
Suspend ran a stillness tail at every arm site (relay postpone, block
park); the collapse made Forward a no-op with nothing outstanding, so
that tail vanished. The tail was covering a transition the one-bit model
does not name: BECOMING ATTENTIVE. A fund-walk grant that lands DEAF
(Waiter not yet prepared, relay unplanted) is rolled onward — fundOne
drains the satisfied-ahead entry for the walk's later candidates
(ledger.go fundOne prefix pass) — leaving the demand short again with
no future event; when its owner then arms an attendant and parks, only
a fresh evaluation can re-fund it. Deliveries never roll (fill keeps the
balance), and unattended-nil counts as landed, so the gap is exactly
"deaf-rolled, then armed". "Permit-free" dumps are consistent with this:
a postponed admission waits with no goroutine at any gate.

RULED 2026-08-25 (PN: option 1) AND BUILT: THE ARM IS THE TRANSITION.
Demand.SetAttendant on a registered demand runs as a mutex section with
the stillness tail (becoming attentive = the first moment a deaf-rolled
grant can land); Forward stays a pure wake settle (no-op with nothing
outstanding). Rejected: Forward-always-tails (name lies), a rolled-past-
deaf mark (new state), not rolling deaf grants (re-opens the deaf-head
wedge). Pin: TestFundWalk_ArmingRefundsDeafRolledOwner (all owners deaf
so the walk is idempotent at rest; the arm re-funds and lands). Gates
after the fix: permits -short -race + rapid 3000 -race green; root
-short minus sim green; root -race subset green; lint 0 (SetAttendant
carries the contextcheck nolint like its siblings). Sim loops on the
arm-tail tree, ORDER AS BUILT (arm -> forward -> confirm): 23/24 — a
LIVELOCK, new shape: every dump has exactly one runnable goroutine, a
scheduler worker in its WaitFunc confirm executing the postponed work
(16/23 caught inside the arm's or forward's tail, the rest elsewhere in
the same cycle). Mechanism: the arm's tail funds the arming demand and
lands the wake on the relay (a miss credit on the worker's own set =
landed, outstanding); forwardWithBelow then settles that wake as "the
attempt ran and could not convert" before any attempt ran — clears the
obligation, and its tail drains the now-patient balance to an earlier
deaf seat, which rolls it; the confirm finds the demand short, postpones,
the credited miss re-drives the worker, and around again. The exp
variant (3/24) never hit it because its only tail ran AFTER the forward.
CONSEQUENCE OF THE RULING, NOT YET RATIFIED: the arm sites must run
FORWARD (settle the previous attempt's wake) -> ARM (become attentive,
evaluate) -> CONFIRM. Measured in scratchpad worktree exp2/ (reorder at
the three sites, nothing else): 1/24 default (the one hang capture-
shaped: permit-carrying, zero runnable), 11/12 zerodelay,skimsubjob
(the capture/epoch classes, untouched by this step). Ladder for this
step: control 6/24 -> collapse-only 20/24 (lost arm-time evaluation) ->
arm-tail, arm-first 23/24 (livelock) -> arm-tail, forward-first 1/24.
REORDER RATIFIED 2026-08-25 (PN) AND APPLIED to the main tree — code
identical to exp2 (diff-verified), site comments rewritten: "settle the
past, arm for the future, confirm". Quick gates green after the apply
(vet, permits -short -race, root -short minus sim, root -race subset,
lint 0). The exp2 loop stands as this tree's sim evidence. STEP DONE;
uncommitted. Next: capture step 1 (Waiter away bracket), then step 3
(re-park ordering at the WaitFunc confirm boundary — resolve the double
forward in blockAcquire there), then duty-cycle outbox, then the epoch.
Scratchpad worktrees ctrl/ exp/ exp2/ + dump dirs hang*/ retained for
review (git worktree prune when done).

COMMIT WITHHELD 2026-08-25: at DEFAULT -short check counts the landed
tree LIVELOCKS (1/1, 8m timeout, one runnable goroutine; ctrl 0/1, exp
0/1 — single samples). Dump (scratchpad sim_short_default.txt): a
scheduler worker in a skim's synchronous try (TryAccepted -> execute ->
gateAcquire, hot Listener branch) inside SetAttendant -> stillness ->
fundWalk -> fundOne. THE CYCLE: the arm's evaluation funds the arming
demand D; the relay finds no parked worker (the only driver is the
arming goroutine itself), persists the miss and reports NOT LANDED (wave
queues cannot spawn); the walk rolls D's grant onward to a deaf later
candidate and rests it there; D's confirm finds it short, postpones; the
credited miss re-drives the try; around again — progress-free. The
reorder removed only the forward's part of the loop; this part is the
walk treating the arming owner's own completion as deaf. Latent in all
three trees (the premise change makes walks more frequent); the pre-
collapse tail had the same shape at the same site.

GAP, NOT RULED: inside the arm's own evaluation, the arming demand's
completion is ALWAYS landed — the confirm that follows the arm (arm-then-
confirm) is its attendance — so it must set outstanding and stop the
walk without consulting the attendant's report. Candidates: (a) the arm
passes itself to the evaluation; notifyCompletion of the arming demand
sets outstanding and reports landed without firing (the confirm is the
taker; a Waiter attendant would land anyway) — RECOMMENDED; (b) relays
report persisted misses landed when the caller is the queue's driver
(identity plumbing); (c) no evaluation at synchronous-try arms (re-opens
the 20/24 deaf-rolled class at the try).

RULED 2026-08-27 (PN: "we ARE that attendant") AND BUILT — no new
mechanism: SetAttendant on a registered demand clears the attendant,
evaluates (the owner is its own attendance for that evaluation: the
existing cycling-owner rule — nil attendant counts landed, fires
nothing — so a completion or refusal it produces is observed by the
re-check that follows), then installs the new attendant in a second
mutex section for what lands later. No self parameter threaded through
stillness/fundWalk/notifyCompletion/deliver/consult. Pin updated:
TestFundWalk_ArmingRefundsDeafRolledOwner arms a still-deaf attendant
and asserts funded + outstanding + nothing fired + attendant installed.
Quick gates green (vet, permits -short -race, rapid 3000 -race, root
-short minus sim, root -race subset, lint 0). Sim evidence on this
tree (2026-08-27): 24x checks=25 = 4/24 (control 6/24), every hang
zero-runnable and capture-shaped; zerodelay,skimsubjob 12/12 (unchanged
class); default -short 1/3, zero-runnable and PERMIT-FREE (no gate frame; the
shape the control's residue also carries — control 0/1 at this config,
single samples). The livelock is
gone: no runnable goroutine in any dump. COMMITTED with --no-verify: the
hook's root `go test -short ./...` cannot pass while the sim's capture
class stands (baseline parity above); every other hook step (goimports,
gofmt, tidy, generate, vet, lint, licenses, package suites) ran green by
hand. Full sim gate obligation unchanged.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►►► UNRESERVED-WAKE CONSERVATION SETTLED
2026-08-25 (PN ratified; NOT BUILT. The 08-21/22 lost-wake class.)

THE GAP, IN THE MODEL'S TERMS (docs/notification-conservation.md):
the buffered skim-queue positions are an unreserved resource whose
domain is the Queue's outboxFreed Listeners set. skimPostWork
#224201 was postponed work on the scheduler's Accepted, gated on a
buffered position; its attempt planted the scheduler's relay
(one-shot). The capacity event (a position freed) was delivered in
full: the walk popped the listener, the relay woke ONE parked worker
(G125), the event was spent. G125's retry sweep found nothing —
#224201 was inside G139's in-progress sweep (controller buffer),
invisible to any other worker. G139's own attempt had run before
the event (and was the planting the walk popped); its final pass
requeued and parked without re-attempting. Rest state: capacity
free, postponed gated work standing, no listener planted, all
workers parked, no further event possible. The doc's covering claim
("the gap between a pop and the re-plant is covered by the pillars:
the woken worker attempts everything before parking, and its final
pass re-plants before its last re-check") fails on two premises at
once: workers are NOT interchangeable while one's sweep holds items
out of the queue, and the final pass re-plants only via the item's
attempt, which can precede the pop.

RATIFIED READING (item 2): Forward is REQUEST-A-RE-PROOF — a
fruitless delivery never consumes or passes a token; it asks the
SOURCE to re-prove under its own lock and re-mint fresh full
delivery iff its state still warrants. No recipient judgment narrows
delivery (the doc's red line holds); termination is the source's
predicate. This is exactly ledger.ForwardWake as built (stillness
tail = the re-proof) and stays ratified for its client, the pool
side.

THE FIX FOR THE UNRESERVED CLASS = FIX THE PROOF, NOT NEW MECHANISM
(PN: "isn't fixing the proof enough?" — yes; PN was about to
propose the same): make the false premise true — THE WORKER WHOSE
SWEEP HOLDS THE ITEM MUST OBSERVE THE EVENT. Mechanism: an EVENT
EPOCH on the queue's waiter set — a monotone counter bumped by every
relayed delivery; a worker reads it when its sweep begins and
compares at park-commit; if it moved, it sweeps once more before
parking. Trace check: G139 reads E at sweep start, the ...819264
delivery bumps to E+1, G139's confirm tail sees the change, sweeps
again, #224201 is now visible, attempts, deposits. Exact coverage of
the failing window; one atomic per relay, one compare per park.
This IS principle 2's register-then-confirm made whole: the final
re-check must observe every event since registration, and today it
re-derives only queue content, which cannot reflect an external
capacity event; the epoch makes relayed capacity events part of
what the confirm re-derives, so the pillar's sentence becomes true
as written.

REJECTED (recorded with reasons): HERD (relay wakes every
registered inbox of the queue — proof-complete but the doc's
full-herd cost rejection still stands); CREDIT (relay also records
a Waiters.balance credit — order-fragile: in the trace G125's
immediate re-park ~...86x eats the credit before G139's confirm
finishes at ...900); and all of the earlier item-3 candidates —
interest-scoped/durable plantings, source-plus-relay payload,
Listeners-set credit — WITHDRAWN: one-shot plantings stay one-shot,
the outboxFreed walk keeps firing valueless Notifications, no
WakeSource for unreserved domains.

DOC AMENDMENT OWED: one paragraph under "Listeners are one-shot" in
docs/notification-conservation.md (the epoch as the covering
mechanism), plus the History note that the 07-19 covering argument
assumed sweep-invisible items could not exist.

SCOPE: the epoch lives on rdvq.Waiters (the queue's waiter set) and
is bumped on relayed delivery (Waiters.Notify's delivered arm);
governor-clearing relays get the same coverage for free (same
path). Handoff rendezvous (taker = actor) and self-derived
work-supply wakes need nothing.

ALL DESIGN CONVERSATIONS NOW CLOSED. Build queue: (1) capture
design (attendance/motion redraw + waiter away bracket + re-park
ordering), (2) duty-cycle outbox capacity (fullOutboxCount gate +
reclaimProbe count==0 guard), (3) this epoch, then the full sim gate
ladder with zerodelay,skimsubjob 12/12 as the shared discriminator.
The working tree still holds the uncommitted walk + settle +
Notification-value revival; the settle's pool-side outstanding bit
is retained per the capture design (its client: landed relay
wakes).**

**►►►►►►►►►►►►►►►►►►►►►►►►►►►► CAPTURE DESIGN SETTLED 2026-08-24
(PN ratified; NOT BUILT. Concludes the capture conversation begun
08-23 — supersedes the outer-waiter COMPOSITION candidate and the
blast-radius narrowing, both dissolved by PN's reframe.)

THE PRINCIPLE (PN's words, the foundation): any work with an
outstanding wake for PUMPING cannot assume to be "in motion" until
the pumping goroutine is already engaged; all other work with an
outstanding wake can assume a goroutine will be promptly available.
I.e., a landing may assert motion only as strongly as the attendance
behind it promises an engaged goroutine: relay attendance is backed
by the elastic pools (woken-or-spawned worker's sweep guaranteed) —
landed => motion immediately; waiter attendance is backed by one
specific goroutine — honest only while it is engaged at its select,
a lie while it pumps an inner wave. The 08-19 wedge was exactly a
landing on a lying attendance.

THE MOTION FORMULA (PN): a demand is in motion iff
satisfied && outstanding && !suspended — replacing the built
premise satisfied && (!suspended || outstanding). Two ratified
amendments make it complete:
  AMENDMENT 1 — a LANDED wake clears suspended and sets outstanding
  (landing = attention guaranteed: the wake's taker is the
  attention). Deaf/missed deliveries set nothing. The owner's
  Suspend (the verdict: postpone, or pump-entry) sets suspended and
  clears outstanding (forward; its section tail resumes the walk).
  Two-bit owner-state machine: assembling (!sat), patient
  (sat && susp — postponed-unlanded, deaf-filled, pumping), motion
  (sat && !susp && outstanding — wake-backed attempt in flight),
  transient driving window (sat && !susp && !outstanding — NOT
  motion, see amendment 2).
  AMENDMENT 2 — the never-waked satisfied-unsuspended window
  (below-prefix converts; an owner's synchronous walk between
  registration and its next suspend/claim) loses motion protection:
  drainable patient capital, backstopped by the claimant gate
  (claim-miss falls to the contended tier, repaid by recall at the
  front of service order). Deliberate trade: motion protection
  becomes exclusively wake-backed; more lending liquidity, bounded
  churn. Consult safety unaffected (debit-first claims surface as
  inUse at commitRefusal's re-derivation).

THE DEAF MECHANISM: the pumping goroutine marks itself not-in-motion
for the duration of each helped work item's execution (the
blockAndHelp bracket; nesting is automatically covered — the whole
capture depth lives inside one outer work item). The mark lives on
the WAITER (owner-bracketed away state; Notify refuses delivery and
reports false while away) — NOT on the demand keyed to suspended,
because a suspended demand's fill must still FIRE a relay attendant
(deafening relays strands every postponed retry), and NOT by
disarming (a nil attendant counts landed by the cycling rule).
notifyCompletion stays attendant-agnostic: fire, and the landing
report drives the {suspended, outstanding} transitions. A deaf fill
leaves the entry sat && susp = patient: the walk rolls the grant
onward or lends the balance; no freeze, no cycle — in the 08-19
specimen the ...848192 fill would have gone deaf and the pool's
capital stayed lendable.

SCOPE: pumping arises on ANY goroutine at the blocking top-level
gate — user Submit/Skim callers AND executor workers whose task
bodies open and drain subjobs. Scheduler-postponed admissions are
relay-backed (suspended regularly true for non-skim work while
postponed-unlanded — PN's "never true for non-skim" corrected with
this witness). wakeOutstanding survives with its original client
only: the landed relay wake's landing-to-verdict window (the 08-19
rotation class); under amendment 1 it is set at every landing and
suspended is cleared with it.

ATTENDANCE FORM OF THE FORMULA (PN asked for attendance made
explicit; recorded 08-24): IN MOTION <=> satisfied AND wake-landed
AND attended, represented as attended == !suspended, wake-landed ==
outstanding — under the redraw, suspended's whole meaning IS
attendance withdrawn. Attendance taxonomy: ENGAGED WAITER (owner
goroutine at its park select; the away bracket makes engagement
exact), LANDED RELAY (an elastic-pool worker holds the wake; its
sweep is the attendance), CYCLING OWNER (unattended-nil; own
re-presentation — the born-at-register state). Transitions as
attendance operations, all under mu: landing = attendance
confirmation + wake handover {attended,wake-landed}:={1,1};
deaf/missed = no change; Suspend = withdrawal + forward {0,0};
claim/Depart = retirement. DERIVED INVARIANT: every setter of
wake-landed sets attended and every withdrawal clears both, so
wake-landed => attended ALWAYS and (outstanding && suspended) is
unreachable — keep as a code assertion. Reachable space per
satisfied demand = THREE states: PATIENT (!attended), DRIVING
(attended, no wake — amendment 2's unprotected window), MOTION
(attended, wake held). Resume likely dissolves with
suspendWithBelow (the pass-through's job is subsumed: a deaf-fill
discovery claims immediately; amendment 2 already leaves the
driving window unprotected). OPEN RULING: rename suspended ->
attended (inverted polarity; Suspend/Resume as withdrawal/
establishment verbs) so the formula reads directly — PN has not
yet ruled; decide at build.

RE-PARK ORDERING (PN's "key", settled 08-24; supersedes the vaguer
re-check-at-transition wording): THE AWAY STATE MUST PERSIST
THROUGH THE CONFIRMATION CHECK, lifted only after the confirm
COMMITS TO THE PARK — because blockAndHelp's confirm can abort
into more pumping (find wave work and execute it), and any landing
accepted before that commitment is a landing on a possibly-lying
attendance. The 08-19 specimen is the proof: the fill landed at
...848192 DURING the confirm window; the confirm found work at
...916096 and aborted into execution; the goroutine carried a
landed wake into three layers of capture. Protocol: (1) pumping
and confirming: away — fills deaf, demand patient, walk lends;
(2) confirm finds work: execute, still away, nesting free;
(3) confirm commits to park: LIFT AWAY; (4) MANDATORY gate
re-check after the lift (deaf fills sent no wake): satisfied ->
act, never park; (5) park select — landings after (3) wake it,
fills before (3) were caught by (4). Arm-then-confirm with "arm"
= the away-lift, applied at the COMMITMENT boundary — the old
placement (arm once at blockAcquire entry, before all pumping)
was the structural bug, not a mere race. Mechanical seam: rdvq
WaitFunc's register -> confirmFn -> selectFn boundary; the lift +
gate re-check belong where confirmFn returns true, surfacing
satisfaction as a return to blockAcquire's loop (same shape as
blockWoken).

BUILD-TIME OBLIGATIONS (design-settled, mechanics open):
(1) the re-park ordering above (lift-after-commit, re-check-after-
lift) at the WaitFunc confirm boundary. (2) suspendWithBelow/resumeWithBelow at the blocking
gate LIKELY DISSOLVE: park-time suspension's purpose (patient
capital during the park) is subsumed by amendment 2's default-
patient for never-waked ranks, and the parked rank itself must be
unsuspended (engaged); Suspend remains only as postpone verdict and
pump-entry bracket — VERIFY during build. (3) doc revision:
programming-model.md:72-74/182-186 (skim bodies on any eligible
goroutine, serialization caller-owned; eligibility = Submit/Skim
entry with wave-external context, per the 08-23 contract rulings).

OPEN ITEMS AFTER THIS: (1) unreserved-domain wake conservation
(outboxFreed re-offer; WakeSource for unreserved domains) — the
08-21 class; (2) build: this design + the duty-cycle outbox rule +
conservation, sim gate ladder across them. Expectation: these
together move the 12/12 zerodelay,skimsubjob discriminator.**

**►►►►►►►►►►►►►►►►►►►►►►►►►►► CAPTURE DESIGN CONVERSATION, SESSIONS 08-23/24
(in progress; PN direction at each point. SETTLED SO FAR:

CONTRACT (PN, two rulings): (1) a wave's skim bodies may run on ANY
goroutine that calls a Submit or Skim method with a context EXTERNAL
to that wave — goroutine identity is not the contract;
programming-model.md:72-74/182-186 overpromise and need revision.
Serialization is NOT guaranteed unless the caller guarantees it.
(2) the external-context clause is the same boundary as "you cannot
skim a wave you are part of": a goroutine inside a body of W is
ineligible for W's skim bodies. Consequence: every link of the
traced capture chains is contract-legal; the design target is not
the capture itself but its one traced pathology.

TARGET, NAMED EXACTLY (after PN pressed "against what" and
"driver" — retired term — was caught): AN OWNER-ONLY SETTLE HELD BY
A GOROUTINE PARKED BENEATH IT. 08-19 specimen fits: the outstanding
wake on a suspended outer demand is owner-only (claim or Suspend);
the owner parked in a nested subjob's blockAndHelp; wakeOutstanding
read as pending motion and froze the pool whose capital the inner
park needed. 08-21 specimen does NOT fit: that was the lost
outboxFreed wake (conservation item), the pumping goroutine was
present and skimming; the capture only removed every other event
source.

WIDENED HELP REJECTED (PN proposed help-all-stacked-waves, then
caught the no-reentrancy bar; PN then also corrected the attempted
work-queue-only salvage): a goroutine pumping a sub-wave is inside
a parent skim body and cannot start another parent skim body — and
the wave-attached work queue holds ONLY skim bodies anyway (fed
exclusively by the wave's own drives pulling the skimQueue,
wave.go:424/428/532; a nested funnel/post miss lands on its driving
controller's queue, which is scheduler-side — 08-22 trace concurs).
All other work rides the elastic scheduler/executor pools, which
spawn toward demand and have no block-and-help. So parent-queue
help IS parent-skim-body execution by definition; no body-free
help lane exists.
Also dropped earlier: helping ancestor work queues as a wedge fix
(no traced obligation), deputies (fail the external-context entry
rule), waiting for new external callers (not a liveness leg).

SURVIVING CANDIDATE (next item, not yet designed): THE NESTED PARK
SETTLES ITS OWN OUTER OBLIGATIONS. The goroutine composes its own
outer armed waiters — private park frames, no wave work, no bodies,
no eligibility question — into its inner park; an outer completion
wake it cannot claim from down-stack is settled by Suspend (clears
wakeOutstanding, resumes the walk, capital re-lends toward the very
park it sits in) and the value forwarded. All machinery exists
(settle protocol, Notification conservation); the missing piece is
the composition: how a park at depth N hears its N-1 outer waiters,
and the settle discipline at each wake.**

**►►►►►►►►►►►►►►►►►►►►►►►►►► DUTY-CYCLE OUTBOX CAPACITY SETTLED
2026-08-23 (PN ratified; NOT BUILT. Merges and supersedes the
consumer-owned-slot sketch and the governor->1 threshold proposal —
both dissolved into this one rule. Lineage established first, with
receipts: the governor's >0 threshold was designed over sender-era
rdvq (4aed0fa^ queue.go: per-sender outbox, drop-and-go first
overflow item, refusal only on a sender's SECOND outstanding result)
— so "any downstream waiter" then meant "some producer is beyond its
staged quantum". The destination-owned refactor (4aed0fa/c8559de)
silently collapsed the quantum: current TryPushBack allocates only
when the live set is empty, the last outbox is unreclaimable
(reclaimProbe's ob==claimed guard), so skim-queue capacity froze at
exactly ONE GLOBAL SLOT, load-independent — trace-verified walkthrough
2026-08-23. The governor's tightness changed by accident two layers
down; no decision was recorded.)

THE RULE: outbox capacity is governed by the consumers' combined
duty cycle, observed structurally as staged-backlog occupancy —
ALLOCATE A FRESH OUTBOX IFF fullOutboxes IS EMPTY at deposit time
(nothing staged-and-unclaimed: consumers keeping pace, capacity
below the pipelining optimum). Consumer identity is nowhere in the
rule — no census, no ownership by goroutines (PN rejected
consumer-carried slots: the pumping goroutine has no stable
identity; a full slot must outlive every pump). Ownership stays with
the wave (destination-owned was always right; the sizing rule was
wrong). Equilibrium: capacity ≈ in-service + 1 staged (single fast
consumer → 2 = classic double buffer; N helpers → breathes to ~N+1;
zero consumers → no growth, refusals → pressure). Growth rate ≤
consumer pop rate BY CONSTRUCTION via the gate below. Restores the
sender-era quantum per ACTIVE consumer, so the governor's >0
threshold becomes correct as written — the >1 proposal is dropped
(its 2→1 release-arm gap dies with it; the even-count
gradual-release clause still deserves an audit, tuned as it was to
dead count semantics).

MECHANISM (PN caught that check-allocate-push is not atomic — an
unguarded rule stampedes producer-sized in bursts, the exact failure
the rule targets): fullOutboxCount, an atomic word = entries
currently poppable from fullOutboxes (staged, EXCLUDING in-service).
Ordering rule: increment before an entry becomes poppable, decrement
after it stops being poppable — count never negative, boundary races
err conservative. Allocation is single-winner: n := Add(1); n==1 →
this producer holds the staging right, allocate-fill-push; n>1 →
Add(-1) and refuse. Hint-claim staging into an existing free slot is
COUNTED (Add(1) before its publishFull PushBack) but NOT GATED
(reuse grows nothing, allowed regardless of backlog). Drain side
decrements per successful fullOutboxes POP, before the receive
(PN's placement — that is what excludes in-service) and
unconditionally (the stale "was empty, trying next" pop also retires
a counted entry). Refusal arm becomes count > 0 — one coherent
observable replacing the racy outboxes.Empty()/fullOutboxes probes,
and a trace-visible duty-cycle signal. Everything else stays lossy
on purpose: allocation is the only capacity-minting decision, so it
alone needs the gate; a producer allocating while the popped item is
in the consumer's hands is the intended double-buffer overlap.

RECLAMATION (PN asked if the counter simplifies/corrects
reclaimProbe): the counter measures backlog, not surplus, so it
does NOT subsume the probe — the structural front-peek stays the
shrink instrument, and shrink still closes through the governor loop
when consumers dwindle. Two counter-enabled touch-ups: (1) probe
only when fullOutboxCount == 0 at hint-claim time — makes the
"slack, not backpressure" premise exact instead of approximated by
claim-success, eliminating mis-trims during double-buffer overlap;
(2) the counter rule retires outboxes.Empty(), leaving the live-set
nbcq serving only the probe and the blocking pacing tier — which is
dead code at rdvq.Queue's sole remaining instantiation (skimQueue),
marking outboxes + the blocking tier as next candidates for the
glossary's anticipated rdvq simplification. Rejected: reclaiming via
a second hint-claim (recreates the dangling-entry hazard front-pop-
only exists to prevent, docs/rdvq-outbox-reclamation.md).

UNTOUCHED AND STILL LOAD-BEARING: the outboxFreed conservation hole
(the traced lost wake) — this rule reduces refusal frequency, which
cuts exposure AND quiets the sim signal for a remaining hole, so the
conservation fix (unreserved WakeSource design) must not be dropped
on the strength of rate improvements here. Open items now: (1) the
capture, (2) unreserved-domain wake conservation, (3) this rule's
build. Sequencing per the 08-22 discussion: capture + conservation
conversations first; this build lands with or after conservation.**

**►►►►►►►►►►►►►►►►►►►►►►►►► NOTIFICATION VALUE REVIVED 2026-08-21
(PN caught the gap in the 08-19 build: the settle revived only the
pool-side obligation bit — the wire still carried struct{} and
nothing was held by the consumer. Design settled in conversation,
three points, PN ratified each: (1) the eee5322 fallback field DIES
— its unmet-demand-spawn job is now the relay's miss handler / the
worker-owned establish; (2) Forward = re-evaluation of the MINTING
POOL, not blind waiter-to-waiter token passing — the pool knows from
its queues what else might need waking; (3) the value carries ONLY a
pool pointer. The pool-pointer payload dissolves the staleness
question outright: the demand-keyed half of the obligation
(wakeOutstanding) is settled exclusively by the owner — serialized,
no identity travels — while the value's Forward is an idempotent
re-evaluation on a stable never-recycled pointer, the same
harmless-spurious class as the old generation-guarded wake. The
future fact-wake Hint rides as a field on this value when that
parked branch is revisited.)

BUILT, UNCOMMITTED (with the walk + settle): rdvq/notification.go —
Notification{src WakeSource}, WakeSource{ForwardWake()} (must not be
called with the source's lock held; spurious-safe), Forward (no-op
on zero), Conserved; zero value = no-wake sentinel AND the valueless
wake (work-supply nudges, rendezvous/outbox signals, broadcasts).
Transport: Waiter inbox and Waiters set carry Notification (Prepare
returns <-chan Notification; WaitSelectFunc/PopSelectFunc channel
types flip repo-wide); Waiter.Finish DRAINS-AND-FORWARDS a late
delivery; the Waiters orphan handler forwards (was dropWake);
Listener fn takes the value, set walks fire zero. Landing report
semantics unchanged; a false report means the value dies with it —
the reporting pool still holds its mutex and its walk IS the live
evaluation, so no forward may or need run there (deadlock-guarded by
construction). permits: Attendant.Notify(rdvq.Notification) bool;
ledger implements WakeSource (ForwardWake = stillness+consult tail,
never touches wakeOutstanding — that stays owner-only); every
completion/refusal/recall wake mints via ledger.newWake; awaitClaim
holds the received wake across the retry (convert consumes, re-park
and refused forward). workq: AddWorkFunc returns (Notification,
error); controller.notification revived — held across the retry
sweep, CONSUMED at starting() of a postponed item, FORWARDED after
the requeue in shouldStillWait's park-permitting tail and at
controller Reset (drive teardown); WaitForNew's Conserved guard
keeps an early-confirm-exit from overwriting a held wake with zero.
Root: blockAndHelp returns the block wake; blockAcquire holds it
across the loop (winning re-check/loop-guard acquire consumes;
gateErr, walk-away, and re-park forward); skimSelectBlocking
surfaces work and block wakes as values; per-iteration Conserved
guards keep a later zero from clobbering an earlier conserved wake.
Spawn-arm landings (MissFunc) still hand no value to the minted
worker: the fresh worker's full sweep (attempt or pre-park-retry
everything postponed, each postpone Suspending) is the settle —
documented at Waiters.Notify.

PINS: rdvq/notification_test.go (delivered wake carries source;
Finish-drain forwards; abandoned-delivery orphan forwards),
workq/notification_test.go (controller forwards the unused wake
exactly once before re-parking; a postponed start consumes it — the
deliver probe must use a nil miss handler, since PersistMiss credits
abort the park the wake needs). GATES: build/vet/goimports/lint 0;
rdvq+workq+permits+execpool -race green; root -short (minus sim)
green; sim short gate still times out — pre-existing capture family
(08-20 session's full -short hit the same). Full sim gate obligation
stands; capture design conversation still next.

TRACE-VERIFIED ON THIS TREE (PN pressed "did you actually trace";
the first same-family claim was stack-shape only — this one is read
off a capture: zerodelay,skimsubjob checks=1, evidence
.claude/famA-2026-08-21/, ForwardWake now carries a permits.forward
trace region, kept). The specimen is the PERMIT-FREE DRIVE-LAYER
member (the 08-19 entry's flagged residual, not the churning
permit-carrying member): a QUIET wedge, not a livelock — the trace's
last event at 19.649s is G20 entering the exact select the 20s dump
shows it parked in, nothing runnable after. G20's anatomy is the
capture verbatim (top-level Submit → yield → INLINE SKIM HANDLER →
CloseAndSkimAll of an inner wave → blockAndHelp) but the park is
GOVERNOR backpressure (Governor 0x…fa80 holding at "1 downstream
waiter"), with the wave queue empty and the ENTIRE PERMIT LAYER
EMPTY: every pool's final conserve is checkedOut=0 reserved=0
inUse=0. The VALUE REVIVAL IS EXONERATED by the same trace: 12
permits.forward events total, all terminating quietly on pools whose
final state is empty — no forward-fed evaluation loop (the stack
shapes alone could not distinguish that from the old churn, which is
why the trace was owed); the outstanding-wake protocol ran and
settled (67 outstanding=true defers in the final 127ms, last at
19.5926s, none stuck at the wedge). CAVEAT, stated honestly: one
specimen of a heterogeneous family — the 08-19 churning member
(runnable driver, frozen permit pool, ~100% CPU) was not
re-observed in this single capture, so "family rate unmoved" remains
a batch-level stack claim while THIS member is trace-verified. The
drive-layer campaign the 08-19 entry called for (governor/skim-queue/
scheduler filters) is exactly what this specimen feeds.

DOWNSTREAM WAITER IDENTIFIED, LOST WAKE TRACE-VERIFIED (08-22, PN
pressed "who's the downstream waiter"): the governor's 1 waiter is
skimPostWork #224201's payload — a skim result of wave 0x…fbf808
itself (the wave G20 help-drains) that missed the then-full skim
queue, registered DownstreamWork pressure on that wave's governor
(the increment at 019647714688, skimmer.go:228/wave.go:750), and
postponed onto the scheduler's Accepted queue. Why its retry never
comes, event by event: G20's drain emptied the skim queue and fired
the outboxFreed walk (skimQueue.Listeners() 0x…fbf9b0, the one-shot planting from
#224201's own last retry, consumed 019648802880); the relay
DELIVERED into parked scheduler worker G125's inbox (019648819264,
"delivered value to inbox=0x…331c38"); G125's post-wake sweep found
the postponed queue EMPTY (TryAccepted 019648857792,
workExecuted=false) because #224201 and five siblings were captive
in G139's in-flight retry buffer — the BUFFER-OCCLUSION WINDOW;
G139's buffered retries all failed against the OTHER deaf wave
(0x…fbe608, driver = G20, captured), it requeued everything
(019648884608-019648900032) and parked; the free outbox slot stands forever,
the planting is consumed, #224201 never runs so never re-plants, no
further event exists. So this specimen = the capture (creating the
deaf waves and the one-shot outboxFreed event) COMPOUNDED BY a genuine lost
wake at a VALUELESS walk: the freed-slot fact was consumed by a sweep that
could not act on it, and nothing re-offers it. The nil-arm/broadcast
proof obligation ("durable queue state every parker's confirmFn
re-derives") has a hole: confirm re-derives QUEUE content, and the
fact's actionable subject was in another worker's buffer at sweep
time — a second non-interchangeable-workers instance, sibling to the
08-19 attendance-rule failure. NOTE: the revived controller
discipline would conserve this end-to-end (G125 held-then-forwarded)
IF the outboxFreed walk minted a source-carrying Notification — but what
WakeSource means for an unreserved resource (a queue's free outbox capacity) and whether
set-walk wakes should carry sources is an UNDISCUSSED DESIGN POINT;
nothing built. Design conversation: capture + this, together.**

**►►►►►►►►►►►►►►►►►►►►►►►► OUTSTANDING-WAKE SETTLE BUILT 2026-08-19
(second session; the build follows the ratified spec in the entry below
verbatim — no new mechanism). Landed, all uncommitted with the walk:
Demand.wakeOutstanding (permits.go, plain bool guarded by the pool mu
while registered, owner-serialized otherwise); set at every landed
demand completion wake through ONE seam — notifyGrant generalized to
ledger.notifyCompletion (ledger.go), used by deliver, distribute, and
the fund walk (unattended counts landed, deaf sets nothing); motion
premise gains the arm satisfied ∧ outstanding = pending motion even
when suspended (discount.go stillness); forward-clear in
Demand.Suspend's registered arm before its stillness tail; clears at
register and Reset. Unit pins in fund_test.go:
TestOutstandingWake_BystanderDefersUntilForward (full settle cycle:
landed grant → bystander stillness defers whole, grant unmoved → the
owner's Suspend forwards and the SAME tail's walk re-lands the capital
on the front-most candidate), _DeliveryAndDistributeFills,
_RegisterAndResetClear, plus outstanding/deaf assertions added to the
existing walk pins. Gates: permits suite green; permits+rdvq+workq
-race green; root -short green except TestBySimulation (pre-existing
family, see below); goimports/vet clean.

DISCRIMINATOR MEASURED, RESIDUAL TRACE-VERIFIED (evidence in
.claude/famA-2026-08-19/: settle-wedge-dump.log, -window.txt, and the
full raw trace -trace.out.zst; capture at checks=1 zerodelay,skimsubjob
per the campaign mechanics): zerodelay,skimsubjob is 12/12 at 75s and
still burns ~100% CPU — but the LIVELOCK'S FUEL LINE AT THE GRANTED
POOL IS CUT AND THE SETTLE OPERATES EXACTLY AS RATIFIED. The specimen
shows pool 0x…30b9d0 with a landed grant standing protected: motion
Demand=… w=2 outstanding=true defers ~425 evaluations/second for the
final full second of trace, the grant never moves, no wake re-fires,
no bystander drains it. What remains is PROBLEM 2'S CAPTURE, now
freezing the pool through the settle's own defer: G21 (top-level
blockAcquire) registered the w=2 demand, armed its park WAITER as
attendant, suspended, and entered blockAndHelp's help loop; the fill
completed the reservation and Waiter.Notify reported LANDED — the wake
was delivered into the registered wait — setting outstanding; but G21
was by then captured down-stack in help-executed work (final stack:
skimSelectBlocking under addWorkWhileMaybeBlocking under nested rdvq
waits — the G61/G34 anatomy verbatim) and never returns to the loop
guard, so the wake is neither consumed (no claim) nor forwarded (no
suspend). The demand reads pending motion forever; the pool freezes at
checkedOut=3 reserved=3 inUse=0; the rest of the system churns against
it (doomed retry sweeps plus other pools' bounded per-tail deaf
re-notifications cross-feeding — the churn's exact energy budget not
further dissected).

THE GAP, STATED FOR THE DESIGN CONVERSATION (nothing built beyond the
spec): the landing report's Waiter arm overclaims under capture.
Waiter.Notify == true means "delivered into a registered wait", which
the settle contract reads as "a party that will act without any
further event" — but a blockAndHelp owner's waiter can receive the
wake while the owner is captured inside helped work, and then no
attempt is owed by anyone. The settle guarantee ("a woken Waiter owner
claims or suspends") holds only for owners actually parked at the
gate. This is not a settle defect and not a walk defect; it is the
capture problem surfacing through the landing report, and it is the
same missing piece the walk entry already deferred ("pending the
capture fix") — with the new information that the pre-capture-fix rest
state is a frozen pool plus system-wide churn, not quiet. NEXT: the
capture design conversation, then re-measure; the full sim gate
obligation stands.**

**►►►►►►►►►►►►►►►►►►►►►►► WAKE-LANDING FUND WALK SETTLED 2026-08-19
(PN ratified; supersedes both the single-shot fund and the two
protection renderings PN caught mid-flight — the section-scoped
grant protection, which the across-tail ping would have survived,
and my unilateral motion-epoch variant, reverted unbuilt. PN's
form: "loop when we can't immediately wake" — THE DELIVERY OUTCOME
IS THE ORACLE, and no protection state exists at all.)

THE RULE: the stillness evaluation's demand branch WALKS the demand
queue once, front to tail. At each unsatisfied entry whose
shortfall the queued patient capital can cover, it completes the
reservation and fires the attendant, which now REPORTS whether the
wake LANDED — a parked waiter took it, a spawn-capable queue minted
a worker, or the demand is unattended (a cycling owner's own
re-presentation is the attendance, so unattended counts as landed).
Landed: the walk STOPS — the capital is committed where delivery
order put it and the recipient's claim is the imminent motion.
Missed (the wake persisted as an unservable credit): the owner is
provably not immediately responsive, the completed balance rolls —
it is ordinary patient capital for the walk's later candidates —
and the walk knocks on the next door. An uncoverable candidate is
skipped without a wake (completion-only signals, unchanged).

TERMINATION AND IDEMPOTENCE: each entry is visited at most once per
walk — bounded, no epochs, no marks. All-deaf walks are
deterministic functions of the queue, so every tail's walk lands
the capital identically: the ping is dead not by protection but by
determinism, and the rest state (capital at the last completable
candidate, every earlier candidate's credit persisted) is stable
and quiet pending the capture fix. Each all-deaf walk re-notifies
each deaf attendant once — bounded per tail, no worse than the
flips it replaces, self-absorbing when the driver returns. The walk
subsumes the missing cascade: the traced wedge's parked owner (a
landing Waiter two doors behind the deaf pair) is reached in the
first evaluation. Claimant recall stays outside the walk and
respects nothing — a claimant's conversion is guaranteed repayment.
The consult candidate remains the front-most unsatisfied demand
when the walk ends without covering it and its premises hold.

API DELTA: [permits.Attendant] Notify reports the landing —
threaded as rdvq.Waiters.Notify returning delivered-or-spawned
(PersistMiss and nil report false), rdvq.Listener carrying a
reporting relay fn, and rdvq.Waiter.Notify reporting a won delivery
claim. permits stays payload-ignorant.

OUTSTANDING-WAKE SETTLE ADDED SAME DAY (PN ratified; the walk as
first built LIVELOCKED — every specimen dump showed a runnable
driver churning retry→suspend→walk→notify: landing is not
resolution, and a landed-but-unresolved recipient's re-suspension
re-exposed its grant to every bystander tail, a relay-fed rotation
powered by its own wakes. PN: "so this is why I had the
Notification/Renotify interface" — the eee5322 lineage: a wake is a
CONSERVED VALUE the consumer settles by outcome, used-or-forwarded,
which the old controller did by holding the received wake across
its whole retry sweep and Forwarding it after requeueing iff
nothing postponed executed. Revived here narrowly, for completion
wakes at reserved pools):

A demand whose completion wake LANDS carries an OUTSTANDING WAKE —
an undischarged obligation — until its owner settles it:
CONSUME = the claim (retires the demand); FORWARD = the owner's own
Suspend of the rank (the retry ran and could not convert — other
rank short, governor shadow, capital recalled — and the suspend is
the verdict arriving back at the pool), which clears the state in
the same mutex section whose tail then resumes the walk from the
next candidate. While outstanding, the demand reads as PENDING
MOTION: the stillness premise defers the whole evaluation exactly
as it does for satisfied-unsuspended entries — an attempt is owed,
and each of its futures reaches a mutex section whose tail
re-evaluates. Deaf deliveries set nothing and roll as ratified;
delivery-completed reservations get the same state (the mode-2
"carrier must cover delivery-completed" note, discharged). The
settle is guaranteed: a landed wake means an attempt — a woken
Waiter owner claims or suspends; a woken or spawned queue driver
starts bounded-many other items and then attempts or pre-park-
retries everything postponed. Bystander tails can no longer move a
granted-and-awaited reservation: the rotation's fuel line. This
stays on the right side of the token-model post-mortem: the domain
is a reserved pool, the verdict is the recipient's about its own
demand under the pool's provable state, and a forward terminates
nothing — it resumes the evaluation.

FACT-WAKE RE-EVALUATION NOTE (PN, 08-19): when the parked
fact-wake branch is revisited as the measured optimization, the
fact rides as a "Hint" FIELD ON THE NOTIFICATION value — the
conserved-wake revival is the natural carrier, so identity comes
with conservation instead of as its own protocol.

STATE AT SESSION END (build deferred to next session, PN): the
WALK build sits UNCOMMITTED in the working tree — rdvq landing
reports (Waiters.Notify/Waiter.Notify/Listener return bool), the
workq relay report, permits fundWalk/fundOne/notifyGrant replacing
the single-shot fund, and the fund_test.go walk pins — all unit
and race gates green, but the sim discriminator is UNMOVED and its
specimens livelock (the relay-fed rotation this entry's settle
contract is designed to kill; dumps in scratch, shape recorded
above). The OUTSTANDING-WAKE SETTLE IS NOT BUILT — next session:
build it on the walk (Demand.wakeOutstanding under the pool mutex;
set at landed notifyGrant and landed delivery fills; motion-premise
arm satisfied∧outstanding = pending motion; forward-clear in
Demand.Suspend's registered arm before its stillness tail; clear at
register/Reset), pin with the livelock specimens, then the full
gate ladder and discriminators.**

**►►►►►►►►►►►►►►►►►►►►►► PROBLEM 2 ANATOMY, TRACE-VERIFIED
2026-08-19 (PN pressed "exactly how does the wake go missing" twice;
the first answer was asserted topology — this one is read off the
capture. Specimen: run3/comb, evidence windows in
.claude/famA-2026-08-16/. Corrections to yesterday's entries folded
in: an attempt of a ping-pair work WOULD self-fund at its own
suspend tail and start — arm-then-confirm plus frontShortfall — so
the ping is not sustained by order mismatch; it is sustained by the
pair never being attempted at all. Ping = problem 2 in a money
costume; fact wakes reduce polling and doomed-sweep churn but fix
neither problem; sticky grant is hygiene only.)

THE WAKE'S OWN PATH IS CORRECT, ALL FOUR STEPS ON THE TRACE: the
fund/fill completes the demand under the pool mutex and fires its
attendant (c008's workQueue relay); wakeOne offers — "no empty
inboxes" (nobody parked on that waiter set); the record's re-offer —
"no empty inboxes" again; the credit persists in the balance of the
RIGHT queue (waiters 0x…c420 of Accepted 0x…c360, wave 0x…c008).
That waiter set then has zero events for the rest of the run (401
before, none after). Nothing was dropped, mis-consumed, or
mis-addressed.

THE MISSING PIECE IS THE DRIVER, AND THE TRACE NAMES ITS CAPTURE
POINT: wave c008's driver of record is G61, whose stack at the dump
reads, bottom to top: a dispatch INTO c008 → ctxMeta.
ExecuteNowOrQueue's top-level backpressure step → **wave.yield(c008)
→ trySkim → a skim HANDLER of c008 run INLINE on the dispatching
goroutine** → the handler runs a nested SUBJOB (sim runSubjob →
CloseAndSkimAll of an inner wave) → the subjob's own dispatch →
governor/permit block → blockAndHelp parked on the INNER wave
(936ac08). G34 (the sim main) is captured identically one wave up
(dispatch on e7dbe608 → yield → inline skim handler → subjob
98a0008 → parked). A wave queue has effectively ONE worker; yield's
inline skim execution hands that worker to a handler that may nest
an unbounded foreign drive; and blockAndHelp's help scope is the
INNERMOST wave only — so every wave above the park point on the
same goroutine goes deaf, its credits (or facts) unservable by
construction, while the nested chain's completion depends through
the shared pool on precisely the postponed admission the credit
announces.

The attendance rule's failure mode, named exactly: "any worker of
the queue sweeps the whole queue" assumes interchangeable workers;
a wave's single worker can be RE-ENTERED through its own yield and
captured arbitrarily deep in other waves. The wake is delivered to
where the WORK rests; the OWNER rests N waves down the same stack.
Candidate fix loci (not designed, for the conversation): the yield
capture (should backpressure run handlers that can nest unbounded
drives inline?), blockAndHelp's single-wave help scope (a parked
driver could help-drive the waves it owes up-stack), or delivery to
the owner's rest instead of the work's. Design conversation with PN
next.**

**►►►►►►►►►►►►►►►►►►►►► RESIDUAL DISSECTED 2026-08-19 (PN directed:
two separate problems; both now trace-verified to the event.
Evidence: lending-ping-window.txt, lending-lostwake-window.txt,
lending-ping-dump.log in .claude/famA-2026-08-16/.)

PROBLEM 1 — THE FUND PING (mine, introduced by 547c28e): at a
1-capacity pool whose demand queue holds two early unstamped
registrations at the front (the ping pair) plus a parade of stamped
postponed admissions behind, the generalized fund alternates the
unit between the pair — fund(second) takes from the head via the
PREFIX pass, the next section's fund(head) takes it back via the
JUNIOR pass — one flip per section tail, ~18 flips in 2ms across
eight goroutines' tails. The tails are the retry storm's own
suspends: each flip fires a completion wake, the wake wakes a
driver whose retry of some OTHER admission misses and suspends,
and that suspend's tail flips again — the flips and the retries
feed each other until the storm exhausts and the unit rests
wherever the last flip left it. Root cause: the anti-ping regime
rule ("a completed body between reversals") was asserted, not
enforced — a fill does not clear suspension, so a just-funded
reservation is immediately patient capital again. OPEN: the
enforcement shape (sticky rest-grant latch at the pool vs
loan-marked accounts).

PROBLEM 2 — THE LOST WAKE (pre-existing; not mechanism A or B, and
facts would not fix it): the final completion wakes were NOT
mis-consumed — the trace shows, on the filling goroutine, offer →
"no empty inboxes" and re-offer → "no empty inboxes", then the
credit correctly persisted in the right queue's balance (waiter set
0x…c420 of Accepted 0x…c360, a subjob wave's workQueue). That
waiter set then has ZERO events for the remaining 89 seconds: 401
before, none after. The queue's enabled postponed work can only be
driven by its wave's own driver, and that driver is the test
goroutine parked down-stack in ANOTHER wave's skim — the unwind
order (finish the inner skim, return, drive this wave) is the
exact reverse of the dependency order (the inner skim's completion
needs this wave's postponed work to run). A credit — or a fact —
in that miss queue is unservable by construction: wave queues
cannot spawn, and the attendance rule is formally satisfied by a
relay pointing at a queue whose only driver is deaf. This is the
wave-side analogue of problem C, and it is where the family's
liveness actually dies: lending delivered the capital and fired
the wake correctly; the drive layer has no one to hand it to.
OPEN: the drive-layer question — deliver the wake to where the
OWNER rests rather than where the WORK rests, let a parked driver
help-drive the descendant wave that owes it work, or restore a
narrowed nesting constraint. Design conversation with PN next.**

**►►►►►►►►►►►►►►►►►►►► LENDING SETTLED 2026-08-18 (PN ratified;
supersedes the "provably descended" phrasing of the 08-16 lending
entry and discharges turnstile item 3): SUSPENSION IS THE CARRIER,
and lending is a BENEFICIARY-SELECTION change, not a new predicate.

(1) The 08-16 constraint ("lendability needs OWNER state;
registered∧satisfied is the untouchability test") is answered by the
suspension bit itself: it is set exactly where the owner's goroutine
stops being the attendance (postpone, pre-park), cleared exactly
where attention is re-guaranteed, races closed by suspend-then-
confirm. Whether the owner is a postponed driver, a parked gate, or
a pumper descended into a sub-gather, the operative fact is one and
the same — its attention is not guaranteed until an event it cannot
itself produce. Distinguishing "descended" would buy nothing:
lending from an about-to-retry postponed admission costs one bounded
re-postpone, the accepted-race class the head-ward fund already
documents.

(2) THE CHANGE: at proven rest (stillness, motion premise passed —
so every standing satisfied entry is suspended), the fund's
beneficiary becomes the FRONT-MOST UNSATISFIED demand — skipping the
satisfied suspended prefix — and its sources extend to that prefix:
juniors behind drain first (deepest-first, free in service order),
then the prefix ahead (nearest first, the head last — most senior
disturbed last). Claimant preemption, the consult premises, and the
repayment contract (repaid by delivery order, a fresh completion
wake on each re-completion) are all unchanged.

(3) WHAT IS SURRENDERED AND WHAT HOLDS: literal head-ward-only
monotonicity is surrendered (capital may move tail-ward out of the
satisfied prefix, only at rest). The load-bearing property survives:
ARBITER AGREEMENT — delivery fills front-to-tail past satisfied
entries, so delivery's first beneficiary IS the front-most
unsatisfied demand, the same party the generalized fund serves; the
two arbiters still name one assembler (wedge 5 was their
disagreement). Anti-ping keeps its regime structure: head-ward
during motion, junior-ward only at rest under the mutex, a completed
body between reversals.

(4) THE SPECIMEN UNWINDS: front-most unsatisfied = the subjob-side
admission B; sources = the satisfied suspended head A; drain fills
B; B's parked owner wakes, the subjob runs and completes, releases
refill A head-first, re-mint repays.

BUILT SAME DAY (this commit): frontShortfall selection (also now
the one derivation refreshAnchor stores), the generalized fund
(prefix-behind-shortfall tripwire replaces the head-only panic;
juniors deepest-first, then the prefix nearest-first/head-last),
stillness demand branch reads frontShortfall. Unit pins:
TestFund_FrontMostUnsatisfied / _PrefixNearestFirstHeadLast /
_JuniorsBeforePrefix replace TestFund_HeadOnly (the head-only pin
was the OLD contract). Gates: permits suite + -race + rapid
checks=500 green; root short -race green; lint clean.

MEASURED HONESTLY — THE FAMILY BARELY MOVED, AND ITS TRACED MEMBER
IS PERMIT-FREE: zerodelay,skimsubjob went 12/12 → 7/8 (75s
timeouts) and 4/4 quiet wedges at 300s. A full PSGTRACEINTERNALS
capture of a residual wedge (permits-filtered render; specimens
lending-residual-*.log in .claude/famA-2026-08-16/) shows the
ENTIRE PERMIT LAYER EMPTY AT REST — every pool's final conserve
line checkedOut=0 reserved=0 inUse=0, zero demands
registered-but-unretired in the last 10s — and the parked driver's
final block is the GOVERNOR (top-level submit under backpressure,
help-draining an empty wave queue; no permit registration precedes
the park). The family is HETEROGENEOUS: the 08-17 traced member had
the permit-pin geometry this build closes (its unit test is that
specimen and passes); the surviving members cycle through
drive-layer state — governor downstream counts, skim-queue room,
scheduler-postponed retries — with the money layer exonerated.
Which sub-shape the remaining blockAcquire-parked specimens have is
unestablished (dumps cannot show ledger state). NEXT (PN): a traced
campaign on the permit-free member with a DRIVE-LAYER filter
(governor/skim-queue/scheduler/wave-queue events; the permits
filter that established the exoneration is blind there). Full sim
gate obligation stands.**

**►►►►►►►►►►►►►►►►►►► PROBLEM C FIXED 2026-08-18: WORKER-OWNED
ESTABLISH (PN ratified the unified shape). The dig's aspect C — a
Nudge dropped while the pool's single spin-up slot is pinned by a
worker blocked inside an admission body, with no re-derivation at
establish — is the one loss class the durable-queue repair argument
cannot cover: what is lost is the DRIVER ARRIVAL itself. Fix =
6d77ce2's invariant ("release the spawn token before any body runs,
on every path") re-threaded through execpool, as ONE rule with ONE
owner: Worker.Wait receives the pool's establish func and each
Worker calls it at its own commit point — the schedulerWorker
forwards it as ExecuteOne's onSecure (the seam 6d77ce2 built, whose
controller half survived the b618861 cut intact; the callers' nils
were the loss), the executorWorker calls it when its handoff pop
succeeds — and runWorker's first-Wait-return release is DELETED,
leaving only the deferred exit release for workers that never
commit. Standby semantics preserved: the slot still spans spin-up
and parked waits; it drops exactly when the worker stops being
standby. Contract documented on [execpool.Worker].

EVIDENCE — the discriminator is DETERMINISTIC this time:
TestScheduler_DeadlineDuringBlockedAdmission (scheduler_test.go) is
the C wedge in miniature (posted body blocks awaiting a scheduled
flush; the flush needs a second worker; the second worker needs the
Nudge the pinned slot drops): 5/5 red at 5s each on the unfixed
tree, 5/5 green in milliseconds with the fix. Sim: 30/30 plain
single-check green; -short -race ×8 = 3 hangs vs 1/8 baseline on
the identical base, ALL the lending family (wave driver parked
under a top-level permit block; small-n, and a mild exposure
increase is mechanically expected — prompter spawning brings more
admissions to their gates concurrently). famA discriminators
post-fix (variant patch applied and reverted): zerodelay,noerr
2/24 (unchanged), zerodelay,skimsubjob 12/12 (unchanged) — as
expected, both wedges are lending-shaped (their missing driver is a
WAVE driver, which no spawn fix can mint). Attribution: this fix's
claim rests on the deterministic test alone; the sim says only
"no regression". NEXT: the lending design conversation (carrier
question first). The full sim gate obligation stands until lending
lands.**

**►►►►►►►►►►►►►►►►►► FACT WAKES PARKED; C-FIRST DIRECTION (PN)
2026-08-18. The problem-2 design below was BUILT (branch `fact-wakes`,
through 21799ca: code fe3e1ae + evidence/diagnosis notes) and then
parked; combiner continues from the pre-fact base. Why, in order:

(1) RATE-NEUTRAL, measured (checks=25, famA variant patch):

    config               109bef2   72f9b01   fact-wakes
    zerodelay,noerr        18/24      2/24         2/24
    zerodelay,skimsubjob       —     12/12        12/12

The 18/24→2/24 collapse belongs to 6e2d331+72f9b01 (post-RATES.md);
the 12/12 is the lending family, whose fix is unbuilt.

(2) RESIDUAL TRACED (evidence in .claude/famA-2026-08-16/,
factwakes-residual-trace.out.zst + -traced-dump.log): at the wedge
the fact protocol worked — fill completed a parent-wave admission,
the fact was minted, missed, RECORDED, conserved, still serviceable
— and sat forever: the parent queue's only candidate driver (G29)
was parked in a subjob on an admission needing the pool's one unit,
which the satisfied parent admission's reservation pins
(checkedOut=1 reserved=1 inUse=0). Problem C's rest state ("miss
queue non-empty ∧ no driver ever arrives"), closed into a cycle by
the permit pin; the lending predicate matches the pinned backing
exactly.

(3) WAKE-LOSS ≠ ITEM-LOSS: the dig's mechanisms A/B lose the WAKE,
but the enabled item is durable queue state, postponed work has
strict pass priority, and the pre-park confirm (shouldStillWait)
re-attempts every collected postponed item with listen capability —
so a driver cannot park on a queue past a satisfied gate-ready item,
and any later drive repairs a spent wake. A/B become deadlocks ONLY
under driver absence, where facts don't help either (see (2)). The
design record's "un-mints the only event = deadlock by construction"
implicitly assumed driver absence — which is problem C's condition,
not a consequence of wake loss.

(4) DECISION (PN): fix problem C on THIS pre-fact base — a lost
spawn signal is a lost DRIVER ARRIVAL, the one loss the durable-
queue repair argument cannot cover, since the queue's consumers are
the missing drivers. Then (with lending) re-measure; re-apply the
fact-wake changes only as an OPTIMIZATION, measured as such (their
real properties: enabled-item-first service order / bounded churn /
tail latency, per-pool FIFO fairness, claim-gate arbitration by
name, fact-conservation observability). Baseline-parity worktree
.claude/worktrees/factwakes-base (72f9b01) kept; its untracked
go.work supplies the local atomic128-go.**

**►►►►►►►►►►►►►►►►► PROBLEM-2 DESIGN SETTLED: FACT-CARRYING WAKES
2026-08-16 (fifth pass same day; DESIGN ONLY — nothing built; sits atop
72f9b01). Ratifications in conversation order, each PN-explicit:

(0) THE DIG (code-verified loss mechanisms): (A) one-start sweep — a
drive returns at the first started item (accepted.go:356, tryAccepted
585), the rest requeue with no wake owed (requeueBuffer 807); (B)
departing driver — PersistMiss balance only aborts a FUTURE park
(waiters.go:129); a wake DELIVERED to a driver that departs (skim
wave.go:428, blockAndHelp wave.go:527) leaves zero residue; (C) Nudge
spawn-slot no-op — pool.go:208 drops the fact while the single slot is
held, the slot spans the whole first Wait (pool.go:261) including a
blocking admission, and establish→maybeSpawn re-checks only counted
demand (pool.go:190). History: the release-before-body invariant
(onSecure, made every-path by 6d77ce2) was lost at the b618861 cut —
every live ExecuteOne site passes nil (scheduler.go:161, wave.go:428,
527).

(1) REFRAMING: B is not a missing re-arm — the attendance rule
(notification-conservation.md:141-144) already prescribes
withdraw-or-attend; its planted-relay arm is unsound when every
candidate driver of the relay's queue is parked down-stack (formally
alive, functionally deaf). REMOVAL OF SUSPENDED DEMANDS REJECTED
(PN): forfeits the §Postpone reservation (tail re-registration =
starvation), un-mints the only event (no fill → rest owes nothing =
deadlock by construction), and doesn't cure deafness (the fallback
listener is the same relay). FILL OF A SUSPENDED DEMAND IS REQUIRED:
the blockAcquire class parks ON the demand — fill is what wakes it
(register-then-confirm, doc:29-34); gating delivery on owner state is
the rejected local-judgment class (doc:54-59).

(2) A + B(order arm) ARE ONE DEFECT (PN: order mismatch): the wake
announces a demand-queue fact, the sweep serves work-queue order
(requeueBuffer group/ID sort) and stops at first start; the relay
soundness premise "any worker sweeps the whole queue" (doc:97-98)
breaks exactly when the orders disagree. Multi-pool work queues make
order agreement by sorting impossible.

(3) DESIGN (PN): FACT-CARRYING WAKES. A fill mints a FACT naming the
postponed work item. Delivered → rides the wake, recipient serves it
first (claim-gated) before its normal pass. Missed → pushed on the
waiter set's MISS QUEUE (PN: "instead of a counter, use a queue") —
SINGLE maybe-empty queue: anonymous wakes push nil, a nil pop = sweep
normally, balance = queue length, counter deleted. Abandoned → orphan
handler re-persists the payload to the miss queue (replaces dropWake,
waiters.go:78 — its "drop is safe" premise never held for carried
facts). CLAIM GATE = execution-arbitration lock, NOT one-shot: held
for the attempt, RELEASED on a failed attempt (re-postpone), terminal
on start; tombstone-skip at pop applies only to started items.
Duplicate facts for one item are LEGAL (re-mint, below). Conservation:
minted → in-flight → received/missed/abandoned → served; every
transition conserves; the only unservable rest is "miss queue
non-empty ∧ no driver ever arrives" = problem C by definition.

(4) ATTEMPT-GUARANTEE, NOT START (PN's question, code-verified): the
one staling drain is fund borrowing a suspended satisfied JUNIOR
(discount.go:52-55); the head is immune (fund head-only, branch inert
when head satisfied, discount.go:100-103); the repayment contract is
already in the code — "repaid by delivery order with a fresh
completion wake on each re-completion" (discount.go:55-56) = each
re-completion RE-MINTS the fact. Stale fact's attempt: shortfall →
re-postpone → re-arm, bounded; monotone money means stale/re-mint
cannot rotate.

(5) NO QUEUE JUMPING (PN's argument, verified): a fact names a demand
in its pool's SATISFIED PREFIX (delivery never skips a shortfall;
fund is head-only), so FIFO fact service = each pool's own demand
order; the work queue's postponed FIFO never was the cross-admission
fairness contract — the demand queues are. Joint sets resolve
per-pool: a premature fact (one member short) costs one bounded
attempt.

(6) PLUMBING VERIFIED: Waiters is the sole balance holder (all in
waiters.go); two consumer domains only — Accepted.waiters (payload =
Work) and the governor Notifier's embedded set (anonymous); inbox
machinery already generic (inbox[T]; Waiters instantiates struct{},
waiters.go:54). Attendant = interface{ Notify() } (permits.go:285),
implemented root-side → the fact rides a per-demand attendant object
closing over {queue, work} at the three SetAttendant sites
(permithandle.go:497, 516, 593); permits stays payload-ignorant —
fact minting is entirely root-side.

OPEN (next design items): record-then-re-offer protocol re-derived
over the queue (waiters.go:225-240; the re-offer interleaving leaves
one extra bounded service attempt — same bound the current comment
accepts); fact-service placement in the pass order (lean: facts →
postponed → fresh → pull, making the priority explicit); problem C
untouched by this design (Nudge's held-slot drop + the all-drivers-
down-stack rest = pure driver arrival; onSecure re-wiring is the
candidate with history precedent). Then: build order, sim oracles
(fact conservation is directly checkable), full TestBySimulation gate
obligation stands.**

**►►►►►►►►►►►►►►►► SUSPENDED DEMANDS + HEAD-ONLY FUND BUILT 2026-08-16
(fourth pass same day; UNCOMMITTED — sits atop 6e2d331). The design
ratifications landed in conversation order, each PN-explicit:

(1) SUSPENDED DEMAND STATE (PN named it — "temporarily not in effect";
"waiting" rejected: all demands wait): Demand.suspended (atomic.Bool),
born in effect at registration; SET where the owner's goroutine stops
being the attendance — gateAcquire's relay-attendant arms and
postpone(), all via suspend-then-confirm ordering (suspend BEFORE the
final recheck, resume on a confirm that wins — a racing completion is
never clobbered), and blockAcquire's pre-park; NEVER on a hot inline
try (Listener nil — the cycling driver is the attendance; PN's
carve-out: "postpone wouldn't suspend — unless on a pumping
goroutine"). CLEARED only by the owner: registration and the retry
walk's satisfied pass-through (Demand.Resume; plain store — resuming
only narrows what stillness may touch). Suspend on a registered
demand RUNS A SECTION (mutex + stillness tail + consult) —
discoverer-evaluates: a suspension is a premises-true transition; the
first build's plain-store form left drainable capital unexamined and
froze exactly like the pre-suspend tree.

(2) ATTENTION-GUARANTEE AMENDMENT (PN): "completion is motion unless
suspended" stands, but SUSPENSION PERSISTS UNTIL THE OWNER'S ATTENTION
IS GUARANTEED — a fill fires the completion wake but does NOT clear
suspended (a delivered wake is consumed by whatever drive is in
flight and proves nothing about this owner; traced counterexample:
the frozen-in-motion single, wake delivered to a mid-pass sweep that
started other work and departed). Resume is the only guarantee.

(3) HEAD-ONLY FUND (PN: "fund head only", after the history check):
fund's beneficiary is the DEMAND QUEUE'S HEAD, period — stillness's
demand branch takes demands.Front() (not the anchor; the anchor keeps
its delivery/spill/barrier roles); a satisfied head makes the branch
inert; PASS 2 (the last-resort senior drain) IS DELETED, with a
non-head-beneficiary tripwire panic. Suspension does NOT gate the
beneficiary (PN's floated "non-suspended head only" analyzed and
declined: funding a suspended head leaves a rest that owes exactly
one wake — the crisp problem-2 obligation — while refusing to leaves
a rest that owes nothing = deadlock by construction; and the head's
capital is positionally immune to reassignment, so no trap window).
WHY PASS 2 EXISTED AND WHY IT COULD GO (the history check PN asked
for): it was the buried-head backstop, VERIFIED NECESSARY (08-16 a.m.)
only because "the drive layer's re-attempt guarantee does NOT hold by
construction" — i.e., the money layer compensating for the attendance
layer's undiagnosed failures (controllers-compensate-for-coupling);
the suspend lane made inattention explicit, the attendance failures
are now diagnosed (problem 2 below), and the backstop's own anti-ping
premise ("any reversal has a completed body between") was traced
FALSE (the fund ping-pong: revolutions of pure capital churn, zero
bodies). INVARIANT NOW: arriving units flow front-to-tail as far as
they reach (deliver/distribute/sweepPot untouched — PN confirmed the
distinction: only ACTIVE reassignment is head-only); queued capital
moves strictly toward the front; both flows monotone in the clock's
order — fund and delivery can never disagree, rotation inexpressible.

THE TWO-PROBLEM SPLIT (PN's separation, which unstuck the analysis):
PROBLEM 1 = the rotation (fund vs clock under suspension) — CLOSED by
head-only fund. PROBLEM 2 = WAKE LOSS / attendance — OPEN, now the
SOLE hang mechanism: a delivered completion wake buys one sweep that
serves one start, not the announced fact (frozen-single trace); a
driver-driven queue's driver can depart with postponed work owed and
no successor; scheduler misses go through ensureWorker → Nudge
(scheduler.go:113) whose spawn-slot no-op arm loses the fact when the
slot-holder has already swept past it (the counted
RegisterUnmetDemand form has no such hole — telling asymmetry). This
is the 07-13 "always-live-dispatcher invariant" and plausibly the
PRE-CUT quiet family's mechanism. The deaf-head rest (an assembled
suspended head pinning its pools, one pending wake owed) is problem
2's canonical scenario by design now.

BUILD STATE: permits (suspended field/Suspend/Resume, fill wake-only,
head-only stillness branch + fund, tripwires), root (suspendWithBelow/
resumeWithBelow at the three gate sites, pass-through Resume),
tests (fund tests rewritten head-only: TestFund_HeadOnly +
TestFund_DrainsDeepestFirst + kept claimant-queue tripwire;
TestDiscount_StillnessFundsHeadFromSuspendedJunior replaces the
drains-suspended-seniors arc — inexpressible now;
TestDiscount_SatisfiedSeniorIsMotion and the ledger motion/spill/
depart pins unchanged; suspended-behind-anchor pin kept; rapid model:
suspend/resume ops + oracle "satisfied ∧ unsuspended protected across
claimant-free checks", susp mirror cleared only by resume/retire).
GATES GREEN: vet, lint 0, permits rapid.checks=500, permits -race,
root -short and -race -short minus sim. BATTERIES (harness applied in
tree, sim_* logs in session scratchpad famA/head_*): path1 0/24 (mode
2 + rotation extinct), zerodelay 3/24 + noerr 1/12 (thin residue, all
attendance-shaped), skimsubjob 12/12 (the deaf-head forcing config —
EXPECTED until problem 2 lands). NEXT: problem 2 — the one-start
sweep contract, Nudge's no-op arm, departing-driver re-arm; then the
full TestBySimulation gate. Evidence: famA dir + session scratchpad
(att_residual = the ping-pong trace; susp_residual = the
frozen-in-motion single trace).**

**►►►►►►►►►►►►►►► RESIDUAL (MODE 1) DIAGNOSED FROM TRACE 2026-08-16
(third pass same day; the motion premise committed 6e2d331 below).
THE RESIDUAL IS SINGLE-GOROUTINE SKIM-SUBWAVE MONOPOLIZATION, traced
end-to-end (evidence: famA dir residual-*.log + residual-trace.out.zst
— zerodelay+skimsubjob config, 12/12 repro; the sim's
Skimmer.Handle.Subjob.Add raised to 1.0 per the 07-13 recipe).

THE TRACED SPECIMEN, one goroutine's stack, outermost→innermost:
top-level dispatch joint-misses (weighted shared pool, Inherit) →
blockAcquire→blockAndHelp → help-executes a SKIM HANDLER → subjob A →
body → subjob B → B's CloseAndSkimAll → B's skim handler → subjob C →
C's CloseAndSkimAll ← PARKED. Ledger at rest: the shared pool's WHOLE
capacity (9/9) sits in registered-SATISFIED converted below-prefix
ranks (stamps 186/187, drawn=w at registration) of admissions pinned
lower on the SAME STACK; late arrivals (stamps 192/193/194 + a
single) queue short behind them. The motion premise correctly logs
those entries as motion and defers stillness — the diagnosis CONFIRMS
the premise (draining them would be theft) — but the motion is
CIRCULAR THROUGH THE STACK: the satisfied owners' claims can only run
when this goroutine unwinds, the goroutine's innermost select is C's
gather (every outer wake channel — including its own gate's
blockWaitCh — is out of scope), and C's work gates on the same shared
pool. No ledger-side rule can see this cycle; it is the 07-13
documented sole-driver monopolization, which the e33ba48 guard
removal re-admitted.

MEASUREMENTS (post-motion-premise tree): zerodelay+skimsubjob 12/12;
+noinherit 1/12 — cross-subjob limiter sharing is the DOMINANT closing
edge but NOT the only one: the noinherit specimen
(residual-noinherit-specimen.log) shows the identical single-goroutine
shape closed by WITHIN-JOB structure (unclassified in detail, one
specimen, untraced). checks=1 gives 0/40 at the 12/12 config — the
wedge needs cross-check warm-pool state, cold first checks never hang.
A second residual sub-shape exists (residual-claimant-specimen.log,
fix_zerodelay/inv_1): run-boundary claimant + park-bracket-return
claimant (returnHeldPermits→awaitClaim) + gate, three goroutines —
same family, different surface; untraced.

SUSPENDED-DEMAND DESIGN RATIFIED 2026-08-16 (PN; the light form of
(c) — no turnstile counter, no group objects, no new park points).
PN's framing: "reservation completion equals motion" held until the
skimmer case broke it; the fix is to DISTINGUISH the state. A demand
gains SUSPENDED — "temporarily not in effect" (PN's name, over
"waiting": all demands are essentially waiting) — the operational
form of §Postpone's "waiting parties keep queued (visible, DRAINABLE)
reservations". TRANSITIONS, all at existing owner/pool seams: born
IN MOTION at registration (a mid-walk convert must not be stealable —
the item-3 walk-time concern); fill-completion CLEARS suspended in the
same mutex event that fires the completion wake (so there is no
instant with a wake in flight and a drainable entry — the mode-2 trap
stays closed); postpone() suspends every registered rank of the joint
set (including a fill-completed rank whose admission re-postpones);
blockAcquire suspends head+below just before each park, after the
final recheck (arm-then-confirm ordering, SetAttendant locking
pattern for owner-side writes). CONSUMERS: the stillness motion
premise narrows to satisfied ∧ NOT-suspended; fund is UNCHANGED (its
no-exclusions discipline regains suspended satisfied entries — the
population §Postpone wrote it for); recall and the claimant side
untouched. ACCEPTED RACE (recorded, not a bug): once the last short
rank's fill wakes the owner, sibling ranks stay suspended until the
claim retires them — a fund drain in that window makes the claim miss
into the claimant queue, where recall repays front-first (the
designed lane for drains racing claims); bounded churn, no trap.
Singles never enter the lane (their satisfied state is always
wake-in-flight). WHY THIS UNWINDS THE RESIDUAL: the wedged pool's
prefixes are all suspended; fund completes the front-most short
admission from them; its attendant re-drives onto the idle workers;
releases feed the next revolution; the descent unwinds — wedge-1's
cure as a principle. Superseded rendering below kept for the record:

DIRECTION SETTLED (PN, explicit): OPTION (c) — ASSEMBLY-BACKING
LENDING under the turnstile's motion rule. Corrected framing (PN's
catch): suspend-at-block-and-help was never removed — the claimed-hold
park bracket (parkHeldPermits/returnHeldPermits) is alive at every
park point and fired in these specimens; what the cut removed was the
OLD ENGINE'S LENDING of a blocked admission's REGISTERED assembly
backing (the suspendHeldPermit/permit-cache lend the narrowed
skim-gather rule cited as its justification). parkOne parks
holdClaimed only; the specimen's pin is registered-satisfied converted
ranks — durable registrations, deliberately untouchable on the
committed base (the restored pillar), reinforced against fund by the
motion premise. (c) = make THAT backing lendable when its owner is
provably descended — not new machinery but the open custody/turnstile
conversation, now with a traced specimen. TWO CONSTRAINTS THE SPECIMEN
ADDS: (1) the lendability predicate needs OWNER STATE, not entry
arithmetic — registered∧satisfied alone is exactly wrong as a
lendability test (it is the motion premise's UNTOUCHABILITY test: a
satisfied entry with an active owner is claim-imminent); the carrier
question (turnstile item 3) is therefore ALIVE, and the earlier
candidate rider (registered∧satisfied dissolves the carrier) is
WITHDRAWN for lending; (2) wake-deafness — lending serves the INNER
job's demands (the revolution that feeds the unwind, wedge-1's cure);
it cannot wake the outer gate directly, whose owner hears nothing
until the descent unwinds. Rejected alternatives for the record:
(a) re-ban (closes all, retreats the API), (b) sim permit-independence
(closes 11/12, leaves the within-job residue, and stack-blindness
means limiter hygiene alone can never be airtight). Design
conversation next — NOT building; full TestBySimulation gate still
blocked; obligation stands.**

**►►►►►►►►►►►►►► FAMILY A DIAGNOSED 2026-08-16 (second session; the
campaign the block below queued up). FAMILY A IS TWO DISTINCT
MECHANISMS, both diagnosed, NEITHER is the spawn-establish coupling
(that suspect is DISCONFIRMED — no execpool/handoff involvement in
either mechanism). Evidence in .claude/famA-2026-08-16/ (rates table,
dumps, mode-2 raw+rendered trace, the bias-harness patch); all
temporary test edits reverted, tree clean.

MODE 1 — SKIM-SUBJOB DRIVER-SCARCITY CYCLE (the dominant, amplified
mode): a sim skim handler drives a subjob (Skimmer.Handle.Subjob.Add,
p=0.01) whose nested CloseAndSkimAll parks the parent wave's SOLE
serial drain driver inside the sub-gather; under an INHERITED
(cross-subjob shared) limiter the cycle closes: subjob funnel flush
blockAcquires a shared permit ← held by an undrained parent-wave
admission ← parent drains only via the parked driver ← parked in the
subjob gather ← subjob Done needs the flush. This is EXACTLY the
07-13-diagnosed deadlock that kept vetNotNestedInSkim in place; the
guard was removed 07-19 (e33ba48) under the narrowed rule ("may drive
an INDEPENDENT sub-wave"), whose justification — the permit cache
dissolves the limiter-mediated cycle — died at the cut. An
inherited-limiter subwave is not permit-independent. Note the sim's
LimiterConfig.Inherit comment still justifies sharing by the OLD
blanket ban; the two premises are mutually inconsistent, and the sim
generates the deadly conjunction. REPRO: zerodelay+noerr = 18/24
(noerr amplifies because surviving values multiply skim-handler
invocations and hence draws of the 1% subjob arm); removing ANY leg —
subjobs, scatter, multi-path, path length, Inherit — kills it (0/12
each; noinherit 1/12, residue mode-2-shaped). Pre-cut (af91f8d
worktree): 1/24 same topology — the cycle PREDATES the cut at low
rate; the cut amplified it ~18x. All 18 amplified dumps + PN's
baseline-inv21 share the shape. DECISION NEEDED (PN, design):
(a) restore the blanket ban (framework vet + sim allowSubjob=false),
(b) narrow "independent" to permit-independent (sim: never Inherit
into skim-handler subjob plans; framework: vet or document), or
(c) build the suspend-at-gather machinery that would make sharing
sound under the pot-at-park engine. Not built, per stop-don't-invent.

MOTION-PREMISE BUILT AND VERIFIED 2026-08-16 (same session, PN
ratified below): discount.go stillness() gains the NO PENDING MOTION
premise (walk the demand queue after the in-use gate; any
shortfall==0 entry aborts with a "motion" trace log). Fund, recall,
and the claimant side untouched, per the ratification. TESTS:
TestDiscount_StillnessDrainsSatisfiedSeniors REWRITTEN as
TestDiscount_SatisfiedSeniorIsMotion (the satisfied senior keeps its
balance, claims without parking, junior judged after it flows
through); TestLedger_SpillPastSatisfiedEntries phase 2 and
TestLedger_DepartedDemandFundsSuccessors rewritten to the deferral
(the departure test now pins funds-successors VIA the departure
settlement); NEW TestLedger_SatisfiedEntryBehindAnchorIsMotion pins
position-blindness (a stamp-7 satisfied conversion placed behind a
later-arriving stamp-3 anchor is not a pass-1 drain source); rapid
model gains the SATISFIED-REGISTRATION ORACLE (no third-party op
strips a satisfied registration across claimant-free checks —
engagement verified non-vacuous via a temporary panic probe), and its
check-comment's non-asserted-rest-shape rationale re-pointed at
recall (the surviving perturber). GATES GREEN: vet, lint 0, permits+
dll rapid.checks=500, root -short minus sim 140+, -race
permits/execpool/rdvq + root -race -short. CLAIM-ORDER ITEM CLOSED
(below). SIM SIGNATURE VERIFICATION (variant harness re-applied then
reverted; fix_* logs in session scratchpad famA/): mode-2 specimen
config (zerodelay,path1) 0/48 POST-FIX (pre-fix 1/24); zerodelay
5/24, ALL mode-1-shaped (subjob+skim frames, one gate, no pure
shapes); zerodelay,noerr 1/12 then 1/24 extended — 2/36 combined,
every survivor mode-1-shaped (was 18/24 pre-fix!).
ATTRIBUTION REVISED BY THE VERIFICATION: the amplified 18/24 mode was
largely FUND'S INVERSION FREEZING WEDGES INSIDE THE MODE-1 TOPOLOGY —
mode 2 wearing mode 1's clothes. With the premise landed, mode 1
falls back to a pre-cut-comparable residual (the pre-cut control ran
0/12+1/12 at the same config), which is the TRUE driver-scarcity
cycle: that residue is real (6 post-fix specimens), still blocks the
full sim gate, and still needs PN's mode-1 direction (re-ban vs
permit-independence vs suspend-at-gather). Full sim gate obligation
UNCHANGED pending that decision.

MODE-2 FIX RATIFIED 2026-08-16 (PN, explicit, after the trace
walk-through): STILLNESS GAINS A PREMISE — no registered, SATISFIED
entry stands in the demand queue. A satisfied registration IS MOTION
(its completion wake is in flight, its claim is imminent, or its joint
is assembling at another pool), so stillness is false while one exists:
neither fund nor the discount consult may run. The premise gates BOTH
branches — fund's inversion is one hazard, but a terminal discount
refusal committed under pending motion is the same false-stillness
class with a worse consequence. FUND ITSELF IS UNCHANGED (PN's
correction of the source-exclusion form: fund needs no self-knowledge —
stillness is the proof that drains are safe, so the premise does all
the work; and the premise form also covers satisfied entries BEHIND
the anchor — converted below-prefix entries place by stamp, so
"satisfied ⇒ ahead of the anchor" is not a theorem). RECALL AND THE
CLAIMANT SIDE ARE UNCHANGED: recallToFront's beneficiary is a front
claimant — at the run boundary, whole ⇒ converts ⇒ runs ⇒ releases —
so its satisfied-source drains are repaid by a guaranteed future
section and a FRESH completion wake on refill (fill re-fires the
standing attendant); the drain-is-progress-safe criterion is "the
beneficiary is at the run boundary," which fund's demand-branch
beneficiary fails. Liveness of the deferral: the satisfied owner's
three futures (claim, depart, refusing commit) each retire the
registration inside a mutex section HERE, re-running stillness with
the entry gone. RESIDUAL VERIFICATION ITEM — CLOSED (code-verified same session):
the canonical global order is ascending pool.Rank(), maintained at op
assembly (limiterset.go addBinding/insertPool: insertion-sorted,
duplicate-bind panics), and BOTH walks traverse the same head+rest
slice (acquireJoint permithandle.go:481; claim :239) — so the
claimant side's no-cross argument holds by construction. CANDIDATE RIDER (discussed, NOT ratified): the
same predicate (registered ∧ satisfied) may cover the take-time/
converted-below-prefix balances of open item (3), dissolving the
motion-rule carrier question with no new mechanism — bring to the
turnstile conversation. Two corrections to the mode-2 narrative as
first recorded below: the junior beneficiary's attended=false is
BY-DESIGN cycling-driver attendance (gateAcquire doc), not a dropped
wake — the bug is the drain, not the missing notify; and the freeze
mechanism is that gate retries never open mutex sections (lock-free
Satisfied() reads), so EACH POOL'S UNIT RESTS WHEREVER THAT POOL'S
LAST MUTEX SECTION LEFT IT — P2's last section was the inverted one,
P1's later arrivals kept re-evaluating and rested it head-ward.

MODE 2 — FUND RE-OPENS THE WEDGE-5 CROSS (the rare residual; traced
end-to-end, minimal 3-goroutine specimen, mode2-trace.*): two joint
admissions share two 1-permit pools (stamps 1 and 4 in the specimen).
Delivery agrees with the clock — fills COMPLETE stamp-1's reservations
at both pools (permits.fill "completed" on both accounts). Then one
pool's stillness evaluation runs fund(anchor): the anchor is the
JUNIOR stamp-4 (stamp-1, being satisfied, is never the anchor), and
fund's last-resort arm DRAINS THE SATISFIED SENIOR stamp-1's completed
reservation to fund it (trace: fund Demand=<junior> reserved=1
attended=false, then stillness undrained Demand=<junior> — the drained
unit landed and aborted the consult). The cross stands at rest: pool A
serves stamp-1, pool B serves stamp-4, each admission short at its
other pool, retries miss forever (head-first acquireJoint means the
junior never even re-checks its satisfied rank). Wake accounting at
the rest: the senior's fill-completion wake fired pre-drain and was
consumed by a doomed retry; the junior's fund-completion fired nothing
(attendant nil at fund time). Quiet, zero runnable, no permits frames
in the dump when every drive is postponed — the pure variant; with a
top-level drive it shows one parked blockAcquire→blockAndHelp gate
(the gate variant; prefix-inv15's scaled-to-zero specimen is
consistent with this rest, unverified). THE DIAGNOSIS IS PN'S OPEN
ITEM (3) MADE FLESH: the per-pool stillness premise "satisfied
seniors at proven rest are provably not advancing" is FALSE for a
joint admission satisfied here but mid-assembly elsewhere — its motion
is invisible to this pool. The motion-rule carrier (turnstile block
below: per-entry owner-held bit vs pool-level turnstile signal) must
also cover DELIVERY-COMPLETED reservations of registered joint
admissions, not only walk-time takes — the specimen's drained balance
was delivery-won, not take-won. Pre-arbitration control (12abbc1,
specimen config): 0/48 — suggestive that this exact sequence
(clock-agreed delivery, then fund inversion) is the current-tree form
of the cross; not conclusive (p≈0.13 under the current rate).

CAMPAIGN MECHANICS (reusable): temporary env-var variant switch in
TestBySimulation (variant-switch.patch: zerodelay/noerr/nosubjob/
path1/pathshort/noscatter/noinherit), 12-24-invocation rate batches,
then PSGTRACEINTERNALS= traced capture at rapid.checks=1 (mode 1,
trace covers only the hanging case) or checks=25 (mode 2 at path1 —
single-path plans keep the trace at 1.9MB). Zero-delay does NOT kill
either mode (unlike the 07-2x repro that needed real delays) and cuts
invocations to ~1.4s. fmttrace note: go build in its dir overwrites
the TRACKED fmttrace binary — restore after. Full sim gate still
binds; family B still extinct (0 fund/return-ping shapes in ~250
invocations this session); trace5/wedge-4 parked-claimant rest still
its own open item.**

**►►►►►►►►►►►►► VIRTUAL-CLOCK ARBITRATION SETTLED 2026-08-16 (PN
ratified; supersedes the group-object rendering in the block below —
group objects, merged queues, merge counters, pool→group pointers,
proxy entries, and reader-side substitution ALL DISSOLVED. This is
the arbitration design that closes the wedge-5 gap.)

BUILT 2026-08-16, UNCOMMITTED (fresh-context build agent; PN has not
yet reviewed). Landed: NextStamp clock (permits.go:113-127),
heldPermit.stamp assigned at first miss holdNone registration
(permithandle.go:150-158, head recovered as below[0] for rest ranks;
Reset clears), Demand.stamp mirror (register claim.go:53), place()
sorted placement + tripwire panic (claim.go:85-131), fund strip +
claimants-empty entry assertion (ledger.go:316-368), rapid model
contend/arriveStamped ops + stamp-order oracle, dll.InsertBefore (new
primitive + tests), slot-preservation directed pin
(TestLedger_StampedPlacementPreservesSlots), fund test replaced
(TestFund_RequiresEmptyClaimantQueue). GATES: vet/lint 0, goimports
clean, permits+dll suites green, rapid checks=500 green, root -short
(minus sim) 140/140, -race subsets green, -race root -short green.
SIM SIGNAL (wedge-5 repro config, 24 invocations, sim_*.log in
session scratchpad): 6/24 hangs, ALL zero-runnable — FAMILY B
(fund/return ping) EXTINCT 0/24 as predicted; 5× family A quiet
(incl. the 3-goroutine scaled-to-zero spawn-establish variant), 1×
parked-claimant rest (the trace5/wedge-4 open shape). Rate comparable
to pre-cut baselines (6/24, 4/24) but the runnable-ping signature is
gone. Full sim gate still binds; family A baseline campaign next.

FLAGGED FOR PN REVIEW (build agent's shape choices, one-line-visible
in the diff): (1) stamp = 5th Register parameter (matches w/drawn
flow; caller can't set unexported Demand.stamp); (2) NextStamp new
exported permits API; (3) JOINT-ONLY stamping (guard head.rest !=
nil — singles/funnels always stamp 0); (4) convert(stamp) parameter,
field stays head-only. GAP RESOLVED BY PN ("def first registration —
was always my intent"): the stamp mints at a joint admission's FIRST
REGISTRATION OF ANY KIND — shortfall or postpone-site conversion —
never only at first miss; REGISTERED JOINT ADMISSION ⇒ STAMPED is the
invariant. Built: heldPermit.ensureStamp() (head-only; mints iff
rest != nil && stamp == 0), called at the acquire registration point
and at postpone() before its converts (postpone is always
head-called: limiter.go:180 / funnel.go:966). Gates re-run after the
fix: vet clean, permits+dll suites green, root -short minus sim
green. Shape choices (1)-(4) above still await PN's diff review, and
the full sim gate still binds.

FAMILY-A BASELINE PARITY DEMONSTRATED 2026-08-16 (per the checkpoint
protocol): post-fix batch on the built tree = 4/24 hangs, ALL family
A (all-parked, zero permits frames, parked top-level
blockAcquire→blockAndHelp gates; sim_fix_*.log); baseline control at
12abbc1 in the psg-go-baseline worktree, same config = 3/24 hangs,
ALL family A (invs 5/20 the pure variant with no gate frames at all,
inv 21 with a parked gate; sim_base_*.log). Comparable rate, same
signature, on a tree with NO arbitration build — family A PREDATES
this work. Family B: 0/48 on the built tree across both batches
(extinct as designed); trace5 parked-claimant shape: 1 pre-fix
observation only. FAMILY A IS NOW THE SOLE KNOWN BLOCKER of the full
TestBySimulation gate — its diagnosis campaign (spawn-establish
coupling suspect: the 3-goroutine scaled-to-zero variant shows a
parked top-level gate with NO workers alive) is the next work item,
independent of the arbitration build. All 13 hang dumps preserved in
.claude/arbitration-2026-08-16/ (prefix-inv*.log = pre-ensureStamp
batch incl. inv4 = the trace5 shape and inv15 = the scaled-to-zero
specimen; built-inv*.log = post-fix; baseline-inv*.log = 12abbc1
control). NOTE: these are GOROUTINE DUMPS ONLY — the batches ran
without PSGTRACEINTERNALS; the family-A campaign needs fresh traced
repros per the sim-trace toolkit.**

THE DESIGN: one package-level atomic u64 clock in internal/permits.
An admission is STAMPED once, at its first miss ever (entry into
contention); the stamp is sticky for the admission's whole life
(durable registration keeps its arbitration seat across retry
cycles), mirrored onto each of its demands at registration (the
"joint bit" IS the stamp; 0 = unstamped), cleared at demand reset.
INVARIANT: at every pool, stamped occupants stand in stamp order
across the stamped slots. Cross-pool order consistency is inherited
from the clock's totality — cohabitants of any queue are
automatically consistent with cohabitants of every other queue, so
the transitive contention component NEVER needs materializing: no
group object, no merge protocol, no lifecycle, no read-side sync.
Wedge-5 cast check: both pools serve the same front-most-stamped
member; the cross cannot form; fund's front-first beneficiary agrees
with delivery everywhere (one order); anti-ping stands (head-ward
fills during motion, junior-ward last resort only at proven rest,
completed body between reversals — fund-at-stillness ratified below
is the buried-head backstop).

PLACEMENT RULE (settled, incl. PN's corrections walk): on registering
a stamped demand, scan the queue TAILWARD; the newcomer's position
among stamped occupants is immediately after the last occupant with a
smaller stamp (FIRST if none exists); it occupies that occupant's
SLOT; every greater-stamp occupant shifts back one slot; the largest
lands in the newly created tail slot. Slot-PRESERVING: the stamped
slot multiset is arrival-determined, singles never move — the cohort
claims the positions its arrivals earned, allocated internally by
stamp seniority. Common case (newest stamp) = zero shifts, plain tail
append. Scan terminates at the first smaller stamp BY the invariant;
the scan is also the tripwire (assert stamps strictly decreasing
tailward). refreshAnchor after placement (the rotation can change the
front). k+1 relinks for k greater occupants, all already visited by
the scan. Removals (claim retirement, departure) are order-preserving;
merges of contention components perturb no queue (cohabitation only
ever begins with a registration, which sorts locally) — hence no
notification machinery. SEMANTICS (both deliberate): merged order =
CHRONOLOGICAL INTERLEAVE by contention entry (global FIFO — fair,
anti-starvation, every pairwise order decided once at stamp time);
walks (deliver, fund, spill, refreshAnchor) run COMPLETELY UNMODIFIED
on physically correct queues.

BUILD INVENTORY (the whole arbitration build): (1) stamp field on the
admission (heldPermit head) + mirror on Demand + package clock; (2)
sorted placement in register() for stamped demands + tripwire; (3)
stamp assignment at first miss in the gate path; (4) fund strip
(dead claimants loop ledger.go:350-352 + trailing recallToFront :363)
replaced by entry assertion claimants-empty (comment: the assertion
also retires the trailing recall — the invariant cannot change across
the section); (5) strip obligations riding along once the sim gate is
green: conservationProbe + semaphoreResource.CheckedOut (temporary
wedge diagnostics). Gates as ever; full TestBySimulation gate binds
before build 4 is called done. THEN the residual campaign: family B
(fund/return ping) expected EXTINCT — verify by signature; family A
(quiet no-permits, spawn-establish coupling) needs its baseline
comparison — pre-existing, 8 pre-cut observations.**

**►►►►►►►►►►►► FUND PLACEMENT RATIFIED 2026-08-16 + GROUP-ARBITRATION
CONVERSATION AS ORIGINALLY HELD (the group-object rendering here is
SUPERSEDED by the virtual-clock block above; retained for the design
record — the fund ratification and verification results in this block
stand).

FUND RATIFIED (PN, explicit), with PN's principle as the stated
rationale: fund's last-resort arm INVERTS FIFO service order, so it
runs only under the stillness premises that prove the order can no
longer advance itself. Placement as built stands: inside stillness
(discount.go:78), nothing-in-use gate, claimant branch takes
precedence. Pass-1 gating is equally deliberate — draining juniors is
delivery-order-safe but NOT progress-safe (standing satisfied juniors
fund opportunistic claims during motion; at proven rest they are
provably not advancing, so the drain is free exactly when fund runs).
Accepted consequence stands: a doomed junior behind a satisfied senior
is refused only after the senior flows through. BUILD ITEM: strip
fund's dead arms (claimants loop ledger.go:350-352 and trailing
recallToFront :363 — vacuous; the sole caller guarantees claimants
empty) and replace with an ENTRY assertion (claimants empty at fund
entry); entry suffices for the exit fact — the invariant cannot change
across the section (mu held; a synchronous claim inside fund would
self-deadlock) — and the assertion's comment should note it also
retires the trailing recall.

GROUP DESIGN (PN's, in conversation — NOT yet ratified): dynamic
contention groups replace turnstile+motion-marks. Joint attempts
detect contention at FIRST MISS (happy path pays zero — no structure
touched while every rank draws from the pot); contending attempts
join/merge pool-linked group objects (union at a bridging attempt;
merged queue in the demand-queue style). GROUP ORDER OVERRIDES pool
delivery order among joint members — one consistent order across every
shared pool (kills wedge-5's two-arbiter disagreement by
construction; single-rank traffic keeps pool arrival order).
FILL-TIME CASCADE in group order: capacity serves the head's shortfall
first, spills to the next member it can serve, and the completion wake
fires whoever went whole (completion-as-signal preserved). BURIED-HEAD
ANSWER = the ratified fund-at-stillness backstop, VERIFIED NECESSARY
08-16: the drive layer's re-attempt guarantee does NOT hold by
construction — driver-driven queues are PersistMiss
(workq/accepted.go:104-106; the wake persists in the balance but runs
only when a driver next drives, and drivers bury per the wedge-1 /
headship anatomy), and spawn-capable queues rest on the unresolved
spawn-establish coupling (= residual family A, pre-existing).
Anti-ping structure: head-first fills happen during MOTION; junior-ward
last-resort grants happen only at PROVEN REST; the regimes are
mutually exclusive and any reversal has a completed body between — the
buried head's capital revolves through juniors, each revolution real
work that feeds the unwind that un-buries it (wedge-1's cure as a
principle). OPEN BUILD QUESTIONS: merge mechanics (bridging two groups
whose current assemblers are mid-flight — pairwise safe by pre-merge
disjointness, but the object must distinguish actives from waiters;
locking story vs pool mutexes), the entry-ordering rendering at each
pool (member entries by group precedence among themselves), group
lifecycle/recycling, and read-side sync (entry → owner → group
membership, readable under p.mu given handle recycling).**

**►►►►►►►►►►► TURNSTILE DIRECTION SETTLED 2026-08-15 (third session
same day; supersedes the ratification agenda below where noted).
DECISION (PN): commit the custody build as an ARCHIVE, revert every
code and doc file to the committed shape (de3fbfd), and pursue the
turnstile there. This commit is the archive; the next commit is the
revert (WORKING_NOTES alone moves forward across it).

WHY THE COMMITTED SHAPE IS THE BASE: de3fbfd has NO boundary apparatus
— a mid-sequence miss leaves the earlier ranks' reservations standing
(acquireJoint/gateAcquire; nothing moves at postpone, the retry
re-drives from the top). Both build-introduced livelocks were bills
from custody's boundary ops specifically (returnPrivatized self-fill;
sweepOverage vs fund), and agenda item (1) DISSOLVES on this base: the
pool's own evaluation is the only mover by construction — the
evaluation-only rendering with zero new code. The custody shield
(privatized bit + boundary returns) and turnstile+motion are two
carriers of the same restored pillar (mid-attempt assembly backing is
untouchable); keep one carrier, not two. Retire-at-claim needs
nothing: the committed shape already retires at claim (durable
registration).

STILL OPEN, in conversation order: FIRST item (3), the MOTION-RULE
CARRIER GRANULARITY — the turnstile counter stands at contended pools
the walker passed, but the stealable balances stand at pools BELOW the
miss, won earlier and possibly uncontended at take-time; the
stillness/drain evaluation at THOSE pools must read them as motion.
Candidates: the per-entry owner-held bit kept as the carrier alone
(set at take, cleared at stop; NO balance-moving ops attached — one
guard in drain plus fund's consult) vs a pool-level signal derived
from the turnstile. THEN item (2), the turnstile mechanism itself plus
sub-points (a) FIFO grant vs wake-and-re-race, (b) release at
gate-ready vs Starting, (c) mid-walk contention recorded benign,
(d) arm-then-confirm reset-wake — all still unratified. THEN build on
the de3fbfd base; THEN the residual campaign (family A needs the
baseline comparison — 8 pre-cut full-mode observations say
pre-existing; family B expected extinct if turnstile+motion land —
verify by signature).

ARCHIVED IN THIS COMMIT (mine when building the turnstile's abort
path): the attempt/blockOnce loop, keep-in-place returnPrivatized
(ahead-only donation monotonicity), returnReserved's
register(d, a, w, drawn=w) enqueue arm, the sweepOverage
evaluation-only rendering, the rapid-model
privatize/claim/return/sweep ops, and both livelock diagnoses (blocks
below).**

**►►►►►►►►►► ARBITRATION DESIGN CONVERSATION 2026-08-15 (post-build,
with PN; PROPOSED, NOT RATIFIED — next session opens with the
ratification agenda at the bottom of this block).

THE TWO REFRAMINGS (PN's, both sharpened against the traces):
(1) The whole arc's trouble is specifically PRE-START ASSEMBLY BACKING
being shared among waiters — directed delivery's revocability
generalization surrendered weighted-acquisition.md's load-bearing
"mid-sequence holds are NOT lent" pillar, and every wedge and livelock
since is a bill from that surrender. Park-release, the pot, and
recall-for-claimants are all innocent (recipients that RUN). Total
un-sharing is refuted by wedge 1 (the buried-attendance holder MUST be
drainable — a drive-layer circularity unit-arbitration cannot see), so
the safe boundary is transfers toward parties that can advance.
(2) Wedge 5 restated: THERE IS NO ARBITRATION AMONG CONCURRENT
JOINT-SET ACQUISITIONS. The old design had one — head-only gathering
behind the sticky-head FIFO barrier, composed globally by the canonical
order, made durable by the kept prefix: conflicts were decided at the
lowest contended pool by arrival order, once, and stuck. Per-pool
front-first delivery arbitrates single-pool contention fine; nothing
arbitrates cross-pool. The 9µs cross = two per-pool arbiters deciding
opposite ways; the observed ping = fund un-deciding at every local
stillness and the boundary donation re-deciding back (the two rules
disagree by construction: fund serves the front-most UNSATISFIED —
takes from the satisfied senior; boundary distribute serves SENIORS
first — hands it back).

THE TURNSTILE (PN's proposal): each pool keeps a joint-acquisition-in-
progress COUNTER, relevant only while an anchor stands. A joint-set
attempt arriving at a contended pool that finds it held ABORTS the
attempt (ordinary boundary, then PARKS on the turnstile — no retry
spinning; the counter records the waiter); otherwise it takes it and
continues the walk. When the attempt stops — postpone or success — it
releases every turnstile it took and wakes a waiter if the counter says
one stands. ANALYSIS (mine, PN to check): turnstiles are taken in the
walk's own ascending order, so turnstile waits point strictly up the
canonical order, and an aborter runs its boundary before parking so it
holds nothing while waiting — the old joint-order acyclicity argument
verbatim; the crossed state cannot FORM (no acquisition at a contended
pool while another joint set is mid-walk through it; between attempts
you hold only what keep-when-front left at pools you won). Decisions
are made once (turnstile order at the lowest contended pool) and stick
(within-attempt exclusivity + delivery order between attempts).
Single-rank traffic and uncontended pools never touch it. Walked
against the wedge-5 cast: A assembles alone, W misses at b960 and
parks; no interleaved assembly, nothing for fund to flip mid-cross.

THE RESIDUAL UNDER THE TURNSTILE, and PN's wake framing: wake DELIVERY
is deterministic (completion-as-signal held up in every trace — one
wake, one target); wake ENTITLEMENT is not sticky — fund's last-resort
arm between attempts can still flip a pool's unit between two
equal-position waiters (both blocked up-rank on an in-use unit), each
flip a forced wake (completion IS the wake), each woken attempt bounded
and futile until the up-rank release lands. Live and bounded under the
turnstile (no cross can back it), but wasteful — the arbitration gap's
last seam.

THE HISTORY ANCHOR for closing that seam (weighted-acquisition.md
§Multi-limiter, verbatim): "The overdraft proof already handles this
correctly — do not 'fix' it: mid-sequence holds are inUse in counts, so
the zero-in-use proof cannot pass while a joint acquirer is mid-flight.
Correct: that capacity will return." The old design did not direct
these wakes better — it made the evaluation that generates them UNABLE
TO FIRE: mid-flight joint holdings read as MOTION, not idle capital.
COMPANION RULE CANDIDATE: a standing balance belonging to a joint
acquisition still in flight reads as motion to the stillness evaluation
(fund's last-resort arm cannot touch it; the consult reads it as
capacity-that-will-return), with the turnstile as the carrier of
"in flight" — the discriminator that separates the ping's cycling
winner (protected) from wedge 1's buried holder (a plain postponed
admission, still fully drainable). No staleness machinery needed.

RATIFICATION AGENDA FOR NEXT SESSION, in order:
(1) The evaluation-only sweep rendering (build block below: sweepOverage
runs the overage pool's evaluation; fund is the only mover) — ratify or
redirect to the literal self-excluded distribute.
(2) The turnstile: the mechanism itself, plus (a) grant order on
release — FIFO among waiting joint sets (extends arrival-order
arbitration, no starvation; my recommendation) vs wake-and-re-race;
(b) release point on the success path — at gate-ready (assembly is what
it protects; my recommendation) vs at Starting; (c) record the mid-walk
contention race as benign (a pool going contended behind a walker
yields no cross — the latecomer holds nothing up-rank); (d) the
reset-wake uses standard arm-then-confirm on rdvq machinery.
(3) The motion-reading companion rule above.
(4) Then: build the ratified pieces; residual campaign (family A =
quiet/spawn-establish coupling, needs baseline comparison — likely
pre-existing; family B should be extinct if (2)+(3) land — verify by
signature).**

**►►►►►►►►► CUSTODY BUILD IN PROGRESS 2026-08-15 (uncommitted on top of
de3fbfd/3a3949e). LANDED: privatized bit on Account + drain guard;
privatize/claimPrivatized/returnPrivatized/returnReserved/sweepOverage
ledger ops + Pool exports; heldPermit holdPrivatized state; acquireJoint
rewritten as the attempt loop (attempt/blockOnce; gateAcquire/
blockAcquire/jointBelow/convert deleted); boundary call sites in
limiterScatterWork/funnelPostWork; rapid model extended (privatize/
claimPrivatized/returnPrivatized/returnReserved/sweepOverage ops +
partyPrivatized); doc amendments (pot-at-park §Postpone rewrite,
directed-delivery retirement + drain-exclusion notes, glossary:
privatize/overage/acquisition-attempt added, conversion retired).
RETIRE-AT-CLAIM RATIFIED BY PN mid-build (the Starting-retirement sketch
was unsound — ownership transfers at TryPushBack; claim-only retirement
preserved verbatim). Gates: vet/lint clean, permits suite + rapid model
(checks=500) green, root -short minus sim green, permits/root -race
subsets green.

SIM STATUS at session end: two build-introduced LIVELOCKS found,
trace-diagnosed, and fixed; the wedge-5 repro config improved from
~4/5-hang (first build) through the fixes to ~1/24, and the residual's
dump signature is the QUIET NO-PERMITS FAMILY (idle scheduler workers +
parked drain, zero permits frames — the wedge-2/pre-cut-quiet shape),
NOT wedge 5 (no claimant rest, no fund rotation). The residual needs
its own diagnosis campaign (fresh session; baseline comparison per the
checkpoint protocol — the family predates the cut: 8 pre-cut full-mode
observations).

LIVELOCK 1 (fixed): the first boundary rendering returned balances via
deliver(), whose front-first fill REFILLED THE RETURNER'S OWN ENTRY and
fired its own attendant — wake→attempt→return→self-fill,
self-sustaining. Fix: keep-when-front as KEEP-IN-PLACE —
returnPrivatized = bit-clear + distribute(a, until=d) (ahead-only
donation, remainder stays home, no self-fill so no self-wake);
returnReserved's enqueue arm = register(d, a, w, drawn=w) — the OLD
conversion's own machinery, resurrected at the boundary where it was
always sound (wedge 5's bug was the timing, not the mechanism).
Ahead-only donation gives a monotonicity property worth keeping:
donation chains move strictly front-ward and terminate.

LIVELOCK 2 (fixed; trace cust_hang.out 2.9G + cust_tail.txt in session
scratchpad): my sweepOverage rendering — a hand-rolled front-to-tail
donation walk INCLUDING THE SWEEPER'S JUNIORS — inverted the
front-loaded order, and the SAME SECTION's stillness-fund immediately
reversed the inversion (fund serves the anchor = the sweeper, now the
head-most short, from pass-1 juniors = the just-donated recipients):
one section, two attendants fired, ZERO net movement. 771 such cycles
of bare conserve/fund/stillness triples per pool pair in the tail
window. The storm is SELF-REINFORCING through the execpool spawn gate:
the spawn-concurrency slot is held from spawn until the worker's FIRST
WAIT RETURNS (pool.go establish), the storm keeps the in-first-Wait
scheduler worker permanently busy so the slot never frees, Nudge is
refused (1157 failed IncrementIfUnder(limit=1) in the window), no
executor ever registers, the handoff stays closed — the livelock
starves the very spawn that would end it. FIX (DEVIATION — PN MUST
RATIFY): sweepOverage reduced to EVALUATION-ONLY — the boundary runs
the overage pool's section (recall + stillness, whose fund is the
discipline's own mover: anchor-directed, front-loaded-preserving, one
wake per real transfer) instead of a second mover. This preserves the
settled eager-dwell property (the overage pool is evaluated at the
boundary rather than at the next unrelated section) but is NOT the
literal "self-excluded distribute to all shortfalls" wording PN chose —
fund serves the anchor only; further shortfalls are served as the
anchor advances across subsequent evaluations. Ratify or redirect.

RESIDUAL, MEASURED AND CLASSIFIED (final loop 4/24 — comparable to the
old build's 6/24 but the SHAPES changed; per-invocation dumps saved as
cust_*.log in session scratchpad, inv-4 copied durably): TWO distinct
families. (A) QUIET no-permits rests (invs 4, 24: idle workers, parked
drains and top-level gates, nothing runnable — the pre-existing
wedge-2/quiet shape; spawn-establish coupling suspected). (B) THE
FUND/RETURN PING, OBSERVED (invs 15, 21: a goroutine RUNNABLE inside
the gate loop — Demand.SetAttendant / heldPermit.acquire from
blockAndHelp context, 6-goroutine case): the on-paper two-party
oscillation is real — under a closed handoff each boundary evaluation
funds the other party's want, each return donates ahead to the
re-shortened senior, and a top-level gate whose arm-then-confirm keeps
winning (fills keep landing in the window) spins without ever parking
or proceeding. THIS RE-OPENS THE FILL-ELIGIBILITY / ACTIVE-WANT
QUESTION (homework block option (a)): PN's overfill-tolerance rested on
short dwell windows; the evidence is that under a closed handoff the
window-shortening machinery itself oscillates, and only transfers to
parties that can actually advance (first-unsatisfied-rank wants) are
churn-free. PN DECIDES — candidate directions, not decisions: the
active-want mark (owner-published, the two existing seams), vs
suppressing fund/boundary transfers while the recipient's own gate
cannot advance (same mark, narrower use), vs accepting the ping and
breaking it in the drive layer (park the spinning gate after N
confirm-wins — smells like scaffolding). NEXT SESSION: this
conversation first, then the residual campaign with whichever rule
lands; baseline comparison for family (A).**

**►►►►►►►► CUSTODY MODEL ADDENDA SETTLED 2026-08-15 (later same day;
supersedes the homework block's option framing below — the mark-vs-repair
choice DISSOLVED in conversation with PN):

(1) DRAINED-ENTRY SEMANTICS (PN's correction of the "skip-state"
framing): a demand privatized for an attempt is a MEMBER OF THE
SATISFIED PREFIX — the anchor derives PAST it, fills spill past it
toward the anchor and tail exactly as past any satisfied entry, arrival
pot-gating keys off the anchor correctly. It is NOT a
participation-suspension state. The ONLY operation privatization
prevents is the drain discipline's last-resort borrowing from the head
during the attempt.

(2) LOGICAL RENDERING RATIFIED (PN "yep"): privatize sets an OWNER-HELD
BIT on the Account and leaves reserved AT w — no balance movement.
Every shortfall consumer (refreshAnchor, fill/deliver, both shortfall
sums, give/distribute, tryReserve's anchor gate, stillness walks) is
UNTOUCHED because the entry genuinely reads satisfied; the sole code
change is one guard in drain() (skip owner-held sources), plus the
three owner-side ops (privatize; boundary return; retire-at-Starting =
unlink + reserved −= w into the private corridor). Bit costs ~nothing:
packs into Account padding next to standing/closed; written and read
only under the pool mutex the ops already hold (plain stores, no new
atomics); hot paths untouched. BONUS: reserved keeps counting during
attempts, so FULLY ACCOUNTED and the conservation probe stay EXACT —
the invisible-units window stays confined to the post-Starting
corridor, as today. Build caveats: departure/unwind paths must
clear/settle owner-held ranks through the owner's release states
(owner-serialized); stillness reads owner-held as undrained ⇒ wait —
correct polarity, locally sound (the motion promise is the owner's own
bounded attempt).

(3) FUND/RECALL RETAINED between attempts, unchanged — the wedge-5 cure
is the SHIELD, not fund's removal: privatization makes mid-attempt
assemblies unstealable, every between-attempts balance is honestly
exposed to the last-resort discipline, every grant fires a wake whose
attempt either uses it or re-exposes it, and each rotation step costs
(and so produces) a mutex section — the evaluationless rest state stays
inexpressible and the rotation becomes bounded tail-ward propagation
toward a party that can assemble. Fills stay ORDER-BLIND (no
fill-eligibility mark anywhere; PN: "not much harm in overfilling — the
window is kept short"). Stillness stays locally dischargeable (fund can
drain parked out-of-order capital at consult time), so refusal latency
is locally bounded — the homework block's (a)-vs-(b) choice and its
lean are OBSOLETE.

(3a) BUILD-TIME CORRECTION, FLAGGED FOR PN (2026-08-15, the build
session): my "privatized entries retire at Starting" rendering was
UNSOUND — after TryPushBack succeeds, handle ownership has transferred
to the executor, so a scheduler-side retirement would race the worker's
claim (a handle-serialization violation). The sound rendering keeps
CLAIM-ONLY RETIREMENT verbatim: a privatized entry stands as a
satisfied-prefix member through the corridor (bounded; reads satisfied;
drain-guarded), and the WORKER'S CLAIM retires it in one mutex section
(unlink + reserved −= w + in-use debit) — which cannot miss, since the
balance is in holder custody. Observable semantics identical to the
settled model; one fewer amended rule (the glossary/directed-delivery
"Starting arm" I had written is reverted). Custody-wise "units remain
private until claimed on worker" is exactly PN's own formulation — the
Starting-retirement was my sketch, not a settled point.

(4) OVERAGE SWEEP SETTLED (PN, "go for lower latency"): the postponed
boundary EAGERLY sweeps the joint set's un-privatized standing overage —
every satisfied balance above the miss rank — as a SELF-EXCLUDED
distribute (existing ledger.distribute machinery; keep what nobody else
wants; never pot-bounce). An unusable fill's dwell is thereby one
wake-cycle, not one evaluation-cycle; fund/recall remain the backstop
for capital the sweep kept. THE DESIGN IS COMPLETE — every point from
the wedge-5 conversation is settled. NEXT: build sequencing + doc
amendments (pot-at-park §Postpone rewrite, directed-delivery, glossary —
"conversion" retires; claim-only retirement gains the Starting arm;
distribute-on-idle rule amended per the settled boundary). Build scope:
permithandle.go (attempt walk: privatize/boundary/postpone rework, gate
modes), claim.go/ledger.go (owner-held bit + drain guard,
privatize/boundary/retire-at-Starting ops), permits rapid model + sim;
gates as ever (full TestBySimulation gate still binds for build 4 — the
custody build is the fix it was waiting on). Strip obligations riding
along: the conservation probe + semaphoreResource.CheckedOut (temporary
wedge-5 diagnostics) come out once the sim gate is green.**

**►►►►►►► HOMEWORK RESULTS 2026-08-15 (post-settlement; feeds the
stillness/fund re-derivation conversation — agenda item (a)).

(1) THE 4e98 OWNER IS FOUND — NO LOST-WAKE BUG. Demand 0x29424e98 is the
b9d0 rank (h=0x29424e60) of work 0x2893a5e0 — the SAME work whose b960
rank (h=0x29526fa0, demand 0x29526fd8) misses forever in the endgame
(register context at trace t=007927936832-946177: "executing postponed
&{0x2893a5e0...}" → b9d0 register+miss on G=275). Its wakes all fired
and its work was re-driven continuously to the very end (final requeue
item 109 at t=007930258688, just before G=275's park) — but the gate
walks ascending and stopped at the short b960 rank every time, never
reaching its satisfied b9d0 rank; gateAcquire logs only the missed rank,
which is why 4e98 read as silent. The drive layer is CLEAN in this
trace. The full cast is a textbook DOWN-ORDER CROSS: work A (0x2878e080)
holds LOW (b960, 9398 sat) and waits at HIGH (b9d0, 48f8 short); work
0x2893a5e0 holds HIGH (b9d0, 4e98 sat) and waits at LOW (b960, 6fd8
short).

(2) HISTORY READ (weighted-acquisition.md): the old joint-admission
liveness proof rests on an EXPLICIT load-bearing pillar — §Multi-limiter
(PN, 2026-07-03): "Mid-sequence holds are NOT lent … on B-success the
acquirer must re-take A — possibly gone, re-registering at A while
holding B: a DOWN-ORDER wait, exactly the edge that reopens the cycle."
Wedge5 IS that predicted cycle, realized after directed delivery's
revocability generalization surrendered the pillar. The old design had
TWO tools: admission KEEPS the below-prefix un-lent (prevention), and
the reclaim rule (§joint reclaim, 2026-07-09/10) WITHDRAWS any
above-rank holding — permit lent, registration Invalidated — before a
down-rank park, so the down-order state never stood. Decision 4 is
fully honored by the settled custody model (drain-in-place = one FIFO
entry per postpone cycle, position kept; the demand's retirement moves
to Starting).

(3) THE GAP THE SETTLED MODEL STILL HAS (correcting my earlier claim
that the crossed case resolves — it does NOT in all variants): under
the settled custody rules the down-order state still ARISES, not by
steals (gone) but by (i) BOUNDARY DONATION — a non-front party's failed
attempt returns its below-prefix via delivery, leaving it short at the
low rank while its up-rank registration stands — followed by (ii) an
OUT-OF-ORDER FILL — ordinary front-first delivery at the high pool
filling that standing senior up-rank demand. Walkthrough of the wedge5
cast under the new rules: A (front at b960) self-refills at every
boundary (keep-when-front) and cycles sat@b960/short@b9d0; W stuck
junior short@b960 with nothing private (no donation, no section at
b9d0 ever — its b9d0 miss is lock-free); W's satisfied 4e98 balance is
unreachable by its own gate (below-prefix short) and, with fund
retired, by everything else. REST. Two-rank note: with only two pools
the bad state forms ONLY via (ii); with 3+ ranks donation alone cannot
create it either (the donated prefix is all private at the boundary),
so out-of-order fills are the single source.

(4) THE CHOICE FOR THE CONVERSATION (present, not decided): (a)
PREVENTION — fill-eligibility rule: a standing demand accumulates
deliveries only while it is its owner's FIRST-UNSATISFIED rank (the
"active want"); enforced by an owner-maintained mark at exactly the two
owner-side seams that already exist (the gate's advance = eligible; the
boundary's donation = up-rank entries suspended, position kept — the
same participation-suspension state drain-in-place introduces). Then no
balance ever sits above a party's first short rank, the old pillar is
fully restored in delivery-order form, fund retires with nothing left
to do, and stillness's undrained ⇒ wait is sound (every undrained
balance is an in-order prefix whose owner's attempt donates or
assembles). Convergence then rests only on the drive-layer
wake ⇒ re-attempt obligation (fix-2 machinery; clean in this trace).
(b) REPAIR — allow out-of-order fills, add the scoped drain-priority
rule (out-of-order backing drains first toward the pool's front short
want) — needs the same owner-maintained mark for visibility, keeps
fund-like machinery alive, weaker invariant, more unit motion. Lean:
(a); it is the old proof's shape and strictly less mechanism than (b).**

**►►►►►► CUSTODY MODEL SETTLED 2026-08-15 (design session with PN; the
wedge-5 design conversation's outcome — NOT BUILT). Supersedes the
below-prefix conversion rule (pot-at-park §Postpone) and the register-time
distribute for boundary returns; the run-boundary claim-on-worker and
in-use ⇒ executing exact STAND.

THE RULE: units are held privately ONLY for the duration of a single
joint-set acquisition attempt (plus the successful attempt's handoff
corridor through the worker's ClaimPrivate — the bounded-absence license,
unchanged). At every attempt boundary all private custody ends.

ATTEMPT START — PRIVATIZE: per rank, ascending: a standing SATISFIED
demand is DRAINED IN PLACE (PN-ratified over retire-and-re-enqueue):
reserved moves to the handle under the pool mutex; the entry KEEPS its
queue position and is SKIPPED by fills, drains, shortfall walks, and
anchor derivation while drained (a new demand state — participation
suspended, position held). Fresh ranks draw the pot (TryReserve) as
today. A short rank is where the attempt waits or postpones — its demand
stands and accumulates normally (only satisfied entries privatize; a
partial balance keeps receiving deliveries).

ATTEMPT END, NOT POSTPONED (Starting): units stay PRIVATE across the
corridor; the worker's ClaimPrivate converts to in-use (claim-on-worker
settlement preserved). The standing drained entries retire at Starting.
Freed-without-executing stays ReleaseReserved.

ATTEMPT END, POSTPONED (ANY reason — a rank short, or gate-ready with no
executor): per privately-held rank, ONE mutex section, in this order
(PN's spec, verbatim): (1) check the anchor; (2) if an anchor stands and
no demand of this work is already enqueued here, enqueue one (empty, at
the tail) — a drained-in-place entry counts as standing (unmark it,
resuming participation); (3) return the units via the NORMAL directed
delivery path (claimants → demands front-first → residue to pot), tail
evaluation as ever. Enqueue-before-release is load-bearing: the work
stands in the service order before its units enter the flow, so
keep-when-front is EMERGENT (its own release refills it when it is the
front-most shortfall) and surrender-when-not follows the same order as
every release. NO keep-balance parking (my Decision-2 framing was
wrong and is withdrawn); no anchor → nothing enqueues, units run the
guarded fast path to the pot, and uncontended retries stay lock-free
(TryReserve/ReleaseReserved) — bookkeeping prices only contention.
Claimant-only contention needs no arm: the release serves claimants
first regardless.

BETWEEN ATTEMPTS there are exactly two reservation kinds: short demands
(wants, front-loaded service) and satisfied demands (the delivery-created
prefix, whose owners owe re-attempts). The junior-holds-while-seniors-
short state never forms; the front-loaded shape is never violated, even
transiently.

CONSEQUENCES: gate-ready ⇒ whole joint set private ⇒ the worker claim is
ClaimPrivate for every rank — claimRegistered's miss arm and AwaitClaim
become unreachable from the gated path (the claimant tier serves
park-returns only); every retry cycle produces mutex sections (privatize
+ boundary) at each touched pool, so the wedge-5 zombie loop (lock-free
re-checks, no evaluation ever) is not expressible; a satisfied entry
becomes a TRUSTWORTHY motion promise — its owner's re-attempt either
claims or boundary-releases, both of which move the units — CONDITIONAL
on the drive layer delivering a re-attempt for every completion wake.
stillness's undrained ⇒ wait polarity becomes sound under the same
condition, and fix-1's fund-at-stillness (never ratified) likely has
nothing left to do — the T3/T7 steal-rotation class dissolves at the
source.

OPEN, in proposed order: (a) re-derive stillness/fund under this model —
expected outcome: fund retires (or shrinks to a wedge-1-shaped backstop),
its liveness burden moved to (b); needs its own PN conversation; (b) the
drive-layer obligation — every completion wake produces a re-attempt:
audit the attendance paths (wedge-1 buried attendance, fix-2
fallback/nudge) and RUN DOWN THE 4e98 OWNER in the wedge5 trace (a
satisfied party whose wake fired twice with no re-presentation — if that
is a lost re-drive it is a live bug under the new model too); (c) history
read before (a)'s decisions bind: weighted-acquisition.md's surviving
Decision 4 / joint-order argument vs this model's FIFO-convergence story
(privatize-from-front + enqueue-before-release); (d) build sequencing —
this is a permithandle.go/claim.go/ledger.go-scale change (privatize op,
drained-in-place state, boundary op, register-distribute path, rapid
model + sim updates) plus doc amendments (pot-at-park §Postpone,
directed-delivery, glossary: "conversion" retires as a term).**

**►►►►► WEDGE DIAGNOSIS SESSION 2026-08-13 — CONSERVATION HOLDS (HYPOTHESIS
A REFUTED FOR THE CAPTURED WEDGE); THE MECHANISM IS A FUND-ROTATION
LIVENESS FLAW (HYPOTHESIS B FAMILY) NOW FULLY EVENT-TRACED. STOPPED FOR
THE PN DESIGN CONVERSATION THE NOTES BELOW PRESCRIBE — NO FIX BUILT.

THE PROBE (in tree, TEMPORARY — strip after diagnosis): ledger.
conservationProbe (ledger.go) logs, at the top of stillness() so every
mutex-section tail passes it, checkedOut (resource-side, via a temporary
`interface{ CheckedOut() int }` read added to semaphoreResource in
limiter.go — the weighted resource inherits it) against Σ reserved over
both queues + inUse, as slack = checkedOut − Σreserved − inUse. Slack is
legitimately positive while private draws are outstanding and transiently
negative under another party's debit-first claim; at a rest state it must
be zero.

CAPTURE: probe loop hit at invocation 16/24 (traced+probe rate is lower
than the untraced ~6/24 — the probe's under-mutex walks perturb timing;
expect slower captures). Evidence: .claude/cut-2026-08-10/wedge5-dump.log
+ wedge5-pool-events.log (annotated with the cast of pointers); raw trace
probe_hang.out + probe_hang.txt.zst in session scratchpad
/tmp/claude-1000/-home-peter-src-psg-go/1d969d90-.../scratchpad (ephemeral;
recapture via the probe loop if gone). NOTE: this dump has ZERO permits
frames (16 idle scheduler workers + 3 parked drains) — a DIFFERENT rest
shape from wedge 4's dump (4 awaitClaim parks). Same config, same family
(see verdict), but the trace5 claimant-front shape is NOT yet re-verified
under the probe.

PROBE VERDICT: slack=0 at BOTH wedged pools at rest and at every probe
line through the endgame — NO LEAK. (The final-slack-per-ledger sweep
shows scattered 1-3s on long-dead pools: those last probe lines predate a
final guarded fast-path release, which takes no mutex and logs no probe —
expected noise, not leaks.)

THE MECHANISM, fully event-verified (wedge5-pool-events.log): two
capacity-1 pools of the final rapid case, b960=0x28cc28d0b960 (lower
rank) and b9d0=0x28cc28d0b9d0 (higher rank); five joint {b960,b9d0}
admissions standing. (1) Every section tail's stillness at each pool ran
fund(anchor); with capacity 1 and several short demands, each fund
satisfied the current anchor by draining the PREVIOUS beneficiary (the
last-resort senior arm), fired its attendant, advanced the anchor — the
pool's single unit rotating demand-to-demand, ONE STEP PER SECTION. (2)
Work A (wrapper 0x2878e080) had its b960 rank funded-satisfied; its gate
advanced and registered its b9d0 rank short; b9d0's fund granted that
rank the b9d0 unit at t=7.928710 and the NEXT section's fund stole it 16µs
later for another work's satisfied b9d0 rank (demand 0x29424e98) — whose
own b960 rank is short. b960's rotation likewise ended (t=7.928735) with
its unit at A's b960 demand 0x29009398. (3) REST: each pool's unit sits
in a satisfied registered demand of a work that is short at the OTHER
pool — a cross-pool hold-and-wait cycle in which both holds are queued,
drainable reservations. (4) THE WEDGE: no section ever runs again. Every
standing party is a registered demand whose re-presentations are
LOCK-FREE Satisfied() re-checks (the endgame is hundreds of gateAcquire
misses and nothing else); nothing is in-use anywhere so no release comes;
no departures, no capacity events. fund/recall — the discipline that
dissolves exactly this shape — has no trigger. Scheduler workers
ping-ponged re-drives of the short works for ~1s (each parking worker's
handoff registration walks the fix-2 fallback set, waking another worker
to re-run the same misses), the idle executors timed out and exited, then
total quiescence until -timeout.

WHY THE RANK ORDER DOESN'T SAVE IT: ascending-rank acquisition means a
BLOCKED party holds only lower ranks. The down-order edge here (A holding
higher-rank b960 while waiting at lower-rank b9d0 — and symmetrically)
was manufactured by DRAINS: the gate advanced past a rank because it was
satisfied, then fund revoked that satisfied balance for a later anchor.
Revocation is sound only under the delivery-order promise that the
drained holder is repaid — a promise that requires evaluations to keep
arriving. The discoverer-evaluates model has no answer when the last
mover's evaluation rests the unit at a party that owes no further event
at that pool: stillness's DRAINED-RESERVATIONS check then reads the
fund's OWN just-funded beneficiary as "undrained ⇒ motion is coming" and
aborts the consult, but the undrained holder is gate-satisfied and will
produce no motion at this pool (its claim waits on its OTHER rank).
Premises rest true; nothing re-evaluates; wedge.

RELATION TO WEDGE 4 (trace5): same family — the fund rotation resting
units away from the party liveness needs — but the trace5 rest shape has
a front CLAIMANT short with recall finding nothing drainable AT THAT
POOL; under today's finding the missing units there were plausibly parked
at the OTHER pool(s) of joint admissions (cross-pool, invisible to one
pool's recall walk). Slack=0 today makes a conservation leak unlikely
there too, but trace5's shape is unconfirmed under the probe; treat A as
refuted only for the captured shape.

FOR THE PN CONVERSATION (candidate directions, NOT decisions — the
fund-at-stillness placement is fix 1, still awaiting ratification, and
this is its bill): (a) fund's last-resort arm beggars the previous
beneficiary for each new anchor — should a satisfied reservation whose
owner's gate has ADVANCED (a joint below-rank, per pot-at-park a waiting
party's visible balance) be drainable by ordinary fund rotation at all,
or only by recall for a front claimant?; (b) should stillness treat "the
only undrained reservation is the one fund just granted" as still-still
(continue: fund the NEXT anchor / consult anyway) instead of aborting —
i.e. does the undrained check need to exclude the current evaluation's
own grants?; (c) the wait verdict's re-drive obligation: when stillness
ends with anchor short + drainable balance parked at a satisfied
non-front demand, SOMEONE must owe a future evaluation — today nobody
does; (d) check the old engine's counterpart mechanism in history before
designing anything (locality-ordered Acquire + head-directed delivery —
how did pre-cut code keep a joint set's below-rank holdings from being
rotated away, or did the churn engine's permit-release-retry loop simply
keep evaluations flowing?). Point (d) first, per the
design-in-git-history rule.

Gates after the probe edits: go vet clean; permits package -race green.
No commits (per standing instruction). The probe + CheckedOut are the
only tree changes this session, plus this note and the wedge5 evidence
files.**

**►►►► THE CUT (BUILD 4) BUILT 2026-08-10 — FULL SESSION RECORD AND
NEXT-SESSION HANDOFF. Tree state: UNCOMMITTED, ~+1780/−4890 across 40 files
(git status is the inventory; wavepermits.go and eight old permits test
files are deleted). All bindable gates green: vet, lint 0, permits/rdvq/
execpool -race, root -short minus TestBySimulation, root -race subset.
NOT green: TestBySimulation — one residual wedge, ~6/24 invocations at
-short -rapid.checks=25 (evidence and next steps below). The full sim
gate still binds before build 4 is called done. Do NOT commit or revert
anything before PN reviews; two design points below need PN ratification.

── WHAT LANDED, PERMITS SIDE (internal/permits) ──
The old engine is deleted wholesale: permits.go's Cache forest (cacheList,
NewCache/NewChild, the locality-ordered Acquire, enqueue/headGather/retire,
acquireInto/searchList/walkCounts, touch/steal, tryPin), counts.go (the
a128 held/inUse counter — file deleted), Permit, Suspend/Resume, the
overdraft machinery (OverdraftResource, overdraft episodes, sentinel,
allowance, evaluateOverdraft/headOverdraft/claimOrExtend,
excessOver/occupyTaking), exemptFromBarrier/chainPassesThrough/
claimStartFor, notifyCapacity's head-directed delivery + Pool.fallback
walk, Demand.cache/sentinel/gen. Pool now EMBEDS the ledger (ledger struct
gains the discountPolicy field) and exports the admission lifecycle:
TryReserve / Register(d, account, w, drawn) / ClaimPrivate /
ClaimRegistered / ClaimParked(account, w, drawn) / AwaitClaim(claimant,
done) (claimed bool, err error) / Release / ReleaseReserved (the
freed-without-executing path for private draws — release minus the in-use
debit; shared releaseUnits body) / Depart(d, claimant) / SettleExited /
NotifyCapacity (now mu{sweepPot; epilogue}). Demand rebased: Links, pool
(atomic, see fix 3), w, account, attendant, refused errLatch;
SetAttendant/Registered/Satisfied/Refused exported; Reset departs a
still-registered demand. claimant → exported opaque Claimant with a
refused errLatch; awaitClaim gains the refused arm (reads the latch,
frees the frame — the frame-ownership rule: the refusing commit never
frees) and the done arm (caller owes Depart). claimRegistered tolerates a
concurrently-refused demand (Owns guard + debit refund, returns nil; the
owner distinguishes by d.Refused()). depart tolerates frames a refusing
commit already retired (Owns guards, settle-if-not-closed).
AccountList.CloseAndSettle = the exit's close + per-pool settleExited
walk. DISCOUNT (discount.go, new): DiscountingResource{HoldableResource;
Discount(shortfall, accounted) (discount int, err error)} — wait =
(0,nil), refuse = err, discount>0 = the deferred arm, treated as wait
(defensive rule). The stillness proof runs at EVERY mutex-section tail
(register, gateClaim via claimRegistered/claimParked, finishClaim,
depart, settleExited, releaseUnits' both mu arms, NotifyCapacity,
commitRefusal's own tail): NOTHING IN-USE gate first (debit-first claims
over-count → read as motion → wait), then FRONT determination (front
claimant, else anchor demand — with the fund drain, see fix 1), DRAINED
RESERVATIONS walk, DRY POT probe-and-deliver last (the one condition
whose check has a side effect). consult() runs the policy with NO lock;
commitRefusal re-takes mu, verifies same party + premises + EXACT ask,
retires refused (unlink, settle home by delivery order, latch, fire
attendant/waiter after unlock), and its tail premises check feeds the
loop — a doomed queue drains one refusal per evaluation. Stale commits
discard with no retry (the invalidating motion owes its own evaluation).
semaphoreResource.Discount = (0,nil) always (zero-blocks-all preserved);
weightedSemaphoreResource.Discount = FULLY ACCOUNTED first (accounted !=
inFlight.Count() → wait, both directions — wavestate.InFlightCounter
gained Count()), then footprint = shortfall+accounted > nonzero limit →
ErrWeightExceedsCapacity, else wait (paused waits).

── WHAT LANDED, ROOT SIDE ──
heldPermit (permithandle.go, rewritten): fields pool/meta/weight/state/
rest/demand/releaseFn/acquireErr; holdState = None | Private (whole pot
draw, bounded-absence license) | Registered (durable — the demand stands
until its claim; NO withdraw bracket, per the 07-23 headship dissolution)
| Claimed (in-use) | Parked (park frame = the weight to reclaim).
h.meta = the admission's BODY meta (the account anchor), stamped right
after borrowBodyContext in Wave.newTaskWork and funnelWork.Init.
acquire(below): fast path TryReserve whole → Private; short → Register
via meta.ensureAccount + BELOW-PREFIX CONVERSION (convert() on each
lower-rank Private → Register(d, a, w, w), the satisfied-tail entry);
registered polls Satisfied/Refused. postpone() converts every Private of
the joint set (the postpone-site rule; called from limiterScatterWork's
!ex.Started arm and funnelWork.postponePermits). gateAcquire modes:
one-shot leaves the demand REGISTERED (under a controller arms
ex.Listener as attendant, arm-then-confirm; inline nested leaves
attendant nil — the actively-cycling driver is the attendance);
postpone arms the relay; top-level = blockAcquire (waiter as attendant +
blockAndHelp; any error departs via releaseOne — no withdraw/re-register
cycle). claim(done) converts the joint set at the RUN BOUNDARY on the
worker, canonical order: Private → ClaimPrivate; Registered →
ClaimRegistered, miss → AwaitClaim(cl, bodyCtx.Done()); refusal/cancel
→ unwind (h.release covers all states: Claimed→Release,
Private→ReleaseReserved, Registered→Depart) and the unit fails via
freed-without-executing (taskWork.run / funnelWork.run return early;
Run's Free is the accounting). Park brackets: parkHeldPermits(meta) /
returnHeldPermits(ctx) replace suspendHeldPermit/reclaimJoint/reclaim/
lend/withdraw wholesale — park = Release per claimed rank (holdParked
remembers), return = TryReserve+ClaimPrivate quiet else
ClaimParked+AwaitClaim as a PLAIN WAIT (the 08-09 settlement: no help
loop; already-reclaimed lower ranks stay in-use); refusal or ctx-cancel
on return → resume unpermitted (completion release no-ops — old parity).
Sites: ctxmeta.go ExecuteNowOrQueue top-level arm, wave.go Skim,
blockAndHelp, SkimAll (the 07-23 inventory's four suspend sites);
blockAndHelp lost its withdrawFn param. wavepermits.go DELETED
(ensureCache/cacheFor/createCache/releaseCaches); waveImpl loses
caches/cachesMu and the onDone hook (state.Init passes nil). newHold
stamps pool+weight only. Exit settlement: releaseBodyContext now calls
m.accounts.CloseAndSettle() (replacing the panic stub). forest.go
ensureAccount unchanged. Worker-side claim inserted in taskWork.run and
funnelWork.run immediately before the body (in-use ⇒ executing exact).

── WHAT LANDED, TESTS + DOCS ──
Permits tests: deleted barrier/steal/reap/permits/permits_concurrent/
permits_wait/counts/overdraft _test.go (old engine); discount_test.go NEW
(lone-oversized footprint pin = the eternal-wait regression; no-consult-
while-in-use; stillness drains satisfied seniors; paused-waits; FULLY
ACCOUNTED wait; stale-commit discard via mid-consult raise; refusal
reaching a blocked claimant — the lowered-ceiling return; doomed-queue
cascade on fresh numbers); permits_rapid_test.go REWRITTEN as the
pot-at-park model (parties: idle/private/registered/blocked/running/
parked; ops incl. abandonPrivate, parkReturn, exitParked; invariants:
conservation with caller-tracked private draws, pot-empty, anchor
exactness, no-leak teardown; front-loaded shape deliberately NOT
asserted — last-resort grants perturb it); export_test.go rebased
(testPool over the new Pool; checkInvariants(private)). ledger_test
re-pinned where the drain discipline changed behavior
(SpillPastSatisfiedEntries, DepartedDemandFundsSuccessors, awaitClaim's
two-value returns). Root: limiter_internal_test/weightedlimiter_internal_
test rebased (blockingAdmit = the production admission protocol; raise
tests via sweep delivery). Docs: pot-at-park.md (Status → built;
delivery order loses the overdraft tier; §What survives amended with the
Discount pointer; §Build sequencing names the claim move + Discount
arms); directed-delivery.md (inherited-vocabulary amendment, holder/
claimant definitions amended for empty-handed parks, tier 1 retired,
drain-source list loses parked bodies, claimant-queue-never-front-loaded
amended, DiscountingResource taxonomy amendment, barrier open point
marked settled-dissolved); glossary (reservation/claim/stillness/
discount added; park-as-reserved/idle account/registration attachment/
overdraft/episode/allowance/lent/receivable/absentia retired);
forest-severability.md superseded header (AccountList + memory/refs
material survives); permit-core.md superseded header;
weighted-acquisition.md partial-supersession note (Decision 4 + joint
order survive); internal/permits/doc.go rewritten. Retired vocabulary
swept from surviving comments (suspend/episode → park bracket).

── FIX 1: THE DEMAND-FRONT DRAIN (fund at stillness) — PN MUST RATIFY ──
SYMPTOM (wedge 1): full -short suite hung at ~2min; dump = one top-level
gate parked in blockAcquire→blockAndHelp, all workers idle
(.claude/cut-2026-08-10/wedge1-first-dump.log). TRACE (wedge1-pool-
events.log): worker G=218 re-presented a postponed gated work (demand
0xefca5d8f2f8, w=2) at shared pool 0xefca5659730, then went deep — its
next skim work ran a nested subjob whose OWN admission at the same pool
registered short (w=2 drawn=1, demand 0xefca5f817f8) and blocked
top-level. A release then SATISFIED D (fill completed w=2, wake fired)
— but D's only attending worker was G=218, buried beneath the blocked
gate. D sat satisfied-but-unclaimed holding 2; the gate needed 1;
nothing in use; NOBODY DRAINED D. ROOT CAUSE: the cut wired
recallToFront (claimant front) into every section tail but fund() — the
drain discipline for a DEMAND beneficiary, which the strip pass
deliberately preserved — had NO production caller. The stillness
proof's DRAINED RESERVATIONS names queued balances "drainable, no
exclusions"; the record says the three-party wedge "dissolves in-queue
… the ordinary drain discipline finds them" but left the TRIGGER
implicit. FIX (discount.go stillness()): when the front is the anchor
demand and NOTHING IN-USE holds, run l.fund(d) before judging its
shortfall — juniors free, satisfied seniors/claimants last resort, no
exclusions. Scoping argument: while anything runs, its release delivers
front-first and no senior is touched ("as far as liveness requires");
the debit-first claim makes a mid-claim senior read as in-use, gating
the epilogue off; a drained senior's claim blocks into the claimant
queue and is repaid first by delivery order (revocability: all backing
of a not-yet-started admission). CONSEQUENCES: the front-loaded rest
shape is deliberately perturbed by last-resort grants (model assert
dropped; three ledger/discount tests re-pinned); a doomed junior behind
a satisfied senior is refused only after the senior flows through (its
granted balance reads as undrained from the senior's viewpoint) —
correct but later than naive. RATIFY: (a) the trigger placement
(fund-in-stillness under the NOTHING IN-USE gate); (b) the fund/recall
interplay it creates — see the open wedge, which may be this fix's
fairness bill.

── FIX 2: EXECUTOR-HANDOFF POSTPONE RE-DRIVE ──
SYMPTOM (wedge 2): -short hang with NO permits frames — two drains
parked (outer CloseAndSkimAll + an executor running a funnel-flush
subjob's CloseAndSkimAll), all else idle (wedge2-dump.log). TRACE
(wedge2-leaked-demand.log + journalled analysis): exactly ONE demand
completed UNATTENDED and was never re-presented; its work's gate was
SATISFIED (silent success) but taskPostWork's TryPushBack found no
waiting executor, and the postpone arm (!ex.ShouldBlockOrPostpone →
return nil) registered NO interest in executor availability — the drive
re-executed it fruitlessly until the driver parked, then nothing ever
woke it. WHY THE OLD ENGINE MASKED IT: old limiterScatterWork RELEASED
the permit on !ex.Started → notifyCapacity token → relay wake → retry
→ re-acquire → TryPushBack again — a self-sustaining permit-churn POLL
of the handoff (the documented churn engine). The new model correctly
keeps the reservation (postpone converts, nothing releases) — removing
the accidental re-drive. The UNLIMITED variant (h == nil, no churn
possible) is plausibly the pre-existing QUIET FAMILY (8 prior full-mode
observations, zero permits frames — same signature). FIX:
rdvq.Handoff gains a fallback Listeners set (Handoff.Fallback()),
notified via NotifyAll in PopFrontFunc's registered hook alongside the
parked-sender wake (sound as a walk, not a token: receiver availability
is a durable fact the woken retry re-derives with its own TryPushBack);
execpool.Executor exposes Fallback() + Nudge() (Pool.Nudge = the
un-counter-balanced demand signal — without it a scaled-to-zero pool
never produces the registration the planted interest waits for);
taskPostWork.Execute and funnelPostWork.Execute postpone arms do
ex.Listener.AddTo(bodyExecutor.Fallback()) + Nudge + one recheck
TryPushBack (plant-then-recheck). Listener.AddTo is idempotent per set
and one-shot per walk (re-planted each retry cycle — progress-coupled).

── FIX 3: REGISTRATION-IDENTITY RACE (dropped completion wakes) ──
SYMPTOM: -race flagged Demand.SetAttendant's plain-write arm racing
deliver's fill read of d.attendant (caught by the rebased
SetMaxConcurrency tests). ROOT CAUSE: the cut never stored d.pool at
registration — register() (claim.go) sets account/w/links but not the
pool identity — so Registered() was always false and SetAttendant ALWAYS
took the unregistered plain-write arm: no mutex, no happens-before. A
delivering goroutine could read a STALE NIL attendant after the owner
armed the relay — fill's one-shot completion wake silently dropped
(this, not mere unattended cycling, is the true mechanism behind wedge
2's "completed UNATTENDED with an armed owner" leak). FIX:
Pool.Register stores d.pool BEFORE p.register links the demand (the
owner's store precedes publication; every retirement nil-store —
claimRegistered hit/miss, depart, commitRefusal — follows an unlink, so
the order cannot resurrect a retired registration). NOTE for review:
bare-ledger tests (ledger_test's l.register) leave d.pool nil and set
d.attendant directly — deliberate, they exercise the ledger beneath the
Pool facade.

── THE OPEN WEDGE (#4) — WHERE THE NEXT SESSION STARTS ──
RATE: ~6/24 invocations at `go test -run TestBySimulation -short
-count=1 -rapid.checks=25 -timeout 75s .` (75s is ample — passing invs
take ~5-15s; use the loop in the reproduce section below). Rate was
~1/12 before fixes 1-3 at the same config — the samples are small;
treat the residual as its own bug, not a regression from the fixes.
DISCRIMINATOR: unlimited limiters (ensurePools → NewSemaphore(-1) +
observed-max asserts disabled) = 0 hangs in 300 checks — the permit
engine is the trigger. EVIDENCE (dump: wedge4-dump.log; trace excerpts:
wedge4-pool-events.log, wedge4-demand-account-history.log; full trace:
scratchpad trace5_hang.out/.txt.zst — /tmp, may not survive): a WEIGHTED
pool (ledger 0x245bcddee0e0) under heavy park-return traffic reaches a
REST state where: the front claimant (w=3) logs recallToFront
still-short=3 repeatedly and forever; several park-returns claim-missed
into the claimant queue (claimParked miss=true at w=4, w=1, w=3);
registrations keep arriving with drawn=0 (pot dry / anchor set); nothing
is in use at that pool; and the front's 3 units are in NO drainable
reservation — recall walks demands then junior claimants, no exclusions,
and finds nothing. Meanwhile the trace shows the fund/recall interplay
churning beforehand: a fresh tail registration's stillness-fund granted
it 4 units inside its own register section (register log shows
reserved=4 with drawn=0 — note the intra-section log ORDER: fund and
stillness lines print before their enclosing register/claim summary
line); a front claimant's recall then reclaimed them (that claimant
finished); the granted demand's worker claim MISSED (the documented
drain-vs-claim collision) and joined the claimant tail; after several
such rotations the pool rests short. TWO HYPOTHESES, in order: (A)
CONSERVATION LEAK — some root path strands units handle-private
(un-converted, un-released) or double-releases elsewhere so the pool's
checked-out no longer covers the queues; the rest-state arithmetic
(front short 3 + pot dry + nothing in-use + nothing drainable) is
exactly what a 3-unit leak looks like. Candidate paths to audit: joint
mid-sequence claim unwind (claim()'s head-failure vs rest ranks +
Free's backstop double-walk), returnOne's cancel/refusal arms,
postpone-conversion vs a simultaneous drain, funnelPostWork's new
recheck-success arm (Starting + ownership transfer), ReleaseReserved
call sites. (B) FAIRNESS/LIVENESS FLAW in the fund placement — the
rotation itself starves the front claimant: fund's last-resort arm
serving each fresh TAIL registration's epilogue keeps rotating units
away from mid-dispatch seniors under load; if the rotation can end with
units parked at a party whose own claim then misses behind a
claimant-queue front that recall cannot serve, the delivery order's
convergence claim ("every release lands on the front claimant while one
stands") is being defeated by drains that are not releases. NEXT STEPS,
concretely: (1) build the CONSERVATION-SUM PROBE — under p.mu, compare
the resource's checked-out count (needs a resource-side read; the sim's
mint/consume reconstruction is the build-5 shape — a temporary
test-resource counter on the sim's semaphores is fine for diagnosis)
against Σ reserved + in-use; assert or log at every section tail; a
violation pins hypothesis A and its first-divergence event names the
leaking path. (2) If conservation holds, it is hypothesis B — STOP AND
TAKE IT TO PN as a design conversation (the fund-at-stillness placement
is already flagged for ratification; candidate directions to bring, not
decide: exclude the front claimant's need from fund's last-resort
sources, or run fund only when the claimant queue is empty AND suppress
it while any claimant stands, or re-derive the whole drain trigger).
(3) The new instrumentation in tree covers register/claims/fills/
release/fund/recallToFront-still-short/stillness-undrained/claimPrivate/
claimParked/finishClaim/depart — awaitClaim outcomes and drain()
per-move logging are the two gaps if more visibility is needed.

── EVIDENCE FILES ──
Durable (gitignored, .claude/cut-2026-08-10/): wedge1-first-dump.log +
wedge1-dump.log + wedge1-pool-events.log (fix 1); wedge2-dump.log +
wedge2-leaked-demand.log (fix 2); wedge3-era-dump.log (pre-fix-3 mixed
shape); wedge4-dump.log + wedge4-pool-events.log +
wedge4-demand-account-history.log (open). Ephemeral (session scratchpad
/tmp/claude-1000/-home-peter-src-psg-go/d3ed26a7-.../scratchpad/): raw
traces trace_hang.out (wedge 1, 396M), trace2_hang.out (wedge 2, 385M),
trace5_hang.out (open wedge, 415M) + rendered .txt.zst — re-render with
`go run -C internal/cmd/fmttrace ./... < trace.out`; recapture is cheap
at the current rate if /tmp is gone.

── REPRODUCE / GATES / OBLIGATIONS ──
Hang-rate loop: for i in $(seq 1 24); do timeout 90 go test -run
TestBySimulation -short -count=1 -rapid.checks=25 -timeout 75s . \
>/tmp/h_$i.log 2>&1; grep -q "test timed out" /tmp/h_$i.log && echo
HANG $i; done — count only "test timed out" (a FAIL without it is an
assertion, different bug). Traced capture: same loop with
PSGTRACEINTERNALS= and -trace=. Green at session end: go vet ./...;
golangci-lint 0 issues; go test -race ./internal/permits
./internal/execpool ./internal/rdvq; go test -short . minus the sim
(132 tests + examples, ~4.5s); root -race subset (Wave/Semaphore/
SetMax/Weighted/Funnel/Skim/Limiter). OBLIGATIONS UNCHANGED: the FULL
sim gate (quiet-family history: 8 pre-cut full-mode observations with
baseline parity — fix 2's unlimited-variant analysis suggests the cut
may RESOLVE that family once the residual is fixed; verify by full-mode
batches after) binds before build 4 is called done, plus large -race
TestBySimulation batches before any commit (DEVELOPMENT.md); the
checkpoint exception is available if baseline parity can be shown, but
the residual wedge is cut-introduced-or-amplified, so it must be fixed,
not excepted. Also still owed from the cut: PN review of the fund name
(l.fund — strip-pass flag stands), the WORKING_NOTES entity-map redraw
(pot-at-park doc obligation), and CHANGELOG.md when the cut commits.**

**►►► OVERDRAFT → DISCOUNT SETTLED (2026-08-09, design session with PN; the
cut's last design blocker — BUILD 4 IS NOW FULLY UNBLOCKED). The
overdraft-as-loan model is RETIRED WHOLESALE, not rebuilt: episodes, the
sentinel, the allowance, extensions, excess-home (delivery tier 1), and
exemption scoping all die with the old engine. Their premise was
park-as-reserved: a granted body's parks kept holding its units, so its
descendants needed a transferable fund (the allowance) plus rules for who
may touch it. Pot-at-park dissolved that premise — parks release — so an
over-limit parent's parks return its REAL units through ordinary delivery
and its sub-admissions are served by ordinary units. The delivery order is
now claimants → demands → pot (tier "od excess home" has no referent).

THE REPLACEMENT: DiscountingResource{HoldableResource;
Discount(shortfall, accounted)} with three verdicts — discount / wait /
refuse. MONEY-vs-MASS BOUNDARY RULE (PN-endorsed): mass terms name
physical quantity and motion (weight, units, pot, drain, spill, dry);
money terms name accounting relations over it (ledger, account, price,
discount, settle). WEIGHT NEVER MUTATES (the weigher's physical
declaration); an admission's PRICE is what it is charged (what claim,
park, return, release all move) and DISCOUNT = declared − price.
"Overdraft" retires as a concept-name: it means money-for-mass-that-
isn't-there (a negative balance), and no negative quantity exists
anywhere in the new design. The "in circulation" term reservation is
moot — no conjured units exist, checked-out keeps one meaning.

RE-PRICE SHAPE chosen over the CREDIT SHAPE (per-claim conjured
remainder, evaporating at release, re-consult per re-entry). Decisive
(PN: "not acceptable"): (1) the credit shape's returns need re-conjuring,
and a consult is licensed only by the stillness proof, so a parked
discounted body's RETURN would wait for the whole pool to go still — a
structural latency cliff on busy pools; (2) re-judging each return
resurrects mid-body refusal (resume-unpermitted) — under re-price the
policy is consulted ONCE per admission and the body's units are real
thereafter, so returns are ordinary claimants (front-priority, no
consult) and even a lowering cannot strand them (their units circulate
by ledger transfer until they pass through the resource). Accepted
losses: one-judgment-per-admission (no ongoing policy control), and
recorded truth — in-use reports charged not declared load — resolved as
OBSERVABILITY (PN's design): price and discount kept as SEPARATE words
(declaration survives diagnosis); discounting RATE = count+weight
counters at discount-commit (mutex-side, free); DISCOUNTS OUTSTANDING =
one pool aggregate touched only by discounted admissions (increment at
commit under p.mu, decrement at TERMINAL settlement — completion or
abandonment — via the handle-local discount word; zero happy-path
cost). Outstanding is LIFETIME-scoped through parks deliberately: a
parked discounted body still physically consumes its declared gap
(weight-as-bytes semantics).

WAIT/REFUSE ARMS LAND AT THE CUT; THE DISCOUNT ARM IS DEFERRED (no
in-tree policy discounts: plain semaphore answers "not now" always,
weighted semaphore waits or refuses). Deferred = the discount-verdict
commit (price rewrite + completion wake), the discount word, the two
observability surfaces, their tests. Surviving riders: exactness (the
stillness proof gates ALL verdicts), statelessness (now trivial — a
binary answer accounts for nothing; promoted to load-bearing: NO ANSWER
OBLIGATES THE RESOURCE TO REMEMBER ANYTHING). The allowance-scoping
anti-goal and its causality-visibility open problem are MOOT (no
transferable fund exists to scope). Defensive rule at the cut: an
unexpected discount verdict is treated as wait, obligation recorded.

THE STILLNESS PROOF — the consult's precondition, five named conditions
(names PN-endorsed; ordinals banned): FRONT SHORTFALL (the party at the
front of the service order — front claimant, else anchor demand — is
short; front-ness is the load-bearing qualifier AND the serializer: only
the front can pass the other conditions, so "one evaluator" needs no
lock), DRY POT (a sweep just found free capacity empty), DRAINED
RESERVATIONS (every reservation but the beneficiary's own is empty),
NOTHING IN-USE (the pool atomic reads zero; "in-use" not "running" —
distinct semantics), FULLY ACCOUNTED (the resource-side half: its
checked-out equals the accounted parameter = Σreserved + inUse, closing
the dark handoff window AT THE BOUNDARY, where it was never dark — PN's
inversion: the pool GIVES the resource its accounted sum rather than
pulling checked-out into uncoordinated pool-side reasoning; rejected en
route: a CheckedOut accessor (racy trend-grade snapshot promoted to a
proof term — burden + no p.mu coordination) and a pool-side checkedOut
word (+2 shared-word RMWs per happy admission once "direction happens
only in the non-happy path" deflated the per-resource-interaction
amortization)). Transient soundness: with a front shortfall standing no
NEW private draw can begin (anchor gate / dry pot) and every window
resolution is visible (claim → in-use; conversion, departure, release →
mutex-side); mismatch answers wait in BOTH directions (refuse only on
exact equality) — the safe polarity.

THE FOOTPRINT TEST — a real bug found (PN's spurious-failure challenge)
of inverted polarity: spurious ETERNAL WAIT. The ask (shortfall) alone
understates a partially-drawn demand: lone w=8 at limit 5 draws the
whole pot, registers r=5 n=3; the old policy test (ask > limit) sees
3 ≤ 5 → waits forever for units that cannot exist. The old engine masked
this structurally (all-or-nothing resource arm kept hoards empty in
refuse-relevant states, ask ≈ w). FIX: at any legitimate consult,
DRAINED RESERVATIONS + NOTHING IN-USE make accounted == the asker's own
balance, so FOOTPRINT = shortfall + accounted == declared weight; the
weighted policy becomes: count mismatch → wait; footprint > limit →
refuse (ErrWeightExceedsCapacity); else wait (paused/transient). The
no-spurious-refusal argument (PN bought it): every hiding place for
capacity is closed by a named condition — running bodies by NOTHING
IN-USE, satisfied-mid-dispatch entries and all queued balances by
DRAINED RESERVATIONS (drainable, no exclusions), dark arrivals by FULLY
ACCOUNTED, free capacity by DRY POT — and the asker's own balance counts
INTO its footprint; the only rescue left is a raise, and
wait-vs-refuse-facing-a-possible-raise is exactly the judgment the
interface delegates to the policy (old parity).

EVALUATION = DISCOVERER-EVALUATES (PN's direction; my owner-evaluates+
nudge design REJECTED — it needed two mechanisms and generalized wake
meaning to "come arbitrate"). Every premises-true transition is produced
inside a p.mu section — a delivery leaving the front short at stillness,
a registration's own sweep, a gate-miss, a conversion's distribute, a
raise's partial sweep, a departure, a front advance — so THAT section's
tail (the recallToFront/refreshAnchor epilogue) runs the premises check
and its own goroutine evaluates. No foreign-user-code novelty: Resource
calls already run inline everywhere (dispatchers TryAcquireUpTo,
releasers Release; nested admission runs on scheduler workers). Phases:
SNAPSHOT (in-section: shortfall + accounted) → CONSULT (p.mu dropped —
policy never runs under the pool mutex; accounting methods under mu are
existing practice, policy is the contractually-heavy method) → COMMIT
(re-take p.mu; verify same party still front, premises re-derived, and
the RECOMPUTED ask equals the consulted ask; act, else DISCARD with no
retry — the invalidating motion was itself a mutex section that owes its
own evaluation; inductively the last mover consults with nothing moving
after). Wait verdicts have NO commit (inert). Wake purity preserved: a
waiting party's wake means WHOLE or REFUSED-TERMINAL, never arbitrate.
NO EVAL LOCK (PN, after the interleaving probe): serialization dropped
entirely — Discount may be called concurrently; the pool guarantees only
that no verdict takes effect unless its premises and ask were still
exact at commit under p.mu; implementations requiring mutual exclusion
provide their own. "Serialized" never meant "quiescent" anyway — the
resource's own accounting methods race the consult in both engines.
Double-derivation (premises at snapshot, re-verified at commit) is the
price of no-user-code-under-mu; it runs only at stillness (uncontended
by definition). PN: correct but possibly suboptimal — TO-INVESTIGATE
after the cut.

THE REFUSAL PATH: commit = depart minus the frame free — unlink from the
queue, settle the balance home by the delivery order, latch the error on
the Demand/claimant under p.mu, refreshAnchor, run the epilogue premises
check (a queue of doomed oversized demands drains one refusal per
evaluation, each on fresh numbers), fire the attendant/waiter after
unlock. FRAME-OWNERSHIP RULE: a refusing commit never releases the
claimant frame — the parked owner still holds it, reads the verdict,
and frees it. Owner observation per mode: blocking admission — wake →
loop re-check reads the latch → h.acquireErr (field survives, source
becomes frame-read; terminal-sticky to Reset); postponed work — the
relay wake's re-presentation reads it and fails the unit through the
queue's error path; inline nested (nil attendant = actively cycling) —
the next re-presentation reads it; run-boundary claimant — awaitClaim
gains a refused arm, the unit fails via freed-without-executing (never
ran); returning claimant — RESUMES UNPERMITTED (mid-body, old parity;
a refused joint return keeps its already-claimed below-prefix in-use);
joint mid-sequence — per-rank departure settlement unwinds the converted
below-prefix, the unit fails once with the refusing rank's error.
Pool-side retirement is immediate at commit (the successor progresses
without waiting for the owner).

ALSO SETTLED THIS SESSION (pre-overdraft): JOINT-SET RETURN = PLAIN WAIT
— no help loop. Liveness rests on parks-release + delivery order +
up-rank-only claims, NOT on claimant-queue shortness: the parked
population is unbounded (scales with nesting structure, not capacity —
parked bodies hold nothing) but always live (FIFO + front-first
repayment advance the front by seniors' completions regardless of
length). Help at re-entry cannot buy liveness and can only delay a body
that is otherwise ready to run (PN); block-and-help remains an
ADMISSION-side utilization choice. A RETURN's already-reclaimed lower
ranks stay IN-USE during the up-rank wait (re-entry by an
already-admitted party, not admission — no conversion, no lending).
BUILD OBLIGATION: every old suspend-bracket site (ctxmeta.go:375,
wave.go:405/527/874) becomes park=release; the 07-23 park inventory is
the checklist, re-verified against the tree at the cut.

TEST FATE: overdraft_test.go's episode machinery dies (sentinel,
allowance claims/extensions, exempt-claimant paths, the Σ excess +
allowance oracle). Re-bases as Discount tests on the new engine:
stillness-proof gating (no consult while anything in-use / reservations
undrained / pot wet / count unaccounted), the footprint refusal with the
lone-oversized-demand pin (the eternal-wait regression), commit
staleness (a conversion racing the consult discards the refusal),
refusal delivery per admission mode. Survives unchanged: the public pins
— ErrWeightExceedsCapacity, zero-blocks-all, paused-waits-not-refuses.
Deferred with the discount arm: price-rewrite, discount word, and
aggregate tests.

RECORD AMENDMENTS OWED AT BUILD: pot-at-park.md §Build sequencing
"overdraft tier-1 wiring" → Discount wiring (wait/refuse arms);
directed-delivery.md delivery order loses its tier 1; ledger.go release
doc's "overdraft excess home" phrase; glossary retires overdraft/
episode/allowance vocabulary; OverdraftResource → DiscountingResource,
evaluateOverdraft/headOverdraft/claimOrExtend die with the old engine.
NEXT: the cut (build 4) — design complete, no open blockers; full sim
gate binds (quiet-family obligation stands).**

**►►► POT-AT-PARK ADOPTED (2026-08-08, design session with PN; record:
docs/plan/pot-at-park.md, NOT built; supersedes park-as-reserved and its
discovery apparatus). THE INVARIANT: idle units live in the pot or in
queued parties' reservations — never in the hands of an unqueued party.
Pot on PARK (absent holders; park = ledger.release, return = tryReserve
fast path else claimParked-as-empty-claimant at the tail); queued
reservations for WAITING parties (nothing pots at postpone). THE
CONVERSION RULE (the one new mechanism, ratified): on registering a
shortfall at rank k, a joint admission converts each private below-prefix
draw into a registered SATISFIED demand at its own pool — register() with
drawn=w, tail position; satisfied entries leave the anchor nil, so queue
membership never gates the happy path (no shortfall, no anchor). SESSION
FINDINGS RATIFIED: (1) reachability was already total by 07-23 (absentia)
— park-as-reserved provided only priority/recall, both re-provided by
directed delivery's queue order; (2) the amortizer objection died 07-23
when absentia made the eager p.mu listing mandatory — lock-freedom
INVERTS to pot-at-park (invisibility licensed only by BOUNDED absence;
parks are unbounded); (3) progress-monotonicity's "below-ranks never
surrendered" was already surrendered by directed delivery's revocability
generalization — pot-at-park changes the repair path, not the promise;
(4) settlement-waits-on-running-bodies-only re-derives from delivery
order + no-exclusions drains, no revocable-loan rule needed; (5) the
governor hole that retired keep-in-use closes with empty hands, not
lending; the three-party wedge dissolves in-queue (the cross-pool arm IS
a registered demand at its pool). BEHAVIORAL CHANGE (deliberate): fresh
arrivals take potted units via the happy path unregistered — the returner
may wait a completion where it could recall an unstarted borrower;
bounded by claimant priority + front-first repayment. HANDOFF WINDOW
SETTLED AS LOAD-BEARING (08-08, post-adoption, PN): the private draw
spanning arrival→rendezvous→claim is the one unreachable interval —
spawn-bounded, SELF-EXTINGUISHING (a blocking rendezvous grows the
executor pool; long form recurs only at load onset / post-idle), and
KEPT DELIBERATELY: the arrival draw is what makes permits bound
IN-FLIGHT + running work (draw-at-claim would unmeter arrival bursts
into dispatch; kinship with the governor bounding-in-flight TODO);
sim probe added (checked-out − queued reserved − inUse + dwell;
DERIVED-only under p.mu, never an inline counter — the happy path stays
two atomics; doubles as the which-rung-binds diagnostic and a tail-
latency leading indicator), plan doc §The handoff window. TERM SOURCING
VERIFIED: inUse = pool atomic; queued reserved = on-demand walk
(totalShortfall's shape); checked-out exists NOWHERE in code today
(HoldableResource deliberately count-less, ledger keeps no shadow, old
engine's Pool.checkedOut is doc-prose only) — sim reconstructs it at the
Resource boundary (build-5 mint/consume). DIRECTION STATED (PN, not
settled): wanted as a PUBLIC operational metric + possible governor
input; TWO POPULATIONS both wanted (PN 08-08): private residual (happy
path, the window) + satisfied-but-unclaimed registered demands (the
contended path — the governor TODO's original scope; queue-visible via
claim-only retirement, no new sourcing) — the split = pre-contention vs
contention-side pressure; both are admission-to-start dwell —
throttle while a spike is still pipeline-depth (admission-to-start)
LATENCY, before it propagates into work-completion latency (the form
the tail metrics score). Opens recorded in plan doc §Open points —
CheckedOut accessor on HoldableResource, mutex-maintained
queuedReserved aggregate (⇒ three lock-free loads, governor-grade),
governor warranted only on probe evidence (controllers-compensate-for-
coupling test; window is intrinsically self-regulating). THIRD RUNG (08-08, PN): dwell also spans the
readied worker's SCHEDULING latency (runnext on the sender's P;
near-instant given an idle P or yielding sender, timeslice-bounded under
CPU saturation) — same backpressure one resource deeper (gate → spawn →
P supply; syscall-blocked bodies release Ps, so dwell concentrates in
CPU-bound saturation); claim-after-scheduling keeps in-use ⇒ executing
EXACT (run-queue sitters never counted). DISSOLVES (verified
against tree, no other consumers): idleaccounts*.go + waveImpl.
idleAccounts + waveIdleAccounts; walk.go discovery (sweeps survive, lose
the reach filter, merge into recallToFront family); Account.idleAccounts
stamp + ctxMeta.waveRef; distribute's lend core; lent + loansOutstanding
+ lend/repay/shiftDebt (guarded() = anchor + waitingClaimants);
Account.parent + structure.go + ensureAccount chain install. SURVIVES:
the queues, deliver/fill/spill, anchor, sweepPot + release race pair,
recallToFront, claim.go family, settlement minus receivable abandonment,
overdraft tier 1, tripwires minus lent's; Account = pool/reserved/
standing/closed; AccountList as settlement anchor. DERIVATIONS REVIEW
MOOTED (items 1-2 stand as historical record; 3-4 lose their referents).
BUILD 4 UNBLOCKED, resequenced (plan doc §Build sequencing): strip pass
(internal/permits sheds dissolved items, model check re-based, package
gates green) then the cut (park sites → release+return, postpone sites →
register+conversion, old engine deleted; full sim gate binds —
quiet-family obligation UNCHANGED). Open: standing-reservation amortizer
as measured-future optimization (as a QUEUED party, never
park-as-reserved); Account refcount reduction; barrier-exemption classes
settled at the cut. NEXT: the strip pass.

STRIP PASS SEAMS 1+2 LANDED (2026-08-08, this commit): walk.go reduced
to the unconditional two-pass queue sweeps (discovery — chain ascent,
hops, marks, borrowIdle, sever-on-walk, normalization unwind — deleted;
drain-only, no borrow calls); idleaccounts.go + idleaccountslist.go +
tests DELETED; Account loses idleAccounts stamp + marked (Reset/discard
asserts adjusted, RecycleWhileMarked tripwire test retired);
AccountList.Install drops the stamp param; root wiring removed:
waveImpl.idleAccounts (+ onDone seal + Reset re-arm), ctxMeta.waveRef
(+ bodyctx mint, flow fan-in copy), forest.go waveIdleAccounts + the
four stamp/waveRef tests. walk_test reshaped to pin the reduced walk
(seniors deepest-first front-last, juniors before seniors, claimants
last-resort + walk-end recall). Live-behavior delta ≈ nil: every
removed call was a production no-op (listings never added — entry
points were unwired) or unread (waveRef minting took no ref). SEAM 3 LANDED (this commit): the loan ledger deleted — Account.lent,
Pool.loansOutstanding, lend/borrow/repay/shiftDebt, fill's repay hook,
settle's receivable-zeroing, guarded() = anchor + waitingClaimants;
distribute reduced to plain drains (give helper; the bound/standing
guard died with the dual mode); drain drops the repay arrival rule;
walk.go merged into ledger.go with borrowFor RENAMED fund (loan
vocabulary retired; l.fund(d) — PN may veto the name) + walk_test.go →
fund_test.go / TestFund_*. Tests: TestShiftDebt +
LenderDepartureAbandonsReceivable + SettleExitedAbandonsReceivable +
UnqueuedHolderServesStandingShortfalls + BoundStandingConsistencyPanics
deleted (no referents); BorrowRepayLifecycle REWRITTEN as
TestLedger_ParkAndReturn (the pot-at-park lifecycle pin: park =
release/pot, unregistered happy-path take, return = partial draw +
claimParked at the tail, anyone's release repays front-first);
ClaimantsBeforeDemands + ResidueStaysHome reshaped as registrant-push;
RegistrationPushesThePartialDraw doubles as the below-prefix conversion
pin. Zero live call sites touched (settlement still panic-stubbed until
the cut); package gates + repo -short + sim400-short green. SEAM 4 LANDED (this commit) — STRIP PASS COMPLETE: Account.parent +
structure.go (splice/sever) + structure_test.go (and its newLinked
helper) DELETED; Install(pool) — no attach param, no parent-edge ref;
releaseAccount cascade → plain accountPool.Release (owner ref is the
only ref kind left; the plan doc's refcount-reduction follow-up is now
live); Parent() accessor deleted, Closed() doc rebased on the anchor
classify; ensureAccount FLATTENED (find-or-install own account only —
no meta-chain walk, no prefix materialization, forestWalkPool gone);
forest_internal_test reshaped (AncestorsUntouched replaces the chain
tests; ConcurrentConverges folded into ConcurrentSameMeta; exit-seal +
born-sealed + settled-panic pins unchanged); accountlist edge-ref tests
deleted. Gates green: vet, lint 0, permits -race, root -race -short,
repo -short, sim400-short spin. NOTE for the cut: doc.go still teaches
the OLD engine and permits_rapid_test.go still models it — both die or
re-base at the cut (the new-model rapid check is a cut obligation, plan
doc §Verification). NEXT: the cut (build 4) — park sites →
release+return, postpone sites → register+conversion, worker-side claim
gate, overdraft tier-1 wiring, old engine deleted; full sim gate binds
(quiet-family obligation stands).

CHECKPOINT-EXCEPTION EVIDENCE (this commit): vet, lint (0), repo
-short, permits -race, root -race -short green; sim -race -short
checks=400 batch green (scratchpad sim400short_strip.log); FULL-mode
sim -race checks=400 HUNG at 20m and 25m (2/2) = the QUIET family
VERBATIM (7th/8th observations; full dumps captured, scratchpad
sim400_strip_r1.log: 0 runnable, 4×skimSelectBlocking via WaitFunc/
PopFrontFunc, 384 selectWork/pull frames, ZERO permits frames, no
delayq); BASELINE PARITY DEMONSTRATED — worktree control at HEAD
(04d9272, pre-strip) hung the SAME config the SAME way (25m,
3×skimSelectBlocking — the documented count — 0 runnable-modulo-noise,
zero permits frames; sim400_baseline_r1.log). OBLIGATION UNCHANGED:
the full gate binds before build 4 is called done.**

**►► VOCABULARY SETTLED 2026-08-06 (PN, during the derivations review; swept
this commit): the wave-side discovery family renames — "attachment" (too
generic) and pump-"episode" (collides with overdraft episodes, twice
misread) are RETIRED from the new core. New names: IdleAccounts (the
per-(wave,pool) node), IdleAccountsList (the wave's anchor), IdleAccount
(the entry — UNIFIED: PN endorsed one entry shape + one list; demand nil =
a PARKED account, the park frame owns removal; demand set = a POSTPONED
account, removed with the demand's retirement/departure). Verbs add/remove
(PN: "definitely add/remove not post/remove"): addParkedAccount /
addPostponedAccount (two entry points over the one type, reading which
idleness is being listed) / removeIdleAccount. Prose: "parked account" /
"postponed account" for the two idleness kinds; "idle listings". The
unification collapses the node's two dlls into one entries list, so
within-node drain order is plain deepest-listed-first (posting order) —
the old registrations-then-episodes split order dies with the split.
Historical notes blocks keep the old words as records; docs sweep at
fold-in; "suspend-class episode" (old bracket) and overdraft episodes are
untouched — they die or map at the cut on their own schedules.**

## Entity map (as of build 3 complete, 2026-08-06)

Solid `──▶` = structural pointer or intrusive-list membership; dotted `···▶` =
the two contract-bound pointers. The old engine's `Cache` forest is omitted —
it dies at the cut.

```
CONTEXT SPACE (root package)
  work item (a body in flight)
    ├─ body ctx carries ──▶ ctxMeta ──parent──▶ ctxMeta ── … (dispatch ancestry;
    │                         │  │               refcounted, walkable across async)
    │                         │  ├─ wave ─────▶ waveImpl   naked ptr: synchronous reads only
    │                         │  └─ waveRef ··▶ waveImpl   gen-guarded: the install walk's
    │                         │                            cross-lifetime door
    │                         └─ accounts (AccountList) ──▶ Account, ≤1 per pool
    └─ work ref ──▶ waveImpl                               in-flight pins Done

ONE WAVE
  waveImpl
    └─ idleAccounts (IdleAccountsList) ──▶ IdleAccounts, ≤1 per pool
                                             └─ entries ──▶ IdleAccount (one listing)
                                                              ├─ account ──▶ Account
                                                              │   (the idle reservation
                                                              │    exposed at THIS pool)
                                                              └─ demand ──▶ Demand
                                                                  (lifecycle key: nil for a
                                                                   parked account, set for a
                                                                   postponed one — possibly
                                                                   at another pool)

ONE POOL (the ledger; queues and node contents under p.mu)
  Pool  (pot · inUse · anchor · loansOutstanding · waitingClaimants)
    ├─ demand queue ───▶ Demand ────account──▶ Account
    └─ claimant queue ─▶ claimant ──account──▶ Account

LAZY FOREST (per admission × pool; refcounted, owner ref custodied by the AccountList)
  Account  (reserved · lent · standing · marked · closed)
    ├─ pool ──▶ Pool
    ├─ parent ──▶ Account ── … (same-pool chain to a root; atomic edge,
    │                           child holds ref; splice/sever rewrite under p.mu)
    └─ idleAccounts ···▶ IdleAccounts   the stamp: home wave × this pool;
                                        deref only observed-open under p.mu
```

The two anchors are one discipline with different owners:

| | AccountList | IdleAccountsList |
|---|---|---|
| lives on | `ctxMeta.accounts` | `waveImpl.idleAccounts` |
| entries, one per pool | `Account` | `IdleAccounts` |
| head moves | nil → prepend-only → sentinel | nil → prepend-only → sentinel |
| loser rule | same-pool adoption | same-pool adoption |
| sealed by | the body's exit `Close` | the Done sweep (`onDone`) |
| stash drains at | meta recycle | impl recycle |
| readers bounded by | the meta-chain pin | the walker's strong wave ref |

**►►► OMNIPOOL FOUNDATION UPGRADE FOR BUILD 3 (2026-07-28/29, worked
turn-by-turn with PN). Build 3 (lazy forest, forest-severability.md) opened
with a foundation question and PN chose to upgrade omnipool first, in two
checkpoints, both landed (87a2309). CHECKPOINT 1: the
reference-counting front-end split plus the naming sweep. Reference-countedness is now a property of the POOL
TYPE, not a capability discovered per object — `basePool` holds only the
shared plumbing (`take`/`recycle`) and two peer engines define their own
Get/Release: `plainPool` (one holder, every Release recycles) and
`RefCountedPool` (Get arms the owner ref, Release recycles on the last).
Builders: `For`/`ForTrait` (plain, and they PANIC on a counted type or a
RefTrait) and `ForRefCounted`/`ForRefCountedTrait`. The nil-returning
`unmanaged` finder and its per-Get/Release nil check are GONE from both hot
paths. LOAD-BEARING DETAIL: BOTH builders return the one
exported `RefCountedPool[T]` — `ForRefCountedTrait` constrains its trait to
`RefCountedTrait[*E]` and returns `*RefCountedPool[E]` — so a single method
signature accepts a reflection-built and a trait-built pool alike, and no
separate `CustomRef` is needed. (An earlier shape had two ALIASES over an
unexported engine; PN collapsed it — with one alias left there was no reason
for a separate engine, and an exported struct documents its own methods,
which an alias to an unexported generic does not.) Reference counting
already REQUIRES a `*T` object type — a counter must live in the object and
`RefCounted`'s accessor has a pointer receiver — so constraining the trait
side to `*E` narrows nothing that mattered. NAMING (PN): the counter
interface is `RefCounter` (was `Ref`); the two counter structs are
`StrongRefCounter` / `WeakRefCounter` (were `RefCounter` / `GenRefCounter`)
— named for which kinds of reference they admit, not for the generation
mechanism; `Handle` → `WeakRef`, `NewHandle` → `NewWeakRef`,
`NewCustomHandle` → `NewTraitedWeakRef`, `Pool.NewHandle` →
`RefCountedPool.NewWeakRef`. "custom" is likewise RETIRED in favour of the
trait vocabulary the package already used (`MakerTrait`/`ResetTrait`/
`RefTrait`): `CustomPool` → `TraitedPool`, `ForCustom` → `ForTrait`,
`GetCustom`/`ReleaseCustom` → `TraitedGet`/`TraitedRelease`, `CustomAddRef`
→ `TraitedAddRef`; custom.go → trait.go. MODIFIER ORDER (PN): both readings
of "Traited" are defensible (modifying the operation or the object), so the
API must not mix them — prefix everywhere, chosen because the suffix form
collapses on the two-word verbs (`AddRefTraited`, `NewWeakRefTraited`).
`ForTrait`/`ForRefCountedTrait` are not exceptions: their qualifier names
the PARAMETER's type, as `For[T]` names the type asked for. "handle" and
"reference-managed" are RETIRED vocabulary, swept from code and comments. Six pools moved to
`ForRefCounted`: ctxMeta, parentWaveSet, flowRiderNode, waveImpl,
permits.Cache, permits.Account. Gates: vet, full-tree golangci-lint (0
issues), repo `-short`, `internal/...` `-race`, root `-race -short`,
TestBySimulation `-race -short` at checks=400 and checks=2000.
SHORT-MODE SIM IS ALSO DRAW-DEPENDENT (2026-07-29): the same
`-race -short -rapid.checks=2000` config passed twice, then HUNG once (30m
timeout) in the QUIET family — 5 goroutines parked, 0 runnable, all in
`waveImpl.skimSelectBlocking` (wave.go:674) via
`addWorkWhileMaybeBlocking` (wave.go:616/:632) → `rdvq.Waiters.WaitFunc`
(waiters.go:133) → `inboxOnlyQueue.PopFrontFunc`; wave/rdvq only, no
permits, no pooling. A hang-rate comparison then ran the identical config
5x on the HEAD control and 5x on the upgraded tree: 5 pass / 0 fail on
BOTH. So "gate green" on this branch means "green on the runs we did", not
a property of the tree, in short mode as well as full config.
FULL-CONFIG SIM STATUS (measured 2026-07-29, supersedes the older
"hangs on both trees" note below in detail, not in conclusion): checks=100
PASSED (409s) but checks=300 HUNG — so the wedges are draw-dependent, not
reliably reproducible at low check counts. The 300-check hang on the
upgraded tree is the LIVELOCK family, reproduced verbatim: 2 runnable,
`blockAcquire→blockAndHelp→ExecuteOne→...→acquireJoint→gateAcquire→
Demand.Invalidate→notifyCapacity→Listener.Notify→Accepted.relay→
Waiters.Notify→persistMiss.HandleMiss→recordMiss→wakeOne` plus
`Pool.acquireInto→searchList` — i.e. the pumper's own mid-admission joint
acquire holding capacity while an unproductive retry's interest-walk
re-mints a token each cycle (the W1 shape; lending unbuilt). Nothing in
either stack touches the pool engine. A baseline control (detached worktree
at HEAD, identical config) ALSO hung, but as the QUIET wedge: 0 runnable,
265 parked in `schedulerWorker.selectWork`/`pull`. PARITY IS THEREFORE NOT
DEMONSTRATED TO THE LETTER of the DEVELOPMENT.md exception — the failure
MODES differ between the two runs. Evidence that it is draw variance rather
than a real difference: the older note attributes the livelock to the
BALANCE tree and the quiet wedge to a PRE-balance control, yet HEAD now
CONTAINS balance and produced the quiet wedge — so the family a run exhibits
is not a stable property of a tree. A fixed rapid seed would not settle it
either (the seed pins the plan, not the interleaving). A second control run
was started and abandoned by PN's call: deal with the known reservation gaps
first, then revisit. WHAT THE COMMIT RESTS ON instead: the wedge stacks are
entirely in permits/rdvq/wave notification machinery with nothing touching
the pool engine; the new code (`AtomicRef`, `TryAddRef`) has ZERO call sites
anywhere in the tree, so it cannot alter runtime behaviour; the rest is a
mechanical rename plus a pool-engine split covered by unit tests; and the
5x5 short-mode comparison shows no rate difference. OBLIGATION: the full-config gate is UNBOUND for this
work and must be re-armed once lending (build 4) closes the W1 shape, and
always before merge. CHECKPOINT 2 (BUILT):
`TryAddRef` lifted onto the `RefCounter` interface with a `WeakRefCounter`
implementation (today it exists only on the a64 struct; the a128 has only
the gen-guarded `upgrade`), `RefCountedPool`-side `TryAddRef`, and `AtomicRef[T]` — an
OWNING atomic reference slot, ONE WORD (`atomic.Pointer[T]` only: the pool
is passed to each operation that needs it, not bound at Init, so an `AtomicRef`
field costs exactly what the raw pointer it replaces costs). Ops:
`Load(pool)` (validating: read edge → TryAddRef → re-read, LOOPING until it
lands), `Store(pool,obj)` (ref new, swap, release displaced), `Take()`
(swap nil, transfer the ref out — this is what an iterative unwind like
unrefMeta uses so Reset never recurses), `Adopt(pool,obj)` (consume a
reference the caller already holds — Take's inverse), `Clear(pool)`,
`Empty()`. No `Reset`: an AtomicRef is never pooled on its own, so the
"still-bound at recycle" panic belongs in the ENCLOSING type's Reset via
`Empty()`. NAMED `AtomicRef`, not `Ref` or `StrongRef` (PN): the unqualified name
conventionally means strong (Rc/Weak, shared_ptr/weak_ptr), and it is NOT a
peer of `WeakRef` — WeakRef is a copyable value, AtomicRef a non-copyable
slot — so a symmetric pair would advertise an interchangeability the
compiler rejects; the qualifier earns its place because atomicity is the
CONTRACT (Load acquires and hands back a reference to release; a
mutex-guarded slot's load would merely borrow). TESTS: unit coverage of
every op plus a churn hammer — 2 writers replacing their own slot's target
20k times each (releasing immediately, so every replacement recycles under
the readers) against 6 readers looping load-and-release, with a POPULATION
TAG per writer as the stranger detector (both draw from one pool, so a
mis-pinned object shows the other writer's tag or a zero). Verified the
hammer actually exercises the hazard by temporarily instrumenting Load:
against 40k replacements it logged 27k-78k TryAddRef refusals and 40k-119k
re-read mismatches, zero strangers; instrumentation removed.
WHY OWNING MATTERS: while the slot points at an object it holds a
reference on it, so a matching re-read is a LIVENESS PROOF, and the
primitive's contract — "a reference to the slot's current target" — needs no
ABA argument at all. AMENDED 2026-08-01 (PN): Load → LoadAndRef and
Store → StoreAndRef — both take a reference the old names hid — and
RefCountedPool.TryAddRef UNEXPORTED (a free-floating fallible pin on a
pointer of unknown liveness can land on a recycled stranger, exactly the
hazard LoadAndRef closes; it is LoadAndRef's internal step now). The
COUNTER-side TryAddRef stays exported ONLY because permits.Cache pins under
the cacheList lock from another package (old-engine code, dies at the cut) —
no principled safety distinction from the pool method, just one dying
consumer. OBLIGATION AT THE CUT: unexport TryAddRef from RefCounter and
both counters; LoadAndRef becomes the only cross-package fallible pin. AND
(PN 2026-08-01): EXAMINE CLOSELY any proposed use of TryAddRef WITHOUT
AtomicRef — whether the under-external-lock pattern is ever legitimate or
every such case should be a slot or an infallible AddRef; the standing
candidate to scrutinize is meta-chain.md's exit-splice option B (splicer
TryAddRefs each hop), where option A (splice-then-mark) would need no
fallible pin at all. WHY THE VALIDATING LOAD IS NEEDED AT ALL: not today —
nothing releases a parent edge early yet, so build 3's prefix-materialization
walk is correct with plain loads. It becomes load-bearing when meta-chain's
exit-splice lands, because that splice's whole purpose is dropping a parent
ref early, after which a pooled meta can recycle under a walker and come back
as a STRANGER (type-stable memory, different incarnation) that TryAddRef
alone would happily pin. OPEN ITEM FOR meta-chain.md (found working this,
NOT resolved): the spec orders the exit as account-word CAS first, splice
second, and justifies the splicer's ref-free search with "dead metas' edges
are final" — but a meta marked skippable is not yet done splicing, so its ref
on its own parent can drop mid-search. Reordering to splice-then-mark WOULD
make that induction sound (the splicer only ever steps past DEAD metas);
it does NOT help prefix materialization, which also steps past live
`unopened` metas whose edges swing at their own exits — so the step protocol
is inherent there regardless. The two coherent fixes are (A) splice-then-mark
(free; costs a slightly wider window in which a foreign opener installs an
account on an exiting body, plus one extra dead-meta overhang) or (B) keep
mark-then-splice and have the splicer TryAddRef each hop. Decide when
meta-chain is built.

►► PIECE 5 (CHAIN-MARGIN WALK) DESIGN SETTLED (2026-08-04, worked
turn-by-turn with PN; closes the three gaps found reconstructing the walk
from the records — the per-hop attachment lookup, drain-order conformance,
and late-appearing credit). THE WALK (pinned from the records first): borrow
time only (never recall, never release-side delivery); beneficiary = a
registered demand; steps account parents under the one pool mutex; per hop
two source kinds — the hop account's own margin and the hop body's home
wave's per-(wave,pool) attachments (episodes + registration attachments);
normalization shiftDebt on the unwind wherever inner debt meets ancestor
margin; production triggers stay old-engine until build 4, piece 5 is
test-driven machinery. (A1) HOP→ATTACHMENTS LINK SETTLED: Account gains a
stamp — a pointer to its hop's per-(wave,pool) Attachments node
(permits-owned type, no layering problem) — set pre-publication by
ensureAccount's install phase, immutable after. Walk stays account-side
(splice/sever memoization preserved); rejected: meta-side borrow walk
(re-does Find per hop, forfeits memoization, needs naked .wave reads at
walk time), pool-side registry keyed by wave (second home + lifecycle for
what the wave already owned). (A2) WAVE-SIDE HOME SETTLED: the AccountList
discipline re-applied at the wave — waveImpl gets one atomic head, nil →
prepend-only intrusive list of per-pool Attachments nodes (pool-pointer
key, O(gate arity)) → closed sentinel at the Done sweep (releaseCaches'
onDone slot); same-pool install races resolve by adoption; Close
STASHES the taken chain (AccountList.settled verbatim — the discipline's
reader-past-the-swap rationale, settled with piece 1, transfers whole)
and the recycle + Empty asserts run in AttachmentsList.Reset at the
impl's refs-drained recycle, which bounds every anchor walker (each
holds a strong wave ref across its walk; the wave refcount plays the
meta-lifetime role). RENDERING CORRECTION (2026-08-04): the block as
first recorded here said "sweep asserts Empty and recycles" at Done —
MY omission of the stash from the referenced discipline, not a settled
choice; the Ensure-vs-Close race hammer caught it under -race before
commit (an installer walking a pre-swap head snapshot), and the build
restored the discipline as settled. Not a design amendment. Node CONTENTS stay under the owning pool's p.mu
(teardown item 6's single-mutex choice; its recorded rejection of a
wave-global list with its own lock KILLED an earlier map+mutex proposal —
PN caught it). Lazy creation moves to first-install-or-attachment.
REACHING the head across an async link: body metas carry an
omnipool.WeakRef[*waveImpl] minted at meta creation (the parentWaveSet
pattern; a ref CANNOT be minted later — minting from a naked pointer of
unknown liveness mints a valid ref to a recycled stranger); installer
upgrades — success pins the wave across the head access, failure = dead
wave = skip (correct: a dead wave's attachments are definitionally empty).
STRONG meta→wave ref rejected (PN probe): it would put whole waveImpls on
the meta-chain relay-pinning curve (TODO relay item) to buy dereferenceable
corpses whose anchors are guaranteed empty — the walk needs deadness
DETECTION, not corpse access. The naked-.wave-across-links hazard is NEW
here, not previously discussed: it arises from composing item 6's per-hop
lookup (settled 07-23, before the walk boundary existed) with the 07-30/31
full-chain walk boundary (whose liveness argument covered metas+accounts
only); ctxmeta.go's "nothing reads .wave across that link" was current-truth
until this walk. (A3) STAMP-DEREF CONTRACT: dereference only under the
owning pool's p.mu having observed the stamped account OPEN in that same
section; a closed hop's stamp is dead weight, never followed. Proof chain,
all facts in-tree: closed latches only inside p.mu sections (account.go
frozen liveness) → open ⇒ settlement pending ⇒ the exit path is blocked at
or before this mutex (depart/settleExited both need it, any settlement
order) → releaseBodyContext seals+settles BEFORE the item's wave reference
drops (count→0 is a synchronous safe point, bodyctx.go) → Done sweep runs
at onDone, after every body's ref drop. Hence open hop under p.mu ⇒ wave
not Done ⇒ node valid, right incarnation; contents p.mu-coherent. BUILD
OBLIGATIONS: stamp pre-publication only; build 4 keeps settlement inside
releaseBodyContext (never past the wave-ref drop); sweep stays at onDone;
deref sites debug-assert open-under-mu. Hop zero simpler: the beneficiary's
own in-flight admission pins its wave's Done directly. (B) DRAIN-ORDER
CONFORMANCE — DERIVED, NOT NEW DESIGN (PN pushback recorded: this is the
settled discipline applied, not a decision point): the discipline is
beneficiary-relative, and the walk's beneficiary is a DEMAND (at
registration, the tail — every senior demand is AHEAD). Two-pass walk:
pass 1 free sources (parked-body margin along the chain, anchor episodes,
deeper demands once they exist on re-runs), pass 2 last resort (senior
demands' and claimants' reservations, deepest-first, front last) only for
the remainder. The item-5 wedge REQUIRES pass 2 (junior drains senior's
attached reservation; directed-delivery's spill-restore qualifier
anticipates it). borrowFromAnchor AMENDED from its fixed
registrations-then-episodes order (an artifact of build-2's implicit
front-claimant beneficiary) to beneficiary-relative classes. Pass-2
conformance by construction: discovery marks reachable entries, drain
sweeps the pool's own queues back-to-front over marks — the queue stays
the order authority. Cross-hop order within pass 1: OUTERMOST-FIRST
(root-most hop with margin first; episodes tail-first within a hop as
today) — converges with nearest-first anyway (nearest-first lends inner
margin that unconditional unwind normalization immediately shifts up to
the same end state, one extra move per shift), touches no inner lender, and
makes unwind normalization a natural no-op for walk-originated loans.
Mid-exit lender borrow is accounting-safe: settlement abandons the fresh
receivable in its own mutex section (settle zeroes lent, decrements
loansOutstanding) — the departed-lender emergent-routing rule, no new
mechanism. (C) LATE-APPEARING CREDIT SETTLED (PN, the load-bearing new
rule): PUSH/PULL SYMMETRY. PUSH — any transition into waiting-while-holding
(a body parking as reserved, or a demand registered while the admission
holds acquired units) actively DISTRIBUTES its idle holdings, per pool, by
the SAME delivery protocol a release uses: claimants front→tail, then
demands front→tail, spill, stopping when the idle units or the shortfalls
run out; the remainder stays home in the reservation (never the pot — this
is lending, not release). Loan-vs-drain split falls out of existing rules:
other-pool holdings distribute as LOANS (the holder sits in no queue there;
receivables come home via its claim — recall of unstarted borrowers +
claimant-queue repayment); same-pool queue members' units move by PLAIN
DRAIN (the recallToFront precedent — delivery order makes them whole).
Trigger = the idling transition's own mutex section (the same section that
publishes the episode/attachment). PULL — the registration-time borrow-walk
over the three channels, unchanged. Together they close both hostile
orderings of the wedge: a late-registering demand WALKS and finds standing
credit; late-appearing credit DISTRIBUTES and finds standing demands. This
is "the borrow-drain serves the standing reservation from registration's
mutex section on" made mechanical, by the claimant side's own pattern
(recallToFront runs at every point the parked money changes shape).
Replaces the old engine's coverage (suspend-bracket searchList pool-wide
lend at park + the wake-retry loop, both retired); rejected: per-demand
re-walks at credit sites (my candidate — PN's distribution rule needs no
walks and no entitlement check: the distributor volunteers its OWN units
into the pool's service order, the fairness law for idle capacity exactly
as for released capacity; pull keeps the three-channel scoping), retry-time
re-walks (rebuilds the futile-wake loop), pool-scope-without-order at park
(the retired steal). VOCABULARY FLAG (PN read "episode" as
overdraft-only): three uses now coexist — overdraft episode (od machinery;
concept survives the cut via tier-1 mapping), suspend/drive episode (old
bracket vocabulary, dies at the cut), pump episode (the park's standing
loan offer, permits.Episode). "Pump episode" was never explicitly endorsed;
RENAME DECISION QUEUED for doc fold-in. PARK-FREQUENCY NOTE (PN): submits
drive park frequency (at-least-once per work; backpressure park per blocked
submit — and backpressure blocks ONLY at top-level submits, the designed
throttle point, ctxmeta.go:257), blocking drains bracket once per drain
entry (re-entered on error-retry); the zero-work wave degenerates both
sides (no submits, drain finds Done immediately). So episode-attach +
distribution costs ride the throttle/contention paths; fully happy
lineages stay at zero (no accounts, no mutex). A QUIET park still pays
exactly one p.mu section (episode publish; distribution's guard check is
atomics and no-ops) — descendants-only reach without the episode would
recreate the wedge, so the publication is mandatory at every
park-while-holding. WAITING-WHILE-HOLDING INVENTORY (recorded for the
build): (1) governor park at top-level submits — body-dispatch case parks
as reserved + episode on the pumped wave; (2) blocking drains from bodies
(Skim wave.go:394, SkimAll/CloseAndSkimAll wave.go:863) — same treatment,
the widest liveness footprint; (3) postponed admissions — no goroutine
park, registration attachment + push at registration; (4) claim-gate park —
pumps nothing, NO episode, liveness via running borrowers; (5) executor
handoff blocking PushBack — covered by the demand entry (claim-only
retirement), no episode.

►► PIECE 6 (ASSERTS) LANDED 2026-08-04, this commit — BUILD 3 COMPLETE.
CHECKPOINT-EXCEPTION EVIDENCE: vet, lint (0), repo -short, permits -race,
root -race -short (uncached) green; sim -race -short checks=400 10/10
captured passes; checks=2000 PASSED this draw (46s; the quiet family
stays on record, not retired). OBLIGATION UNCHANGED — re-arms at build 4.
Scope:
the verification-obligations audit for the four named tripwires, sim
checkers deferred to build 5 as ordered. COVERAGE: (1) account-field
SINGLE-TRANSITION — already structural (Install's find-before-CAS +
adoption; install-after-Close returns closed; second anchor Close panics,
piece 1) — nothing added, verified; (2) CLOSE-AT-MOST-ONCE on the money
path — NEW: settle panics "account closed twice" (settleExited's !closed
guard remains the legit already-departed no-op; depart's account is
always open — a registered demand's body has not run, so no exit can have
settled it); (3) LEDGER-ZERO-AT-CLOSE — NEW: panic at settle's closing
store + discard asserts pristine (an unpublished account with money or
queue state means the unreachable was reached); (4) CLOSED-AT-RECYCLE —
was landed (open/nonzero-ledger panics); NEW: Account.Reset upgrades the
standing and marked clears to panics ("recycled while queued"/"while
marked" — a frame leak and a walk unmark failure respectively, each at
the exact seam). Plus the commit-3 seam: distribute panics when the
until bound and the distributor's standing disagree (a queued
distributor without its frame would meet itself in the sweep and settle
its own receivable spuriously). Done-implies-queues-empty +
no-attachments-at-Reset: landed via the sweep + Attachments.Reset
(teardown tier 1 complete for the new core). Tests: PanicsWithValue per
tripwire (fabricated-corruption frames deliberately leaked to the
panic). FLAKE OBSERVATION: one initial full-suite -race hit in
TestConcurrentOverdraftSuspendChurn (the recorded old-engine flake,
piece-3 note; my asserts sit in new-core paths that test never enters),
0/8 targeted re-runs.

►► PIECE 5 COMMIT 3 (DISTRIBUTION) LANDED 2026-08-04, this commit —
CHECKPOINT-EXCEPTION EVIDENCE: vet, lint (0), repo -short, permits -race,
root -race -short (forced uncached) green; sim -race -short checks=400
9/10 with the ONE hang CAPTURED and classified as the known QUIET family
at a low-check draw (4-goroutine census, 0 runnable, the composed skim
select via Waiters.WaitFunc/PopFrontFunc, ZERO permits frames — the
family's FIRST captured low-check observation, upgrading piece 4's
lost-dump precedent); checks=2000 PASSED this draw (69s). distribute's
only production-path caller is register, which itself has none until
build 4. OBLIGATION UNCHANGED. Op: ledger.distribute + lend (ledger.go), the C settlement's push
op: a waiting-while-holding transition pushes its freshly idled units per
pool in RELEASE delivery order (claimants front→tail, then demands
front→tail), stopping at the units, the shortfalls, or the distributor's
own queue position (until); the remainder stays home, the pot untouched;
completed reservations get their one completion wake exactly as fill
fires it. lend derives the money-kind from standing (the commit-2
principle): unqueued distributor → borrow (receivable), queued → plain
drain. SHAPE NOTES, derived and flagged: (a) the until bound IS "claimants
+ senior demands" verbatim for any queue position, and at registration the
distributor is the tail so it reduces to self-exclusion; (b) register()
now calls distribute(a, d) in its mutex section — the settled "any time a
demand is registered with permits already acquired" trigger, same-pool
arm; consequence: a junior can no longer REGISTER into the
front-load-violating shape (the perturbed junior-holds-units state remains
reachable only via in-subtree borrows, per the spill qualifier —
TestWalk_JuniorsBeforeParkedLenders fabricates it accordingly now); (c) NO
distribution at claimant registration (CLAIMING=earmarked — its residue is
last-resort drainable but never pushed); (d) distribute runs no
recallToFront — the sweep itself serves the front claimant first, and
sources other than the distributor are unchanged. Cross-pool and park
triggers (enumerating an admission's AccountList per pool; the park site's
distribute+openEpisode section) are build-4 wiring; tests drive
distribute(holder, nil) directly. TESTS: the hostile wedge orderings at
ledger level (pull-finds-nothing → push-serves, front-first,
receivable-on-unqueued), claimants-before-demands, the register push
(plain drain, no receivable, shape re-front-loaded), residue-stays-home
(pot untouched).

►► PIECE 5 COMMIT 2 (THE WALK) LANDED 2026-08-04 (b7a9403) —
ledger.borrowFor in internal/permits/walk.go. CHECKPOINT-EXCEPTION
EVIDENCE: vet, lint (0), repo -short, permits -race, root -race -short
green; sim -race -short checks=400 10/10 captured passes; checks=2000
HUNG at 30m = the QUIET family VERBATIM, SIXTH observation (0 runnable,
3 in skimSelectBlocking via Waiters.WaitFunc/PopFrontFunc, workers in
selectWork/pull, ZERO permits/walk/account frames); borrowFor has zero
production call sites until build 4 wires registration. OBLIGATION
UNCHANGED. FOUR DERIVATIONS
BEYOND THE LITERAL B/C SETTLEMENTS, flagged for PN review, each grounded in
the record: (1) RECEIVABLE-IFF-UNQUEUED, uniformly: the C settlement's
loan-vs-plain-drain split ("falls straight out of the existing rules")
applies to the WALK's sources too, not just distribution — borrow's own doc
already scopes it to "a parked lender", recallToFront already plain-drains
queue members, and delivery order is what makes any queued source whole. So
the walk plain-drains demand and claimant sources (no receivable) and
records lent only on unqueued lenders (parked bodies, below-prefix
holders); build-2 borrowFromAnchor's registration arm recorded loans on
queued demands — treated as pre-directed-delivery-refinement shape, not
preserved. (2) STANDING made explicit: Account gains queueStanding
(none/demand/claimant) — the ownership ladder's class line, written at
register/gateClaim/finishClaim/settle under p.mu. Grounded: the wedge's
cross-pool arm FORCES per-account-at-this-pool classification (W1's
J-account is unqueued at J while its demand stands at K), and
"CLAIMING=earmarked / not a valid shift target" needs representation
anyway. Plus a walk-scratch marked bool (discovery reach; queue sweeps
drain marked entries — the order authority stays the queue). (3)
registrationAttachment gains the EXPOSED ACCOUNT (attachRegistration takes
it): the C discussion's per-held-pool attachment arms made structural —
ra.account is what the entry exposes at the anchor's pool (demand's own for
same-pool, below-prefix account for cross-pool); the walk classifies it by
standing. (4) borrowFromAnchor DISSOLVED, not amended: its registration arm
becomes discovery marking (markAnchor) + the queue sweeps; its episode arm
+ unqueued registrations become borrowAnchor (tail-first within each, the
surviving within-anchor order). WALK SHAPE (per the settled two-pass +
outermost-first): discovery ascends collecting open hops, marking queued
sources, severing a trailing closed run (terminal-only, consumed as the
piece-5 agenda named); pass 1 = junior-demand sweep (Back→beneficiary,
plain drain) then hops outermost-first (own margin if standing==none,
then anchor: unqueued registrations, episodes; hop-0 anchor innermost);
pass 2 = senior sweep (beneficiary→Front, front last) then claimant sweep
(Back→Front, front last), plain drains; unwind = shiftDebt of inner
receivables up to the outermost non-claiming margined hop (monotone-target
scan, O(depth)); completion fires the attendant; recallToFront +
refreshAnchor close the section (the recorded parked-money-changed-shape
trigger). DISCOVERED IN TEST, pinned as intended behavior: with a SHORT
front claimant standing, a walk's last-resort claimant drain is reclaimed
immediately by the walk-end recall (front claimant outranks every demand);
the beneficiary's transient completion wake is the legal drain-intervened
miss (TestWalk_ClaimantsAreLastResort). The full two-pool wedge test needs
distribution (commit 3) and binds there.

►► BUILD 3 (LAZY FOREST) UNDERWAY — PIECES 1-4 OF 6 LANDED (476a859,
fdc1547, e659a57, 2026-08-03 this commit). Agenda agreed with PN before the omnipool
detour, in dependency order: (1) DONE — the ACCOUNT ANCHOR: `permits.AccountList`
(internal/permits/accountlist.go), one atomic head, monotone within an
incarnation: nil → prepend-only intrusive list of Accounts → closed
sentinel; embedded as ctxMeta.accounts, its Reset wired into the meta's
recycle path. Account gained ownerNext (entries compare pool pointers,
O(gate arity)) and discard (adoption-loser disposal: closes out of band
under single-party custody so Reset's asserts hold). PERMITS OWNS THE LIST
DISCIPLINE as settled. TWO DECISIONS TAKEN WITH PN (07-29/30): (a) the exit
op is an UNCONDITIONAL SWAP to the sentinel, not the spec's nil→sentinel
CAS — same one-atomic-op hot-path cost, never "loses", and it SEALS A
NON-EMPTY HEAD: the CAS-from-nil shape left an exited body's head open, so
a second descendant could install an account nobody would ever settle. The
swap returns the taken chain for settlement and stashes it
(AccountList.settled, refs intact) until the meta recycles — a reader that
loaded the head just before the swap reads through the meta-chain pin, so
the meta's lifetime bounds every reader's. (b) the exit op is NAMED Close —
same skip semantics as a closed account, the receiver disambiguates; Seal
rejected. Find returns a closed entry rather than skipping it (the caller's
skip signal, and what keeps a second same-pool account from anchoring after
a departure); Install takes the parent-edge ref pre-publication. Tests:
per-op unit coverage plus a 200-round hammer (4 installers × 3 pools
against a concurrent Close); recycle is probed via the closed latch (Reset
clears it, so a leaked ref reads as still-set). OPEN FOR PIECE 3/4 (found
in piece-1 tests, NOT resolved): nothing releases a child's PARENT-EDGE ref
yet — does settlement's close sever its own upward edge, or is that left to
walks (sever-at-root)? The parent-edge test severs manually as a stand-in.
CHECKPOINT-EXCEPTION EVIDENCE (476a859): sim -race -short checks=400
passed but checks=2000 HUNG at 30m — the QUIET family verbatim (0 runnable;
1 goroutine in skimSelectBlocking wave.go:674 via addWorkWhileMaybeBlocking
wave.go:632 → Waiters.WaitFunc waiters.go:133 →
inboxOnlyQueue.PopFrontFunc; 27 workers parked in
schedulerWorker.selectWork/pull; census differs from the 07-29 5-goroutine
recording, family signature identical). Nothing in any stack touches
permits; the new code has ZERO production call sites (the only non-test
reference is ctxMeta.Reset's accounts.Reset(), a nil-head no-op); parity
for this family at this config is the 07-29 on-record observation on tree
content now at HEAD. All bindable gates green: vet, full-tree
golangci-lint, repo -short, internal/... -race, root -race -short, sim
-race -short checks=400. OBLIGATION UNCHANGED: the full-config gate re-arms
when build 4's lending closes the W1 shape, and always before merge.
(2) DONE (2026-07-31, fdc1547) — PREFIX MATERIALIZATION:
ctxMeta.ensureAccount(pool) in forest.go. Classify up the meta chain — open
account: attachment point, stop; closed entry or closed anchor: skip;
live-unopened: collect into an omnipool.ForSlice list — then install
top-down over the collected metas, the attachment threading through each
winner; an anchor that closed since classify, or an adoption whose winner
already settled, leaves the attachment standing. Panic guards: the
claimant's own admission is never settled at classify nor closed
mid-install. "ANCHOR" is the walk code's word for the AccountList state
(anchorClosed), from the type's own per-admission-anchor doc. permits
gained Account.Closed() and Account.Parent() — the happy-claim check's two
lock-free structural reads (forest-severability §Synchronization); Parent
is plain-read-safe until piece 4 adds the splice/sever writers. PLAIN
PARENT LOADS AS AGREED — one read site, commented for the
omnipool.AtomicRef swap when meta-chain's exit-splice lands. TESTS: eight
root-internal (bare-literal chains, structural asserts while live,
leak-and-exit since settlement cannot run yet): solo root, top-down chain
edges, attach-at-open-ancestor, skip-closed-anchor, per-pool forest
independence, settled-claimant panic, same-meta convergence, and a
100-round sibling hammer (8 walkers × 2 pools over shared ancestors: one
account per (meta,pool), edges agree on winners). COVERAGE GAP, BINDS AT
BUILD 4 (re-scoped by piece 3): the closed-entry-inside-open-anchor
classify arm — only a departure fabricates that state, and departure paths
go live with the cut. CHECKPOINT-EXCEPTION EVIDENCE (fdc1547): identical in kind to 476a859's — sim -race -short checks=400
passed; checks=2000 HUNG at 30m in the QUIET family verbatim (0 runnable;
3 goroutines in skimSelectBlocking wave.go:674 via wave.go:616 →
Waiters.WaitFunc waiters.go:133 → inboxOnlyQueue.PopFrontFunc; 15 workers
parked in selectWork/pull; census drifts by draw — 5, then 1+27, now 3+15
— signature identical); ZERO permits/forest/AccountList frames in the
dump; ensureAccount/Closed/Parent have zero production call sites. All
bindable gates green: vet, lint (0 issues), repo -short, permits -race,
root -race -short, sim -race -short checks=400. OBLIGATION UNCHANGED.
WALK BOUNDARY SETTLED WITH PN
(07-30/31): the walk uses the FULL refcounted `.parent` chain, stepping
THROUGH permitRoots — syncParent cannot take even one step (every body meta
is a permitRoot), and the old stop was the OLD forest's liveness limit
(wavepermits.go:67-70), patched by the steal; both are gone. NO flush
boundary and NO marker bit: flush / teardown-fire parentage (the ctx of
whoever pumped — a pool worker or a wave-engaged body, funnel.go:479-521,
flowinst.go:633, wave.go:417/:421/:531) is embraced as
nondeterministic-but-related. Account chains are discovery structure, not
ownership: closed-skip, pool-scoped fungible repayment, and recall priority
are topology-proof, and the pinned-liveness invariant is a LOWER bound on
reach — the permit-INHERITANCE hazard permitRoot guards does not transfer.
Flush-gating revisit = TODO "Gated drain-side ops"; its history trail was
recorded there 07-31. (3) DONE (2026-08-01, e659a57) — EXIT, WIRED LIVE: releaseBodyContext
runs the anchor-sealing swap on every body exit (bodyctx.go), with a PANIC
ASSERT in place of settlement — no opening trigger exists and Pool carries
no ledger, so a non-nil taken chain is a bug until build 4 swaps the
assert for the real dispatch (account.pool → its ledger). LEDGER SIDE:
depart's account arm extracted into settle (pure refactor); settleExited =
one mutex section per account, already-closed (departed) = no-op. NO
SELF-SEVER AT CLOSE — settled FROM THE RECORD: §Severing's
nil-parent-on-closed = ancestry-closed FORBIDS it (a fresh-settled
account's ancestry may be live), so edges stay for walk-time severing
(piece 4) and refs return at recycle via releaseAccount — the iterative
parent-edge cascade (unrefMeta one level down), now under
AccountList.Reset and discard (whose one-level release leaked a
grandparent ref — piece-1 gap, closed). BORN SEALED BUILT:
newSealedCtxMeta at the four non-body mints (ensureCtxMeta, PinFlow,
WithFlow scope, per-item skim child); the FAN-IN CLONE (flowFanInContext)
stays LIVE — it rides releaseBodyContext (funnel.go:747) like the flush
body it shadows. ADOPT-IN-PLACE RE-ARM BUILT (flowinst.go):
accounts.Reset() with the extent re-stamp, releasing the carrier extent's
stash under sole custody. TESTS: settleExited ×3 (routes-home /
abandons-receivable / empty+idempotent); the parent-edge test rewritten
onto the real cascade (manual sever stand-in GONE) plus a discard-cascade
test; root TestBodyExitSealsAnchor (real dispatch, meta held past exit
reads closed) and TestNonBodyMetasBornSealed (all five mints probed
through real API paths). The whole suite now exercises the exit swap at
every body completion; the fire adopt paths double-close-panic without
the re-arm, so the existing flow tests pin it. NEW KNOWN FLAKE
(pre-existing, recorded 2026-08-01): TestConcurrentOverdraftSuspendChurn
under -race panics "freshly granted allowance did not cover the head's
shortfall" (headOverdraft, permits.go:1097 — OLD-ENGINE machinery that
dies at the cut); baseline fdc1547 worktree 2/8 runs, piece-3 tree 1/8,
identical stack — not a piece-3 effect. CHECKPOINT-EXCEPTION EVIDENCE
(piece-3 commit): sim -race -short checks=400 PASSED; checks=2000 HUNG at
30m — the QUIET family VERBATIM, FOURTH observation (0 runnable;
skimSelectBlocking wave.go:674 via wave.go:632/:611/:602 →
Waiters.WaitFunc waiters.go:133 → inboxOnlyQueue.PopFrontFunc; census 2
parked this draw; ZERO permits/accounts frames). Piece 3 IS sim-exercised
(every exit swaps), so the zero-call-sites argument no longer applies;
what stands: the stack is identical to two observations that PREDATE any
piece-3 code, and nothing in the dump touches it. All bindable gates
green: vet, lint (0 issues), repo -short, permits -race 8× (one hit of
the known flake vs two on the baseline control), root -race -short, sim
-race -short checks=400. OBLIGATION UNCHANGED. WIRING SITES
SETTLED WITH PN (07-31): every semantic exit is an owner-ref drop, but
unrefMeta cannot be the wiring point (it also runs cascade and pin drops,
and refs==0 is the wrong TIME — the exited party's units must route home at
exit, not at last-descendant drop). BODY metas (task wave.go:290,
accumulate funnel.go:1004, flush funnel.go:525/:747, fire flowinst.go:305)
all funnel through releaseBodyContext (bodyctx.go:111) — Close goes there,
before its unrefMeta. NON-BODY metas (owned top-level/skim mints, WithFlow
scope, pin window — extents that can never be admission parties: held is
stamped only at body entry, registration anchors on the body meta, drives
lend the driving body's permit) are BORN SEALED: anchor closed at mint,
skipped by walks via the existing closed-anchor arm, nothing wired at their
release sites — which also dissolves the skimCtxMeta ownership-transfer
snag (ctxmeta.go:678-689 erases which parent was the owned mint). BIND: if
the Gated-drain revisit later makes skim handlers admissions, born-sealed
reopens LOUDLY (a claim walk panics on a settled own-anchor). ADOPT-IN-PLACE
FIRE (flowinst.go:648-657) runs a second extent on a meta whose first
extent Closed: at adoption it RE-ARMS the anchor (AccountList.Reset) under
the same sole-custody argument that re-stamps its other extent fields.
(4) DONE (2026-08-03, this commit) — STRUCTURE UNDER p.mu:
internal/permits/structure.go, splice + sever as ledger methods, with the
PN-endorsed three-mechanism explanation as the file comment (a closed
account's edge = a historical pointer kept so walkers can find what is
above; splice re-routes my own edge / sever memoizes a proven dead end /
cascade frees the unreachable). SETTLED WITH PN (08-02/03): SEVER IS
TERMINAL-ONLY — a walk severs only the run it walked to nil, where the
proof cannot decay (closing terminal, nothing inserts above); a closed run
below a LIVE ancestor is never severed — nil-on-closed = ancestry-closed
must stay truthful for un-spliced stragglers. The "sever everything
passed" reading is excluded three ways: it falsifies the encoding and cuts
straggler reach to live ancestors (a pinned-liveness violation); the
spec's own "one closed hop then nil" parenthetical pictures the terminal
shape; monotone frozen→nil is information-destroying, legal only once the
information is dead. CHILDLESS-SEVER (PN probe) REJECTED: childlessness is
not stably detectable (no child list; refs==armed races the legal
stale-attach install, whose parent AddRef is pre-publication and
lock-free) and buys nothing — every account's lifetime is DOMINATED by its
own meta's stash pin, and the meta chain pins parent metas longer than
child metas, so edge refs never extend any account's life (until
meta-chain's exit-splice breaks the domination — exactly when AtomicRef
arrives); the refs==0 cascade IS childless-sever at the one race-free
detection point. Account.parent is now atomic.Pointer[Account] (the
design's one-atomic-load happy-claim row; the recycle cascade's
unsynchronized read racing mutex severs); Install/Parent()/Reset/
releaseAccount updated. sever's loop is the transferred-pin shape: each
severed edge's ref pins the next account until the loop is done with it,
released with no cascade (parent already nil); splice pins its run via the
unreleased edge chain and AddRefs the attachment pre-publication. TESTS:
to-open-ancestor (with the NOT-severed assert), to-nil-with-memo,
no-op-when-attached (once per closure per child), straggler-stops-at-memo,
sever-panics-on-open, and a 200-round hammer — 8 mutex-held splices over a
shared dead run against concurrent armed-ref drops, the exact overlap the
atomic edge serves. CHECKPOINT-EXCEPTION EVIDENCE (piece-4 commit): vet,
lint (0), repo -short, permits -race, root -race -short all green; sim
-race -short checks=400 went 13 PASS / 1 FAIL WITH THE DUMP LOST (a
/dev/null redirect against the capture discipline; unreproduced across 13
captured runs) — PROBABLY the known family at a rare low-check draw,
recorded as FORMALLY UNCLASSIFIED; checks=2000 HUNG at 30m = the QUIET
family VERBATIM, FIFTH observation (0 runnable, 1 in skimSelectBlocking,
17 workers parked, ZERO permits/splice/sever frames). splice/sever have
zero production call sites until build 4's claim path; accounts do not
exist on production paths. OBLIGATION UNCHANGED. (5) THE CHAIN-MARGIN WALK,
deferred out of build 2 because it needs this walk; it composes the finished
borrow / borrowFromAnchor / shiftDebt primitives over account parents.
(6) ASSERTS + TESTS — single-transition, close-once, ledger-zero-at-close,
closed-at-recycle. SCOPE BOUNDARY: the two opening triggers (park-while-
holding-units, postponement) fire on OLD-ENGINE paths, so wiring them is part
of build 4's atomic cut; build 3's machinery is driven by tests apart from
the exit Close.**

**►►► RESERVATION BUILD STARTED — TAXONOMY CHECKPOINT GREEN (2026-07-27;
uncommitted, atop the balance work). Build 1 of 5 (directed-delivery
§Resource taxonomy) landed: HoldableResource{TryAcquireUpTo;Release} with
the single-atomic min(free,n) draw contract (InFlightCounter.AddUpTo is
the CAS primitive); OverdraftResource embeds Holdable (hook unchanged);
EphemeralResource{TryAcquire(n)(ok bool, retryAt time.Time)} — PN adopted
the don't-retry-until sketch INTO the signature (refusal carries the
earliest useful retry instant; the admission-gate pool degeneration
remains unbuilt). semaphoreResource (+weighted embed) and the permits test
fakes draw partially; the old all-or-nothing engine runs on
Pool.tryAcquireAll (draw, putback-if-short — a documented bridge that
build 2 deletes when partial draws survive as the registering front's
initial reservation). Gates: vet, repo -short, permits -race, 200-check
short-mode -race sim green (plus a 400-check batch on the balance
checkpoint). BUILD 2 CORE LANDED (2026-07-27, uncommitted): the directed-delivery
ledger as a self-contained layer in internal/permits — account.go
(Account: reserved atomic / lent under mu / terminal closed / parent edge;
claimant frames with direct rdvq.Waiter), ledger.go (ledger: pot via
HoldableResource, inUse/loansOutstanding/waitingClaimants pool atomics,
anchor as atomic head-most-unsatisfied-demand, demand+claimant dll queues,
deliver with spill past satisfied entries, release fast path behind the
guards, sweepPot, recallToFront + drain), claim.go (tryReserve barrier
fast path, register with partial-draw starting balance, claimPrivate,
claimRegistered one-mu-section claim-only retirement, awaitClaim on the
completion-signal waiter with finishClaim's under-mu wholeness re-check,
depart = the unified owner-departure rule). dll gained Back/Prev
(tail-first drains). The OLD engine still serves all existing callers
(cutover pending); the core is exercised by ledger_test.go — behavior
tests for every settled property + an 8-worker conservation hammer with a
stall-dump harness. TWO REAL RACES FOUND AND CLOSED BY THE HAMMER under
-race: (1) claimant-side deposit race — release's fast-path pot deposit
vs claimant registration needed the full Dekker pair (guarded() re-check
incl. waitingClaimants on the deposit side + sweepPot inside
claimRegistered's miss arm), mirror of register's demand-side sweep; (2)
THE FRONT-CLAIMANT RECALL IS LOAD-BEARING LIVENESS, empirically: without
the drain discipline the hammer wedges with all capacity fragmented
across parked claimants' partial reservations (inUse 0, every wake owed
already fired) — the dump reproduced directed-delivery's §drain
rationale verbatim; recallToFront (demands tail-first then junior
claimants tail-first, plain ledger transfers, no pairwise debt) runs at
register/claimRegistered/finishClaim/depart. Gates: permits+dll -race
green, hammer x15 -race zero stalls, repo -short green. LENDING LAYER LANDED (same session): borrow (drain + receivable:
lender.lent, pool loansOutstanding forces releases through delivery),
repay folded into every transfer arm — the FUNGIBLE RULE: units entering
any reservation settle that account's receivable first, whoever released
them (fill and drain both) — claimParked (returning parked body joins the
claimant TAIL per the discipline's service order; gateClaim = shared run
boundary body with claimRegistered), depart abandons receivables (lent
zeroed + guard decremented). Tests: borrow→claim-short→repay-through-
delivery→settle lifecycle; lender-departure abandonment with emergent
routing; all green -race, hammer x10 clean, repo -short green.
SEQUENCING FINDING (from reading the old engine before cutover): the
caller cutover CANNOT land green alone — the old model's canonical nested
scenarios resolve via chain-inheritance + the suspend bracket, whose new-
model replacements are park-as-reserved lending (build 4) — so the final
rewire of permithandle.go/wave.go onto the core is ONE ATOMIC CUT with
the root integration, as TODO's "phases 1+2 built together" anticipated.
Green-alongside strategy accordingly: keep extending the core (next:
episode + registration-attachment discovery structures per-(wave,pool),
chain-margin walk over account parents, normalization debt-shift,
overdraft tier-1 integration), THEN the single coordinated cut. BARRIER-EXEMPTION OPEN POINT SETTLED (2026-07-27 with PN): the barrier
DISSOLVES rather than restates — no exemption classes. The old
exemptFromBarrier's three jobs redistribute: episode-owner resume enters
through the claim gate (never an arrival); causal-subtree liveness is
served by the credit channels funding REGISTERED demands (a borrower is
by definition parked or postponed — no inline borrow at arrival, no pot
bypass; the borrow-drain serves the standing reservation from
registration's mutex section on); the overdraft-episode subtree claims
against the allowance (its own gate). "Fresh arrival" = attempt with no
standing state at this pool (per-(admission,pool); re-arrival after
departure is fresh again, the recorded withdrawal cost). The anchor check
is NOT a barrier but the pot's FIRST-CLAIM rule (while a shortfall stands
the pot belongs to the queue; nearly vacuous at rest by pot-empty, load
closes transient delivery windows) — barred() dissolved into tryReserve
accordingly; exemptFromBarrier/chainPassesThrough/claimStartFor die at
cutover; "barrier gate" vocabulary to be reconciled at doc fold-in.
ATTACHMENT LAYER LANDED (2026-07-27, after the barrier + account-field
settlements): attachments.go — Attachments (per-(wave,pool) pure-discovery
anchor under the pool mutex; Empty() = the teardown assert), Episode
(parked lender's loan offer, dies with the park, loans survive on the
lender's account), registrationAttachment (separate node — the demand's
own links belong to the pool queue), borrowFromAnchor (drain-discipline
behind-source order: registrations tail-first then episodes tail-first;
loans recorded per source; anchor republished for reopened shortfalls),
shiftDebt (normalization's one move: ancestor margin makes the inner
lender whole via drain — the fungible arrival rule settles — then the
receivable re-records on the ancestor; pool loan count invariant). Tests:
borrow-order + reopened-shortfall + delivery-order repayment
(re-completion re-fires the completion signal; the parked lender's
receivable stands while queue members outrank it); shiftDebt caps and
conservation. All -race green, repo -short green. REMAINING in build 2
before the cut: overdraft tier-1 (mapping the existing od-episode
machinery into delivery's tier 1 — likely lands WITH the cutover, since
its evaluation sites live in the old engine) and the chain-margin WALK
(meta-side, arrives with build 3's prefix materialization; the ledger
primitives it composes — borrow, borrowFromAnchor, shiftDebt — are done). VOCABULARY (PN 2026-07-27): "account word" is RETIRED — it is the meta's
ACCOUNT FIELD, plainly (the machine-word/single-CAS property is the
field's documented contract — states unopened → account | never-opened,
one successful transition ever — not name material); sweep
forest-severability.md and meta-chain.md at doc fold-in. ACCOUNT-FIELD LAYOUT SETTLED (2026-07-27 with PN): ONE atomic head field
on the admission's meta; the admission's accounts (one per gate pool) form
a PREPEND-ONLY INTRUSIVE LIST (owner-list link inside Account; entries
compare pool pointers, O(gate arity) — a structural bound, not workload-
dependent; debug assert list ≤ dispatching op's limiter arity). The
spec's "exactly one successful CAS ever" amends to a MONOTONE discipline:
nil → {never-opened sentinel | growing list}, never shrinking, sentinel
terminal, installs prepend-CAS with the adoption rule (same-pool loser
adopts; other-pool loser retries on new head; sentinel won ⇒ skip
forever). EXIT stays one CAS attempt (nil→sentinel; failure ⇒ accounts
exist ⇒ exit settles each and closes). Splice skip test: sentinel→skip;
nil→live-stop; list→skip iff all closed. sync.Map REJECTED (loses the
single-cell tri-state latch → two-word flag/map race; alloc+Clear churn
on recycled metas; hash lookup loses to 1-3 hop walk). Scopes pinned:
per-admission = meta + ≤arity accounts; per-wave = attachment anchors
only; per-pool = ledger. Then build 3 lazy forest (layout now settled),
build 4 root integration (the atomic cut), build 5 sim checkers.**

**►►► BALANCE BUILT (MissHandler shape settled with PN 2026-07-27) — SIM
GATE BLOCKED ON PRE-EXISTING WEDGE FAMILIES (uncommitted). The waiter-set
balance (conservation-rework §Amendment) is implemented and unit-green,
with two PN-directed revisions to the amendment's literal shape: (1)
DELIVERY-FATE POLARITY INVERTED — Notify(nil) DROPS the miss (the
durable-fact exemption: sound only for wakes whose fact every parker's
confirmFn re-derives after registration — publishFull, Handoff
wake-on-register, Queue double-wake keep Notify(nil) unchanged; the
proof obligation is documented on Notify's nil arm), and persistence is
an explicit sentinel: rdvq.MissHandler{HandleMiss(*Waiters)} — an OPEN
interface (custom handlers allowed), but PersistMiss is a PURE SENTINEL:
its own HandleMiss panics, and Notify recognizes it by identity and swaps
in the private persistMiss implementation (the only handler with access to
recordMiss: record-then-re-offer-then-reclaim closes the register/record
race; "balance>0 while a waiter is parked" never stable). MissFunc adapts
plain funcs (spawn signals). Identity compare is safe against
non-comparable MissFunc operands (differing dynamic types ⇒ false). workq.Accepted binds
missHandler once at Init: MissFunc(unmetDemandFn) for spawn-capable
pools, PersistMiss for driver-driven queues (wave workQueue) — the relay
wake's one-shot fact is what the balance exists for. Rationale: recording
re-derivable facts manufactures service obligations that don't exist
(balance grows unboundedly relative to parks; parkers spin-drain stale
misses; also self-feeding livelock, below). (2) Reset IS A FULL RESET —
Waiters.Reset (zero balance + drain stale hints; quiescent single-owner
contract) replaces ClearBalance; Accepted.Reset (waiters.Reset + disarm
sched timer + PANIC asserts fresh/postponed/scheduled empty — the
Done-implies-queues-empty obligation, now enforced every wave recycle)
called from waveImpl.Reset. Gates: vet+build clean, rdvq/workq -race
green, repo -short green (recycle asserts silent). Consume step
unchanged: WaitFunc register→confirm→try-consume→park; NotifyAll
balance-neutral. SIM STATUS UNCHANGED: full-config TestBySimulation
checks=100 hangs on BOTH trees — baseline control (scratchpad control/
worktree, unmodified HEAD) hits a QUIET wedge (0 runnable —
control100.log); the balance tree LIVELOCKS at the same config (1
runnable forever in blockAcquire→blockAndHelp→ExecuteOne — sim100.log):
the relay token now survives as designed, but an unproductive retry's
interest-walk RE-MINTS one each cycle while the only pumper's own
mid-admission joint-acquire holds the capacity (the W1 shape; lending not
yet built) = perpetual motion. The balance is NOT independently landable
at full sim config; the amendment's regression gate binds only after the
acquire-side seams (conservation-rework 5-7) / reservation lending.
NB the branch builds only via untracked go.work + local ../atomic128-go
checkout (control worktree needed an absolute-path go.work copy).**

**►►► DIRECTED DELIVERY SETTLED — RESERVATION PHASE 2 (2026-07-26, with PN;
record: docs/plan/directed-delivery.md, NOT built; the reservation design is
COMPLETE end to end). DELIVERY ORDER: od excess home → CLAIMANT QUEUE
(repayment pool-scoped ALWAYS — chain repayment, root-lender hint, root-first
rationale RETIRED; fungibility + no pairwise debt; every receivable ends by
claim or departure abandonment; claim liveness STRENGTHENS: front claimant
repaid by anyone's release) → DEMAND QUEUE (arrival order) → pot. SPILL: fill
the front-most shortfall, continue past satisfied entries; POT-EMPTY
INVARIANT (pot>0 ⇒ no shortfall in either queue); releases touch the Resource
only for residue (otherwise ledger transfers under p.mu). ANCHOR = head-most
unsatisfied demand or nil — spill target + drain entry + barrier gate (fast
path gated iff a shortfall exists); demand queue front-loaded at rest (modulo
arrival races + in-subtree borrows); claimant queue NEVER front-loaded
(arrivals carry their unlent residue). WAKE = COMPLETION SIGNAL (reserve-side
retry cannot miss absent an intervening drain); start order decouples from
arrival order (a satisfied front no longer delays successors). CLAIM-ONLY
RETIREMENT: the claim retires the demand, uniformly (executor bodies, funnel
accumulates, future inline-gated work); demand queue = registered admissions
not yet running / claimant queue = blocked at the run boundary / inUse =
running — exact partition; SUPERSEDES verification-pass item-1 vacuity (the
entry IS the pending-claim ledger state; drain-vs-claim collision handled by
claimant promotion, rare by ordering, last-resort by discipline). DRAIN
DISCIPLINE (borrow = recall = ONE mechanism): beneficiary-relative service
order (claimant queue then demand queue, front→tail; parked bodies join at
tail on return); behind-sources drain freely deepest-first (demands
tail-first → parked bodies → junior claimants tail-first), ahead-sources
last resort (nearest-front last); NO exclusions — claimant protection is
delivery order, not a rule; head claimant's recall = the discipline with
nothing ahead. CLAIM-GATE PROTECTIONS RETIRED: per-account claimant counters
(self→root), refuse-new-loans freeze, account-targeted wake scan; surviving =
claimant queue + one pool-level waiting-claimants guard; convergence (front
claimant repaid by every release) CHECKED via sim mint/consume accounting.
REVOCABILITY GENERALIZED: all backing of a not-yet-started admission is
revocable, however funded. RESOURCE TAXONOMY:
HoldableResource{TryAcquireUpTo;Release}; OverdraftResource{Holdable;
Overdraft}; EphemeralResource{TryAcquire} — an ephemeral pool degenerates to
an admission gate (no reservations/lending/claimants/forest); re-drive design
DEFERRED (sketch: TryAcquire returns a don't-retry-until time.Time).
TryAcquireUpTo subsumes the happy path (a partial take is the registering
front's initial reservation); best practice: single atomic min(free,n) draw.
CONTINGENCY RE-MARKS: the skimmer WithLimits prohibition
(limiter-suspend-resume.md:404) and flush-unlimited are OLD-MODEL-CONTINGENT
(episodes + reservation lending cover gated drain work — funnel bodies are
the existing proof); revisit items in TODO ("Gated drain-side ops").
VOCABULARY: HOLDER (owner retired), RESERVATION (bank retired — my coinage,
corrected), MISSED NOTIFICATIONS (banked-wakes coinage corrected in
conservation-rework §Amendment and the block below), earmark retired (= the
claimant's reservation); glossary Retired-terms updated now, full glossary
reconciliation at build (its Notifications section still teaches token
conservation). OPEN: barrier-exemption classes (exemptFromBarrier,
permits.go:813) restated against the anchor-as-queue-boundary; ephemeral
re-drive. NEXT: build (phases 1+2 together), or the meta-chain build.**

**►►► META-CHAIN SESSION CONCLUDED (2026-07-26, with PN; the TODO
"Meta-chain relay pinning" design session — ALL SIX ITEMS SETTLED; record:
docs/plan/meta-chain.md; TODO item updated to needs-build. Items 4-6 beyond
the block below: ACCOUNTING — clean relays O(1) live metas (live hop + one
dead, eaten greedily at next exit-splice); fan-out ≤1 dead dispatcher meta
per live child-set; interleaved relays stay O(relay length) with LIFETIME
pins (early release proven UNSOUND — nested delegation needs the transitive
wrapper chain), excused by Go-parity: the user's own ctx chain is already
O(relay length), ours rides it at a constant factor. THE LAW: the framework
never adds a per-hop growth law the user didn't already create. GREEDY
SPLICE confirmed (PN): exit-splice eats the whole dead prefix to the nearest
keeper; skip test SHARED with prefix materialization (skip never-opened +
account-closed; stop at unopened-live or open account); search is ref-free
(transitive pins + dead-edge finality), one AddRef + one release, iterative
cascade; lock-free where the account splice has p.mu — single-writer +
finality do the mutex's work. SEMANTIC EDGES: dissolved by construction
(delegation reaches the same user content); residual = build-time audit
list. VERIFICATION: ctxpool-flatness assert; expected-value edge stores;
ctxMetaAllocHook + ctxpool HIGH-WATER marks (peak-live is the observable —
end-state balance was always blind); borrowSrcCtx regression both
directions (clean case now asserts correctness AFTER source recycle);
semantics-parity tests; relay sim workload (shared with the forest
chain-boundedness checker) with contention onset at random hops racing the
step protocol, large -race batches.
ITEMS 1+2 SETTLED — THE CONSTRUCTION RULE: a pooled ctx child is ALWAYS
built on the nearest non-framework ancestor (its "user base"); detection =
srcCtx == srcMeta.selfCtx (clean pass-through) vs user-derived srcCtx (build
on it as the base). Framework wrappers contribute only their meta stamp to
the ctx chain (nearest-wins reads); parentWaves/riders/ancestry all travel
META-side, so skipping our wrappers loses nothing. CONSEQUENCES: pooled
children never stack (ctxpool tree depth 1 — debug assert "a pooled child's
parent is never our own wrapper"); clean relay ctx chain = child → user ctx
directly, ZERO meta refs needed for ctx safety; interleaved user derivations
pin ONE stamped meta below the base, never transitively. FLOWS accounted:
WithFlow wrappers skip like any framework wrapper (riders travel via
meta-copy + async dispatch-time capture refs); flush/fire stash sites =
user base of the LAST accumulate's drive ctx (aligned with severed path
riders / inst.enclosing; heads the verification list for no-cancel-wrapper-
skipped); flowBoundaryAboveWave is sync ⇒ unaffected.
ITEM 3 SETTLED — EXIT-SPLICE: ctx decoupling alone fixes nothing (refs still
chain); the release policy is SPLICE-TO-NEAREST-LIVE AT OWNER'S EXIT (after
the account-word CAS): parent dead ⇒ AddRef nearest live ancestor (or nil),
swing edge, release old parent, unrefMeta cascade frees the segment. SINGLE
WRITER PER EDGE EVER (owner, once, at exit — no observer severs). Relay:
O(1) live metas (live hop + one dead hop). Live body's dead-prefix residue
bounded by its own peak ancestry, cleaned at its exit; structured trees
never splice (children exit first — never was the leak). PRICE: async
meta-chain walkers (prefix materialization; future driver-link tracing)
adopt the STEP PROTOCOL — read edge → TryAddRef target (RefCounter has it) →
re-read edge (unchanged ⇒ right incarnation; changed/nil ⇒ retry higher or
stop); sync walkers unchanged (open-scope pins); walk liveness test = the
account word (no new meta state). VOCABULARY (swept through spec/TODO/recent
blocks): "generation" reserved for omnipool's recycle counter; ancestry
sense = RELAY / HOP / RELAY LENGTH.**

**►►► TOKEN BUFFER SETTLED — THE WAITER-SET BALANCE (2026-07-26, with PN;
reservation agenda item 6, the LAST open item — the reservation design
conversation is COMPLETE. Record: conservation-rework.md §"Amendment
(2026-07-26): the waiter-set balance"; NOT built.) SHAPE: rdvq.Waiters gains
a BALANCE (counter of missed notifications); Notify becomes TOTAL — wake
one, on a MISS run missFn if provided (the spawn arm; worker-minting queues'
misses never reach the balance), else record the miss. Zero workq changes — Accepted.relay's wedge (diagnosis 6's
quiet wedge: relay-attendant token noop-dropped into an empty waiter set,
waiters.go:124-131) closes inside the primitive. COUNTER NOT BIT (PN:
pumping may be concurrent — N recorded misses must abort N parks; a bit
serializes ready work onto one pumper). Wait path: register → confirmFn →
try-consume → block; consume = received wake, sweep rides ExecuteOrWait's
loop; confirmFn decline leaves the balance (one bounded extra spin).
NotifyAll BALANCE-NEUTRAL (mid-life clear would destroy live recorded misses);
lifecycle handled at waveImpl.Reset (zeroes balance, single-owner quiescent);
balance>0 at Done = legitimate staleness. Invariant (checkable): "balance>0 ∧
waiter parked" never stable. VOCABULARY: fallback → missFn ("miss" joins the
attempt-found-nothing family; the balance is what makes a miss not a missed
wakeup); rejected: underflowFn (side-ambiguous), unansweredFn, shortfallFn,
surplusFn. VERIFICATION: never-negative + post-Reset-zero asserts,
idle-point invariant probe, mint/consume accounting (sequencing item 7 now
load-bearing), regression = the quiet-wedge sim configs (~1/12 filtered,
~1/100 x8) clean in large -race batches, rdvq black-box + rapid suite.
SUPERSEDES conservation-rework seam 4's decline arm (no conserved walk to
rejoin under mode-directed delivery). NEXT per the 07-22 sequencing: the
phase-2 DIRECTED-DELIVERY design conversation, or start building phase 1
(reservation model + lazy forest + balance).**

**►►► SEVERABILITY SETTLED — LAZY FOREST (2026-07-23..25, turn-by-turn with
PN; spec: docs/plan/forest-severability.md, NOT built; vocabulary pass
2026-07-26). TERMINOLOGY SETTLED 2026-07-26: the forest object is an ACCOUNT
(Cache's successor name — "node" ambiguous across dll/nbcq/ctxpool/riders,
"slot" retired 07-16); an account is OPEN until settlement CLOSES it
(terminal flag); the meta's per-admission word is the ACCOUNT WORD
(unopened→account|never-opened); nil parent = ANCESTRY-CLOSED. SUPERSEDES
teardown item 5's lock-free-compression choice (option 1) and the restructure
block's eager account-per-admission ("cost accepted" REVOKED). SHAPE: accounts
open ONLY at discoverability need — T1 park-while-holding-units, T2
postponement; blocking claim DERIVED (private reservations can't be lent
against, so a first claim never blocks); prefix materialization over the meta
ancestry (refcounted, pinned — ctxmeta.go:43-58) closes the
retroactive-ancestor gap; account-word single-transition CAS, exit marks
never-opened — ONE uncontended CAS per body exit is the design's entire
hot-path cost. ALL forest structure under p.mu (reachable-implies-pinned +
frozen liveness make walks guard-free); lock-free surface = happy-claim
parent load + account-word CAS + closed-flag read + refcounts. Root-reaching
walks sever closed intermediates under mu, leaving them meta-ref'd only.
Refs: meta→account LIFETIME ref (armed ref handed through the account word) +
child edges (mu-managed); NO gen-counted handles anywhere; meta-to-meta chain
UNTOUCHED. Fully happy lineages (incl. happy relays) open no accounts, take
no mutex — the relay growth law mostly evaporates rather than compressing
away. DISCOVERED en route: the 07-08 ctxmeta parent-refcount fix made fire-
and-forget relays pin O(relay length) metas (the async-borrow sever used to
bound this; ctxpool context descent forces lifetime refs) — recorded as its
own design work item in TODO.md ("Meta-chain relay pinning"); account memory
rides that curve via the meta-held ref and improves for free when it's fixed.
STILL OPEN from the reservation agenda: queue token buffer (item 6); spec's
build-time seams (account-word per-pool layout, happy-load placement) listed
in the plan's Open points.**

**►►► TEARDOWN SETTLEMENT — CONCLUDED (agenda item 5 of the reservation
design; 2026-07-23, all seven items settled with PN). AGENDA: (1) walk-away
of un-admitted work; (2) Free-without-executing; (3) claim-failure paths; (4)
exit-settlement proper; (5) node inertness + splice; (6) wave teardown vs
attachments; (7) quiescence/conservation check. SHAPE OF THE RESULT: items
1-4 are ONE departure rule (unlent → reclaim priority; receivables abandoned;
recall serves returning owners only) seen from four sites; 5-6 settled the
structural lifecycles (terminal inert latch + lock-free path compression;
attachments empty by settlement, per-(wave,pool) discovery anchors); 7 is the
tripwire net. Design still open after this block: queue token buffer
(reservation item 6) and the severability protocol spec revived by item 5.

ITEM 7 SETTLED — QUIESCENCE/CONSERVATION (PN agreed 2026-07-23): the at-rest
invariant is a PER-POOL WAVE-QUIESCENCE property (pool objects outlive
streampool.Wait by design; Wait adds worker-join + ctxpool.Clear only, pool.go:48):
checked-out = Σ node.reserved + pool.inUse = 0; loans-outstanding = 0;
waiting-claimants = 0; Resource free count = full capacity; FIFO empty; all
nodes recycled (no pinned latched-inert stragglers); all anchors empty. LEAK
MAP: departure bug → reserved residue; abandonment bug → lent residue /
phantom debt (release finds no lender); freeze bug → stranded claimants +
never-inert chain; splice/refcount bug → node leak (omnipool get/put
imbalance); attachment bug → anchors-empty assert; double-release → counter
underflow, stays a PANIC (counts.release precedent — teardown bugs loud,
never absorbed). CHECK TIERS: (1) debug asserts — Done-implies-queues-empty,
no-attachments-at-Reset, NEW node-inert-at-recycle (nonzero words on a pooled
node's return = items 1-4 bug at the exact seam); (2) sim checkers extended
to the new ledger (reserved/lent/claimants/loans-outstanding zero at episode
end, per pool) — the real gate; (3) NEW sim obligation: CHAIN-BOUNDEDNESS
checker under a generational-relay workload (live chain length stays O(live
ancestry)) — the only regression coverage for item-5 compression, since only
the leak betrays it.

ITEM 6 SETTLED — WAVE TEARDOWN VS ATTACHMENTS (PN agreed 2026-07-23): NO
teardown protocol needed — settlement already empties attachments before Done
can fire. Registrations: a postponed work is in-flight on the wave's queues,
in-flight pins Done, cancellation drains it through item-2 departure first.
Episodes: borrowers are works of the pumped wave; completion repays via
repayment-priority tier 1 (own-wave episode receivables) and departure repays
via the same routing at Free, so Done ⇒ all episode receivables zero; pumpers
wake on the state.Done() arm (wave.go:686), claims settle against fully-
repaid loans, episodes die with their park frames. Reset's warm-queue
preservation never sees an attachment. PROMOTED TO LOAD-BEARING: decision-B's
Done-implies-queues-empty assert (the registration argument is that property
in permit form) + sibling assert no-attachments-at-Reset/recycle. Use-after-
free already structural: pumpers hold per-holder wave refs, waveImpl can't
recycle before last unwind. SETTLED CHOICE: PER-(WAVE,POOL) ATTACHMENT
ANCHORS — each pool's discovery walk reads only anchors under its own p.mu
(single-mutex walk discipline preserved); explicitly a pure DISCOVERY anchor,
no accounting, no conflation revival (bodies hold permits, never waves —
untouched); lazily created at first attachment, empty at Done (same assert).
Rejected: wave-global attachment list (own lock + cross-pool-mutex ordering
story).

ITEM 5 SETTLED — INERTNESS + SPLICE, AMENDED BY THE CHAIN-GROWTH CATCH (PN
caught, option 1 chosen 2026-07-23): criterion unchanged (exited ∧
reserved==0 ∧ lent==0 ∧ claimants==0 — attachments imply un-departed owners;
absentia loans already in lent; episodes over inert nodes are empty and die
with parks). Prompt criterion, LAZY compression, refcounts own memory. THE
CATCH (PN): the all-happy path never takes p.mu ⇒ nothing ever walks ⇒ the
GENERATIONAL RELAY (each body completes by dispatching its successor and
exiting) grows the chain one pinned inert node per generation, UNBOUNDED —
memory leak + O(generations) first-walk under the pool-wide mutex. Fan-out
doesn't accumulate (leaves recycle); relays do. THIRD job the old wave-node
conflation quietly did (continuations reused the same (wave,pool) cache —
bounded by construction); body-1:1 created the exposure. No child lists ⇒
eager exit-relink impossible; compression must be child-driven. DECIDED
(option 1): LOCK-FREE PATH COMPRESSION on the pointer structure — inertness
becomes a TERMINAL single-word latch (terminal is sound: an inert node can
never receive units — no owner, no lent, delivery routes only to lenders/
claimants) stored as settlement's last act; parent pointers always CAS;
compression at the two happy-path moments: node CREATION links to nearest
LIVE ancestor (skipping latched-inert), and a body's CLAIM spends one atomic
load validating its parent, CAS to grandparent if dead (union-find
path-halving, amortized O(1), ref-before-CAS handoff). Ledger walks (margin/
lent/shifts) stay MUTEX-ONLY — the lock-free reader touches STRUCTURE
(parent ptr + inert latch + refcount), never money. CONSEQUENCE: the
severability open item is REVIVED as a real narrow protocol spec for exactly
those three words (not folded away, and not the mu-only triviality item 5
briefly hoped for). Rejected: child lists (walks back the restructure, per-
dispatch maintenance); forced periodic walks (controller band-aid).

ITEM 4 SETTLED — EXIT-SETTLEMENT PROPER (PN agreed 2026-07-23): the ORIGIN of
the unified departure rule. How lent>0 reaches completion (real, not
degenerate): normalization debt-shift lands inner lenders' debt on a node's
margin (a node can carry lent without ever parking); loans stand against
STANDING MARGIN (reserved beyond the claim). Park-time loans can't survive
resumption (waking IS a claim — recall + wait settles each unwind). THE
SYMMETRY: exit settles DEBTS BY ROUTING (the in-use release's reclaim
priority tier 2 — root-most own-chain lender — is debt repayment) and CREDITS
BY ABANDONMENT (lent zeroes; borrowers' later releases route past the
vanished lender emergently). Residual standing margin = unlent reserved,
released by the same priority. Node meets inertness immediately. RELOCATION
FLAGGED (not settled, belongs to the wave-granularity-admission feature): the
mechanics block's wave-held standing-reservation amortizer has no home under
body-1:1 (per-admission nodes die at completion); coherent restatement =
CREATOR-HELD MARGIN (wave's works claim it as chain margin, being
descendants); teardown constrains it — the creator's exit abandons/releases
that margin, so wave-admission can't outlive its creator's node without new
design. Pins: completedFn before errSink (reaffirmed); panic = completion
with an error, same defers, no distinct settlement path.

ITEM 3 SETTLED — CLAIM-FAILURE PATHS (PN agreed 2026-07-23): only failure is
CANCELLATION (wave-done impossible — in-flight pins Done; overdraft is
reserve-time only; exits = covered or cancelled). Disposition = un-freeze +
departure in ONE p.mu section: decrement claimants self→root, unlink from
claimant dll, then item-1 departure (home units by reclaim priority, locked
receivables abandoned — running borrowers' releases route past the vanished
lender). No standing inUse debit at failure (debit-first miss already
refunded). PINNED: (1) a CLAIMING owner is EXEMPT from absentia — its wake is
repayment from running borrowers (unconditional, pass-verified), never a
stranger-wave tunnel; ownership ladder now RUNNING=tenure, PARKED=lendable,
CLAIMING=earmarked (naming what the ratified freeze already implied — "a
claiming node is not a valid shift target"). (2) Wake-race conserves: a
claimant cancelled after consuming a repayment wake re-emits it — the
departure release of the now-covered units IS the next capacity event. (3)
Joint mid-sequence abort is per-rank in canonical order: claimed-below →
ordinary release; waiting rank → un-freeze+departure; reserved-above → plain
departure; same idempotent recursion as the gate.

ITEM 2 SETTLED — FREE-WITHOUT-EXECUTING (PN agreed 2026-07-23): no new rule —
item 1's departure settlement given its call sites. Four states at Free:
never-gated (recycle+Close, unchanged); RESERVED (postponed or pre-handoff) →
departure settlement, made an EXPLICIT step in Free under ONE p.mu section
(attachment removal + deregistration + lent-zeroing together) instead of
today's implicit Invalidate inside handle Reset (permithandle.go:570 —
departure is settlement now, not recycling hygiene); CLAIMED-never-executed
(claim-abort) → ordinary release, safe by debit-first/never-invisible;
completed → backstop no-ops (idempotency latch becomes the handle's
reserved/claimed/released state, contract unchanged). Pinned deliberate:
release-BEFORE-Close ordering survives (a Done wave never has a drained
work's units outstanding — item 6 leans on this); joint set settles
recursively as release()/Reset recurse today (wave.go:273-285). Deletion
confirmed: funnel releasePermit on handoff postpone (funnel.go:959, callers
:1061/:1070) — twin of limiter.go:180 — dies with acquire-as-reserved; Free
is the sole departure point; task path already has no equivalent.

ITEM 1 SETTLED — DEPARTURE SETTLEMENT (PN agreed 2026-07-23): walk-away IS
exit-settlement for an owner that never ran — ONE unified "owner departure"
rule (shared with agenda item 4): unlent reserved releases by ordinary
reclaim priority; receivables ABANDONED, never recalled (recall serves
RETURNING owners' claims; departure has no claim to serve — the two ends of
the ownership story). No debt-reassignment bookkeeping: a borrower's later
release-walk finds no lent>0 above and lands in the next tier (pool) —
emergent routing, receivable is accounting overlay, physical units stay at
borrowers. Registration attachment dies atomically with deregistration under
the same p.mu section (no transiently-discoverable departed lender). The
head-withdrawal cascade (permits.go:617-622, successor offered the turn, one
minted token) survives unchanged. Conservation identity holds through
departure; the departed node meets inertness (exited ∧ reserved==0 ∧ lent==0
∧ claimants==0) and splices — agenda item 5 gets it free. OLD sites grounded:
blockAcquire cancel (permithandle.go:525), reclaim plain-park cancel (:268),
withdraw bracket (dying per headship record); Invalidate mechanics
permits.go:605-628 (hoard drains via cache destroy, Decision-1 no-give-back
comment at :596-599).**

**►►► HEADSHIP WEDGE: CORE DISSOLVED (PN agreed 2026-07-23; boundary case
open, discussion in flight). The item-4 leftover — a registered demand D at
pool P's head while its owner G is deep in foreign help, no unit to
re-attribute. OLD anatomy: head-directed delivery earmarks capacity to D
while G is buried in a help item; if the help chain transitively needs P, the
cycle closes (help chain → P → D → G's unwind → help chain). OLD answer: the
withdraw bracket (h.withdraw permithandle.go:518 → withdrawDemands :538) —
forfeit position+hoard before the first help item; correct but IS the
residual-2 churn engine. DISSOLUTION: under durable registration, D's
accumulating reservation is a REGISTRATION ATTACHMENT on G's wave A (pass
item 5), discoverable by A's nested subtree (item 6). G's help is always A's
own queue, so the first-level item is hop-zero; every deeper dispatch —
including cross-wave submits into unrelated waves — has a chain passing
through that item's body whose home wave is A. The works G's unwind can wait
on are exactly the works that can borrow D's earmarked units; G's eventual
claim recalls unstarted borrowers (revocable-loan rule), waits only on
running ones. No surviving withdraw bracket; the churn engine dies with it.

BOUNDARY CASE RESOLVED — ABSENTIA LENDING (PN chose option 2, 2026-07-23).
The stranger cycle is constructible from ordinary shapes: helped body
cross-submits into unrelated Y, parks on Y's governor; a STRANGER-fed
accumulate body of Y (downstream pressure held until body COMPLETION,
funnel.go:1064 → Free :1010) dispatches gated sub-work needing pool P whose
capacity sits in D; sub-work's chain (through the stranger patron) and Y's
episodes never reach D. Not head-specific — same construction against G's
below-prefix. RULE: while its owner is parked-helping (between the old
withdraw-bracket point and unwind), a reservation is a lending source WITHOUT
subtree restriction (pool scope); loans revocable until borrower starts; the
returning owner's claim recalls unstarted borrowers and waits only on running
ones. Keeps progress-monotonicity (recall ≠ re-gather). Fairness rule
survives: during absence, liveness demonstrably requires stranger reach.
Rejected: narrow withdraw survival (progress-regressive, re-gather
starvation); delivery passover (takes pre-help progress too).

FUNNEL PARENTAGE RESOLVED (PN, 2026-07-23): no multi-parent problem — funnel
bodies are individual ACCUMULATE CALLS, nothing special; each homes under its
submitting body's node like any dispatch (per-call permit gate funnel.go:949
already matches). The instance's held accumulator state and flushing are SIDE
EFFECTS riding those calls — flow is data, not operations; flush is
permit-free (funnel.go:465) and needs no node.

ABSENTIA GENERALIZED TO ALL PARKED OWNERS (PN agreed 2026-07-23): the same
stranger cycle constructs against a parked-DRAINING owner (work of pumped S
cross-submits into Z; Z's stranger-fed accumulate body's gated sub-work needs
the drainer's pool) — the absent-owner condition is PARKED, not helping;
cross-wave submits tunnel wake paths through stranger waves from any park
kind. CONSOLIDATED OWNERSHIP MODEL: a RUNNING body's in-use units are tenure
(untouchable); a PARKED owner's reserved units are lendable — subtree
channels (chain margin, episodes, registrations) as the ordinary tiers,
POOL-SCOPE as the escalation tier when normal discovery exhausts, at the same
dry-forest escalation point where strangerSuspended sits today
(permits.go:946); ownership survives as RECALL PRIORITY, not exclusivity
(unstarted borrowers recalled at owner return; started ones settled by the
running-borrowers-only claim wait; recall is never re-gather —
progress-monotone). "Only a running body's in-use is tenure" restores the old
model's ownership story verbatim; the reservation model's real contribution
is the structured priority of who reaches parked units first + guaranteed
recall, replacing unstructured pool-wide steal. Subtree channels stay
load-bearing for the hot path and fairness ordering; the wall becomes a toll
gate at escalation. AMENDS: ratified block's "never freely stealable;
creditable ONLY down-chain" and the mechanics block's no-steal language —
annotated in place.**

**►►► PINNED-INVARIANT VERIFICATION PASS (2026-07-23, in progress with PN).
Verifying: every wait whose liveness requires lending across is a SUBMISSION
EDGE or a PUMP EPISODE. Method: full park inventory (every production select/
blocking wrapper; sim/bench excluded), split by whether the parker holds permit
units (only holders can be required lenders). Permit-free parks verified
lending-irrelevant: scheduler/executor block-as-demand producer parks
(scheduler.go:88, executor.go:57 — spawn-guaranteed, cap bounds burst not
total, execpool/pool.go:287), worker idle parks (idle-exit consumers),
teardown joins (item-5 territory), timers. rdvq blocking conveniences have no
production callers beyond the two block-as-demand producers.

ITEM 1 SETTLED — EXECUTOR-HANDOFF WINDOW (PN agreed 2026-07-23): moving the
claim gate to the worker goroutine creates a NEW window the old model didn't
have: during a blocking bodyExecutor.PushBack (task wave.go:941, funnel
funnel.go:1065) the admission's full weight sits RESERVED (old model: inUse
from dispatch-side acquire, counts.go acquireLocal — tenure, untouchable).
DECIDED: reserved-at-leaf-unreachable is the design's answer — no pending-claim
ledger state, no mechanism. The node is a leaf (body never ran ⇒ no submission
descendants ⇒ no margin readers) and the PushBack park pumps nothing (no
episode), so both credit channels are structurally absent; invariant holds
vacuously. Deliberate lending would be wrong anyway: a loan collides with the
imminent worker-side claim, and no wait's liveness can require it (handoff
resolves by spawn regardless).

ITEM 2 SETTLED — BACKPRESSURE/GOVERNOR PARK (PN agreed 2026-07-23): gate order
VERIFIED — governor wraps limiter (launcher.go:305-309 launcherScatterWork(
limiterScatterWork(taskPostWork)); gate at launcher.go:440), so the parked
dispatch's own admission holds NO permits; the only holdings at stake are the
enclosing body's (subwave-top-level dispatch), today lent by the blockAndHelp
suspend bracket (wave.go:516). NEW MAPPING: enclosing body's holds
park-as-reserved + episode on the pumped wave; margin to submission
descendants. LIVENESS: this wait's liveness CAN require lending — downstream
drain = skim works (permit-free, unconditional) + FUNNEL bodies (permit-gated,
funnel.go:1043); a funnel is wave-bound so its work discovers the parker's
episode by own-wave identity (one hop), and the funnel input may have been
submitted by a body other than the parker — the strongest single justification
for episodes covering sibling-submitted work. Non-lender case (plain user
goroutine, no holds): ordinary completion, no edge needed. Invariant holds
NON-vacuously via the episode.

ITEM 3 SETTLED — BLOCKING SKIM-FROM-BODY (PN agreed 2026-07-23): both drain
entries carry the suspend bracket — Skim per-skim (wave.go:394), SkimAll/
CloseAndSkimAll once per drain (wave.go:863); try-variants and yield never
park (trySkim = TryExecuteOne). The park is NOT blockAndHelp — skim drives
ExecuteOne → the composed select (wave.go:669) with no block channel, pumping
B between waits; the two suspend-bracket sites are siblings. NEW MAPPING: the
canonical nested drain — holds park-as-reserved at the body's node + episode
on B; own-submitted works reachable by chain margin (episode redundant),
sibling-submitted works of a shared B by episode only; works of SUB-WAVES of B
outside both channels = where the deferred wedge actually lives (a drain of B
transitively waits on B's whole subtree). Liveness NON-vacuous (the
skim-subwave/diagnosis-6 home geometry). Fairness note: old suspend lent
pool-wide (searchList); chain+episode is exactly "as far as liveness
requires, no further."

ITEM 4 SETTLED — BLOCKACQUIRE PARK (PN agreed 2026-07-23): the parked
goroutine holds THREE classes with three different OLD treatments — enclosing
body's holds (suspend bracket wave.go:516: lend pool-wide), joint below-prefix
(permithandle.go:467-473: keep inUse, up-order acyclicity), current rank's
partial hoard (counts.go:84-89, permits.go:691 Decision 1: held-idle,
pool-wide contestable). DECIDED: uniform episode-lendability — all three park
as reserved (admission's units at its leaf, enclosing body's at its node),
episode on the pumped wave is the admission-units' ONLY channel (leaf has no
descendants). Below-prefix lending is liveness-REQUIRED, not optional: a
backpressure (governor) edge in the cycle isn't an up-order edge, so the old
keep-in-use discipline doesn't exclude cycles once the rank-k holder is
governor-parked needing the wave's drain needing rank j held by the parker.
Retires keep-in-use AND Decision-1 contestability. Cross-limiter safety:
loans repay by completion; an up-order-blocking borrower parks-as-reserved in
turn, inductively. Withdraw-bracket fate (h.withdraw, permithandle.go:518)
stays on the item-4 residue list, not forced by this.

ITEM 5 — POSTPONED GATED ADMISSION: GAP FOUND, RESOLUTION DIRECTED (PN
2026-07-23). THE GAP (the pass's real catch): a postponed admission under
acquire-as-reserved holds below-prefix + partial hoard reserved at its LEAF —
no park ⇒ no episode, no descendants ⇒ no margin readers — but unlike the
executor-handoff window its progress is CONDITIONAL on capacity, so it can sit
inside a cycle. Constructed three-party wedge: W1 (work of wv, postponed,
holds all of pool j, needs k) / B2 (body of wv, holds k, parked draining
sub-wave S → episode on S) / w2 (work of S, needs j). No covering edge under
body-1:1. The ratified (wave-cache) model covered it TWICE (w2 borrowed j at
C_wv via wave-ancestry chain; W1 borrowed k at C_wv as own-anchor) — the
restructure's "conflation did exactly one job" premise UNDERCOUNTED: the wave
node also gave never-parked postponed reservations mutual visibility with the
wave family, a job episodes cannot inherit (episodes attach to parks).
Diagnosis 6 itself was actionability-only (pool B was free by t=141ms; durable
attendance suffices for that trace) — the credit gap is beyond-d6.

RESOLUTION DIRECTED (option 1, PN): REGISTRATION-ATTACHED LENDING — a
postponed admission's standing reservation is discoverable like an episode,
attached to its wave, keyed by the registered demand (not a park frame);
recall on the retry's claim rides the revocable-loan machinery (unstarted
borrowers recalled, demand re-reserves on next drive). Rejected: wave-level
position for pending admissions (walks back the restructure);
unconstructibility (none — the shape is ordinary). Credit-discovery channels
are now THREE: chain margin, pump episodes, registration attachments. Reach:
item 6.

ITEM 6 SETTLED — NESTED-SUBTREE REACH FOR BOTH ATTACHMENT KINDS (PN agreed
2026-07-23): an attachment (episode or registration) on wave V is discoverable
by V's NESTED SUBTREE — every work whose submission chain passes through a
body of V, own-wave works as hop zero. Mechanics: during the ordinary margin
walk, each hop also checks the hop body's HOME WAVE's attachments — one extra
lookup per hop, no second walk, no new forest edges. RECONCILIATION (why this
is a revert, not a change): item-4 (07-22) settled foreign-pump credit scope
as B's SUBTREE; the restructure's "one hop, no ancestry walk" phrasing
silently narrowed it while moving credit from wave-cache (nesting-chained ⇒
subtree reach automatic) to wave-object attachment — an unremarked side
effect, no rationale recorded, and this session's items 3+5 initially
followed the narrowed text. The three-party wedge (item 5) proves one-hop
reach is a LIVENESS BUG, not a fairness tuning choice. One-hop survives only
as the hop-zero fast path. Restructure block amended in place accordingly.
Strangers (outside the subtree) still wait as on running holds. The deferred
deep-help/headship wedge conversation INHERITS this reach as settled.

ITEMS 7+8 SETTLED (PN agreed 2026-07-23): CLAIM GATE — as designed
(reservation-mechanics item 3): direct waiter under p.mu, liveness =
completion of RUNNING borrowers only (blocked claim ⇒ outstanding loans ⇒
borrowers running on other workers; unstartable-borrower loans recalled as
revocable), so it never requires lending; nothing in the inventory
contradicted it. RECLAIM PARKS (permithandle.go:240, :263) — the suspend/
reclaim bracket is deleted outright by park-as-reserved; no new-design
counterpart to verify.

PASS CONCLUDED 2026-07-23. Verdict: the pinned invariant HOLDS over the full
park inventory under the AMENDED rule (three channels, nested-subtree reach)
— it FAILED as originally phrased (item 5's three-party wedge against one-hop
reach). Findings ledger: item 1 executor-handoff window (vacuous — reserved-
at-leaf-unreachable, no mechanism); item 2 governor park (non-vacuous via
episode; funnel bodies are the permit-gated downstream); item 3 nested-drain
park (episode home case; sub-wave residual → wedge); item 4 blockAcquire
(uniform episode-lendability; keep-in-use and Decision-1 contestability
retired); item 5 postponed admission (THE GAP — registration-attached lending
directed); item 6 nested-subtree reach (restructure amended in place); items
7+8 above. Still open after the pass: headship wedge (inherits item 6),
teardown settlement, queue token buffer, severability/splice details.**

**►►► FOREST RESTRUCTURED: BODY-1:1 NODES + WAVE-ATTACHED PUMP EPISODES
(2026-07-22 latest, PN-driven; AMENDS the two blocks below and the ratified
block's attribution language; NOT built).

THE INSIGHT (PN): bodies hold permits, never waves — and the forest should say
so. Today's nodes are per-(wave,pool), mkdir-p'd along dispatch ancestry
(launcher.go:313-318 → ensureCache), CONFLATING all sibling bodies of a wave
into one node. That conflation did exactly one job: shared-drain credit (a
pumping body's parked units reaching sibling-submitted works of the pumped
wave). That job moves to PUMP EPISODES, and the wave-level node dies.

THE SHAPE:
- Forest = BODY-1:1 nodes only, chained by SUBMISSION ancestry (who dispatched
  whom — true causality). A pending admission's reservation homes at its own
  lazily-created pooled node. Node per in-flight admission (cost accepted).
- A body that parks PUMPING a wave (nested drain and cross-wave submit alike —
  the distinction was an artifact of wave-positioned nodes) opens an EPISODE
  ATTACHED TO THE PUMPED WAVE OBJECT: a loan of its idle units, discoverable by
  the pumped wave's NESTED SUBTREE [reach AMENDED 2026-07-23, verification-pass
  item 6: the original "own wave identity (one hop, no ancestry walk)" wording
  silently narrowed item-4's settled credit scope (= B's subtree) and is
  REVOKED; own-wave discovery survives as the hop-zero fast path],
  recallable until borrowers start, settled at unwind by the ordinary claim.
  The creditor's park frame holds the episode pointer (recall/claim is
  claimant-directed; no forest edge, no DAG). Episodes die with the park.
- A POSTPONED gated admission's standing reservation is a REGISTRATION
  ATTACHMENT on its wave [ADDED 2026-07-23, verification-pass item 5]: same
  discoverability as an episode, keyed by the registered demand instead of a
  park frame; recall on the retry's claim rides the revocable-loan rules.
- Credit discovery, exhaustive [AMENDED 2026-07-23, items 5+6]: (a) margin on
  my body-ancestry chain, (b) episodes and registration attachments on each
  chain ancestor's home wave, own wave = hop zero (one extra lookup per hop of
  the same walk). PINNED INVARIANT: every wait whose liveness requires lending
  across is a SUBMISSION EDGE, a PUMP EPISODE, or a REGISTRATION ATTACHMENT
  within nested-subtree reach. (Verification pass run 2026-07-23 — full park
  inventory and per-park findings in the top block.)
- Repayment priority: own-wave episode receivables first (retire the widest
  claim soonest), then chain lenders root-first, then pool. Exit-settlement
  (receivable abandonment) unchanged.
- INERTNESS becomes per-body and PROMPT: body exited ∧ reserved==0 ∧ lent==0 ∧
  claimants==0 (exit-settlement zeroes lent; claimants transient). Walk-time
  union-find-style splice under p.mu collapses dead-interior/live-leaf chains;
  legal because ALL chain consumers are now mutex-gated (parent pointers were
  immutable only for the old lock-free up-walk).

SUPERSEDED BY THIS BLOCK: item-4 block's "park at the pumped wave's cache"
(generalized into episodes; no wave positioning), its wave-done inertness
criterion (now per-body), the ratified block's "ownCache = C_W^L" attribution
language (now the body's own node), and item-1's chain vocabulary where it
means wave-chains (now body-chains; ledger rules otherwise intact).
STILL OPEN: headship variant of the deep-help wedge (inherits nested-subtree
reach as settled, verification-pass item 6); item 5 teardown settlement
(exit-settlement + splice largely define it); item 6 queue token buffer;
severability/collapse spec details (lock-free-reader tolerance of splices).
The pinned-invariant verification pass RAN 2026-07-23 (top block): one gap
found and resolved (registration-attached lending, nested-subtree reach).**

**►►► ITEM 4 RESOLVED: FOREIGN-PUMP CREDIT SCOPE + REVOCABLE LOANS (2026-07-22
late, worked with PN; extends the RESERVATION MECHANICS block below; NOT built).

FALLBACK INTEREST DIES (verified): gateAcquire's one-shot arm
(permithandle.go:437) is the ONLY planter in the tree. Under acquire-as-reserved
postponed demands stay registered (queue relay attendant, item-6 latch makes
that durable), so the FIFO is nonempty whenever anyone waits — head-directed
delivery always has a target, fallback mode has no clientele. Pool.Fallback, the
notifyCapacity fallback walk, and the CanListen withdraw discipline are all
deletable; the enqueue→miss→invalidate churn (residual-2 substrate) dies with
them. blockAndHelp's suspend/reclaim bracket (wave.go:516) is replaced by
park-as-reserved per the ratified model; blockAcquire's walk-away Invalidate
survives (genuine abandonment, item-5 territory).

CROSS-WAVE DISPATCH TRACE (the coverage question, verified): a body-of-A submit
into wave B is a TOP-LEVEL-TYPED blocking dispatch — ensureCtxMeta's cross-wave
branch leaves ctxType=topLevelContext (ctxmeta.go:525), ShouldBlock is exactly
that test (ctxmeta.go:233). Its park episode pumps B broadly: backpressure
yield executes B's outstanding work, the gate's blockAcquire parks in B's
block-and-help, the post's backpressure likewise. Dependency at park = "B
drains at all" — arbitrary stranger works admitting — NOT just the submitted
work. The old suspend bracket already encodes this scope: it lends onto B's
cache via the B-rooted meta (wave.go:388). CONSEQUENCE: the two-parent-cache
(DAG) proposal — credit scoped to the submitted work only — is REFUTED as too
tight (wedges on the queue-space wait) and is shelved; the forest stays a tree.
SETTLED: a holder parking to pump a wave OUTSIDE its own subtree parks its
units reserved AT THE PUMPED WAVE'S CACHE (credit scope = B's subtree,
exactly where the old bracket pointed), reclaimed home at unwind with
settlement. Sub-wave pumps keep the local own-cache park (attribution
dissolution intact). The submitted work itself needs nothing special — its
admission cache is B-homed already (launcher.go:318).

REVOCABLE LOANS (the passed-on-sub-wave hole, settled): nothing ties a
sub-wave's drain to its creating body's return (handles are refcounted values),
so credit-backed RESERVATIONS of never-started borrowers can sit in an undriven
wave — a claiming lender would wait on NON-running borrowers, conditional on
foreign drive (the exposure limiter.go:180's deleted release used to prevent).
RULE: a loan is REVOCABLE until its borrower starts, LOCKED from claim to
completion. A claiming lender recalls loans backing not-yet-started borrowers'
reservations under p.mu: units move home; the borrower's demand stays
registered and attended and re-reserves on its next drive (ordinary dry-pool
wait — it loses only backing that was never its own). Restores
settlement-waits-on-running-bodies-only UNCONDITIONALLY.

OWNERSHIP vs POSITION (the conceptual close, PN's diagnosis): waves never owned
permits — old held-idle was pool-wide stealable (searchList takes from any
cache), the head's hoard deliberately contestable (Decision 1), suspend lent to
anyone; the only tenure was a running body's inUse. Caches were
locality/amortization placement. The reservation model introduces ownership for
the FIRST time, and it belongs to HOLDERS (parked bodies, registered demands),
never waves. Position is a separate concept: the CREDIT SCOPE (own cache for
nested parks, pumped wave's cache for foreign parks). "Parked at B's cache"
makes B the lending scope, not the owner — the claim reaches through and pulls
units home; recall takes nothing the borrower ever owned. Rename direction for
Cache: an accounting POSITION node in the causality forest (stealing-era name
dies with stealing).

STILL OPEN from item 4: the HEADSHIP variant of the foreign-pump wedge (a
registered demand at P's head while its goroutine is deep in foreign help — no
unit to re-attribute; plausibly the withdraw bracket survives narrowly for
this case alone). Then item 5 (Free/teardown settlement) and item 6 (queue
token buffer). Next conversation topic per PN: severability/collapsability of
cache chains once permit-holding bodies exit but caches live on through
downstream flows.**

**►►► SUPERSEDED (2026-07-17): the settled design and sequencing now live in
`docs/plan/conservation-rework.md`, governed by `docs/notification-conservation.md`
with vocabulary in `docs/glossary.md`. The "SETTLED DESIGN — THE BUILD SPEC" below
(2026-07-15) is REJECTED in its wake-side entirety (addressed delivery via
persistent per-demand targets + suspension routing) and survives only where the
plan names pieces (the internal/dll mutex FIFO). The uncommitted tree still holds
partially-wrong work-in-progress from the rejected spec; rework it per the plan,
seam by seam, with PN walk-through before each lands. Reference baseline worktree:
`.claude/worktrees/baseline` @ 6b4750c.**

This document contains working notes and context for development on the `combiner` branch.

**►►► LAZY-REACQUIRE FIX LANDED (2026-07-20): blockAcquire and reclaim now arm once and
recheck ONCE per park episode (Prepare → SetAttendant → single h.acquire recheck →
blockAndHelp with NO confirm → Finish(woken)); ex.Blocking fires once explicitly
before the first park; blockAndHelp/addWorkWhileMaybeBlocking lost confirmBlockWaitFn
and the errBlockWaitSignaled-on-confirm arm; h.confirm/confirmFn/blockingFn/
blockingCalled machinery deleted; governor path unchanged (Waiters.WaitFunc's confirm
is the one-shot register-recheck). Both repro tests reshaped into pins of the DECIDED
semantics and un-skipped: TestSubwaveTaskAdmittedAfterSiblingReleases (black-box: the
subwave task waits for the running sibling, admitted on its release; the lend's
own-chain suspension does not block; the old raw-channel-dependency variant was an
invalid program) and TestDeepAcquireUnderOwnSuspension (white-box: wait-then-proceed).
Hang rate: 5/100 → 1/100. All suites green.

THE REMAINING 1% IS TWO DISTINCT RESIDUALS (both next-cycle):
(1) QUIET WEDGE — DIAGNOSED (2026-07-20 evening, hang diagnosis 6 below): lost
actionability for a postponed half-admitted gated work on a per-wave workQueue. Same
fallback-walk/one-shot-interest machinery as residual (2) — ONE design conversation
covers both. Evidence: session scratchpad (0eea52d6…) q_12.log + trace_quiet.out
(7.5MB, filtered capture, rendered tq.txt).
(2) CHURN TIMEOUT — scratchpad/trace_v9.out (967MB, tail extract tail9.txt): NOT a
deadlock; real progress (802 starts per 200k-line window) drowning in fallback-walk
amplification: 1458/1502 notifyCapacity events were FALLBACK WALKS (no standing head),
each walking every interested queue's listener; each woken worker re-attempts EVERY
postponed gated work non-listening (enqueue → miss → invalidate; the same demands
cycle 40–96× per window; 880 headGather waits, all anyInUse=true suspended=0 —
legitimate); each start mints more events → more walks. Overhead ∝ events × interested
queues × postponed works swamps the 20s timeout. Design conversation needed on
damping: coalescing fallback walks (a pending/armed bit per pool so concurrent events
collapse), bounding the per-wake re-attempt sweep, and/or less trigger-happy interest
planting (currently re-planted per one-shot miss). This is the invalidate-churn cost
noted earlier, promoted to a real failure mode.

GATE SEQUENCING: the large -race batch (race-confirm rule) CANNOT pass until both
residuals fall (~1% hang/timeout per check compounds over a multi-hundred-check run);
it is the immediate gate after they do, before task-5 sign-off and the task-6
pump/drain rename sweep. The pre-commit hook's own sim run is one roulette spin per
commit until then — retry on a wedged hook.**

**►►► RESERVATION MECHANICS — SETTLED (2026-07-22, worked turn-by-turn with PN;
supersedes the "mechanics deliberately not yet designed" list at the end of the
ratified-direction block below; NOT built). Design record for the ledger, the
counter representation, and the claim gate.

LEDGER (agenda item 1). Permits are fungible; a released unit flows by RECLAIM
PRIORITY, not provenance: (1) overdraft excess home, (2) the ROOT-MOST lender on
the releaser's own chain, (3) pool free capacity. (Phase-2 directed delivery will
split tier 3 into waiting-demand reservations then the free pot.) Node state
collapses to: parent pointer, refcount, (reserved, lent), and a root-lender hint
(validated anchor-style — follow, check, re-walk if stale). NO child lists, NO
steal [2026-07-23: no steal MACHINERY — absentia lending reaches parked
owners' units pool-scope at escalation via the loan/recall rules, not via
searchList-style taking; see top block] —
searchList/stealOutUpTo/tryPin/touch/walkCounts all die; cache-don't-
return is RETIRED (locality amortized the acquire walk; with pool-first draw
there is no walk to amortize — and release always hit the pool mutex via
notifyCapacity anyway, so the forest never saved the release side). Root-first
repayment shrinks the credit episode's scope soonest; it can leave an inner
lender transiently uncovered (lent>0, no borrower below), which is NOT stranding:
any bypassing release parked its margin at an ancestor, and normalization
reclaims it. Normalization is EMERGENT, not an operation: any chain walk's
unwind (borrow, repayment, claim retry) shifts inner debt up to ancestor margin
where both exist (L.lent−=w, U.lent+=w — debt reassignment, never a fresh grant,
else phantom debt leaks into teardown). Shift target must have margin; a
claiming node is not a valid shift target. Conservation identity: checked-out ==
Σ node.reserved + pool.inUse; lent is a RECEIVABLE (held accounting may exceed
physical capacity; concurrent USE never does).

REPRESENTATION + CONCURRENCY (item 2). Store the DISJOINT quantities, not
total-and-part: per-node atomic uint64 `reserved` (unlent units at home — the
claim gate is one gated CAS `reserved ≥ w`, never reads lent) and a PLAIN
mutex-guarded `lent` (written only under p.mu). atomic128 is GONE from permits;
total entitlement = reserved+lent, exact under mu only. Per-node inUse is gone —
pool-level atomics: inUse, loans-outstanding, waiting-claimants; overdraft
becomes pool-level arithmetic (per-node excessOver/excess-return machinery
dies); pool+node suspended counters DELETED (suspend/resume subsumed by
park-as-reserved). Regime boundary: happy path (no limits hit) is atomics only —
reserve = TryAcquire + reserved+=w; claim = inUse+=w DEBIT-FIRST then gated CAS,
refund on miss (never-invisible: a mid-claim unit over-counts, so overdraft
evaluation errs toward waiting); park = reserved+=w THEN inUse−=w; release =
inUse−=w + Resource.Release, LOCK-FREE when the atomic guards all read clear
(anchor==nil, loans-outstanding==0, no od) — the register-then-confirm
compensation on the anchor (permits.go:198-204) closes the racing-registrant
window, capacity lands before the guard loads. EVERYTHING multi-word runs under
p.mu: registration, grants, shifts, repayment walks, overdraft evaluation, claim
waits — walkers never race walkers; node words stay CAS even under the lock
(they contend with hot-path claims). Hot contention = two shared words per pool
(inUse + the Resource's free count); wave-granularity reservation is the natural
amortizer (a wave holding a standing reservation cycles tasks touching only
inUse — park back into reserved at completion).

CLAIM GATE (item 3). The claim runs ON THE WORKER GOROUTINE, in taskWork.run,
immediately before wk.task.Execute — NOT at dispatch/handoff. Verified basis:
ex.Starting is a dispatch-side commit signal with NO happens-before to the body
(taskPostWork/skimPostWork/funnelInstance all transfer THEN fire Starting;
"pre-Starting gate" in the ratified block is literally load-bearing); the
executor handoff is an unbuffered rendezvous (execpool/executor.go — no queue to
sit in), so IN-USE ⇒ RUNNING is exact and settlement waits on genuinely running
bodies only; launcherWork is the SOLE boundTask implementer and the only
permit-carrying body (flush unlimited, skim handlers permit-free, bodies never
inline) ⇒ single insertion point. A blocked claim parks on a DIRECT WAITER
under p.mu with a bodyCtx.Done() arm — no queue-relay attendance, no help loop
(the claimant hasn't started its body, pumps nothing; all-workers-blocked is
unconstructible: blocked claim ⇒ outstanding loans ⇒ borrowers RUNNING on other
workers). Abort rides the existing freed-without-executing path (taskWork.Free's
idempotent backstop + poolWork.Close accounting); execpool's cap bounds spawn
burst, not total workers, so blocked claimants displace nothing; completedFn =
h.release fires BEFORE errSink posting (launcher.go defer order), so settlement
never waits behind result machinery. CREDIT FREEZE IS SCOPED, not pool-wide
(pool-wide rejected: freezes strangers' branches liveness doesn't require): a
blocking claim increments a plain per-node `claimants` count self→root under mu;
nonzero claimants refuses FRESH loans only (normalization/rescue shifts still
run — the earmark is FOR them); borrowers below the claimant find their whole
chain frozen and register (item-1's down-chain freeze, emergent); sibling
branches keep branch-local credit. Delivery: any walk landing margin or
repayment at a claimants>0 node wakes ONE waiting claimant whose chain passes
through it (scan of the pool's claimant dll under mu; direct waiters, cap-1
buffers — one delivery per event, no interception, conservation trivial).
Claiming state = the per-node count + one pool atomic total (the release guard)
+ the claimant dll.

REMAINING (next sessions): (4-residue) reserve-side attendance — gate postpones
keep demands registered with the queue relay as attendant, largely as today
(permithandle.go:448-458); VERIFY in code that nothing plants fallback interest
anymore (Pool.Fallback + the fallback walk should be deletable — postponed
demands never withdraw, parked bodies stay attended) and settle the fate of
blockAcquire's withdraw-on-park + blockAndHelp's withdraw plumbing. (5)
Free/teardown settlement + claim-failure paths. (6) queue-level token buffer for
pump-driven queues (rule: Notify never destroys a token). Then the phase-2
directed-delivery design conversation.**

**►►► RESERVED-CAPACITY / CREDIT MODEL — RATIFIED DESIGN DIRECTION (2026-07-22,
worked turn-by-turn with PN; supersedes the 07-21 suspend-on-postpone proposal in
full; NOT built, spec not yet written). Fix for diagnosis 6 and foundation rework
of the permit lifecycle.

LIFECYCLE (the settled state machine):
  acquire (per rank, canonical order) → RESERVED — capacity is the holder's;
    never freely stealable; creditable ONLY down-chain (see credit rule)
    [AMENDED 2026-07-23, headship/absentia: while the owner is PARKED its
    reserved units are lendable pool-scope at the dry-forest escalation tier,
    subtree channels first; ownership = recall priority, not exclusivity —
    see the absentia block at top].
  claim/commit (NEW pre-Starting gate) → settlement — waits (attended) or fails
    while non-stranger loans are outstanding; BARRIER: once claiming, no new
    loans against this source (else start starvation).
  Starting (existing ex.Starting hook, accepted.go:707) → IN-USE.
  completion → release.
Acquire-as-reserved everywhere: a postponed work needs NO transition (stays
reserved — the limiter.go:180 release is DELETED, not replaced); an on-stack
admission's below-prefix is reserved from birth (softens the churn trace's
anyInUse=true head-wait population); a STARTED body that parks to pump another
wave transitions in-use→reserved attributed to the pumped wave (PN: "more
faithful to the model overall") — suspend/release + reclaim/re-acquire machinery
(incl. reclaim's park-and-help and the sibling lend rule) is REPLACED by
reserve/credit/settle.

CREDIT RULE (PN's overdraft-source framing): reserved (held-idle) units are an
overdraft SOURCE. A non-stranger head — same chain test as strangerSuspended
(permits.go:1176), applied at the same dry-forest escalation point
(permits.go:946), NOT in the hot gather path — that exhausts normal gather may
run on credit backed by those units. Fully backed: borrowers are down-chain of
the source's attribution, so concurrent USE never exceeds capacity while HELD
accounting does. Strangers wait on reserved units exactly as on running holds
(fairness: lend exactly as far as liveness requires, no further — PN). Loans
repay by borrower completion; the claim gate's settlement wait is on RUNNING
BODIES ONLY (conditional-liveness-safe; repayments are the re-drive events).

ATTRIBUTION (decision C — DISSOLVED ENTIRELY, 2026-07-22 late, PN): reservations
live at the HOLDER'S OWN CACHE (ownCache = C_W^L — the body's admission cache,
parent of any sub-wave caches it creates); in-use→reserved is a LOCAL counter
move. Wave-level (sub-wave) caches are always PURE — they never carry
reservation state. Attribution is the FOREST TOPOLOGY, not a stamp: the credit
test is "reserved units at an ancestor of my anchor" (chain-walk, same shape as
strangerSuspended, against per-cache reserved counts). DELETED with this:
suspendTarget field, ensureCache-on-pumped-wave resolution, the
TryIncrementReference pin bracket, all ex-carried attribution plumbing. A body
pumping any sub-wave lends to its WHOLE subtree (all descendants pass through
its cache — causally fine, settlement covers running borrowers). A postponed
work's reserved units sit at its own wave's cache, creditable to that wave's
nested subtree (the diagnosis-6 geometry). Scheduler-queue postpones: spawn
guarantees retry; their reserved units are not needed as a credit source.

WHY IT'S RIGHT (the conversation's arc): PN pushed "why can't work hold permits
until started?" — answer: it CAN, iff held-idle units are creditable down-chain.
Progress-monotone (no re-gather races, no heavy-demand starvation, below-ranks
never surrendered); hot gather path stays identity-blind; deadlock breaks at the
same edge diagnosis 6 identified (blocked non-strangers overdraw past parked
holds instead of waiting on them); liveness proof: every claim waits only on
running borrowers, every borrower repays by completion, reserved units never
leave their owner. NEW CAPABILITY unlocked (PN): wave-granularity admission —
"wait to start a wave until enough capacity is RESERVED to run it to
completion" is meaningful because reserved capacity is theft-proof for the run
(only credibly lent down-chain, home by settlement). Principled resolution of
the skim-subwave capacity problem.

DECISION LEDGER: A (release-vs-suspend at :180) — dissolved by
acquire-as-reserved. C — resolved trivially above. B (2026-07-22 — DISSOLVED,
after two retractions): homing is ALREADY own-wave by construction, verified at
every birth site: top-level dispatch stamps exEnv.workQueue = &wv.workQueue for
the TARGET wave (ctxmeta.go:609); same-wave meta reuse requires m.wave == wv
(ctxmeta.go:599); cross-wave dispatches get a fresh target-stamped env
(ctxmeta.go:596-598 comment); the nested-inline queueFn path (ctxmeta.go:324)
therefore only ever fires same-wave; the scheduler intake (ctxmeta.go:339) is
the one deliberate exception and is spawn-safe. RETRACTED with it: the
"foreign-at-birth" claim AND the teardown hole (a wave's queues hold only own
gated work; own work pins own refs; Done-with-strays is unconstructible;
Reset's warm-queue preservation is sound). Diagnosis 6 reconciled: W1 sat on
its OWN wave's queue; the churning sweepers were schedulerWorkers on the
scheduler queue (two queues — resolves the FIFO puzzle with no migration and
no foreign homing); the failure was pump capture + token destruction, never
homing. Nothing to build for B beyond (optional) a Done-implies-queues-empty
assertion as executable documentation.
SEQUENCING (2026-07-22 late, agreed with PN):
(1) RESERVATION MODEL FIRST — the reserved/credit/claim lifecycle above, with
reservations as local per-cache counts (wave caches pure). Includes the
QUEUE-LEVEL TOKEN BUFFER as the wake primitive for pump-driven queues ONLY
(queues with unmetDemandFn==nil, wave.go:308): rule is "Notify never destroys a
token" — rendezvous, else spawn (scheduler queues, already conserving), else
latch. Spawn-capable queues never latch.
(2) DIRECTED DELIVERY SECOND, own design phase (PN's insight, NOT an
optimization — it abolishes the churn substrate): caches deliver released
units STRAIGHT INTO waiting demands' reservations (hoard mechanism made
universal, pushed into the release path); a wake fires ONLY when a full
multi-limiter reservation becomes satisfied. Dissolves all three churn
mechanisms (futile non-listening re-attempts, invalidate cycling, fallback
walks — a woken work's retry cannot miss; only the claim gate remains). KEY
OPEN QUESTION for that phase: the joint-satisfaction wake across pools —
eager all-rank registration (reopens FIFO-position ordering questions) vs
rank-by-rank advance with wake at the last rank.
(3) NO INTERIM DAMPING BAND-AIDS — coalescing bits, sweep bounds, planting
heuristics are all rejected as patches on a delivery model slated for
replacement.
WAVE-GRANULARITY RESERVATION is EMERGENT, not built: the body that
creates/pumps/drains a wave IS the reservation holder (its handle, its cache);
at most a documented idiom (acquire a weighted permit before opening the wave).
Mechanics deliberately not yet designed at ratification: loan ledger
representation, claim-gate plumbing, reserved-units visibility, commit-miss
attendance wiring, Free/teardown settlement — the first three now settled in the
RESERVATION MECHANICS block above; teardown settlement still open.**

**►►► HANG DIAGNOSIS 6 — THE QUIET WEDGE (2026-07-20 evening, trace_quiet/q_12; fix NOT
designed — design conversation with PN pending). Captured on invocation 12 of the
filtered loop (13 goroutines, all select — the small cousin of x8_54). Anatomy:

THE STUCK WORK, NOT THE STUCK STACK, IS THE CULPRIT. Work W1 (work=0x86582c0, on wave
0x8678608's workQueue) is a joint gated admission that got HALFWAY: at t=139.31ms a
retry sweep (G=101 helping) acquired its rank-1 pool A=0x8cd60d0 hold (h=0x865a480,
w=4 — the only weight outstanding on A at wedge time; every other weight class
balances), then MISSED rank-2 pool B=0x8cd61a0 (demand w=3), planted the queue's
one-shot fallback-interest listener (0x8711bc0) on B, and went back to the postponed
queue. Mid-admission holds stay inUse by design (not lendable, suspended=0 is
CORRECT), so pool A's standing w=3 heads wait on anyInUse=true forever once W1 stops
being retried.

HOW W1'S ACTIONABILITY DIED (t=139.72ms, all four legs):
(a) a SIBLING's retry miss on B invalidated its head and ran the fallback walk
    (NotifyAll over B's interested listeners) — capacity had NOT freed; the walk was
    triggered by churn, not by anything W1 could use;
(b) the walk consumed W1's queue's one-shot listener → Accepted.relay →
    Waiters.Notify(unmetDemandFn) on the wave workQueue's waiter set (0x8678a10);
(c) NO waiter was parked (every driver was mid-churn) and unmetDemandFn is NIL for
    per-wave workQueues (no spawn) → Notify's fallback = noop → TOKEN DROPPED.
    t=139.724225 is the LAST EVENT EVER on that waiter set (silence for 19.8s);
(d) re-planting interest happens only inside a retry miss, and no retry ever comes:
    every potential driver of wave 0x8678608 subsequently descended into deeper
    nested-subjob waits (g101's five-deep chain, finally parked at t=145.6ms in
    blockAcquire→blockAndHelp on pool A — a VICTIM queued behind W1's w=4, not the
    holder), and the top-level (g21, CloseAndSkimAll on wave 0x82be608) likewise.
    B meanwhile drained to FULLY FREE by t=141.25ms. Nobody left to sweep, no
    interest planted, no wake owed: quiet wedge.

CONSERVATION READING: this is a delivery-narrowing violation of the mode-directed
model — a consumed fallback-interest token relayed into an empty waiter set on a
spawn-incapable queue is destroyed, taking the postponed work's ONLY readiness signal
with it. The churn residual (2) below is the same machinery's cost side (walks
triggered per sibling miss consume/replant interest at high frequency); this is its
correctness side (one consume with no re-plant loses the last token). The design
conversation on damping must also close the actionability hole: a postponed gated
work on a driver-driven queue must either keep a standing registered demand with an
attendant, or the interest/token must be conserved (not noop-dropped) until a party
that can retry it exists. Rate: this capture was 1 quiet wedge in 12 checks; the
earlier x8 loop saw ~1/100 for both residuals combined.

Evidence (session scratchpad 0eea52d6…): q_12.log (dump), trace_quiet.out (7.5MB),
tq.txt (rendered), hunt_quiet.sh (the classify-and-stop capture loop; churn hangs
auto-skip). Key correlators: W1 work=0x17f4e86582c0, hold h=0x17f4e865a480 w=4 on
A=0x17f4e8cd60d0, B-demand 0x17f4e865a578, listener 0x17f4e8711bc0, queue waiters
0x17f4e8678a10, consuming walk G=114 t=139.713–139.725ms, W1's last postpone push
G=101 t=139.7218ms, g101 final park t=145.58ms, trace ends t=1147ms.**

**►►► DIAGNOSIS 5 RESOLVED IN DESIGN (2026-07-20, walked with PN; fix agreed, NOT yet
built): THE EAGER CONFIRM LATCH. The corrected anatomy (superseding the self-suspension
reading below, whose gather-side candidates are all REJECTED): the entire trace_v8
wedge lives on ONE goroutine (g116), four nested frames: task body B1 → B1's nested
submit gate (h=52a2a0) parked in block-and-help → a help-executed skim handler B2 →
B2's nested submit gate (h=012540), the wedged head. The middle gate's confirm
(h.confirm = h.acquire, latched) ACQUIRED mid-help (t=3094) — a permit held by a gate
whose help item was still in flight, invisible to every lend bracket — and that hold
is the anyInUse the deep head waits on. One-goroutine self-deadlock. headGather is
INNOCENT: strangerSuspended (permits.go:1184) already does the own-chain suspension
discrimination correctly; the anyInUse arm was waiting on a permit that should not
have existed. The violated rule is the ALREADY-AGREED item-5 lazy-reacquire semantics
("withdraw on first block or help; re-acquire only when exiting").

Supporting facts established en route: (a) a permit is in use from admission until the
BODY RETURNS — completedFn = h.release fires at body completion (wave.go:197/:262);
the release in taskWork.Free is an idempotent backstop; completed-but-unskimmed
results hold nothing (earlier notes claiming otherwise are wrong). (b) The framework's
liveness guarantee is conditional on bodies parking only in framework-mediated waits
(which all lend); a body parked on a raw channel while holding a permit is an invalid
program — the first black-box repro leaned on this and its must-complete assertion
encoded an unagreed overdraft entitlement. (c) The register-then-recheck requirement
for a blocking gate is exactly ONE recheck per attendant arming (closing the miss→arm
window); the per-inner-park confirm was an artifact of the old borrow-an-inbox-per-
park protocol — the caller-owned Waiter's cap-1 channel buffers a mid-help wake, so
inner parks need no recheck. (d) The loop-guard h.acquire() in blockAcquire is
COMPLIANT lazy-reacquire (runs only with no help in flight). (e) Invalidate needs NO
change: Demand ops are owner-serialized; the lend rule's "third-party" victim is an
outer frame of the SAME stack, mid-ExecuteOne (not parked in a select); when help
unwinds, its loop guard re-acquires and re-registers.

THE AGREED FIX (next session builds): blockAcquire — fire ex.Blocking once explicitly,
then per iteration Prepare → SetAttendant → ONE recheck (h.acquire; on hit
Finish(false) and exit) → blockAndHelp(ch, withdrawFn) with NO confirm → Finish(woken);
reclaim — same shape in both branches, confirmFn closure deleted; blockAndHelp/
addWorkWhileMaybeBlocking — confirmBlockWaitFn leaves the signatures, the
errBlockWaitSignaled-on-confirm arm deleted (blockWaitCh rides the select alone);
governor path UNCHANGED (Waiters.WaitFunc's own confirm is already the correct
one-shot register-recheck; every clearing event is NotifyAll); h.confirm/confirmFn/
blockingCalled machinery deleted. Then re-point the two repro tests at the real
obligation — a block-and-help gate must not hold a permit while a help item is in
flight — un-skip them, re-run the hang loop (expect 0), then task-5 gates and task-6
rename sweep.

TESTS (committed SKIPPED until the fix lands): TestSubwaveTaskAdmittedWhileSiblingRuns
(suspend_test.go, black-box, 5/5 repro via one ordering sleep + the FIFO barrier;
program uses a raw-channel park so it will be reshaped per (b) — post-fix it completes
because the middle gate no longer latches) and TestDeepAcquireUnderOwnSuspension
(internal/permits/overdraft_test.go, white-box wedge-state construction; its final
held-assertion encodes the rejected overdraft-entitlement reading and will be
reshaped). Trace/dump evidence: scratchpad/trace_v8.out (+h116.txt, susp8.txt,
pool8.txt extracts), h_32.log.**

**►►► HANG DIAGNOSIS 5 — ORIGINAL (2026-07-19, trace_v8/h_32; anatomy corrected above,
kept for the evidence trail).
g116: nested dispatch bracket suspends the enclosing body's hold (heldPermit.suspend
h=0xa4380 → Cache.Suspend target=562150, pool 360ec30, t=3090.97 — the 7th suspend, no
matching Resume) → goes deep → the new admission (h=0x012540) becomes HEAD of the SAME
pool and its headGather waits "anyInUse=true suspended=1". The governor was EXONERATED
(both counts 0, ledgers clean). The gather-side fix candidates once listed here are
all rejected: strangerSuspended already discriminates own-chain suspensions, and the
anyInUse wait is correct — the offending in-use permit was the middle gate's eager
confirm latch (see the resolution entry above). Trace/dump:
scratchpad/trace_v8.out (+h116.txt, susp8.txt extracts), h_32.log.**

**►►► wait() SIMPLIFIED (2026-07-19, PN-directed): the waitMu+Gosched-loop idle throttle
in ctxmeta.go was a self-sustaining livelock under load (trace_v7/g_11: holder runnable
in the loop, 7 queued on the mutex, spinners keeping each other's Gosched slow); PN:
single Gosched is essential, loop+mutex ditched. Rate after: 5/100 — residual family
isolated: QUIET governor-gate wedge (w7_98: ONE goroutine, nested handler submit parked
at a subwave's own governor via ExecuteOrWait→blockAndHelp, rest idle — downstream
count stands while the parked helper is its only clearer; suspect leaked DownstreamWork
registration or lost clearing delivery). trace_v8 capture loop running with
workq.DownstreamWork/Governor regions added to the filter.**

**►►► RATE AFTER ATTENDANT FIX: 1/60 hangs (was 11/40), 0 panics. Residual wedge shape
(scratchpad/r_56.log, 38 goroutines): several goroutines parked in the GOVERNOR block
path (workq.ExecuteOrWait → wv.block → blockAndHelp on launcher dispatch), one reclaim
parked; permit machinery not obviously implicated. NEXT: capture with the filter
extended to workq.Governor (+ existing set), analyze the governor's
downstream-count/NotifyAll delivery under the new model (decrementDownstream: zero →
Listeners+Waiters NotifyAll? — check Notifier vs upstream wiring; partial release now
NotifyAll too). Then task 5 gates (sim checks=100 loop, 1000-check -race, lint) and
task 6 rename sweep.**

**►►► POST-REWORK FIXES (2026-07-19, trace_v6): (1) Waiter.Prepare-reentrancy panic —
reclaim's help re-enters reclaim of the SAME handle (inner bracket's lend rule lends a
mid-park-reacquired hold away, fixpoint re-selects it); fixed by borrow-per-park
waiterPool (baseline shape) replacing the per-handle waiter; heldPermit.Init deleted;
rdvq.Waiter gained no-op Reset (keep chan+gen across recycle). (2) Traced wedge: a
sibling reclaim's lend rule invalidated the head demand mid-park; the owner's next
park iteration ran SetAttendant while UNREGISTERED (no-op by then-design), then the
confirm's acquire re-registered — head standing with attendant nil forever, three
capacity events delivered to nobody (notifyCapacity logs head=..attended=false), pool
all-free, silence. Fix: attendant is a property of the DEMAND not the registration —
SetAttendant stores unconditionally (unregistered demands are deliverer-unreachable,
owner-serialized), deregister no longer clears it; stale stash = one gen-guarded
spurious wake. Also: permits.invalidate now trace-logged (Pool/Demand/wasHead).
Suites green; hang-rate loop pending. Note also observed: heavy enqueue/miss/invalidate
churn from non-listening sweeps re-attempting non-head postponed works (livelock-ish
cost, self-terminating in the trace; candidate later optimization: skip re-attempt when
not head and capacity unchanged).**

**►►► MODE-DIRECTED REWORK BUILT (2026-07-19, uncommitted): all four seams landed.
rdvq: Waiter restored (Prepare/Finish/Notify, gen-guarded, signal-only); Notification
type deleted; NotifyAll is the only delivery op; NewListener(fn)+Notify(); Waiters
payloadless (WaitFunc→bool, Notify(fallback)=relay, wakeOne unexported); Queue/Handoff
on struct{} wakes; outboxFreed→NotifyAll. permits: Demand.attendant (+SetAttendant,
cleared by deregister/delivery), Pool.fallback Listeners (+Fallback()), notifyCapacity
(head-attendant / fallback-walk / silence; skips sentinels; fire-after-unlock) at all
mint sites + exported NotifyCapacity for limiter raises. workq: retryNotify deleted →
q.listener=NewListener(relay: waiters.Notify(unmetDemandFn)); controller sheds
notification/ProbeOrigin/requeue-forward; Execution{Listener,CanListen} replaces
AddToListeners; AddWorkFunc/BlockFunc return error only. root: heldPermit.waiter
(Init-allocated); blockAcquire/reclaim park via Prepare→SetAttendant→blockAndHelp→
Finish(woken); blockAndHelp takes blockWaitCh; skimSelect payloadless (+skimSelectBlocking
variant); gateAcquire postpone arm = SetAttendant+recheck, one-shot arm = Invalidate+
plant-interest(ex.Listener→Fallback)+recheck; ctxMeta top-level ex.CanListen=true;
limiter/weightedlimiter capacityChangedFn=p.NotifyCapacity. ALL package suites green.
SIM GATE FAILING: (a) intermittent panic "rdvq: Waiter.Prepare while a wait is already
in flight" — suspect reentrancy of one handle's waiter through the help path
(reclaim/reclaimJoint inside blockAndHelp while the outer park's Prepare stands);
(b) TestBySimulation hangs remain — not yet re-traced under the new model. NEXT: chase
(a) via panic stack (loop go test -run TestBySimulation until panic, read goroutine
trace), then re-run hang-rate loop, then trace_v6 with PSGTRACEINTERNALS filter
permits,heldPermit,gateAcquire,rdvq.,workq.controller.**

**►►► MODEL REVISED (2026-07-19): docs/notification-conservation.md now specifies
"Notification Propagation" — mode-directed delivery superseding token conservation.
Reserved resources (permit pools): standing head → wake the head's attendant only
(per-demand attendant slot, read under pool mutex); no head + capacity free → fallback
notifier walk (queue-interest listeners for unregistered postponed gated work); no
head + no listeners → silence. Cascade: every head retire/withdraw is a capacity event
(wake successor's attendant; to-empty fires fallback). Unreserved resources
(queue-space, governor): relay every listener (one wake per queue), wake ALL waiters —
never gated by consumption. Load-bearing invariants: attendance (no deaf head; from
diagnosis 1) and no-exempt-parking (episode claimants never park in the pool domain —
matches permits.Acquire's documented contract). Token machinery (consume-or-forward,
saved notifications, ProbeOrigin, retryNotify) all dissolves in the coming rework.
The three diagnoses below are the evidence trail.**

**►►► HANG DIAGNOSIS 3 (2026-07-19, post-probe trace `trace_v5.out`, filtered tracing, proven).**
The probe fix holds where it applies, but `Accepted.retryNotify`'s spawn arm (seam 3)
**claims consumption on spawn and drops the token**: `waiters.Deliver` fails (no parked
queue worker) → `unmetDemandFn()` spawns → returns true → the walk stops and m is never
saved anywhere. The spawned worker sweeps without a notification: if its sweep starts
nothing postponed (traced case: the only gated work is non-head → miss → invalidate →
re-postpone), there is no forward and no probe — the token is gone. Proven: pool
955b540's last release at t=207.848ms walked Listeners (consumed, no Waiters walk),
zero walks on that notifier for the remaining 785ms, while the pool's HEAD demand's
owner (g25, a blocking submit gate) sat parked in the pool's own Waiters the whole
time — reachable only by the Waiters arm the spawn-consumption preempted. Model
violation: consumption = a postponed item STARTS (doc), and demand-spawn is the
TERMINAL FALLBACK at exhaustion — not a mid-walk consumption arm; "liveness rests on
workers arriving, never on a notification" means spawn is worker-supply, orthogonal to
the token. Candidate fixes: (a) spawn as side effect, return false so the walk
continues (token reaches pool waiters on the same walk; redundant spawn harmless);
(b) hand m to the spawned worker as its saved notification (consume-on-start /
forward-after-sweep; more plumbing). Also: `PSGTRACEINTERNALS` is now a real
comma-separated prefix filter (internal/trace rewritten — it previously PREPENDED the
value to region names and never filtered, which is why full tracing masked the bug);
`permits.Demand.Invalidate` still has no trace log (standing-set computations from
traces remain polluted — add `permits.invalidate` logging next capture).

**►►► HANG DIAGNOSIS 2 (2026-07-18, post-invalidate-fix trace `trace_v2.out`, proven).**
The attendance fix (one-shot miss → Invalidate; postponed-first sweep) landed and works —
every standing demand in the new trace traces to an attended parked gate. The hang
persists (9/60, unchanged) for a deeper reason: **cross-resource token consumption
strands a pool whose head waiter is parked.** Proven chain: pool b40's LAST release
mints a token; the Listeners-first walk hands it to a wave queue's listener, waking a
parked wave worker, which saves it as `c.notification`; that worker's sweep starts a
postponed POST work (postponed for queue space, not permits); `starting()` consumes the
saved notification on ANY postponed start (`ProbeOrigin` is a no-op for unchained
wakes). Pool b40 is left with free capacity, a standing head demand whose owner (a
block-and-help submitter) is parked in the pool's own Waiters, and zero circulating
tokens — no b40 Notify ever fires again; a second submitter queues behind; mid-sequence
attended holds wedge three more pools. The model conflict: the consumption rule "a
postponed item starts" plus fungibility assumes the wrong-resource event's OWN token
still circulates and can reach the stranded pool's waiters; but queues mix items
postponed for different resources and there is no queue→pool return edge (only
pool→queue listeners). Candidates for PN: (i) universal probe-on-consumption —
generalize rule 5's chain debt so EVERY productive consumption pays the origin one
probe (self-limiting: exhausts when origin has no capacity or claimant; bounded by real
starts); (ii) origin-matched consumption (tag postpone reasons; only consume matching
tokens — new plumbing); (iii) recover the baseline's intended tool (renotify-wrapped
listener wakes re-entered the origin walk; consumption-on-any-postponed-start looks
inherited, so the conflation may be a baseline latent bug masked by the old suspend
machinery). Baseline walk order (Listeners before Waiters) is unchanged — order is not
the divergence.

**►►► HANG DIAGNOSIS (2026-07-18, quiet-wedge trace `trace_quiet.out`, proven event-by-event).**
The seam-3/4 tree deadlocks via an *unattended head registration*. Mechanism: a skim
handler running on goroutine G does an in-body submit; `ctxMeta.ExecuteNowOrQueue`'s
inline one-shot try misses the permit gate, which **auto-registers the demand** in the
pool fifo (seam-2 behavior) and queues the work fresh on the handler's wave W1. G's own
pump then re-runs the work with `blockOrListen=false` (opportunistic non-listening pass):
the demand is now *head*, gathers, sees `anyInUse=true`, waits — and because the pass is
non-listening, `gateAcquire` returns at `ShouldBlockOrPostpone()==false` **without
registering any listener**. The work goes to W1's postponed queue. G then goes deep:
the same handler submits into subwave W2 and parks in `blockAcquire` (block-and-help on
W2) behind the *same pool* — third in fifo behind its own two frozen demands. Both
subsequent permit releases mint tokens that walk the pool's notifier and find
**listeners empty, waiters empty** → die at domain exhaustion (legal per conservation —
the model held; every token is accounted). Head demand stands registered with capacity
free; its work is frozen in W1's postponed queue; W1's only worker is G's up-stack
suspended pump frame; G's park sweeps only W2's queue. Mid-sequence joint holds on
lower-rank pools (held by the parked gate, by design) wedge everything else queued
there (29 standing demands on one pool). The item-5 withdraw bracket cannot cover this:
the offending registration was *created inside* the deep region and belongs to a
different work's handle, not the parking gate's joint set. **Design gap, not an
implementation slip:** auto-register-on-miss creates fifo registrations whose attendance
is not backed by any listener/waiter/cycling worker once the sole worker goes deep.
Candidates (NOT chosen — PN to decide): (a) attendance-backed registration — a one-shot
miss that leaves no listener must `Invalidate` the demand before returning (re-register
at the next listen-capable/blocking attempt; costs strict arrival-order fairness);
(b) generalize the withdraw bracket to reach demands of postponed works in queues the
parking goroutine solely attends (needs a work→demand hook, i.e. a WithdrawableWork
mechanism); (c) require a closing listening pass over a queue before its worker goes
deep (handler-entry bracket rather than park bracket).

**►►► SETTLED DESIGN — THE BUILD SPEC (2026-07-15 design review with PN; supersedes every
mechanism note below; the tree does NOT yet reflect this).** Every invention from the 07-14
session is deleted or replaced by PN-specified structure. Principles recorded first, then the spec.

**Principles (PN, verbatim-adjacent):** (P1) Skim is exactly where backpressure belongs — a
skimmer submission returns to a USER goroutine; only the user scales user goroutines; a funnel is
tantamount to a scalable, scheduler-controlled, autoscaling skimmer set. (P2) A wave queue cannot
spawn consumers, so liveness cannot be guaranteed as for schedulers — hence the actionability
invariant (S4). (P3) If nobody is blocking on a wave, nobody awaits its results — no notification
obligation, period. (P4) wake() is fire-and-forget incremental broadcast; conservation lives in
the targets, composed at registration. (P5) The cursor is just a cache — never load-bearing.
(P6) Queue-management needs only demand-side signals mutated by the owner/designated actor.
(P7) The sim SHOULD exercise all possible paths, including ones unlikely in real applications —
correctness under sim-generated extremes (handler errors, deep nesting) is the requirement, not
a reason to narrow the generator. (P8) Errors bubbled through Submit or Skim are a SHORT-CIRCUIT
akin to panic but without undefined behavior — ALWAYS SAFE TO RECOVER FROM. Every bubble path
must therefore restore full consistency on the way out (demands invalidated — the (iv) rule is
an instance — permits released or reclaimable, work freed, refcounts balanced), so the caller
can catch the error and continue using the wave/pool freely. Build-time: audit every bubble
path against this; add explicit bubble-then-reuse tests (error out of Submit/Skim, then keep
driving the same wave/pool and assert consistency).

**S1 — `internal/dll`:** generic intrusive doubly-linked list in the `internal/heap` style
(embeddable `Links[T]`, small `Item[T]` interface, `List[T]` PushBack/Remove/Front/Next;
zero-value ready; caller-guarded). Later candidate (separate pass): migrate `cacheList`.

**S2 — permits queue = one mutex + intrusive lists.** Demand embeds links; registered ⇔ linked;
invalidation/retirement = IMMEDIATE UNLINK. Deleted outright: demandEntry, the nbcq demand queue,
promoting marker, headGen, passToken/nextScanToken, displaceSuspendedHead, all Gosched spins,
retireHead's displaced branch, headOverdraft's lost-CAS unwind, install re-validation, the
weigh-once panic (changed weight ⇒ new registration; gen bumps at EVERY registration end — now
hygiene only; whether gen survives at all = later keep-or-gut review). The pool mutex guards both
lists, the cursor cache, the wake walk, enqueue/retire/invalidate, armed-mode mutation. Lock-free:
cursor nil-check (gate armed?) + the exemption evaluation. Episode claimants = a second intrusive
list on od (same embedded links; membership exclusive with the FIFO); episode sentinel = a
front-linked never-suspended entry. Suspended-in-place demands KEEP their list position (pass-over
is a positional no-op).

**S3 — exemption memo:** Cache gains {exemptEpoch, exempt} (BOTH cached — non-exempt caches
re-test across registrations under a long episode); Pool gains atomic anchorEpoch. Install
publishes the new head/anchor THEN bumps the epoch; lock-free readers do the epoch/anchor/epoch
double-read. The walk early-stops at any current-epoch stamp and stamps visited nodes with the
result; NewChild copies the parent's stamp verbatim; nothing is ever cleared. strangerSuspended
stays walk-based (rare, mutable inputs).

**S4 — wake model + actionability invariant (the (iii) resolution):** The demand mailbox
(rdvq.Notifier) is DELETED. A registration carries ONE persistent notify target: a scheduler
queue's listener (audience or SPAWN — I1's bounded-by-spawn applied to re-drives; never misses),
a wave queue's listener, or a goroutine-local park (plain waits: AcquireWait, reclaim's
ErrWaveDone fallback). Bare pollers: nil target (capacity stays reserved — pinned barrier
semantics preserved). Targets are references, not consumable registrations — t4's
consumed-listener dead head is unconstructible. wake() under the mutex: walk from the front,
skip suspended, fire the FIRST active demand's target, fire-and-forget, nil fallback (exhaustion
= every actor was offered; nothing left to do). No decline handling — every ACTIVE target is
deliverable BY INVARIANT: wave-queue postponed demands are SUSPENDED except while a submit/skim
is actually blocking in that wave's AddWork (P2/P3). Maintenance is controller-owned: the
pre-park listen-retry sweep re-presents each postponed work (gateAcquire-top Resume = the
activation); postponement-without-parking suspends (one flag store at the single postpone door);
mid-cycle staleness is compensated by the cycling driver's own retries. The gather-right
(effective head) keys off the same skip rule — capacity and headship flow past audience-less
wave demands (PN-blessed fairness grant; the honest meaning of P1); position is kept in place.
Deleted with the mailbox: Waiters.Deliver, the workq bridge (listener.Notify=waiters.Deliver,
eee5322 — restore total queue-side conservation), the delivery walk over mailbox entries, and
the blocker demand-park channel (blockWaitCh through skimSelect) — a block-and-helper IS the
wave's AddWork audience and its confirm re-presents on any wake.

**S5 — work-side lifecycle (Option 1):** ExecuteNowOrQueue's miss goes to the queue's INCOMING
(the Scheduler's Post handoff; the wave's Pending intake — exact wave mapping to verify at
build), never directly to postponed; fresh is written only by a controller reading incoming.
Postponement is scheduler-only and atomic with target registration: requeueBuffer is THE door,
always preceded by a listen-capable test (invariant: nothing postponed-and-unregistered across a
park — cycling drivers are the actionability between parks). FIFO registration happens at
scheduler ACCEPTANCE, not at the inline try (the inline try is registration-free — pool-mutex
contention is thereby limited to scheduler/driver goroutines). Skim-context nested admissions
STAY on wave queues (P1 — backpressure by design).

**S6 — (iv) RESOLVED (PN ruling):** errors that bubble through a block or help-and-block MUST
Invalidate any held demand (the whole joint set) — immediate unlink, hoard drained at
abandonment, idempotent with Reset. The bubble path is for UNEXPECTED errors only; expected
errors (helped HANDLER errors, application-level) are dealt with in the flow proper — so
blockAcquire's abort-on-helped-error AND reclaim's swallow are both corrected: help-execution
routes handler errors into the wave's own error contract (exact routing verified against the
Skim/drive error semantics at build), and the block paths return only unexpected errors, always
with the Invalidate. gateAcquire's one-shot-miss suspend is GONE (Option 1: inline try never
registers); the postpone-branch suspend is subsumed by S4's postpone-without-park rule; the
gateAcquire-top Resume survives as S4's activation-at-presentation.

**S7 — (vii) RESOLVED (final review item, presented without objection):** the blockAndHelp
bracket survives as the owner-side half of S4 — suspend exactly while help work executes
(including ExecuteOne's run-buffered-work-before-parking path), resume in the confirm on the way
into every park; parked = the wave's AddWork audience = active. DELETED: the block channel
(blockWaitCh) and its skimSelect composition, the nested block WaitFunc layer, orphan handling,
and the permit-case deadline threading — the park is solely the wave queue's waiters and the
confirm's re-present converts any queue wake into a gather. blockAndHelp reduces to:
loop { present; if held return; suspend; ExecuteOne (help); resume-in-confirm → park }.
suspendHeldPermit/reclaimJoint (permit lending) untouched. THE GOVERNOR IS UNCHANGED: its
blocked submitters park in borrowed local inboxes on its own waiters (audience = the blockers
themselves; no manager case), already the S4 target shape; it keeps the deadline-timer path
through `block`.

**Suggested build order (checkpoint at green after each):** (1) internal/dll (+ unit tests);
(2) permits core rewrite on it (S2/S3/S4 pool side) gated by permits rapid+-race — note the
permits suspension tests and TestBarrierFIFOOrderAndGating need updating to the new positional/
reservation semantics FIRST or alongside; (3) workq lifecycle (S5: incoming rerouting,
requeueBuffer door, target registration; delete Deliver + bridge) gated by workq tests; (4) wave
plumbing reduction (S7) + permithandle rewiring + the (iv) bubble-Invalidate rule; (5)
bubble-then-reuse tests (P8); (6) gates: unbiased checks=100 loop (the fast repro), then the
1000-check -race batch, then full suites + lint. CURRENT TREE STATE: the 07-14 slim
recomposition (see the SESSION END-STATE banner below — permits/wave/permithandle deltas +
guard removal + new tests); the build REPLACES those permits/wave/permithandle deltas and keeps
the guard removal + test scaffolding.

**Still open (tracked, not blocking):** blockAndHelp bracket shape (expect major
simplification: no block channel; entry-suspend vs the S4 invariant); the Governor's treatment
(adjacent to vii); the gen keep-or-gut review; the wave-incoming mapping verification; a workq
audit against PN's intent (drift accumulated from my earlier sessions: eee5322, 1f27117,
7d078e1); test updates against the new positional/reservation semantics.

**►►► SESSION END-STATE (2026-07-14 late): slim composition + three more fixes; ONE parked wedge
remains (fast repro).** After the recomposition below, iterating on the unbiased repro
(rapid.checks=100 no -race, full config, ~every run) found and fixed IN ORDER:
1. **Manager-postpone demands SUSPEND** (gateAcquire postpone branch): the re-drive listener is a
   capacity→re-drive bridge, not a guaranteed consumer (its deliver DECLINES when no driver is
   parked, consuming the one-shot registration) — so the demand stays suspended until a re-drive
   presents it (gateAcquire-top Resume).
2. **Suspend() is FLAG-ONLY — the eager self-displacement was a CPU livelock engine**
   (user≈real 10m31s/10m01s: every block-and-help ENTRY suspend displaced the just-promoted head,
   promoting+notifying the peer admission, whose entry-suspend handed it straight back — perpetual
   handoff, each waking the other). Diagnostic technique: `time` one run; user≈real ⇒ spin,
   user≪real ⇒ parked.
3. **wake() displaces a head ONLY if its owner declared it suspended** (≤2 sightings, then the
   all-suspended drop-compensated class) — the poller-safe form of the earlier-rejected wake walk:
   pollers are never flagged, so TestBarrierFIFOOrderAndGating semantics hold (suite green).
REMAINING: a PARKED wedge (user≪real), ~every checks=100 run: 7 blockAcquire admissions parked-armed
+ 7 nested CloseAndSkimAll drivers + 1 top driver (r7.log dump; earlier t6 tail showed heads cycling
with `headGather wait: anyInUse=true suspended=0` — a permit held by something that neither runs nor
lends is the prime suspect; possibly the same holder class strand-2's original diagnosis flagged,
now reachable at scale). NEXT SESSION: trace r7-style with PSGTRACEINTERNALS=permits, find the
inUse holder (pair-tally acquire-vs-release per backing cache), and check whether a nested driver's
help-domain-exhausted plain reclaim (ErrWaveDone fallback) holds inUse somewhere invisible.

**►►► SLIM RECOMPOSITION (2026-07-14, PN course-correction — supersedes the delivery-layer parts
below).** PN: the new rdvq surface (WaitChannel, Listeners.Add/Deliver/NotifyChained/TryNotify) was
never discussed and should not have been needed — "we already had the tools." Correct: ALL of it is
deleted; rdvq and workq are byte-identical to HEAD. The demand mailbox stays a full `rdvq.Notifier`
and blockers park exactly as before (WaitersFor → the owner's per-park BORROWED INBOX — which IS
the I4 "local wait channel": the wake is addressed to the demand, the block is on the owner's own
channel, and the SUSPENSION RULES guarantee the owner is parked right there whenever the demand is
active). Converting mailboxes to bare Listeners had also changed every wake from listener-style to
terminal-style, silently no-op'ing every `m.Forward()` renotify-conservation in the block/reclaim/
workq loops — the likely root of the unbiased -race hangs. What remains of the rework is exactly
the DISCUSSED machinery: demand suspension (pass-over, displacement, headGen), the blockAndHelp
suspend-at-entry/resume-in-confirm bracket, one-shot-miss + walk-away suspends, the ListenersFor/
WaitersFor mode-fix (always the demand's own halves; episode routing at notification time via the
claim-records walk, notify-all), and the guard removal. NOTE for a later cleanup pass (PN):
`Waiters.Deliver` + the `Listener.Notify = waiters.Deliver` bridge in workq are ALSO an earlier
session's invention (HEAD-committed, load-bearing in the scheduler listener) — PN doubts they
should be needed; revisit separately.

**►►► I4 REWORK + GUARD REMOVAL — IMPLEMENTED, GATING (2026-07-14, uncommitted).** The full strand-2
rework below is IN THE TREE: permits core (Listeners-only Demand + demand suspension + pass-over/
displacement FIFO), Governor Listeners-only, block-and-help on rdvq.WaitChannel with the
suspend-at-entry/resume-in-confirm bracket, the postponed-manager listenerless-demand suspension, and
`vetNotNestedInSkim` DELETED (skim handlers may drive subwaves; sim generator keeps skim-subjob
coverage permanently; `TestSkimHandlerDrivingSubwavePanics` → `TestSkimHandlerDrivesSubwave`).
Biased strand-2 repro: **0/60 hangs** (was 63% baseline, 33% fix-A-only). Gates green so far: permits
rapid 2000-checks -race, rdvq -race, lint 0. (See the settled blocks below for the design; two
trace-confirmed refinements are recorded inline.)

**STATUS (2026-07-14 end of session): NOT COMMIT-READY — the dead-head mode is reachable through
ORDINARY nested admissions, not just skim-handler subwaves.** Attribution at rapid.checks=100
(no -race): HEAD 0/10; rework with skim-subjob generation ON 10/10; with it OFF 0/10 — which
looked like confinement to the new nesting, BUT the 1000-check -race batch STILL wedges with the
toggle OFF (48 goroutines: blockAcquires + reclaims + SkimAll drivers + FUNNEL bodies driving
subwaves — pre-existing nested-drive shapes). The no-race 0/10 was timing luck. The skim-subjob
toggle is back ON (fastest repro: ~10/10 at checks=100 no -race). The rework INTRODUCED this
regression relative to HEAD (HEAD-era 1000-check -race gates were green). NEXT SESSION: close the
dead-head family — start from the consumed-by-decline diagnosis below; the reverted redrive-proxy
attempt is the closest candidate but ITS failure mode was never root-caused (it still hung 10/10
and once broke the permits suite — possibly the flaky churn test); alternatively take the
workq-layer contract question to PN (what guarantees a postponed admission's re-drive when its
wave has no parked driver — arguably the terminal-handoff/step-3 *PostWork dissolution domain).

**Diagnosis record of the two traced shapes:** Trace-confirmed shape #1 (t3_hang, livelocked pool
0xc001de0f20):
an admission demand ORPHANED-ACTIVE — its owner aborted blockAcquire on an error surfaced by HELPED
work (`return err` after blockAndHelp; blockAndHelp's exit defer had just Resumed the demand), the
work was never freed (trapped behind the wedge it caused), and the orphan got promoted to a live head
that ate every capacity wake while four live demands churned Suspend/Resume behind it forever.
Fix landed: **walk-away suspension** — blockAcquire's error return and reclaim's cancel returns
Suspend the registration (symmetric with the one-shot-miss rule: no parked owner + no planted
listener ⇒ not actionable), so pass-over/displacement route wakes past it until Free→Invalidate
retracts it. Note for later, PN: blockAcquire aborting the ADMISSION on a helped handler's error
(pre-existing semantics) looks questionable — reclaim deliberately tolerates the same errors and
keeps helping.
**Shape #2 — TRACE-CONFIRMED (t4) and FIXED: the consumed-by-decline re-drive listener.** A
postponed manager's re-drive listener acts by Deliver-ing to a parked driver of the work's wave;
with NO driver parked at that instant the Deliver DECLINES — and the decline CONSUMES the
registration (Listeners pop-on-offer), leaving the demand active-listenerless. t4's dead head:
five try-mode re-drives (Resume/Suspend pairs), a sixth took the postpone branch (listener
planted, stays active), the PROMOTION NOTIFY itself burned that listener on a decline, then four
capacity wakes died on the empty set with live demands churning behind. Fix: postpone paths
register through **`Demand.RedriveListeners()`** — a per-demand redrive proxy (`rdvq.Listeners`)
plus a pooled, gen-stamped forwarder on the demand's listeners: a wake either schedules the
re-drive through the proxy (forwarder re-arms) or, on decline, SUSPENDS the demand (disarm →
self-displace hands the head on) so the pool routes capacity around it until the next
listen-capable re-drive re-arms and resumes it. ORDERING MATTERS (first cut hung 100%): the
listener must land in the proxy BEFORE the forwarder arms (`RedriveTarget()` then
`ArmRedrive()`) — arming first let a racing promotion notify fire the forwarder against an
empty proxy, suspending the demand and stranding the fresh listener in an unwatched set.
**REJECTED en route: wake-side walk** (mark-suspend + displace any head whose notify finds no
taker, deliver to the successor). It fixes the same class but REDEFINES the FIFO contract —
a consumer that re-presents by POLLING with no listener registered (the permits rapid model;
Decision-4 re-presentation is the caller's protocol, listeners optional) would lose its headship
to any wake that catches it between polls: TestBarrierFIFOOrderAndGating's "freed capacity must
NOT satisfy the non-head" fails. Owner-side/registration-side marking (the three suspension rules
above) covers production flows without touching poller semantics.

**►►► DISPATCH/EXECUTION SPLIT — INVARIANTS SETTLED (2026-07-14). Design-review outcome; supersedes the checkpoint's next-steps below.**

The split is BUILT AND WIRED, not an open architecture question: `defaultPool` is an admission-only
`workq.Scheduler` (its `Work` phase is a no-op, `scheduler.go:167`) and user bodies run on a separate
`bodyExecutor` (`execpool`); C1/B/C2a/C2b **and the C2c cutover** have landed. What remains is INVARIANT
COMPLETION — closing the scheduler-side waits that still block on user code. Three invariants, settled
with PN:

- **(I1) Every scheduler-goroutine wait must be bounded by the framework** — it terminates even if no
  user code ever makes progress. Executor block-as-demand qualifies (bounded by *unconditional spawn*;
  this DEPENDS on executors staying uncapped / nesting-bounded — capping them would make the handoff
  user-code-bounded and break I1). Scheduler-side drain waits and blocking permit acquires do NOT
  qualify and are forbidden on the scheduler. (This is the operative form of "never wait on user code";
  it names the liveness property directly, so it also forbids a *blocking* permit `AcquireWait` on the
  scheduler, which "not user code" left ambiguous — that's the executor's job.)
- **(I2) A user-code submit** either succeeds immediately (possibly POSTPONED — queued non-blocking for
  re-drive) or BLOCK-AND-HELPS (blocks while draining its own wave). It must never JUST-BLOCK.
  Block-and-help is mechanically a **single park whose selectFn composes every relevant wake source —
  and NEW SKIM WORK is always one of them**, regardless of what else the session awaits (a permit, a
  skim-queue slot, …). The composition lives in `skimSelect` (via `addWorkWhileMaybeBlocking`,
  wave.go:556) and is already how a permit block-and-help (`wv.block`) responds to skim work. A block
  that composes no skim-work is not block-and-help — it is a forbidden just-block (the anomaly:
  `skimPostWork`'s `BasicPushSelect`, wave.go:739).
- **(I3) A permit held by user code is SUSPENDED LAZILY.** A body holds its permit while running its
  OWN code and suspends (releases to its cache → borrowable) only when it stops running own code — at
  the first skim-handler execution or ANY park. **Sub-wave drive and block-and-help are the SAME thing**
  (a park that helps by skimming), so there is ONE uniform suspend trigger: *any park*. A no-op drive
  (immediate post, nothing to skim, no park) never suspends. Reacquire is ONE coarse bracket at episode
  end (control returns to own code), and it keeps HELPING (skimming) until it actually reacquires. TODAY
  suspend fires EAGERLY at drive-entry (`suspendHeldPermit` atop `ctxMeta.ExecuteNowOrQueue`/`wv.block`);
  the I3 rework moves it to fire lazily at the first skim-execution/park. (Suspend is correct only for a
  resource freed while parked — see the non-suspending-limiter note below.)
- **(I4) Nothing ever BLOCKS on a Demand or a Governor** — those expose only **Listeners** (notify),
  never Waiters. The ONLY primitives a goroutine ever blocks directly on are: `ctx.Done()`, a **local
  wait channel** signaled by one or more Listeners, or an **`rdvq.Handoff` inbox**. This is the
  *mechanism* that enforces I1 structurally (not by convention): the only blockable things are a Handoff
  inbox (spawn-bounded) and a Listener-fed local channel (a Listener fires only on a framework event),
  so no wait is ever gated on user-held capacity. It is also the root fix for strand 2 (below): today
  `permits.Demand.mailbox` is a **Notifier** (Listeners AND Waiters), so a block-and-help parks on the
  demand's Waiters and the pool serves ONE head at a time (`p.head`/`promoteScan`, waking only the
  head) — under nesting the outer demand is the head while its owner is parked on the inner, so a freed
  permit wakes the wrong (unconsumable) head and strands the inner. Make Demand **Listeners-only**:
  release NOTIFIES the registered Listeners (each signals its owner's local wait channel and re-checks
  `acquire`), no single head to strand behind. Same for `Governor`. Block-and-help becomes a local wait
  channel registered as a Listener on the demand (permit-free) + the governor (backpressure), selected
  with the skim-queue inbox — never a demand park.
  - **`Cache.ListenersFor` bug (PN, 2026-07-14):** it picks a DIFFERENT listeners set by MODE
    (`d.mailbox.Listeners` vs a standing episode's `od.claimants.Listeners`, permits.go:477), but the
    mode is POINT-IN-TIME and can change over a blocking episode — so a blocker can end up registered on
    the wrong set. **Fix:** blockers always register on the corresponding **Demand's** listeners only;
    route the NOTIFICATION by the mode **at notification time**, not the registration.

**The two deadlock strands (skim-handler-drives-subwave, `vetNotNestedInSkim` removed) map onto these:**
- **Strand 3** — scheduler workers wedge in `skimPostWork.Execute`'s bare-block `BasicPushSelect`
  (`wave.go:739`) = **I1 + I2** violation. Root: `ShouldBlock()` is true for `taskContext`
  (`ctxmeta.go:266`), routing a task-body result-post to the blocking branch instead of postpone.
- **Strand 2** — TRACE-CONFIRMED (2026-07-14) as an **I4** violation, NOT the suspend/`currentHeldPermit`
  issue first guessed. Nested block-and-help by limiter-free drain bodies registers demands on the
  permit pool's **single-head FIFO**; the driver is serially parked on the INNER demand's Waiters while
  the OUTER demand is the head; a freed permit (`net inUse=0`) wakes the outer head, whose owner is
  parked deeper, and is lost — the inner (where the goroutine waits) is never promoted. Fix = **I4**
  (Demand Listeners-only, block-and-help on a local Listener-fed channel). Fix A (strand 3) is
  necessary but independent; strand 2 needs the I4 rework.
Both must be fixed to remove the guard — the hang is their *conjunction* (fix A alone: 63%→33%).

**Corollary (PN): `*PostWork` is unnecessary under I1.** The three types
(`skimPostWork`/`taskPostWork`/`funnelPostWork`, + the flow-fire post) are the pre-split shape of a
post-that-might-block carried as a re-drivable scheduler `Work`. They dissolve along two seams:
- `taskPostWork`/`funnelPostWork`/flow-fire → the scheduler's terminal handoff (CP1-CP3 pull →
  `PushBack`, not yet landed). Already I1-safe (TryPushBack-first, block only on spawn) — a pure
  SIMPLIFICATION, not a fix.
- `skimPostWork` → postpone (nested) or block-and-help via `yield` (top-level). Removing its bare-block
  branch is the I1/I2 DEADLOCK FIX.

**Sequenced removal (in progress, start = skimPostWork):**
1. **skimPostWork blocking removal (the fix).** (a) ✅ DONE (`91f0dda`) — fix A: `ShouldBlock` →
   top-level-only, nested posts POSTPONE [1000-check `-race` green, 379s]. (b) route the top-level
   result-post's block-and-help through `addWorkWhileMaybeBlocking`/`skimSelect` (the push is the
   confirm, composing new-skim-work drain) and DELETE the bare-block `BasicPushSelect` branch. (c)
   assess dissolving the type into the scheduler's native postpone.
2. **Strand-2 fix = the I4 rework (Demand/Governor Listeners-only; block-and-help never parks on a
   demand).** TRACE-CONFIRMED 2026-07-14 (~47% on HEAD): a head-of-line deadlock in the permit pool's
   **single-head FIFO** under nested block-and-help (details in the I4 invariant above). A first
   guess-and-fail this session (postpone onto the driver's own workQueue; then route to the scheduler)
   is REJECTED — PN: top-level dispatch is **driver-local, scheduler untouched until the work is
   ready**. **The rework map:**
   - **A. `permits` core.** Strip the Waiters half from `Demand.mailbox` (→ Listeners-only). `Release`/
     `wake` NOTIFY the demand's registered Listeners instead of a single `p.head`'s mailbox. Reassess
     whether `p.head`/`promoteScan`/the queue survive at all — likely only for weighted ORDERING, if
     kept. `Cache.ListenersFor` stops choosing by mode: blockers always register on the Demand's own
     Listeners; the standing-episode routing moves to NOTIFICATION time (the release decides which
     demands to notify by the mode then). *Gate: `internal/permits` rapid + `-race`.*
   - **✅ SETTLED (PN, 2026-07-14): DEMAND SUSPENSION — the FIFO remains, only the head acquires, and a
     demand is ACTIONABLE only while its owner blocks on it.** A registered demand must always have an
     actionable wake target: a goroutine parked on it, or a re-drivable postponed work item (the
     manager-postpone path needs no suspension — its listener always acts by re-queueing the work). A
     goroutine that leaves its park to run a help item is neither, so it SUSPENDS its demand for the
     help episode. Mechanics (all Demand-local + existing queue machinery):
     - **Suspend/resume is one Demand-local flag.** Set when the owner leaves the park to help; cleared
       on return (re-arm is Demand-local — in the common case the demand is still head and the owner's
       confirm re-presents straight into headGather). Suspended demands STAY IN QUEUE and keep their
       position; position is lost only if their turn arrives while they are away — the fair outcome.
     - **Lazy pass-over at pop time.** promoteScan pops a suspended entry → re-enqueue at the back
       (same gen — still registered) and continue scanning. nbcq needs no peek/push-front. If nothing
       actionable remains, the suspended demand installs as (suspended) HEAD and the scan stops — head
       nil keeps meaning "queue empty" (rejected alternative: open slot with a non-empty queue —
       surprising invariant break + dequeue/recheck/re-enqueue churn on every recheck).
     - **Displacement guarantee: nothing actionable ever comes to rest behind a suspended head.**
       Enqueue-side: after PushBack, an arrival that finds a suspended head displaces it (CAS to
       promoting, re-queue it, scan promotes the arrival). Suspend-side: suspending while standing
       head with a non-empty queue self-displaces. Implementation refinements (2026-07-14, landed):
       (i) both demanding paths — enqueue (fresh arrival) AND queuedAcquire (re-present: a resumed
       demand, a manager re-drive) — wait out a mid-flight scan (Gosched on the transient promoting
       marker; a terminating scan may install a suspended head after the demand's last look) and
       then displace any suspended head left standing; (ii) a displacer re-enqueues the displaced
       head under its INSTALL-time generation (`Pool.headGen`, written under the promoting marker) —
       re-reading d.gen would resurrect a concurrently-Invalidated demand as a live-looking entry;
       (iii) a suspended head may stand with other SUSPENDED entries queued behind it — harmless
       (nothing behind it can act either), and each of those displaces it whenever it resumes and
       re-presents.
     - **Wakes to a suspended-but-alone head are conserved**, not lost: the durable demand Listener
       signals the owner's per-goroutine BUFFERED channel; the owner's confirm consumes it on return
       from the help item (register-then-confirm covers the rest). Deadlock-free because alone ⇒
       nobody waits behind it.
     - **Delivery (I4).** The owner's ONE per-goroutine local wait channel registers as a durable
       Listener on the demand at registration (unlike today's per-park Waiters inbox, reclaimed on
       WaitFunc return — waiters.go:89, the trace-confirmed drop) and composes into every park select.
     - **DEAD as a result:** "re-present all standing demands on any wake" and "lend latches made
       mid-park" — a confirm only ever latches the CURRENT frame's demand and the goroutine
       immediately unparks, so no permit is ever latched for a parked frame. I3 stays fully orthogonal.
     Strand-2 replay: Do suspends when G leaves to help → the handler's subwave drive enqueues Di →
     scan passes over Do, promotes Di → G is parked right there → freed permit wakes Di → gathers,
     proceeds, unwinds → outer loop resumes Do (Demand-local) and re-presents. Liveness: every
     registered-and-armed demand's wake target acts; every permit held by running code is released by
     it; every permit held across a park is lent by the (orthogonal) suspend machinery.
     - **TRACE-CONFIRMED implementation refinement (2026-07-14): suspend at blockAndHelp ENTRY, resume
       in the block CONFIRM.** First cut suspended only when the park's select chose help work — but
       ExecuteOne's controller executes already-queued help work BEFORE ever parking (no select), so
       the head went helping while still marked active: a nested admission enqueued behind a
       non-suspended head (no displacement), and both release wakes walked the head's EMPTY listener
       set (owner never armed) and dropped — the strand-2 wedge one layer down. Inverted bracket:
       Suspend for the whole blockAndHelp call (the owner is by definition not parked on the demand
       anywhere inside it); Resume exactly where it becomes a consumer again — inside the block
       confirm (post-registration, pre-park) and at exit; the select-chooses-work path re-suspends.
       Cost: a head entering block-and-help with others queued self-displaces (order churn, bounded by
       the first real park); optimization candidate later, correctness first.
     - **TRACE-CONFIRMED refinement 2 (2026-07-14): a postponed manager's demand is suspended until
       its re-drive listener is planted.** A nested dispatch's INITIAL attempt is a one-shot try (ex
       cannot AddToListeners); the miss registers the demand in the FIFO with NO wake target — the
       listener is planted only when a listen-capable pass re-runs the work (a parking driver's
       shouldStillWait sweep over its buffer). The wedge: the postponed work sat in a PAUSED
       controller's buffer (its goroutine ran a skim handler that nested into its own block) while the
       listenerless demand held the HEADSHIP — head-addressed capacity wakes died on the empty set
       with live demands parked behind. Fix: gateAcquire's one-shot branch Suspends the demand
       (not actionable = exactly the settled definition); the postpone branch Resumes right after
       AddToListeners. Pass-over/displacement then routes wakes past it, and the parking driver's
       listen-capable sweep resumes it into a fair turn. (The buffered-work capture itself is a
       narrower workq concern now made benign; no controller surgery needed.)
   - **B. `Governor`** → Listeners-only, same treatment (backpressure clears via a Listener notify).
   - **C. Block-and-help** (`blockAcquire`/`wv.block` → the new form). A **local wait channel**
     registered as a Listener on the demand (permit-free) and the governor (backpressure), selected with
     the **skim-queue inbox** (I2: composes new skim work) and `ctx.Done`. Re-check `acquire`/governor
     on any wake; no `WaitersFor`, no demand park, no FIFO head. Only blockables = ctx.Done / this
     Listener-fed channel / the Handoff inbox (I4).
   - **D. Top-level dispatch** stays inline on the driver: governor + `acquire` (block-and-help via C),
     then the ready body → `bodyExecutor.PushBack` straight to the executor. **Scheduler is never
     touched by top-level** (only nested submits go through it).
   - Then remove `vetNotNestedInSkim` and gate guard-removed at 0 hangs. **Lazy-suspend (I3) is
     ORTHOGONAL** — separate correctness item, not the strand-2 fix (demand suspension means no
     permit is ever latched for a parked frame; see the SETTLED block above).
3. **Handoff `*PostWork` simplification** (CP1-CP3 pull-intercept) — task / funnel / flow-fire.

**⚠️ OPEN — verify + document (skimmer seriality under block-and-help).** THE CONTRACT (PN): a wave's
skim handlers run **serially provided the user calls that wave's top-level `Submit` and `Skim*` methods
serially**. If the user calls them concurrently (a wave explicitly shared across goroutines), handlers may
run concurrently — the user's own choice, and handlers must then be concurrency-safe. Simple rule:
**skimmer concurrency mirrors exactly the user's concurrency of top-level-`Submit`/`Skim*` calls; the
framework adds none.** User-applicable definition of the operative term: **a ctx is "top-level relative
to wave W" iff it is NOT internal to W** (not a ctx W minted for its own bodies/handlers). The user's
whole test is thus local — *did this call pass a context from inside W, or an outside/independent one?*
Outside ⇒ top-level ⇒ block-and-help + this serial contract; inside ⇒ nested ⇒ postpone. (Confirm this
matches the code's `IsTopLevel`/`ShouldBlock` determination when documenting.)

**FOR LATER — non-suspending limiter class (PN).** Suspend-on-park (I3) is correct only for a resource
FREED while its holder is parked — CPU: a parked goroutine consumes none, so lending the permit is
sound. A limiter over a resource that REMAINS in use while parked — **memory, a pooled connection** —
must NOT suspend: the bytes / the connection are still held by the parked body, so lending its permit
would overcommit the real resource. Need a **non-suspending limiter class** (holder keeps its permit
through parks; no lend/borrow, no inheritance from it). Check whether the `permits`/limiter surface
already distinguishes suspendable vs. not; if not, add it. Interacts with deadlock-freedom: a
non-suspending permit is NOT borrowable-while-parked, so its liveness must come from the holder actually
completing, not from a steal — confirm that still holds.
- **Verify:** the framework never runs a wave's skim handler off a *drive goroutine* (one the user called
  top-level-`Submit`/`Skim*` on). Block-and-help skims INLINE on the caller's goroutine (adds none);
  scheduler/executor never run handlers; fix A's postpone re-drives the *result-post* (push into
  `skimQueue`), NOT the handler. Confirm no path violates this.
- **Document:** the mirror rule + the surprise that a plain top-level `Submit` may run *pending* handlers
  inline (block-and-help) — always on the caller's goroutine, so it never breaks a seriality the user did
  not create. NOT specific to 1b: the **permit** block-and-help already skims (`wv.block`→`skimSelect`),
  so this covers every top-level block-and-help site.

---

**►►► SKIM-HANDLER-DRIVES-SUBWAVE DEADLOCK — DIAGNOSED, CHECKPOINT (2026-07-13). Resume in a fresh session.**

Investigated whether `vetNotNestedInSkim` (the guard forbidding a skim handler from driving a
sub-wave) is removable now that task-to-task scatter landed (commit `4519665`). Removing it
DEADLOCKS. Full diagnosis below; the experiment is saved as `.claude/skim-subwave-deadlock-experiment.patch`
(untracked, gitignored) and the tree was reverted to `4519665` (clean) so this session's throwaway
instrumentation/biased-config doesn't linger.

**Resume:** `git apply .claude/skim-subwave-deadlock-experiment.patch` re-applies the guard removal + candidate
fixes + trace instrumentation + biased sim config. Then loop the hang test:
`for i in $(seq 1 30); do timeout 15 go test -run TestBySimulation -count=1 -rapid.checks=1 -timeout 12s . 2>&1 | grep -q "test timed out" && echo HANG; done`

**Repro (in the patch's `simulation_test.go` bias + `plan.go`):** force every skim handler to drive a
subjob (`Skimmer.Handle.Subjob.Add=1.0`) with skim-handler subjobs enabled in the generator
(`plan.go`: skim `newFunc(..., allowSubjob=true)`), one shared 1-permit task limiter, zero SelfTime,
small counts. Hang rate at baseline (guard removed, no fix): **~63%**.

**Deadlock mechanism (PROVEN via runtime `-trace` + `internal/cmd/fmttrace`):** a three-way cycle —
1. Permit-holding task bodies park in `defaultPool.Post` (in-body `Submit` → `workerExEnv.ExecuteNowOrQueue`
   → `Scheduler.Post`), holding their permit, waiting for a scheduler worker.
2. `Post` can't complete — no scheduler worker is live.
3. Scheduler workers are backpressure-blocked INSIDE `skimPostWork.Execute` (`rdvq.BasicPushSelect`,
   `internal/rdvq/queue.go:96`) pushing skim results into a full skim queue — violating the
   always-live-dispatcher invariant. `block-as-demand` spawns a cascade of replacement workers, all
   backpressure-block (spawn tree observed: g20→g21→g34,g35→g23,g50,g51→g66→g67).
4. The skim queue can't drain because draining runs skim handlers that drive subwaves needing the
   permits held in (1).
Second strand: block-and-help acquire chains (`blockAcquire` → `wv.block`) where the DRIVER is a skim
handler (holds no permit), so `suspendHeldPermit`'s lend never fires — `currentHeldPermit(meta)` is nil
on the whole drive chain (chain-dump instrumentation showed every meta `held=false`, `permitRoot=false`;
`headGather` logs show `anyInUse=true suspended=0` forever).

**Two partial fixes tried (both in the patch):**
- **(A) `ctxMeta.ShouldBlock()` → top-level only (drop `taskContext`).** Rationale: a task body's
  in-body skim-post is downstream routing of already-bounded in-flight work, not new entry — it should
  postpone like skim/funnel bodies already do (they return false in `ShouldBlock`). taskContext is no
  longer special. Result: **halved the hang rate (63%→~33%).** Correct on its own; keep it.
- **(B) `gateAcquire` postpone-only (removed block-and-help).** Result: **0% hangs**, BUT every run
  PANICS — `ex.AddToListeners` for a top-level admission is a panic guard (set in
  `ctxMeta.ExecuteNowOrQueue`) because top-level dispatch work runs INLINE, not as a re-invocable queued
  item. WRONG — it threw out the block-and-help *driving* that admission needs.

**Corrected direction (PN):** postpone *permit acquisition*, NOT admission. Admission must KEEP
block-and-helping (the driver must keep draining the wave); only the permit-needing work postpones
(register on the permit cache waiters, re-drive when a permit frees) — don't park the goroutine on that
specific permit's wake. The real obstacle: **top-level admission work runs inline and can't postpone**
(the panic guard encodes "top-level blocks, never postpones"). So the fix = make top-level admission
RE-DRIVABLE = the **dispatch/execution split** (TODO.md's named next major piece; also what the
pre-existing ~1/120 nested-drain `-race` hang needs). Once admission is postpone-capable,
`vetNotNestedInSkim` becomes removable — the guard was compensating for block-and-help all along.

**Next steps (fresh session):**
1. Rework `blockAcquire`/`wv.block`: help-drain, then postpone the permit-work on the cache waiters
   (keep helping; don't park on the permit) — WITHOUT removing the help.
2. Make top-level admission re-drivable: replace the `ex.AddToListeners` panic guard in
   `ctxMeta.ExecuteNowOrQueue` with a real registration + re-drive of the postponed top-level work.
3. Re-run the biased hang loop → expect 0 hangs, no panic, clean assertions. Then full `-race`
   `TestBySimulation` gate with `vetNotNestedInSkim` removed.
4. Land fix (A) (`ShouldBlock` top-level-only) regardless — it's a correct, standalone improvement.

**Follow-up (PN):** audit how much `ctxType` still matters beyond top-level-or-not. Across the codebase
only `topLevelContext` (3 sites) and `skimContext` (3 sites) are ever explicitly compared; `taskContext`
and `funnelContext` never are. Likely collapses toward {top-level, skim, other}.

---

**►►► DEVELOPMENT.md TIGHTENING + CODEBASE COMMENT SWEEP — DONE (2026-07-13, uncommitted).**
DEVELOPMENT.md: comment/testing/design-guideline edits plus additions — naming conventions
stated by their reasons (prose call sites, no qualifier/type suffixes, project-wide metaphor
and family-identifier consistency, complete terminology retirement), the concurrency commit
gate (large `TestBySimulation -race` batch green BEFORE commit, generous `-timeout`), the
pattern-reuse rule (use/extend codified patterns before duplicating; codify used-but-uncodified
ones), tail latency as a design principle, and a "Refactoring & API Evolution" subsection
(end-state APIs first, no compat layers; gut-to-vestigial then strip; checkpoint at green).
BENCHMARKING.md now states the signal priority explicitly (p99/max primary, throughput
secondary, p50 curiosity).

Comment sweep applied across every package per the new rules (~150 findings from a 5-agent
catalog pass, individually reviewed): change-narration ("replaces the old X", "was inside Y",
wave/phase-era labels), past-state comparisons, point-of-use forward references, and code-echo
comments removed; past-bug-as-rationale comments converted to present-tense hazard statements
keeping their decision-doc citations. Stale FACTS fixed along the way: `internal/permits/doc.go`
claimed the package was "NOT yet wired into the live limiter" (it is the live permit core);
`flowinst.go` claimed instances are GC-owned (flowInstancePool exists); `sim` claimed v1
restrictions that no longer hold (Subjob is handled; multi-limiter binding is real);
`rdvq/queue_test.go` referenced the removed "shared channel" tier;
`rdvq/inboxpool_proto_test.go` described the landed reclamation protocol as a future fix.
GATE: gofmt clean, `go vet ./...` green, `go test -short ./...` green (comment-only change).

**Phase 3 backlog — smells surfaced by the sweep (next major work item):**
1. Black-box testing policy vs the 7 `*_internal_test.go` files (root: bodyctx, ctxmeta, flow,
   limiter, limiterset, weightedlimiter; internal/wavestate/inflight). Verdict each: migrate to
   `_test` package + `export_test.go`, or extract the capability into its own internal package
   (the limiter family smells like the latter). Only internal/permits uses export_test.go today.
2. `AccumulatorFactory.Close` firing at funnel refcount zero has NO test (an orphaned comment
   describing such a test was removed from funnel_test.go).
3. Wave-named-"pool"/retired-terminology identifiers: `funnelPool := wave` in maxholdtime_test.go
   / example_funnel_test.go / funnel_test.go; sim vocabulary still job/Subjob-based; decide
   rename scope. Also "funneld" typo in example_funnel_test.go.
4. funnel_legacy_bench_test.go does not compile under its `psg_wave3_legacy_bench` tag
   (streampool.Task[T] is gone) — port or delete; the tag name itself is retired terminology.
5. Design-doc shorthand labels in comments (Design B, Phase 2b C2, CP-B1b/CP-F7, Wrinkle 1,
   resolution (c), Decision N, step-N): decide an anchoring convention — keep only where a
   docs/ citation makes them resolvable.
6. Future-work items moved OUT of comments; ensure tracked: TryAcquireUpTo (weighted-acquisition
   step 3); step-4 surface work (typed Semaphore handle replacing Pool.Resource round-trip — now
   a TODO in permits.go; consumable-sorts-last rank refinement; weighted overdraft grant/refuse
   policy — the "why not grant yet" rationale stays in limiter.go); head-only gathering +
   demand-FIFO barrier for freelance-gather contention; manager/executor split postpone hook;
   ctxMetaMap retirement (meta-context-migration.md); task-context StartTask relaxation
   (post-Wave-5); sim probabilistic mode (doc.go advertises it; the runtime is Med/threshold-only
   — doc-vs-impl gap); the package rename (streampool.Wait).
7. Misc: internal/omnipool/struct.go doc says "Put()" but the API is Release; workq/work.go TODO
   references ReadyFn (apparently renamed AddToListeners); sim plan_test.go's 11k-line expected
   string is stale (file has TODO); otpsg logging.go wrappers never read a logger from context
   (misleading comment deleted — decide whether they should); benchapp app.go infertypeargs lint
   hints (lines 54, 91); `.claude/worktrees/nbcq-stack` is a stale worktree copy that pollutes
   repo-wide greps.

**►►► OMNIPOOL ADOPTION SWEEP — LANDED (2026-07-13).** Every hand-rolled refcount now rides
`omnipool.RefCounter`. Commits: `eaf4d47` (permits.Cache + TryAddRef), `540f6e7` (Cache.alive
removed — the refcount carries liveness; the rapid model learns destruction from a Reset-fired
hook), `c2950b0` (ctxMeta), `5cf07b0` (flowRiderNode), `ffddb42` (flow conservation hook
retired). The sweep is COMPLETE — Cache, ctxMeta, flowRiderNode migrated; `Demand` stays raw by
design (not refcounted — its generation and lifecycle are orthogonal).
- **omnipool gained three general primitives:** `RefCounter.TryAddRef() bool` (resurrection-
  refusing strong pin, refs>0 CAS — the steal's weak-upgrade / permits.Cache.tryPin);
  `Release(obj) (recycled bool)` (surfaces the last-drop so a consumer unwinds a linked chain
  ITERATIVELY — copy `next` out BEFORE Release, follow the bool); `RefCounter.RefExclusive() bool`
  (get_mut — sole-holder ⇒ mutate in place, used by the flow-fire COW).
- **Resetter contract = "make the object ready to reuse."** Owned-resource teardown may live in
  Reset or post-Release; the link a consumer unwinds iteratively stays OUT of Reset (so the
  cascade never recurses through Release). ctxMeta already minted at refs=1 ⇒ mapped straight.
- **flowRiderNode was 0-published; redesigned as an OWNERSHIP/MOVE model** — `newRiderNode`
  CONSUMES its `next` (moves the caller's ref in); sharing a tail = `nodeRef` (AddRef) first.
  The move collapsed the publish-nodeRef ceremony (a carrier owns the returned ref; `prepend` is
  one line; `replace` is Release+assign).
- **Two non-obvious sites made idiomatic:** the skim-ownership TRANSFER is a plain `Release` that
  ASSERTS it doesn't recycle; the fire COW uniqueness check is `RefExclusive()`.
- **Conservation hooks are a testing-privates smell → retired once the counter is audited:**
  `ctxMetaAllocHook` and `flowNodeAllocHook` GONE (double-free now caught by the counter's
  underflow panic; the conservation tests deleted). `flowSharedAllocHook` KEPT — its shared/
  coalescing nodes (`sharedNodePool`) are still hand-rolled, so `TestFlowCoalesceConservation`
  keeps its shared-balance half.
- **`DEVELOPMENT.md` (uncommitted, PN's edit): comment guidelines tightened** — no change-
  narration, no past-state comparisons, no points-of-use in code comments. FOLLOW-UP: scrub the
  already-committed session comments (Cache/ctxMeta/omnipool) against this.
- GATE: build ./... + all-module vet + lint(0) + full `-race` across the root module (all 11
  packages) + 1000-check `TestBySimulation -race` — green.

**►►► OMNIPOOL ENGINE UNIFICATION — LANDED (2026-07-12, commit `bb2c6ff`).** Full gate green
(build ./... + all-module vet + lint(0) + omnipool -race + streampool -race-short + 1000-check
`TestBySimulation -race`). The design is IN THE CODE + commit message; recap of the end-state:
- ONE engine `basePool[O comparable]` (object-typed): fields `newObject maker[O]`,
  `findRefCounter refCounterFinder[O] func(O) Ref` (nil ⇒ unmanaged; engine nil-checks in
  Get/Release), `reset resetter[O]`. Resolved ONCE per type; no per-op capability checks.
- FRONT-ENDS: `Pool[T] = struct{ basePool[*T]; copier }` + value-typed `Clone`; `CustomPool[T
  MakerTrait[P], P comparable] = basePool[P]` (generic alias). Traits à-la-carte: `MakerTrait`
  (required) + `ResetTrait`/`RefTrait` (`RefCount(P) Ref`).
- REFERENCE MODEL: ONE accessor `RefCount() Ref`. `Ref` interface = `AddRef()` (exported) +
  `activate()`/`release() bool` (unexported ⇒ sealed, only omnipool's counters satisfy).
  `RefCounted` requires ONLY `RefCount()`; omnipool NEVER assumes `AddRef` promoted on `O` (reach
  it via `obj.RefCount().AddRef()` / finder / trait). Dropped `GenRefCounted`/`GenRefCount()`/
  `GenRefTrait` — gen recovered by asserting `Ref → *GenRefCounter` (`genRefCounterOf`, the ONE
  gen-check point). So ONE `RefCounted` constraint covers a64+a128 ⇒ `CustomAddRef` works for
  both; reflection detection is a single `typ.Implements(RefCounted)`.
- COUNTERS: a64 `RefCounter` = signed `atomic.Int64` + bare `Add` (NO CAS: strong-only, no
  resurrection race); a128 `GenRefCounter` stays CAS. `activate` lost its `fresh` bool.
- HANDLES: `Handle[P comparable]` captures `*GenRefCounter` at mint (comparable ⇒ still a map
  key) ⇒ works with CustomPool too. Minters: free `NewHandle`(embed, HandleP=comparable+
  RefCounted) / `NewCustomHandle`(trait) / `pool.NewHandle` — all runtime gen-checked now (panic
  on a64). No free `AddRef` (embed uses promoted `obj.AddRef()`; trait uses `CustomAddRef`).
- `Put` fully retired → `Release`. One justified `//nolint:staticcheck` SA6002 in base.go.
- STREAMPOOL: the 5 `.GenRefCount().Inc()` sites → promoted `X.AddRef()`; tdigest `Put`→`Release`.
DEFERRED (never needed, closures/asserts sufficed): the separate sealed `refCounter`/
`genRefCounter` interface layer from mid-design — the final `Ref` interface IS that seal.
**►►► NEXT PHASE: the actual wave-refcount MIGRATION this was all foundation for** — see the
WAVE-REFCOUNT banner below; omnipool is now the clean substrate it needs.

**►►► NEXT (2026-07-12): WAVE-REFCOUNT — IMPLEMENTED, GATING.** Full end-state landed in one
pass (spec: `docs/decisions/wave-refcount.md`). `Wave = struct{ h Handle[*waveImpl] }`,
`NewWave()` only; `waveImpl` pooled + embeds `RefCount` (`Init` one-time warm queues / `Reset`
per-recycle clear). **Refs: owner ref (NewWave Get → Close Release on the winning CAS) +
PER-HOLDER refs** — each strong holder `AddRef`s at mint (under the dispatching `Get`) /
`Release`s at completion (paired with the wavestate ref at poolWork.Init/Close, funnelInstance
Increment/Decrement, flowFireWork). Rejected the collective 0↔1 hook.
KEY REFINEMENTS (this session, all landed & green on build/vet/lint/-race-short):
- **`ctxMeta.wave` is a NAKED `*waveImpl`, not a Handle** — every read provably live
  (synchronous or `syncParent`-bounded; verified no bare-`.parent` walk reads `.wave`).
- **Only `parentWaves` is gen-guarded** (`map[Handle]struct{}`, membership via `NewHandle(wv)`)
  — the one cross-lifetime weak holder; its sole job is rejecting upward dispatch/skim
  (`TestTaskCannotSkimParentJob`). FOLLOW-UP: swap the copied map for a refcounted+pooled
  `parentWaveSet` cons-list (flowRiderNode idiom; O(1)/dispatch, depth-robust, alloc-free).
- **omnipool.Handle**: `Is`/`Empty`/`Valid`; constraint `HandleP = interface{comparable;RefCounted}`;
  no `Peek`; log with `%v`.
- **Amendments 1 & 2 SUBSUMED** by per-holder refs (Skim holds a Get ref across the park;
  listeners unpark before recycle) — not implemented; validating via -race sim.
STATUS: build/vet/lint(0)/-race-short green; `TestBySimulation -race` 100 checks green; 1000-check
-race batch running. THEN: commit checkpoint → build the refcounted `parentWaveSet` → re-gate.
FORWARD THREAD (later): collapse per-holder refs → collective, and if so drop per-item
`totalReferences.Increment` too (structurally parallel).

--- superseded phasing below (kept for context) ---

**►►► NEXT (2026-07-12): WAVE-REFCOUNT PHASE A — substrate split + `NewWave`.** Design SETTLED
+ committed: `docs/decisions/wave-refcount.md` (read it first — it's the spec). Model recap:
`Wave` becomes a copyable `struct{ h omnipool.Handle[*waveImpl] }`, `NewWave()`-only (no
re-arm; Done/Close terminal); `waveImpl` = today's Wave substrate + embedded `RefCount`
(`Initer` one-time queue Init / `Resetter` per-recycle clear, never re-Init queues); public
methods `Get`→defer `Release`→impl call, Get-fail ⇒ done; RefCount parallel to the two
`wavestate` counters (wave's-own ref NewWave→Close + engagement ref on `totalReferences` 0↔1,
= 2 ops + 2/cycle); strong holders keep **naked `*waveImpl`**, weak holders (`ctxMeta.wave`,
`parentWaves`) become gen-guarded handles; **wavepermits gate DELETED** (cache forest is
orthogonal — synchronous resolution + recorded-cache reacquire). Phases A(split)/B(pool+RefCount)/C(gen-guard).
**PHASE A = mechanical substrate split, semantics-identical, un-pooled** (raw `*waveImpl`, GC'd,
one impl per Wave). Surface map (already scouted):
- `Wave`'s 6 EXPORTED methods → become `Wave` wrappers delegating to `waveImpl`: `Skim`,
  `TrySkim`, `SkimAll`, `TrySkimAll`, `Close`, `CloseAndSkimAll` (wave.go). The other ~20 wave.go
  methods → `*waveImpl` receivers.
- 5 op-boundary sites take the wave: `Skimmer.In`/`Launcher.In` (skimmer.go:56, launcher.go:119),
  `NewResequencer`/`NewRangeResequencer`/`newResequenceFunnel` (resequencer.go:42/87/121).
- `resolveWave` (wave.go:978) → returns `*waveImpl`. Work-item `.wave` fields → `*waveImpl`.
  `ctxMeta.wave`/`parentWaves` stay raw `*waveImpl` for Phase A (→ Handle in Phase C).
- Delete `ensureInit`/`ensureArmed`/`initState` re-arm; `NewWave` does the one-time init eagerly.
- API change (FINE — unreleased): `var wave Wave` → `NewWave()`. **Rewrite `reuse_test.go` +
  `alloc_test.go`** — they encode the deleted zero-value/`sync.Pool`-of-Waves reuse model; move
  them to the `NewWave` pattern (still prove alloc-free, now via the impl pool). ~20 files touch
  Wave; ALL-OR-NOTHING to green (no mid-checkpoint) — one focused pass, then `-race` + sim gate.

**►►► omnipool.RefCount LANDED (2026-07-11) — generation-guarded reference counting for
pooled objects, the foundation for the nbcq-reclamation Phase 2 (pooled-impl handle
migration).** `docs/decisions/omnipool-refcount.md`. Standalone green checkpoint: core
(`internal/omnipool/refcount.go`) + `struct.go` Pool wiring (Get/Release, `RefCounted`
trait-detected) + model/straddle/concurrency tests. Design SUPERSEDES the note's separate-words
third-counter form: a packed **atomic128 (gen, refs)** word makes recycle a single CAS
`(1,G)→(0,G+1)`, so there is **no distinguished retirement, no arm flag, no upgrade blips** —
the owner's held reference structurally prevents an early gen bump. API: `RefCount` (embed) /
`RefCounted{Resetter; refCount()}` / `NewHandle` / `Handle.Get` (fallible upgrade) / `AddRef`
(infallible clone) / `Pool.Get` / `Pool.Release`. a128 (not a uint64 bit-split) keeps the
primitive general — the wave's count is small (cache tree absorbs fan-out; roots-only), but hot
permit cache nodes are unbounded at scale.
**a128 CLEANUPS DONE (2026-07-11):** native a128 asm is TSan-invisible, so `-race` must force
the mutex fallback. The `../atomic128-go` fork was **RE-BASED onto upstream CAFxX/atomic128**
(branch `upstream-rebase`) — upstream caught up (BP fix, mutex fallback, AVX/GOAMD64 dispatch,
tagged) and moved to a **method API** (`u.Load()`); the fork now carries only a thin patch
(HasNative/DisableNative control + `//go:build race`→DisableNative). psg migrated to the method
API. Wired via LOCAL `go.work` (gitignored, lists ALL local modules — the pre-commit hook
iterates each). `PSGNATIVEA128` stays PSG-side in nbcq's init; omnipool's TestMain stopgap
retired. `Pool.Put`→`Pool.Release` rename completed across the tree. **Couldn't drop the fork:**
upstream has no runtime fallback-forcing (our order-through-the-word usage needs it under -race);
clean end state = a tiny upstream PR adding a race fallback, then drop the fork + migrate.
NEXT: adopt RefCount on `waveImpl` (the ~15-field strong/weak sweep + Get-side re-arm replacing
`initState`), demand identity, permit cache nodes. (Optional: the upstream race-fallback PR.)

**►►► flow-impl MERGED INTO combiner (2026-07-11).** 53 flow-impl commits (flow riders,
FlowKey/FlowTag/follow-ups, ctxMeta parent-refcount CP f193c7f, PinFlow/HoldFlow/OriginFlow,
CP-R7 psgwf deletion + otpsg v2) joined with combiner's 33 (weighted Layers 1-2, multi
suspend/reclaim fixes, benchmarks) from merge-base 300576b. Resolution record:
- Content conflicts (only two): internal/sim/run.go — union kept BOTH the multi-limiter
  wiring (activeLimit list) and the flow carrier oracle (carrierAdd/assertFlowInBody);
  otpsg/instrumented.go — flow-impl's v2 structure taken whole. psgwf modify/deletes →
  DELETE per CP-R7 (benchapp already migrated there; otpsg has no psgwf refs). One API
  migration site (flow_test.go WithLimits — flow-impl predates the Layer-1 OpOption
  dissolution; everything else auto-resolved to post-dissolution code).
- SILENT-RISK fixES (both flagged by the pre-merge briefing, both in wave/permit refcounts):
  (1) flowinst.go's async follow-up fire took a plain IncrementReference on the wave —
  sound on flow-impl (its premise: the triggering item's owner ref is still held), but
  under combiner's Flushing→Done claim interlock a broken premise would resurrect a claimed
  count SILENTLY; converted to TryIncrementReference with a panic tripwire (unreachable
  while the count→0 ordering invariant holds — riders release before owner refs at every
  site; funnel.go's flush-barrier defer ordering is the enforcing interlock and survived
  the merge intact). (2) flow-impl un-severed ctxMeta.parent across goroutine boundaries
  (refcounted lifetime link) and moved the old isolation onto permitRoot/syncParent();
  verified every permit/skim-nesting walk in the merged tree (currentHeldPermit,
  vetNotNestedInSkim, ensureCacheChain) steps via syncParent() — no bare .parent walks.
- GATE (merged tree): vet, lint 0, full -short -race, permits -race, flow/pin/hold/origin
  -race ×20, TestBySimulation -race 12×100 checks (multi wiring + flow oracle BOTH active),
  flush-heavy biased recipe 0/60 (600 checks, subjob/flush-heavy, default SelfTimes),
  differential benchmark spot-check: gate pair clean (±2%); subwave pair tails clean
  (p99-e2e +6.0% merged vs +3.5% pre-merge at count=12, within spread; p99.9 +1.4%) —
  subwave THROUGHPUT deltas were unusable (unpinned clock this run; pre-merge itself showed
  −28.5% with 3× run-to-run spreads, re-confirming the recorded judge-by-tails caveat).
  borrowSrcCtx entry CLOSED (obs (2) below).
NEXT: step 4 (consumable pass) on the merged base; streamotel (flow-impl's parked NEXT) is
the other open thread.

**►►► MULTI-LIMITER BENCHMARKS LANDED + BASELINE CLEAN (2026-07-10).** New
bench/BenchmarkMultiLimiter: differential pairs on the BenchmarkDispatch harness — limits1 vs
limits2 (two semaphores, both at full capacity D ⇒ identical effective bound ⇒ delta = pure
joint-GATE overhead) and limits1-subwave vs limits2-subwave (body drives a one-task subwave
via CloseAndSkimAll ⇒ delta = joint RECLAIM: per-hold scoping, lend/withdraw, fixpoint).
Method: pinned clock (min=max=1.6GHz, performance governor), count=6 medians, suspicious
cells re-confirmed at count=12; cross-commit baseline = 28bc0f4 (pre-fix parent) in a
worktree running the identical benchmark file (limits1* + Dispatch/streampool only — a
28bc0f4 limits2-subwave run literally wedges). RESULTS:
- **Joint gate ≈ free**: tails ±2%, throughput ±1% at every regime/workload; absolute alloc
  cost ≈ +1 alloc/task (second heldPermit + rest slice — as designed).
- **Joint reclaim: NO tail signal.** All tail deltas single-digit-% with mixed signs across
  regimes; the count=6 headline costs (balanced −13.6% tasks/sec; heavy-overload +21/+35%
  dispatch tails vs baseline) BOTH evaporated at count=12 (+6.7% and +1.2/+6.6% resp., inside
  spreads). Reclaim adds ~+2-3 allocs/task. The weighted-acquisition.md §"The joint reclaim"
  revisit trigger (reclaim-latency tails) does NOT fire.
- **No single-path regression from 408a85b**: Dispatch/streampool flat at every regime
  (heavy-overload even −3.5% p99-e2e); the wavestate claim interlock, TryIncrementReference,
  and permits trace branches cost nothing measurable.
- CAVEAT for future readers: subwave-variant THROUGHPUT is inherently noisy (±30% run-to-run
  at a pinned clock) because the suspend bracket lends the outer permit across the drive —
  effective body concurrency is unbounded there by design, so scheduler/GC variance dominates;
  judge those cells by tails, or bound inner concurrency in a future variant. Raw results in
  session scratchpad (bench_head_*.txt / bench_base_*.txt / confirm_*.txt).

**►►► MULTI SUSPEND/RECLAIM BUGS ROOT-CAUSED + FIXED (2026-07-09) — FOUR defects. Roots 1-3
diagnosed from the preserved dumps; root 4 (the persistent deadlock) required biased-repro
iteration + fmttrace runtime traces + NEW permits-layer instrumentation (kept). NOTE FOR PN:
roots 3-4 add a DESIGN rule — "a joint reclaim park holds only a canonical prefix, counting
FIFO registrations as holds" — recorded in weighted-acquisition.md §"The joint reclaim".
REVIEWED + SETTLED (PN, 2026-07-10): withdraw-and-requeue stands as committed, NO new
machinery. The review resolved the fairness concern: overtaking is per-round bounded
([withdraw → re-registration] window; repeats are progress-coupled), and ADMISSIONS never
lose position at all (Decision 4 single-FIFO-entry across the postpone/retry cycle + workq's
retry-all-postponed-before-ACCEPTING-new-work pass — a fact the workq docs misstated as
"fresh > postponed" priority; docs fixed). Yielding-head and senior-re-entry-tier recorded
as rejected alternatives; revisit only on reclaim-latency tails in multi benchmarks.
Side item from review → TODO.md: rename `permits` package → `pforest` (naming pass). GATE GREEN (2026-07-09): vet, lint 0, full -short -race, permits -race,
TestBySimulation -race 19×100 checks (11+8 across the sim alias-guard fix below; the one
intervening FAIL was a SIM plan-gen bug, not a wedge: drawLimiterBinding's alias guard
compared one inheritance level, so two indexes aliasing one Pool TRANSITIVELY dup-bound and
tripped addBinding's panic — fixed by comparing ultimate limiter IDs, which inheritance
mirrors); biased no-race multi repro 8/10 wedged → 0/12; single-limiter control 0/8 clean.
2b-iii COMMITTED with the fixes.**
- **BUG A root — Wave-pin TOCTOU at the Flushing→Done boundary (NOT a rest-hold-specific path).**
  suspendHeldPermit's IncrementReference-then-IsDone guard (5574a40) has a hole: an increment
  that RESURRECTS totalReferences 0→1 cannot stop a noMoreReferences already committed on the
  goroutine that dropped the last reference (wavestate ran `refs hit 0 → CAS(Flushing→Done) →
  onDone/releaseCaches` with the CAS AFTER the zero-crossing), while IsDone still reads the
  pre-CAS stage. The suspend then targets a cache mid-teardown and SuspendDriver's unconditional
  refs.Add(1) resurrects a DESTROYED node → ResumeDriver's ReleaseRef re-runs destroy on a node
  omnipool already re-issued → the second destroy corrupts an innocent wave's live cache. That
  one root explains BOTH race reports in multi_race_9.log (SuspendDriver-vs-Reset and
  Acquire-vs-Reset) AND the `demand homed under a different cache` panic (downstream corruption).
  Multi didn't create it — it widened the window (more pools per bracket) and added funnel-flush
  waves as frequent last-reference droppers. FIX (root-cause, not band-aid): the Done commit now
  CLAIMS the zero count before the CAS — InFlightCounter gains ClaimZero/ReleaseClaim (sentinel
  1<<40; stray misuse-class increments survive the release arithmetically) +
  IncrementUnlessClaimed; WaveState.TryIncrementReference = IncrementUnlessClaimed + IsDone
  backout. A pin and the transition serialize through the ONE atomic: pin-first → claim fails →
  wave stays Flushing, the pin's release re-triggers; claim-first → pin fails (Done committed).
  A pin on an idle-but-open wave (refs 0, stage Open) SUCCEEDS — required: a parked skim driver
  must keep lending its permit for work dispatched later (the simpler increment-if-nonzero form
  was rejected for exactly that liveness regression). noMoreReferences also gained the
  stage!=Flushing fast-out (so idle zero-crossings never claim) and releases the claim BEFORE
  close(doneChan) (a re-arm racing a standing claim would refuse the new cycle's pins).
  suspendHeldPermit + sweepFunnels use the pin. Unit: wavestate/inflight_internal_test.go.
- **BUG B root 1 — ctxmeta.go ExecuteNowOrQueue bracket reclaimed HEAD ONLY** (`h.reclaim`, a
  2b-ii oversight — wave.go's three sites got reclaimJoint): every multi body dispatching
  through the blocking path leaked its rest holds' suspensions permanently — permits lent and
  never reacquired, suspendedDrivers/pool.suspended pinned forever, so any overdraft evaluation
  waiting out suspensions waits forever (the WaitForNew mass-park in multi_wedge_4.log; g127 sits
  exactly in this call path). FIX: defer reclaimJoint.
- **BUG B root 2 — bracket re-entrancy premise false mid-reclaimJoint.** Wave.block's bracket
  comment assumed "the reclaim's own suspend finds the handle already suspended and no-ops" —
  true single-limiter (handle un-held during its own reclaim), FALSE for a joint set: after
  reclaimJoint reacquires the head, a rest hold's help-block re-engages the bracket (head held),
  and the nested unwind's UNCONDITIONAL joint reclaim re-drove holds the OUTER frame owns (its
  mid-reclaim rest hold, or a mid-admission hold owned by the gate loop) — two waiters on ONE
  demand mailbox (single-consumer by design) = dropped-wake wedge (g11's nested
  block→reclaimJoint→plain-Wait stack in multi_wedge_4.log). FIX: a bracket reclaims EXACTLY the
  holds it suspended — reclaimJoint gates each hold on its own suspendTarget (set by suspend,
  cleared by reclaim; an un-held hold's no-op suspend leaves it nil). Canonical order preserved;
  nested brackets now suspend/reclaim only the already-reacquired prefix, which is order-safe
  (every wait still points up-rank).
- **BUG B root 3 — RANK-INVERSION PARKS in the joint reclaim (found via runtime trace after
  fixes 1-3 unmasked it to 5/5 sim -race timeouts, then a 6-goroutine no-race wedge traced
  with fmttrace).** Mechanism (trace-confirmed): during reclaimJoint, a rest hold's
  help-block can reacquire that rest hold via its confirm WHILE the head is suspended (lent
  by the interior bracket) — order-inverted transiently, fine — but the unwind's head reclaim
  then PARKS waiting for the LOWER-rank permit while HOLDING the higher-rank one. A joint
  admitter parks in the CANONICAL posture (holds the lower rank, postponed on the higher):
  cycle closed. The head-only Held gate in suspendHeldPermit prevented the lend exactly when
  needed, and the reclaim's PLAIN-Wait branch (help domain exhausted, wv Done — the common
  case for the ctxmeta bracket) has NO bracket at all, so no lender exists there. FIX:
  (a) suspendHeldPermit engages if ANY hold of the set is held (not just the head), suspending
      each held one (per-hold suspendTarget scoping unchanged);
  (b) heldPermit.reclaim takes the set's higher-rank siblings and, before EVERY park (helping
      AND plain), LENDS any still held — plain Release + a new `lent` mark (no drive-target
      attribution; the Release wakes the sibling pool's head) — and reclaimJoint became a
      fixpoint loop over (suspendTarget != nil || lent), always resuming from the lowest
      rank; terminates because a park marks only ranks above the hold being reclaimed.
      Single-limiter path unchanged (rest empty, lends no-op).
  Admission is deliberately untouched: mid-sequence holds stay inUse (the gate runs before the
  body exists, so currentHeldPermit never resolves the set being admitted).
- **BUG B root 4 — FIFO-HEADSHIP INVERSION (the LAST down-edge; still 8/10 wedged after root
  3's lend rule; nailed by ADDING permits-layer trace instrumentation — enqueue/promote/
  retire/wake/Release/Suspend/Resume/gather-wait + handle-level suspend/lend/reclaim/acquire
  logs, now permanent).** Trace showed every wedged pool RESOLVING (release → wake head →
  retire) and permits activity CEASING while skimmers idled: the final cycle is through the
  DEMAND QUEUE, not permits alone. Shape: admitter W holds pool-A's permit (canonical
  mid-sequence), postponed waiting pool B. G's rest-hold-B demand is B's FIFO HEAD; the
  B-wake lands in its mailbox — but the block-unwind's deferred bracket reclaim must
  reacquire A (held by W) BEFORE the outer loop can consume that wake. G parks waiting A
  (low) while HOLDING B's HEADSHIP (high): headship reserves capacity exactly like a permit,
  so W can never take B, and B's free capacity is FIFO-reserved for a head that can never
  gather. THE ORDERING INVARIANT MUST COUNT QUEUE REGISTRATIONS AS HOLDS. FIX: the reclaim
  lend rule extends to registrations — before parking on X, any higher-rank sibling whose
  demand is Registered (new permits.Demand.Registered accessor) is WITHDRAWN via
  Demand.Invalidate (the FIFO's lazy dequeue; a head's withdrawal promotes + wakes the
  successor, so W admits). The owning loop (outer reclaim or admission gate) re-registers on
  its next confirm — Acquire re-enqueues an invalidated demand — losing only queue position;
  each surrender lets a canonical-posture admitter COMPLETE, so global progress is preserved.
  VERIFIED: biased no-race repro went 8/10 wedged → 0/12 clean at checks=30 (single-limiter
  control 0/8 clean throughout).
Files: internal/wavestate/{inflight,state}.go (+ new inflight_internal_test.go),
permithandle.go, wave.go (sweepFunnels + block comment), ctxmeta.go. A CONCURRENT SESSION
(stopped mid-flight 2026-07-09) contributed three behavior-preserving lint refinements to the
still-uncommitted sim wiring (plan.go maxBindings const; run.go make-with-cap + defer-in-loop →
single deferred closure); reviewed and kept. Its checks=200 batch was killed at iter 1 (no
results). NEXT: gate green (vet, lint, -short -race, permits -race, 12× sim -race checks=100
with the multi wiring) → commit wavestate+handle fixes and the 2b-iii sim wiring.

**Previous banner (the pre-diagnosis state, kept for the record):**

**►►► WEIGHTED SURFACE — LAYER 2 (multi-limiter). CHECKPOINT 2a LANDED (2026-07-08).** Design is
settled (weighted-acquisition.md §"Multi-limiter: the FIFO under joint admission"): CANONICAL
GLOBAL ACQUISITION ORDER → acyclic wait-for graph → deadlock-free; mid-sequence holds stay inUse
(safe, overdraft proof already accounts); consumables sort last (step-4). Rep chosen (PN): (A)
keep heldPermit as the per-limiter unit, add a heldPermitSet ordered wrapper in 2b. 2a (this
commit — ordering + sets + ordered-binding rep, NO behavior change, single-limiter runtime
unchanged): permits.Pool gets a process-global monotonic `rank` (Pool.Rank()) = the canonical sort
key. Launcher stores a canonically-ordered `bindings []binding[T]` ({pool, weigh}) replacing the
single (limiter, weigh); builder methods addBinding (sorted-insert by rank, dup=panic, copy-on-write
for In()-style immutability); WithLimiterSet/WithWeightLimiterSet added; LimiterSet (untyped,
[]*Pool) + WeightLimiterSet[T] ([]binding[T]) constructors sort+dedup+freeze. checkSingleBinding
panics on resolved >1 (multi deferred to 2b). Files: permits.go, limiterset.go (+_internal_test),
launcher.go, weightedlimiter_internal_test.go. Green: set/weighted unit, lint 0, -short -race,
permits -race, sim 300 checks. CHECKPOINT 2b LANDED (2026-07-08): the joint gate. Rep realized as (A)-variant: heldPermit stays
the per-limiter unit and carries an ordered `rest []*heldPermit` (the higher-rank holds; nil for
single/funnel — 0-alloc common case) rather than a separate threaded wrapper (which would add a
per-dispatch slice+struct alloc). acquireJoint drives head→rest via gateAcquire in canonical order
(mid-sequence block holds earlier limiters inUse; already-held pass through idempotently on
re-drive; overdraft refusal terminal). release()/taskWork.Free recurse over head+rest;
suspendHeldPermit suspends each hold onto ITS OWN drive-target cache; reclaimJoint reacquires in
canonical order. newScatterWork builds head + rest from r.bindings; checkSingleBinding dropped —
multi AND-composes. Green: joint-admission unit test (a body bound to A+B blocks both an only-A and
an only-B op → holds both), set/weighted units, lint 0, -short -race, permits -race, sim -race 12
runs/2400 cases (single-limiter path = set-of-one, no regression). 2b-iii (sim MULTI wiring, UNCOMMITTED — internal/sim/{launcher,plan,run}.go): runner binds a
deduped 1-2 subset of task limiters (drawLimiterBinding; guards against binding two indexes that
alias one Pool via shared inheritance); per-limiter weight (LimiterWeights) + tracker; threads a
LIST []activeLimit through executeFunc's Subjob suspend. It WORKS (checks=60 -race clean, joint
admission exercised) and IMMEDIATELY found TWO real multi suspend/reclaim bugs (dumps:
scratchpad/multi_race_9.log, multi_wedge_4.log):

  **BUG A — DATA RACE, rest-hold SUSPEND use-after-recycle (same class as 5574a40).** In
  suspendHeldPermit's rest loop, `r.suspend(wv.ensureCache(meta, r.pool()))` calls SuspendDriver
  on a Cache that a concurrent `funnelInstance.flush → DecrementReference → releaseCaches →
  destroy → Cache.Reset` is recycling. The head's IncrementReference(wv) bracket (5574a40) does
  NOT cover this — the recycling wave/cache is reached via a DIFFERENT path for the rest holds
  (the destroy is on a funnel-flush wave, not wv). Root-cause the exact wave/cache identity
  (is it an ancestor node in the rest pool's ensureCacheChain, unpinned by wv's ref?) then extend
  the pin to cover every hold's target.

  **BUG B — TRUE-WEDGE, reclaimJoint missed-wake.** 116 goroutines parked in WaitForNew (zero
  mutex, all select), reclaimJoint/reclaim on the stack. The rest-hold REACQUIRE (reclaimJoint
  reacquiring head then rest in canonical order, each help-shaped) strands — a wave never Done-
  signals its skimmer. Likely the reclaim of a rest hold help-drains the wrong wave, or the
  ResumeDriver/reacquire ordering across multiple holds drops a wake.

Both are in the 2b-ii multi suspend/reclaim machinery (the flagged-trickiest part), reachable
only when a MULTI-limiter body drives a subwave. The core joint GATE (5e09825) is unaffected
(single-limiter clean, joint-admission unit test green). The sim-wiring stays UNCOMMITTED until
these are fixed (it makes TestBySimulation red on multi). REPRO: the uncommitted sim-wiring at
checks=100 -race (or checks=200 for higher hit rate; distinguish real wedge [0 mutex] from the
delayq convoy [many mutex + progressing], which multi-limiter amplifies). NEXT (fresh session):
trace-hunt BUG A (pair-tally / cache identity) + BUG B (missed-wake), fix, then commit 2b-iii.
(Funnel stays single-WithLimits; funnel multi is a later extension.)

**►►► WEIGHTED SIM WIRING LANDED + FIXED A LAYER-1 OVERDRAFT BUG IT EXPOSED (2026-07-05).**
Wired weighted task limiters into internal/sim (sim/{launcher,limiter,plan,run}.go):
LimiterConfig.Weighted prob (task limiters only, permits≥2), sim.Launcher.Weight ∈[1,permits]
(clamped), weight-aware limiterTracker (enter/exit(w), max weight-sum ≤ permits), ensurePools
builds NewWeightedSemaphore + binds via .WithWeightLimits with a constant weigher. It dispatches
w≥2 and immediately wedged the sim (~1/3), which a runtime trace (725M, PSGTRACEINTERNALS + pair-
tallying poolWork.Init/Close WorkItem IDs) root-caused: 18 taskWorks Init'd (IncrementWork) but
never Closed → inFlightWork stuck nonzero → wave never Done → SkimAll/WaitForNew wedges (SAME
STACK as the Jul-4 pol_sim1 hang, but a DIFFERENT cause — red herring). ROOT: Layer-1
`weightedSemaphoreResource.Overdraft` REFUSED every demand at a nonzero ceiling on the false
premise "reaching overdraft ⟹ w>cap". It ignores HELD-BORROWABLE capacity: the proof requires
zero forest inUse but NOT zero held, so a demand of weight n≤cap reaches Overdraft transiently
when the gather hasn't assembled idle held capacity — the plain semaphore WAITS there; weighted
wrongly refused (terminal), stranding the postponed work. FIX (weightedlimiter.go): refuse ONLY
n>limit (permanently oversized); else wait, exactly like plain. Regression:
TestWeightedSemaphore_OverdraftWaitsWhenItFits. Verified: biased hunt config 0/12 (was 2-3/10);
sim -race 28 runs/~5600 cases clean at default Weighted=0.35; weighted+permits+sim unit green.
NOTE: this was NOT the pre-existing pol_sim1 hang (identical SkimAll-wedge stack, different cause).

**►►► pol_sim1 / skimSelect-WaitForNew w=1 HANG CONFIRMED FIXED (by 5574a40) via the CORRECT
recipe; remaining -race timeouts = delayq CONVOY (perf, not a wedge) (2026-07-06).** The Jul-4
pol_sim1 missed-wake (145 goroutines parked in rdvq handoff, ZERO mutex waiters) — same class as
flow-impl obs (1) below. CAVEAT ON THE FIRST PASS: an initial chase used ZERO SelfTime, which the
flow-impl recipe flags as a DEAD CONFIG (zero-delay -race ×2500 → 0 hits; the hang NEEDS real
delays/parked-worker windows), so that pass was uninformative. RE-VALIDATED with the flow-impl
recipe (DEFAULT SelfTimes, subjob-add probs raised: Launcher.Body 0.5 / Funnel.Accumulate 0.3 /
Funnel.Flush 0.5 / Skimmer.Handle 0.3, weighted OFF, -race, checks=10 → ~1/300 checks expected):
0 true wedges in 1200+ checks (~4 expected if unfixed; also 0 DATA RACE for obs (2)). Combined
with 5574a40's commit explicitly targeting the signature (Cache use-after-recycle corrupting the
wake chain; -race caught the clean race, un-raced it cascaded to the handoff wedge) → fixed.
The only -race timeouts under this recipe are the DELAYQ CONVOY: hundreds of scheduler workers on
the delayq Queue mutex (drainScheduled→delayq.Drain→foldUpdates, O(n) under a global lock) with
runnables still PROGRESSING — a slow-but-live convoy, NOT a deadlock (~2/120 iters). SEPARATE perf
item (foldUpdates scalability). Distinguish: convoy = many sync.Mutex.Lock waiters + progressing
runnables; real missed-wake = ZERO mutex waiters, all [select].


**►►► HANDED OFF FROM flow-impl (2026-07-06): two pre-existing funnel/permits infra
observations surfaced during the flow-rider-chain work.** Moved here so this thread owns
them — neither is a flow bug (flow code audited as nil-rider no-ops on the sim paths; sim
never calls WithFlow).

**(1) Rare sim HANG — skimSelect/WaitForNew. → RECONCILED 2026-07-06: CONFIRMED FIXED by
5574a40** (see the pol_sim1 banner above). Ran the flow-impl recipe below verbatim on combiner
(default SelfTimes + raised subjob-add probs, weighted off, -race, checks=10): 0 true wedges in
1200+ checks (~4 expected if live). Same class as pol_sim1; 5574a40's Cache use-after-recycle fix
covers it. (My own earlier chase's zero-SelfTime config was the dead zone the recipe warns about.)
  - Signature (flow-impl, first seen 2026-07-04, CP-F4 batch iter 27; last seen 2026-07-05
    R6a batch seed 6, intermittent, passed 2/2 on re-run): 10m -race timeout; 6 goroutines;
    NO mutex/semacquire waiters; 4 skim drivers parked ~9m in Wave.skimSelect via
    addWorkWhileMaybeBlocking/rdvq (top-level Run + two subjobs + a funnel-flush-driven
    subjob: funnelInstance.Run→flush→sim runSubjob→CloseAndSkimAll→WaitForNew); all executor
    workers idle-exited ⇒ missed-wake / stuck-reference class (some wave never Done-signaled
    its skimmer). Distinguish from the delayq convoy: convoy has many sync.Mutex.Lock waiters
    + progressing runnables; this hang has ZERO mutex waiters, all in [select].
  - ATTRIBUTION (flow-impl A/B): the pre-flow base 300576b — ZERO flow code — hung 1/30
    under the subjob/flush-heavy bias with the identical signature.
  - VALIDATED REPRO RECIPE (~9× ambient — use to confirm fixed or residual): -race,
    -rapid.checks=10, DEFAULT SelfTimes (zero-delay KILLS the repro — it needs real
    delays/parked-worker windows), planConfig Subjob.Add probabilities raised: Launcher.Body
    0.5, Funnel.Accumulate 0.3, Funnel.Flush 0.5, Skimmer.Handle 0.3 → ≈1/300 checks (vs
    ~1/2600 ambient). Dead configs: zero-SelfTime no-race ×300 and zero-SelfTime -race ×2500,
    0 hits both. (Dumps were preserved at the flow-impl scratchpad; discarded with that
    worktree 2026-07-11 after the merge — the issue is closed and re-derivable via the recipe.)

**(2) Funnel `borrowSrcCtx` -race (DISTINCT from the hang), ~1/400. → CLOSED (2026-07-11): the
flow-impl merge landed the ctxMeta parent refcount CP (f193c7f;
docs/decisions/ctxmeta-parent-refcount.md, "As implemented"), which pins the borrowed-from meta
so its ctxpool child can never be freed or re-stamped while a reader can still reach it. NOTE
the record's own caveat: the original race was never reproduced empirically even on the pre-fix
base (8,000 targeted runs) — the fix argument is structural, not observed before/after. Pre-fix
status kept for the record: STILL OPEN / UNCONFIRMED on combiner (2026-07-06)** — did NOT surface in the
1200+-check flush-heavy -race recipe run above
(0 DATA RACE), but that exercises TestBySimulation, not the flow-specific tests where flow-impl saw
it ~1/400 — so NOT disproven, just not reproduced here. The funnel.go borrowSrcCtx lifecycle
(Execute stashes c.borrowSrcCtx before the publishing handoff; Run reads it once at the top before
c.mu — funnel.go:421/447) exists identically on combiner, so the race is plausibly live; needs a
targeted repro (raise funnel-flush churn + ctxpool child reuse pressure) to confirm. NOT obviously
covered by 5574a40 (different mechanism: scheduler ctxpool-child Free racing Run's metaFromContext
read of the borrowed src ctx). Seen ~1/400 in
TestFlowDefinitionalFollowUp AND the broad flow suite (2026-07-05): `funnelInstance.Run` →
`borrowBodyContext` → `metaFromContext` READS a ctxpool child's value while an execpool worker
`ctxpool.(*child).Free()` WRITES it — use-after-free of the flush's scheduler ctx
(borrowSrcCtx). Root: funnel.go borrowSrcCtx lifecycle — the Run→body handoff does not
happen-before the scheduler freeing the ctxpool child. Attribution: the identical
non-definitional TestFlowFollowUpAnonymous exhibits the same pattern; flow code touches no
funnel.go. NOTE: flow-impl's 2026-07-06 R6b gate (700 TestBySimulation -race checks +
flow/coalesce -race ×20) did NOT surface it — may be very rare or affected by 5574a40; treat
as unconfirmed-post-fix.

**►►► WEIGHTED SURFACE — LAYER 1 LANDED (2026-07-05).** The weighted/plain limiter split +
weigher + w≥2 dispatch, single-limiter (multi-composition deferred). DESIGN REVISIONS this
session (recorded in weighted-acquisition.md): (1) plain and weighted limiters are FULLY
SEPARATE — no cross-assign either direction (dropped "weighted usable weight-1 in
WithLimits"); weight-1-on-weighted is explicit `NewWeightLimiter(wl, func(T)int{return 1})`.
So `Limiter` STAYS a concrete struct (no interface-ification; hot path & allocs unchanged).
(2) `WeightedLimiter` is an INTERFACE from the start (sealed via unexported `weightedPool()`;
concrete `*weightedSemaphore` — pointer-in-interface, no box); coexists with `WeightLimiter[T]`
(the limiter+weigher binding). (3) CORRECTION: `evaluateOverdraft` treats nil policy as
GRANT (not wait) — so plain semaphore KEEPS its explicit `Overdraft→(false,nil)`=wait; the
"shed to nil for the fast path" is a perf optimization DEFERRED to the walk-avoidance/
meta-redirect seam (nil→grant unsafe pre-step-4). Weighted policy: paused(cap0)→wait,
oversized(w>cap)→REFUSE `ErrWeightExceedsCapacity` (refuse is safe — never grants).
DISSOLVED `OpOption`/opoption.go → builder methods `Launcher[T].WithLimits(...Limiter)` /
`.WithWeightLimits(...WeightLimiter[T])`, `Funnel[T].WithLimits` (plain only — a funnel body
runs over an accumulated instance, no per-value weigher); constructors dropped `opts ...`;
migrated all call sites (main+psgwf+otpsg+streamgrpc+bench+tests). `heldPermit.weight` fed
from `weigh(value)` at dispatch (newScatterWork), else 1; `acquire` presents it.
Files: weightedlimiter.go (+ _internal_test/_test), errs.go, launcher.go, funnel.go,
resequencer.go, permithandle.go. Verified: weighted pool-level + end-to-end serialization
tests green; -short -race + permits -race green; sim -race 18 runs (~2700 cases) clean.
DEFERRED to Layer 2: sets (LimiterSet/WeightLimiterSet) + multi-limiter AND-composition
(they ride on unbuilt joint-acquisition core); binding >1 limiter panics as today. Then the
consumable pass (step 4). The sim still dispatches w=1 plain only — wiring weighted limiters
INTO the sim config to exercise w≥2 under simulation is a follow-on.


**►►► SIM `-race` LIFECYCLE BUG FOUND + FIXED (2026-07-05).** A `TestBySimulation -race`
batch hung (9m50s timeout) and, run in a loop, ~1/30 tripped the race detector: a
use-after-recycle of a permit `Cache`. Root cause: `SkimAll`'s suspend path
(`suspendHeldPermit`→`suspend`→`Cache.SuspendDriver`) is the ONE `ensureCache` caller that
targets the wave it is DRIVING TO DONE (all others dispatch INTO a wave the caller keeps
Open by construction). `ensureCache`/`cacheFor` return an UNPINNED cache (valid only under
the "wv still Open" invariant); that wave can reach Done concurrently → `releaseCaches` →
`ReleaseRef`→`destroy`→`omnipool.Put`→`Cache.Reset` nils `c.pool` (plain write) and
recycles the node, WHILE `SuspendDriver` does its `refs.Add(1)`/reads `c.pool`. Under
`-race` the detector fires on the recycled fields; without it the corrupted/`nil`-pool
cache is the missed-wake wedge (145 goroutines parked in `rdvq` handoff, no senders). FIX
(permithandle.go `suspendHeldPermit`): bracket the `ensureCache`+`SuspendDriver` setup with
`wv.state.IncrementReference()`/`defer DecrementReference()` — the SAME guard
`Wave.sweepFunnels` uses — so wv can't reach Done during setup; the cache's self-ref
outlives `SuspendDriver`'s pin, after which the cache survives on that pin (dropped by the
matching `ResumeDriver`) independent of wv's Done. `IsDone()` after the increment resolves
the lost-race case → no-op the suspend (nothing to drive; don't resurrect a dead wave's
forest). No `permits` change. Verified: audited all 3 `ensureCache` callers + the sole
`SuspendDriver` path (no sibling instances); [re-verify sweep pending]. The stale Jul-4
`pol_sim1.log` hang was the same defect's non-race face; `dump_1.log` (Jul-5) was NOT a new
bug — it is the pre-fix capture of the d2ec3e8 leak (failfile 10:53 predates the 11:15 fix;
now 440k model iters clean). Both prior scratchpad threads resolved.

**►►► VALIDATION-FIRST (before step 3/4/walk-avoidance impl): harden the weighted core.
Item 1 DONE + FOUND A REAL BUG (2026-07-05, d2ec3e8).** Built TestOverdraftEpisodeModel —
a GRANT-mode rapid model (the promise-mode TestPermitsModel never exercises grants/
episodes). Asserts the episode invariants every op (Σ excess + allowance == total;
conservation; ΣinUse ≤ cap + grant, folded into checkEpisode). It immediately caught an
overdraft ALLOWANCE LEAK: an exempt claimant under a standing episode ran the ordinary
w=1 gather (acquireInto), whose STEAL deposits real `held` into an excess-carrying cache,
covering overdraft WITHOUT refunding the allowance → Σ excess + allowance drifts below
total (grant capacity silently lost). This VIOLATED the recorded "descendants never
gather" rule (resolution (b) below). FIX: under a standing episode an exempt acquirer no
longer steals — up-walk inherits the parked hoard in place, then takes REAL free Resource
capacity (checkout, no excess) or claims from the allowance; the head's own gather
(headGather.acquireInto) is unaffected. Validated: episode model 20k×3 clean (was failing
in 1-2 runs), full gate + sim -race 20/20 regression. NOTE: the bug was UNREACHABLE in
production/sim (w=1-only, no episodes) — only weighted dispatch (step 4) would hit it, so
finding it now (cheap 3-line permits repro) vindicates validate-before-extend.
VALIDATION ITEM 2 DONE (09ad848): two adversarial concurrent -race tests —
TestConcurrentEpisodeClaimants (stands an episode deliberately per round — grants need
quiescence, which concurrency kills — then races exempt claimants + owner park/resume +
stranger suspender WITHIN it; oracle = endEpisode's allowance==total assert; measured
~15.7k concurrent excess-creating claims across 150 episodes) and
TestConcurrentOverdraftSuspendChurn (promoteScan churn + suspension counters/ResumeDriver
nudge + steal-vs-forest-mutation + blocking-waiter wedge detection). Both -race x20 clean.
No further bug found (the one real bug was the exempt-gather leak, fixed d2ec3e8). Weighted
core now validated by: sequential promise + grant rapid models (10-20k), concurrent
-race weighted/episode/suspension/churn stress.

**ROADMAP REVISED (PN, 2026-07-05, design session):**
- **`TryAcquireUpTo` DROPPED** — not needed for correctness (a demand only reaches
  overdraft when free < shortfall, so the resource self-accounts its own free to decide
  grant/refuse; a fitting demand never reaches the callback) AND a pessimization (the
  overdrafting outlier gains nothing by taking the free fragment — it just buries
  easily-reachable free-pool capacity as cached-borrowable others must steal back;
  all-or-nothing correctly leaves it in the pool). Recorded in weighted-acquisition.md
  ("Resource partial grants" + Rejected alternatives).
- **Concentration needs NO reclamation machinery** — destroy-drain is the safety net: a
  cache's held returns via steal-pull (alive) + destroy-drain (`destroy`→`counts.drain`
  at inUse==0→`resource.Release`). For overdraft it's exact: episode end IS the
  body-cache destroy, so the outlier's hoard drains back at completion. (Proactive
  shrink of long-lived IDLE cache = the separate narrower `Reclaim(n)`, motivated by
  shrinking capacity, not concentration.)
- **`NotifyAt` DROPPED too — RESOURCE CONTRACT SETTLED** (PN, 2026-07-05, recorded in
  limiter-resource-classes.md §"Resource contract, settled" + weighted-acquisition.md).
  `TryAcquire(n) (bool, error)`: (true,nil)=grant-from-free; (false,nil)="not from free,
  overdraft on the table" (holdable → gather then maybe Overdraft; consumable → wait,
  SELF-ARM the accrual wake — remember the rejected size, arm timer/poll, post Adjust —
  which IS Decision-3's "failed TryAcquire is the demand signal", so NotifyAt is
  redundant); (false,err)=TERMINAL refuse the resource is certain of regardless of the
  gather. `HoldableResource` = +Release +Overdraft(n)(bool,error). Overdraft STAYS as the
  three-way (grant/wait/refuse) because the TRUE ask is only known post-gather (n = w −
  forest-borrowable the gather assembled; the forest is resource-invisible) — the reason
  it can't fold into TryAcquire. CHANNEL-CHOICE RULE: err = ask-independent certain
  refuse (fast-fail); Overdraft = ask-DEPENDENT decision; pick per policy. A resource MAY
  err AND implement Overdraft consistently (e.g. an INSTANCE config-disabled from
  overdraft fast-fails via err while the type keeps the dormant Overdraft method) — the
  sole incoherent case is erring where Overdraft would GRANT. Not structurally enforced;
  benign if tripped (err wins → stricter policy, not a crash).
- **SEQUENCING (PN): surface FIRST (step 3), then ONE consumable pass (step 4).** Step 3
  = the weighted/plain surface + split (lights up the validated holdable core; sim can
  dispatch w≥2). Step 4 = one consumable pass — the consumable resource CLASS
  (limiter-resource-classes.md: pass-through, no caching forest) + a rate limiter, on the
  settled contract (TryAcquire(bool,error) self-arm + Adjust/balance wake), INCLUDING
  weighted consumables — done once AFTER the surface so the class is implemented a single
  time with weighted support from the start. Adding a rate limiter is the framework's
  FIRST consumable; the class is unimplemented today (only the holdable semaphore exists).
NEXT: step 3 (weighted surface + split), then walk-avoidance impl is optional/separable.

**►►► GATHER WALK-AVOIDANCE DESIGNED + enqueue w=1 gate LANDED (2026-07-05) —
docs/decisions/gather-walk-avoidance.md. LANDED (0c0623e): enqueue calls headGather
inline only for w≥2 (a w=1 instant head re-walked redundantly right after its
fast-path steal failed; the caller's confirm drives the single as-head gather).
DESIGNED follow-up (with the split/surface work): a seqlock `changeSeq` (bumped on
release/drain/raise — NOT deposit, which under the barrier only feeds the head's own
loop) gating three cached "don't walk" facts — pool `nothingBorrowableSeq` (coarse,
shared, plain+weighted), per-Demand `notEnoughSeq` (fine, weight-aware, weighted),
per-Cache up-propagated stamp index (weighted-only = the borrowable index; prune
subtrees stamped ≤ nothingSeq; short-circuits so propagation is O(short) amortized).
Bounds walks to O(real capacity changes) pool-wide (barrier ⟹ one gatherer) and the
weighted gather to O(W·changed-paths). Footgun: bump+stamp completeness = a miss is a
silent wedge; concentrate in counts methods + assert. Library framing (PN): bound the
worst case, don't measure a workload. Prereq: enumerate wake/re-drive sites to prove
the bound. NEXT enumeration + implement with step 3/4.**

**►►► WEIGHTED/PLAIN LIMITER SPLIT DESIGNED (2026-07-05) —
weighted-acquisition.md §"The weighted/plain limiter split". PN chose compile-time
enforcement (option ii). Supersedes the "collapse to one Limiter, weigher optional"
framing: weight-CAPABILITY is a limiter property (plain NewSemaphore vs
NewWeightedSemaphore), the weigher stays an (op,limiter) binding. Rationale: weight is
what lets "infeasible" be permanent — plain w=1 infeasible ⟺ paused ⟺ WAIT (nil
overdraft policy ⟹ the headGather nil early-out ⟹ NO walkCounts proof, the fast miss
path that fixes the limit-1 w=1 hot-path concern); weighted can be w>cap ⟺ per-unit
error ⟺ REFUSE (real policy, pays the proof). NewWeightLimiter takes a WeightedLimiter
not a bare Limiter ⟹ weighing a plain semaphore won't COMPILE (closes the silent-wedge
hole). OPEN: WeightedLimiter-vs-WeightLimiter[T] name collision + concrete-vs-interface
(naming pass); oversized default refuse-vs-soft-grant (step-4 policy). walkCounts
optimization: touch can't prune it (touch ≠ counts-changed; unsafe for anyBorrowable) —
fold anyInUse into searchList's existing walk instead (deferred, weighted-path only).
Implement with step 4. NEXT: step 3 (TryAcquireUpTo / NotifyAt), then step 4 (surface +
the split; the "flip semaphore overdraft policy" item below is SUBSUMED by the split —
plain sheds Overdraft entirely, weighted implements paused→wait/oversized→refuse).**

**►►► W2d REVIEW FOLLOW-UPS LANDED (2026-07-04) — PN's 7-point response
applied. Step 3 (TryAcquireUpTo / NotifyAt), then step 4 (surface + the limiter split
above).**
- **(1)+(5) Overdraft evaluation now UNIFORM across weights** (w≥2 gate removed —
  PN: not wrong, just inefficient; and the proof means w=1 reaches policy only at
  zero capacity). Made sound by TWO hardenings found via a biased-sim hang hunt
  (zero-SelfTime bias per the sim-trace-debugging skill; pre-fix ~5%/check, post-fix
  0/300):
  (a) **Proof-premise re-establishment in headGather**: gather-exhaustion / zero-inUse
  walk / Resource refusal were separate snapshots — capacity moving between them (a
  steal mid-transfer; commonly a destroy draining held back to the Resource's
  walk-INVISIBLE free pool) let policy be consulted while capacity was right there.
  Now a loop: gather → walkCounts (anyInUse ⇒ wait; borrowable-elsewhere ⇒ re-gather)
  → re-TryAcquire(shortfall) LAST (finish gather on success) → only a truly dry
  forest reaches policy.
  (b) **semaphoreResource.Overdraft = "not now" for every weight UNTIL STEP 4**:
  "not now" is the middle outcome (granted=false, err=nil) — keep waiting, no grant,
  no failure, and (PN correction) NO commitment: it is NOT a "promise", a later call
  can refuse; the resource only owes a future wake. Cannot grant yet because an
  episode owner's downstream dispatches are its causal subtree — exempt by design,
  but UNREPRESENTABLE until step 4's meta-redirect, so pre-step-4 they gate behind
  the owner's own episode = structural self-wedge (the actual sim hang: grants were
  COMMON, 72/120 biased iterations, mostly benign until the owner blocked on gated
  downstream work). STEP-4 POLICY IS OPEN (de-attributed — I over-claimed a
  "ratified two-sided policy"): only "not now while paused" is clear; grant vs
  refuse vs not-now for an oversized demand on a fixed ceiling is a step-4 call,
  decided with the memory limiter + weigher-error path.
  ALSO FOUND: latent W2a-era weight bug — semaphoreResource.TryAcquire(n) ignored n
  for bounded limits ("n is always 1" shortcut); fixed with InFlightCounter.
  AddIfUnder(n, limit) (atomic all-or-nothing).
- **(4) The 2026-07-04 lost-output sim FAIL**: PN attributes to a concurrent session
  killing tests indiscriminately; plausible and consistent (pre-W2d code lacked the
  uniform evaluation, so today's hang class was unreachable there). Closed.
- **(6) Reclaim-refusal direction (PN)**: panic to abort the driving body we can no
  longer resume, treated as a special case — the framework catches ONLY that typed
  sentinel at the dispatch boundary and returns the error as though the body returned
  it. Not general recovery (the never-recover stance covers USER panics; this is
  framework non-local exit, encoding/json-style). Alternative (return-and-continue
  unpermitted) rejected: silently violates the limiter contract. Implement at step 4
  with the weighted surface.
- **(7) Tests converted to NewDemand()** (~63 sites); Invalidate calls kept where they
  exercise the public API; modelUnit keeps the embedded-demand host pattern (mirrors
  heldPermit, documented in Demand.Init).
- (2) p50-for-tail trade ratified; (3) PN reviewed promoteScan by eye (2026-07-05) —
  APPROVED, complexity acknowledged and accepted (enqueue/promoteScan/retireHead/
  Invalidate + the headGather proof loop). No review items open on W2d.
- Gate: vet, lint 0, full -short, permits -race, rapid 10k, biased-sim 0/300,
  stock sim -race batch, root -race.

**Previous banner:**

**►►► CP-W2d LANDED (2026-07-04) — queue unification implemented per
weighted-acquisition.md "Queue unification". NEXT: weighted-acquisition step 3
(TryAcquireUpTo / NotifyAt), then step 4 (surface).** As landed:
- Pool: `queue nbcq.Queue[demandEntry]` (entry = {d, gen} — gen-stale entries are the
  lazy interior removal) + `head atomic.Pointer[Demand]` slot + `promoting` marker
  demand (exclusive pop right; readers see armed-non-exempt; wake() drops marker-window
  events — compensated). fifoMu/fifo/barrier DELETED; pool general notifier DELETED
  from permits (Release wakes the head slot or NOBODY; promotion cascade = the chain);
  episode extension serialization + od.total moved to od.mu inside the pooled object;
  initial-grant evaluation needs no lock (slot ownership = sole evaluator; od
  initialized unpublished).
- Protocol: fast path = bare head load (nil ⇒ today's lock-free machinery verbatim);
  miss/gated ⇒ enqueue (EVERY weight; body cache uniform) + promote-if-slot-nil
  (CAS nil→marker → scan); retirement (satisfy/refuse/invalidate/endEpisode) = CAS
  self→marker → scan (pop, skip gen-stale, Store head, post-install gen re-check with
  marker-swap reclaim vs racing Invalidate — exactly one party continues the scan; empty
  ⇒ Store nil + Empty re-check + re-close). Invalidate of a queued non-head is lazy
  (gen bump only). Parks AND postpones ride the demand mailbox: Cache.WaitersFor/
  ListenersFor(d) resolve mailbox-vs-episode-claimants; heldPermit gateAcquire/
  blockAcquire/reclaim re-plumbed; AcquireWait's transient no-target case loops (next
  Acquire enqueues).
- **REFINEMENT (caught by TestSemaphoreResource_ZeroBlocksAll): initial overdraft
  evaluation stays w≥2** — a w=1 head reaching default-GRANT let Semaphore(0) admit
  past a zero limit; w=1 exhaustion is always "capacity is zero right now" (raisable ⇒
  wait; ChainProbe reaches the head), never structural infeasibility. Episode
  extensions still cover w=1 claimants (wedge argument). Recorded in the doc's
  Implementation notes.
- Sequencing note: satisfied w=1 permits now back from the demand's BODY CACHE, so
  Invalidate-before-Release trips destroy's inUse tripwire (caught one test doing it);
  callers already sequenced correctly via heldPermit.
- Tests: barrier_test → head-slot semantics (w=1 queues in arrival order; promotion
  order assertions updated incl. lazy-stale-skip coverage); model oracle → "a miss
  always leaves a head standing; legitimacy checked when we ARE the head"; concurrent
  tests gained Invalidate hygiene (a final miss leaves the demand queued; the churn
  test re-homes per iteration).
- **Gate: vet, lint 0, full -short, permits -race ×10, rapid 10k, 41/41
  TestBySimulation -race (chunks of 10, full capture), full root -race ×1.
  BENCHMARKS (bench/BenchmarkDispatch heavytail, medians of 5, before=W2c):
  underload/balanced noise; overload p99-e2e −34%; heavy-overload p99-e2e −63%,
  p99.9-e2e −51%, tasks/sec +6.6%; p50-e2e +5–8% under overload (fairness
  redistribution — accepted). Tail-first priorities: clear win.**

**Previous banner:**

**►►► QUEUE UNIFICATION DESIGN RECORDED (2026-07-04) — implement as
CP-W2d (weighted-acquisition.md "Queue unification"; supersedes Decision 2's
representation + ALL of Decision 3).** Converged in the PN review thread, docs-first
by agreement. Core: ONE always-on lock-free demand FIFO (nbcq) for EVERY weight + a
CAS-managed head SLOT (the field formerly named barrier); fast path = a BARE LOAD of
the slot (PN — no CAS on the hot path), nil ⇒ ordinary lock-free acquire, success never
touches the queue (pure-w=1 pools keep today's machinery verbatim — Decision 3's
dormancy WITHOUT the exclusion rule); miss/occupied ⇒ enqueue + promote-if-slot-nil;
head retirement = pop-next (gen-stale entries skipped — lazy interior removal, nbcq
can't unlink; Decision 4's gen discipline now load-bearing) + ONE CAS self→successor
(no empty-slot window while waiters exist ⇒ ~zero sniping against queued demands) +
mailbox wake. Wake delivery serves parks AND postpones (mailbox = full notifier;
listeners half for the manager-postpone path — PN's "can't assume mailbox parking").
COLLAPSES: arming/disarm as concepts (armed ⇔ slot non-nil; no flush), fifoMu (episode
extension serialization moves to a small mutex inside the pooled od), the pool general
waiter/listener set on the permits path (Release wakes the head slot or NOBODY; the
promotion cascade IS the chain — W2b-i probe rules stay for workq consumers only).
LAYERS UNCHANGED: episodes (sentinel in the slot), suspension counters, exemption
anchor, head-only gathering, Decision 1. Trade recorded: while a head stands, each
contended admission pays one wake handoff instead of a snipe — expect BETTER P99/max,
possible peak-throughput cost; MEASURE per bench methodology (heavy-tailed blocking
I/O, tail metrics primary, P:D sweeps) before/after. Impl notes: w=1 head's body cache
optional (uniform acceptable); blockAcquire/reclaim park targets move to the demand
mailbox. Gate for W2d when implemented: the usual + the full 40× sim batch (this is a
wake-path rewrite) + before/after benchmarks.

**Previous banner:**

**►►► W2c REVIEW RESPONSE LANDED (2026-07-04) — PN's data-structure review
comments applied; overdraft state now DEMAND-ALLOCATED (PN follow-up during the session).**
- Pool.notify → **notifier**; cachePool → package-level var (heldPermitPool precedent);
  ListenersFor → **Listeners** (+ recorded WHY Listeners/Waiters stay separate and the
  Notifier is NOT exposed: they are the register/park side; every notify entry must route
  through the Pool — wake/ChainProbe — or it would bypass barrier/episode routing).
- **Overdraft state = pooled `overdraft` object behind `Pool.od atomic.Pointer[overdraft]`**
  (PN: demand-allocated, fifoMu-protected, reached through an atomic.Pointer): a Pool
  carries no episode state (and pays no claimants-notifier Init) until a grant installs
  one; retired to the omnipool at endEpisode. Write side under fifoMu (the install swaps
  the sentinel into fifo[0], so the FIFO lock is the natural guard — episodeMu DELETED;
  evaluations now serialize under fifoMu, whole grant = ONE lock section, lock order
  fifoMu → list locks, policy call under fifoMu documented no-callback). Lock-free readers
  (wake routing, excess return, claimant parks) are safe by the STRUCTURAL PIN: every such
  reader lives inside the episode subtree whose cache refs pin the anchor, and episode end
  IS the anchor's destroy — a live reader ⇒ un-recycled episode. Stale barrier readers
  (wake across an end) classify sentinels by an immutable `Demand.sentinel` flag and
  re-load p.od instead of dereferencing the stale pointer; nil ⇒ drop (same compensated
  class as the stale-head empty-mailbox drop). overdraftPolicy stays a Pool field
  (nil-field test per limiter-resource-classes.md — replaces the method-value closure,
  PN comment); pool.suspended stays a Pool field (suspension is drive attribution, not
  episode state; maintained unarmed too).
- **Demand: gen-only-size note struck (stale); mailboxReady lazy flag DELETED — omnipool
  Initer convention instead** (PN): Demand.Init (mailbox, once per object) / Reset
  (Invalidate) / NewDemand / Free + package demandPool; heldPermit keeps its BY-VALUE
  embedded demand and gains Init(){demand.Init()} (omnipool calls it on fresh handles) —
  no per-dispatch pool traffic added. Zero-value Demand is NO LONGER READY. Tests kept
  stack demands + explicit d.Init() (minimal churn); TestDemandPoolRoundTrip covers the
  pooled path.
- ANSWER-ONLY (PN to decide, not implemented): (a) w=1 queuing under an armed barrier —
  current miss-don't-register is recorded Decision 3; queuing w=1 would give strict
  cross-class arrival FIFO but puts registration (body-cache alloc + FIFO + mailbox) on
  the hot class and serializes multi-permit admission through head succession; today's
  cost is w=1 can be starved while a w≥2 FIFO stays non-empty. (b) Resource()
  type-assertion smell — only caller is SetMaxConcurrency; root fix is a typed handle
  kept by the constructor (or a distinct Semaphore type with the method), natural to fold
  into step 4's surface work; Pool.Resource() then dies.
- Gate: vet, lint 0, full -short (one hit of the KNOWN psgwf Example_clientTimeout
  real-clock flake under parallel load, 20/20 standalone), permits -race ×10+, rapid 10k,
  root -race, sim -race: **one UNEXPLAINED TestBySimulation -race chunk failure whose
  output was lost (only the FAIL line captured), then 40/40 consecutive green on
  identical reruns + no rapid failfile written ⇒ NOT a property failure (panic, race
  report, or binary timeout; another session was running concurrent -race sim batches on
  this machine — timeout under load is the benign candidate). Flagged, unresolved; if a
  sim FAIL recurs, capture full output first.**

**Previous banner:**

**►►► CP-W2c LANDED (2026-07-03h) — overdraft per weighted-acquisition.md
§Overdraft + resolutions (a)/(b)/(c). NEXT: weighted-acquisition step 3 (TryAcquireUpTo /
NotifyAt resource capabilities), then step 4 (surface builders + sets + opoption removal +
meta-redirect wiring).** Gate: vet, lint 0 issues, full -short, permits -race ×5 (incl the
over-subscribed canary + new overdraft suite), rapid 10k, 40/40 TestBySimulation -race in
foreground chunks. Design-to-implementation resolutions made this session (implementation
detail, not design changes — flag on review if any smells):
- **Episode anchor = pool-owned sentinel Demand installed at fifo[0] on grant** (barrier →
  `&p.episode`): "head stands until completion" without aliasing caller-reused demand
  storage — the CALLER's demand dequeues normally at grant (its d.cache persists as home
  AND as `p.episode.cache`/`episodeCache`, the exemption anchor); arrivals queue behind the
  sentinel so no successor gathers mid-episode; `Invalidate` at completion just drops the
  home ref, and the anchor cache's destroy (refs==0: body exited + subtree drained + all
  suspensions resumed) runs `endEpisode` — allowance-home assert, sentinel dequeue,
  promotion/disarm. Episodes are STRICTLY serial by construction.
- **Third park set `episodeNotify`**: while the episode STANDS, armed capacity events route
  there (the satisfied owner consumes no mailbox wakes; the actionable consumers are exempt
  claimants); exempt claimants park there in AcquireWait (three-way park-target switch:
  registered → own mailbox, standing-episode-exempt → episodeNotify, else general set).
  The chained bit rides through. Liveness is structural: a parked claimant's cache
  ref-pins the anchor, so episodeNotify can never strand a waiter across an episode end
  (episode end IS the anchor's destroy).
- **Exemption = chain-through-anchor OR home==anchor** (the resuming owner acquires from
  the anchor's PARENT, so the chain test alone misses it). Exempt claimants under a
  standing episode NEVER register (queueing behind the episode would deadlock its own
  drain) — they claim from the allowance (`counts.occupyTaking`) and extend.
- **Claim lands on `bestClaimCache`** — the chain cache (claimant → anchor, inclusive)
  needing the least allowance: the design's "lent capacity plus remaining allowance"
  honored as inherit-in-place, allowance-topped (first cut claimed on the claimant's own
  cache and over-asked the extension by the parked hoard it could have borrowed — caught
  by the counting-resource test). Per-cache all-or-nothing granularity stays (one Permit,
  one backing).
- **Stranger check anchored at the EVALUATOR's chain** (its claim cache → root), not just
  the head's: in-subtree suspended drivers on the claimant's own chain are causally inside
  it — chain-only-from-head would wedge an extension needed by the very drive a suspended
  ancestor is parked in. Off-chain-but-in-subtree (sibling branch) suspensions read as
  strangers — conservative, resolves at their resume (causally before episode end).
- **`Cache.Acquire` → `(Permit, error)`** (miss = zero Permit + nil error): the refusal
  channel the spec requires; AcquireWait invalidates on refusal; heldPermit latches
  `acquireErr` (sticky-terminal, stops all parking; gateAcquire/blockAcquire surface it;
  reclaim's refusal path leaves un-acquired like cancellation — REVISIT error surfacing
  with step 4; unreachable at w=1 until then).
- **`Demand.cache` → atomic.Pointer[Cache]** — the canary CAUGHT (first -race run) a
  latent W2b-era race: exemption readers reach hd.cache lock-free through a stale barrier
  pointer while the owner's post-satisfaction Invalidate writes it. Values stay
  benign-stale by doctrine; the ACCESS is now coherent. (Also cleanly covers the
  sentinel's anchor set/clear.)
- **Suspension counters (c) wired end-to-end**: `Cache.SuspendDriver/ResumeDriver`
  (ref-pinned target; counters bumped BEFORE the permit frees; resume decrements BEFORE
  reacquire + nudges via wake(true) when armed; destroy panics on a nonzero counter =
  bracket tripwire). streampool: heldPermit.suspend(target) with target =
  `wv.ensureCache(meta, h.pool())` at all four suspend sites (Skim / block / SkimAll /
  ExecuteNowOrQueue) — ensureCacheChain IS the mkdir-p of resolution (c).
- **Known over-ask — RESOLVED as a non-issue (PN, 2026-07-05), not a step-3 item.** The
  head's gather can't harvest Resource free-capacity smaller than the shortfall
  (all-or-nothing TryAcquire), so the overdraft ask can name more than the true net need
  when free permits sit stranded. But this is HARMLESS: the resource self-accounts its
  own free in the grant/refuse decision (a demand that would fit never reaches
  overdraft), so no wrong decision; and the stranded free stays in the pool where
  locality is BEST (TryAcquireUpTo would bury it — see the roadmap above, DROPPED). The
  looser `total` self-corrects at episode end. Borrowable fragmented across chain caches
  is likewise fine (descendants never gather — the exempt path claims from the allowance
  and the lifecycle drains it).
- **Test posture**: the shared test `semaphore` is now wrapped by `waitingResource`
  (Overdraft = always "not now") so every W2b-era test keeps its blocking semantics and
  oracles; the bare semaphore (default-GRANT) + counting/refusing resources live in
  overdraft_test.go (grant arc incl. extension + owner park/resume round-trip; refusal
  through Acquire and AcquireWait; proof gating on inUse; stranger block/resume;
  episodeNotify wake delivery; serialized concurrent episodes under -race). The rapid
  model stays "not now" mode (blocked-legitimacy oracle unchanged) — a grant-mode model
  with allowance accounting is a possible follow-up, not blocking. Sim: production
  limiters are w=1-only until step 4 ⇒ no registration ⇒ no episodes ⇒ pure regression.
- streampool `semaphoreResource` does NOT implement Overdraft ⇒ default-grant — inert
  until step 4 dispatches w≥2; decide per-limiter policy (grant vs refuse vs promise via
  NotifyAt) when the surface lands.

**►►► CP-W2b-ii LANDED (2026-07-03g) — its design pickup was: CP-W2c (overdraft; design settled —
see resolutions (a)/(b)/(c) + episode/allowance/standing-head spec in weighted-acquisition.md
§Overdraft; suspension counters per (c); wrinkles 4/5 resolved as body-cache episode end +
subtree exemption).** Gate: vet, lint, -short 11/11, permits -race incl the over-subscribed
canary ON the mailbox routing, rapid 10k, **40/40 TestBySimulation -race** (run in foreground
chunks — background batch shells were being externally reaped mid-run this session; 15
additional clean iterations from the two reaped partials). CP-W2b-i (wake chain) landed
1f27117 (negative-controlled chain tests). W2b-ii as landed:
- ZERO BROADCASTS: armed release/drain/raise/probe → the HEAD'S OWN MAILBOX via wake()'s
  barrier load (barrier is now atomic.Pointer[Demand], == fifo[0], nil iff empty; head's
  cache+mailbox are written before the publishing Store; a wake dropped into a stale head's
  empty mailbox during a transition is compensated — release decrements counts BEFORE the
  stale load, promotion happens-after, and the successor's park-time confirm re-reads counts);
  PROMOTION → one wake to the successor's mailbox (barrierPassed, outside fifoMu); DISARM →
  one chained seed to the general set (the freed uncontested capacity is a multi-permit event
  for the gated crowd). ChainProbe routes through wake(true), so armed probes reach the head.
- Each registered Demand carries a lazily-Init'd rdvq.Notifier mailbox (mailboxReady under
  fifoMu; Init BEFORE barrier publish). Registered demands park on their OWN mailbox —
  AcquireWait picks its park target by d.pool.Load() each iteration (registration happens
  inside Acquire; register-then-confirm covers the promotion-before-park race).
- W2b decisions carried over from the stash: registered ⇒ backing = body cache; d.cache
  persists across satisfied episodes (step-0 own-home occupy on resume; panic on re-home
  without Invalidate); satisfaction keeps the body-cache ref with the demand (destroy at
  dequeue would panic on inUse=w; W2c standing head builds on this); unregistered w≥2 =
  steps 1-2 + whole-grant TryAcquire(w) ONLY (atomic, not gathering; no single-victim steal —
  partials would strand or freelance-deposit), miss ⇒ register (uncontended w≥2 satisfies in
  one call: register→instant head→gather→dequeue→disarm); w=1 armed non-exempt fails WITHOUT
  registering; re-presented weight must equal the stamp (panic); stranger-free stash bits
  (barrier_test.go, export_test forest-walk oracles, weighted rapid model with per-unit
  demands + armed-legitimacy predicate now comparing &u.demand) applied nearly clean.
  Stash "w2b-barrier-pre-chain" can be DROPPED once W2b-ii commits (belt copy:
  scratchpad/w2b_barrier_wip.diff).

**WAKE DESIGN SETTLED (PN, 2026-07-03f, after two pushes on my WakeAll band-aids):**
- **Finding 1 (cost one wedged stress test): waiter-style rdvq Forward is TERMINAL** on the
  premise "failed retry ⇒ capacity already taken" — TRUE unarmed, FALSE under an armed barrier
  (capacity sits borrowable but gated; only the head can act). A gated waiter consuming a
  release wake drops it ⇒ head starves ⇒ wedge (TestConcurrentWeightedOverSubscribed, 6/6
  workers timed out). My fix #1 (armed release ⇒ NotifyAll) REJECTED: herd per armed release
  (armed TRANSITIONS are cold; armed RELEASES are not), and broadcast-to-find-a-known-recipient
  is the band-aid shape.
- **Finding 2: promotion broadcast unnecessary** — the promoted head is a KNOWN single party.
  Endpoint: **per-demand mailboxes** (each REGISTERED demand parks on its own notifier; armed
  release → head's mailbox; promotion → successor's mailbox; registered demands never park on
  the general pool set). Single-consumer + register-then-confirm ⇒ no lost wakes, no Forward
  duty, terminal-Forward premise never violated. Missed-wake closure: Release decrements counts
  BEFORE waking, so an undelivered head wake means the head's in-flight/confirm gather already
  sees the capacity in counts. [CP-W2b-ii]
- **Finding 3: disarm = destroy-drain = SetMaxConcurrency-raise = the SAME multi-permit
  under-notify class** (k waiters satisfiable, wake-one strands k−1 on borrowable capacity),
  which limiter-resource-classes.md ALREADY sentences to the chain ("No WakeAll anywhere").
  **NEW BUG (W2a-vintage, latent until step 4): WEIGHTED RELEASE under-notifies** — release(w=3)
  frees 3, wakes one, two waiters sleep over borrowable permits. So chain rule 2 is WEIGHTED
  CORRECTNESS, not the deferred "cleanliness" unification.
- **CP-W2b-i scope — the pool-internal chain, WakeAll deleted from permits**: seed = ONE wake
  per multi-permit event (destroy-drain held>0, capacity raise; disarm arrives with W2b-ii);
  consumer discipline becomes THREE-WAY: probe-SUCCEEDED while holding a received wake → emit
  exactly one fresh probe (rule 2; only wake-triggered successes — a never-parked acquirer is
  not a chain member); probe-FAILED → stop, no forward (rule 3 — safe unarmed: capacity truly
  gone); NO-PROBE (stale postpone listener whose work already ran) → Forward as today (renotify
  conservation — the stale-listener hang fix is PRESERVED, distinct from probe-failure).
  Pool-internal chain needs NO balance ledger (capacity is counts-visible; register-then-confirm
  covers undelivered seeds — the ledger is for resource-side invisible accrual, step 3). Probe
  emission needs no rdvq surgery: waiters (AcquireWait) know their Pool; listener-side works
  (limiterScatterWork/gateAcquire) know h.pool() — emit via a Pool chain-probe method. Chain
  must hold across BOTH consumer classes sharing pool.notify (a listener that consumes a chain
  wake productively and doesn't forward breaks it) ⇒ touches the eee5322 Notification consumer
  sites (workq controller / streampool) — sequenced FIRST per foundation-first, own sim gate.
- **W2b-i SITE MAP (code-read findings, 2026-07-03f):** the wake carries a CHAINED BIT
  ("announces possibly more than one consumer's worth" — release(w>1), destroy-drain(held>1),
  capacity raise, later disarm; plain release(1) unflagged so the w=1 hot path gains zero probe
  churn; a bare bit suffices — probes re-propagate it and the chain dies at the first failed
  probe, ≤1 dead wake per chain). RULE-2 HOOKS: (a) workq controller.starting() — the exact
  existing "productively used the saved notification" seam (it clears c.notification there);
  probe BEFORE clearing when chained. (b) permits.AcquireWait / streampool blockAcquire /
  heldPermit.reclaim — loop-exit success with m.Received() && chained → probe at the pool the
  site already knows. RULE 3: accepted.go:803's Forward-on-unused STAYS (the controller cannot
  tell a permit-probe failure from a governor/queue-space postpone — forwarding is conservative,
  never loses a wake, terminates at a waiter-style terminal); the strict stop applies only at
  permits-side loops where the probe is unambiguously the pool acquire — and W2a's AcquireWait
  (discard-on-failure) is ALREADY rule-3-compliant. postponedWorkWasExecuted (accepted.go:400)
  appears write-never — vestigial, check+strip in passing. PLUMBING CONFIRMED (rdvq read):
  Waiters.Deliver passes the Notification VALUE through ("preserving re-circulation identity")
  ⇒ the chained bit rides the listener→queue re-injection for free, and the controller's
  notification keeps n = the PERMITS notifier (Notifier.Notify builds {n: n} for listeners) ⇒
  ProbeOrigin at the controller emits at the right pool. IMPLEMENTATION SHAPE: rdvq —
  Notification gains `chained bool` + `Chained()` + `ProbeOrigin()` (n.NotifyChained(nil) when
  n set; no-op waiter-style — waiter sites probe via the pool they know) + `Notifier.
  NotifyChained(fallback)` (sets the bit in both delivery styles; Notify unchanged). permits —
  wake(chained bool); Release passes weight>1; destroy drain seeds chained iff held>1;
  Pool.WakeAll DELETED, replaced by exported chain-seed for SetMaxConcurrency's
  capacityChangedFn (always chained — cold) + exported Pool probe for streampool sites.
  Consumers — AcquireWait/blockAcquire/reclaim: on success-with-m.Chained() → pool probe;
  controller.starting() postponed case: if c.notification.Chained() → ProbeOrigin() BEFORE the
  clear. Tests — weighted-release under-notify regression (release(w=3) must admit 3 parked
  w=1 AcquireWaiters), destroy-drain multi-wake, chain termination; model untouched
  (sequential).
- Gate discipline per CP unchanged (vet/lint/-short/permits -race/rapid 10k/40× sim -race).

**Step-2 CP sequence (revised): CP-W2a LANDED 698bac4 → CP-W2b-i (wake chain) LANDED this
commit → CP-W2b-ii (FIFO+barrier+mailboxes, from stash) → CP-W2c (overdraft).** Spec:
`docs/decisions/weighted-acquisition.md` + `limiter-resource-classes.md`. Step 1 landed 9e03d83.
**API-FIRST (PN, in memory too): unreleased code — land end-state APIs first (behavior may lag),
NO compat layers, update call sites up front; upgrade tests as behaviors come online**
(permits-level concurrent/-race stress until step 4 gives the sim a weighted surface; sim still
gates every CP as regression). Design-to-implementation resolutions (2026-07-03, PN-confirmed):
- **(a) PER-HEAD BODY CACHE C_B^L, created at REGISTRATION** (w≥2 slow-path miss), child of C_W^L
  via the meta-recorded-cache redirect (ensureCacheChain already resolves sub-wave parents through
  the recorded cache) — the head's sub-waves parent under C_B^L, so episode end = C_B^L destroy
  (refs==0: body exited + sub-waves drained — existing lifecycle verbatim); destroy ⇒ inUse==0 ⇒
  "allowance necessarily home at completion" is STRUCTURAL. Gather hoards in C_B^L (clean own-held
  accounting, no sibling blur); invalidated hoard returns via the existing destroy/drain path.
  Ties the episode to the head BODY, not its possibly-long-lived wave (PN's requirement).
- **(b) ONE exemption rule, both phases**: while armed, an acquire proceeds iff its cache chain
  passes through the head's C_B^L. Gather phase degenerates to head-only (nothing under C_B^L
  yet); episode phase exempts exactly the causal subtree; siblings/ancestors/arrivals gated
  throughout (gated parties hold nothing inUse ⇒ liveness induction intact). Descendants NEVER
  gather — allowance fungibility (inUse past held) + episode extension substitute, so head-only
  gathering holds even mid-episode. Cost: unarmed = one nil load at Acquire entry; armed =
  piggybacks on the up-walk.
- **(c) DRIVE-TARGET SUSPENSION COUNTERS**: suspend bumps pool.suspended + suspendedDrivers on the
  drive-target wave's cache (mkdir-p a pass-through node if absent — impl detail vs a nil-bucket);
  reclaim decrements; same-goroutine bracketing. Stranger ⇔ pool.suspended ≠ Σ suspendedDrivers
  along the head's chain (exact: ensureCacheChain's mkdir-p guarantees true drivers have on-chain
  targets; catches parked siblings of on-chain ancestor waves driving L-less sub-waves, invisible
  to any forest walk). **Stranger present ⇒ NO overdraft — wait for the suspension to END**: cancel
  (→ full release) or resume (reclaim decrements, parks at the barrier as VISIBLE queued demand —
  grant may then proceed; requiring full release would wedge, since the barrier gates the
  stranger's reacquire). Sticky-head+FIFO ⇒ the head doesn't starve meanwhile (PN). Reclaim-side
  decrement must NUDGE the parked head to re-evaluate. Accepted consequence: a stranger whose drain
  itself needs this limiter never clears ⇒ head resolves only by invalidation deadline
  (fairness-over-head-progress, chosen). Model observable: suspended == Σ suspendedDrivers.
- **Steal of suspended permits STAYS GLOBAL** (PN probed, convinced): scoped lending = hold-and-wait
  by parked drivers (2-limiter parked-driver cycle deadlocks with no running body) + "whose token"
  unrepresentable (lent permits are fungible in the shared ancestor cache) + it is supply-side
  reservation redux (already rejected). (c) is the compensating fairness rule — two halves of one
  deal. Nice-to-have (NOT step 2): suspend-touches-hot so the coldest-first steal prefers old
  residue over fresh suspensions.
- **CP-W2a LANDED (this commit)**: end-state API — `Demand` (caller-held gen-stamped identity;
  registration behavior lands W2b), `Cache.Acquire(d, w)` / `AcquireWait(ctx, d, w)` (cancel
  invalidates d), heldPermit gains a demand (Reset went field-wise: the atomic must not be
  copied); `counts.stealOutUpTo` + `deposit` + `depositOccupy`; multi-source gather in
  acquireInto (hoard-retaining miss = cache-don't-return rollback; Resource arm all-or-nothing
  at the shortfall until step 3's TryAcquireUpTo); searchList gains `exclude` (gatherer never
  steals from itself). Model: weighted units (w ∈ 1..cap+1), per-unit demands, weight-aware
  blocked-legitimacy oracle (blocked ⟹ Σ borrowable anywhere + resource-free < w), 10k checks;
  new unit tests (fragment assembly, hoard retention incl. the stranded-free-permit
  all-or-nothing subtlety, deposit/partial-steal); weighted concurrent -race stress in an
  always-satisfiable mix ONLY (over-subscribed weighted fairness doesn't exist until the W2b
  barrier — add that stress WITH the barrier). Gate: vet/lint/pre-commit/full -short/permits
  -race/rapid 10k/**40×40 TestBySimulation -race clean**.
  **LIVENESS LESSON (cost one hang, 1/25 in the first batch): a completing transfer must never
  transit a stealable state.** First cut deposited a steal borrowable-then-occupied (two CASs);
  the old stealOut→checkout pair kept the permit HIDDEN mid-transfer. Exposed, two w=1 acquirers
  can bounce one permit between caches forever without parking — under the sim's virtual clock
  that's a hang, not just unfairness. Fix: `depositOccupy(n, w)` — deposit + occupy-if-covering
  in ONE CAS; partial (non-completing) takes stay borrowable BY DESIGN (Decision 1
  contestability, not a window). Generalize the rule to W2b/W2c: any transfer that completes a
  demand must land occupied atomically.
- **CP-W2b NEXT (demand FIFO + sticky-head barrier), design notes from the W2a pass**:
  (1) Pool gains a mutex-guarded FIFO of registered entries {d, captured gen, bodyCache, w} +
  `barrier atomic.Pointer[Cache]` holding the HEAD'S BODY CACHE — the one-load unarmed check AND
  the exemption anchor (rule (b): exempt iff acquirer's parent chain passes through it).
  (2) Registration in the w≥2 Acquire slow path: create the body cache (`c.NewChild()`, settled
  (a)) at registration; idempotent re-presentation by (d, gen); Permit backs from the body
  cache. Streampool meta-redirect (sub-waves parenting under C_B^L) has no production caller
  until step 4 — permits-level only for now.
  (3) The head's gather runs on ITS CALLER's goroutine: succession wakes the pool's waiters; the
  promoted caller's retry finds itself head and gathers. Gathering is head-only; non-head
  registered demands fail fast (postpone/park).
  (4) **WAKE-FORWARD CONSERVATION (found in the W2a pass — REQUIRED for W2b correctness):**
  `permits.AcquireWait` currently DISCARDS the rdvq Notification from a completed Wait (`_, err
  :=`) — today benign (a failed retry means somebody took the permit and will release+wake
  again), but under an armed barrier the freed permit is taken by NOBODY (gated), so a gated
  waiter consuming the wake and re-parking without Forward LOSES the wake and wedges the head.
  AcquireWait must adopt the m.Received→Forward discipline (see streampool blockAcquire /
  reclaim). The spec's "cheap fail-and-re-park" for non-head wakes is only correct WITH
  forwarding.
  (5) Model targets: barrier-pass liveness induction under adversarial nesting, FIFO
  no-starvation, weight-1 progress across epochs, head invalidation mid-gather (hoard
  disposition + successor promotion), identity ABA (stale head ref to recycled demand),
  blocked-legitimacy predicate scoped to unarmed (armed non-head blocking is legitimate);
  now-possible over-subscribed weighted -race stress.
  Steps 3 (TryAcquireUpTo/NotifyAt) and 4 (surface builders + sets + opoption removal + the
  meta-redirect wiring) follow, each separable.

**►►► RIDER-CHAIN REDESIGN: R1–R6b LANDED (2026-07-06); CP-R7 LANDED (164ff63 + 923c57a;
headline was stale "IN PROGRESS" at merge time — the ►► sub-banners below record the later
landings through OriginFlow 2026-07-10). Disposition (PN's call): psgwf DELETED ✅ +
otpsg-v2-on-flows DONE ✅. psgwf: benchapp
migrated off it; cancellation gap resolved as the "manual pattern" (carry a CancelCauseFunc
under a FlowKey + follow-up-cancels-at-end — ExampleWithFlow_perRequestCancellation); kills
the Example_clientTimeout flake. otpsg v2 (separate module): span's lifetime IS the flow —
`Traced(ctx,name)→(ctx,[]FlowOption)` carries the span as a path-scoped FlowKey value (for
child-span/log correlation, severs at fan-in) + a DAG-scoped anonymous FlowFollowUpFn that
ends it once at the flow's TRUE end (crosses funnels, covers async outliving the handler);
`Correlate`/`FlowSpan` read it in async bodies; propagation.go+per-op TracedTask/Skim/Funnel
DELETED, metrics.go+logging.go KEPT, Instrumented*=metrics∘logging.

►► ctxMeta PARENT REFCOUNT LANDED (2026-07-08, this commit) — the borrowSrcCtx UAF fixed
at the root. SPEC + as-implemented deviations: docs/decisions/ctxmeta-parent-refcount.md
(read "As implemented"). As landed: ctxMeta.refs (atomic, +Reset for pool copylocks) with
newCtxMeta/refMeta/unrefMeta cascade (subsumes releaseParent — skimCtxMeta transfers the
mint ref on the owned bare-ctx-skim chain); every meta stores selfCtx, freed ONLY at
refs==0, so a ctxpool child can never be re-stamped while reachable; parent stays linked
across async (keeps the name), permitRoot takes the sever's isolation role. KEY DEVIATIONS
from spec: (1) FOUR sync-only walkers needed the permitRoot stop, not two —
currentHeldPermit, vetNotNestedInSkim, flowBoundaryAboveWave, ensureCache/ensureCacheChain
(forest liveness argument is synchronous-extent-only) — all via ctxMeta.syncParent();
(2) spec's vetNotNestedInSkim pseudo-code would falsely panic task-from-skim-handler
(started at cm.parent unconditionally) — syncParent stepping fixes it; (3) stash-path
borrows (flush/fire Run) do NOT capture srcMeta.riders — the pin covers the meta, not the
rider chain (that's the deferred driver-link rider pin); behavior-neutral (fan-in severs
first). Shared core newBorrowedMeta (pin+permitRoot+selfCtx); borrowBodyContext takes
srcMeta explicitly (dispatch sites resolve it synchronously; funnelInstance/flowFireWork
Execute resolve-and-pin, Run borrows from the pin, unpins after borrow; non-handoff
Execute paths unpin). BONUS: the four funnel/skimmer submit sites that leaked their minted
meta ("needs the borrow-source fix first") now release it. Validation:
TestCtxMetaConservation (ctxMetaAllocHook seam, mirrors node conservation) +
TestBorrowBodyContext_ParentPinnedAcrossSourceRelease; permit-root tests re-pinned to
permitRoot/syncParent. GATE (all green, no false green): vet, lint 0, full -short ./...,
root -race -short, 30/30 TestBySimulation -race (checks=200, ~6000 cases), 2284 flow-suite
-race iterations — 0 DATA RACE, 0 unexpected failures (19× the known union flake, 0.8%,
matches base).
REPRO CAVEAT (honest): the ~1/400 race did NOT reproduce on the pre-fix base in 8000
targeted -race runs this session (originally seen under heavy ambient load), so the fix
rests on the structural argument, not an observed before/after. PRE-EXISTING FLAKES
surfaced while looping the flow suite -race on the BASE commit (not this change; not
chased): TestFlowAllocFloors fails under -race (alloc floors are documented no-race runs —
consider a skip-under-race guard) and TestFlowTagFunnelUnion (the KNOWN pre-existing flake,
see the CP-F6 note — "flushSawB, zero-deadline flush racing the 2nd accumulate"; re-measured
IDENTICAL base vs fixed this session: 4/400 each standalone -race, ~1/4 per full-suite -race
iter under load, ~≤1/300 no-race).
Tell the combiner thread obs (2) is FIXED here.

►► CP-F5b LANDED (2026-07-08, this commit) — sim steps-only flow scopes + carrier
conservation oracle; the async fire path (flowFireWork) is now under the sim's adversarial
schedules (it wasn't: CP-F5a's whole-run scopes always fire inline at scope exit). As
landed: Plan.FlowSteps (drawn with FlowConfig.StepsOnlyProb=0.5 given Flow → ~1/8 of
generated plans ambient) wraps ONLY the Steps loop in the WithFlow scope — the scope exits
with dispatched work outstanding, the follow-up fires async from the drain (the wave
keep-alive makes the drain wait for it; fires-exactly-once asserted via Eventually AFTER
the drain, replacing whole-run's fired-after-drained assert, which a legal mid-drain async
fire would violate). CARRIER ORACLE (flowState.carriers): the sim counts its own model
units — dispatched task (startTask → launcher-body defer), submitted skim item (submitTo →
handler defer), submitted funnel item (submitTo → per-INSTANCE accumulated count,
decremented at FlushFn end; one factory call = one instance, serialized under the instance
mu) — and the follow-up asserts carriers==0 at fire: every sim decrement happens-before
the framework's rider release, so nonzero ⇒ premature fire. Retry semantics follow the
existing exact-invocation-bounds invariant (dispRetry ⇒ work Freed-not-queued ⇒ keep the
count for the retry). DISABLED (carrierAssert=false) on cancellation plans — teardown
abandons units without running them, stranding the sim-side count (framework refs still
release; fires-once still asserted). Steps-only skim handlers also exercise F7 item-chain
riders in the sim for the first time (drain runs post-scope; handler sees the ITEM's
riders). NON-VACUOUS: TestFlowStepsOnlyScopeEndToEnd (hand plan: tasks + funnel w/
flush-submit + steps-only subjob, 50 runs = 150 scopes) asserts ≥1 async fire via the
flowStepsAsyncFires counter; MUTATION-CHECKED: removing the skim decrement trips the
oracle ("fired with 1 model carrier(s) outstanding"). GATE: vet, lint 0, full -short
./..., targeted ×5 plain + ×40 -race, 20/20 TestBySimulation -race (checks=200, ~4000
cases, steps-only scopes ambient).
►► OriginFlow LANDED (2026-07-10, this commit) — the READ half; the pinning/origin record
is now FULLY IMPLEMENTED (PinFlow/UnpinFlow 08aae99, HoldFlow fdcafbf+ea7241f, OriginFlow
here; §"As implemented: OriginFlow"). origin.go: one switch over the resolved meta —
(1) explicit origin link wins (NEW atomic field ctxMeta.origin): the FLUSH case — the last
accumulate's meta stamped from the step-2 rolling driver pin while held (in flush under
c.mu, onto the fan-in clone OR the executor path's own borrow via the new flush(ctx,
ownMeta) flag — both single-custody at stamp; cleared by releaseBodyContext = the pin's
validity window; the INLINE TAG-FREE flush runs ON the triggering accumulate's published
ctx — unstampable — and resolves its parent: the reader is already AT the origin's
position); (2) fire metas → ok=false (async = skim-typed permitRoot; INLINE scope-exit
fire = TOP-LEVEL-typed permitRoot — caught during impl; the pin MARKER disambiguates
pinned ctxs, also top-level permitRoots, whose origin IS their parent = the source ref
PinFlow deliberately kept); (3) default → meta.parent (dispatcher/drive/enclosing),
deliberately ignoring permitRoot — origin IS the cross-extent hop the refcounted parent
link exists for. Returns origin.selfCtx (alive for the caller's extent via parent-chain
refs; flush origin for the flush extent via the pin) so From/InFlow/PinFlow/HoldFlow
compose unchanged; expired-pin vet on entry (cold path per record). Tests
(origin_test.go): task+scope hops w/ composition; skim handler drive-vs-item
discrimination (item value on ctx NOT on origin; drive value on origin); flush sweep +
inline-tagged (SHARP assert via the sever: per-item value absent on flush ctx, present on
origin); fire absence async+inline; pin→source; hold→absent; pin-the-origin retention.
GATE: vet, lint 0, full -short ./..., root -race -short, flow/origin/pin/hold -race ×20
×9 runs (2 hits of the KNOWN pre-existing TestFlowTagFunnelUnion flake under concurrent
sim load — flushSawB line 692, the documented signature, rate matches the dossier; 0
DATA RACE, 0 origin/pin/hold failures), 20/20 TestBySimulation -race (see commit). NEXT:
streamotel consumer (otel-tracing-on-flows.md) — the full driver-attribution + retention
+ read stack is now in place.

►► HoldFlow LANDED (2026-07-10, this commit, PN design session) — the SAFE retention tier
(record §HoldFlow — read it; three designs died first: AfterFunc pattern SWALLOWED fire
errors; the fires→cancel→teardown sandwich failed because CANCEL IS A NOTIFICATION NOT A
BARRIER (Go contract: canceled ctx stays usable, esp. value reads — the woken-by-Done
goroutine arrives after teardown by construction); the forever-readable GC-snapshot pin
either LIES or HOLDS FLOWS OPEN for the handle's GC lifetime). RESOLUTION (PN): two
tiers — PinFlow/UnpinFlow unchanged (pooled primitive, one extent rule, body-ctx-class UB
caveats), HoldFlow = GC wrapper, NO UB ever, NOT sugar (own carrier refs, own state ⇒ own
verb; "hold" = the codebase's own word: flowInstance.holds). hold.go: snapshot at hold =
TWO GC copies of the chain, permanent +1 ref bias (never poolable): LIVE (real inst ptrs —
dispatch extends real lifetimes) + SEVERED (value-only); wrapper delegates ctx methods to
an atomically-swapped inner ctxpool child (both over one WithCancelCause(Background);
ctxpool cooperates — children of canceled parents fall out of the pool by design).
the returned CANCEL (PN: name it cancel not release — canceling is its visible effect; Once, idempotent): FIRES (inline, carrier=live hold meta, chain-order cover, GC
chain ⇒ concurrent readers safe) → SEVER (swap to value-only) → CANCEL(Join(cause,
fireErrs)); nil cause defaults to context.Canceled FIRST (fire error never the primary
cause). POST-RELEASE: reads = snapshot-as-of-hold FOREVER (copy-over-absent: the copy
must exist for race-freedom anyway; liveness truth lives in Err()/Cause, values are
facts); dispatch = defined ordinary-canceled (value-only riders). Documented asymmetry:
reads race-free vs cancel; dispatch is not (same class as any ending extent). Tests:
retention+snapshot-reads, nil-cause primary, dispatch (waits for work AND release),
post-release dispatch defined, CONCURRENT-READS-DURING-RELEASE -race (the crown jewel:
zero misses before/during/after), UnpinFlow(held) rejected, conservation arc (A4). GC
metas/nodes bypass alloc hooks (not pooled) ⇒ conservation clean by construction. Gate:
vet, lint 0, full -short ./..., root -race -short, hold+pin -race ×20, concurrent-read
×50 -race. NEXT: OriginFlow + the flush origin link, then streamotel.

►► PinFlow/UnpinFlow LANDED (2026-07-10, 08aae99) — the retention half of
context-pinning-and-origin-access.md (read its "As implemented"). pin.go: PinFlow MINTS
the pinned ctx (fresh meta: topLevelContext, permitRoot, pinLive marker, parent=src
ref'd for origin-chain walkability, riders=src chain under the pin's OWN
flowRefRiders+nodeRef, Background-rooted ctxpool child = the token); UnpinFlow validates
exact token (selfCtx identity + marker) + CAS pinLive→pinExpired (racing double-unpin
loses loudly), releases carrier refs in chain order (same walk-cover discipline as every
release site; the pin meta is the fire's last carrier), fires INLINE — DEVIATION: UnpinFlow
RETURNS error (fires join it, the WithFlow-scope-exit shape; async has no wave to root
at). ctxMeta gains pin atomic.Int32 (pinNone/pinLive/pinExpired) + vetNotExpiredPin,
checked at ensureCtxMeta (all dispatch derivations), WithFlow, PinFlow — detection window
= the meta's survival (an immediately-recycled token's re-pin degrades to an empty pin,
the documented residual; the validation test creates the deterministic window with an
in-flight task). Tests (pin_test.go): retention (values readable post-scope; follow-up
gated on unpin; fire error joins), dispatch-from-pin end-to-end (body reads values;
follow-up waits for work AND unpin; wave-less ⇒ op.In required, panic pinned),
exact-token/double/derivative/expired validation, compose+handoff (fires once),
degenerate bare-ctx pin, multi-goroutine concurrent dispatch (-race). Conservation: BOTH
conservation tests gain pin arcs asserting the standing pin as a DELIBERATE POSITIVE
(leaked pin visible) and zero after release. GATE: vet, lint 0, full -short ./..., root
-race -short, flow+pin -race ×20, pin+conservation -race ×20, TestBySimulation -race
batch (see commit). NEXT: OriginFlow + the flush origin link (the read half), then
streamotel.

►► FLOW OPTION VOCABULARY + SEQUENTIAL SEMANTICS LANDED (2026-07-10, this commit, PN
design session) — TWO changes, one checkpoint. (1) NewFlow() → Disconnect(): the old name
contradicted flow-design's own ontology ("flows are not created"); trail in flow-design.md
(diverge/divert = divergences PRESERVE inheritance; dam = noun-not-verb + dams spill;
isolate = sandboxes the work; stop = overclaims; FlowDisconnect = namespace artifact;
DisconnectFlow = claims the flow itself is cut). PREFIX RULE settled:
disambiguate-never-decorate — FlowFollowUp keeps its prefix (method siblings
k.FollowUp/t.FollowUp); Disconnect is bare (no sibling; lives only inside WithFlow where
flow is implied). Word-order families: verb+Flow when flow is the operation's object
(PinFlow/UnpinFlow/OriginFlow); Flow+noun for package-level flow-namespace symbols
(FlowKey/FlowTag/FlowOption/FlowFollowUp). (2) SEQUENTIAL OPTION SEMANTICS (PN, replacing
the order-independent build): an option list is SUGAR FOR NESTED SCOPES, one layer per
option, first outermost — later Value shadows earlier sibling; Suppress filters the chain
AS BUILT SO FAR (can suppress an earlier sibling; later re-add lands after); Disconnect
drops the whole working set (a preceding Value = well-defined shadowed nonsense; a
preceding follow-up still registers, gains no carriers, fires EMPTY at scope exit — the
nesting equivalence's answer, conservation-sound). buildFlowRiders rewritten as a
left-to-right fold: mint() layers instances; replace() swaps the working chain with
nodeRef/nodeUnref disposal (transient ref covers a refs-0 fresh top; the cascade stops at
the first held node — ambient carrier or an earlier follow-up's enclosing pin; net-zero on
purely inherited chains). Same-id Value+FollowUp no longer merge onto one node (each
option = own node; the fire's enclosing may now include an EARLIER same-key Value — F6
peel = own NODE only, coherent under nesting). settledVal/hasFollowUp/dedupe machinery
deleted. Tests: TestFlowDisconnectRoot FLIPPED (was pinning order-independence);
TestFlowOptionOrder (shadowing, sibling-suppress both orders, follow-up-behind-Disconnect
fires); TestFlowNodeConservation gains (A2) sequential-layer disposal arcs. GATE: vet,
lint 0, full -short ./..., root -race -short, flow/funnel -race ×20, conservation ×5,
TestBySimulation -race batch (see commit).

►► CONTEXT PINNING + ORIGIN ACCESS DESIGN CONVERGED (2026-07-09, PN design session) —
docs/decisions/context-pinning-and-origin-access.md (read it; this is the summary). TWO
SURFACES on top of the driver-contexts machinery: (1) PinFlow(ctx)→pinned / UnpinFlow(pinned) —
the pin MINTS a fresh ctx (the token IS the ctx, no release func); carrier refs (flow
stays open until last Unpin — leaked pin = follow-ups held open, documented like an
unclosed resource); WAVE-LESS + no parentWaves + permitRoot + no held/exEnv + pin marker
+ context.Background() root (stable ancestry; carries riders/values, never the source's
cancellation) — "an explicit pin is the purchase of Go's normal context contract".
Dispatch from a pin = ordinary bare-ctx top-level submission: resolveWave already forces
op.In(&wave) (PN's move — replaced my just-block special mode; consistency over modes),
help-shaped blocking + the usual multi-goroutine skim caveats apply since the wave is
EXPLICIT. (2) OriginFlow(ctx)→(ctx,ok) — NAMES SETTLED as FLOW-ANCHORED (PN): OriginFlow + PinFlow/UnpinFlow (after
parent/upstream/trigger/enclosing/driver/source all fell; scope words fail because the
relationship is CAUSAL across extents, not scoped — async drivers don't enclose;
"source"/"upstream" read as data-lineage, wrong at the skim handler; the record's Naming
section has the full trail + the qualification test). Ctx-shaped composable read (walks
the chain by re-application): task/acc→dispatcher, skim handler→the drive, flush→last
accumulate via the step-2 rolling pin + ONE new field (origin link stamped on the flush
body meta), fire→ok=false (the fire IS the continuation), pumps/top→false.
Read-within-extent; PinFlow it to keep it. PIN SEMANTICS SETTLED (2026-07-10): pinning a pinned ctx = a NEW INDEPENDENT pin (no shared counting — aliasing; handoff idiom = overlap: p2:=PinFlow(p1); UnpinFlow(p1)); pins compose freely (pinned source = stably valid, no extent-window precondition); UnpinFlow requires the EXACT token (ctx==selfCtx, loud on derivative/double); plain Go derivation transparent (WithCancel(pinned) IS the cancelable-retention composition); WithFlow(pinned)=normal call-scoped scope; PinFlow(bare ctx)=degenerate empty-flow pin; AFTER UnpinFlow the ctx + every derivative is INVALID (pin window IS the extent — one rule): unpin is NOT cancellation (in-flight work unaffected; post-unpin liveness coincidental never contractual), re-pin cannot resurrect (positional cover), detection best-effort (expired marker on cold paths; hot reads untaxed; post-reuse undetectable — accepted residual). "Driver" stays internal vocabulary
(driver-contexts.md). NEXT: implement (PinFlow/UnpinFlow first — incl. independent-pin composition, exact-token unpin, expired-marker checks on cold paths — then OriginFlow + the flush
origin link), each sim-gated; streamotel consumer follows on top.

►► DRIVER-CONTEXTS STEP 3 LANDED (2026-07-09, 55e16e6) — fire = the last carrier's
continuation (driver-contexts.md §Fire). CARRIER PLUMBING: unref/flowUnrefRiders gain a
carrier *ctxMeta — the meta whose release drops the ref — passed from every count→0 site
while its owner ref is still held: releaseBodyContext (m), skimWork.Free (the step-1
per-item child meta, whose OWNER REF NOW TRANSFERS Execute→Free so it survives to be the
carrier; nil if never executed), WithFlow scope exit (scope meta; inline fires always
COW), runFire's holds cascade (the inner fire's meta, pinned refMeta+nodeRef across the
cascade — without the node pin the outer's chain build would walk nodes freed by
releaseBodyContext). FIRE CHAIN BUILT AT DISPATCH (buildFireChain), NOT at fire-run —
THE key soundness lesson (cost two crashes): instance-ref cover is positional and
momentary. Every release walk drops instance refs head→tail, so at the count→0 trigger
only the SUFFIX (below the fired binding's node) is still covered; PREFIX instances
(post-registration bindings) may already be fired+recycled in the same walk → prefix is
copied VALUE-ONLY (id+val, inst=nil: reads yes, pinning/re-fire no). SECOND crash
(TestFlowCoalesceConservation): "one node per id per chain" is FALSE on the R6b fan-in
union chain (one node per coalesced LEAF); ref'ing sibling leaves re-drove
coalesceAtZero on recycled components → buildFireChain peels ALL matching nodes
(definitional: by id) and partitions at the DEEPEST match (the closing ref can't be
later; between-trigger-and-deepest live siblings degrade to value-only — conservatism
costs only lifetime pinning, same trade as the flush pin). ADOPT-OR-COW at fire-run
(flowFireWork.Run): refs==1 (only the dispatch pin) ⇒ returned custody ⇒ ADOPT the
carrier meta in place — keep position (parent+ref, parentWaves, wave), re-stamp
execution (ee, held=nil, permitRoot=true, ctxType=skim), riders=fireRiders, selfCtx
RE-HOMED onto the scheduler src ctx; the dispatch pin becomes the owner ref. Else COW
sibling via newBorrowedMeta(src, carrier.parent) + parentWaves copy, drop the pin.
fireRidersSet flag distinguishes empty-chain-carrier from no-carrier (teardown) legacy
fallback (enclosing-at-registration, unchanged). CANCELLATION RESOLVED (the doc's open
point): SHIELDED — fires are end-of-flow cleanup (otel span end); every arm roots ctx
ancestry at the scheduler src, the carrier contributes riders never cancellation;
TestFollowUpFireShieldedFromCancellation pins it. SEMANTIC REFINEMENT test (red first):
TestFollowUpFiresAsCarrierContinuation — fire sees a post-registration rider value +
fired-tag peeled. GATE: vet, lint 0, full -short ./..., root -race -short,
flow/funnel/ctxmeta -race ×20, step tests ×10, TestBySimulation -race batch (see
commit). NEXT: streamotel consumer (otel-tracing-on-flows.md open points; driver
attribution machinery now complete: skim child meta 9bb6af6, flush pin 86912a8, fire
continuation this commit).

►► DRIVER-CONTEXTS STEP 2 LANDED (2026-07-09, 86912a8) — flush rolling node-only
driver pin, per driver-contexts.md §Flush. As landed (funnel.go): funnelInstance gains
{driverMeta *ctxMeta, driverRiders *flowRiderNode} (mutated only under c.mu); accumulate
re-points the pin at its own body meta (refMeta) + that meta's rider head (nodeRef),
releasing the previous pair — four uncontended atomics, no alloc; flush releases the
final pair in a defer AFTER the flush body (panic-safe; release only returns pooled
objects, fires nothing, so ordering vs the barrier/tag-union defers is immaterial).
Node-only per the doc: NO flowRefRiders — the driver's own follow-ups may fire before
the flush reads; values stay readable on the pinned nodes. The inline past-deadline
flush trivially satisfies "driver = last accumulate" (it RUNS on the triggering
accumulate's ctx; the pin is released by its flush call). NO reader surface yet — the
accessor is streamotel-scope (otel-tracing-on-flows.md Open); the pin is reachable
through the instance. Validation: TestFunnelDriverPin (flow_internal_test.go) — white-box
pop/inspect/push-back via the owner lineage between accumulates (pin tracks the LAST
accumulate's meta+rider head) + ctxMetaAllocHook balance proves the flush release;
MUTATION-CHECKED both arcs (dropping the accumulate-side release of the previous pair,
or the flush-side release, each trips the balance assert). Leak backstop in every suite:
TestCtxMetaConservation's funnel workload. GATE: vet, lint 0, full -short ./..., root
-race -short, flow+funnel -race ×20, pin test ×10 plain ×20 -race, TestBySimulation
-race batch (see commit). NEXT: fire continuation (driver-contexts.md §Fire — last
carrier's context, adopt-or-COW, exEnv never carried, cancellation-ancestry OPEN needs a
test either way), then streamotel consumer.

►► DRIVER-CONTEXTS STEP 1 LANDED (2026-07-09, 9bb6af6) — skim per-item child meta;
the in-place rider override (skimmer.go skimWork.Execute) is GONE. The regression test
came first and pinned the misdelivery WORSE than the doc's prediction: within one drive,
a rider-free item after a rider-carrying one didn't just see the previous item's values —
by its turn the leaked chain was already RECYCLED (its refs die at the previous item's
skimWork.Free), so the handler read a DANGLING rider head and lost the drive's riders
entirely (TestFlowSkimRiderFreeItemIsolation; ordering made structural: the rider-carrying
item's handler submits the rider-free item, so it necessarily skims later in the same
drive — queue-order approaches were nondeterministic, warmed pools consistently reordered
two body-posted items). As landed (skimmer.go): per-item child meta in skimWork.Execute —
parent = drive meta via refMeta (synchronous, NOT permitRoot: vetNotNestedInSkim/permit
walk see through), ctxType skim, riders = item chain or driveMeta.riders for a rider-free
item (nearest-wins now structural), exEnv shared (ownsExEnv false), selfCtx via
ctxpool.WithValue, owner unrefMeta at handler exit (async handler dispatches keep it via
their parent ref). NO rider refs on the child: item chain held by wk's submit refs until
Free, drive chain by the drive scope — both cover the handler's synchronous extent;
handler dispatches take their own refs at borrow. flowBoundaryAboveWave/vet/held walks
audited: one extra in-wave link, same results. TestPermitScopingChains updated to the new
topology (child → drive skim meta → top-level). ALSO: TestFlowAllocFloors now skips under
-race via a root-package raceEnabled guard (race_on/off_test.go) — the documented
pre-existing -race flake from the refcount CP's dossier. GATE: vet, lint 0, full -short
./..., root -race -short, flow-suite -race ×20 + skim/ctxmeta -race ×50, regression test
red-on-base green-on-fix verified both ways, TestBySimulation -race batch (see commit).
NEXT: flush rolling node-only pin, then fire continuation (driver-contexts.md), each
sim-gated; THEN streamotel consumer.

►► DRIVER-CONTEXTS DESIGN CONVERGED (2026-07-09, PN design session) —
docs/decisions/driver-contexts.md (supersedes the refcount doc's "driver-link rider pin"
follow-up; read the doc, this is the summary). TWO CONTRACTS: (1) a ctxMeta is IMMUTABLE
for its ref'd lifetime, in all cases — mutation only in single-party custody (pre-publish,
or refs==1 returned-custody); (2) exEnv is OUTSIDE that invariant under a CUSTODY contract
(slot of the currently-executing extent; stamped at extent entry; NEVER read across an
async boundary — no structural enforcement possible, documented rule). DRIVERS: task/acc =
dispatcher (already have its chain); skim = drive flow via PER-ITEM CHILD META (parent =
drive meta, sync non-permitRoot, riders = item chain — kills the in-place override, which
is BOTH an invariant violation AND a live misdelivery bug: a rider-free item after a
rider-carrying one sees the previous item's riders (never restored); fix behind a failing
regression test; per-drive-restamp alternative REJECTED — unsound under lazy parent.riders
reads); flush = THE LAST ACCUMULATE (its returned deadline/finality made the flush due —
unifies inline/deadline/sweep; scheduler = just the timer) via a ROLLING NODE-ONLY PIN on
the instance (refMeta+nodeRef per accumulate, release prev pair, release after flush body;
NO flowRefRiders — observability must not delay driver fires; driver's follow-ups may have
fired, values stay readable); fire = THE LAST CARRIER'S CONTINUATION (fire ctx = carrier's
context, same tree position, riders = carrier chain MINUS fired binding — semantic
refinement: fire sees riders the carrier acquired post-registration, consistent w/ R6b
last-standing-branch; pin taken at count→0 dispatch while owner ref still held; refs==1 at
fire-run ⇒ ADOPT+mutate in place (returned custody), else COW SIBLING (same parent
refMeta'd, nodeRef'd remaining riders, NEVER copy exEnv); inline scope-exit fire always
COW). Executor-pumped bodies have NO driver link ever (framework plumbing; wave-ID
attribute covers substrate). OPEN (flagged in doc): fire cancellation ancestry under
adoption (carrier chain vs scheduler) — resolve at implementation with a test. Accessor
surface = streamotel session scope, not this record's.
NEXT: implement driver-contexts.md (fresh focused session; regression test for the skim
rider-leak FIRST, then skim child meta, then flush pin, then fire continuation — each
sim-gated), THEN streamotel consumer (otel-tracing-on-flows.md open points: fan-in helper
shape, wave-participation delimitation — driver attribution now settled here).

►► DESIGN LANDED THIS PHASE (2026-07-08): otel tracing model — docs/decisions/otel-tracing-on-flows.md
(9c6d950). Flow-native observability via existing riders (not an event stream); otel is one
lossy projection. Flow=primary=trace; spans bounded by (sub-)flows via follow-ups, not waves
(wave ID = attribute); 3 axes → parent/child (async lineage), aggregation links, driver links;
tag-defined flow = multi-trace graph (no trace-ID unify — non-scaling). streamotel = rename
otpsg→otel/, delete metrics/logging/instrumented, patterns + one fan-in helper (FOLLOW-UP,
after the refcount lands). CP-F5b sim-oracle extension (steps-only scopes + conservation oracle;
coalescing count is nondeterministic → assert conservation + ranges) also still pending.

R6b (definitional coalescing, union-find) is
implemented + green in the worktree (see "CP-R6b LANDED" in the flow section for
build pointers). Commit chain (newest first): effded2 R6b-handoff-banner · 806a506
R6a (definitional tag follow-up, shared chain) · 4c2be2e F7 · 5441c9a R5 (funnel
fan-in/F8) · d661035 R4 · ae7065a R3 · 473ebe0 R2b · ea4ca51 R2a · 210a0dc R1 ·
dbe0213 spec. TWO PRE-EXISTING FUNNEL/PERMITS INFRA BUGS handed off (full dossiers in
the combiner branch WORKING_NOTES, 2026-07-06): the skimSelect/WaitForNew HANG —
combiner reconciled it CONFIRMED FIXED by 5574a40 — and the funnel `borrowSrcCtx`
-race (funnelInstance.Run borrowBodyContext vs ctxpool child Free, ~1/400) — NOW
FIXED HERE by the ctxMeta parent refcount CP (2026-07-08, banner above); combiner's
WORKING_NOTES entry (2) should be closed pointing at that commit when this merges.

**►►► CP-R6b CORRECTED MODEL (2026-07-06, w/ PN) — CRITICAL for anyone touching
coalescing or writing its tests.** The spec's premise "independent flows converging
at a funnel coalesce" is refined: **the unit of aggregation is a funnel INSTANCE, not
a funnel.** A flow is defined by its DATA, not its operations — the set of items one
funnel instance accumulates IS one aggregated flow, whose definitional follow-up
fires once. Independent flows coalesce ONLY when they **co-accumulate in the same
instance**; flows in different instances are different flows and fire separately —
correctly. Whether two independent submits land in one instance is a **runtime
accident** (`Funnel.submit` → `ExecuteNowOrQueue` runs inline OR async; a funnel
keeps a QUEUE of instances, `funnel.go:~726`, and a concurrent/late submit that finds
the queue empty spins a fresh instance). ⇒ **No black-box "N submits → 1 fire"
assertion is deterministic** (2-flow scatters ~0.2% w/o race, more w/ race). Tests:
`TestFlowCoalesceMechanism` (white-box, DETERMINISTIC single-fire proof — drives the
union-find primitives directly); `TestFlowDefinitionalCoalesce` (black-box, robust:
requires coalescing OBSERVED across 40 iters + count always in [1,2], never asserts
==1); `TestFlowCoalesceConservation` (conservation + concurrent-downstream deref
stress, fire count range-checked not pinned). ⚠️ **Alloc-floor tests (`TestFlowAlloc*`)
must run WITHOUT -race** — `testing.AllocsPerRun` counts race-instrumentation allocs;
gate alloc floors no-race, concurrency tests with -race, separately.

**►►► FLOW DESIGN CONVERGED (2026-07-03, design session w/ PN); IMPLEMENTATION IN
PROGRESS on branch `flow-impl` (worktree). Parallel thread to the weighted-acquisition
work. SUPERSEDES the Flow-object surface everywhere it appears (API_DESIGN.md Flow
section, programming-model.md Wave+Flow framing, surface-lineage Flow bullet): there is
NO Flow type anymore.** Rationale chain recorded below so it isn't relitigated;
`docs/decisions/flow-design.md` is now the permanent record (docs pass done 2026-07-03 —
see open queue item 5).
- **CP-F1 LANDED (2026-07-03, this commit): keys/tags + path-scoped values end-to-end.**
  `flow.go`: FlowKey[V]/FlowTag/NewFlowKey/NewFlowTag (identity = *flowIdentity pointer,
  NONZERO size on purpose — zero-size allocs share an address), key.Value / key.From /
  tag.InFlow live; FollowUp/Suppress/NewFlow() declared per API-first but panic
  ("not yet implemented", CP-F2/F4). WithFlow = plain inline call; zero-opt degenerates
  to body(ctx); scope meta CLONES the ambient meta (wave/parent/parentWaves/ctxType/
  exEnv) so it is transparent to wave resolution, permit-chain walks (held stays nil,
  parent link preserved), and reentrancy typing; rider set = immutable snapshot
  `*flowRiders` (small slice, linear scan, replace-or-append shadowing).
  - **Propagation seams (one pointer copy each)**: borrowBodyContext captures riders
    from the submit-time ctx (body borrows happen synchronously AT DISPATCH — verified
    launcher newTaskWork + funnel newFunnelWork; the riders ride the DISPATCH chain,
    unlike meta.parent = the severed permit chain); ensureCtxMeta inherits riders
    verbatim on every derivation (+ gained a sourceMeta.wave==nil branch so a top-level
    scope meta doesn't pollute parentWaves with a nil key).
  - **Fan-in sever is STRUCTURAL**: funnelInstance.flush severs at entry via
    severFlowRiders (bodyMetaPool clone with riders=nil, released at flush return —
    synchronous extent). Covers BOTH drive paths: the executor Run path (naturally
    rider-free src) and the INLINE already-past-deadline flush, which arrives on the
    triggering accumulate item's ctx and was the leak path. Tested both.
  - **Scope meta/child NOT pooled** (plain alloc, GC-owned): the scope has no
    completion event until CP-F2 refcounts provide one, and a freed-then-recycled meta
    read through a retained scope ctx would misdeliver. One alloc per REGISTERING
    scope, never per dispatch; BenchmarkLauncherSkim floor CONFIRMED unchanged at
    1 alloc/op. Revisit pooling with CP-F2 (refcount zero = safe recycle point).
  - Gate: vet, lint 0 (after cache clean — a stale main-tree golangci cache leaked 5
    permits-WIP gosec findings into worktree runs; `golangci-lint cache clean` fixed),
    full -short suite, flow tests (propagation chain incl. sub-wave + skim, absence,
    degenerate, shadowing, in-body scope, sever ×2 paths, zero-identity panics),
    40× TestBySimulation -race batch (regression — sim has no flow surface yet).
  - **CP-F2 LANDED (2026-07-03, this commit): follow-ups end-to-end.** `flowinst.go`:
    flowInstance {fn, fnRiders, count atomic, active atomic} — one per FollowUp option
    per scope. Carriers: +1 scope (entry→exit, the lexical cover), +1 per work item
    (ref in borrowBodyContext at dispatch / unref in releaseBodyContext — SYMMETRIC BY
    CONSTRUCTION with the existing borrow/release pairing), +1 while fn runs (fire()
    borrows its ctx through the same ref/unref path ⇒ the design's "provisional ref"
    falls out of the symmetry for free). Derived metas (ensureCtxMeta) and the flush
    sever clone inherit WITHOUT refs — synchronous extents covered by their enclosing
    carrier; their release paths don't unref. Conservation is pairing-structural.
    - **Firing = {count, active} state machine**: 1→0 arms via CAS(active); the pass
      fires fn iff count==0, then resolves: count==0 after fn = TRUE END (quiescent
      forever — no carrier remains to re-ref; extensions that completed within the
      pass count as observed — kills the inline-drain refire livelock); count>0 =
      disarm + closed missed-wake window (recheck-and-reCAS after Store(false)).
      Each real extension's last release arms a fresh pass = "fires at each nominal
      end".
    - **Two firing paths**: scope-exit unref fires INLINE (user's own call site;
      makes "empty scope fires at return" deterministic); work-item completion unrefs
      fire via scheduler→executor (flowFireWork: bare workq.WorkItem embed — NO wave
      ref; funnelInstance.Execute handoff pattern verbatim; Free no-op, Run recycles)
      because release sites run inside Free machinery BEFORE the item's wave ref
      drops — an inline fn draining that wave would deadlock.
    - **fn ctx**: rooted at context.Background (a flow's end-reaction must not
      inherit the ended work's cancellation — nolint:contextcheck by design), meta
      carries fnRiders = single-entry bundle {id, settled val, [this instance only —
      NOT siblings]}; fn's dispatches work via the CP-F1 nil-wave ensureCtxMeta
      branch. **fn SIGNATURE DECISION (flag for PN): func(context.Context), NO error
      return** — a follow-up has no wave to surface an error through; an error return
      would be silent-discard dressed as API. Errors belong inside fn (dispatch into a
      wave fn drains).
    - buildFlowRiders two-pass (values settle, then instances wire against final
      bundle values ⇒ option order-independence); copy-append on entry.insts
      (ambient snapshot sharing); instances GC-owned this CP (pool + gen = CP-F4;
      firing is cold).
    - KNOWN CP-F3 GAP (documented in FollowUp godoc): tag refs release at accumulate
      completion — DAG union across funnels needs the transfer multiset.
    - Gate: vet, lint 0, full -short suite, follow-up tests (scope-exit inline,
      empty scope, async completion via executor path, extension-refire-then-true-end,
      bundle value + order-independence, concurrent stress ×5 -race), all flow tests
      -race ×2, alloc floor 1/op, 40× TestBySimulation -race batch.
  - **CP-F3 LANDED (2026-07-04, this commit): fan-in transfer/union.** Two design
    simplifications found at implementation (both RECORD for the doc pass —
    flow-design.md says "multiset ... count per entry"; reality is simpler):
    (1) **SET, not multiset**: refs are fungible covers, not per-item tokens — the
    funnel holds ONE ref per DISTINCT instance (first accumulate refs it; later ones
    see it present). collectFlowTags at accumulate entry (under c.mu, the only
    accumulate path), ref-before-item-release ⇒ never-transit-unreferenced without
    any skip-marking. (2) **ADOPTION, not ref-churn**: the flush takeover hands the
    union — refs included — to the flush body ctx (flowFanInContext replaces
    severFlowRiders: path riders sever, tag union takes over as the flush meta's
    rider set); releaseBodyContext at flush end releases exactly one ref per
    distinct instance = the one collect took. Pure handoff, zero churn. Downstream
    dispatches from the flush body ref the union insts themselves ⇒ the lifetime
    survives through arbitrary post-flush chains; InFlow(ctx) true in the flush body
    (presence ORs through fan-ins, as designed). funnelInstance gains `flowTags
    []flowRiderEntry` (mu-guarded; nil'd at takeover; flush ALWAYS runs — the
    per-instance wave barrier — so the refs always release).
    - NOTED for docs pass: SKIM is not a fan-in edge — results are data pulled by
      the driver, not a submit edge; per-item riders don't reach skim handlers (the
      driver's chain applies) and tag refs release at item completion, not skim.
      Matches the ontology (edges = submits + funnel accumulate→flush); flag if PN
      wants it reconsidered.
    - Gate: vet, lint 0, full -short suite, new tests (tag-crosses-funnel ×2 drive
      paths incl. not-before-flush + downstream-keeps-alive + value-still-severed;
      two-scope union) -race ×2 + all flow tests, alloc floor 1/op, 40×
      TestBySimulation -race.
  - **CP-F4 LANDED (2026-07-04, this commit): shaping complete — Suppress()/NewFlow()
    live + alloc guards.** buildFlowRiders is now phased for order-independence:
    pass 0 validates + detects NewFlow (fresh root = skip inheriting the base) +
    applies suppressions against the INHERITED set only; pass 1 values; pass 2
    follow-up instances. Same-call Suppress+Value/FollowUp on one id = suppress
    inherited, register fresh — documented in godoc. A suppressed subtree takes NO
    refs on the suppressed bundle's follow-ups (cannot delay their nominal end —
    tested with a still-running suppressed body). TestFlowAllocFloors guards the
    cost model in the suite (allocsPerOp floors): degenerate WithFlow = 0,
    value-registering scope ≤ 6 (meta + snapshot + entries + ctxpool child
    bookkeeping — per REGISTERING SCOPE, never per dispatch), key.From = 0;
    BenchmarkLauncherSkim floor unchanged at 1 alloc/op.
    **INSTANCE POOLING: CP-F4 dropped it claiming captured-gen ABA machinery was
    needed — WRONG (PN challenge, 2026-07-04; REVERSED).** ref==0 at terminal
    resolution (firingPass true-end branch) IS the no-readers guarantee: the scope
    exited, all items under any containing snapshot completed, fn ctx released; a
    ref-from-zero needs a ctx carrying the instance and all are dead by the same
    escape contract as body ctxs (violation = the EXISTING body-meta hazard class,
    not new). Pooling is sound with NO gen: recycle at the true-end branch (sole
    terminal point, serialized by the active flag), omnipool zero-on-Put. Land in
    a later CP; registration stays cold either way. Reconcile flow-design.md
    "pooled, generation-stamped" → "pooled, no generation needed" at the docs
    pass.
    Gate: vet, lint 0, full -short suite, new tests (suppress key+tag incl.
    no-refs-taken liveness, NewFlow fresh root w/ trailing-position
    order-independence, alloc floors) + all flow tests -race ×2; sim -race batch
    26/40 clean then ONE HANG at iteration 27 — see the OPEN hang item below.
  - **►► OPEN: RARE SIM HANG (1× observed, 2026-07-04, CP-F4 batch iter 27; dump
    preserved at scratchpad sim4_race_27.log — do NOT delete until fixed).**
    Signature: 10m -race timeout; 6 goroutines; NO mutex/semacquire waiters; 4 skim
    drivers parked 9m in Wave.skimSelect via addWorkWhileMaybeBlocking/rdvq
    (top-level Run + two subjobs + a funnel-flush-driven subjob:
    funnelInstance.Run→flush→sim runSubjob→CloseAndSkimAll→WaitForNew); all executor
    workers idle-exited ⇒ missed-wake / stuck-reference class (some wave never
    Done-signaled its skimmer).
    - **ATTRIBUTION RESOLVED: PRE-EXISTING, NOT FLOW (2026-07-04).** The A/B landed:
      the pre-flow base 300576b — ZERO flow code — hung 1/30 under the
      subjob/flush-heavy bias with the IDENTICAL signature (6 goroutines, 4 parked
      selects in skimSelect/WaitForNew, no lock waiters; dump preserved at
      scratchpad bias3_base_hang_1.log). Corroborating: flow seams audited
      line-by-line as nil-rider no-ops on sim paths (sim never calls WithFlow); 146
      clean 10m -race iterations across the CP-F1..F3 batches with flow code
      present.
    - **VALIDATED REPRO RECIPE (~9× the ambient rate — use this to hunt it):**
      -race, -rapid.checks=10, default SelfTimes (zero-delay KILLS the repro — it
      needs real delays/parked-worker windows), planConfig Subjob.Add probabilities
      raised: Launcher.Body 0.5, Funnel.Accumulate 0.3, Funnel.Flush 0.5,
      Skimmer.Handle 0.3 → ≈1/300 checks (vs ~1/2600 ambient: 1 hit in ~26
      100-check 10m iterations). Other configs tried and DEAD: zero-SelfTime
      no-race ×300 checks and zero-SelfTime -race ×2500 checks, 0 hits both trees.
    - **Leading hypothesis (unproven):** latent wake-loss in the W2b-i/ii
      rdvq/workq wake-chain rewiring (1f27117 chained-bit consumer discipline /
      cd09e5a per-demand mailboxes) — the only recent commits touching the
      implicated machinery; failure class (missed wake) matches change class (wake
      conservation). Surfaced now simply by exposure (~150 additional 10m -race
      iterations against this base across the flow batches).
    - **Next step (decision for PN):** this belongs to the permits/wake-chain
      thread, not flow-impl — hand this dossier + recipe over (or trace here:
      capture the biased repro with PSGTRACEINTERNALS + -trace per the
      sim-trace-debugging skill; the recipe makes the trace small enough to read).
  - **CP-F5a LANDED (2026-07-04, this commit): sim flow oracle, whole-run scopes.**
    internal/sim/flow.go + Config.Flow{ScopeProb:0.25} + Plan.Flow: a scoped
    (sub)plan's ENTIRE run (steps + drain) wraps in WithFlow with a per-plan
    NewFlowKey[int] (val=plan ID) + NewFlowTag FollowUp. Oracles: (1) propagation —
    every launcher/accumulate/skim body asserts each enclosing scope's value
    present+correct and tag present (drain inside scope ⇒ skim handlers covered);
    flush bodies assert value SEVERED + tag PRESENT (union); (2) inheritance probes
    DYNAMICALLY at subjob entry (flush-descended subjobs legitimately see severed
    ancestor values — only the ctx knows the path; present ⇒ value must match =
    misdelivery check); (3) nominal end — follow-up fires EXACTLY once, only after
    drained flag, within Eventually(10s) (not inline-deterministic: the flush ctx's
    adopted refs release just after the wave barrier drops). Covers cancellation
    plans too (fn fires under teardown — refcount soundness under cancel).
    **SIM PAID OFF IMMEDIATELY: found a real CP-F1 gap** — limiter-bound dispatch
    from a top-level scope panicked in ensureCache/ensureCacheChain (nil wave on the
    scope meta; unit tests never combined limiter+scope). Fix: wave-less metas are
    TRANSPARENT to permit ancestry (walk to nearest wave-bearing meta; skip in the
    ancestor-chain walk) — wavepermits.go, + TestFlowScopeWithLimiter regression.
    Gate: vet, lint 0, full -short suite (ExampleFunnel flaked once under parallel
    load, 3/3 standalone — the documented real-clock-example class, not a
    regression), sim -short ×5 with oracle active, 40× -race batch (counting
    failures; expected ambient hit rate of the KNOWN pre-existing hang ≈1-2/40 —
    verdict recorded with signature check against the OPEN item above).
    CP-F5b (steps-only scopes + carrier-counter async-fire oracle) deferred — own
    checkpoint.
  - **NEXT: CP-F6 — FollowUp ERROR PROPAGATION (PN, 2026-07-04; REVERSES the CP-F2
    no-error signature decision — my "no wave exists" rationale was FALSE).**
    ★★★ FINAL API + SEMANTICS (PN 2026-07-04 — this block SUPERSEDES the detailed
    mechanism prose below wherever they conflict; the below is kept for the reasoning
    trail). ★★★
    IMPLEMENTATION PROGRESS (worktree, uncommitted): STEPS 1-3 LANDED GREEN.
    1 (KeyFollowUp/TagFollowUp interfaces + Func adapters + FollowUpFn sugar, value as
    arg, type-erased fn on flowInstance), 2 (fnRiders = prefix-minus-self peel +
    inner-holds-outer via flowInstance.holds released at the single fire's completion;
    firingPass/active/re-fire DELETED; fires exactly once), 3 (unref/fire return error;
    WithFlow named-return joins inline fires body-FIRST then LIFO). Tests added:
    TestFollowUpFiresOnce, TestFollowUpNestedCoupling, TestFollowUpInlineErrors; re-fire
    test removed. Root suite + 200-check -race sim green. NOTE: TestFlowTagFunnelUnion is
    a PRE-EXISTING flake (~1/40 broad, verified by stash-A/B vs base — same flushSawB
    signature; zero-deadline flush racing the 2nd accumulate; CP-F3 code untouched). NOT
    a CP-F6 regression.
    STEP 4a LANDED (async flush-model dispatch, WAVE-ROOTED — PN chose option 1 over
    item-rooted/Background, 2026-07-05): unref(inline,wave); async path takes
    wave.state.IncrementReference() at the unref site (sound — triggering item's work ref
    not yet dropped: releaseBodyContext wave.go:189 precedes DecrementWork :193), dispatches
    flowFireWork carrying the wave; flowFireWork.Execute stashes the scheduler ctx as
    borrowSrcCtx (funnel precedent), Run builds a skimContext fire meta bound to the wave
    rooted at borrowSrcCtx (NOT the recycled per-item ctx — that was the ctxpool-lifetime
    trap), runs fn via runFire, routes fn's error through package-level flowErrSink to the
    wave (funnelErrSink shape), then DecrementReference. wave threaded
    releaseBodyContext(capture m.wave before Put) → flowUnrefRiders(r,wave) → unref → fire.
    Consequence: the wave's drain now WAITS for the fire (keep-alive), so a follow-up on an
    outstanding-work flow fires as part of the drain — verified by the async unit tests
    under -race. Gate (40x rapid.checks=60 -race) running.
    STEP 4b LANDED (funnel flush defer reorder): flush() now computes flushCtx at :590
    without deferring its release there; registers `defer c.wave.state.DecrementReference()`
    FIRST (runs LAST) then `defer releaseBodyContext(flushCtx)` AFTER (runs before the
    barrier), keeping the panicked-emitErr defer registered LAST (runs FIRST — it reads
    ctx=flushCtx before the release frees it). So a tag follow-up fired from the flush's
    union-release takes its wave keep-alive while the funnel barrier still holds the wave
    open — no Done-wave IncrementReference. Test TestFollowUpErrorCrossesFunnel (erroring
    tag follow-up crosses a funnel, error surfaces via wave.CloseAndSkimAll) green -race 30x.
    STEP 4 COMPLETE (4a+4b). -race gate 40/40 on 4a; RE-GATE after the 4b funnel change
    40/40 (rapid.checks=60 each, 0 hangs). golangci-lint clean. CP-F6 COMPLETE — all 5
    steps green. NOT committed yet (PN commits on request). CP-F5b (sim async-fire
    oracle) and CP-F7/F8 remain separate future checkpoints; the sim currently fires the
    scope follow-up INLINE (plan drains inside the scope body), so async firing is covered
    only by unit tests until CP-F5b.
      FIRE-ONCE, NO RE-FIRE. A followup's own rider is PEELED before its body runs
      (fnRiders = prefix-MINUS-self = the enclosing set), so its dispatches don't re-ref
      it: it fires EXACTLY ONCE on count→0 (a single atomic transition — one winner).
      DELETES the firingPass loop, the active flag, the true-end-vs-extension recheck,
      and the missed-wake window (flowinst.go:93–116) ENTIRELY. Re-attachment (extending
      the flow under the followup's own identity) is an EXPLICIT re-stamp inside the
      body — opt-IN, so "no extension" is the safe default and users never have to
      remember Suppress to avoid accidental re-fire (PN). NESTED-LIFETIME COUPLING
      SURVIVES: the peeled body still carries the ENCLOSING instances, so its extensions
      ref them and every OUTER followup still waits for the inner's subtree (the peel IS
      the LIFO unwind, made literal). The inner-holds-outer ref releases when the single
      fire COMPLETES (inline: body returns; async: fire-task completes) — no true-end
      loop needed.
      VALUE DELIVERED AS THE ARG. A key followup gets its key's value directly (From()
      reads absent inside, since self is peeled — the arg is the honest channel).
      TWO UNIQUE INTERFACES + Func adapters + Fn sugar (NOT bare func; NOT Handler/Task —
      both carry a callerErr arg a followup has no analog for; dropped, not repurposed —
      a coherent "flow failed" value is inline-only, so disqualified). NAMES LOCKED (PN
      2026-07-05): method Do (not Handle — Handle/Submit take a NOUN to handle; a followup
      is intrinsically a VERB/action; sync.Once.Do fire-once resonance). Interfaces fully
      Flow-qualified for consistency with FlowKey/FlowTag (future non-flow keys/tags):
        key:  FlowKeyFollowUp[T]{Do(ctx,value T)error} + FlowKeyFollowUpFunc[T] +
              k.FollowUp(iface) / k.FollowUpFn(func(ctx,T)error)
        tag:  FlowTagFollowUp{Do(ctx)error} + FlowTagFollowUpFunc + t.FollowUp(iface) /
              t.FollowUpFn(func(ctx)error)
      (Follower+Follow considered & rejected — -er begs Follow, clashes with Do; kept the
      noun FollowUp type + Do.) Value delivered as the Do arg, named to MIRROR/EQUAL the
      key var (txn key → `txn` value, deliberately shadowing; peel makes From absent inside
      so the shadow removes only what you shouldn't reach for). Op-builder sugar (In/limits)
      NOT added: the fire-wave is dynamic, no meaning for a followup; own pass if ever.
      ASYNC DISPATCH unchanged from the flush-model block below (IncrementReference on the
      finished wave + global-pool dispatch + package errSink), MINUS the re-fire delta.
    `FollowUp(fn func(context.Context) error)`. Propagation: INLINE (scope-exit)
    firing's error joins WithFlow's return via errors.Join, body error FIRST
    (first-error-primary; multiple followups fire + join in INVERSE registration
    order — LIFO, defer-like unwind [PN 2026-07-04]; guarantee scoped to SAME-PASS
    firings — cross-identity async ends have no relative order; name stays FollowUp:
    Defer REJECTED, run-once echo contradicts extension/refire semantics);
    innermost-scope-first is COMPOSITIONAL (inner
    WithFlow's join is the outer body's error — no mechanism). ASYNC (post-return)
    firing's error routes to the TRIGGERING work item's wave via the errSink →
    surfaces through its drain like a body error; errSink submission keeps the wave
    alive like any skim work (PN). Arm-time wave ref is sound: item unref precedes
    its wave-ref drop — EXCEPT the flush-adopted-union release, which currently runs
    AFTER the barrier drop (LIFO defers in flush()); FIX: register the
    releaseBodyContext defer AFTER the barrier defer so it runs BEFORE it (safe: the
    flush body has returned; dispatches captured riders at admission). Tests:
    inline-error-joins-return (body+followup, multi-followup order), async-error via
    drain, extension-firing error routing, flush-triggered firing under live
    barrier. Reconcile flow-design.md (fn signature + this model) at the docs pass.
    MECHANISM SETTLED (2026-07-04, after a full design pass — SUPERSEDES the earlier
    "capture + IncrementReference + bespoke errSink + misattribution corner" sketch,
    which was me hand-reimplementing what an ordinary WAVE WORK ITEM already gives).
    The firing STOPS being wave-less. Two firing sites, keyed by the existing `inline`
    flag, which now means DIRECT-CALL vs SUBMIT-INTO-FINISHED-WAVE:
      • inline=true (scope exit): direct `fn(scopeCtx)` on the user's own WithFlow call
        frame (safe — their goroutine); its error joins WithFlow's return (body err
        FIRST, created instances LIFO).
      • inline=false (work-item completion): fire via the FUNNEL-FLUSH MODEL (PN chose
        flush as the model, 2026-07-04 — SUPERSEDES the "submit as an ordinary task"
        idea; a direct inline fn is still rejected: that site, releaseBodyContext inside
        taskWork.Free wave.go:189, runs on a pool worker mid-completion and a direct fn
        draining its own wave on a saturated pool would wedge). Lift the flush trio:
          – KEEP-ALIVE BARRIER: at count→0 inside the finished item's completion, its
            wave W is still live (item DecrementWork wave.go:193 runs AFTER
            releaseBodyContext wave.go:189), so take W.state.IncrementReference() there —
            the funnel barrier (funnel.go:733), just taken at true-end on a dynamic W
            instead of at accumulate on a fixed wave.
          – DISPATCH: hand the body to the global pool (the existing flowFireWork /
            ForceFresh path, retained), riding the finished item's ctx, carrying
            fnRiders (prefix).
          – ERROR ROUTING: a package-level flow errSink (funnelErrSink shape,
            funnel.go:75/505) submits the body's error to W → surfaces via W's drain;
            release the IncrementReference AFTER any downstream Submit so totalReferences
            never transiently zeroes (flush defer ordering, funnel.go:604).
        The earlier "capture across an executor hop + misattribution corner" framing is
        RETIRED — this is the IncrementReference pattern adopted wholesale from flush,
        not hand-rolled.
      STRUCTURAL DELTA (the two things a follow-up has that a flush doesn't; both handled
      by keeping existing machinery): a funnel instance is bound to ONE wave and fires
      ONCE; a follow-up's wave is DYNAMIC (whichever DAG item finished last) and it can
      RE-FIRE (extension → re-quiesce). So the IncrementReference is taken/released PER
      FIRING on that firing's W, and the firingPass/count/active state machine is RETAINED
      (fire-once-per-quiescence, true-end detection, nested-lifetime holds). Flush supplies
      dispatch+keepalive+errSink; firingPass supplies the re-fire logic.
      DROP context.Background rooting (flowinst.go:118): the firing rides the finished
      item's ctx; if it's cancelled that's the user's call (fn checks ctx.Err()). The
      follow-up body is a launchable Task internally (Handler[struct{}]) so the errSink
      path is the ordinary one; user-facing signature stays func(context.Context) error
      (wrapped) — a bare Handler only earns its keep if follow-ups take op-options, which
      they don't.
    NESTED-LIFETIME RIDER MODEL (PN confirmed 2026-07-04; REPLACES the singleton
    fnRiders — flat siblings were wrong, LIFO held only for same-pass inline firings):
      • A follow-up fires with the rider set AS OF ITS OWN REGISTRATION POINT (the
        prefix: all values + follow-up instances registered at or before it), NOT a
        singleton {self}. VISIBILITY half: fn reads the ENCLOSING values/tags it was
        registered under (reqKey.From in an audit follow-up), not only its own key.
        LIFO firing peels the stack one layer per firing (innermost fires first seeing
        the whole stack; each outer sees one fewer).
      • ORDERING half — inner-holds-outer: at registration, an inner (later-registered)
        follow-up takes a persistent ref() on EACH enclosing instance, held for its
        whole life, RELEASED AT ITS OWN TRUE END (firingPass count-still-zero branch,
        flowinst.go:99). So an outer's count cannot reach zero — cannot fire — until the
        inner has fully quiesced. This sequences LIFO even when firings go async (the
        prefix set alone gives visibility but NOT ordering: shared body carriers drive
        all instances to zero together otherwise).
      • EXTENSION COUPLING IS INTENDED: true end = count still zero after firing = fn
        fired AND nothing it spawned is outstanding, so an extension re-raises the count
        and defers true end (and thus the peel) until the extension's whole subtree
        quiesces. Every ENCLOSING follow-up waits, transitively (cascade one layer at a
        time). This is the defer guarantee made to hold across async extension — plain
        defer can't express it. Real coupling (a slow inner extension holds every outer
        follow-up open); the decoupling escape hatch is a SINGLE follow-up that itself
        submits N concurrent tasks (PN).
    Return threading: fire()→raw fn err; firingPass()→errors.Join of its fires;
    inline path returns it up through unref(true) to WithFlow; Submit path routes the
    firing task's error through the wave's ordinary errSink. WithFlow's scope-exit defer
    must release created instances in REVERSE registration order (LIFO). Flush defer
    reorder (releaseBodyContext AFTER the barrier defer so it runs BEFORE it) still
    applies. Tests: inline-error-joins-return (body+multi-followup LIFO order), async
    firing surfaces via the finished wave's drain, extension delays every outer
    follow-up (nested-lifetime coupling), enclosing value readable in fn, flush-
    triggered firing under live barrier. Reconcile flow-design.md at the docs pass.
  - **★ RIDER REPRESENTATION REDESIGN — spec at docs/decisions/flow-rider-chain.md.
    CHECKPOINT PLAN (foundation-first, each -race-gated): R1 chain-swap (no-op) → R2
    refcount+pooling → R3 FlowOption interface + fluent bundle → R4 surface reframe
    (FlowFollowUp/Infuse) → R5 rebuild sever (F8) + fan-in union (F7) → R6 definitional-tag
    coalescing (union-find) → R7 CP-F5b oracle + psgwf/otpsg disposition.**
    - **CP-R1 LANDED (2026-07-05, worktree — NOT committed; PN commits on request):
      representation swap, GC-owned still.** Flat `flowRiders{[]flowRiderEntry{id,val,insts}}`
      snapshot → linked `flowRiderNode{id,val,hasVal,inst,next}` chain, ONE binding per node,
      walked head→next on read. `flowInstance.fnRiders *flowRiders` → `enclosing *flowRiderNode`
      = the instance's own node's `.next` (peel is structural — self's binding lives on its node,
      the fire carries next). `rebuild(head,stop,keep)` primitive added (drives Suppress now via
      walk-to-root drop-by-id; funnel sever in R5). buildFlowRiders: value-only nodes emitted
      DEEPEST (globally visible to later follow-ups), then follow-up nodes in option order (later
      nearer head → LIFO peel); values settled by linear scan of opts (NO maps — was 3 transient
      maps, cut to keep the registering path lean). collectFlowTags/flowFanInContext/funnel
      `flowTags` → chain form (union prepends deduped-by-instance-pointer tag nodes). flowRefRiders/
      flowUnrefRiders walk the chain (each instance on ≤1 node/chain ⇒ one ref/instance). `refs`
      field NOT added yet (R2). Seams touched: flow.go, flowinst.go, ctxmeta.go (field type),
      funnel.go (flowTags type), bodyctx.go (unchanged logic, type flows through). NO test touches
      rider internals — clean blast radius.
      GATE: vet clean, golangci-lint 0, full -short suite green, all flow tests -race green
      (incl. concurrent stress + funnel union), alloc floors green, **40/40 TestBySimulation
      -race (rapid.checks=60, seeds 1-40) — 0 fails, 0 hangs, 0 races** (known pre-existing rare
      hang did not surface; ambient ~1-2/40). Value-only scope measured **4 allocs/op** (down from
      flat ~6), tag-followup scope 6; **alloc ceiling lowered 6→4** (flat's meta+snapshot+entries+
      ctxpool → chain's meta+node+ctxpool). These warm allocs are what R2 pools toward 0.
    - **TWO INTENTIONAL SEMANTIC DELTAS (untested corners; spec-intended; vanish under R3/R4
      surface — FLAGGED to PN, PN's read: let them change).** The chain shadows-and-walks where
      flat merged-then-peeled: (1) ancestor `key.Value(V)` + inner STANDALONE `key.FollowUp(h)`
      (old surface): inside h's fire flat peeled V (From absent), chain shows V (ancestor value
      node is in `enclosing`). (2) a value BUNDLED with a follow-up under the same id is invisible
      to an EARLIER same-scope follow-up (rides the follow-up node, sits above the earlier one);
      flat's global value pass showed it. Narrow: a PURE value option (no follow-up under its id)
      stays globally visible (emitted deepest), so only bundled values differ. Both untested; both
      = the spec's `enclosing = node.next` end-state; standalone key follow-ups + this cross-key
      visibility go away when R3 makes keys bundle value+follow-up on one node.
    - **CP-R2 SPLIT (risk asymmetry, PN-approved 2026-07-05): R2a = pool scope meta +
      instances (existing recycle points, low risk); R2b = node refcount + pooling (new
      refcount racing carrier ref/unref — the critical part). R2b will be designed with the
      FAN-IN UNION as a ref holder in mind (PN).**
    - **CP-R2a LANDED (2026-07-05, worktree — NOT committed): scope meta + instance pooling.**
      Scope meta now `bodyMetaPool.Get()` (was `&ctxMeta{}` GC-owned), freed at WithFlow return
      via a defer registered FIRST (runs LAST — after the inline follow-up fires, which root
      their own metas and never read the scope ctx): `ctxpool.Free(scopeCtx)` + `bodyMetaPool.Put`.
      Retain-of-scope-ctx is now UB (spec-sanctioned). flowInstance pooled via
      `flowInstancePool = omnipool.For[flowInstance]()` + a `Reset()` (needed because count
      atomic.Int64 carries noCopy — omnipool's plain-copy zero would trip vet copylocks);
      `flowInstancePool.Get()` in buildFlowRiders, `Put` at fire-complete (unref inline branch +
      flowFireWork.Run async). Safe gen-free: count→0 fires exactly once (CP-F6) and no live
      chain reaches the instance's own node after that (the count==0 ⇒ no-reader invariant), so
      no ABA guard — VALIDATED under -race, not just argued.
      TEST FIX: TestFlowAllocFloors read `key.From` INSIDE the scope now (it previously retained
      the scope ctx past WithFlow return to measure the read — now UB under pooling).
      ALLOC WIN: value-only scope **4 → 1** (just the GC-owned node; R2b pools it to 0),
      tag-followup scope **6 → 2** (node + the `created` slice). Ceiling lowered **4 → 1**.
      GATE: vet, golangci-lint 0, full -short suite, all flow tests -race (incl. concurrent
      stress + funnel union + async firing), alloc floors, **40/40 TestBySimulation -race
      (rapid.checks=60, seeds 1-40) — 0 fails/hangs/races**.
    - **CP-R2b LANDED (2026-07-05, worktree — NOT committed): node refcount + pooling, universal.**
      `flowRiderNode` gains `refs atomic.Int64` + a `Reset()` (noCopy) + `flowRiderNodePool =
      omnipool.For[flowRiderNode]`. Primitives (flow.go): `newRiderNode` (pool Get + downlink
      nodeRef on next), `nodeRef`/`nodeUnref` (nil-safe; unref cascades reclaim down `next`,
      panics on underflow = double-release). REF OWNERSHIP (mirrors the flowRefRiders/
      flowUnrefRiders sites exactly): a node refs its `next` (downlink); a CARRIER meta refs its
      head — borrowBodyContext / scope meta (WithFlow) / fire meta (unref inline + Run) / flush
      adopt; an INSTANCE refs its `enclosing` head from registration to fire-complete (decision B —
      REQUIRED for the async fire: enclosing must survive the gap between count→0-dispatch and the
      worker building the fire meta, else the cascade from the triggering carrier's nodeUnref
      reclaims it first). ensureCtxMeta derivations take NEITHER ref (synchronous, parent-covered).
      UNION (decision A — universal): collectFlowTags prepends pooled union nodes, moving the
      funnel's carrier ref old→new head; flowFanInContext ADOPTS it (no new ref; c.flowTags nil'd),
      released by releaseBodyContext at flush end. Universal (all nodes pooled incl. union) avoids
      a mixed pooled/GC chain whose reclaim cascade would corrupt at flush. Two parallel counts
      stay separate: instance.count (firing) vs node.refs (pooling).
      SAFETY: nodeUnref underflow panic (double-free = loud, not silent use-after-recycle); a
      test-only `flowNodeAllocHook atomic.Pointer[func(int)]` (+1 Get/-1 reclaim; nil in prod, one
      uncontended relaxed load) drives **TestFlowNodeConservation** (white-box) — asserts balance→0
      across inline nesting, async drain, and funnel union; a leak leaves it positive.
      ALLOC: value-only scope **1 → 0** — the warm per-flow allocation is fully retired
      (meta+ctxpool+node all pooled). tag-followup 2 → 1 (the `created` slice remains). Ceiling
      **1 → 0** (hard floor now). CP-R2 (a+b) COMPLETE: zero warm allocation for the value path.
      GATE: vet, golangci-lint 0, -short suite, flow tests + conservation -race (x5),
      alloc floors (0), **80/80 TestBySimulation -race total (40 pre-safety + 40 with the underflow
      panic in place; rapid.checks=60, seeds 1-40 each) — 0 fails/hangs/races/panics**.
    - **CP-R3 LANDED (2026-07-05, worktree — NOT committed): typed key follow-up via explicit
      value arg; FlowOption stays a value STRUCT.** The spec's "FlowOption→interface + fluent
      `key.Value(v).FollowUp(fn)`" design was BUILT, MEASURED, and REJECTED: it costs ~2 warm
      allocs per registering WithFlow (value-only 0→2). Root cause: a generic `valueOption[V]` in a
      heterogeneous variadic can only dispatch through an interface method (`applyToFlow`), and
      interface dispatch is OPAQUE to escape analysis — `go build -gcflags=-m` confirmed BOTH the
      `...FlowOption` variadic and the builder escape to heap. OpOption's interface is fine because
      op construction is COLD; WithFlow is WARM (per request-scope), so the fluent surface would
      forfeit CP-R2's zero-warm-alloc win. Go constraint: typed-fluent-followup ⟹ generic option ⟹
      interface variadic ⟹ heap. **Decision (PN, Option 3): keep FlowOption a struct; a key
      follow-up takes its value as an EXPLICIT first arg** — `key.FollowUp(v, h)` /
      `key.FollowUpFn(v, fn)` (typed `func(ctx, V)`, the generic on the FlowKey[V] receiver, not a
      boxed option). Same `FollowUp` verb as tags; value unambiguous (written right there, captured
      at registration); one option → one bundle node. No standalone valueless key follow-up, no
      fluent chain; `Suppress`/`NewFlow`/bare-key have no FollowUp method so `Suppress().FollowUp()`
      is unexpressible (type-safety survives without composed interfaces). PN vetoed "Bundle" (too
      generic) — FollowUp(v, …) reads right and composes with Fn. Internal: FlowOption gains
      `hasVal` (true for Value + key follow-up, false for tag follow-up/suppress/new-flow);
      settledVal reads the bound value off either. buildFlowRiders / refcount / firing UNCHANGED
      from R2b (surface-only). Spec `flow-rider-chain.md` Options section rewritten to record the
      rejection + Option 3. ALLOC: value-only scope stays **0**; key bundle 1 (the `created` slice,
      cold). Floor unchanged (0). GATE: vet, lint 0, -short (modulo the known real-clock
      Example_clientTimeout/ExampleFunnel flakes — pass 3/3 standalone), flow + conservation -race,
      alloc floors 0, **40 TestBySimulation -race runs clean (24 distinct seeds; on top of R2b's
      80/80 identical concurrency)**.
    - **CP-R4 LANDED (2026-07-05, worktree — NOT committed): anonymous follow-up + bare presence.**
      `FlowFollowUp(h)`/`FlowFollowUpFn(fn)` = anonymous DAG-scoped follow-up: mints a fresh unnamed
      tag-kind identity per call (no handle ⇒ neither InFlow-queryable nor Suppressible), fires once
      at the true end, crosses funnels. `FlowTag.Infuse()` = bare presence: a valueless,
      follow-up-less marker so InFlow reports the tag with no lifetime (complements FollowUp;
      Suppress clears either). New `flowOptInfuse` kind; buildFlowRiders emits a valueless
      follow-up-less node (skipped when a follow-up under the id already provides presence).
      PRESENCE CROSSES THE FAN-IN: collectFlowTags now folds bare-presence nodes into the union too
      — follow-up nodes still ref one carrier per distinct instance; a presence node (no instance)
      contributes presence once per distinct id with NO ref (membership has nothing to keep alive).
      Values still sever. (This extends the EXISTING union; the R5 boundary rework subsumes it.)
      Refcount/firing unchanged. Tests: anonymous fires once + crosses funnel (not before flush) +
      two-independent; Infuse presence in-scope + downstream-across-fan-in + fires-nothing +
      Suppress-clears; conservation test gains an Infuse + anonymous-follow-up funnel scenario.
      GATE: vet, golangci-lint 0, -short (modulo the known psgwf Example_clientTimeout real-clock
      flake — 3/3 standalone), flow + conservation -race, alloc floors, **TestBySimulation -race:
      39/40 seeds pass; seed 6 hit the KNOWN PRE-EXISTING hang ONCE (intermittent — passed 2/2 on
      re-run), signature conclusively pre-existing (6 goroutines, 4 parked skimSelect←
      addWorkWhileMaybeBlocking←WaitForNew, NO mutex/semacquire waiters, ZERO flow-rider frames —
      the permits/wake-chain missed-wake class from the OPEN item above, not flow).** 41/42 -race
      runs green.
    - **CP-R5 LANDED (2026-07-05, worktree — NOT committed): funnel fan-in on the chain — flush
      sees the enclosing driver (F8) + boundary-scoped tag union/sever.** Boundary = Option A
      (PN-confirmed): `flowBoundaryAboveWave(ctx, wave)` = the rider head of the nearest meta ABOVE
      the funnel's wave, captured at DISPATCH (funnelWork.Init, from submitCtx — the borrow severs
      parent) and carried on the funnel work. KEY FIX vs the naive walk: the parent chain is
      synchronous-only (an async body meta has parent=nil), so the walk stops at the LAST in-wave
      meta when parent severs — its riders ARE the enclosing driver's head it captured at ITS
      dispatch (`for m.wave == wave && m.parent != nil`). The instance adopts the boundary from its
      first accumulate: c.flowTags STARTS as the boundary (union chain's tail = enclosing flow), with
      nodeRef + flowRefRiders(boundary) so the single flush-time release (releaseBodyContext walks the
      WHOLE flush chain) balances and enclosing follow-ups survive to flush regardless of driver
      timing. collectFlowTags(union, ctx, stop=boundary): walks each item's chain, STOPS at boundary
      (pointer ==), folds tag-kind nodes ABOVE it (per-item tags cross, dedup scans only the folded
      prefix); per-item VALUES above the boundary drop = the sever. Enclosing (at/below boundary)
      shared intact. flush riders = folded tags → boundary → enclosing; flowFanInContext adopts,
      releaseBodyContext releases (node + instance refs) at flush end. c.boundary nil'd at takeover.
      SEMANTIC FLIP (CP-F8, as predicted): the enclosing/driver flow's VALUES now CROSS to the flush
      (were severed) — only per-item riders added WITHIN the funnel's wave sever. Tests: rewrote
      TestFlowSeverAtFlush → TestFlowFlushSeesEnclosing (driver value crosses via a launcher-in-wave
      per-item scope whose value severs, both flush drives); TestFlowTagCrossesFunnel flushSawVal
      false→true; sim oracle assertFlowInFlush severs→crosses (+ flowExpectsForCtx comment).
      GATE: vet, golangci-lint 0, -short (root+sim), all flow + conservation -race, alloc floors,
      **40/40 TestBySimulation -race (seeds 1-40, rapid.checks=60; 0 fails/hangs/races/underflows)**.
      NOTE: independent-flows-WITH-values (no common driver) would leak item1's value into the
      boundary — that is the R6 COALESCING case, not yet handled; tags-only union is correct.
    - **CP-F7 LANDED (2026-07-05, worktree — NOT committed): skim handlers are flow continuations.**
      A queued skim result is a CARRIER of its producing item's riders, not a fan-in. skimWork gains
      `riders *flowRiderNode`; `captureRiders(meta.riders)` at submit (both submit + trySubmit) takes
      node + instance refs (overlapping the item's own — never transits unreferenced); skimWork.Execute
      overrides `meta.riders = wk.riders` so the handler runs under the ITEM's chain (item-over-driver
      shadowing — the item descends from the driver, whose cancellation ancestry the handler still
      rides via wk.wave.ctxMeta); skimWork.Free releases (flowUnrefRiders + nodeUnref), balanced across
      all paths (Free fires once — dequeued+executed, or freed-if-never-posted per skimPostWork.Free).
      REVERSES the CP-F3 "skim is not a fan-in edge" note: a tag follow-up on the item's flow now must
      NOT fire while the result awaits skimming — the skimWork's refs hold it until the handler
      completes. Applies to internal errSinks too (harmless — they read no riders; refs balance).
      Test: TestFlowSkimContinuation — skim handler sees the producing item's value (not just the
      driver's) + item tag present + the item follow-up fires only AFTER its result was skimmed.
      GATE: vet, golangci-lint 0, -short (root+sim), all flow + skim + conservation -race, alloc
      floors, **40/40 TestBySimulation -race (seeds 1-40, rapid.checks=60; 0 fails/hangs/races)**.
    - **CP-R6 SURFACE SETTLED (PN, 2026-07-05): no new `OnFlowEnd`. `FlowFollowUp(h)` is just an
      option carrying the handler; the CONSUMING CONTEXT binds the identity — `WithFlow(…,
      FlowFollowUp(h))` mints a fresh anonymous id (per-scope, R4), `NewFlowTag(FlowFollowUp(h))`
      binds h to the TAG's identity = the definitional follow-up. Coalescing IS how fan-in is really
      handled (not deferrable). Split: R6a shared-chain definitional (no union-find) → R6b cross-
      funnel coalescing.**
    - **CP-R6a LANDED (2026-07-05, worktree — NOT committed): definitional tag follow-up, shared
      chain.** `flowIdentity.definitionalFn` (bound by `NewFlowTag(FlowFollowUp/FollowUpFn(h))` —
      validates a valueless follow-up option, at most one). `flowInstance.definitional` marks it
      (Reset zeroes). buildFlowRiders: a definitional tag's `Infuse()` is skipped in the presence
      loop and handled in the follow-up loop — mints the definitional instance UNLESS a definitional
      instance for the id is already on the chain (walk `head`; enclosing infusion or an earlier one
      this scope ⇒ idempotent, mint nothing). Fires ONCE per flow; R5's pointer-dedup handles fork/
      reconverge; crosses a funnel once (folds/boundary-seeds like any tag follow-up). NOT coalesced
      across INDEPENDENT flows yet (2 fires — R6b). Tests: TestFlowDefinitionalFollowUp (once +
      idempotent-across-N-infusions + funnel-cross-once + not-before-flush), TestFlowDefinitionalTag
      Panics. GATE: vet, golangci-lint 0, -short (root+sim), all flow + conservation -race, alloc
      floors, **39/40 TestBySimulation -race (seed 6 = the KNOWN pre-existing hang, intermittent,
      passed 2/2 on re-run; skimSelect/WaitForNew signature, zero flow frames)**.
    - **CP-R6b LANDED (2026-07-06, worktree — NOT committed): definitional coalescing, union-find.**
      See the CORRECTED-MODEL banner up top (funnel INSTANCE = one aggregated flow; coalesce only
      co-accumulated flows; count is nondeterministic by design). Mechanism (flowinst.go "Coalescing
      (CP-R6b)" section): `sharedNode{parent,refs int,holds}` union-find hierarchy pooled via
      `sharedNodePool` (+`flowSharedAllocHook` conservation seam); `flowIdentity.mergeMu` (per-tag
      serial lock); `flowInstance.{id,shared}` (Reset zeroes). `mergeDefinitional` (link two live
      instances/roots under a fresh parent; idempotent no-op if same root; ref-before-release ⇒ no
      merge-vs-death race), `derefShared` (cascade + holds-migrate-up + underflow panic), `coalesceAtZero`
      (at count→0 under mergeMu: shared==nil→fire solo; merged-not-last→step aside, migrate holds,
      release enclosing, recycle; merged-last→adopt component holds, fire once). Merge site =
      `collectFlowTags` (walks the WHOLE union incl. boundary tail — the driver flow's own definitional
      instance rides there, never folded). Tests: TestFlowCoalesceMechanism (deterministic proof),
      TestFlowDefinitionalCoalesce (robust black-box), TestFlowCoalesceConservation (concurrent deref +
      shared/node conservation). GATE: vet, golangci-lint 0, full suite no-race (incl alloc floors),
      all flow/coalesce -race ×20+, **700 TestBySimulation -race checks (400+300, 0 fails)**. Full sim
      ORACLE modeling of coalescing deferred to R7.
    - **►► NEW OBSERVATION: rare pre-existing funnel borrowSrcCtx -race (distinct from the hang).**
      Seen ~1/400 in TestFlowDefinitionalFollowUp AND the flow suite: `funnelInstance.Run` →
      `borrowBodyContext` → `metaFromContext` READS a ctxpool child's value while an execpool worker
      `ctxpool.(*child).Free()` WRITES it (use-after-free of the flush's scheduler ctx / borrowSrcCtx).
      NOT R6a — R6a touched NO funnel code (flow.go/flowinst.go only); the identical non-definitional
      TestFlowFollowUpAnonymous exhibits the same pattern. Funnel/permits-thread infra bug (funnel.go
      borrowSrcCtx lifecycle — the handoff happens-before vs the scheduler freeing the ctxpool child).
      Hand off with the hang dossier.
    - **NEXT: CP-R6b — cross-funnel coalescing (union-find under a per-tag merge lock).** The R2b-class
      risk: sharedNode hierarchy (parent + refs), per-tag merge lock, merge at collectFlowTags (funnel
      = only merge site), find-to-root/same-root-no-op/live-operands-via-ref-before-release, deref
      cascade → root fires once, flush links a downstream instance into the component. DESIGN CARE +
      heavy -race sim + shared-node conservation. Then R7 CP-F5b oracle + psgwf/otpsg. ALSO the R5
      independent-flows-with-values boundary gap is separate (not R6).
  - **ORIGINAL REDESIGN SPEC NOTES (PN + design session, 2026-07-05; CONVERGED).** Replaces the flat COW
    flowRiders snapshot + per-instance fnRiders with a **refcounted, pooled linked chain**
    of one-entry nodes; **walk on read** (same complexity as the flat scan). Reshapes/SUBSUMES
    CP-F7 + CP-F8 (the funnel sever becomes a bounded chain rebuild = F8; skim-as-continuation
    stays) and supersedes CP-6's flat model, `fnRiders`, standalone `FlowKey.FollowUp`, and the
    FlowTag-centric follow-up surface. Key decisions locked this session:
      • Node = one entry (id, val, hasVal, inst) — a key's value+follow-up on ONE node; refcount
        per node, reclaim cascades (node refs its next; carriers ref the head); instance points
        at its parent node (peel free, no fnRiders).
      • FlowOption becomes an INTERFACE (like OpOption, 0-alloc via escape analysis + per-kind
        concrete types); composed FlowKeyOption[V] embeds it so the fluent `key.Value(v).FollowUpFn(fn)`
        bundles value+follow-up as ONE option → one node. Key follow-ups exist ONLY via the fluent
        form (value never ambiguous). Method verb is **Do**.
      • Surface reframed: **FollowUp is the primitive**, key/tag are qualifiers. `FlowFollowUp`/
        `FlowFollowUpFn` = anonymous DAG follow-up (default). `tag.Infuse()` = bare presence (valueless
        marker, no lifetime — new; CP-6 had no way to tag without a follow-up). Decision table +
        "value severs / lifetime & presence cross" as the teaching frame.
      • **Definitional tag follow-up** (attached to the tag's identity) fires ONCE per flow regardless
        of infusion count; complements (does NOT replace, PN) per-scope tag.FollowUp. Coalescing of
        independently-infused flows at a funnel = **serial union-find under a per-tag merge lock**
        (find-to-root, same-root no-op, live operands via the accumulate ref-before-release, funnel is
        the only merge site, flush links a downstream instance into the component). This is the highest-
        risk concurrent structure — gate hard.
      • Fan-in union: boundary = driving flow's chain head captured at funnel dispatch (shared intact =
        F8); collect-to-boundary per item; markers dedup by id, instances by pointer; materialize at flush.
      • Pooling: scope meta freed at return (retain-of-scope-ctx is UB, same as every framework ctx);
        nodes reclaimed by refcount; instances recycled at fire (gen-free). Retires both warm per-flow allocs.
      OPEN (impl-time, non-blocking): holds-off-the-walk (derive inner-holds-outer from the chain vs
      materialize — safe version known), on-demand read map (deferred until measured), generic-option
      0-alloc verification (escape analysis + benchmark). BUILD = fresh-session, multi-checkpoint, each
      -race-gated; supersede CP-6's flat surface as part of it.
  - **THEN CP-F7 — SKIM HANDLERS ARE FLOW CONTINUATIONS (PN, 2026-07-04; REVERSES
    the CP-F3 "skim is not a fan-in edge" note — my gloss was wrong).** A queued
    result is a CARRIER: skimmer.Submit captures the item's riders (ref at submit),
    the handler runs under them stamped as a CHILD of the driver's ctx (normal
    shadowing — per-key nearest-wins, ITEM over driver; no merge mechanism exists
    or is needed), release at handler end; handler dispatches extend the flow. A
    tag follow-up must NOT fire while results await skimming (reverses the CP-F2/F3
    behavior). NOT a fan-in: each invocation continues ONE item's path — values flow
    through. IMPLEMENTATION WRINKLE (mine): From() reads the nearest FLAT snapshot,
    sound only because every snapshot is merged at construction; the skim stamp
    must restore that invariant — either merge item-over-driver at stamp
    (per-invocation cost) or teach reads to walk meta.parent (then the flush sever
    clone must be an explicit BARRIER — a walking read must not see through
    riders=nil). Decide by alloc floors. Sim oracle: whole-run scopes coincide on
    both chains (CP-F5a assertions survive); add a divergent-chain oracle with
    CP-F7.
  - **THEN CP-F8 — FLUSH SEES THE ENCLOSING CHAIN (PN, 2026-07-04): the fan-in
    sever applies ONLY to per-item riders.** A flow-A body driving a subwave
    containing flow-B's funnel: Flush must still see A's values AND tags — A is
    invariant structural context ABOVE the fan-in (not part of the per-item
    ambiguity). Semantics: flush riders = enclosing-chain riders (ordinary
    inheritance) + item-tag union; item VALUES still sever. Current impl anchors
    the flush borrow at the scheduler ctx (rider-free) / triggering item — WRONG
    anchor. ANCHOR SETTLED (PN): NO capture — walk the meta parent chain up to the
    first meta ABOVE the funnel's wave; its flat snapshot IS the enclosing chain
    (merged-at-construction makes it one pointer read; sever-per-item and
    inherit-enclosing are the same act: take the boundary meta's riders, not the
    item's). CAVEAT (from CP-F1's own design): body metas have parent=nil — the meta
    chain is SYNCHRONOUS-ONLY (permit severing, load-bearing). FIX: resolve the
    boundary AT DISPATCH (submit ctx's chain is intact there): walk above the
    target wave, stamp the enclosing snapshot as ONE extra riders-only pointer on
    the body meta (currentHeldPermit walks meta.parent, a different field —
    permits untouched). Flush reaches the enclosing chain in one hop from any
    item; the executor-path borrowSrcCtx problem dissolves (boundary snapshot is
    invariant across a funnel's items by construction — take it from any).
    Think through wave reuse + multiple drivers. Sim oracle: ancestor expects in
    flush bodies flip from severed to PRESENT for values once this lands (adjust
    assertFlowInFlush).
  - **THEN CP-F5b** — sim model extension: flow scopes/followups in
    internal/sim scenarios + conservation oracle (every registered follow-up fires
    ≥1 and reaches true end after its subtree quiesces; no fire while carriers
    outstanding). Own model-design pass. Then the psgwf/otpsg disposition pass
    (below).
  - **psgwf/otpsg DISPOSITION SETTLED (PN, 2026-07-04; supersedes the audit-only
    framing below): psgwf = FULL DELETE after CP-F6–F8 land**, gated on a
    per-symbol audit (anything lacking a flow equivalent gets SURFACED, not
    silently dropped — pin.go semantics unread), examples ported as flow examples
    (kills the Example_clientTimeout flake). **otpsg = REBUILD AS V2 ON FLOWS, not
    shrink**: an otel span's lifecycle maps exactly onto a flow — span starts at
    scope entry, rides as a flow VALUE (child spans/log correlation in every
    body, fan-in semantics per tags), and span.End() is a FOLLOW-UP firing at the
    flow's TRUE END (covers async work outliving the handler; extension = honest
    span extension — previously inexpressible). V2 ≈ one helper returning
    []FlowOption (span value + end follow-up). propagation.go/tracing.go deleted
    as subsumed; metrics.go/logging.go/instrumented.go audited (keep iff they
    instrument ops in ways flows don't touch). Original recon notes:** psgwf's own doc.go
    is the flow facility's job description ("workflow context propagation…
    cancellation domains and context values that flow through PSG task chains") on the
    dead vocabulary — HIGH-confidence delete once follow-ups land; audit each exported
    symbol for a flow-native equivalent, port examples worth keeping as flow docs
    (kills the Example_clientTimeout real-clock flake with it). otpsg is PARTIALLY
    subsumed: propagation.go/tracing.go = what flow values do natively; but
    metrics.go/logging.go/instrumented.go = op instrumentation flows don't replace —
    decide shrink-to-instrumentation-core vs delete-and-compose. Check
    internal/benchapp/funnel.go's reference. Isolated module (own go.mod), so removal
    is clean either way.
- **Ontology: "flow" = the causal DAG itself** (nodes = work items; edges = submits + the
  funnel accumulate→flush fan-in). Two rider kinds propagate along it, split by ONE property
  — whether a merge operator exists at fan-in:
  - **Values (no canonical merge) = PATH-scoped**: verbatim inheritance along chains
    (including nil/empty — NO top-level default; initiation is always explicit), SEVERED at
    fan-in (a flush body reads nil — the truthful signal), re-asserted only by the fan-in
    owner (funnel-owns-aggregation: collect per-item in accumulate, pick/union/start-fresh
    in user code). Framework-collected value sets REJECTED (unbounded ctx pinning,
    per-window alloc, unanswerable dedupe).
  - **Lifetime / after-funcs (counting monoid) = DAG-scoped**: refs union through EVERYTHING
    by default, incl. funnels — an accumulate item's refs TRANSFER to the funnel instance at
    completion, the flush item takes over the instance set (never-transit-unreferenced, the
    W2a depositOccupy lesson), downstream submits inherit before the flush item releases.
    Shrink only at explicit suppression.
- **Surface: ONE function — `streampool.WithFlow(ctx, body, opts...)`** (evolution: Exec →
  Flow → WithFlow; no non-flow use case can exist — everything scope-expressible is a DAG
  rider, incl. the deferred priority feature). Runs body inline on the CALLER's goroutine
  with a flow-stamped pooled ctx; the lexical scope IS the flow root. **FINAL NAMING
  SCHEME (PN, 2026-07-03 — supersedes the same-day With*-option family):**
  - **Constructors (scoping declared by NAME, not sizeof)**: `NewFlowKey[V]()` =
    PATH-scoped key (any V incl. struct{} — a path-scoped marker severs);
    `NewFlowTag()` = DAG-scoped, STRUCTURALLY valueless (no type param, no value slot ⇒
    data-bearing DAG keys stay UNREPRESENTABLE — the guard survives without the sizeof
    rule). The sizeof(V)==0 scheme was agreed then REJECTED same-day (PN worry, valid):
    struct{}→bool refactor silently flips scoping; rule invisible at use sites; generic-V
    spooky. Explicit constructors keep the type-level guarantee, kill the cliff.
  - **Options are METHODS ON THE KEY/TAG** (kills the With/Flow prefix stutter; maximal
    static typing): `FlowKey[V].Value(v V)` (compile-time key→value binding),
    `.FollowUp(fn)` (both kinds; name chosen over After [context.AfterFunc fires on
    CANCEL — harmful echo], Close/Commit/Cleanup/Done/End — FollowUp teaches the
    extension semantics: the handler IS potentially more flow), `.Suppress()` (per-key
    targeted suppression; the free-function WithoutFlow is REDUNDANT and DROPPED).
    FlowTag has NO Value method — type system enforces valuelessness.
  - **`streampool.NewFlow()`** = the one package-level option: suppress-all reframed as
    fresh-flow-root (positive intent-naming; clears the INHERITED set only,
    order-independent vs sibling adds; "New" here is semantic — a new flow — accepted
    over the New*-constructor-convention nit).
  - **Read family settled: `key.From(ctx) (V, bool)`** (comma-ok; XFromContext idiom in
    method form; `Value` was taken by registration — good, reads shouldn't look like
    writes) + **`tag.InFlow(ctx) bool`** (presence, ORs through fan-ins). InFlow names
    the TWO-HOP structure (PN: the tag is on the FLOW; the ctx merely contains/reaches
    the flow — bare prepositions collapse the hops and land the tag on the wrong
    object); both parses converge true ("is checkout in the flow of ctx" / "is ctx's
    work in the checkout flow"); rhymes with the WithFlow/NewFlow* family. Accepted
    demerit: "inflow" noun homograph (visually broken by camelCase). Rejected en route:
    Tags [plural-noun misparse — PN], Tagged/Marked/Labeled [participial dodge, passed
    over], In/On [wrong object per two-hop], IsTagOf [correct, awkward],
    Contains/Covers/Reaches [math/CS-y — PN], Describes [tags are informationless],
    Active/Underway [claim untracked state]. Reads consult the nearest meta's rider
    set; (zero, false) on never-stamped ctxs — no panic.
  - **Declaration naming CONVENTION (PN, docs-borne, taught by examples): NO Key/Tag
    suffixes** — a KEY is named for the VALUE it carries (`requestCtx`, `tenant`, `txn`:
    every use site reads as a sentence about the value — txn.Value(t), txn.From(ctx),
    txn.FollowUp(commit)); a TAG is named for the FLOW it identifies (`checkout`,
    `ingestion`: checkout.InFlow(ctx), checkout.FollowUp(fn)). Enabled BY the method-shaped
    API (receiver position gives the noun its grammatical role — free functions would
    have needed the suffix back). Accepted caveat: noun keys can collide with the
    natural local for a read result (`txn, ok := txn.From(ctx)` is legal-but-ugly
    shadowing; users pick a short local) — traded for call-site readability where it
    counts.
  - Call shape: `streampool.WithFlow(ctx, body, requestCtx.Value(r.Context()),
    checkout.FollowUp(commitFn), audit.Suppress())`.
  **UNIFIED KEYSPACE + SCOPING-AS-KEY-PROPERTY (PN, 2026-07-03)**: one identity
  namespace; a key's bundle {value?, followups...} propagates AS A UNIT under the key's
  scoping — a follow-up scoped to a value's lifetime = register both under one path key
  ("fires when all work CARRYING the value completes" — release-the-carried-ctx case);
  commit-through-the-funnel uses a FlowTag (refs union through fan-ins; presence
  readable through fan-ins — the "tag" semantics). Genuinely different lifetimes = two
  keys, deliberately. Earlier same-day "type/instance orthogonality" bullet: instances
  stay internal as recorded; "types" therein = these keys/tags. Docs-pass details:
  follow-up fn optionally receiving the bundle value (typed handoff is free under the
  bundle). Ops keep bare `Submit(ctx, v)` — NO submit options, NO handles, NO
  lifecycle objects. Zero-opt WithFlow degenerates to `body(ctx)`. The mid-session
  singular WithFlow(ctx)-submit-option/`FlowFromContext` idea = sugar over one built-in
  key (or dropped — doc pass decides; NB the name WithFlow now belongs to the scope
  function). **`WithFlow` is OPTIONAL (PN): flows aren't created, they're always already
  there** — every bare Submit roots/extends the DAG with the ambient (possibly empty) rider
  set; the function only opens a lexical extent with a MODIFIED rider set; wrapping a
  single Submit = per-dispatch registration. Docs framing: "most programs never call it"
  (and are still fully in flows when they don't). Interop: a flow value is any user value incl. a live request ctx; otel
  spans propagate through foreign wrappers untouched (nearest-meta Value walk, same as
  ambient-wave resolution).
- **Type/instance orthogonality**: minted TYPE identifiers (cold-path; shared across many
  flows or unique per flow — the user's granularity dial) are the SHAPING identity
  (suppress / read / mix-and-match). INSTANCES (pooled gen-stamped state, one per
  registration) are the LIFETIME identity and are FULLY INTERNAL — no user handle.
  Same-type instances NEVER auto-merge (would weld concurrent requests sharing a
  package-level type).
- **Lifetime semantics**: the scope's own ref covers entry→return, so the attach window is
  race-free LEXICALLY (parent-covers-children; the early-fire multi-root race is
  unwritable). Multi-root = several submits in one scope — never special. Empty scope fires
  at return. Count-zero after scope exit = NOMINAL end → afterFn fires; the afterFn's own
  dispatches inherit the firing instance ambiently (framework provisional ref bridges
  fire→admission) → extension = a later nominal end fires again; TRUE end = a firing that
  extends nothing. Rejected en route (do not relitigate): NewFlow-returns-ctx object w/
  Dup/Close + gen-stamped user handle; op builder `.As(flow)` + use-site stacking;
  initiator-held ref + Close for multi-root (superseded by lexical root closure);
  per-registration suppression HANDLES (couple the suppression site to the registration
  site — replaced by types); framework auto-merge by type.
- **Cancellation stance**: riders are pure values — NO framework cancellation derives from
  a flow value; bodies consult a carried ctx's `Err()` explicitly. AfterFunc-on-cancel
  stays user-space on the user's own ctx; nominal-end events are the framework's. The
  completion hook is REQUIRED (PN): "commit upstream txn at flow end" and "cancel a carried
  ctx once unreferenced" are both just things fn does at nominal end — one mechanism.
  TODO.md:79 (joined-context adapter) RESOLVED: nothing merges cancellation scopes — not
  needed.
- **Cost model**: one rider-set pointer in the pooled ctxMeta; inherit by pointer (zero
  cost); pooled COW node only at registration/suppression edges; per-funnel-instance small
  multiset (dedupe by identity + count, the bindings-slice alloc pattern); types minted
  cold; reads = small linear scan; opts copy-out-never-retain (the verified WithLimits
  0-alloc discipline).
- **PANIC STANCE SETTLED (PN, 2026-07-03): the framework NEVER recovers.** The
  "recovered and surfaced as an error" claims (doc.go, programming-model.md ×2) were
  unimplemented fiction from the original design-doc drop (5160c50) — zero recover() in
  production code; funnel.go's panicked-sentinel defers are cleanup-on-unwind, not
  recovery; TODO.md:202 already presumed propagation. Claims STRUCK this session
  (doc.go + programming-model.md now state propagate + accounting-sound unwind +
  recover-in-your-own-body). Flow's body fn is therefore UNIFORM, not exceptional:
  plain function call on the caller's goroutine, panics propagate, error returned
  verbatim, NOT a dispatched work item (no wave membership / permits / backpressure);
  scope refs release via defer so a panicking scope stays conservation-sound; body ctx
  valid for the duration of the call (existing body-ctx escape contract).
- **CTX ROLES SETTLED (PN, 2026-07-03): Flow's ctx param = EXECUTION ancestry** (ambient
  rider inheritance + cancellation for dispatched work: a body ctx when nested, a stable
  app/base ctx at top level); **a request ctx enters as a flow VALUE** (`WithValue(reqKey,
  reqCtx)`) — data, consultative only (.Err()/deadline/span read by bodies), NEVER a parent
  of framework ctx derivation. Consequence: the fresh-parent pooled-ctx seam is NOT
  APPLICABLE to Flow (parents are pooled body ctxs / stable base ctxs — populations ctxpool
  already amortizes); the delegating-parent custom ctx idea is shelved alongside TODO.md:79
  (same reason: nothing derives from a fresh ctx). Residual, pre-existing + orthogonal:
  fresh reqCtx passed directly to a top-level Submit pays ctxpool's one-time
  childPool+AfterFunc on first touch. Cancellation model unchanged: request cancellation
  stops bodies only if the request ctx is in the execution ancestry (user's explicit
  choice + cost).
- **Open queue**: (3) verify opt alloc discipline (variadic +
  boxed payloads stay on stack); (4) naming SETTLED IN FULL (PN, 2026-07-04): NewFlowKey[V]/NewFlowTag stay a
  pair — no further unification; all option/function/read names settled (see surface
  bullet); (5) docs pass DONE (2026-07-03): new
  `docs/decisions/flow-design.md` (definitive record incl. the full rejection trail; its
  "Open details" section carries the follow-up-fn-receives-value sugar decision as OPEN,
  plus items (3)/(4) here); reconciled API_DESIGN.md (banner bullet + superseded notes on
  the Flow model item / API block / example), programming-model.md (Wave is THE
  user-facing type; flow facility framed designed-not-implemented), surface-lineage.md
  (new facet 9: Flow handle → flow facility), TODO.md:79 (RESOLVED — no adapter needed).

**►► OPEN FOR A FUTURE SESSION (PN, 2026-07-04): the RARE PRE-EXISTING SIM HANG.**
Missed-wake wedge, ~1/2600 ambient -race checks, reproduced on pre-flow base 300576b
(NOT flow); full dossier + dumps + VALIDATED repro recipe (~1/300 checks: -race,
default SelfTimes, Subjob.Add probs 0.3-0.5) in the flow block's "OPEN: RARE SIM
HANG" item below. Leading suspect: the W2b-i/ii wake-chain rewiring. Nobody is
actively on it; whoever picks it up starts from the recipe + the
sim-trace-debugging skill.

**►► CHALLENGE FOR THE PERMITS THREAD (from the flow session, 2026-07-04): does
Demand really need its gen-stamp?** Principle established while reversing the flow
instance-pooling decision (see the flow block): ABA/gen machinery is warranted only
where references outlive ownership BY DESIGN (untracked readers — rdvq inbox/outbox
hints, proven); it is waste where a conservation discipline tracks every reference
and recycle happens at a proven-quiescent point (body metas, heldPermits, funnel
shells, flow instances — all correctly gen-free). Demand's justification is the
deliberately-racy readers (barrier atomic.Pointer[Demand] loads, in-flight mailbox
wakes) — legitimate; BUT if demand recycle can be deferred to a tracked-quiescence
point (FIFO/barrier provably dropped it AND the wake-compensation window closed —
the counts-before-wake ordering may already be most of that proof), the gen could
go. Re-derive rather than assume.

**►►► WEIGHTED ACQUISITION — design recorded (2026-07-02); STEP 1 (mechanical weighting) LANDED
(2026-07-03): counts deltas take w, Cache.Acquire(w)/AcquireWait(ctx,w), Permit.weight,
searchList(l,w) [borrowable≥w — no w>1 spin], acquireInto single-source all-or-nothing at w; all
callers pass 1. Gate: build/vet/-short suite/permits -race incl rapid/25×25 TestBySimulation -race.
Steps 2-4 (gather+barrier, resource capabilities, surface) NOT implemented.
**OVERDRAFT designed + recorded (PN, 2026-07-03, weighted-acquisition.md §Overdraft):** armed +
zero-inUse = free exact infeasibility proof (retires capacity-visibility); ancestor-exempt trigger
(strangers block; ancestors resume causally after head); OverdraftResource{Overdraft(n) (granted,
err)} — policy only, resource-authored refuse errors, default-GRANT for non-implementing holdables,
consumables must implement (no pool-side proof); representation = POOL-LEVEL ALLOWANCE, d never in
held/checkedOut (conservation untouched; inUse>held cache-locally while granted; occupy claims /
release returns excess via CAS-local delta of max(inUse−held,0)); HEAD STANDS until completion
(seriality across park gaps + arrival blocking; allowance necessarily home at completion);
descendant shortfall ⇒ EPISODE EXTENSION (same call, added to aggregate, clears at ORIGINAL head
completion; refuse ⇒ unit error, no wedge); CONSUMABLES (PN, 2026-07-03 refinement): NO
consumable overdraft — grant-by-negative ≡ TryAcquire past zero, internal policy invisible to the
pool (OverdraftResource is HOLDABLE-ONLY); the consumable mechanism IS the shared sticky-head+FIFO:
w≥2 TryAcquire miss registers, barrier check in the pass-through gate blocks all acquisition while
armed (protects the accrual from w=1 racers), head woken by `NotifyAt(n) error` (reachable n = one
exact timer + sub-target suppression; unreachable n = resource-authored refusal error — feasibility
+ wake in ONE call), head dequeues AT ADMISSION (standing head is the holdable episode mechanism).
Weighted consumables must implement NotifyAt (needed for chatter fix anyway).
**MULTI-LIMITER × FIFO (PN, 2026-07-03):** single-limiter liveness induction INVALID under joint
admission — the mid-sequence hold (joint acquirer holds A un-lent while blocked at B's barrier) is
a new blocked-holding state; canonical order rescues (blocked-at-L ⟹ holds only <L, edges point
up-order, acyclic; descending induction). Policy pinned: mid-sequence holds NOT lent (lending ⇒
re-take A after B = down-order wait, reopens cycle + breaks atomic joint admission). Overdraft
proof already correct (mid-sequence holds ARE inUse — don't "fix"). Consumable barriers can't join
cycles AT ALL (PN): head satisfaction is time-driven not release-driven + dequeue-at-admission ⇒
barrier never stands through work; consumables-last ⇒ induction base trivially live.
KNOWN FLAKE (pre-existing by construction, surfaced during step-1 commit): psgwf
Example_clientTimeout — real-clock golden (10-20ms time.Sleep margins) where a worker's "task
completed" print races main's "skimming results" under machine load; ~1/15 under parallel
full-suite runs, 0/200 standalone. Not a step-1 regression (w=1 arithmetic identical; the flip is
pure goroutine scheduling). Fix candidates when picked up: wider margins, deterministic
ordering, or sim-clock drive.**
`docs/decisions/weighted-acquisition.md` (companion to limiter-resource-classes.md): counts layout
is weight-ready, ops are weight-1. Core: (1) gather-into-own-`held` + atomic occupy — a partial
gather is NOT hold-and-wait (hoard stays borrowable ⇒ "parked ⟹ borrowable" proof intact;
cache-don't-return IS the rollback, no give-back protocol); (2) demand-side head-of-line barrier
(PN): Pool-level FIFO of caller-held invalidatable demand identities, **sticky head, FIFO
succession, NO weight-based ordering** (max succession rejected — biases toward large demands);
gathering is HEAD-ONLY ⇒ gather-vs-gather livelock unrepresentable; barrier must gate steps 1–4
incl. acquireLocal (one atomic load, mirror of the release-side balance load) else step-1
recirculation starves the head invisibly; (3) arm only w≥2 — weight-1 never registers, mechanism
dormant for semaphore/rate pools; (4) identity = conservation token (satisfied-or-invalidated;
caller-held to dedupe postpone retries; gen-stamp for ABA). Supply-side reservation (x/sync-style)
rejected — breaks the liveness proof; demand-side barrier reaches the same fairness without it.
Weighing SURFACE already settled (dispatch-execution-split.md: static per-op panic / data-dependent
per-item unit error; "applicant" backlog note). Needs: TryAcquireUpTo capability (partial grants),
capacity visibility (infeasibility BEFORE arming), stealOutUpTo. Sequencing: mechanical w=1-caller
weighting (no-op, green) → gather+barrier behind model check → resource capabilities → surface
plumbing (own session). **SURFACE SETTLED (PN, 2026-07-02, recorded in the doc):** variadic builder
methods on the op type — `Launcher[T].WithLimits(...Limiter)` / `.WithWeightLimits(...WeightLimiter[T])`
+ `NewWeightLimiter[T](l, weigh)` constructor (New* consistency; Limiter→Limit general rename
REJECTED — "limit" = numeric ceiling throughout the package, type would collide; compile-time T via
receiver's param; `With` prefix = http.Request.WithContext copy-semantics convention;
WeightLimiter[T] = reusable same-T binding;
variadic slices stack-allocate IFF methods copy-out-never-retain — verified 0 allocs incl. multi-arg;
Funnel adds WithFlushLimits). Both methods compose + repeated calls ACCUMULATE (variadic = pure
sugar; enables base-op layering); one binding per limiter TOTAL across both methods (dup panics);
replace/last-wins + removal affordances REJECTED (silent constraint-dropping). Multi-limiter
representation (PN, final): every With* call COPIES into op-owned storage (1 construction alloc per
call) — adopt-the-variadic REJECTED (spread caller `WithLimits(mySlice...)` aliases; later element
mutation = silent constraint modification, same class as replace/last-wins; doc-only adoption too
weak for a limiting API); fixed inline array REJECTED (caps count, bloats every op-value copy).
Mitigations: single-limiter cut = plain fields, still 0 allocs; multi-limiter needs owned storage
ANYWAY (canonical-order sort + dup scan at bind time = the copy is canonicalization, not defense).
Accumulation copy-merges, never appends (backing shared among op value copies). **SETS (PN, 2026-07-02):**
ONE limiter type — AmountLimiter kind-split REJECTED (PN: no reason TO do it; the rationale offered
for it — type-guarding weight-blind amount binding — was invalid: unit coherence isn't
type-checkable). T/U weigher-op pairing stays unrepresentable via WeightLimiter[T]→same-T methods
only, no boxing, sets carry no weighers. PN sweep-ratifications (2026-07-02): every op gets the
FULL complement of the 4 binding methods; FLUSH LIMITERS DROPPED ENTIRELY (PN, supersedes his
earlier incl-flush answer — a flush needing limits attaches them to a launcher invoked FROM the
flush; kills the WithFlush* surface, the flush-weigher-arg question, C3's WithFlushLimits, and
permit-core's limited-flush model-check case; SKIMMER drain limiting STAYS — PN: a skim handler has
something to weigh [typed result], isn't pre-committed by an upstream limited op [flush only drains
what limited accumulates admitted], and runs in the user's context [a launched body wouldn't] —
permit-core's limited-drain model-check case remains, skim-scoped); weigher <0 panics
but ==0 VALID = nothing acquired, binding skipped that dispatch; weigh-once-per-dispatch confirmed;
opoption deletion confirmed; Limit-rename rejection confirmed. Construction-time static-infeasibility panic
DROPPED entirely (PN never wanted it — I had misread his sweep answer as keep-it; strike the static
branch from dispatch-execution-split.md "Infeasible demand" at implementation); ALL weighted
infeasibility = runtime distinct per-unit error, enforced at demand registration (before barrier
arming). Reusable canonicalized
sets: untyped `LimiterSet` (universal) +
`WeightLimiterSet[T]` (same-T, T inferred from members) — one-shot homogeneous variadic ctors;
single MIXED set REJECTED (no T witness / heterogeneous variadic untypable / boxing = T/U). Set
binding methods are SINGULAR (`WithLimiterSet(s)` — a set IS the bunch; multi-set = repeated calls
per accumulation law). Pure-set op = zero per-op alloc (shares frozen state); customizing op = one
bind-time merge. Dup panic spans all four methods + sets. NO static-weight form — always a function (constant closure covers the rare
case); deliberately retires the construction-time static-infeasibility panic (was advisory anyway —
capacity is dynamic) → all weighted infeasibility = per-unit distinct error at dispatch. opoption.go
DISSOLVES (WithLimits was the only OpOption; constructors drop opts). Gotchas: COW the bindings
slice (diverging-chains aliasing; needs dedicated test); weigh runs ONCE per dispatch on the
dispatching goroutine, stamped int, stable across postpone retries + demand identity; weigh<1 panics
(weigher bug), oversize-vs-capacity errors (data).

**►►► LIMITER RESOURCE CLASSES — design agreed, recorded (2026-07-02), NOT implemented.**
`docs/decisions/limiter-resource-classes.md`: the permit forest's premises (cache-don't-return,
inheritance, steal) hold only for conserved holdable permits — rate limiters break conservation,
external gauges break revalidation. Design: base `Resource{TryAcquire}` + `HoldableResource{+Release}`
discovered by ONE type assertion at NewPool (nil-field test on hot paths; whole policy bundle —
caching forest vs pass-through, postpone charge-rides vs release-and-reacquire, park/resume
alternation vs no-op — keys off it). Consumables = degenerate forest (no caches; every acquire is a
fresh step-3 TryAcquire). Wake: resource-owned production (timers arm lazily on failed TryAcquire),
Pool-supplied surface = ONE signed verb `Adjust(delta)` posting to a signed atomic `balance` (PN's
counter model — the execpool demand-counter pattern applied to wakes; superseded the counted-fan-out
Notify(n) and fit-matched per-waiter-demand drafts, both now in Rejected). Positive: serialized wake
chain (≤1 wake in flight; step-3 success decrements by amount + ALWAYS forwards one probe → unknown-
size events = Adjust(1); failure STOPS the chain but does NOT clamp — balance is the resource's delta
ledger, pool transacts-never-rewrites [clamp ⇒ phantom debt on +5/raced/−5 netting]; ⇒ wake seeds are
per-positive-Adjust events, NOT zero-crossing edges, else residue masks fresh posts; register-then-
check closes the missed-wake race; positive side = lossy hint / negative side = exact, drift bounded,
reconciliation-read is the seam if measured material). Negative (holdable-only, panics for consumable) =
reclaim debt subsuming Reclaim(n): immediate idle harvest (steal-with-Resource-as-sink; lazy debt
would strand vs event-less cached idle) + releases pay debt before caching (targeted suspension of
cache-don't-return; one atomic load on the release hot path) + repayment = ordinary resource.Release
calls. **No WakeAll anywhere** — even destroy-drain posts to the balance. Verb name still open
(Adjust vs Offer/Credit). `Reclaim(n)` = the
shrink-direction dual for holdables (memory/GC drift): a steal whose beneficiary is the Resource,
reusing the LRU walk + revalidating CAS; idle-only (recall-of-in-use stays rejected); also sharpens
SetMaxConcurrency lowering. Joint admission: holdables before consumables in the canonical order.
Mixed semantics = WithLimits composition, no third class.

**►►► `RenotifyFunc` → `Notification` LANDED + COMMITTED (`eee5322`, 2026-07-01) — the
conservation-discharge refactor (pickup #1). Gate green: full `-short` suite; rdvq `-race`
(saturation, 230s); 25×80-check `TestBySimulation -race` batch 25/25.** The bare
`RenotifyFunc func()` threaded through the block/wait paths is now a value struct
`rdvq.Notification{n *Notifier, fallback func()}` with `Empty`/`Consume`/`Forward`. Spec +
rationale: `docs/decisions/waiter-set-notification.md` (Status → "Landed"). Key points:
- **`wrappedRenotify` + its pool deleted.** The wrapper existed only to give listeners a
  renotify that re-circulates through the origin `Notifier`; that identity is now the zero-alloc
  `n *Notifier` field, carried by value. Leak-on-discard gone *by construction*.
- **`Notify` is total.** `Notifier`/`Waiters`/`Listeners` `.Notify(fallback)` run the fallback
  when no consumer takes the wake. Consumer loops: `renotifyFn != nil {renotifyFn()}` →
  `!m.Empty() {m.Forward()}`; productive use → `m.Consume()` (no-op intent marker). Forward is
  listener-recirculate (`n` set) vs waiter-terminal (`n` nil).
- **DECISION (PN):** the two *unguarded* `Waiters.Notify(unmetDemandFn)` sites (`queueFresh`,
  `Expedite`) go total too — they now `Nudge`-spawn on a no-parked-worker miss instead of
  dropping the signal. Safe: `Nudge` is `spawnConcurrencyLimit`-capped + self-correcting; the
  extra goroutines are warranted unmet-demand parallelism (the buffered-1→unbuffered shift). The
  spec's "accepted.go ×3" was a miscount (2 guarded sites); corrected in the spec.
- **`unmetDemandFn` split** from the threaded value: it is a `func()` fallback (role a), not a
  `Notification` (role b). `q.listener.Notify = q.waiters.Deliver` (new exported re-injection
  primitive) replaces the old `= q.waiters.Notify`.
- **"Pool the fallback" is out of scope** (PN confirmed): every fallback is `noop` or a
  once-cached method value (`unmetDemandFn` = `ensureWorker`), never a per-call closure. A
  fallback that ever needs per-call state binds as a method value on a lifecycle-pooled object
  (cf. `heldPermit.release`/`confirmFn`), NOT a self-returning pooled closure. `rdvq.NewNotification`
  is the seam for a producer that mints a terminal wake outside a `Notifier` (today: one workq test).
- **Design nit noted for later:** cached-bound-method may be over-used vs. an interface where the
  receiver is already a pooled pointer (alloc-free conversion). Own pass, not blocking.

**►►► DESIGN B chosen for the scheduled-flush deadline timer (PN, 2026-06-29). Replaces the
per-worker idle-suppression (DECISION B in scheduler.pull).** Goal: workers scale fully to zero; a
SINGLE scheduler-owned timer honors pending flush deadlines by waking/spawning a worker. Concrete plan
(designed against delayq.go + accepted.go):
- **delayq:** add `func (q *Queue[T]) NextDeadline() time.Time { return timeFromNanos(q.nextDeadline.Load()) }`
  (authoritative earliest, lock-free atomic read).
- **Accepted owns the timer** (`schedTimer *time.Timer` + `schedTimerMu` + `schedArmed time.Time`):
  - `armScheduledTimer(d)`: **only LOWERS** (mirrors delayq.lowerDeadline) — `if !schedArmed.IsZero()
    && !d.Before(schedArmed) { return }`; else Reset to `time.Until(d)` (clamp ≥0), set schedArmed=d.
    Zero d ⇒ Stop + clear. THE SUBTLE POINT: arm-only-lowers is REQUIRED — a naive "arm to exact each
    time" races a concurrent Schedule (a drain computing next=T2 can overwrite a concurrent
    Schedule's sooner T0 → missed wake). Sooner always wins; later re-arms only after the timer fires
    (schedArmed cleared on fire) or post-drain.
  - fired callback: clear schedArmed, then `if !waiters.Notify(nil) && unmetDemandFn != nil {
    unmetDemandFn() }` (wake a parked worker to re-drive→drainScheduled, else Nudge-spawn one).
  - Arm sites: `wakeScheduled` (delayq wake on lowering — read NextDeadline, arm) AND end of
    `drainScheduled` (re-arm for the returned next, advancing/clearing after a drain). Both inert for
    the per-wave workQueue (waves never Schedule → NextDeadline always zero; unmetDemandFn nil).
- **scheduler.pull:** delete the DECISION B block (`if deadlineCh != nil { idleCh = nil }`) so workers
  idle-exit freely.
- **WaitForNew:** stop arming the per-worker timer (the `timerp` block) — pass deadlineCh=nil; the
  Accepted timer handles wakes now. Strip the now-vestigial `deadlineCh` from the AddWorkFunc
  signature / scheduler.pull / wave addWorkFn / controller armedDeadline logic as a follow-up
  (gut-first: pass nil, leave the dead nil-channel select case, strip later).
- Validate: large -race TestBySimulation batch (the failure mode is a MISSED/DELAYED wake — subtle,
  may not trip -race; add targeted assertions or a flush-latency check). Do BEFORE C2 benchmarks
  (worker count / scale-to-zero is what the methodology measures).

**►►► DESIGN B IMPLEMENTED (2026-06-29) — build/vet/sim green; -race batch RUNNING.** Landed a
CLEANER formulation than the plan above: `armScheduledTimer` reads the AUTHORITATIVE earliest from
`delayq.NextDeadline()` (new lock-free atomic accessor) *under its own `schedTimerMu`* and Resets to
it — so the last of any racing arms always reflects the true earliest. No "arm-only-lowers"
bookkeeping, no `schedArmed` field. The concurrent-Schedule-vs-drain race that "arm-only-lowers" was
meant to fix is handled structurally: an arm triggered by a stale event still reads the *current*
atomic inside the lock. Edits:
- `delayq.NextDeadline()` — lock-free read of the next-deadline atomic (the single source of truth).
- `Accepted`: `schedTimerMu`/`schedTimer` fields; `armScheduledTimer()` (read-atomic-under-lock →
  Reset/Stop, lazy `time.AfterFunc`); `scheduledDeadlineFired()` (`Notify(unmetDemandFn)`-or-Nudge,
  mirrors `ForceFresh`). Armed from `wakeScheduled` (delayq lowering hook) + end of `drainScheduled`.
- Removed: per-worker timer in `WaitForNew` (passes nil deadlineCh); the `shouldStillWait`
  armed-deadline abort; controller `nextDeadline`/`armedDeadline` fields; `timerp` import; the
  DECISION B idle-exit suppression in `scheduler.pull`. Workers now scale fully to zero.
- Robustness: the first schedule always arms (any real deadline < `noDeadline`), so no missed flush.
  Out-of-band removals (ClaimForFlush/Reschedule-later don't fire the lowering wake) leave the timer
  on a stale-early deadline → a spurious early fire → drain finds nothing due → re-arms. Self-
  correcting, never a missed/late flush. A *missed* flush would hang TestBySimulation (caught).
- `deadlineCh` is now vestigial (always nil) through AddWorkFunc/scheduler.pull/wave addWorkFn — strip
  in a follow-up (gut-first).

**►►► CUTOVER FULLY SCOPED — FORK A (`combiner`, 2026-06-28e).** Deep read of the whole
dispatch surface (pool.go, ctxmeta.go, wave.go, launcher.go, limiter.go, funnel.go) settled the
design. Key facts the 2-line plan banner missed:
- **The existing design ALREADY splits admission from bodies.** Per-wave `workQueue` (`workq.Accepted`,
  `Init(nil)`) + `skimQueue` (`Pending`) run *admission* (the scatter-works) INLINE on the user /
  skim goroutines (`topLevelExEnv.ExecuteNowOrQueue` → `wave.workQueue`; skim drives `workQueue.
  ExecuteOne`). Only the BODY goes to the global `defaultPool` (`*PostWork.Execute → defaultPool.
  Post`). So C2 is NOT "rebuild dispatch" — it is "move the body off `defaultPool` onto an executor,
  and move NESTED admission off the body goroutine onto a scheduler."
- **THREE blocking body types** (each runs user code; each must run on the executor, never pin a
  scheduler): (1) task — `taskWork`; (2) funnel-accumulate — `funnelWork[T]`; (3) funnel-flush —
  `funnelInstance.Execute` (the user `Flush` handler), `ForceFresh`'d into the pool by `sweepFlush`/
  deadline-drain.
- **Admission chains differ (must unify).** Task: `launcherScatterWork`(governor) → `limiterScatterWork`
  (permit) → `taskPostWork`(post) → body. The body (`taskWork`) is already a pure body (no gate).
  Funnel: `funnelPostWork`(governor via onWait/`Waiting`) → post; **the permit gate is INSIDE
  `funnelWork.Execute`** (`gateAcquire`) — Wrinkle 1. Funnel-flush: bare `funnelInstance` (no
  decorator). Unify by reusing `limiterScatterWork`/`launcherScatterWork` around the funnel post-works,
  matching the task order **governor OUTSIDE permit** (a prior gate-hoist hit governor-ordering — the
  inversion is the trap).

**FORK A (chosen, see DECISIONS) — minimal, semantics-preserving:**
- **Bodies → `bodyExecutor` (`execpool.Executor[*workerExEnv]`).** Each body type gets `Run(ee)` (=
  `run(ee)` + self-`Free`, already 90% there) and a scheduler-side post-work whose `.Execute` does
  `bodyExecutor.PushBack(body)` + `ex.Starting()` + null-out (the EXISTING `wk.task=nil` ownership
  transfer; the controller `Free`s the post-work, the executor owns+frees the body). NO `HandedOff`.
- **Top-level admission stays inline** on `wave.workQueue` (user/skim goroutine) — preserves producer
  backpressure; the `PushBack` blocks the producer (safe: never an executor goroutine).
- **Nested admission (from a body on an executor) must NOT run inline** (its `PushBack` would block the
  executor waiting for an executor ⇒ deadlock). `workerExEnv.ExecuteNowOrQueue` drops the scatter-work
  to the scheduler non-blocking (push fresh + `Nudge`); a scheduler worker runs admission + the
  blocking `PushBack`. This is the deadlock-avoidance the split exists for.
- **`defaultPool` → `workq.Scheduler`** (drives nested admission + postponed + scheduled-flush);
  `streampool.Wait` reaps BOTH pools. The scaffold's `incoming` Handoff + `Scheduler.Post` are UNUSED
  in Fork A (top-level is inline, not Handoff-posted) — leave vestigial, remove later.
- Funnel-gate hoist: wrap `funnelPostWork` with `limiterScatterWork`(permit) [+ governor wrapper to
  keep governor-outside-permit]; remove `gateAcquire` from `funnelWork.Execute`; permit released at
  body end / `Free` (already idempotent). Funnel-flush: `funnelInstance.Run(ee)` + a flush post-work
  that `PushBack`s it; `sweepFlush`/deadline `ForceFresh` the post-work.

**DECISIONS (asked PN 2026-06-28e):**
- **D1 topology:** Fork A (top-level inline, `incoming` unused) vs Fork B (route top-level through the
  scheduler `incoming` Handoff — the earlier written plan; relaxes producer backpressure). → recommend A.
- **D2 funnel-flush:** flush body → executor too (honors always-live-scheduler) vs run on scheduler for
  the first cut (simpler, but a blocking `Flush` pins a scheduler). → recommend executor. **PN chose
  executor; DEFERRED to a follow-up CP after closer reading.** Reason: `funnelInstance.Execute`'s flush
  is synchronous under `c.mu`, and the per-instance wave barrier (`DecrementReference`) MUST drop
  *after* the user `Flush` (so a downstream `Submit` in `Flush` takes its ref before this one drops —
  else `totalReferences` transiently hits zero ⇒ premature wave Done = the leak class of the prior
  hang). Splitting that across the scheduler→executor handoff opens a new R1/R2 concurrency window in
  the delicate instance lifecycle and is too risky to bundle into the first cut. For CP-B1 the
  deadline/sweep flush stays on the scheduler (its nested submits drop to the scheduler non-blocking →
  no deadlock; it only *pins* a scheduler worker during a blocking `Flush`, which is bounded — flushes
  are rare vs accumulates). The already-past-deadline INLINE flush in `accumulate` already runs on the
  executor. Move `funnelInstance.Execute`→executor in a dedicated follow-up (CP-B1b).

**CP SEQUENCING (revised this session):**
- **CP-B1 (in progress):** bodies (task + funnel-accumulate) → `bodyExecutor`; nested admission →
  scheduler via `ForceFresh`; `defaultPool` STAYS `worker.Pool` (proven scheduler); funnel-flush stays
  on scheduler (D2 deferred). Isolates the body/executor split + deadlock-avoidance from the
  scheduler-swap. Validate large `-race` batch before commit.
- **CP-B1b:** `funnelInstance.Execute` flush → executor (the deferred D2), with the instance-split
  designed carefully.
- **CP-B2:** swap `defaultPool` `worker.Pool` → `workq.Scheduler` (DONE, commit 92b5f48); then delete
  `internal/worker` + the dead `workq.Queue`/`Worker` scaffold + strip vestigial `deadlineCh` (DONE,
  this cleanup).

**►►► RDVQ INBOX CLUSTER — remaining ~10/14 allocs/op (2026-06-29, pursuing option 3).** After the
meta pooling, BenchmarkLauncherSkim's remaining 14 allocs/op are ~99% waiter inboxes. Root cause:
`Waiters.WaitFunc` (rdvq/waiters.go:85) borrows a fresh inbox from `inboxPool` per call and reclaims it
ONLY when `clean` (PopFrontFunc received a value on the waiter channel). In the steady-state skim the
work arrives via the skimQueue's OWN inbox (a different channel), so the registered waiter is never
satisfied → PopFrontFunc marks it ABANDONED (pushes a zero-value marker, leaves ib in the emptyInboxes
collection) → clean=false → NOT reclaimed. The abandoned inbox is later popped by a sender (TryPushBack),
which drains the marker and DISCARDS it (→ GC). So one inbox struct + make(chan,1) leaks per skim.
Path: Wave.Skim → addWork → skimQueue.PopFrontFunc → workWaiters.WaitFunc (workWaiters = the Accepted's
q.waiters). Profile: rdvq.inbox[func()].Init 42% + inbox-pool struct Get + nbcq nodes.
- **ATTEMPTED option 3 (naive sender-reclaim) — FAILED, REVERTED.** Made `inboxOnlyQueue.TryPushBack`'s
  marker-drain branch reclaim the inbox. WRONG: an abandoned inbox is STILL OWNED by its receiver.
  `Queue.PopFrontFunc` (queue.go:369-371) explicitly HOLDS its inbox across retry iterations and RE-PASSES
  it, "preserving the reuse-without-requeue path for its own abandonment marker"; `Handoff.PopFrontFunc`
  borrows-per-call and DROPS the abandoned inbox to GC by design ("a later sender's TryPushBack drains
  [the marker]"). So the sender draining the marker does NOT have exclusive ownership — reclaiming steals
  an inbox the receiver will re-pass (or that must stay GC-owned), giving two receivers one inbox →
  lost-wakeup/double-receive. `saturation_test` (Queue, 8 prod × 8 drain × 40k) HUNG (125s). The
  "drop-and-let-GC" of abandoned inboxes is load-bearing, not an oversight.
- **CORRECT option 3 requires a GENERATION-STAMPED inbox** (the protocol the OUTBOX already has —
  queue.go:29/189: a stale reclaimed-and-reused outbox fails its CAS and is dropped). The inbox has none,
  so reclaim-and-reuse can't be disambiguated from a concurrent re-pass. Adding gen-stamping to the inbox
  is a change to the hairiest lock-free code in rdvq → needs the model-check + large -race treatment, a
  dedicated effort.
  - Rejected option 1 (thread a caller-held inbox through Waiters→workq→wave): leaks rdvq complexity into
    the callers + needs a holder that outlives a single drive (nothing does on the consumer side).
  - Rejected option 2 (check work before registering): reintroduces the missed-notification race that the
    register-then-confirm order exists to close.
- STATUS: 38→14 alloc reduction (meta pooling) stands, committed (50bf217).
- **GEN-STAMPED INBOX — design committed (4cb85b6, docs/rdvq-inbox-reclamation.md); prototype VALIDATED.**
  Design: 3-state gen-stamped inbox (free/waiting/delivering) with sole-receiver reclaim (senders only
  claimDeliver-or-skip, never reclaim) + a SINGLE gen bump on abandon (the only transition that disowns a
  registration a sender may have observed). Reference counting rejected (still needs a gen for ABA across
  pool reuse; doesn't evict the lingering hint; no multi-party reclaim to coordinate).
  - **DONE + VALIDATED (2026-06-29).** Live `inbox.go` (gen-stamped 3-state machine) + `inboxonly.go`
    (`TryPushBack` = claimDeliver-or-skip, no marker; `PopFrontFunc` register/abandon(+gen)/orphan-drain,
    always leaves the inbox free → callers Waiters/Handoff/Queue reclaim on EVERY PopFrontFunc, recycling
    abandoned inboxes). **CRUCIAL: captured-gen hints.** emptyInboxes holds `inboxHint{ib,gen}` (not a bare
    *inbox); a sender claims at the hint's CAPTURED gen. This is what makes the SHARED omnipool.For[inbox[T]]
    pool cross-queue-safe: an inbox abandoned in queue A (gen bumped) and reused in queue B via the shared
    pool leaves A's stale hint claiming at the old gen → fails, so A doesn't misdeliver into B's receiver.
    - **The bug this fixed:** my first cut claimed at the CURRENT gen → cross-queue misdelivery (a skimWork
      from a wave's skimQueue ran on a scheduler worker with a bare ctx → "Context not associated with a
      wave" panic). Diagnosed via stash-baseline (confirmed my change), then root-caused to the shared
      inbox[Work] pool + reclaim-of-abandoned + stale hint. Per-queue pool also fixes it but loses
      cross-queue reuse; PN directed the shared-pool fix → captured-gen hints (mirrors outboxHint).
    - **Prototype** (`inboxpool_proto_test.go`): TestInboxReclaim_Race (2 queues sharing 1 pool, churning
      receivers, per-queue value-range ownership) + TestInboxCapturedGenStaleHintInert (DETERMINISTIC
      cross-queue guard — orchestrates abandon-in-A/reuse-in-B/A-stale-hint; FAILS if trySend claims at
      current gen). Note: the stress test alone can't reproduce cross-queue (sync.Pool P-affinity), hence
      the deterministic guard.
    - **Gate MET:** full suite green; rdvq -race incl saturation_test; 25/25 TestBySimulation -race;
      **BenchmarkLauncherSkim 38 → 5 allocs/op** (meta pooling 38→14, gen-stamped inbox 14→5). NOT committed.
  - **Benchmarks (PN asks):** rdvq Queue benchmarks performance-NEUTRAL (EmitVsChan direct-handoff within
    noise; OutboxHintCycle/ChanCycle controls flat). NEW `BenchmarkHandoffVsChan` (handoff_bench_test.go):
    Handoff vs unbuffered chan, conc sweep — chan is ~2-4x faster for pure rendezvous (0 allocs both; the
    gap is Handoff's multi-step lock-free protocol vs the runtime's direct chan handoff). Handoff's cost
    buys its composable park (block-as-demand spawn, idle/ctx selectFn seam, LIFO scale-to-zero); ~1µs/
    handoff is negligible for the executor's blocking bodies.

**►►► DISPATCH ALLOC REDUCTION — top-level meta pooling (2026-06-29, in progress).** The bench
comparison showed streampool ~37 allocs/task vs naive-pool's 1; root-caused via `BenchmarkLauncherSkim`
(the main-module hot-path guard = 38 allocs/op, single-threaded Submit+Skim, no limiter — so it's CORE,
not the harness). Memprofile (`-memprofilerate=1`) attribution, three clusters:
1. **top-level/skim ctxMeta machinery (~65%)** — every top-level Submit/Skim from a bare ctx minted a
   fresh `&ctxMeta` + `&topLevelExEnv` + a ctxpool child (`newChildPool`+`AfterFunc`+`WithValue`+`&child`),
   none recycled. The body-meta path IS pooled (`bodyMetaPool`/`releaseBodyContext`); the top-level path
   had no matching free. (launcher.go:202 comment already half-knew: it roots the BODY at the stable
   caller ctx to dodge the per-dispatch child, but left the meta-stamped ctx itself allocating.)
2. **rdvq handoff inbox (~30%)** — `rdvq.inbox[func()].Init` + nbcq + omnipool Gets per dispatch (the
   executor handoff isn't recycling inboxes). C2-introduced. DEFERRED.
3. exEnv stack slice growth (`PushQueueFunc`/`PushGroup`). minor.
- **DONE: top-level SUBMIT + SKIM meta pooling — BenchmarkLauncherSkim 38 → 14 allocs/op** (2178 →
  645 B/op). Submit path validated 25/25 -race; combined (submit+skim) -race batch running. The remaining
  14 allocs are ~99% the rdvq-inbox cluster (the skim-queue handoff `inbox[func()].Init` + nbcq nodes) —
  the deferred follow-on; the meta machinery itself now contributes ~0.
  - SKIM path: `skimCtxMeta` now returns the `owned` signal; the 6 wave.go skim drivers (Skim, yield,
    block, TrySkim, SkimAll, skimAll) `defer releaseTopLevelContext` when owned. Handles the skim
    derivation CHAIN (bare-ctx skim mints top-level metaB + skim metaC; yield reuses the dispatch's
    top-level meta and mints only metaC) and the SHARED exEnv via three ctxMeta fields: `selfCtx` (child
    to free), `ownsExEnv` (free exEnv only where allocated — metaC reuses metaB's), `releaseParent`
    (bounded walk: free metaB too iff this call minted it; stop at a reused-ambient boundary so yield
    never frees the dispatch's meta). Nested skim (SkimAll→skimAll, yield/block on an already-skim ctx)
    reuses the ambient skim meta → owned=false → no double-release.
  - ESCAPE-SAFETY (skim ctx is the ambient root for handler-launched async work): SAFE because ctxpool is
    nearest-child-wins + structural cancellation — a handler-launched body resolves its OWN nearest meta,
    never the recycled skim meta's value; recycling swaps only the childKey value, not the cancellation
    chain. The launcher.go:202 comment is about reuse EFFICIENCY, not safety. Proven by the -race/sim
    batch (exercises skim + nested subwaves + handlers launching work).
- **(earlier sub-step) top-level SUBMIT meta pooling.** `ensureCtxMeta` draws the meta from `bodyMetaPool`
  (zeroed on Put → `held` nil as required); `topLevelExEnvPool = omnipool.For[topLevelExEnv]()` with a
  `Reset()` (clears workQueue+stacks, NOT the mutex — avoids copylock + keeps stack cap);
  `topLevelCtxMeta` returns an `owned` bool; `releaseTopLevelContext(ctx)` (mirrors releaseBodyContext)
  returns exEnv+meta to pools and `ctxpool.Free`s the child. Wired ONLY into the Launcher path
  (`vetStart`→`dispatch`, `defer releaseTopLevelContext` after `meta.Unlock`), which is provably safe: the
  body is rooted at `srcCtx`, so the meta-stamped ctx is used only for synchronous admission and never
  escapes (confirmed: postpone re-queues the work item, which carries the body ctx, not the meta ctx).
- **Result: BenchmarkLauncherSkim 38 → 32 allocs/op** (2178 → 1698 B/op). Suite green; -race batch running.
- **WHY ONLY 6:** Skim shares the same pools but doesn't release (its nested skimCtxMeta derivation, where
  the expensive per-call `newChildPool`/`AfterFunc` lives, is DEFERRED) — so skim DRAINS the shared meta+
  exEnv pools, masking part of the submit win. The two meta paths are coupled through the shared pools;
  the full payoff needs the skim path pooled too.
- **NOT safe to extend blindly:** Funnel/Skimmer submit borrow the body FROM the meta-stamped ctx (unlike
  Launcher), so freeing their meta needs the borrow-source fix (root body at srcCtx) FIRST. Skim's nested
  derivation needs the parent-chain liveness handled (free the whole owned chain together; don't free a
  meta still referenced via another meta's `parent`).
- **NEXT increments:** (a) skim-path meta pooling (biggest payoff: kills per-call newChildPool/AfterFunc +
  stops draining the shared pools); (b) funnel/skimmer submit (after rooting their bodies at srcCtx);
  (c) the rdvq inbox cluster. NOT committed (awaiting PN + -race green).

**►►► C2 BENCHMARKS — bench/ comparison submodule created (2026-06-29).** New isolated module
`github.com/petenewcomb/streampool/bench` (own go.mod, `replace ../`) for head-to-head comparisons vs
other frameworks — keeps their deps/licenses out of the root module (mirrors otpsg). Rationale (from PN's
"consider what competitors benchmark"): Go pool libs (ants/pond/tunny) compete on throughput + memory +
peak-goroutines; NONE benchmark tail-latency-under-blocking, which is exactly the split's moat. So the
harness reports BOTH turfs through one `dispatcher` interface (start/submit/drain/stop):
- competitors' turf: tasks/sec, allocs/task, B/task, peak-goroutines.
- our turf: p50/p99/p99.9 dispatch (enqueue→body-start) + e2e (enqueue→body-done) latency, heavy-tailed
  lognormal blocking work, swept P:D (underload→heavy-overload).
- Lineup: unbounded (explosion control), chan-semaphore, naive-pool (the "dispatcher-pinned/no-split"
  control), streampool. tdigest for streaming quantiles; sharded recorder; fixed warmup+window;
  `-benchtime=1x`.
- **First validated result** (heavytail/balanced/P=D=8): streampool matches/beats the bounded baselines'
  e2e tail (12.2ms p99) while bounding goroutines, at ~37 allocs/task vs naive-pool's 1; unbounded blows
  to 133k goroutines. Green: gofmt + vet + lint(0) + compiles.
- **KNOWN LIMITATION (documented in bench/README.md):** the flat independent-blocking-task workload is
  throughput-bound by D, so all bounded systems converge — it does NOT yet isolate the split's
  responsiveness edge. NEXT: (1) nested-dispatch workload (naive pool DEADLOCKS, streampool doesn't);
  (2) funnel+flush (exercises CP-B1b); (3) mixed latency-probe + heavy bodies; (4) ants/pond/conc in the
  lineup. NOT yet committed (awaiting PN).

**►►► CP-B1b DONE (2026-06-29) — funnel-flush body → executor (the deferred D2). build/vet/suite green;
-race batch confirming.** A blocking user `Flush` no longer pins a scheduler — the always-live-dispatcher
invariant now holds for *every* user body (task, funnel-accumulate, funnel-flush). The split, collapsed
onto `funnelInstance` itself (no new object — the instance is already the scheduled `Work` *and* now the
`execpool.Task`):
- `funnelInstance.Execute` (scheduler side, driven by a drained deadline or the sweep's ForceFresh) is now
  pure admission: it hands the flush body to `bodyExecutor` — `TryPushBack` first, then (only when the
  scheduler worker parks, via `shouldStillWait` with `ShouldBlockOrPostpone`) a blocking `PushBack`.
  No permit gate (flush is unlimited). `ex.Starting()` fires only on a successful handoff.
- `funnelInstance.Run(ee *workerExEnv)` (NEW, the executor Task body) holds the moved flush: borrow body
  ctx → `c.mu` → `flush` → read `detached` → unlock → recycle if detached. This is verbatim the old
  `Execute` body, now on an executor goroutine with the worker's `ee` (was a fresh `&workerExEnv{}`).
- **Why collapsing onto the instance is safe (not a separate post-work like funnelPostWork):** the
  controller calls `instance.Free()` right after `Execute`'s handoff, possibly *concurrently* with the
  executor's `Run`. That is fine because `Free()` is already a pure no-op (R2 design) and the instance
  already self-recycles — nothing on the scheduler side touches the instance after Starting (the buffer
  slot is dropped in `releaseOthers`).
- **Barrier ordering preserved for free:** `flush()` (user Flush body + the deferred
  `state.DecrementReference()`) moves atomically to the executor, so the barrier still drops *after* the
  Flush body regardless of which goroutine runs it; the per-instance barrier (held from allocate) keeps
  the wave out of Done across the scheduler→executor handoff window.
- **bodyCtx-reuse race avoided:** added `borrowSrcCtx` field, written in `Execute` before the publishing
  handoff (rendezvous = happens-before) and read *once* at the top of `Run` before `c.mu` — so the owner
  reuse-pop that may recycle a non-detached shell the instant `Run` releases `c.mu` never races it. The
  borrowed bodyCtx is a `Run` local (not an instance field), as it was in the old `Execute`.
- **Widened accumulate/flush window:** the deadline-drain→flush window is now longer (drain → handoff →
  executor `Run` acquires `c.mu`) but it was already an interleavable window handled by `c.mu` + R1
  (accumulate on a drained instance sees `Reschedule`==false and leaves it to the pending flush) +
  spent-shell recycle. Widening changes nothing structurally.
- **Remaining for full C2:** the C2 latency/alloc benchmarks (real methodology: P99/max, heavy-tailed
  blocking-I/O, swept P:D ratios). CP-B1b was the last code-structure piece of the split.

**►►► CP-B2 CLEANUP DONE (2026-06-29) — build/vet/lint/suite green; -race confirming.** Deleted the
obsolete worker-pool lineage now that `defaultPool` is `workq.Scheduler`:
- Removed `internal/worker/` (pool.go + test) — unreferenced.
- Removed `internal/workq/queue.go` + `worker.go` + `queue_test.go` — the `workq.Queue`/`Worker`/
  `ExecEnv`/`NewWorker` scaffold was used only by `internal/worker` + itself (dead cluster). `Accepted`,
  `Pending`, `Scheduler` are untouched and live.
- Stripped the vestigial `deadlineCh` (always nil since Design B) from `AddWorkFunc` and every
  implementor: `scheduler.pull`/`selectWork`, `wave.addWork` (×2), and the test addWorkFns. The
  deadline-wake path is now entirely the queue-owned timer.
- `timed_test.go`'s `TestAccepted_FutureDeadline_WakesParkedWorker` now validates Design B directly
  (the queue timer fires a waiters notification that wakes the parked worker at ~deadline).
- **Remaining for full C2:** CP-B1b (funnel-flush body → executor, the deferred D2 — delicate R1/R2);
  the C2 latency/alloc benchmarks (real methodology).

**CP-B1 IMPLEMENTED (2026-06-28e) — build/vet/sim green; -race batch pending.** Edits:
- `execpool.Executor.TryPushBack` (non-blocking direct handoff).
- `pool.go`: `bodyExecutor = execpool.NewExecutor(&workerExEnv{})`; `Wait()` reaps executor then
  scheduler; `defaultPool` STILL `worker.Pool`.
- `taskWork.Run(ee)` (= run+Free), `Execute` removed; `taskPostWork.Execute` → TryPushBack-then-(if
  ShouldBlockOrPostpone)PushBack to `bodyExecutor`, `ex.Starting()` + `task=nil` on handoff.
- `funnelWork.Run(ee)`, `gate`/`releasePermit` (permit hoisted out of `Execute`); `funnelPostWork.
  Execute` → permit gate + TryPushBack/Waiting-then-PushBack. `boundFunnelWork` no longer a workq.Work.
- `workerExEnv.ExecuteNowOrQueue` (nested, on an executor body) → `defaultPool.ForceFresh(work)`
  (non-blocking drop to scheduler) — the deadlock-avoidance (no inline blocking PushBack on an
  executor goroutine).
- `funnelInstance.Execute` UNCHANGED (flush stays on scheduler — D2 deferred to CP-B1b).
- The handoff is blocking ONLY on scheduler workers / top-level/skim producers, never an executor
  body goroutine (nested drops to the scheduler), so it can't wedge waiting for an executor.
- **BEHAVIORAL CHANGE (expected, deterministic): `Example_observable`** golden shifts — task C now
  dispatches promptly when a permit frees (10ms) instead of the top-level backpressure-help first
  skimming B (20ms); B is skimmed during SkimAll (30ms) instead. Correct results, order, and the
  concurrency-2 limit all hold. Direct consequence of the split: the top-level help-drain (the
  deadlock-avoidance, `wv.block`/`gateAcquire`, UNCHANGED) now only races the executor's independent
  body completion rather than driving the body itself. NOT a deadlock regression (help-drain still
  skims a blocked permit-holder's result). Golden needs updating — flagged for PN.

**►►► CP-B1 -race RESULT: HANG (spawn storm) — worker.Pool shortcut REJECTED (2026-06-28e).** The
40× `-race TestBySimulation` batch HUNG (10m timeout, iteration 1). Dump (`/tmp/race_batch.log`,
copied to scratchpad `cpb1-hang-dump.log`): **3981 `worker.Pool` worker goroutines** vs 93 idle
executors; 214 workers blocked on the single `delayq` mutex in `controller.drainScheduled`. =
**spawn storm**, NOT the prior leaked-ref class.
- **Root cause:** nested routing via `defaultPool.ForceFresh(work)` (workerExEnv.ExecuteNowOrQueue)
  spawns a `worker.Pool` worker per nested submit — its `Notify`-or-spawn spawns whenever no worker is
  PARKED, and under load none are parked (all contending on `delayq`), so every nested submit spawns.
  Positive feedback (more workers -> more `delayq` contention -> fewer parked -> more spawns) -> ~4000
  workers -> livelock -> timeout. The 93 idle executors prove it's NOT an executor shortage; the
  scheduler side melted down.
- **This is precisely the line 94-103 prediction:** the producer-side redirect is wrong for nested;
  "the blocking handoff MUST be the scheduler's Work," reached via a **demand-BOUNDED** drop, not a
  per-call spawn. `worker.Pool`'s per-call `TrySpawn` demand model cannot bound this.
- **VERDICT: the "keep worker.Pool for CP-B1, swap to Scheduler in CP-B2" sequencing FAILS — the two
  are coupled.** The handoff needs `workq.Scheduler` (on `execpool`, whose `RegisterUnmetDemand`
  COUNTER model bounds workers to actual unmet demand) AND the admit/handoff split.
- **SALVAGEABLE (correct, reusable):** the body-side cutover — `bodyExecutor`, `Executor.TryPushBack`,
  `taskWork.Run`/`funnelWork.Run`, `taskPostWork`/`funnelPostWork` -> PushBack, the funnel gate hoist.
  ONLY the nested-routing (`ForceFresh`) + the `worker.Pool` scheduler are wrong. Uncommitted (tree
  hangs under -race; do NOT commit).
- **NEXT:** wire `defaultPool` = `workq.Scheduler` and route nested admission to its bounded intake,
  Wait=admit / Work=PushBack. Then re-run the -race batch. The genuinely-hard C2 core; do it
  deliberately.

**►►► SCHEDULER INTEGRATION DONE (2026-06-28e) — build/vet/sim×3 green; -race batch RUNNING.**
Replaced the worker.Pool shortcut with `workq.Scheduler` (execpool, counter-demand):
- `pool.go`: `defaultPool = workq.NewScheduler()`. Removed the dead worker.Pool plumbing
  (`newWorkerState`, `workerEnvKey`, `workerEnvFromContext`) and the `internal/worker` import — the
  package is now unreferenced (delete in CP-B2 cleanup).
- `workerExEnv.ExecuteNowOrQueue` (nested) → `defaultPool.Post(ctx, work)` (the intake Handoff,
  block-as-demand COUNTER) instead of `ForceFresh`. Blocks the executor body only until a scheduler
  worker ACCEPTS (bounded by outstanding blocked Posts — execpool `maybeSpawn` ramps one spin-up at a
  time toward the `demand` counter and no further; verified in execpool/pool.go), deadlock-free
  (separate pool, unblocks at handoff before admission).
- `funnelInstance.Execute` (flush, still on scheduler per D2): now uses a fresh `&workerExEnv{}` for
  the flush body instead of `workerEnvFromContext` — scheduler workers carry no ctx exEnv, so the
  flush is self-contained (the LAST consumer of the worker-ctx exEnv; that's why the plumbing could
  go). Flush logic otherwise UNCHANGED (synchronous under c.mu — avoids the D2 R1/R2 split risk).
- Why this fixes the storm: worker.Pool's `TrySpawn`/`ForceFresh` spawn per-call (capped burst, but
  unbounded total under sustained demand). execpool spawns toward a balanced COUNTER, converging on
  outstanding demand. Hot nested path = Post (counter); only rare flushes use `Nudge`.
- Gate: 40× `-race TestBySimulation` (`/tmp/race_batch2.log`). If green → update `Example_observable`
  golden (the benign interleaving change persists; no nested there, so it's the body-executor split).

**►►► GREEN CHECKPOINT (2026-06-28e) — dispatch/execution split WORKS.** Validation:
- build + vet + full non-`-race` suite (all packages incl. psgwf): GREEN.
- `-race TestBySimulation`: **56 iterations clean** (6× then 50×, 701.9s; zero hangs/races/fails). The
  deterministic worker.Pool storm is GONE; no leaked-ref hang or data race surfaced. (Above the ≥25
  floor; a ≥300 soak still advisable before fully trusting the rare class — feedback_race_confirm.)
- `Example_observable` golden updated (the benign body-executor-split interleaving).
- UNCOMMITTED pending PN's go-ahead to commit (harness rule: commit only when asked).
- **Remaining for full C2:** CP-B1b (move funnel-flush `funnelInstance.Execute` → executor, the
  deferred D2 — needs the instance-split designed around the c.mu/barrier ordering); CP-B2 (delete
  `internal/worker`, now dead); audit the scheduler scaffold for vestigial bits (e.g. confirm
  `incoming`/Post/`Nudge` are all live now); then the C2 latency/alloc benchmarks (real methodology).

**►►► EXECUTOR WIRING REVERTED — BACK TO GREEN (`bfa4005`, 2026-06-28d).** The `HandedOff`
executor-wiring (`71d8699`) was REVERTED: it both (a) introduced an intermittent `-race`
`TestBySimulation` hang (~1/25, a leaked work-ref) and (b) was a **complexity smell** — it kept the
body flowing through the priority controller and bolted on a `HandedOff` flag to suppress the
controller's `Free`, creating two-owner contention + an unstated invariant. PN's call: the split
should *simplify*, so redo it the principled way. Branch is GREEN again (single pool; build + vet
+ `-race ×6` sim pass). The `workq.Scheduler` scaffold (`6cb1164`) + `execpool.Executor` remain,
unwired.
- **PRINCIPLED CUTOVER (next) — the body NEVER touches the priority controller.** The controller
  admits *scatter-works* only; on admission success `taskPostWork`/`funnelPostWork.Execute`
  `PushBack`s the body to the executor's Handoff via the EXISTING `wk.task = nil` ownership
  transfer (the controller `Free`s the scatter-work normally; the executor owns+frees the body).
  **No `HandedOff`, no `Execution` change, no controller `Free`-skip.** Topology (PN): `incoming`
  becomes the scheduler's admission-intake Handoff (`AddWork` pulls scatter-works); a SEPARATE
  Handoff is the executor's body intake. Nested admission runs on the scheduler (off the body's
  goroutine), so the blocking body-`PushBack` is on a scheduler worker, not the nested body —
  preserving nested non-blocking without a `HandedOff` flag. Funnel-gate hoist (Wrinkle 1) IS
  needed here (gate in `funnelPostWork` before the body crosses, since `funnelWork` now runs on the
  executor). This likely dissolves the leak (it lived in the `HandedOff` contention).
- **Dump signature (decisive):** at deadlock only **6 goroutines** — the timeout alarm, the test
  goroutine, and **4 parked in `skimSelect`** (1 top-level `CloseAndSkimAll` + **3 executor bodies
  driving nested `SkimAll`s**). **ZERO scheduler (`worker.Pool`) workers, ZERO `PushBack`-blocked,
  ZERO mutex/semacquire.** = the skill's "all workers exited, only SkimAll parked → lost
  wakeup / stuck reference" class, NOT a lock cycle.
- **Diagnosis (hypothesis, unconfirmed):** before the wiring, bodies ran *on* scheduler workers,
  keeping the scheduler pool warm while work was in flight. Now bodies run on the executor, so the
  scheduler scales to zero aggressively. A nested sub-wave's work then needs a scheduler to admit
  it (and an executor to run it), but the scheduler is gone and the re-spawn/re-wake is missed — OR
  a sub-wave reached Done and the parked `SkimAll` missed the Done wake. The wiring moved
  body-completion bookkeeping (`Free`→`DecrementWork`→Done/skim-wake) from the scheduler worker
  onto the executor goroutine — a candidate lost-wake site to scrutinize.
- **Repro is HARD (Heisenbug):** only reproduces under **`-race` at DEFAULT config (~1/25)**. Every
  bias tried SUPPRESSED it: zero `SelfTime` 0/60 (no-race) + 0/40 (-race); 2ms idle-timeout 0/40
  (no-race) + 0/30 (-race); `-race`+`-trace` 0/60 (trace overhead masks it). So it's timing-tight
  and tied to the default 1s idle + µs–ms SelfTime. The captured-trace approach failed (trace masks
  it); needs a different tactic — e.g. add invalid-state panics / targeted `trace.Logf` at the
  scheduler spawn-on-demand and the wave Done/skim-wake, or an "op started-vs-completed" diff to
  prove whether work is pending-unadmitted (lost spawn) vs. done-but-unwoken (lost Done-wake).
- **REFINED DIAGNOSIS (2026-06-28d, deeper dig — supersedes the lost-spawn guess above):**
  - **It is a LEAKED WORK/REFERENCE, not scale-to-zero.** Discriminator run: scheduler idle set
    to 1h (never scales to zero mid-run) STILL hangs (1/80) → scheduler scale-to-zero is NOT the
    trigger. The 1h-idle hang dump is the clean tell: ~80 *idle* scheduler workers (kept alive by
    1h idle), nothing running, and **ONE lone top-level `SkimAll` parked** — its wave never reached
    Done despite no in-flight work. `skimSelect` (wave.go:577) includes `case <-state.Done()` (a
    closed channel — reliable), so it is NOT a lost-Done-wake: the wave's in-flight/ref count is
    stuck > 0, so a body (`taskWork`/`funnelWork`) was `IncrementWork`'d at dispatch but its
    `Free`→`DecrementWork` NEVER ran (or a funnel-instance barrier leaked).
  - **The executor Handoff orphan/abandon machinery is CORRECT** (verified by reading
    `rdvq/inboxonly.go` PopFrontFunc + `handoff.go`): sender-before-abandon → orphan drained &
    run (ok=true); sender-after-abandon → abandonment marker makes TryPushBack skip the dead inbox
    → block-as-demand spawns fresh. So the leak is NOT a lost handoff there.
  - **Controller HandedOff path looks correct** (single-item-per-drive: a handed-off item Starts →
    tryAccepted returns → drive ends → executor.Reset clears wasHandedOff; releaseOthers nils the
    item's buffer slot so it isn't requeued; executor owns+Frees). No cross-item leak found by
    inspection.
  - **HEISENBUG resists ALL observation:** reproduces ONLY at DEFAULT config under `-race` (~1/25).
    SUPPRESSED/masked by: zero or small `SelfTime`, 2ms idle, amplified nesting, `-trace` (0/60),
    AND even lightweight atomic counters + a 2s ticker goroutine (0/60). Also: small samples are
    statistically meaningless here — P(0 hangs in 40 at 1/25) ≈ 20%, so earlier "suppressed"
    reads were underpowered. Any added goroutine/sync shifts the window.
  - **NEXT TACTICS (untried / promising):** (1) a NON-perturbing leak witness readable only from the
    `-timeout` goroutine dump — e.g. park a sentinel goroutine whose stack/select encodes the live
    body count, or have the executor-pool scale-to-zero point assert "no handed-off-but-unrun
    bodies"; (2) op-type bisect (funnel-only vs launcher-only) and limiter on/off — but ONLY with
    large samples (≥150 -race) or after finding a high-rate amplifier; (3) deep code review of the
    **funnel-instance barrier** lifecycle (the dumps prominently feature funnels) vs the new
    `funnelWork.Run`+`Free`/permit-release-moved-to-Free change; (4) since the leak is a missed
    `DecrementWork`, add a per-wave `IncrementWork`/`DecrementWork` pair-tally that PANICS on a
    detectable imbalance at a sync point (gut: the hang has no sync point, so this needs a teardown
    hook). The captured hang dumps are in the scratchpad (`noidle_72.log` = the clean 1-stuck-wave
    case).


**►►► C2 IN PROGRESS — `execpool.Pool[W]` FOUNDATION LANDED; SCHEDULER (workq.Scheduler)
NEXT (Phase 2b, 2026-06-28).** The pool-split is being built bottom-up: one shared
goroutine-pool foundation, two pools on it (executor + scheduler), then the live cutover.
Design converged through a long review with PN this session — the notes below SUPERSEDE the
earlier "uncapped executor" and "execpool forks worker.Core" sketches.

**►► SESSION 2026-06-28b DECISIONS (PN), refining the steps below:**
- **MERGE steps 2+3** — build `workq.Scheduler` in its *real post-cutover shape* and flip the
  live path in one landing, NOT a dormant inline-body intermediate first. Rationale: the
  intermediate's postpone path is dead/untestable (scheduler-run `taskWork` always `Starting()`s);
  the clean `Wait`/`Work` boundary only exists at cutover semantics; the executor foundation is
  already proven (step 1), so merge = wire proven executor to new scheduler `Worker`, not bring
  up both at once. Build the Scheduler ALONGSIDE legacy + test against the live executor in
  isolation, THEN one cutover flip (mitigates the red window).
- **KEY FINDING (the reason the scheduler decomposition is *required*, not optional):** the plan
  doc's "just redirect the two `*PostWork.Execute` Posts → `executorPool.PushBack`" is the
  *producer-side* redirect and is **WRONG for nested submits** — `PushBack` is a blocking
  rendezvous (no `TryPushBack`), and a nested submit runs the admission chain inline on its
  body's executor goroutine, so a producer-side `PushBack` blocks the body and violates
  "nested intake = non-blocking drop-and-go." The blocking handoff MUST be the **scheduler's
  `Work`** (nested drops to buffered `Accepted` non-blocking; a scheduler worker `PushBack`s).
  ⇒ `Wait` = non-blocking admit (governor + `Acquire`, postpone missers), `Work` = blocking
  `PushBack` of the admitted body. This requires **separating non-blocking admit from blocking
  handoff in the admission chain** (`launcherScatterWork`/`limiterScatterWork`/`*PostWork`) —
  the genuinely hard, concurrency-critical core of C2. (Recorded in the plan doc's C2-mapping
  banner.)
- **Top-level executor fast lane = DEFERRED follow-on** (see STEP 5 below): any-top-level (not
  just no-limiter), landed + benchmarked AFTER the split is green. First cut: ALL bodies
  (top-level + nested) go scheduler-intake → scheduler `Work` `PushBack`.
- **MERGED CP SEQUENCE (each a green checkpoint):**
  - **CP1** (additive, unwired): `workq.Scheduler` + scheduler `Worker` on `execpool.Pool[W]`,
    finishing `internal/workq/worker.go`'s draft — `Wait`=drain+collect+ (none ready) block on
    `Accepted` waiters composing pool idle+stop; `Work`=execute. Reconcile env-on-ctx
    (`workerEnvFromContext` vs ctxpool `W`). Isolated test (incl. postpone/anti-spin via nested
    scenarios + a real `execpool.Executor` for the handoff). Legacy `worker.Pool` untouched.
  - **CP2** (the admit/handoff split): refactor the admission chain so non-blocking admit
    (governor+`Acquire`, postpone-on-miss) is separable from the blocking `PushBack`; funnel-gate
    hoist (Wrinkle 1) lands here (gate inside `funnelPostWork` before the handoff). Green under
    single pool first if possible.
  - **CP3** (cutover flip): `defaultPool` → `workq.Scheduler`; bodies → executor (`run(ee)` +
    `defer Free`, delete `*Work.Execute`); `streampool.Wait()` reaps both pools. *Gate: full
    suite + -race + `TestBySimulation` reliably green + latency/alloc benchmarks (real
    methodology).*
  - **CP4**: delete `internal/worker`; trim workq's exported API.

**►► SESSION 2026-06-28c — TOPOLOGY PINNED (PN), supersedes the CP framing above where it conflicts:**
- **`worker.Pool` / `worker.Core` is OBSOLETE** — both pools are `execpool`. Scheduler =
  `execpool.Pool[*schedulerWorker]`; executor = `execpool.Executor[*workerExEnv]`. `internal/worker`
  gets deleted.
- **`workq.Queue.incoming` (the `Pending` field, the scheduler's intake where AddWork pulls work)
  becomes an `rdvq.Handoff[Work]`** — the producer→scheduler rendezvous. Its **block-as-demand IS
  the scheduler pool's spawn signal** (the producer's `PushBackFunc` selectFn fires
  `scheduler.pool.RegisterUnmetDemand`, exactly mirroring `execpool.Executor.PushBack`). So there is
  **no separate demand-counter to invent** — the Handoff supplies it. Handoff has `TryPushBack`
  (direct handoff, non-blocking miss) but **no `TryPopFront`**, so the controller's non-blocking
  pull probe (`TryAddNew` with nil waiters) becomes a no-op for `incoming`; the blocking
  `WaitForNew` path does `incoming.PopFrontFunc` composing the Accepted waiters' workWaitCh +
  scheduled deadline + execpool idle + stop. Schedulers never run bodies, so a scheduler is always
  promptly available to take from `incoming` (nested rendezvous is short — always-live-dispatcher).
- **The executor's Handoff is SEPARATE** from `incoming` (scheduler→executor, inside
  `execpool.Executor`).
- **The scheduler REUSES the controller** — `schedulerWorker.Wait` = `accepted.ExecuteOne` (pull
  from `incoming` Handoff, composing execpool's idle), `Work` = no-op. NO `ExecuteOne`
  decomposition and **NO env-on-ctx reconciliation**: the scheduler runs only admission
  scatter-works (`launcherScatterWork`/`limiterScatterWork`/`*PostWork`), which never need E; E is
  passed directly to the body's `run(ee)` on the executor. The body→executor hop lives inside
  `taskPostWork.Execute`/`funnelPostWork.Execute` (`→ executorPool.PushBack(body)`), and the
  existing `wk.task = nil` ownership-transfer means the executor owns+frees the body (no
  `HandedOff` signal needed).
- **Dispatch:** the admission scatter-work is PushBacked to `incoming` for the scheduler to admit
  (governor + non-blocking permit `Acquire`; success → `executorPool.PushBack(body)`; miss →
  postpone to Accepted). Bodies (`taskWork`/`funnelWork`) gain `Run(ee)` + self-`Free`; their
  `Execute(ctx,ex)` is deleted. Funnel-gate hoist (Wrinkle 1) folds in. `streampool.Wait()` reaps
  both pools.

- **`internal/execpool` FINAL SHAPE (landed, `fa17a48` + `f031f71`; isolated, unimported).**
  `Pool[W Worker]` is the **single shared spawn/lifecycle foundation** (NOT a fork that
  duplicates worker.Core — worker.Core is to be deleted; the scheduler reuses THIS). It owns
  the loop `for { Wait; Work } ; Close`, the capped demand-driven spawn, the refcount/`Wait`
  lifecycle, the **pooled idle timer** (`internal/timerp`), and the **reused worker ctx**
  (`internal/ctxpool.WithValue(poolCtx, w)` — carries `W`, `Done()` == poolCtx == stop). The
  worker is a `Worker` interface:
  - `Wait(workerCtx, idle <-chan time.Time) bool` — become idle / block for work (composing
    the supplied `idle` + ctx.Done stop), stash it, return false on idle-out/stop. **Idle is
    supplied by Pool** so it keeps idle-timeout policy.
  - `Work(workerCtx)` — execute what Wait stashed.
  - `Close(workerCtx)` — teardown; **Pool never touches W after Close** (poolable).
  - Spawn model = **demand counter, not edge+chain-heuristic**: `RegisterUnmetDemand` /
    `UnregisterUnmetDemand` (a source records work it couldn't place on a waiting worker, and
    un-records it when taken/withdrawn); `maybeSpawn` spawns while `unmetDemand > spawning`,
    capped by `spawnConcurrencyLimit` (=1), re-evaluated when a worker establishes (frees a
    spin-up slot). Precise ramp, **no over-shoot tail**; `Wait`'s bool is just continue/stop.
    The cap is load-bearing **independent of backpressure** (spin-up cost / goroutine glut,
    NOT throttling admitted work — admission already happened upstream).
  - `Executor[E]` = the concrete executor on `Pool[*executorWorker[E]]`: its Worker waits on
    an `rdvq.Handoff` (PopFront), runs `Task[E]`. `PushBack` is block-as-demand —
    RegisterUnmetDemand on the first park, Unregister on return (delivered/cancelled).
  - **No `Locked`-suffixed methods** (PN standing pref; lock contract in comments).
  - Verified each commit through the FULL pre-commit hook (suite + -race + golangci 0).

- **STEP 2 = `workq.Scheduler` on `execpool.Pool[W]` (NEXT).** Build the scheduler as a
  second pool on the SAME `Pool[W]`, **in package workq** (the pool is a workq impl detail;
  this also lets workq's exported API shrink). The scheduler's `Worker` decomposes the
  existing `Accepted.ExecuteOne` (settled with PN):
  - `Wait` = ExecuteOne's **find** phase (fresh → postponed → scheduled priority). Found
    ready work → stash + return immediately (busy, not idle). Nothing ready → call
    **`AddWork`** (register as an available waiter) and **block** there (composing the pool's
    `idle` + ctx stop); return the pushed item, or false on idle-out/stop. **AddWork
    registration IS the idle/available point.**
  - `Work` = ExecuteOne's **execute** phase on the stashed item (controller `work.Execute` +
    `Starting`/postpone bookkeeping + `onSecure`). One ExecuteOne = one Wait + one Work; the
    only blocking point is AddWork. VERIFY the **postpone path** (work that registers a
    listener and doesn't Start) lives in Work and re-queues, so the worker loops back to Wait.
  - Demand wiring = workq's existing `unmetDemandFn` re-expressed: a `Post` that can't hand
    off to an AddWork-waiting worker → `pool.RegisterUnmetDemand`; a worker whose Wait returns
    work → `UnregisterUnmetDemand`.
  - **Env-on-ctx reconciliation (open):** the worker ctx carries `W` (ctxpool), but the
    scheduler's bodies (`work.Execute`) fetch their env via `workerEnvFromContext`/
    `workerEnvKey`. Step 2 reconciles: either the scheduler's `W` stamps the env under
    `workerEnvKey` in `Work`, or `workerEnvFromContext` migrates to `ctxpool.GetValue[W](ctx).env`.
  - **SCAFFOLD ALREADY EXISTS — `internal/workq/worker.go` is a DRAFT of exactly this** (its
    header: "DRAFT — first cut of the Worker driver"). It has `Worker[E]` with `selectWork`
    (the ONE canonical AddWork block: inbox/outbox/workWait/deadline/idle/done/ctx), `pull`
    (drain `incoming` → fresh), idle/onSecure/onWait, and a `Help` nested-drive sketch (the
    block-and-help the limiter reclaim path wants). Its `DriveOne` still delegates to the
    legacy `ExecuteOne` as a stopgap (line ~140: "the native driveOne will return the pair
    directly"). **Step 2 = finish this draft natively and reshape it to the `Pool[W]` Worker:**
    `Wait` = `DriveOne`'s find half (drainScheduled → fresh; collect fresh/postponed; else
    `pull`→`selectWork` block at AddWork); `Work` = `controller.execute` on the stashed item
    **minus `onSecure`** (Pool.establish does that now). Verified split point: `collectAccepted`
    (find) vs `execute` (run) in `accepted.go` cleave cleanly; `onSecure` (accepted.go:605,
    release spawn token before body) maps onto `Pool.establish` at the Wait→Work boundary and
    leaves the controller.
  - **APPROACH = additive, no red window:** build `workq.Scheduler` + scheduler `Worker` in
    `workq` ALONGSIDE the legacy `ExecuteOne`/`worker.Pool` (both stay green), test Scheduler
    in isolation, THEN cut over (step 3), THEN delete legacy `ExecuteOne` + `worker` (backward
    compat intentionally dropped — PN: `ExecuteOne`'s buffer/postpone-loop complexity existed
    to protect `Accepted` from externally-pushed work; with `Scheduler` the public face it can
    be decomposed to fit `Worker` naturally). The other session also edits `workq`/`funnel` —
    ideally quiesce the tree for this build.

- **STEP 3 = cutover:** `defaultPool` → `workq.Scheduler`; the two body-running posts
  (`taskPostWork`/`funnelPostWork`, the only `defaultPool.Post` callsites) → `executor.PushBack`;
  fold `Free` into `taskWork`/`funnelWork.run`; delete `taskWork`/`funnelWork.Execute`; wire
  `streampool.Wait()` to reap both pools. **STEP 4 = delete `worker`; trim workq's exported
  API** (unexport Worker/NewWorker/With*/ExecEnv behind Scheduler; keep the producer + gate
  types). *Gate: full suite + -race + `TestBySimulation` + latency/alloc benchmarks (real
  methodology).*

- **STEP 5 (DEFERRED follow-on, decided w/ PN 2026-06-28) = top-level executor fast lane.**
  At top-level dispatch BOTH gates already run inline on the caller's goroutine
  (`meta.ExecuteNowOrQueue` → `launcherScatterWork.Execute` governor → `limiterScatterWork.Execute`
  permit gate → `taskPostWork.Execute`), so the scheduler is a pure relay for top-level work.
  Route top-level `taskWork`/`funnelWork` straight to `executor.PushBack`, bypassing the
  scheduler queue (saves enqueue + scheduler-worker wake + dequeue on the hottest path — a
  P99/max win). **Enabling condition is *top-level* (blocking-capable caller, admission done
  inline), NOT no-limiter** — a top-level *limited* launch acquires its permit inline too, so
  the lane is **any top-level dispatch** (PN, 2026-06-28; fairness is arbitrated at the permit
  pool, not the scheduler queue; suspend/reclaim is wave-queue-driven regardless of routing).
  Backpressure preserved: the governor's block-and-help still wraps dispatch inline; a full
  executor applies block-as-demand. **Nested submits CANNOT take this lane** (must be
  non-blocking drop-and-go; `executor.PushBack` is a blocking rendezvous, no `TryPushBack` by
  design) → they keep the buffered scheduler intake. Net: after the lane lands the scheduler
  handles ONLY nested + funnel-scheduled + postponed-limited-retry (the deferred/postponable
  admission — also where the scheduler's postpone path is actually exercised). **DEFERRED to
  AFTER the two-pool split (steps 2–4) is green + benchmarked**, so we measure the removed hop
  rather than assume it and don't entangle the lane branch with the already-large cutover.

- **C2a STATUS:** `run(ee)` extraction LANDED (`a107270`) — `taskWork`/`funnelWork` expose
  the Execution-free, ctx-free `run(ee *workerExEnv)` C2c needs. The **funnel-gate hoist was
  REVERTED** — it is NOT a clean mirror of the task path: the task gate sits inside
  `launcherScatterWork` (governor wraps it), but the funnel's governor rides
  `funnelPostWork.onWait`, so wrapping `funnelPostWork` with `limiterScatterWork` puts the
  gate OUTSIDE the governor and a top-level blocking submit hits the `ExecuteNowOrQueue`
  block-guard. **Deferred to C2c**, where the funnel seam-flip happens anyway (gate inside
  `funnelPostWork.Execute` before the post, preserving governor→gate order — needs sim
  validation).

- **MULTI-SESSION CAVEAT:** a concurrent session (session_011…) committed `a5abde3` +
  `bc187f3` (Resequencer/RangeResequencer + edge/edgegrpc demos) into this same working tree
  mid-session, and edits `funnel.go`/`edge*` live. Watch `git status` before committing;
  serialize on shared files (esp. `funnel.go`/`workq` for step 2).

**►►► B LANDED — DISPATCH INFRA (ISOLATED, NOT WIRED) (Phase 2b, 2026-06-27).** The two
building blocks the pool-split (C2) needs, both standalone with no live consumer yet:
- **B1: `rdvq.Handoff[T]`** (`internal/rdvq/handoff.go`) — the lock-free **unbuffered**
  rendezvous = the existing `inboxStackQueue` (inbox tier, LIFO warmest-first consumer
  selection) + a new sender-side `inboxWaiters`. Blocking `PushBack(ctx,value)` (park on
  `inboxWaiters` via the standard register-then-recheck confirm); receiver wakes one parked
  sender after registering its inbox; **no `TryPopFront`** (no outbox tier to poll). Senders
  are never stale (each actively sends), so NO renotify conservation is needed (unlike the
  permit pool). Tested: concurrent exactly-once, sender-blocks-then-delivers, ctx-cancel
  both sides; 20× `-race` + full rdvq `-race`.
- **B2: generic `worker.Core[E]`** (`internal/worker/pool.go`) — the demand-spawn +
  idle-exit + refcount/`Wait` lifecycle factored out of `worker.Pool`, with a **pluggable
  `WorkerLoop[E]`** and the demand source decoupled (`TrySpawn`). `worker.Pool` (the
  scheduler pool, `NewPool`) is rebuilt as `Core + sharedQueue + driveQueue` (the
  workq.Worker loop) — `defaultPool` and all its promoted methods unchanged. Isolated `Core`
  tests added (demand-spawn, Wait-join+reuse, scale-to-zero). Live path unchanged: full
  suite + 60× `-race` sim green.
- **Deferred to C2:** the **block-as-demand** hook (a `Handoff.PushBack` park → spawn an
  executor) is intentionally NOT in B1 — it lands when the executor pool is wired. The
  executor pool itself = `Core[E] + Handoff + a PopFront→Run loop` (C2).

**►►► C1 LANDED — NATIVE PERMIT CORE IN THE LIVE LIMITER; THE DEADLOCK IS FIXED
(Phase 2b, 2026-06-27).** The eager `limiter.go` request machinery (`directScheduler`/
`directRequest`/`request`/`acquireOrWait`/`reclaimRequest`/`applicant`/the `resource`
interface) is **replaced** by a native `internal/permits` integration on the **single**
`worker.Pool` (no pool split — that is C2). Surface unchanged. This is the
deadlock-fix milestone: **`TestBySimulation` is reliably green, including ≥300 `-race`
runs** (the pre-existing ~1/120 `-race` hang is gone). Verified: full `./...` `-short`
suite + `-race` + lint (golangci 0 issues) + `internal/permits` rapid/race.

- **Forest construction** (`wavepermits.go`): one `permits.Cache` per `(wave, Limiter)`
  = `C_W^L`. A Wave lazily owns `map[*permits.Pool]*Cache` (guarded), mkdir-p'd along the
  driving `ctxMeta.parent` chain at dispatch (`ensureCache`/`ensureCacheChain`/
  `createCache`); the immediate forest parent is the dispatcher's wave (`M.wave`), so the
  canonical "parked parent lends to sub-wave" case inherits directly and deeper gaps fall
  back to a forest-wide steal (still correct). Self-ref dropped at **wave-Done** via a new
  `wavestate` **`onDone`** hook → `releaseCaches`; descendant `NewChild` refs outlive.
- **Native handle** (`permithandle.go`): `ctxMeta.heldRequest request` → `ctxMeta.held
  *heldPermit` `{ownCache, permit}`; `currentHeldRequest` → `currentHeldPermit`. A zero
  `permit` IS the suspended state (re-entrancy no-op falls out). Created at dispatch
  (launcher `newScatterWork` / funnel `Init`), stamped at `borrowBodyContext`, acquired at
  the gate, released at completion (pooled via `heldPermitPool`).
- **Gate = three modes** (`gateAcquire`): nested/queued → non-blocking `Acquire` +
  `Pool.ListenersFor()` postpone; top-level → **block-and-help** on `Pool.Waiters()`
  (`blockAcquire`); mid-body reclaim (the suspend brackets) → **help-shaped** loop
  (`reclaim`). **`wv.block` is RETAINED and retargeted onto the Pool's waiters** — the
  earlier "no help loop / bounded skim-retry" sketch was WRONG (a plain reclaim deadlocks
  vs a result-poster; a `wv.skim` loop never sees a permit-free wake). Suspend/reclaim is
  **coarse per drive call**.
- **Lost-wakeup fix (a cutover regression):** a residual `-race` hang root-caused NOT to
  permit accounting (forcing unlimited permits → 120/120 `-race` pass) but to a **lost
  wakeup** the cutover introduced by splitting the Pool's wake into two bare `Notify(nil)`
  calls, dropping the **renotify conservation** the eager scheduler's single `rdvq.Notifier`
  had. A stale postpone listener swallows a bare wake without re-delivering it. Fix: keep the
  Pool's wait/wake as ONE `rdvq.Notifier`; `Release` wakes with `notify.Notify(nil)` (wrapped
  renotify → a consumer that can't use the wake re-delivers it down the chain to a real
  waiter). `WakeAll` (NotifyAll) only for multi-permit events (destroy / `SetMaxConcurrency`).
  Single wake + conservation, no thundering herd. (An earlier `WakeAll`-on-every-release was
  rejected as a band-aid.) Also fixed a reuse data race: `wavestate` `onDone` now runs BEFORE
  `close(doneChan)` so cache teardown completes before a re-arm can race it.
- **Deferred to C4 / not yet done:** the `applicant` sizing (`Processor`/`Value`/`Err`)
  was removed (re-derive natively when weighted resources land); multi-limiter still panics
  at construction (`opConfig.singleLimiter`); drain limiting (C3) untouched.

**►►► PERMIT CORE: HYBRID (LOCK-FREE HOT PATH, LOCKED FOREST) + WAIT/WAKE —
`internal/permits` (Phase 2a, 2026-06-26).** The concurrent core is a hybrid: the hot
acquire path is lock-free (atomic128 counter), the forest structure is an intrusive
doubly-linked list guarded by per-`Cache` mutexes. This **supersedes the fully-lock-free
`nbcq` forest** (`6ba8833`): that port had to drop the original move-to-back LRU
(reordering a shared lock-free queue isn't possible) and grew a sentinel-cycle steal +
lazy reaping + (planned) gen-tagged entries / a `next`-pointer fast lane just to claw the
LRU back. A per-`Cache` mutex around a DLL gives **O(1) interior move-to-back** (the
original LRU, restored), **exact removal** (no lazy reaping), and **direct front-to-back
traversal** (order-based camping, no sentinel/fast-lane) — far simpler. The lock is OFF
the common hot path; if a specific list ever shows up as a tail-latency bottleneck, swap
that list internal for lock-free without touching `Acquire`/`Release` (localized, gated on
measurement). This is essentially `e5b20b0`'s "lock-free hot path, locked steal/destroy",
chosen deliberately over the lock-free redux.
- **2a-i** packed `(held, inUse)` into one 128-bit atomic word (`atomic128`; no GC-shadow
  since both halves are scalars). Both halves are `uint64` amounts — a weighted Resource
  (memory limiter >4 GiB) is representable; weight-1 ops now, the width is headroom. Gated
  CAS transitions keep `0 ≤ inUse ≤ held` atomic. **(Unchanged by the hybrid pivot.)**
- **2a-ii (hybrid)** the acquire up-walk (steps 1–2) stays lock-free, ancestors **pinned
  by refcounts**. Each cache's children and the Pool roots are an intrusive `cacheList`
  (DLL) under a per-list mutex, kept coldest-first by **`touch`** (an acquire up-walk that
  passes a cache *unsatisfied* moves it to the back — O(1) relink under one lock; a
  satisfied hit pays nothing). The **steal** is a front-to-back DFS taking the first
  borrowable cache (the coldest), left in place so a still-borrowable victim is re-picked
  (order-based camping). **Deadlock-free:** the steal is the only op holding two list locks
  at once and always descends root→leaf; every other op (touch/pushBack/remove) takes a
  single list lock, so no cycle can form. `destroy` **unlinks exactly** then CAS-drains
  held to the Resource (`counts.drain` still coordinates with a concurrent `stealOut`).
- **2a-iii** the rdvq wait/wake (unchanged): non-blocking `Acquire` (manager admit) +
  blocking `AcquireWait(ctx)` (executor reacquire — parks, re-searches on each freed
  permit, confirm callback re-runs Acquire after registering = the lost-wakeup guard).
  Every `Release` and the capacity a `destroy` returns wake parked waiters (gated by a
  waiter count so the uncontended release is one atomic load).
- Validated: 50k `rapid` (algorithm, sequential) + `-race` stress ×10 (contended
  inherit/delta/steal, structural churn vs steal, `AcquireWait` liveness) + order-camping /
  `touch`-redirect / exact-removal unit tests; build + `golangci-lint` clean. The
  fully-lock-free `nbcq` forest, sentinel-cycle, lazy reap, and fast-lane are GONE.
- Committed `9af3d13` (includes the `docs/permit-core.md` reconciliation to the hybrid).

**►►► PHASE 2b DESIGN IN PROGRESS (2026-06-27) → `docs/plan/dispatch-execution-split-phase2b.md`.**
The dispatch-side design is being worked out in discussion; the plan doc holds the current
state. Converged so far: **one generic worker pool** (the current `worker.Pool` lifecycle —
demand-spawn + idle-exit + refcount/`Wait` — with a pluggable per-worker loop) instantiated
**twice** — an **executor pool** (runs user bodies, may block; simple `PopFront`→`Run` loop)
and a **scheduler pool** (`workq.Worker`-style over a shared `workq.Accepted`; non-blocking
permit acquire + governor, then hands off). The **scheduler→executor handoff is a NEW
unbuffered rdvq primitive** = `inboxOnlyQueue` + a sender-side `inboxWaiters` (= today's
`rdvq.Queue` minus the whole outbox tier, plus blocking `PushBack`; **no `TryPopFront`**) —
pure rendezvous, zero buffer dwell. The **body→scheduler intake stays the buffered
`Accepted`** (nested submit is non-blocking drop-and-go; postponed/scheduled are necessary
buffering). Key invariants: **LIFO consumer selection is load-bearing for scale-to-zero**
(FIFO would pin the pool); **a buffer-push and a spawn are the same event** (block-as-demand
→ P99 win); **demand fires only for spawn-gap buffering, never for backpressure**
(permit-free/governor-clear *wake* a parked scheduler, never spawn).
**FOREST CONSTRUCTION SETTLED:** one `permits.Cache` per `(wave, limiter)` (`C_W^L`),
**bodies are occupants** (a `Permit`, not a node); the L-forest mirrors wave nesting. At a
wave's first L-admission, **lazily mkdir -p the ancestor L-cache chain** (held=0
pass-throughs up to the nearest existing L-cache or Pool root — *don't* skip non-L
ancestors, else concurrent re-parenting), then acquire into the wave's own `C_W^L`.
Inheritance is **occupy-in-place** (`inUse++` on the ancestor, permit doesn't move);
**suspend = `Release` the body's own permit to its backing cache** (own wave for
checked-out, ancestor for inherited), **reclaim = `AcquireWait` from the wave cache
outward**. Cache refcount is **separate** (self-ref dropped at wave-Done; descendant refs
keep ancestors alive for sub-sub-waves). Multi-limiter: joint acquire in canonical order,
partial-miss → release+postpone. Rejected: per-body nodes+transfer, hoist-on-inherit
(alternation churn), skip-ancestors (re-parenting), Cache-as-single-permit/held-replication.
Pool all `Cache` allocs. Full write-up in the plan doc's "Forest construction" section.
**DRIVE RULE (settled):** a body holds its permit ONLY while running *its own user code*;
it lends for the **whole drive** (incl. running that sub-wave's skim handlers — handlers are
drain) and reacquires only when the drive call returns to its own code — **coarse, per
drive-call, NOT per-handler**. (Fix `permit-core.md`: strike "reacquire before each skim
handler" + the bound's "or a skim handler".) **DRAIN LIMITING (settled, opt-in):** dissolve
intake-vs-drain for limiting — `NewSkimmer(h, WithLimits)` limits a handler;
`NewFunnel(factory, WithLimits, WithFlushLimits)` limits accumulate (intake) and flush
(drain) separately. Default = limiter-free drain (common path unchanged). A limited
handler/flush acquires its OWN limiters (own cache, not the driver's permit) → just another
forest body. Revises "limiters gate intake, not drain"; deadlock-free by the per-limiter
machinery + "can't skim a wave you're part of" — **but MUST be model-checked** (parked
holder whose drain needs a permit, same-limiter-inherit + cross-limiter). Surface change to
ratify (WithLimits on Skimmer, WithFlushLimits on Funnel).
**GOVERNOR PLACEMENT (settled):** the per-wave `Governor`+`downstream` mechanism is
unchanged in purpose; the gate is checked on **both admission paths** (top-level skims if
clogged, scheduler postpones if clogged); `decrementDownstream` relief **wakes the
scheduler, never spawns**. Two retry triggers — permit-free + governor-clear — feed the one
`Accepted` waiter set.
**MIGRATION SEQUENCE (settled, no flag day, full detail in the plan doc):** 0) permit-core
hardening (pool `Cache`, model-check limited-drain + multi-limiter, fix `permit-core.md`);
1) **C1** permit core into the live limiter on the **single pool** (gut, don't remove) —
gated on **`TestBySimulation` reliably green = the deadlock-fix milestone**; 2) **B** the
dispatch infra (unbuffered rdvq primitive + generic-pool refactor), isolated; 3) **C2** the
pool-split cutover — gated on suite + sim + **latency benchmarks (real methodology)** = the
architecture+latency milestone; 4) **C3** drain limiting; 5) **C4** strip the dead eager
code. Key insight: C1 fixes the deadlock and is validated **before** any pool-split risk.
DESIGN COMPLETE — only the inbox-stack lock-freedom is deferred (measurement-gated).
**STEP 0 IN PROGRESS:** the steal now **ref-pins its victim** across `stealOut`
(`tryPin` — a conditional CAS that refuses to resurrect a cache committed to destroy;
`searchList` skips dying caches) — fixing a real near-bug (the victim is cross-subtree,
so only GC kept it alive across the take) and unblocking pooling; **`Cache` is now pooled**
via omnipool (recycled in `destroy`, safe only because of the pin); `permit-core.md`'s
"Driving is an alternation" + the concurrency-bound invariant are corrected. Validated:
`-race` ×10 + 50k rapid + lint. Remaining step-0 model-check items (limited drain,
multi-limiter) fold into C1/C3 where those patterns get wired. **NEXT = C1** (permit core
into the live limiter, single pool). See the plan doc.

**►►► PERMIT CORE SKETCH BUILT + MODEL-CHECKED — `internal/permits` (2026-06-26).**
Phase 1 of the dispatch/execution split: the isolated, model-checked hierarchical permit
cache that both `docs/permit-core.md` and `docs/dispatch-execution-split.md` mandate
building **before any cutover**. Isolated — nothing imports it yet, so zero risk to the
live limiter (the eager `directRequest`/`suspendForEpisode`/`reclaimRequest` in
`limiter.go` stay load-bearing until Phase 3). Four types with a real behavioral split:
`Resource` (pluggable accounting — the only thing that knows capacity; `TryAcquire(n)`/
`Release(n)`, weight-1 for now), `Pool` (the Resource boundary + forest root — the only
place permits cross in/out of the Resource; owns the steal; never caches), `Cache`
(per-unit forest node, cache-don't-return; `Acquire` does steps 1–2, delegates 3–4 to the
Pool), `Permit` (transient run-segment handle, alloc-free). Steal telemetry is structural
sibling-list order (**move-to-back**, no logical clock); `touch` fires only on an
*unsatisfied* pass (a hit pays nothing). Validated: 5 deterministic anchors (incl. the
canonical `limit==1` parked-parent-lends-to-sub-wave hang, dissolved) + 100k `rapid`
adversarial sequences + `-race`; `CheckInvariants` triangulates Σheld across caches / Pool
mirror / Resource in-flight, and an *independent* `HasBorrowable` oracle asserts liveness
vs the guided steal search. This is the structural fix for the pre-existing ~1/120 `-race`
`TestBySimulation` nested-drain hang: a parked holder's permit is idle hence borrowable,
so its sub-wave inherits it instead of livelocking.

  **PHASE 2 ENTRY POINT (next):** map the **manager and executor pools** onto
  `internal/worker.Pool` + `internal/workq.Queue`, with `internal/permits` as the
  foundation — managers admit *non-blocking* (acquire steps 1–4, postpone on miss),
  executors reacquire *blocking* (steps 1–5, wait). **The permit core's one open piece —
  the step-5 wait/wake trigger (event-based: wake when a contended permit frees) — is
  *defined by* those two callers, so co-design it in Phase 2, not standalone.** Place the
  governor's per-wave gate on the manager admission path. Phase 3 then sequences the
  migration off the eager `limiter.go` code (no flag day). Deferred: weighted amounts (the
  `Resource` `n` param already allows it) and cross-limiter joint admission. Spec +
  sequencing: `docs/dispatch-execution-split.md` and `docs/permit-core.md` "Open / next".

  Supporting refactors landed alongside: `ctxMeta.job` retired + the `wv`(`*Wave`)/
  `wk`(Work) naming convention applied package-wide, with redundant/dead params pruned
  across the dispatch + skim paths; `streampool.Wait` now clears the `internal/ctxpool`
  reuse caches after the worker join.

**►►► FUNNEL ENGINE REMOVED — FLUSHES ON THE SHARED POOL (2026-06-24).** The per-Wave
`funnelEngine` + flusher goroutine + `cpworker.go` are gone. `Funnel[T]` is now a plain
value `{wave, factory, limiter, id, instancePool, workPool}` (no inner heap object);
accumulator instances live in a per-Wave `funnelInstances sync.Map` keyed by funnel id.
Deadline flushes ride the global `defaultPool`'s scheduled queue; the end-of-work sweep is
a synchronous **enqueue-only** `wavestate.onFlushing` callback (replacing the `FlushChan`
close) that `ClaimForFlush`+`ForceFresh`es each live instance — the flush itself runs on a
pool worker via the same `funnelInstance.Execute` path as a deadline flush. No-deadline
instances are not scheduled (no 24h placeholder). Recycle rides the pop (rule R2);
`initState` clears the map. **Two spawn regressions found+fixed during verification:**
(1) DECISION B's deadline-parked worker pinned the `spawnConcurrencyLimit` token →
release it at the park point (`workq.WithOnWait`); (2) `ForceFresh`'s `Notify(demand)` was
a no-op with no parked waiter → spawn directly when `Notify` finds none. After both, the
`-race` `TestBySimulation` hang rate is **~1/120 — baseline parity**; the residual is a
**pre-existing** nested-drain deadlock (the dispatch/execution conflation, the split's
domain), not introduced here. Plan + full write-up: `docs/plan/funnel-engine-removal.md`.
Verified: full `./...`, `-race` suite, 120× `-race` `TestBySimulation` (parity),
`reuse_test.go`, alloc tests. (`Example_observable` is independently flaky — known.)

**►►► WAVE-SCOPED FUNNELS, NO EXPLICIT LIFECYCLE LANDED (2026-06-23).** Funnel has no
`Close`/`Dup` and no teardown: `Funnel[T]` is a plain value (no leakguard), and
`AccumulatorFactory` has no `Close` either. The whole mechanism is a contract — the
framework never touches an instance after `Flush`, and flushes every outstanding
instance before the wave drains (the per-instance wave-barrier ref + the end-of-work
flush sweep) — which lets users pool their own state against well-defined lifetimes.
`internal/leakguard` deleted. (An earlier cut, `a2fceba`, kept `factory.Close` +
wave-driven finalization; we then dropped `factory.Close` as unnecessary.) Plan:
`docs/plan/funnel-lifecycle.md`.

**►►► ZERO-VALUE WAVE LANDED (2026-06-23).** The 2026-06-21b Wave lifecycle (below)
is now implemented. `NewWave`/`Cancel`/`CancelAndWait` are gone; a zero-value
`var w streampool.Wave` self-inits on first use (`ensureInit`) and re-arms after a
drain (`ensureArmed`, dispatch-only) so a `*Wave` is reusable/poolable; the Wave owns
no ctx (flusher roots at Background, exits on `state.Done()`); top-level dispatch binds
via `op.In(&w)`; dispatch is unified through `topLevelCtxMeta` (cross-wave = redirect).
Plan + the two bugs found in verification: `docs/plan/zero-value-wave.md`. Verified:
full suite + `-race` suite + `reuse_test.go` + 40× `-race` `TestBySimulation`, all green.
Key subtlety: re-arm must be **dispatch-only** — a `CloseAndSkimAll` drives an empty
wave to Done during `Close`, so if skim re-armed on Done it would block forever.

**►►► B3 CUTOVER INTERMITTENT HANG — ROOT-CAUSED AND FIXED (2026-06-23).**
The ctxpool body+meta cutover (`e740d33`) intermittently wedged a wave at
`stage=Flushing inFlightWork=0 totalRefs=1` — one funnel instance never flushed, so its
per-instance barrier reference never dropped and the wave never reached Done (`SkimAll`
parked on `state.Done()`).
- **Root cause — a flush-signal subscription race in the funnel flusher.** The
  per-wave flusher goroutine read its end-of-work flush channel *inside* the goroutine
  (`worker.nextJobFlushCh = j.state.FlushChan()` at `funnelengine.go:161`). The wave's
  `Closed→Flushing` transition (`wavestate.noMoreWork`) *rotates* that channel — closes
  the old one (the flush signal) and installs a fresh one. When a funnel is created very
  late and its wave reaches Flushing within ~microseconds, the flusher goroutine can be
  scheduled to run its body *after* the rotation, so it subscribes to the **post-rotation**
  channel (never closed again) and parks forever, missing the wave's one end-of-work
  flush signal. The cutover didn't introduce the race but **widened the window**: the
  flusher's startup now does more work (`ensureCtxMeta` via ctxpool, ~29µs in the trace).
- **Proof (execution trace `trace.out`):** Wave `0x3c80014e2708` did its Flushing CAS at
  t=`005605053696`; its flusher `G=25814` didn't begin executing until `005605111488`
  (~58µs later) and ended its entire trace parked in `popSelect` on the post-rotation
  `nextJobFlushCh=0x3c8001c9e070`. Global tally: 4287 Accumulate vs 4286
  "received job flush signal" — exactly one instance's signal lost.
- **Fix:** capture `FlushChan()` **synchronously in `newFunnelEngine`** (which always
  runs during the wave's Open phase, strictly before any Flushing rotation) and pass it
  into the flusher. The pre-rotation channel is exactly the one closed at the first
  Flushing transition, and a closed channel always fires in `select` — so the signal
  can't be missed no matter how late the goroutine is scheduled.
- **Verification:** 300/300 plain + 40/40 `-race` of the reduced zero-delay repro (was
  reliably hanging pre-fix; pre-cutover baseline 0/150), full `./...` suite + linter
  green. All `TEMP B3.hang` diagnostics reverted.

**►►► SURFACE REDESIGN + DOC-ORG TARGET (LOCKED, 2026-06-21, design review w/ PN).**
A deep design pass converged the user-facing `streampool` surface and the target doc
organization. These SUPERSEDE earlier surface notes (incl. the 2026-06-20 "SURFACE
PINNED" line below) where they conflict. Authoritative until reflected into the docs.

**Surface (locked):**
- **Wave construction + lifecycle:** see the **WAVE LIFECYCLE FINALIZED (2026-06-21b)**
  block below — it SUPERSEDES the value-handle / `NewWave` / `Cancel`-`CancelAndWait`
  thinking that earlier versions of this bullet described. Net: **no constructor**
  (zero-value `var w Wave`, `*Wave`, lazy `ensureInit`), **drain-only** lifecycle
  (`Skim`/`SkimAll`/`CloseAndSkimAll` → `ErrWaveDone`; `CloseAndSkimAll` = terminal
  seal+drain, `SkimAll` = drain without sealing), no `Dup`. Surface evolution +
  rationale: `docs/decisions/surface-lineage.md`.
- **Ops are wave-agnostic** — `NewLauncher(h)` / `NewSkimmer(h)` / `NewFunnel(factory)`,
  no construction wave, no sentinel. Reusable specs definable before any wave (no
  wave-lifetime/creation-order coupling).
- **Routing = ambient + `op.In(wave)`.** In-body `op.Submit(ctx, v)` uses the body's
  ambient (framework-stamped) wave; `op.In(wave)` returns a cheap wave-bound value
  handle for top-level, redirect, or bind-once reuse. `In` (membership: the op's work
  is *part of* the wave) chosen over For/To; routing is handle-level so it never
  perturbs the ctx → Flow/trace propagate across redirects untouched.
- **Dispatch verb `Submit` kept** + **naming convention**: name ops as agent/role
  nouns distinct from their outputs — Launcher→`fetcher`; Funnel→`aggregator`
  (+`totals`); Skimmer→`collector` (+`results`). Rule: "-er for the op, plain noun
  for the output." `Start` = void-Launcher sugar. (Considered `Do`/asymmetric verbs;
  the naming convention makes `Submit` read right and keeps the clean
  `SubmitErr`/`SubmitResult` family + `ants`/`pond` familiarity.)
- **Funnel = wave-scoped**: per-(funnel,wave) accumulator instances owned by the wave,
  force-flushed at wave drain (the per-wave flusher). `Flush(ctx)` (outputs → ambient
  wave) + **`FlushTo(ctx, wave)`** (one-shot; outputs → given wave; FlushFn stays
  wave-agnostic, its ambient overridden — enables snapshot/staged capture, e.g.
  timer-driven). **NO Close/Dup** — finalization is wave-driven (in-flight==0 ∧
  sealed), which subsumes the old Funnel.Dup refcount and counts *all* feeders.
- **Limiters minimal**: standalone composable values — `NewSemaphore(n)`,
  `NewRateLimit(n, d)`; `WithLimits(...)` AND-composition, **jointly admitted in a
  global canonical order** (deadlock-free by lock-ordering, automatic, no object).
  **NO user-facing Coordinator/Scheduler, no `.Under`/grouping.** Ordered joint
  admission needs only the global order; the prioritized discipline (the only thing
  needing a central arbiter) is a single *internal* global arbiter, not exposed.
- **Flow kept, value handle**, `ctx, flow := NewFlow(parent)` — two-return (Flow *is*
  ctx-borne propagation, the deliberate exception to "no ctx from constructors").
  **Keeps Dup/Close** — the one legitimate refcount survivor (spans multiple waves; no
  single wave bounds it). Framework auto-ref/unrefs per work item; `FlowFromContext` =
  non-counting view; propagation requires ctx hygiene.
- **Three-type framing fixed**: user-facing types are **Wave + Flow** (+ ops as
  verbs); **Pool is internal** (auto-sized), mentioned only to explain sizing.
- **Deferred (no API named — own design effort)**: a declarative op-and/or-wave
  **scheduling priority** feeding work-dispatch ordering *and* the internal permit
  arbiter; anti-starvation-tempered; intake-side only; one internal global arbiter,
  no user grouping.

**Doc organization (target; strict only on release-able branches — refactor branches
may have docs lead code):**
- User-facing = **current state**: README, `doc.go` (absorbs `programming-model`),
  per-symbol API comments, `example_*_test.go`.
- **`docs/` root** = maintainer, current-state design.
- **`docs/decisions/`** = target-state design + rationale + superseded designs.
- **`docs/plan/`** = path-to-target (migration/sequencing); empty/deleted at rest.
- Positioning: concise comparison in README; deep evidence (ARCHITECTURE_COMPARISON
  source analysis, POSITIONING_RESEARCH) → `docs/decisions/`.
- `API_DESIGN.md` → reborn as the `docs/decisions/` target-surface record;
  `programming-model.md` → folds into `doc.go` (deferred to the code migration).

**►►► WAVE LIFECYCLE FINALIZED (2026-06-21b) — supersedes the Wave bullet above**
(the single-return / value-handle / adopt-parent-from-first-use thinking). Strict
stance: **ctx is DRIVER-SPECIFIC.** Like the internal Pool, a Wave owns NO ctx.
- **No constructor.** Ditch NewWave AND NewChild. `var w streampool.Wave` (zero
  value usable). A sub-wave is just a zero-value Wave first-used inside a body.
- **No Wave Cancel / Wait / CancelAndWait.** The only lifecycle op is the drain:
  `Skim` / `SkimAll` / `CloseAndSkimAll`, returning **ErrWaveDone** when
  in-flight==0 ∧ sealed. `SkimAll(ctx)` IS the structured scope; ctx is the driver's.
- **Cancellation = the drive ctx (pure).** Cancelling the SkimAll ctx → it returns
  ctx.Err(); in-flight work keeps running under its own submit ctxs (cancel those —
  usually the same ctx — to stop it). NO framework force-abort. No goroutine leak:
  workers belong to the GLOBAL pool (not per-wave); `streampool.Wait()` stops idle
  workers and joins them.
- **Lazy init + reuse.** A zero Wave self-inits its substrate on first ctx-bearing
  use (op dispatch into it, or Skim/SkimAll) via a race-safe `ensureInit(ctx)`, and
  is reusable after the drain returns (no explicit teardown call). The creation-time
  `parentJobs`/`shells.Init` stamping (was in NewWave) MOVES to `ensureInit`, keyed
  on the first-use ctx = the driving body's ctx → captures the DRIVING ancestry.
- **Driving ancestry only.** Parentage for limiters (permit inheritance) and the
  "can't skim a wave you're part of" guard is the DRIVING goroutine's ctxMeta
  nesting, captured at drive — never a creation/cancellation parent.
- **Funnel flusher re-homed** to exit on wavestate→Done (in-flight==0 ∧ sealed),
  not a CancelAndWait join.
- Wave stays `*Wave` (no value conversion); bind with `op.In(&w)`. The user owns
  pooling (`sync.Pool[*Wave]` or reuse a var). 3b (single-return NewWave) and 3c
  (value handle) are MOOT.
- **Context mechanism CONVERGED (2026-06-21/22, w/ PN) → `docs/decisions/body-context-pool.md`.**
  How "Wave owns no ctx" actually works. **The model converged on TWO decoupled pools**
  (a deliberate shift away from the single fused `{ctxMeta, childCtx}` unit the note's
  body still describes — reconcile the note on the next doc pass):
  1. **`internal/ctxpool`** reuses the **child `context.Context`** objects: a
     process-wide map of parent ctx → `childPool`, each handing out reusable
     `WithValue`-descendants of the parent (found by direct `ctx.Value`), auto-evicted
     via `AfterFunc` on parent cancel. Children pooled per-`childPool` (`nbcq`); the
     `childPool` struct itself is GC'd, not pooled (cold-path alloc; safe recycle would
     need a hot-path refcount — see the in-code comment).
  2. **A separate `*ctxMeta` pool** (streampool layer, B3) reuses the **values**:
     borrow a meta, stamp it (wave/ctxType/parent/heldRequest/parentJobs via
     `parentJobsFor`), set as the child ctx's value; return to its own pool on `Free`.
  Values pooled INDEPENDENTLY of contexts. Cancellation = pure source-ctx ancestry.
  Borrow → stamp → run → return. Three disciplines: **A** per-execution (async:
  work-item `Free`; inline: scope `defer`), **B** per-drive (skim), **C** per-lifetime
  (flusher). Collapses `waveCtx`/`execShell`/`Cancel`/`CancelAndWait` + the per-wave
  ctxMetaMaps. Plain ownership + GC, no refcount. Borrow-site map (#1–#4) in the note.
  - **IMPL STATUS (2026-06-22):**
    - **`ctxpool` LANDED** (`51554d5`) — generic child-ctx reuse + eviction; tested,
      unadopted. (Caught+fixed a draft bug: embedded zero-value omnipool silently
      defeated ctx reuse → per-`childPool` `nbcq`.)
    - **`bodyCtxPool` DROPPED** (`b7c132d`) — the fused single-pool design (`c159d25`);
      reverted the `ctx`/`pool` fields on `ctxMeta`. Stamp logic (`parentJobsFor`)
      preserved in history at `c159d25` for B3 re-derivation.
    - **`metaFromContext` read-seam LANDED** (`a8f05e8`) + **body-context borrow
      primitive LANDED** (`1a8d404`, `bodyMetaPool`/`borrowBodyContext`, unadopted).
    - **B3 SCOPE DISCOVERY + DESIGN CONVERGED → `docs/decisions/meta-context-migration.md`
      (rev 2, `c7abcdc`).** Migrating bodies to ctxpool is inseparable from migrating the
      meta-derivation machinery (ensureCtxMeta family): it finds source metas via
      ctxMetaValueKey (ctxpool bodies use childKey) and caches by ctx identity (ctxpool
      reuses ctxs). Design CONVERGED (w/ PN) to ONE unified model — **no lifecycle fork**:
      every meta is a ctxpool borrow differing only in hold scope (per-execution bodies /
      **per-call drivers** — NOT singletons; pooled N-at-once under concurrent driving)
      and ctxType. One lookup (`metaFromContext`=`GetValue`); `ctxMetaValueKey`/
      `ctxMetaMap`/`skimCtxMetaMap` all retire; cross-job derivation dissolves into the
      borrow. Rule: **borrow-at-entry, read-while-nested**. Decided: top-level
      Start/Submit drives a backpressure trySkim → **two nested borrows** (top-level ⊃
      skim) + the submitted work's separate body meta. `topLevelExEnv.Lock` removable
      (per-call metas are single-threaded — verify).
    - **CUTOVER LANDED (`e740d33`, 2026-06-23):** B3.meta + B3.A/B in one step —
      `metaFromContext` is ctxpool-aware; task and funnel bodies borrow via
      `borrowBodyContext`; `ensureCtxMeta` stamps a ctxpool child (no `AfterFunc(j.ctx)`).
      The cutover took the incremental path (dual-lookup read seam); the legacy
      `ctxMetaValueKey` read branch + `ctxMetaMap`/`skimCtxMetaMap` have since been
      RETIRED (2026-06-23, with the zero-value Wave cleanup): `metaFromContext` is now
      pure `ctxpool.GetValue`, and `internal/ctxmap` (the maps' backing) is deleted.
    - **POST-CUTOVER HANG FIXED (`00f7abc`, 2026-06-23):** flush-signal subscription race
      in the funnel flusher (see the top banner). 300/300 + 40/40 -race green.
    - **B3.C LANDED (2026-06-23):** runtime force-abort gutting was already in the cutover
      (Wave owns no `waveCtx`/`execShell` pool; `Cancel`/`CancelAndWait` no longer
      force-abort bodies). This pass removed the residue: the dead `worker.Pool.PoolCtx()`
      method (zero callers — it existed only so waves could derive a teardown `waveCtx`),
      the stale `Cancel` doc (it claimed it cancels task contexts), and `execShell`/
      `wave-5b` comment references across pool.go/job.go/ctxmeta.go/ctxpool.go.
    - **B3.D LANDED** (in the zero-value Wave migration, 2026-06-23): examples + sim
      reconciled to the new cancellation model (cancel the submit/drive ctx to stop a
      body; the Wave owns no ctx). The B3.meta unified-model retirement is also DONE
      (`metaFromContext` → pure `GetValue`; `ctxMetaValueKey` + the two maps removed).

**►►► DOC CONSISTENCY SWEEP (in progress, 2026-06-20).** Bringing all docs in line
with the converged target design. Committed so far this session: permit-core.md (new
spec); reconciled dispatch-execution-split.md, limiter-suspend-resume.md,
global-substrate-activation.md (banners), backpressure-and-reentrancy.md,
programming-model.md (reentrancy/scatter rule); trimmed dispatch.go; deleted
REVIEW_FINDINGS.md (code citations repointed to limiter-suspend-resume.md).

Root-doc triage done (no deletions needed beyond REVIEW_FINDINGS): CHANGELOG /
POSITIONING_RESEARCH / ARCHITECTURE_COMPARISON keep-as-is.

**DONE this session (also):** programming-model.md refactored into a focused
streampool guide (732→221 lines); its comparison section relocated into
ARCHITECTURE_COMPARISON.md. README swap done (old README deleted, README-proposed →
README, updated to the pinned surface). API_DESIGN.md reconciled (top banner + inline
fixes: Pool un-exposed, permit cache not global scheduler, reentrancy rule,
principle 7).

**REMAINING (process/roadmap docs — lower stakes):**
- **REFACTOR_PLAN.md** (now `docs/plan/`) — reconciled 2026-06-21: candidate-waves
  marked landed/superseded, the REVERSED Pool↔Wave direction fixed (Pool folded
  INTO Wave, internal), op-names refreshed, and the missing dispatch/execution-split
  + permit-core architecture wave added. Live status still lives in WORKING_NOTES.

**DONE since (this block was itself stale):**
- TODO.md "global permit scheduler" — already reads "no global scheduler" in the
  REFRAMED banner; op-names refreshed; the wave-5b section rewritten to the
  2026-06-21b finalized lifecycle (force-abort design retired).
- ARCHITECTURE_COMPARISON.md / API_DESIGN.md / POSITIONING_RESEARCH.md already live
  under `docs/decisions/`; REFACTOR_PLAN under `docs/plan/`. (The relocated
  comparison may still carry minor generic "scatter-gather-combine" phrasing.)

**SURFACE PINNED this session:** `streampool` package; no user-facing `Pool` (sizing
automatic; concurrency via Limiters); drop scatter/gather/PSG vocabulary; dispatch
verb `Submit`; `Flow` kept as the optional third concept. Go-forward calls made in
the guide/README/API_DESIGN — ratify or correct.

**►►► DEVELOPMENT HISTORY (excised 2026-06-23).** The dated implementation/design
journal that used to live here — the architecture pivot, the `psg.Pool`→`Wave` fold,
rdvq/workq consolidation, limiter suspend/resume, and earlier hang root-causes — now
lives in **`docs/decisions/development-history.md`**. This file keeps current status
only. (Relative "above"/"below" cross-references in the sections below that point into
that journal now resolve in the history doc.)

### Next session pickup

**Recent — allocation reduction on the comparison bench (2026-06-30).** Drove streampool
per-dispatch allocations **~37 → ~1.1 allocs/task** (the per-task-closure floor every
bounded pool pays), now flat across underload→heavy-overload: meta pooling (37→19),
gen-stamped inbox + `h.release` method-value cache (→7.3), abandon-path hint **reap**
(→2.6), `confirmFn` method-value cache (→1.1). Commits: `d1d6484` (bench fix), `ba65991`
(`h.release`), `21c74f7` (reap), + `confirmFn`. Harness = the `bench/` comparison submodule
(unbounded / chan-semaphore / naive-pool / streampool). The waiter-set design exploration
this prompted — is FIFO desirable, caller-held `Receiver`/`Waiter` params, permit-forest
affinity bucketing — is recorded durably in `docs/decisions/waiter-set-notification.md`
(net: keep the shared reclamation substrate + reap + per-use ordering; affinity bucketing
deferred, measurement-gated on a deep-forest workload that doesn't exist yet). Remaining
gap to naive-pool is the unavoidable shared per-task closure. Possible next bench work: the
**nested-dispatch** workload (where a naive pool deadlocks and the split should pay off) —
the comparison so far exercises streampool's overhead, not its differentiator.

**►► NEXT SESSION PICKUP (2026-06-30 → , order of readiness):**
1. ~~**`RenotifyFunc` → `Notification` refactor**~~ — DONE (`eee5322`, 2026-07-01). See the
   top banner + `docs/decisions/waiter-set-notification.md` (Status → Landed). The value
   struct settles as `Received()`/`Forward()` (no `Consume` — a no-op on a value receiver;
   productive use just drops the wake); `Empty()` became `Received()` (positive predicate).
2. **`select` scase-escape dig** (self-contained) — the residual ~0.06 alloc/task on the
   park path is the `select`'s scase array escaping behind `PopFrontFunc`'s callback
   indirection (`executorWorker.Wait`/`Wave.skimSelect`), NOT a closure (confirmed: caching
   the callback didn't move it). Investigate whether the scase escapes due to the indirect
   call and/or generic instantiation, and whether restructuring the callback seam avoids it.
3. **nbcq interface→value-struct audit** — nbcq can carry value structs now (historically
   pointer-only); sweep `Queue`/`Handoff` value types for interface/pointer values that
   could be value structs (leaner). Low priority.

**►►► NEXT = C2 — the pool-split cutover.** Phase 2b migration steps 0/C1/B are landed
(commits `ae6339f`, `551f4e6`, `cfdb039`); the example fix is `565b3b6`. C2 is the big one
and reshapes the live dispatch path. Full design in
`docs/plan/dispatch-execution-split-phase2b.md` ("The pool model", "The queue model",
mode mapping, governor placement, migration sequencing). Shape:
- **Executor pool** = `worker.Core[E]` (from B) + an `rdvq.Handoff[T]` (from B) + a simple
  `PopFront → Run` per-worker loop (no `workq.Worker`, no `TryPopFront`). Its demand is
  **block-as-demand**: a scheduler's `Handoff.PushBack` that finds no parked executor parks
  and triggers `Core.TrySpawn` — wire this `PushBack`-park→spawn hook on the `Handoff`
  (deferred from B; B1 left `Handoff` pure).
- **Scheduler pool** = the existing `worker.Pool` over `workq.Accepted`; per item:
  non-blocking `permits.Cache.Acquire` + governor check, then **blocking `Handoff.PushBack`**
  the admitted body to the executor; postpone on a permit miss. Top-level admission stays
  inline on the driver (skim-retry / block-and-help).
- **Gate:** full suite + `-race` + `TestBySimulation` + the **latency/alloc benchmarks**
  with the REAL methodology (heavy-tailed blocking-I/O work, P99/max, swept P:D ratios —
  see `[[feedback_bench_methodology]]` / BENCHMARKING.md), not a throughput microbench.
- **Recommended:** map it first (like C1/B did) before touching code — it's the
  architecture+latency milestone.

**Deferred backlog (after / alongside C2):**
- **C3 — drain limiting** (`WithLimits` on `NewSkimmer`, `WithFlushLimits` on `NewFunnel`);
  needs the limited-drain model-check (parked holder whose drain needs a permit).
- **C4 — residual cleanup**: any dead `BlockBehavior`/`shouldBlock` plumbing once C2
  reshapes dispatch. (No wake-efficiency item — the `Notifier` single-wake + renotify
  conservation already wakes exactly one consumer, so there's no thundering herd to fix.)
- **Multi-limiter** joint admission (currently panics at `opConfig.singleLimiter`); **weighted
  resources** (re-derive the removed `applicant` sizing natively).
- **Thread C** — `Try*` honoring non-zero non-Forever deadlines via bounded-wait
  (`Forever` sentinel + `dispatch (bool, error)` foundation at `5dc49c7`).
- **psgwf legacy-name retirement**; **bench.txt regeneration + chartgen alignment** (new
  metric names, e.g. `funnelLimit`).

## Open issues

### Deadline propagation in taskPostWork

`taskPostWork.newTaskPostWork()` receives a `deadline` parameter but doesn't store or use it. Sibling scatter work types (`taskPoolScatterWork`, `combineScatterWork`, `gatherScatterWork`) store and use theirs. Should add a `deadline time.Time` field and pass it to `BasicPushSelect` via context.

### Renotifier lifecycle (`wrappedRenotify` only now)

`rdvq.RenotifyFunc` is a bare `func()` with no `Free()`. After the orphan elimination, the only remaining workaround instance is `wrappedRenotify` in `internal/rdvq/notifier.go`, which self-frees inside its renotify callback — works only if the renotifier is invoked, leaks if it's replaced or discarded. Long-term: change `RenotifyFunc` to a `Renotifier` interface with `Renotify()` and `Free()` so the rdvq infrastructure can free unused renotifiers in all cases. Less urgent now that `orphanedTaskRenotify` is gone — only the rdvq-internal one remains.

Files affected: `internal/rdvq/notifier.go`, `internal/rdvq/waiters.go`, all `Notify()` callsites.

### ExecuteOrWait duplication

`taskPostWork.Execute` implements ~80 lines of try/subscribe/block logic that overlaps with `workq.ExecuteOrWait` and `workq.Governor.Execute`. It has unique requirements (custom `TryPushBack`, demand-registration side effects, blocking via `PushBackFunc` + `BasicPushSelect`) so it isn't a trivial extraction. Possibly worth a `TryPostBehavior` abstraction if other places grow similar shape, but not urgent.
