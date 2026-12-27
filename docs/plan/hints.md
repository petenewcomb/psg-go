# Hints: the resource delivers the item

Status: built (2026-09-15). The measurement of saturation in the simulation is not (`TODO.md`, A19).

*Rulings 2026-09-13 (PN), in a design walk-through preceded by the
postpone-reason census (`.claude/census-2026-09-13/results/census4`). This
record builds follow-on item 2 of `skim-buffer-fold.md` and supersedes its
three-resource list. Not built at the time of writing; the build sequence is
at the end.*

## The concept

A work item that cannot start because a resource refuses it does not go back
to its queue. It stays registered at that resource as the resource's own
waiter, and the resource's wake carries the item to a worker. The worker
attempts that item and nothing else.

The queue therefore holds only fresh work. A pass attempts what a wake
delivered, if anything, then pops fresh work. There is no second list, no
sweep, and no order to reconcile between a queue and a resource.
Cross-admission fairness stays in the resource's own queue order
(`directed-delivery.md`). Retry priority over new work retires: a delivered
item is not a speculative retry, the resource said it is ready.

The wake's settlement rules (`../notification-conservation.md`, the
completion wake as a value with one holder) are unchanged. A delivered item
that starts consumes the wake. One that declines forwards it, and stays
registered at the resource, which re-evaluates. A worker that departs before
attempting forwards it. What the sweep used to do, find the item, the wake
now does.

The queue engine loses the state "an item nobody is attempting that could
start". Every item is fresh, or being attempted, or registered at a resource
that owes it a delivery. This is the property the sim oracle checks.

## Which resources

The census answered the plan's precondition: postponed declines are the
permit pool (zerodelay,skimsubjob 100.0%; gated 100.0%; default 98.9%), the
executor hand-off at most 1.1%, and no governor gate exists on the tree.

**The permit pool is the only hint-delivering resource.** It already owns
its waiters as registered demands.

**The executor is a backlog, not a hint** (ruling: an item that reaches the
hand-off is already admitted — its permits are drawn and only the
run-boundary claim remains, or it never had permits — so the executor is not
a gate that can refuse). A controller-driven hand-off that misses the direct
rendezvous pushes the item onto an executor-owned, unbounded `nbcq` and
nudges the executor pool; an executor pops the backlog before it registers
an inbox and again at the confirm before its select. The queue is unbounded
because admission already happened upstream (the permit gate, the wave's
in-flight limit); it is the old outbox shape without the bound. The
top-level blocking tier (`Executor.PushBack`, block-as-demand) is unchanged:
only a hand-off that may not block pushes to the backlog. Consequence: a
hand-off under a controller always succeeds, so from the queue's point of
view an admitted item always starts, and the gated item's second waiting
state (satisfied at the pool while planted at the executor) disappears.

The sender/receiver race is closed as the deleted `rdvq.Queue` closed it
(commit before `ae91506`): the sender tries the rendezvous, else pushes to
the backlog, then notifies a receiver-side `Waiters[Nudge]` set; the
receiver pops the backlog, else registers in that set, pops again as the
confirm, then registers its inbox and selects. Backlog items are served
ahead of parked top-level senders, as under the old outboxes: admission is
the backpressure.

