# Funnel instances: one per wave, or many

Status: agreed, not built. Its hand-off and its waiting rules must be derived again from
`inline-accumulate.md`, and the rulings of 2026-11-27 reverse its rule for a zero return (`TODO.md`,
A2 to A5).

*Settled with PN point by point, 2026-10-25 to 2026-11-01, in the funnel
instance cap design item (WORKING_NOTES.md, "FUNNEL INSTANCE CAP" and its
items 1 to 8). It follows the body-backpressure design (485e81c) and keeps
the two lifetime guarantees of `funnel-lifecycle.md`. Not built at the time
of writing; what must come before the build is at the end.*

## The problem

A funnel folds inputs into accumulator instances. Today the framework may
run several instances for one (funnel, wave) at once, and a user who needs
one instance — a running aggregate, an ordering window — is told to cap the
funnel with `WithLimits(NewSemaphore(1))` (`funnel.go:36-43`). The
resequencers do exactly that (`resequencer.go:122-135`).

A limiter cannot give that guarantee. An accumulate holds its instance, with
the instance's `mu`, for the whole `Accumulate` (`funnel.go:917-989`). If a
framework wait inside `Accumulate` parks, pot-at-park releases the body's
unit, and the next accumulate finds no idle instance and allocates a second
one. Under candidate A of the body-backpressure design, a nested submit that
misses at a busy limiter parks, so this becomes the common case. For the
resequencer the second instance is a second window that starts again at the
first sequence number, and values strand.

The reason is that an instance is not a permit. A permit is a resource a body
uses while it executes, and pot-at-park lends it out while the body parks. An
instance is held through a park, because its state is in use on the parked
goroutine. That is the `suspendable()` split of the superseded resource design
(concurrency yes, memory no; `docs/limiter-suspend-resume.md:228-233`). The
number of instances is an intrinsic resource of the funnel, and the funnel
must control it itself.

## Two kinds of funnel

`NewFunnel(factory)` gives **one instance per wave**. `NewMultiFunnel(factory)`
gives **many**, kept in a per-P LIFO pool. Both return `Funnel[T]`.

**No construction wave.** Neither constructor takes a wave. A funnel resolves
its wave at each submit, as launchers and skimmers have done since 39910de
(`resolveWave`, `wave.go:993-1006`): the wave set with `In(wave)`, a value
copy, or else the ambient wave of the body the submit runs in; outside any
body and without `In`, the submit panics. This is the locked surface of
2026-06-21 ("Ops are wave-agnostic … Routing = ambient + op.In(wave)"), which
39910de applied to launchers and skimmers and deferred for funnels "because a
funnel Flush body does not stamp the ambient wave". That reason no longer
holds: the scheduled flush's body context is borrowed with the instance's
wave (`newBorrowedMeta(…, fi.wave, …)`, `funnel.go:515`; `bodyctx.go:46-48`),
and the inline flush runs on the accumulate's context, which carries the same
wave. A construction wave is also wrong once a pool has a default wave
(`WithPool`). Instances are already kept per (funnel, wave), in the wave's
map keyed by the funnel's id, so a funnel used in several waves gets separate
instances in each with no change. The resequencers follow:
`NewResequencer(start, handler)` and `NewRangeResequencer(start, handler)`,
each with `In`, keep one window per wave, each starting at `start`.

The single instance is the default because it is correct for every
aggregation. Several instances are correct only if the downstream accepts
partial aggregates, whose number is nondeterministic by design, so a user
opts into that concurrency. "Reducer" was rejected as the name: it is a term
of art from map-reduce and means nothing to a reader from elsewhere.
`NewMultiFunnel` was preferred to `NewConcurrentFunnel`, which reads as an
execution limit; the visible contract is several partial aggregates.

**Convenience constructors.** `NewAccumulatorFactory` stays, because it lets
the compiler infer `T`, and it returns `AccumulatorFactoryFunc[T]`.
`NewFnFunnel` and `FuncAccumulatorFactory` go: both kinds take a factory.
The error factory goes too, because it is broken: `FuncErrAccumulatorFactory`
copies the same two functions into every instance (`accumulator.go:198-200`),
so instances share state, race when concurrent, and are never reset between
lives. `NewErrAccumulator` and the error aliases stay; an error funnel is
`NewFunnel(NewAccumulatorFactory(func() ErrAccumulator {…}))`.

