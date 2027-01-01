# Funnels

Status: partly built. Reviewed with PN 12-28 and 12-29. Steps 2 to 6 of the build order are committed (12-30), step 7 is not built. What was
decided while building is under "As built"; PN is reviewing that part. *Not objected* means: put to PN on 12-29 as following from
earlier rulings, and not objected to.

The whole design of funnels, in one place. It replaces `inline-accumulate.md` and
`funnel-instances.md`, and the rulings on flushes of 2026-11-27 that were only in the notes. Dates in
parentheses are PN's rulings. What was tried and rejected on the way is at the end.

## The concept

**A launcher adds concurrency. A funnel and a skimmer bring it back together** (12-27). So a funnel runs
user code only where some goroutine is already on its way: an accumulate on the goroutine that submits the
value, and all flushes of a wave one after the other in one task. A user who wants more puts a launcher in
front of the funnel or launches from it. The framework does not couple what the user can put together.

Three things follow, and most rules below are one of them:

- **Nothing about a funnel needs a limit.** It adds no executions, so there is none to count.
- **An instance is not a permit.** A permit is lent out while its body waits. An instance cannot be: its state
  is in use on the stack of the goroutine that waits. So the number of instances is the funnel's own
  matter, and a party that holds one must not wait for what another needs.
- **An instance has one owner at a time.** User code in an accumulator never needs a lock.

## The public surface

```go
func NewFunnel[T any](factory AccumulatorFactory[T], opts ...Option) Funnel[T]
func NewMultiFunnel[T any](factory AccumulatorFactory[T], opts ...Option) Funnel[T]

func (f Funnel[T]) In(wave Wave) Funnel[T]
// Submit, SubmitErr, SubmitResult and their Try forms, on value receivers

type Accumulator[T any] interface {
	Accumulate(ctx context.Context, value T, err error) (FlushPlan, error)
	Flush(ctx context.Context) error
}
```

- **`NewFunnel` has one instance for each wave** (10-25). That is right for every aggregation.
- **`NewMultiFunnel` has as many as are in use at once** (10-25). It is right only if what comes after accepts partial
  aggregates, whose number is not fixed, so a user has to ask for it.
- **Neither takes a wave** (11-01). A submit finds its wave as a launcher's does: the one set with `In`, or
  else the wave of the body it runs in. A funnel used in several waves has separate instances in each.
- **No limits** (12-27): `WithLimits`, `WithWeightLimits`, `WithLimiterSet`, `WithWeightLimiterSet`,
  `WithFlushLimits` and `WithFlushLimiterSet` go.
- **Constructors that go** (10-25): `NewFnFunnel`, `NewErrFunnel`, `NewErrAccumulatorFactory`,
  `FuncAccumulatorFactory` and `FuncErrAccumulatorFactory`. The error factories share one state between all instances.
  `NewAccumulatorFactory` stays and returns an `AccumulatorFactoryFunc[T]`.
- *Not objected:* value receivers on the submits, as launchers and skimmers have.

### What `Accumulate` returns

`FlushPlan` says when the instance flushes, if at all (12-27; the names `FlushPlan` and `Discard` 12-29):

| Returned | Meaning |
|---|---|
| the zero value | no change. After the first value: flush when the wave closes |
| `FlushAt(t)` | flush at `t`; if `t` has passed, as soon as its turn comes. The submit does not wait for it |
| `FlushAtClose()` | drop the deadline: flush when the wave closes |
| `Discard()` | the instance is finished. `Flush` is not called |

An error does not discard the instance. It goes to the wave's drain, as today.

The zero value stays valid and has no named form (12-29). It is for `return FlushPlan{}, err`; examples and the user guide use the named values:
`FlushAtClose()` in an accumulator without a deadline, `FlushAt` with the same time again in one with a deadline.

### How a user finishes a batch

| The flush is | Do this |
|---|---|
| fast | send the batch in `Accumulate`, return `Discard()` |
| slow, and steady | in `Accumulate`, submit the batch to a launcher with a limit, return `Discard()`. The submitter waits only while all writers are busy |
| slow, now and then | return `FlushAt` with a time that has passed, and launch the slow part from `Flush` |
| due after a time, or at the end | `FlushAt(t)`, or nothing |