**Amendment 2026-09-26 — one registration per park.** The receiver-side
`Waiters[Nudge]` set is removed; a waiting receiver's only registration is
its inbox. The receiver pops the backlog, else links its inbox and then
confirms that the backlog is empty; a false confirm withdraws the inbox (a
delivery a sender already claimed is received) and the receiver pops the
backlog. `Accept` tries the rendezvous, else runs its about-to-backlog seam,
pushes, and then tries the inboxes again with a wake: each side publishes
before it looks at the other, so one of them sees the other. A woken
receiver pops the backlog, or links its inbox again if another receiver
took the item; a receiver leaving (idle timeout, ctx) whose inbox a wake
claimed pops the backlog once and returns what it finds. The inbox carries
`rdvq.Delivery[T]` (a value or a wake), which the select passes on unread.
A sender never re-links an inbox it took: its owner may be leaving at the
same moment (the owner's give-up finds it unlinked and its abandon wins),
so the sender always finishes what it takes. Why: with the idle-worker
registry split into per-stack mutexes (2026-09-25), the receiver's first
registration in the one-mutex set became the serial point, and workers
queued there were invisible to senders, which missed, parked and spawned
more workers (measured 2026-09-25/26 on daneel; WORKING_NOTES).

## Where the item pointer attaches

On a root-package attendant, one per held permit, shared by every rank of a
joint admission (the `armRegistered` rule keeps every rank on the same
attendant). Its `Notify` takes the permit wake from the ledger, wraps it as
the queue's wake type with the item beside it, and relays. The queue's type
parameter becomes a root-package type: `permits.Wake` embedded, plus the
item. Permits stays payload-ignorant. This is what the `Notification` type
parameter on `rdvq.Waiters` and `workq.Accepted` exists for (ruling), and the
shape the 08-16 record's item (6) ratified and the `fact-wakes` prototype
(`fe3e1ae`) built as `factAttendant`.

The item pointer needs no generation of its own: the pool bounds outstanding
wakes to one per demand (`wakeOutstanding`), `Forward` checks the demand's
generation under the pool mutex, and a start consumes the held wake before
the body runs. While a wake is unsettled its demand is registered and its
item has not started.

## Joint admission and the attendant's counter

A joint admission registers at every rank, every rank delivers, and the
recipient re-runs `acquireJoint` from the top: ready ranks pass, the short
rank misses, re-arms, rechecks, declines, and the wake is forwarded. One
attempt per fill that finds another rank short (measured 11–15% of announced
attempts on the biased families).

Two ranks can offer the same item at once (a short rank fills while a
drained satisfied rank is repaid, `discount.go` repayment contract), and a
rank can fill while an attempt of the item is in flight. The attendant
gates the **wake**, not the worker, with a signed counter of attempts
(`atomic.Int32`, signed so an under- or overflow is visible): zero is
nobody attempting; one is an attempt in flight; more than one counts the
offers refused during it.

- An **offer** adds one. Old value zero: the offer won, and the attendant
  relays the wake with the item beside it. Otherwise the offer is recorded
  by the increment and reported not landed, which the pool already handles
  honestly (`ledger.notifyCompletion`: declined, balance lendable, nothing
  owed). No second worker moves.
- An **attempt that declines** swaps one for zero. Success: no offer
  arrived during the attempt; the wake is forwarded. Failure: at least one
  offer was refused meanwhile, so the attempt stores one (every refused
  offer collapses into a single pending re-check) and attempts again from
  the top, where re-arming each rank lifts its decline. The loop ends at a
  swap to zero or a start; every extra attempt was paid for by a refusal.
- A **start** never decrements. The counter rests nonzero until the handle
  is recycled; a late offer during the run boundary is refused, harmless,
  and the claim retires the demand.

Rejected: a boolean "delivery in flight" cleared at the decline. A rank that
fills after the attempt's re-check of it, while the flag still stands, is
refused and declined; the attempt then clears the flag and forwards the
wake it holds, and the refused rank stands whole and declined with nobody
coming (a declined demand gets no further offer). The counter is what makes
"the attempt re-presents every rank" true for offers that arrive after the
re-presentation, because the decline sees them.

Between a refusal and the attempter's re-arm the balance is lendable and a
peer may drain it; the re-attempt then finds the rank short, stays armed,
and declines normally. That is the pool's existing unprotected driving
window, not a new one.

## Lifetime

The item is reachable through its registration: the pool's demand queue →
the demand embedded in the held permit → owned by the item → the attendant
→ the item. No holder outside the item. Freed never on a decline; on start
(the wrapper by the controller, the task after its run or its failed
claim), or on an errored attempt (below). Every item brackets its wave's
work count and holds a wave reference from creation to `Free`
(`poolWork.Init`/`Close`), so a wave cannot reach Done while an item rests
at a resource; the queue's "no postponed work at Reset" assertion loses its
object and the work count carries the invariant.

**Errored attempt.** A resource-authored refusal retires the demand
pool-side and fires the attendant once; that delivery is the item's last.
The attempt frees the item so the unit fails through the
freed-without-executing path, and the error bubbles up to the owning
wave's pump (ruling). Today the controller requeues an errored attempt and
frees only on start — unreachable because no in-tree resource refuses —
and the scheduler worker drops a drive's error (`scheduler.go` `Wait`).
The route for a scheduler-driven flush is whatever a flush body's own
error takes back to its wave; to be traced at build.

## What this retires (each check re-justified)

workq engine: the postponed queue, both doors, `requeueBuffer` and its
sort, `releaseBuffer`, `releaseOthers`, the held-item buffer and the
one-start-ends-the-pass rule, `epoch`/`bumpEpoch`/`idleEpoch`/`markIdle`/
`sweepPostponed`/`resweep`/`proveIdle`/the debt bump, the confirm's probe
form (`probing`, `Ready`, the buffer loop in `shouldStillWait`),
`workWasPostponed`, the Reset assertion on postponed. Kept: `heldWakes`
(a spawnee's first pass is the attempt the held wake announced; the wake is
now the item), the held notification and its settlement rules, the
register-then-recheck confirm (pop fresh, check the delivered wake).
Replaced: `Announced`/`announcedBy`/`currentAnnounced` by identity on the
carried item; end-of-work "nothing postponed and nothing fresh" by
"nothing fresh and no wake held".

Execution: `MayStart`, `Ready`, `Blocking` removed; `Listener` replaced by
the accessor that gives the attendant its door and item; `Starting`,
`Started`, `MayBlock` kept. (Step 2 moved the accessor off the interface:
`Execution` and `Work` are plain, and the controller's `Relay` is reached
by asserting the execution for it, as the engine asserts the wake for
`Carrier`; only the engine and the attendant name the wake type. Since
2026-12-19 the item is part of the constraint, `Notification.Item`, and
`Carrier` is gone.)

Root: the four plant-then-recheck sites become try-else-backlog-then-
Starting; `heldPermit.postpone` and funnel `postponePermits` removed (an
admitted item always starts); the gate-miss arm becomes the per-item
attendant; `limiterScatterWork.AnnouncedBy` removed; the errored attempt
frees and routes.

permits: nothing.

execpool/rdvq: `Handoff.fallback`/`Fallback`/`Waiting` and the fallback
walk removed; `Executor.Fallback`/`Waiting` removed; `Nudge` kept as the
backlog's spawn signal; the backlog `nbcq` and the receiver-side waiter
set added. `Listener`/`Listeners` kept only if a valueless firer remains
(none found; verify at build).

Tests: `idle_test.go` and `notification_test.go` are replaced by pins on
the new invariants; `accepted_test.go`, `timed_test.go`,
`scheduler_test.go` amended.

Docs: `../notification-conservation.md` (the "workers arriving" pillar,
epoch and idle-proof passages), `../glossary.md` (epoch, idle proof),
`workq-split.md`, `gated-drain-side-ops.md`, `skim-buffer-fold.md`
follow-ons, `internal/workq/doc.go`.

## Recorded, not to build now

The scheduler shrinks: nested submits go to the backlog or rest at the
pool, postponed retries do not exist, so its residue is the timed family,
the accept door for forced and timer-born flushes, and a spawn-capable
worker pool that runs short non-blocking attempts for items nobody else
drives — needed because `notifyCompletion` fires the attendant under the
pool mutex, so the attempt cannot run on the deliverer's goroutine.
Whether the scheduler collapses further, and whether the fire could move
past the unlock, are separate design questions after the hints tree is
green.

## Build sequence (foundation first, checkpointed)

1. **Executor backlog** (rdvq/execpool + the four root sites). Lands with
   the postponed list still present: fewer postpones, no engine change.
   Gate: rdvq/execpool/root `-race`, all `-short`, sim batch with control.
   *Built 2026-09-13.* Three amendments to the text above, each from a
   stillness the gate found (`.claude/hints-2026-09-13/`):
   - The backlog is **counted unmet demand** on the executor pool, not a
     nudge: `Handoff.Accept` runs its "about to backlog" seam before the
     push (the pool's `RegisterUnmetDemand`), and the executor that pops
     the item unregisters it before it establishes. A bare nudge can be
     refused by the spawn slot a worker holds while it leaves on its idle
     timeout, and the backlog wake that lands on that worker's abandoned
     registration is dropped; counted demand makes every slot release
     spawn toward the item instead (the pool's own contract).
   - The scheduler's **fresh door counts the same way** (`workq.Spawner`,
     satisfied by the pool, replaces the queue's spawn hook): a fresh
     push registers before it can be popped and the popping worker
     unregisters. The postpone door and a missed relay still nudge; their
     unit of demand is a pass, which no pop balances, and step 3 makes a
     held wake one item a worker takes. Open until then.
   - `releaseBuffer` requeues before it compares the epoch. The recorded
     rule (the release announces items held across an event) was
     implemented with the comparison first, so a relay landing between
     the read and the descheduled push was lost and the items rested
     behind a peer's idle proof. Found by trace, not by this design.
   - Verified at build: nothing plants a `Listener` once the executor's
     fallback set is gone, so `rdvq.Listeners`, `rdvq.Notifier`, and
     `Listener.AddTo` are deleted; `Listener` keeps `NewListener`/`Notify`.
2. **The carried item** (root wake type, per-item attendant with the
   counter, `Accepted[N]` instantiated on it; `Announced` retired). The
   list still exists.
   *Built 2026-09-14.* The direct attempt of a delivered item moved to
   step 3: while the list stands, a delivered item started outside the
   list leaves a dangling entry, and the tombstone that would cover it is
   mechanism step 3 deletes. So at step 2 the recipient attempts the
   carried item when its sweep pops it (identity, `workq.Carrier`), the
   counter is owned by the delivered attempt or by an attempt that found
   nobody attempting, and a sweep that finds the counter held attempts as
   a non-owner under the list's own serialization, touching no count
   (today's protocol; needed because the recipient may not find the item,
   held in a peer's buffer). Two consequences of the list, both retired
   with it: a refused offer relays a valueless wake so the epoch counts
   the fill, and `Carrier.Announces` derefs only the engine's live item,
   never the carried pointer, because a non-owner may start and recycle
   it while the wake is held (`permits.Demand.NamedBy` now checks the
   registration generation for the same reason). The counter is on the
   head handle, shared by every rank.
3. **Delete the list** and everything in "What this retires"; the
   errored attempt frees and routes; Execution interface trimmed.
   *Amended 2026-09-14 (ruling, before build).* A wave's queue keeps its
   **postponed** queue, with a narrower meaning. Its drives can be
   captured by a nested drive for an unbounded time, so a relay that finds
   no drive parked is honestly refused: the pool declines the rank (its
   balance lendable, the 09-11 lending ruling) and records nothing
   outstanding. The retired sweep was what re-presented such an item
   ("refused and the demand declined, re-presented by the next sweep",
   `gated-drain-side-ops.md`); without it a declined demand gets no
   further offer and the item would strand. So the refused relay pushes
   the bare item, with no wake (the dead wake names the same registration
   generation as any later landed wake, and a late forward of it would
   clear that wake's outstanding mark), onto the postponed queue, keeping
   the attendant's count held so the item enters at most once. A pass pops
   each entry once, before fresh work and at the confirm, and attempts it
   as the owner of the count; its re-arm lifts the decline, and a decline
   leaves the item resting at the pool, not on the queue. Every entry is
   owed an attempt, so no pass may skip one: the epoch, idle proof,
   held-item buffer, and resweep debt still retire.

   | | Before step 3 | Step 3 |
   |---|---|---|
   | Enters | every gate miss | an item whose delivery the pool refused |
   | A pass | sweeps every entry, requeues declines | pops each entry once, attempts as owner |
   | A decline | back on the list | rests at the pool, armed |
   | Guards | epoch, idle proof, buffer, resweep debt | none |

   The scheduler keeps **held wakes**, not a postponed queue: its worker
   is bound to come (counted demand, replacing the nudge) and its attempt
   is short and never blocks, so the missed relay is honestly landed, the
   balance stays protected, and the decline-and-re-arm churn a wave's
   queue cannot avoid is avoided there. The delivered attempt takes the
   item out of the wake (the carrier gives back its item; identity
   retires), and "delivered, or popped from postponed" is the ownership
   signal.

   *Ruled 2026-09-15: the nested dispatch.* Its inline try on the body's
   goroutine loses the scheduler's postpone door. The try arms the
   scheduler's relay as the attendant, with the item, and on a miss
   leaves the item resting at the pool — the record's own concept
   ("stays registered at that resource as the resource's own waiter";
   nested submits "rest at the pool"). The root package gives the try a
   driver that offers `Relay` (the scheduler's listener and the item) on
   top of `workq.Inline`; the top-level blocking dispatch keeps the plain
   driver and its waiter. Build obligation for every attempt, this one
   included: once its decline brings the attendant's count to zero, the
   attempt touches the item no more — a scheduler worker may own it from
   that moment. Rejected: accepting the missed item as fresh scheduler
   work (a second attempt to reach the same resting place, queued behind
   newer admissions whose order is the pool's to decide); a postpone door
   onto held wakes (no wake exists to hold).

   Rejected for the postponed queue: holding a not-landed hint on a wave's
   queue (the wake is dead once declined); one shape for both queues (a
   decline on the scheduler adds churn its guarantee avoids); sending a
   wave's missed item to the scheduler (a skim handler runs on its wave's
   drive).

   *Built 2026-09-15.* One more ruling from a stillness the short sim found
   at build (seed 3180625191, traced: 94 orphan drains, four demands with a
   landed fill, no attempt, then endless refusals). A delivery that lands in
   a registration its worker then abandons (the park's confirm found
   something else to attempt) was forwarded by the waiter set's orphan
   path — sound while the item lived in the list, fatal once the item rides
   only on the wake: the rank declines whole, the attendant's count stays
   held, every later offer is refused. Ruled: **the queue answers for an
   orphan as for a miss.** `rdvq.Waiters.Init` takes the owner's orphan
   handler (nil forwards, the old contract), and the engine's stashes the
   delivery exactly as a missed relay does — held as counted demand on a
   spawning queue, postponed as a bare item with the wake forwarded on a
   wave's queue. The abandoning worker passes again at once and finds the
   stash. Rejected: two settles on the wake ("attempted and declined" versus
   "never attempted" — pushes queue knowledge into the wake); attempting
   under the registration (nothing starts under a registration).
   *Amended 2026-09-27 (PN):* the orphan handler is gone; the transport
   hands a late delivery to the worker as received, the worker attempts it
   in its next pass (outside the registration), and only a park that ended
   the drive leaves the queue to stash it as above (`Accepted.keepLate`).
   *Amended 2026-10-17 (PN):* that worker delivers it to the queue again
   (`Accepted.deliver`), so another parked worker takes it; a stash with no
   wake left such a worker asleep beside the postponed item (traced, plan
   0x806896e774e5fea3). See docs/notification-conservation.md. Also at
   build: the errored attempt frees the item and the scheduler worker
   traces the error and goes on (a resource-authored refusal is the unit's
   failure, not the worker's); `Execution` is `Starting`/`Started`/
   `MayBlock`/`Delivered`, and `Registering` is the nested dispatch's driver.
4. **Docs, sim oracle** (every item is fresh, attempting, or registered
   at a resource owing a delivery; fact conservation across
   minted→delivered→settled), **full sim gate with control**, census re-run
   (attempts/start should approach 1 + the joint premature bound), tail
   latency (the single backlog nbcq is the thing to watch).
   *In progress 2026-09-15/16.* Docs: `../notification-conservation.md`,
   `../glossary.md`, and the three plan records amended. Full gate: gate18
   (step 3's commit gate, 126/126 with control). Census re-run (census5,
   `.claude/census-2026-09-15/`, census4's seeds): attempts per start
   2.35→1.47 default, 1.93→1.56 gated, 1.66→1.19 zero-delay; the
   wake-delivered attempt declines 6–14%, the joint premature bound as
   predicted; the remaining waste is the wave queue's refusal path —
   40–69% of deliveries find no drive parked, and the postponed
   re-attempt declines 58–99% because the declined rank's balance lent
   away first. That is the price of never freezing capital behind a
   captured pump, ruled and kept; a bounded hold has no principled bound
   (ruled 2026-09-16). The census also found the attempt's outcome switch
   checking the error before the start, so a started item reporting its
   own error was settled as an errored attempt (inert, the claim had
   retired the demand); fixed.
   *Oracle ruled 2026-09-16: satisfied structurally, no counters.* After
   step 3 no engine state exists in which an item rests unattended, so a
   violation is a lost delivery, which is a hang the gate detects with a
   dump naming the stranded demand; a landings-against-settles count
   would fire later and say less (a wake dropped unsettled leaves an item
   nobody attempts, the same hang; a settle without a landing is a
   generation-guarded no-op). What stands as the oracle: the controller
   panics if recycled holding a delivered wake, the wave queue panics at
   Reset with postponed work, the unit pins on the new invariants, and
   the sim gate with control.

   **Follow-on (recorded 2026-09-16, not built): the saturation
   measurement.** A core promise is that a workflow is bounded only by
   its most constrained resource, so along one dependency chain exactly
   one resource — a permit pool, executor capacity, or the CPU — is
   saturated in steady state. That global form decomposes into two local
   invariants the code already asserts: a party waiting on a resource
   holds no unit of any other (pot-at-park, the park brackets), and no
   resource has idle capacity while something waits on it (pot-empty plus
   delivery liveness, the permits model). The global form is a
   measurement, not an oracle: it is per chain (independent paths have
   independent bottlenecks), transient at every fill, and the sim's bodies
   are sleeps, so CPU saturation appears only in the zero-delay families
   where the framework is the CPU consumer. To build: a sampler in the sim
   reading each pool's in-use against capacity, the executor pool's active
   workers, and runnable goroutines against GOMAXPROCS, on a fixed
   interval; per plan, the fraction of samples with each resource
   saturated and with two or more saturated on one chain, chains taken
   from the plan's op graph. Build after the tail-latency campaign, which
   needs the same sampling scaffold; it also puts the wave queue's
   refusal churn in context.