**What was cut, and why it is deferred rather than rejected.** The design
first decomposed a funnel into a lifecycle concern (mint and retire, with a
counting cap) and an idle-pool concern (FIFO, LIFO, balancing), composable in
layers: a cap per funnel per wave, per funnel across waves, per wave across
funnels, or over everything. Three findings cut it back:

- *Any scope wider than one (funnel, wave) needs eviction.* Its slots can be
  held by idle instances of another pool, which flush only at their own drain
  or deadline, so a waiting mint must make a counted pool evict. That is new
  machinery and goes against the no-tuning goal; the memory such caps bound
  belongs to memory pacing.
- *FIFO has no semantic use case.* Under size-triggered flushes it fills every
  instance at the same rate, so they flush as a herd; under deadline flushes
  it keeps many mid-size flushes coupled in time. LIFO lets cold instances
  drain and the working set shrink to the input's concurrency. Its only
  argument is contention, which per-P sharding addresses (the rdvq lesson:
  one hot top word does not scale).
- *A cap above one has no user.* Under LIFO the live count is the peak of
  concurrent accumulates since the last flushes, which an accumulate limiter
  already bounds, plus parked accumulates, which memory pacing bounds. The
  real case for a cap above one is a resource each instance holds, such as a
  connection. That is not the recommended shape: a connection acquired and
  released on each `Flush` is a resource a body uses while it executes, which
  is the limiter model, so it is `WithFlushLimits`.

Deferred with them, until a concrete use case: the lifecycle policy and its
option, the external wake hook and a dynamic cap, eviction and its selection,
a public pool element with a generation-guarded handle, and the element
methods `FlushNow()` (the sweep already does it, `funnel.go:382-407`) and
`TryFlush()`.

**Identity.** A builder copy (`WithLimits`, `WithFlushLimits` and the rest)
carries per-submit configuration and keeps the funnel's identity, as today
(`funnel.go:137-140`): two copies with different limits feed the same
instances. For a single-instance funnel they feed one aggregate. A reversal
— every builder makes a new funnel — was ruled while the instance policy was
itself a builder, so that copies sharing an identity would share a policy
with no mismatch check. The cut removed the policy builder, since the
constructor fixes the kind, and the reversal was withdrawn. The other reason
given for it, that launchers and skimmers have no identity
(`launcher.go:38-45`, `skimmer.go:29-35`), supports either reading: an op
with no state behaves the same whether a copy is the same op or a new one.

## Words used below

- An instance is **held** while a party has it exclusively. A new item that
  wants it waits, and then uses the same instance.
- An instance is **unreachable** once the (funnel, wave) no longer points at it.
  The next item allocates a new one, and the old one can flush without
  blocking anyone. `detached` already means this (`funnel.go:438-445`).
- A flush **wins at the drain** when the delay queue drains its scheduled
  entry; from then `ClaimForFlush` refuses everyone else
  (`internal/delayq/delayq.go:320-326`). The winner flushes and owns the
  shell, which is what lets today's inline winner recycle it
  (`funnel.go:976-980`).

## Scheduled flushes become wakes: `PostponeFlush`

At its scheduled time an instance is not necessarily due. A lease may have
been extended since `Accumulate` returned its deadline. So the scheduled time
becomes a wake in lieu of a new value, not a forced `Flush`. An accumulator
may implement an optional method, found by capability discovery:

```go
PostponeFlush(ctx context.Context) time.Time
```

It is called when the scheduled flush is due, and its answer has the meanings
of `Accumulate`'s returned time: a later time postpones (the entry is
replaced), zero postpones to the drain, a past time flushes now. It has no
error return. An accumulator without it keeps today's forced flush. The
mandatory flushes are unchanged: the sweep, and a past deadline from
`Accumulate`. The accumulator is the only authority on its deadline: its
answer replaces the entry, with no "earliest wins" merge.

