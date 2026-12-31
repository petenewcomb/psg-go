# Serial order from fan-out to fan-in

Status: partly built. Step 1 is committed (994e3dc); `funnel.md` supersedes step 2 and the shards. Step 3 is proposed.

Status when written (2026-12-26): the rule and its scope are rulings by PN. Steps 1 and 2 are agreed and
built in a worktree, uncommitted. The shards of step 2 too. Step 3 is a proposal.

## The rule

If one submit to an op returns before the next submit to that op begins, a serial fan-in of
that op sees the two values in that order.

- A *serial source* is whatever makes those two submits, one after the other. The rule does
  not name it: it can be one body, one handler, or a series of `Accumulate` calls.
- A *serial fan-in* is one funnel instance, or a skimmer while only one goroutine pumps its
  scope.

The rule is for one submit step. Tasks between a source and a fan-in finish in any order;
putting that order back is the `Resequencer`'s work. The rule composes: a serial fan-in is
itself a serial source, so a chain of serial stages keeps the order from end to end.

In scope:

- skimmers, with and without limits; order is per skimmer, not across the skimmers of a scope;
- funnels with one instance and with several; with several, each instance sees its own values
  in order.

Not in scope:

- values submitted from `Flush`. The guidance in `funnel-instances.md` ("Flushes may
  overlap") stands: who needs order submits from `Accumulate`. Its condition that the skimmer
  has no limits goes away;
- sharding of a skimmer's queue by source. A source that the framework cannot name (submits serialized
  by a user's mutex, say) keeps its order for free while there is one queue. If a queue is
  sharded later, such a source can be left out, or marked by the user, as `RegulatedBy` marks
  a shared Regulator.

A second pump takes a second goroutine that the user starts. The docs must say that a
top-level submit is enough to make that goroutine a pump. Several pumps stay allowed (PN
2026-12-28): the order is lost without a report, which is documented, and everything else
must stay safe.

## Where it fails today

Laptop, one pump, rounds with at least one inversion
(`.claude/evidence-2026-12-24-handler/order/`):

| Source and fan-in | Inverted | Cause |
|---|---|---|
| handler, skimmer without limits | 3 to 16 of 300 | A value that meets a closed gate rests there. The scheduler puts the resting values on the queue in parallel, and a newer value that finds the gate open passes them. |
| task, skimmer with 2 or 4 permits | 1 to 4, 36 to 44 of 200 | A value that misses a permit waits at the limiter, and the pump attempts the next one. |
| any source, funnel without limits | 13 to 21 of 200 | Each worker has a value first and then looks for an instance. |

By reading, not measured: a handler's submit to a *limited funnel* can also be passed, since
a handler does not wait for permits. `NewSemaphore(1)` showed 0 of 600 with sources that
never met this.

## The design

One concept: **a value takes its place at the submit, and leaves from the front.** Each gap
above is a point where a value has no place yet, or leaves from another point.

### 1. A handler's skim value goes on the queue at once

The value does not rest at the gate. It is on the scope's queue, and counted in the skim
backlog, when the submit returns.

The gate exists to hold back new work. A handler's value is old work (PN 2026-12-25), the
handler cannot wait, and a resting value uses as much memory as a queued one. Counting it
at once also holds back new submits sooner. This settles the TODO item "whether a handler's
skim values should rest at all".

### 2. A funnel worker takes the instance first, then the value

A funnel has one queue of values that are ready to run. A submit puts its value there and
asks the executor for one run. A run takes an idle instance, or makes one, and then takes the
*front* value of the queue. Runs and values are equal in number, so a run always finds one.

An instance is held by one run at a time, so the values it gets are in queue order. The
choice of instance is still made by a free worker, so no value waits behind a busy instance
while another is idle. The single-instance funnel of `funnel-instances.md` admits one
value at a time and needs no second rule.

**Shards** (PN 2026-12-26: accepted, with no borrowing between shards). One queue for each
funnel makes quick accumulates on many processors meet in one place. The rule is about what one
instance sees, so the queue can be split if an instance belongs to one shard for its whole life:

- a shard has ready values and idle instances, and starts with one shard for each funnel;
- a submit puts its value in the shard of its processor, and gives the executor one run for
  *that shard*;
- a run takes an idle instance of its shard, or makes one, and then the shard's oldest value.

A source that moves to another processor puts its later values in another shard, and so in
another instance. Each instance still gets its values in the order of the submits, whatever the
source is, so a shard needs no id of a source. An instance never moves: in another shard it could
get a value older than one it has. The cost is more live instances and smaller batches, so the
shards grow only when processors collide. A funnel with one
instance has one shard.

A flush takes its instance out of the shard before it runs `Flush`, so no run waits for a flush.
The flush gets its permits first. If a run has the instance then, the flush gives the permits
back and does not wait, because the run may need them. The run starts the flush again when it
ends, with the instance already out of the shard.

### 3. A limited op has a line in front of its limiters

A value joins the line before it asks for permits. Only the front of the line asks. When it
has them it leaves (a funnel value goes onto the queue of step 2; a skim value's handler
runs), and the next one becomes the front. A body or top-level submit that waits for permits
waits in the line.

The line must come *before* the permits. If a value could hold permits while it waits behind
another, the front could wait for permits held behind it, a deadlock.

An op without limits has no line and pays nothing. Nothing changes for a launcher: its tasks
have no serial fan-in.

## What this changes, to be justified again

- **Shares at a shared limiter.** An op now has one party at the limiter instead of one for
  each waiting value. Two ops with 100 values and one value waiting get turns one by one,
  where arrival order now serves the 100 first. "The limiter's own queue stays in arrival
  order" (PN 2026-12-25) holds between the fronts only.
- **The counts of values short of permits.** `Regulator.permitWaiting` and the count per
  (pool, Regulator) close at more than one. They must count the line, or they never close.
- **Light values behind a heavy one.** They wait. PN accepted this: it is no different from a
  slow handler.
- **The rest of a handler's skim value** (`gateRestWork`) loses that caller. Its other callers,
  a handler's submits to launchers and funnels, stay.

## Open questions

1. **Who is "one skimmer"?** A line needs an identity that all copies share. A `Skimmer` is a
   plain value with none, and its Regulator can be shared by several ops. Proposal:
   `NewSkimmer` mints one; `In` and the limit methods keep it.
2. **A handler's submit to a funnel at a closed gate** rests, and can be passed as in gap 1.
   Joining the line, or the queue of step 2, at once would fix it, but these are work
   submits, which the gate holds back on purpose.
3. **The shares** above: is one turn for each op right, or must an op keep a share by the
   number of its values?

## Order of the build

Each step is green and measured on its own, with the runs of version A as the control.

1. Step 1, with a test of a handler that submits in a loop. It removes code.
2. Step 2, with a test for one instance and for several.
3. Step 3, after questions 1 and 3 are settled. It has the highest cost and the most risk.
4. The docs of `Skimmer`, `Funnel` and `Submit` state the rule and its conditions.
