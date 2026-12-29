# Gated drain-side ops: limits on skim handlers and flushes

Status: built (2026-09-12); the limits of skimmers were removed on 2026-12-28. The limits of funnels are to be removed (`TODO.md`, A20).

*Rulings 2026-09-09 through 2026-09-12 (PN); built the same days. This
record supersedes the "Skimmers never take `WithLimits`" and "limiters gate
intake, not drain" commitments of `limiter-suspend-resume.md` and
`dispatch-execution-split.md`, which were contingent on the suspend/reclaim
engine and were already marked so by `directed-delivery.md`.*

## The concept a limiter models

A limiter models a resource a body uses **while it executes**: permits are
drawn before the body runs, held through it, released when it ends. That is
the whole contract, and it is the same for every body kind — a launcher
task, a funnel accumulate, a skim handler, a funnel flush. Nothing about a
skim handler or a flush makes it a different kind of body; the old
intake/drain dichotomy existed to keep the drain permit-free under an engine
whose parks could not lend, and that engine is gone (`pot-at-park.md`,
`directed-delivery.md`).

What a limiter does **not** model is a resource that lives **along a
flow** — memory a value occupies from the body that produced it, through
the queue it waits in, to the body that consumes it. Permits cannot bound
that: between the producer's release and the consumer's claim the queued
value is uncovered by exactly the postponed admission's shortfall, and
closing the gap would put an open-ended pool wait inside the producer's
extent, which the nested-dispatch rule (postpone, never block) exists to
prevent. A byte budget that charges producers at submit and sheds or spills
under pressure is a different primitive; it is recorded as a possible
future concept ("flow-oriented limiters") and is not a limiter.

### The parked variant: an instance as the holder

Considered and parked with its analysis: a funnel's weight limiter charging
each input's weight to its **instance** at accumulate time, re-weighing
down after each accumulate (the accumulator reports what it retained), and
releasing once after the flush. It needs a transfer of in-use units between
holders, an accumulator weight report, and partial release — buildable —
but it is deadlock-prone by construction: the holding's release waits on
the wave's future (end-of-work needs the very accumulate that waits for the
units), and nesting makes it worse. Only a revocable holding (a waiting
demand forces holders to flush) dissolves it, at the cost of a topology
rule on the funnel graph and a new pool-to-holder relationship. Parked.

## Surface

Every op carries the launcher's binder family over one shared binding set
(`limiterset.go`, `bindings[T]`): `WithLimits`, `WithWeightLimits`,
`WithLimiterSet`, `WithWeightLimiterSet` on `Launcher`, `Skimmer`, and
`Funnel` (the accumulate); `WithFlushLimits` and `WithFlushLimiterSet` on
`Funnel` for the flush, plain only — a flush has nothing to weigh. All
opt-in: there is no default resource to gate on. The funnel's single-limiter
restriction (D3) is gone; accumulates AND-compose and may weigh their value.

## Where a gated skim handler waits

The gate is `acquireJoint` under the pump's controller, in
`skimWork.Execute`, before the handler. A miss arms the demand's attendant
to the **wave queue's** relay and postpones through the sweep's own requeue
door — the wave queue holds postponed work again, gated skim items only.
The claim runs inline on the pump, right before the handler, and may block
into the claimant queue (bounded by delivery order); the release follows
the handler. The account anchor is a work-owned meta (`newSkimAnchorMeta`),
because a registration must survive a postpone and the handler's per-item
meta is a synchronous child of whichever drive finally runs it.

**The yield never parks.** It polls (`TryExecuteOne`) and returns as soon
as nothing can start immediately, and its pass sweeps postponed first
*(gated by the idle proof since 2026-09-13, like every pass: a poll skips a
postponed backlog no event has touched since a sweep proved it idle —
`skim-buffer-fold.md`)*. The rule becomes: *no submit while an immediately
runnable skim backlog exists*. A gated backlog waits for a parking drive — the skim drain
or block-and-help, already parked on the wave's waiter set, where the
attendant points. A completion wake that finds no drive parked is refused
and the demand declined (the 08-31 rule), re-presented by the next sweep.
*(Amended 2026-10-17: since 2026-10-11 a refused wake changes nothing at the
pool; the item's owner is absent, and its balance lendable, only while no
session of the queue is outside a body — `capital-movement.md`, rules 3 and
4.)*
No blocking pump was needed.

**One hold per chain at any bracket** remains the park bracket's premise: a
gated handler's hold sits on its per-item meta above the drive's chain, but
every drive that runs handlers brackets before it pumps, so the body's hold
above is always parked when the handler runs. `vetNoClaimedHoldAbove`
asserts it at the stamp — one walk per gated handler execution, bounded by
the synchronous nesting depth. (An all-holds walk with a merged return was
built and retired the same day: it would have hidden a future unbracketed
drive instead of exposing it.)

## Where a gated flush waits

The flush borrows its body context at its **first** scheduler attempt
(`funnelInstance.Execute`), before the gate, because the body meta is the
hold's account anchor. The move has no semantic content: the scheduler's
context carries no meta (verified by probe), so the borrow is a parentless
permit root exactly like a task's body meta borrowed at dispatch and run
later on any executor. The gate and the executor handoff follow
`funnelPostWork`'s shape, including the postpone-site conversion on a
handoff miss. The claim, in `Run`, takes **no done channel** — a flush runs
regardless of any request's cancellation, the fires' precedent — and plain
limiters never refuse, so the claim cannot return false and the barrier
drops as before. Departure is structurally impossible.

## Two deadlock families the sim found, and their fixes

Both surfaced under the biased family `gatedskim,zerodelay,skimsubjob`
(5 of 12 five-check runs hung) and were traced with the
`sim-trace-debugging` toolkit.