It is not folded into `Flush`. The flush limits are taken in `Execute`
(`funnel.go:527-532`) before `Run` calls `Flush`, so a `Flush` that declined
would have waited for and held permits for nothing; folding would also need a
"final" flag and would break "no further calls after `Flush`"
(`accumulator.go:85-88`). The names weighed were ShouldFlush and ConfirmFlush
(they read as yes or no, and "confirm" is the internal pre-wait check),
CheckFlush, ReviewFlushDeadline and its relatives (at the call the flush is
already due, so a review would need the old deadline passed in), and
RescheduleFlush (it collides with the delay queue's `Reschedule`).

**Where it runs.** The due entry's `Execute` hands the instance to the
executor with no permits, as a wake trip. `Run` takes the instance and asks.
On a postpone it reschedules and gives the instance back. On "flush now"
with no flush limits there is nothing to acquire, so it keeps the instance,
makes it unreachable and flushes. With flush limits it keeps the instance
through the non-blocking registering try of a nested dispatch
(`ctxmeta.go:324-338`), since the try does not wait: a hit makes the
instance unreachable, claims and flushes; a miss gives the instance back and
rests at the pool, and its delivery runs `Execute`/`Run` (take, make
unreachable, claim, `Flush`) without asking again. Two placements were rejected. Asking in
`Execute` breaks the rule that a controller's pass never blocks
(`internal/workq/execution.go:22-25`) and runs user code on the scheduler
(`wave.go:866-867`). Asking after the gate holds permits for nothing.

One gap is agreed in principle with its shape open: a hit under a
non-blocking driver hands off to the executor today (`funnel.go:533-536`), and
on the wake trip it must run in place, which needs a driver that reports that
it is already on an executor.

## The single-instance kind

### The wait

The backpressure must be close to one item ahead, but not a plain `mu`: a
waiter must see its ctx end, must hold nothing another party needs, and must
not keep the instance idle while it waits for an executor (the duty cycle).
Two channels of length 1 belong to each (funnel, wave):

- **The admission channel.** The submitter sends `struct{}` into it before it
  goes on, and the send blocks while another item already waits. The item
  that takes the instance receives one value just before it calls
  `Accumulate`, which frees the slot. So at most one item waits while one
  accumulates, and the next is ready when the current one ends. The send is a
  framework wait: it selects on `ctx.Done()`, and a nested submitter's send
  opens the lazy park bracket. An item that sent and then ends before
  `Accumulate` receives one value without blocking, so the slot does not
  leak; the values are alike, only the count matters.
- **The instance channel.** The item takes the instance by it, and the end of
  each `Accumulate` gives it back. The waiter sits on its executor goroutine
  — at most one per (funnel, wave), apart from self-submits — so the
  hand-off gap is closed.

A **self-submit** — a submit from inside the instance's own `Accumulate` —
skips the send: it would block on a full buffer whose waiter cannot start
until that `Accumulate` returns. This is the skim-handler rule's form: a
submit must not wait on a count that only its own goroutine can lower.

The channels belong to the (funnel, wave), not to an instance. That is what
lets a flush make its instance unreachable without making new submits wait.

### Take the instance, then claim

On the executor the order is: take the instance, the run-boundary claim
(`funnel.go:1022`), the admission receive, `Accumulate`. While the item
waits for the instance it holds only its reservation and is **told absent**
(rule 3 of `capital-movement.md`): it comes back to its demand only when the
holder gives the instance back, which is progress — as a block-and-help owner
is absent while its session runs a helped body (`capital-movement.md:77-80`).
This is a new source of absence, and each change of it runs an evaluation.

Claiming first deadlocks. Take a limiter L of one unit that the funnel uses:

1. *Self-submit.* A's submit parks, its bracket puts A's unit in the pot, and
   the child gets it. The bracket closes at the end of the submit and A must
   reclaim its unit before `Accumulate` goes on (`pot-at-park.md:145-153`).
   The child claims the unit and waits for the instance. The claimant recall
   moves only reservations, so A waits for the unit and the child for the
   instance.
2. *Another submitter B.* B is senior, gets A's potted unit, claims it and
   waits for the instance, while A's downstream child waits at L.

A park bracket on the instance wait would also fix both, since a framework
wait on other work must bracket. But it costs a claim, a release and a
reclaim on each park, where wait-then-claim costs one claim. Absence is
needed because the time from grant to claim is the driving window, where a
present senior is never drained (`internal/permits/ledger.go:888`,
`capital-movement.md:60-65`); without it case 2 stands under wait-then-claim
too. Case 1 needs only the claimant recall, which moves every demand to the
front claimant (`internal/permits/ledger.go:760-772`).

The cost that remains is the cost of a limiter on an accumulate: if a senior
drained the reservation while the item waited, the item waits as a claimant
while it holds the instance (`permithandle.go:281-312`). Without accumulate
limits there is no reservation and no claim.

### No `mu`

Today `mu` has three users — the owner path (`funnel.go:927`, `:939`, held
for the whole accumulate and any inline flush), `Run` (`:579-582`) and the
sweep (`:388-404`) — and it protects the accumulator, `detached`, the fan-in
fields and the rolling driver pin (`:424-500`). In the single-instance kind
every one of these has another order. Accumulate, the wake and the scheduled
flush's take hold the instance channel. After the instance is unreachable the
flusher is the only party that can reach it, and since it owns the shell it
recycles it after the flush, so a spent shell is never left reachable. The
delay-queue calls are made under the channel, which the delay queue never
waits on. The multi-funnel keeps `mu`.

### A park inside `Accumulate`

An `Accumulate` that parks, for example a nested submit under candidate A,
keeps its instance, because its state is in use on that goroutine's stack.
In a multi-funnel other submits allocate instances, and batches shrink until
LIFO drains them. In the single-instance kind the funnel stops for the park.
No mechanism can give the instance up, so the lever is guidance: emit from
`Flush`, or return a past deadline so the flush emits, and do not make
blocking downstream submits from `Accumulate`.

The resequencer is the one case where user code that can park belongs in
`Accumulate`. Its handler runs
inside `Accumulate` (`resequencer.go:149-163`) and stays there: it is the
serial consumer, and while it parks for value n, value n+1 cannot be
delivered anyway, so the stop is the correct backpressure. On the
single-instance `NewFunnel` with no limiter, its one window per wave is
guaranteed. Moving the handler behind a skimmer was rejected: order would
then hold only while one goroutine pumps the wave, and with several `Skim`
callers the handlers would run concurrently, breaking both "ascending order"
and "needs no internal synchronization" (`resequencer.go:12-14`, `:38-41`).

## The flush

### The orders

- **Inline** (`Accumulate` returned a past deadline): make the instance
  unreachable at once, then acquire and claim the flush permits, then
  `Flush`. The accumulator asked for a flush now, so nothing more may go into
  that state, and new submits must not wait for the flush's permits. The
  acquire is the registering try, because a blocking permit wait would keep
  an executor goroutine waiting: a hit flushes inline; a miss leaves the
  unreachable instance at the pool as flush work, and its delivery runs
  `Execute`/`Run` without taking the instance. This closes the gap that the
  inline flush skips the flush limits today (`funnel.go:692-704`), which
  `WithFlushLimits` does not allow (`:164-166`).
- **Scheduled:** ask `PostponeFlush` first, if the accumulator has it, then
  reserve the flush permits,
  then take the instance and make it unreachable, then claim, then `Flush`.
  While the flush waits for permits the instance stays reachable and keeps
  taking accumulates, so the batch grows and nothing stops. The take comes
  before the claim, as for an accumulate. Reserving before the ask would give
  a postponed reservation back unused.
- **The sweep** already makes the instance unreachable first
  (`funnel.go:395-399`), so it follows the inline order.

The accumulate's permits are released as soon as `Accumulate` returns, before
the inline flush acquires. Today they are held until `Free` (`funnel.go:1038`),
after the whole `Funnel` call, so they cover the inline flush and the
push-back.

### The arbitration stays at the drain

The win at the drain decides who flushes and who owns the shell, as today.
Making the instance unreachable is a separate step, done by whoever holds the
instance first: the losing accumulate that asked for a flush now, or the
scheduled flush when it takes the instance. Rule R1's premise — "the pending
`Execute` flushes soon" (`funnel.go:692-711`) — is gone, since that `Execute`
may wait long for permits, so the loser no longer leaves the accumulator
reachable.

Whoever makes the instance unreachable records it on the instance as its last
write. The winner reads it first: if it is set, the winner flushes at once
without taking the instance; if not, it takes the instance channel and checks
again, which also covers a loser that acts while it waits. Without the read,
the winner's take could wait for an accumulate of the *new* instance for
nothing.

Moving the win to the step that makes the instance unreachable was rejected.
The channel gives a party the (funnel, wave), not an instance, so a scheduled
flush that had already fired would have to check that the (funnel, wave)
still pointed at *its* instance, and a shell recycled and reused as the new
instance passes that check.

### Flushes may overlap

A new instance may accumulate and flush while the old one waits for permits
or runs `Flush`, so aggregates can reach the downstream out of order. That is
acceptable. A user who needs order submits to a skimmer from `Accumulate` and
leaves `Flush` empty. It works because the accumulates of one (funnel, wave)
run one at a time, across instances too: the inline flush starts after
`Accumulate` returns, and the scheduled flush takes the instance before it
makes it unreachable. A skim submit is not a work submit, so the body wait
does not park it. Two conditions, to be documented: one goroutine pumps the
wave at a time (`skimmer.go:17-23`: "serialization across goroutines is the
caller's"), and the skimmer has no limits, since a value that misses at a
limiter rests at the resource and fresh values pass it
(`internal/workq/accepted.go:20-30`).

### A zero return removes a pending deadline

Today a future deadline replaces the earlier one, because `Reschedule`
re-adds or updates the entry (`funnel.go:705-711`), but a zero return does
nothing, so an earlier entry still fires (`:688-691`). The contract says zero
means "Flush need not be called until the framework drains"
(`accumulator.go:77-82`). So the latest return wins for zero too: a zero
return removes any pending entry and reports whether it had already drained,
which the multi-funnel's return step needs. This needs a new delay-queue
operation that returns the entry to "never scheduled". `ClaimForFlush` cannot
serve: it leaves the "removed" mark, and the sweep's `ClaimForFlush` would
then refuse and skip the instance. The alternative, today's behavior plus a
query for "drained", was rejected.

## The sweep

The sweep runs on each change of the wave from Closed to Flushing, on the
goroutine that ended the last work or called `Close`, and runs no user code
(`wave.go:332-356`). Today it can still *wait* for user code: a
deadline-driven flush leaves its instance cached (`funnel.go:441-445`) and
holds `mu` through `Flush` (`:579-582`), so the sweep's lock (`:388`) waits.

In the single-instance kind, no work is in flight when the sweep runs, so
only a drain winner can hold the instance channel: a scheduled flush at its
take step, which gives the channel back before `Flush`, or a wake running
`PostponeFlush`. The second is a gap. A wake that postpones after the sweep
has passed leaves the instance unflushed: a later time delays the wave's
Done, and zero never flushes, since the drain's sweep has already run. That
would break guarantee 2 of `funnel-lifecycle.md` (every instance is flushed
before its wave drains to Done).

So the sweep makes a **non-blocking try** on the instance channel. A miss
means a drain winner holds it, and the sweep skips the instance. A hit reads
the current instance and calls `ClaimForFlush`: on a win it makes the
instance unreachable, gives the channel back and hands the instance to the
scheduler (the inline order); on a loss a drain winner owns it. A wake that
postpones reschedules, gives the channel back, and **then** reads the wave's
stage; if the stage is Flushing it calls `ClaimForFlush` and on a win flushes
without asking again. "Give back, then read" closes the race: if the wake
reads before the change to Flushing, the sweep's try comes after the give
back, so it hits and wins.

Rejected: the sweep waits on the channel. That overrides a postpone by
itself, but the transition goroutine would wait for user code.

## The multi-instance kind

**The inline flush.** The winner is already unreachable, because the
accumulate popped it. The rules carry over: the accumulate permits are
released when `Accumulate` returns; the flush limits use the registering try,
and on a miss the instance is marked `detached`, given to the pool as flush
work and recycled by its `Run`; the loser sets `detached` and does not push
the instance back (`funnel.go:976-987`), and the drain winner's `Run` recycles
it. R1 becomes "live but unreachable", not "live in the cache".

**The scheduled flush.** Today the instance stays in the cache queue while the
flush runs, and an accumulate's pop locks every instance it pops
(`funnel.go:927`), so a pop that finds a flushing instance waits for the whole
user `Flush`, holding its claimed accumulate units (the claim precedes
`Funnel`, `:1022-1026`). Under candidate A that wait deadlocks when the
`Flush`'s downstream submit parks on a limiter those units belong to. The
cache queue cannot help: `nbcq` pops only from the front, the limitation that
already made spent shells recycle lazily (`funnel-lifecycle.md`).

The per-P LIFO stack replaces the queue, and it is **intrusive and doubly
linked**: its links live in the instance, so the take can unlink an instance
from the middle. The multi-funnel's take then makes the instance unreachable
as in the single-instance kind, so no pop ever finds a flushing instance,
`mu` is not held through `Flush`, and the flusher always recycles the shell.
The take has three cases:

- already `detached` (by a loser or the sweep): flush at once;
- idle in a stack: unlink it under that stack's lock (the instance records
  which stack it is on);
- popped by an accumulate: wait on `mu` for that accumulate to end; its return
  step does not push back an instance whose entry drained, but sets
  `detached`.

The wake unlinks the instance while it asks and pushes it back on a postpone.
The sweep unlinks each instance under its stack's lock, which is framework
code only; on a lost `ClaimForFlush` it sets `detached` and the drain winner
flushes at once; a wake that pushes an instance back after a postpone makes
the stage check above.

Rejected: keeping the pop's blocking lock (the duty-cycle loss and the
deadlock); `TryLock` in the pop and the sweep with an atomic `detached`
(reasoned from the front-only queue, it loses a shell to GC on one race and
drops a postponed instance from the cache); releasing `mu` after the take with
a new "flushing" state (more state).