```go
func (a *batch) Accumulate(ctx context.Context, v row, err error) (streampool.FlushPlan, error) {
	a.rows = append(a.rows, v)
	if len(a.rows) == maxRows {
		return streampool.Discard(), a.Flush(ctx)
	}
	return streampool.FlushAt(a.started.Add(maxWait)), nil
}

func (a *batch) Flush(ctx context.Context) error { return a.write.Submit(ctx, a.rows) }
```

What the documentation must warn about:

- An accumulator that sends its batch and returns neither `Discard()` nor with an empty state sends it twice.
- An instance that empties itself and goes on keeps the flow tags of its old batches until it ends.
- A batch may go past its size after `FlushAt` with a passed time. A hard limit belongs in `Accumulate`.
- One slow `Flush` delays the wave's other deadlines, and slow flushes add up.
- In an accumulator of a `NewFunnel`, a wait stops the whole funnel.
- Batches can reach the next stage out of order: a flush of an old instance may run beside accumulates of a new
  one. A user who needs order sends from `Accumulate` only.

### `ConfirmFlush`

```go
ConfirmFlush(ctx context.Context) FlushPlan // optional
```

An accumulator may have this method, on an interface of its own (10-25, as `PostponeFlush`; form and name 12-29), called before a flush at a deadline. The flush task calls it at the instance's turn. If
the instance of a `NewFunnel` is busy then, the goroutine that has it calls it after the accumulate that is running ("An instance that is busy at its
turn"). It is not asked when the wave closes.

| Returned | Meaning |
|---|---|
| the zero value | the plan stands: `Flush` runs now and the instance ends |
| `FlushAt(t)` | the instance stays, and is asked again at `t`, or soon if that has passed (PN 12-31; before, a passed time meant to flush now) |
| `FlushAtClose()` | the instance stays |
| `Discard()` | the instance ends without `Flush` |

So before the close an accumulator with this method is flushed only if it returns the zero value. With the old rule a time that passed just after the method returned it ended an instance that was to stay.

It may take as long as it needs (12-29). The instance is held meanwhile, so what is true of a slow `Accumulate` is true here: submits to a `NewFunnel` wait, a `NewMultiFunnel` uses
other instances. On the flush task it delays the wave's other flushes, as a slow `Flush` does. If the wave closes while it runs, a postponement does not count: the same flush task
then flushes the instance.

## Accumulates

### Where they run

**On the goroutine of the submit, before the submit returns** (12-27), with the exceptions under "Values
in the list". An accumulate that waits inside the framework waits as its submitter could: on a goroutine that
pumps (the top level or a skim handler) its skim values go on the queue at once; submitted from a
task it waits as a body does, and the task's permits are lent out meanwhile.

It does not pump while it holds the instance: other handlers would run inside it.

### Values in the list

Each (funnel, wave) of a `NewFunnel`, and each running accumulate of a `NewMultiFunnel`, has a list of values that
wait for the instance. A submit that puts a value there returns at once. The list takes adds from any
goroutine and gives its values out in the order of their submits (`internal/pushlist`).

**A value that comes back up its own chain** goes in the list of the accumulate that is running (12-27), for both
kinds of funnel. The submit's context tells: it belongs to that accumulate, or to an accumulate or handler nested in
it. So no accumulate is entered while it runs, and accumulates nest no deeper than there are different
funnels in the chain.

**A submit to a `NewFunnel` whose instance is busy** waits only if its caller holds nothing that others may need (12-27):

| Submitting from | It |
|---|---|
| the top level | waits, and pumps meanwhile |
| a task | waits, and lends out its permits meanwhile |
| an accumulate, a flush or a skim handler | leaves the value in the list and returns |

Waiting everywhere would deadlock. An accumulate of A that submits to B, and one of B that submits to A,
would each hold what the other waits for. A skim handler could wait for an accumulate that waits for that
handler's pump. A `NewMultiFunnel` never waits: it makes another instance.

Each value in a list has its own context, taken at its submit, as a launched task has. A value whose
context has been cancelled still runs.

### Who runs the list

The submitter that has the instance runs its own value, and then the list up to the last value of its own chain
(12-27). If values are left, it hands over the instance with them, and returns:

- to the first submitter that waits, which runs the values ahead of its own, then its own, and hands over in turn.
  They have to run before its own whoever runs them;
- or, if none waits, to one task on an executor, which hands over to a submitter that starts to wait, after the
  value it is at.

So a submitter runs no value that came after its own, except those that its own value caused and what must run
before them. A top-level submit does the same with the skim queue: old work first, then its own.

That executor task is the one place where a funnel adds a goroutine: one at most for each instance, for values whose
submitters have gone on. And nothing holds back a handler that adds to the list; that is old work, as skim
values on their queue are. How long the list gets is to be measured.

### Backpressure

*Not objected, from rulings on other waits:* a task that waits for an instance counts as a waiting body at its
Regulator, like one that waits for a permit or at a skim gate ("parked bodies need to count against the
regulator", PN 12-24). Otherwise an unlimited launcher in front of a slow `NewFunnel` would pile up tasks without
bound, as skimmers had until b77868f. So funnels keep their `Option`s. The gates it needs are on `combiner`.

### A try

*Not objected:* a try submit waits for the instance no longer than its deadline and returns false if it did not get it. Once
its value is in a list or the instance is its own, the value is accepted.

## Flushes

### When

`Flush` is called at a deadline or when the wave closes, once, and never on the goroutine of a submit (12-27). An
instance ends by its `Flush` or by `Discard()`, and the framework does not touch it after. Every
instance ends before its wave is done.

### One task for each wave

**The flushes of a wave run one after the other in one task** (12-27). The task is launched when an instance
comes due or the wave closes, and none is running. It takes a due instance out of use, runs its `Flush`, and goes on
to the next until none is due. What comes due meanwhile joins it, also when another flush caused it.

- **Each instance is taken only at its turn.** Until then it takes more values. So when a `Flush` waits for a
  launcher, the batches behind it grow, and closed batches do not pile up.
- **One task for each wave, not for all that is due.** A `Flush` may drain a nested wave, whose flushes must
  not wait behind the task that waits for them. A slow flush delays only its own wave.
- **Speed.** One hand-over for each round in place of one for each instance. Not measured. Slow flushes add
  up: 88 instances of 5 ms take 440 ms.
- **Not proved:** that no flush can wait for another flush of its wave. No case is known. The simulation is to test it.

### An instance that is busy at its turn

The flush task does not wait for it. It marks the instance and goes on. The goroutine that has the instance
finishes the value it is at and gives the instance to the flush task, and the values that are left go to a new instance
(12-27). Otherwise a steady stream of values could put off the flush for ever.

*Follows from "never on the goroutine of a submit" (12-27):* that goroutine does not run the `Flush` itself, though it could do so without a deadlock and would save a
hand-over. It would break both promises that users can rely on: that a wave's flushes run one at a time, and that a
submit does not wait for a `Flush`. The case is rare, so the hand-over saved is worth little.

**With a `ConfirmFlush`, that goroutine asks first, if the funnel is a `NewFunnel`** (PN 12-29), as the instance may stay the funnel's only one. If the answer is to
flush, it hands over the instance alone, as above. So a submit waits for `ConfirmFlush`, and never for a `Flush`. `ConfirmFlush` can then overlap the `Flush` of another instance.
Rejected: to hand over the right to accumulate too. The flush task may be in a slow flush of another funnel, and every submit waited for that (500 ms in a test).

### Whose context

**A flush belongs to the accumulate that set the deadline in effect** (11-27): the first that returned it. If
none was ever set, it belongs to the instance's first accumulate. `FlushAtClose()` after a deadline is a new setting,
so it belongs to the accumulate that returned it.

From it the flush gets its parent context, with its cancellation and values, its origin (`OriginFlow`), and its
ancestor waves. The flush always runs, also under a cancelled context; the user's `Flush` decides
what to do then. The instance holds a reference on that accumulate's context record, which moves only when
the setting changes, so most accumulates do no work for it.

## Flows

- **The context of `Accumulate` shows the flow of the current value only** (12-27).
- **What is submitted from `Accumulate` carries the tags of all values the instance has taken in**, the current
  one too, and no value of an item, as submits from `Flush` do (12-27). To pass on a value of the current item, the
  user attaches it again with `WithFlow`. Today such a submit carries the current item's flow, so follow-ups of
  earlier items can run before their batch is written.
- *Internal, from the two rulings above:* the context record of an accumulate has two chains, one that reads see and one that submits take, and
  `WithFlow` inside `Accumulate` adds to both.
- Follow-ups of all values wait until the instance ends and what was submitted from it is done. Then they run at the same time, nested ones from the inside out, each with the flow of its registration
  (12-31, `funnel-follow-ups.md`).

**What the context of `Flush` and `ConfirmFlush` shows, and what an instance submits** (PN 12-30): the flow around the funnel's scope, what the partition adds, and the tags
of all items that the instance took in. It shows no value of an item, nor one of a `WithFlow` around the wave.

- Why values and tags differ: "what is the tenant of these items?" may have no answer, "is this item done?" always has one, not before its instance is. A message
  that is acknowledged by a tag's follow-up must wait for the instance that holds it, and for what that submits.
- Why the scope: calls nest, and so does a scope, whose barrier also ends the flows inside with the call. So the flow around it outlasts every instance, with nothing to keep
  it alive. Waves can overlap and outlast the `WithFlow` they were made in. The flow around `NewWave` was agreed earlier the same day and withdrawn: it needed references that
  hold the wave's flow and a release just before the wave is done, and a follow-up that closes the wave would have hung. A wave is a join and nothing else.
- This replaces the rule of 12-29, by which `Flush` saw the values that all items shared, by key and equal value. What it saw depended on how items happened to meet: one item
  alone showed all its values, and its follow-up waited for a second item. No option brings that rule back.
- A tag is never dropped, and its follow-ups wait. An instance that goes on after it has passed on results holds up those of all its items; it should end with `Discard()`.

**`Partition(opts ...FlowOption)`** (PN 12-30) adds values, tags and follow-ups. Each instance has its own set of them, from its creation to its end.

- `Partition`, and not a method of its own: two copies with different values that share an instance would leave `Flush` without a right answer.
- `Accumulate` sees them in front of the flow of its item, so that it cannot read one tenant and submit under another.
- A follow-up runs once for each instance, when that has ended (flush, discard or panic) and all that it submitted is done. It does not hold up those of the items.
- `Suppress`, `Disconnect` and `ContinueFlow` panic: it is not clear whether the first two would also drop the tags of the items, and a pin is released once.

*As built:* a scope that a panic has unwound can still have running work that makes an instance. That instance has nothing of the scope's flow, which may be gone.

**A scope opened in an accumulate** (PN 12-30): all work in it sees the values of the current item, and carries the tags of all items of the instance. The scope ends before the accumulate
returns, so the values are true for all work in it. A submit from there to a scope around it leaves the values that arrived with the item, as a submit from the accumulate itself
does. What user code adds goes along (PN): with `WithFlow`, also the same value again, or with a pin.

- *As built:* the item's values are in front of the chain that the instance's submits carry, and are marked with the number of that scope (`runScope.itemMark`, `flowRiderNode.itemOf`). A submit
  that leaves the scope goes without the nodes that have its mark (`outward`). `PinFlow` and `HoldFlow` give a chain without marks.
- A value of the scope that the item's submit suppressed is there again, as it is in `Flush`. To hide it would take a second kind of mark.
- A resequencer in such a scope continues the flow of its value with a pin. So its handler passes the item's values on, also to a scope around it.

**`PinFlow` and `HoldFlow` in an accumulate** take the flow of the item (PN 12-30): they are the way around the rule that a submit from there is about the instance.

**`EndFlows()`** (PN 12-30), an option of the constructors, is for accumulators that do not combine their items. An instance takes on neither the tags of its items nor the scope's flow; the partition's options
stay. An item's flow ends at the funnel unless the accumulator pins it.

- Why: a resequencer has one instance for its whole wave. With the tags of all values in it, no follow-up would run before the wave ends. Before, its `Submit` pinned the flow and submitted
  under `Disconnect`. But in an accumulate of another funnel a pin has the flow of one item, where the value can be made of many, so follow-ups of the others could run too early.
- Now its `Submit` is a plain one, and its own `Accumulate` takes the pin. It uses only what users have.
- The other setting has no name in the API. `Partition(Disconnect())` was considered: the property is one of the accumulator, not of a partition.

- `Suppress` and `Disconnect` in a `WithFlow` inside `Accumulate` must act on both chains.

## Panics

An accumulate now runs under the user's own submit, so a panic or `runtime.Goexit` in it unwinds through that submit,
and the user may recover. Agreed 12-29: the instance is discarded without a `Flush`, its error goes to the wave
as today, and the list is handed over, so the funnel goes on with a new instance. A waiting submitter
can meet the panic of a value ahead of its own, as a pump meets the panic of any handler.

In the flush task, a `Goexit` in one `Flush` must not stop the rest.

## The resequencer

It is a `NewFunnel` whose accumulator calls the handler, which cures B1. It also takes no wave and gets `In`
(11-01). Its handler may wait, and stops the resequencer while it does: value n+1 cannot be delivered before n anyway.

**An error of the handler** (12-29) means that the value was not taken. It is reported on the wave, as any returned error, and the same value is offered again at the next
submit, as today. New: `Flush` offers it a last time when the wave closes, and goes on from there if it is taken. No later value is offered before it is taken.

- What is never delivered is not counted or reported: a resequencer restores order, it does not keep accounts. Values behind a gap were never reported either.
- The documentation drops "exactly once". It says that a handler must be safe to call again after an error, and that it cannot count on when that happens.
- A handler that cannot be called again, or gives up on a value, submits the error elsewhere and returns nil. One that needs its own timing submits a task to a
  launcher that does the retries; the values after it are then handled meanwhile. It should not wait inside: that holds up further accumulates.
- Rejected: moving on after an error, stopping at the first error, a retry driven by `ConfirmFlush`.

**Every value is delivered** (PN, 2026-12-31): "the order of the submits could be random, so there's no basis for choosing first or last or any other". This replaces that a second value for a
number takes the place of the first, and that values behind a gap are dropped.

- A value is offered at its turn, or at once if its turn has passed. The handler gets a `Position` or `Range`, with the number and where the sequence is.
- Ranges may overlap. The sequence goes on to the end of a range if that is further.
- `MaxDelay` and `MaxPending` let the sequence go on past a gap. When the wave closes it does so in any case.
- Not delivered: a value that the handler refuses also at the close, and those behind it.

**The handler sees the flow of its own value** (12-29), as a skim handler does, and that flow is released once the value is taken. A resequencer does not combine values, it holds them
back. Today the handler sees the flow of the value that released it, and all follow-ups wait for the close of the wave. Combining stays the default of an
accumulator; passing a value on by itself is done with a primitive that users have too.

Agreed 12-29: `PinFlow` and `Disconnect` exist and do the keeping: the submit pins the flow of the value, sends the pin along, and submits under `Disconnect`, so the
instance takes in no tags. Missing is `ContinueFlow(pinned)`, an option for `WithFlow` that puts a pinned flow in place of the current one, so that the handler runs on the context of the accumulate
(wave, permits, cancellation) with the flow of the value. A pin alone acts as a top-level context. Every path that drops a value must unpin it: a gap at the close, a failed submit.

## Structure

*Not objected: internal, and open to change as we measure.*

**The instance** has one atomic word: idle, held, held and due, or ended. It changes hands only by a compare-and-swap on
it: a submit takes idle to held, the flush task takes idle to ended or marks held as due, and a holder that
finds the mark gives the instance to the flush task. No mutex is held through user code.

**`NewFunnel`** keeps the right to accumulate, the list and the waiting submitters for each (funnel, wave), not for
each instance. So a holder can put a new instance in place of an ended one and go on.

**Finding the (funnel, wave).** Without a construction wave, a submit has to look it up: a map in the wave, keyed by the
funnel. `In(wave)` can look once and keep the result. The cost for the other case is to be measured, since
the fixed cost of an accumulate matters most (12-26).

**Finding what is due.** The process-wide delay queue stays, with an entry for each instance with a deadline. When an entry
drains, the scheduler puts the instance on its wave's list of due instances and starts the flush task if none runs. At
its turn, an instance whose deadline has moved later is scheduled again and not flushed. With deadlines of 0.1 ms the
delay queue's one mutex was the limit at 88 processors (B12). If it still is, one entry for each wave is the next step.

**The close of the wave** starts the flush task, which then takes every instance. The goroutine that ended the last work
runs no user code, as today.

### Idle instances of a `NewMultiFunnel`

**Baseline: `internal/idlepool`** (12-27), which `combiner` has. With inline accumulates its stealing cannot
change the order of values, since a serial source has only one value under way.

What we know since it was frozen on 11-26:

- *It was tuned while something else was the limit.* A hand-over to an executor for each value, and later the wave's
  shared counts, hid the pool's own cost. Both go, so it has to be measured again in place.
- *A stack for each processor scales.* The prototype with the best result (34 million accumulates/s at 88 processors,
  33 times one processor at 44) kept its instances in the shards, where each processor uses its own stack and never
  steals. The shards made many instances: 275 to 375 at 88 processors, measured before accumulates ran inline.
- *Stealing before making a new one keeps the number down*, and idlepool does that with little cost: its steals
  were rare (about 1% of takes with one goroutine for each processor, 2% with 64 that block). The p99 of a take
  that finds an instance was 2 to 5 times that of `sync.Pool`, for reasons not found.
- *Fewer instances is what the user wants.* The promise of 11-22: a multi-funnel sends no faster than one instance's
  flush rate times the peak number of accumulates at once.
- *A flush must take an idle instance out.* idlepool has no removal (it went on 11-26). With the instance's own word none is
  needed: the flush takes the instance by its word, and a submit that later finds the ended one in the pool drops it.

To compare in the same benchmark, simplest first:

1. one mutex and one stack: the least code, and enough at low concurrency;
2. idlepool as it is;
3. idlepool at full width from the start, without its growth rule. Fixed width mostly had the better p99;
4. the shards' own-stack rule with one pass of stealing before a new instance is made.

Measured: fixed cost at 1 processor, scaling to 88, p99 and the longest wait, and the number of instances. Loads: quick
accumulates from bodies and from the top level, accumulates that wait, and deadlines.

## What goes

- The hand-off of a value to an executor: `funnelWork`, `funnelPostWork`, and the gate and permit code of funnels.
- `funnelInstance.mu`, the flush on the accumulate's goroutine, the flush permits, `ClaimForFlush` as the arbiter.
- `funnelshard.go` and step 2 of `serial-order.md`, in worktree `after` only.
- The limit methods and constructors listed above, with their tests, examples and documentation.
- The funnel half of `gated-drain-side-ops.md`.

It cures B1, B2, B3, B7 and B10 of `TODO.md`, and makes a serial source keep its order at a funnel by construction.

## Build order

Each step is green on its own.

1. Done (aa4da7e to 46d7e7b): the gates that count waiting bodies.
2. The public surface, on today's machinery as far as it goes: `FlushPlan`, `In`, the two constructors, the removals.
3. Inline accumulates with the list and the hand-over, both kinds, idlepool as it is.
4. The flush task, `ConfirmFlush`, and whose context a flush has.
5. Flow tags of submits from `Accumulate`, and what `Flush` sees (B7).
6. `ContinueFlow`, and the resequencer on it, with its last try at the close.
7. The comparison of idle pools. Then the wave's shared counts (`TODO.md`, O1).

Checks that this design needs:

- The simulation: every accumulate that is not in a list runs inside its own submit, on the same goroutine; a wave's flushes
  never overlap; no flush waits for another of its wave; flush deadlines are kept (the simulation checks it); funnels in cycles.
- Unit tests: one instance under waits in `Accumulate`; A to B beside B to A; a handler that feeds an accumulate that
  waits for its pump; hand-over to a waiter and to the executor; a busy instance at its turn; a panic in each place.
- Loads: a tree crawl; recursion without I/O at several cutoffs; the length of the list under a fast handler.

## As built

Decided while building, 12-29. PN has reviewed those with PN's name; the others are open.

- *Tasks that wait for an instance hold back submits like other backlog, except those that the instance may wait for* (PN 12-29). One task that waits holds
  back the top level, two hold back tasks too. Exempt are submits from an accumulate, a flush or a skim handler, and from any scope or task that one of
  those waits for: they may have to finish before the instance is free, and an instance cannot be lent, as permits can. The simulation found this deadlock in
  nested scopes (`Regulator.instanceWaiting`, `ctxMeta.needed`). Without the rule for tasks, a task that started 5,000 tasks had all of them waiting at once; with it, about 5.
- *A submit from a nested scope* (PN 12-29) counts as one from the body that waits for that scope. If an accumulate, a flush or a handler is on the way, the value goes in
  the list.
- *`FlushConfirmer`* is the name of the interface of `ConfirmFlush`.
- *A resequencer* (PN 12-30): the handler sees the flow of its own value and nothing else, also if that is empty. It has no `Partition`, as a sequence ends only with
  its wave: streams that come and go need a wave each.
- *`PinFlow` and `HoldFlow` in `Accumulate`* take the flow that the context shows, that of the current item.
- *A `WithFlow` with `ContinueFlow` carries the flow until it ends.* So the pin can be released inside it, and follow-ups that waited for it run at the end of the
  call, in the wave of the call, on the same goroutine. A pin released outside runs them without a wave. It takes a context from `PinFlow` or
  `HoldFlow`, and panics on any other.
- *If the handler panics*, the values that wait are dropped, and the wave's sequence begins again at the start value.

Measured (laptop, one run): a resequencer with a follow-up for each of 16,000 values takes 0.06 s, 30 s before. A plain funnel was quadratic
there until 12-31 (`funnel-follow-ups.md`). A submit to a `NewFunnel` allocates nothing, with or without a flow.

## Why a cycle of accumulates is pointless

Claim: a submit from `Accumulate` to a funnel never adds parallelism, so a plain function call in
its place is never worse in work or in span.

Describe a run as a graph. Its vertices are pieces of code that run without a pause, weighted by
their time, and an edge says that one must end before another starts. *Work* is the sum of all
weights and *span* is the heaviest path.

1. A submit to a launcher is a fork: the task and the rest of the submitter have no edge between
   them, so they may run at the same time.
2. A submit to a funnel is not a fork. The accumulate starts after the submit is called, and the
   submitter goes on only after the accumulate ends. So the accumulate lies on the path of its
   submitter, between the code before the submit and the code after it.
3. Put a direct call in place of the submit. The user's vertices and the edges among them stay. The
   framework's vertices on that path go, and so do the edges that a wait for permits or for an
   instance adds from other goroutines. Taking away weight and edges cannot raise the work or the
   span.
4. The same step applies to each submit of a chain or a cycle of accumulates, so by induction the
   whole recursion can run as plain calls with no more work and no more span.

The result stays a permitted one. Without the cycle, a funnel may already split its values over its
instances in any way, and a direct call is the split in which the inner value goes to the instance
that is running.

For A to A the user can write that call. For A to B to A it is not a change of one line: an instance of
B serves many callers, so the value must carry the reference to the instance of A, and the call
enters that instance in the middle of its `Accumulate`. The claim holds all the same, since it does
not depend on the instance that takes the inner value.

What the claim does not say:

- It bounds work and span, not the time of each single run: a scheduler can by chance do worse with
  less work.
- It needs the concept above, that the accumulate runs on the submitter. With the hand-off to an executor, step
  2 is false, and a recursive funnel does add parallelism.
- It is about parallelism only. For a chain of different funnels, the submit still does what a call
  does not: it picks an instance, applies limits, and sets up the flush.

Step 2 is the only step about our code, so it is the one to test: every accumulate starts and ends
inside its own submit, on the same goroutine. The simulation can check it for each value.

## Considered and rejected

- **Inline only on request**, with the executor as the usual path (built 11-25 on branch `inline-funnel`): two paths, and
  the slow one stays the default.
- **A panic for a value that comes back to its own funnel**: too surprising for tree walks, which are a core use.
- **A flush right after the accumulate that made it due, on the same goroutine**, and **a parameter that tells `Flush` where
  it runs**: with `Discard()`, the accumulator does that itself.
- **No `Flush` at all, with launches at a set time in its place**: the user would have to guard the batch against that task, and
  it would carry only the tags of the value that scheduled it.
- **Flushes on schedulers and pumps**: a `Flush` that waits could wait for its own scheduler, and a timer may find no pump.
- **`Flush(ctx, closing bool) (FlushPlan, error)` in place of `ConfirmFlush`** (12-29): `Flush` could then keep the instance, so a `NewFunnel` would have to
  hold up its submits during every `Flush`, or have two instances.
- **No question before a flush at all** (12-29): nothing from outside can reach a given instance of a `NewMultiFunnel`, so it could never poll whether to
  stay. For a `NewFunnel` a scheduled submit of a sentinel would do, if submits can be scheduled one day.
- **An option that keeps only the listed values** (12-29): an aggregator does not know which other values should pass. If a case turns up, a mark on the key itself, set by
  its owner, would compose ("never passes a funnel").
- **Collecting the values of all items in the framework** (12-29): memory and allocations for every batch, and `Accumulate` can do it in one line.
- **An instance that closes at once after `FlushAt` with a passed time**: closed batches would pile up without bound.
- **Waiting at a busy instance from everywhere**, and **a yield in place of the hand-over**: the first deadlocks, and with the
  second the same submitter still does all the work.
- **From 10-25 to 11-22** (reasons in `funnel-instances.md` and `docs/journal/2026-10.md`): "Reducer" as a name, caps wider than
  one (funnel, wave), first-in-first-out pools, instances bound to a processor for good.