**The confirm only confirms.** The park's confirm (`shouldStillWait`) used
to re-execute the sweep's items with blocking permitted, under the worker's
registration. A gated skim handler that hit its gate there ran *inside* the
registration; a conserved completion wake landing in the registered inbox
then counted as landed (the pool marked its demand in motion) while the
pump was captured in the handler's nested dispatch, waiting on the same
pool — a promise of an attempt the worker could not make. Ruled: the
confirm is a strict confirmation. `Execution` gained `MayStart` and `Ready`;
a work at its start point under a probe reports ready instead of starting;
the confirm returns false, the wait protocol abandons the inbox (an orphan
wake is forwarded, the existing `rdvq` protocol), and the next sweep starts
the work outside any registration. Controller passes never block; the
blocking handoff arms remain for the inline top-level driver only. Handoff
kinds answer the probe with a receiver peek, `Handoff.Waiting`, a hint over
the inbox collections' empty flags: a stale hint self-corrects on the next
`TryPushBack`, a receiver arriving after a false answer is caught by the
fallback plant.

**Every registered rank is armed.** A joint admission whose rank 1 registers
satisfied (funded at registration) and whose rank 2 misses left rank 1
registered with no attendant — `gateAcquire` armed only the rank that
missed. The protocol reads a nil attendant as a cycling owner whose next
re-presentation is the attendance; true for a top-level block-and-help and
for a scheduler item, false for a wave-queue item whose only re-presenter
is a pump captured in a nested drive. Two such weight-3 seniors rolled four
units between each other forever while a weight-4 junior — the task the
pump's innermost drain waited on — starved. Ruled: every registered rank of
a postponed admission carries the queue's relay (`armRegistered` at the
miss, `postpone(att)` for the ranks it converts), so the offer is the oracle
for the whole joint set and a captured pump's reservations decline and lend.
*(Amended 2026-10-17: they now lend because a captured pump's queue tells
its items absent, not by a decline — `capital-movement.md`, rule 3.)*

**A forward declines a grant, not a demand.** A gated item's demand was
funded whole and its wake landed on the parked drain; before the retry, a
returning parked party's claim recalled the unit (claimants outrank
demands), so the demand was short again. The announced attempt missed,
re-armed, and rechecked — then the controller's announced-postpone forward
(08-29: "at once, after the attempt") found the wake outstanding and set
`declined`, leaving a short demand declined with a parked, attentive owner:
the walk skipped it, delivery served it last, and a captured pump's
declined-whole holder ahead absorbed every refill. Ruled: `Wake.Forward`
declines only a whole reservation — a short demand holds no grant to lend,
and the attempt that forwards has just re-presented it. (Rejected:
re-presentation settling the outstanding wake, which ends the motion
protection before the recheck; forwarding before the attempt, which breaks
consume-on-start.) *(Amended 2026-10-17: since 2026-10-11 a forwarded
completion wake declines nothing at all; only a forwarded offer marks its
party — `capital-movement.md`, the offer marker. The short demand still
stays presented: `TestForward_ShortDemandStaysPresented`.)*

**Block-and-help arms every registered rank at entry.** Family 2's inline
twin, reproduced from a recorded seed four of four times: a top-level
admission's missed rank registered and was funded whole with no attendant,
because `blockAcquire` armed it only in the park's confirm and the help
pass ran a body before the pump ever parked; with its owner captured three
drives deep, the protocol read the nil attendant as a cycling owner and
protected the balance, and a weight-5 junior stayed "uncoverable need=5
avail=2" while the walk rolled units between two such seniors. Ruled: the
block point's waiter is armed on the missed rank and every registered rank
below it at `blockAcquire`'s entry, and re-armed at each confirm; while the
owner is captured the waiter is not registered, so offers are refused and
the balances decline and lend. The seed then completed four of four.
*(Amended 2026-10-17: the balances now lend because the owner's session,
executing the helped body, tells it absent — `capital-movement.md`, rule 3.)*

## Verification

Pins, each shown red on its fault before recording: the gated handler waits
for its permit (plain and weighted); the yield returns past a gated
backlog; a completion wake from another wave re-drives the parked drain; a
gated flush waits and still drops the barrier (sweep and deadline routes);
the funnel's joint admission holds both limiters and its weigher
serializes; the confirm probes then the sweep starts; the arm of every
registered rank funds a junior behind two captured seniors; a forward
leaves a short re-presented demand undeclined;
`vetNoClaimedHoldAbove` on parked, claimed, and permit-root chains. The sim
draws skimmer bindings from the task-limiter set (so a handler and the
launcher feeding it share a pool by construction), accumulate bindings
weighted-allowed, and plain flush bindings, each behind a bias knob. The
permit model check is unchanged: it models parties, not op kinds.

## Follow-ons

- The wave queue is a party to the epoch-gate audit again
  (`skim-buffer-fold.md`, "Follow-on simplifications"): re-run it before the
  watermark. *(Done 2026-09-13; the watermark is built.)*
- Skipping the confirm's buffer re-attempt outright on a wave queue is the
  hints-era shape and waits for hints. *(Done 2026-09-15: the confirm only
  checks that nothing waits; `docs/plan/hints.md`.)*
- The receiver stack behind the handoff is mutex-guarded and now on the hot
  path (TODO).
- A permits-level pin for the block-and-help arm is still owed: the
  starvation needs two unattended seniors alternating under the walk with a
  junior that needs both; the recorded seed (17194726582537, gated family)
  is the evidence meanwhile.
- The gated biased family runs to 180 s at 25 checks on an 88-core server;
  gate timeouts for it must allow that.