## Submits

**Top-level submits block-and-help.** A top-level submitter that finds the
admission channel full waits by block-and-help: the send is one more case in
block-and-help's select, beside the wave's work (`wave.go:479-515`), in a
session, so the submitter is present. This is candidate A's rule, "helping
depends on whether the goroutine may pump, not on the ctx being top level". A
plain block would deadlock in the framework's own waits: the body wait is
notified only by the consumer's pumps, so an `Accumulate` whose work submit
parks there while the consumer blocks on the send would wait for the consumer
while the consumer waits for it. A `TrySubmit` deadline ends the wait with
false, as for a permit wait.

**The order of a submit's waits.** A body's submit to a single-instance funnel
can make three waits:

1. *the body wait* — it parks while its wave has more than one unskimmed
   value, until the consumer starts a handler;
2. *the admission send*;
3. *the dispatch* — it gets the permits and hands the item off
   (`ctxmeta.go:317-371`); a permit miss parks under candidate A.

The admission send comes before the dispatch because it bounds the items:
dispatched first, items would hold permits and be in flight before
admission, and many could wait for the instance with reservations held for
items that cannot start. The body wait comes before the admission send for
the reason already recorded for it — it is a precondition for producing more
work — and because a submitter that held the admission slot while it waited
for the consumer would keep the next item out while the instance stood idle.
The park bracket is unchanged: one per submit, opened at the first of the
three waits that really parks, closed after the hand-off; no user code runs
between the waits, so no claimant cycle forms between them. A self-submit
makes the body wait (the consumer's pumps lower that count, not its own
goroutine), skips the send, and dispatches as usual. A top-level submit
follows the same order — `yield`, the admission send, the dispatch — with the
last two by block-and-help under the bracket that already covers a top-level
dispatch (`ctxmeta.go:347-364`).

## The build

**Call sites.** 31 Go sites outside `funnel.go` change: 20 use
`NewFnFunnel`, 10 `NewFunnel` (the sim and the resequencer among them), one
`NewErrFunnel`. Every site drops the wave argument, and a site that submits
from the top level adds `.In(wave)`, as 39910de did for launchers and
skimmers. Under the API-first rule each is updated before the build, in
one of three classes, decided per site against its test: both kinds (behavior
both promise — flow and tag rules, origin, contexts, drain cycles, the
flush-limit gate, allocation floors and benchmarks; most sites), because the
kinds reach the instance by different paths; `NewMultiFunnel` only (more
than one instance at a time in a wave, such as `funnel_limits_test.go:40`,
`:91`); `NewFunnel` only (the single-instance rules and the resequencer).
Both constructors take a factory and return `Funnel[T]`, so a test for both
kinds loops over the two.

**Docs.** The live docs are rewritten: the `Funnel` type doc
(`funnel.go:20-50`), the constructors, the `Accumulator` contract (the zero
return, `PostponeFlush`, the guidance on `Accumulate`, the error adapters),
the `Submit` docs (a nested submit can make the three waits; a top-level
submit to a single-instance funnel waits), the resequencer's doc, `doc.go`,
`README.md`, `docs/programming-model.md`, the ordered-output pattern and its
conditions, `CHANGELOG.md`, and the false comment at `funnel.go:1035`, which
says the normal completion "already released at body end". Decision records
are marked superseded, not rewritten (`docs/decisions/API_DESIGN.md:874`,
`:444-477`, `:384-402`, `:697-699`), and the dropped facets go into
`docs/decisions/surface-lineage.md`. History and older plan documents stay as
they are.

**Tests.** Each test fixes its order with control points in user code — an
`Accumulate`, `Flush`, `PostponeFlush` or task body that blocks on a channel,
as `flush_limits_test.go:30-75` holds a limiter with a blocked task — and no
test hooks go into the framework. One test per rule: one instance at a time;
admission backpressure; the self-submit; a departure on ctx; top-level
block-and-help; the inline registering try, hit and miss; the loser; the
`PostponeFlush` answers and the race with the sweep; a zero return; the early
release of the accumulate permits; the resequencer under a parking handler;
for the multi-funnel, no pop waits for a `Flush` and the loser is not pushed
back; an op with no wave resolves inside both kinds of flush (`skim_test.go`
covers task, accumulate and skim bodies, not a flush); the rewrite of
`TestNewErrFunnel`; allocation floors for each kind,
without `-race`.

**The sim.** Today the sim's `Accumulate` always returns zero ("No flush
deadline in v1", `internal/sim/run.go:684`), so every flush in the sim is a
sweep flush, and the scheduled flush, the inline flush and the loser are never
exercised. The plan gains: the kind as a dimension; drawn deadlines (zero,
future, past); a drawn `PostponeFlush` (absent, or answering later, zero or
past); a drawn self-submit, bounded by a hop count on the value; oracles for
the single-instance kind (at most one `Accumulate` at a time and one
accumulating instance per (funnel, wave)); and the deadlock cases above, a
one-unit limiter shared by a funnel's accumulate limits and its downstream
submit. A large seeded `-race` batch of `TestBySimulation` is green before the
commit, with the biased families at 600 s from the first campaign.

## Open

- **The per-P intrusive stack** is not designed: a doubly linked list with a
  lock per stack, removal from the middle, the instance recording its stack.
  It replaces the cache queue as a whole, so it comes before the build.
- **The executor driver** for the wake trip's hit (above).
- **The delay-queue removal** for a zero return.
- **The sim's limiter sharing** between a funnel and a task is not checked.
- **The fan-in clone's wave.** The flush's fan-in context (`flowFanInContext`)
  is not checked to carry the instance's wave.
- **Two waits in today's code** (TODO.md): whether the scheduled flush's claim,
  then its unbracketed wait for `mu`, and the sweep's wait for a user `Flush`
  can deadlock. The design removes both, so a trace matters only if today's
  code ships before the build.
