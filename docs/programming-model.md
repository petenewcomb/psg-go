# streampool Programming Model

Status: reference. The user guide; it describes some calls that do not exist (`TODO.md`, B14).

streampool is a Go library for running large batches of related work concurrently
and processing the results as they arrive. The model is small: **a pool of workers
serves waves of work, and flows of related processing run through them.** You
describe work as a few composable *ops*, submit inputs, and drain results — the
library handles worker scaling, backpressure, concurrency limits, cancellation, and
cleanup.

This is the conceptual guide: the core types, the op model, the patterns, and the
structural rules that make concurrent workflows reliable. For the permit/concurrency
internals see `permit-core.md` and `dispatch-execution-split.md`; for how streampool
compares to other libraries see `docs/decisions/ARCHITECTURE_COMPARISON.md`.

## The problem

Concurrent workflows are easy to get wrong: races on shared state, deadlocks from
circular waits, unbounded resource growth, lost backpressure, and shutdown that
leaks goroutines or drops work. streampool makes the common fan-out/fan-in shape —
distribute many work items, process their results, optionally aggregate — safe and
efficient without hand-rolled goroutine/channel/lock choreography, while keeping the
hot path allocation-free.

## Structured concurrency

streampool is built on structured concurrency: concurrent work has a clear,
hierarchical lifetime, like structured control flow. The properties that follow:

- **Clear boundaries** — parallel execution and sequential result processing are
  explicit phases.
- **Hierarchical composition** — waves nest; a parent's drain waits for its
  children.
- **Deterministic coordination** — result processing within a single drain is
  sequential and ordered.
- **Resource accountability** — all submitted work is tracked and must complete
  before a wave's drain returns; no goroutine leaks.
- **Failure isolation** — errors propagate through well-defined boundaries.

## The model: Wave, flows, and the internal Pool

One user-facing type — **Wave** — plus the ops (the verbs); the worker **Pool** is
internal. Cross-cutting concerns ride **flows**, a facility rather than a type.

- **Wave** — *the primary user-facing type*: a batch of work to complete together,
  in a **scope**. `streampool.Run(ctx, fn)` runs `fn` in a scope and
  returns when all its work is done; `streampool.NewWave(ctx)` creates a wave from
  the scope's ctx, and a Wave owns no context. Ops route work into a wave (ambient
  inside a body, or `op.In(w)`); `wave.Drain` closes it and runs the scope's handlers
  until it is done. Scopes **nest**: a body that needs to drive work of its own calls
  `Run` with its ctx, and its drain keeps the outer drain waiting,
  transitively. The waves of a scope run concurrently. The lifecycle is the drain — there is no
  `Cancel` and no `Dup`; cancellation rides the driving context (below).
- **Flows** — the causal DAG of related work the framework already maintains as
  dispatches submit further work. Flows always exist and are never constructed; most
  programs never call the API. To attach a cross-cutting rider — a value such as a
  request context, or a completion hook that fires once all related work is done —
  call `streampool.WithFlow(ctx, body, opts...)` with user-minted
  flow keys/tags. (Designed, not yet implemented; the full design is
  `docs/decisions/flow-design.md`.)
- **Pool** *(internal)* — the worker goroutines. A process-wide default Pool serves
  all work, sized automatically (spin up on demand, retire when idle). Not
  constructed or tuned; per-op concurrency is expressed with **Limiters**, not pool
  knobs.

### What nests, and what ends when

Work has two dimensions: calls, which nest on a stack, and flows, which follow each submit
to the work that it causes and can outlast the call.

| | Barrier | In calls | In flows |
|---|---|---|---|
| `WithFlow` | no | nests | nests, and can outlast its call |
| Scope (`Run`) | yes | nests | nests, and ends with its call |
| Wave | yes | can overlap | not part of it |
| Body | no | leaf, or nested if it accumulates inline or opens a scope | nests under its submit |

A barrier waits for work. That of a scope makes both dimensions end together: all work
started inside is done when the call returns, unless a panic unwinds it. So a scope is
the place for context: cancellation, flow values, and errors. When a body returns, what it
submitted may still run; a body that has to wait for that opens a scope.

A wave is a barrier and nothing else. Use scopes where work nests, and waves where joins
have to overlap. The waves of one scope share their errors: whoever pumps the scope can get them. If errors
must reach the code that has a piece of work, such as a connection, give that work a scope.

### The three ops

Work is described with three op types. Ops are **wave-agnostic** — constructed
without a wave and reusable; work is routed to a wave at dispatch (the ambient wave
inside a body, or `op.In(wave)`). All are fed with `Submit`:

- **Launcher** — runs a body for each submitted input, in parallel on pool workers.
  The body does the work and submits results downstream. This is the fan-out.
- **Skimmer** — the terminal sink. Its body runs on a goroutine that is
  **pumping the wave from outside it** — a `Skim`/`SkimAll` caller, or a
  `Submit` caller relieving the wave's backpressure — one result per stroke.
  This is the fan-in.
- **Funnel** — incremental aggregation. Each instance is an `Accumulator` that folds
  submitted values and passes an aggregate downstream (on a threshold, at a deadline,
  or when the wave closes). This is the map-reduce primitive.

A launcher adds concurrency; a funnel and a skimmer bring it back together. A value is
accumulated on the goroutine that submits it, before the submit returns. To do the
work of an accumulator in parallel, put a launcher in front of the funnel or launch
from it.

`Handler[T]` is the universal body interface (`Handle(ctx, T, err) error`), and
`HandlerFunc[T]` adapts a closure. Implementing `Handler` on a struct lets the hot
path run allocation-free. By convention, name an op for its role as a noun distinct
from its output — Launcher: `fetcher`; Funnel: `aggregator` (+ `totals`); Skimmer:
`collector` (+ `results`) — so `op.Submit(...)` reads naturally.

## Hello world

```go
ctx := context.Background()

// Terminal sink: runs on whichever goroutine pumps the scope, one result at a time.
printer := streampool.NewSkimmer(streampool.HandlerFunc[*User](
    func(ctx context.Context, user *User, err error) error {
        if err != nil {
            return err
        }
        fmt.Println(user.Name)
        return nil
    },
))

// Fan-out: each id is fetched on a worker, then submitted to the printer.
fetcher := streampool.NewLauncher(streampool.HandlerFunc[UserID](
    func(ctx context.Context, id UserID, err error) error {
        if err != nil {
            return err
        }
        user, ferr := userClient.Fetch(ctx, id)
        if ferr != nil {
            return ferr
        }
        return printer.Submit(ctx, user) // ambient: lands in this body's wave
    },
))

// Top level routes with In(wave):
err := streampool.Run(ctx, func(ctx context.Context) error {
    wave := streampool.NewWave(ctx)
    for _, id := range userIDs {
        fetcher.In(wave).Submit(ctx, id)
    }
    return wave.Drain(ctx) // seal + drain to completion
})
```

## Patterns

### Fan-out / fan-in

The basic shape above: a Launcher distributes work across workers; a Skimmer
processes results one at a time on the pumping goroutine. Parallel where it
helps, sequential where it is simplest to reason about.

### Incremental aggregation (Funnel)

To aggregate related results before emitting them:

```go
aggregator := streampool.NewFunnel(streampool.NewAccumulatorFactory(
    func() streampool.Accumulator[int] {
        var sum int
        return streampool.NewAccumulator(
            func(ctx context.Context, x int, err error) (streampool.FlushPlan, error) {
                if err != nil {
                    return streampool.FlushPlan{}, err
                }
                sum += x
                return streampool.FlushAtClose(), nil
            },
            func(ctx context.Context) error { return results.Submit(ctx, sum) },
        )
    },
))
```

A `NewFunnel` has one accumulator instance for each wave, so `results` gets one sum.
While a value is accumulated, others wait: a submit from a task waits with its permits
lent out, one from the top level pumps the scope meanwhile, and one from an accumulator
or a skim handler leaves its value in a list and returns.

`NewMultiFunnel` has as many instances as are in use at once, so it never waits. Use it
if one instance is too slow and what comes after accepts several partial aggregates,
whose number is not fixed.

An instance is used by one goroutine at a time and needs no lock for its own state. A
submit goes to the wave of the body that it is in, or to the one set with
`aggregator.In(wave)`; each wave has instances of its own.

### Finishing a batch

`Accumulate` returns a `FlushPlan`:

| Returned | Meaning |
|---|---|
| `FlushAtClose()` | flush when the wave closes; drops a deadline |
| `FlushAt(t)` | flush at `t`, or as soon as its turn comes if `t` has passed |
| `Discard()` | the instance has passed its state on by itself; `Flush` is not called |
| `FlushPlan{}` | no change, for use beside an error |

```go
func (b *batch) Accumulate(ctx context.Context, r row, err error) (streampool.FlushPlan, error) {
    b.rows = append(b.rows, r)
    if len(b.rows) == maxRows {
        return streampool.Discard(), b.Flush(ctx)
    }
    return streampool.FlushAt(b.started.Add(maxWait)), nil
}

func (b *batch) Flush(ctx context.Context) error { return write.Submit(ctx, b.rows) }
```

Here `write` is a launcher with a limit: the submitter waits only while all writers are
busy. If the flush is slow only now and then, return `FlushAt` with a time that has
passed, and launch the slow part from `Flush`.

- An accumulator that sends its batch and returns neither `Discard()` nor with an empty
  state sends it twice. One that empties itself and goes on keeps the flow tags of its
  old batches until it ends.
- After `FlushAt` with a passed time the instance may take more values until its turn
  comes. A hard limit on the size belongs in `Accumulate`.
- The flushes of a wave run one after the other in one task, and never in a submit. One
  slow `Flush` delays the wave's other deadlines.
- In an accumulator of a `NewFunnel`, a wait stops the whole funnel.
- Batches can reach the next stage out of order, as the flush of an old instance may run
  beside accumulates of a new one. If order matters, send from `Accumulate` only.
- An accumulator with a method `ConfirmFlush(ctx) FlushPlan` is asked before a flush at a
  deadline, and can put it off or discard the instance. Before the wave closes it is flushed only if the method
  returns the zero `FlushPlan`.

### Flows through a funnel

A funnel is where flows stop being a tree: one instance joins the flows of all its items.
Tags can have several parents, so those of all items go on, and a follow-up of a tag waits
for what the instance submits. Values need one parent, so `Flush` has those of what
encloses all items. It sees:

1. the flow around the scope (`Run`);
2. what the partition adds: `f.Partition(tenant.Value(id))`;
3. the tags of all items that the instance took in.

What is submitted from `Accumulate` or `Flush` carries the same. In `Accumulate`, the context
shows the flow of the current item, with the partition's options in front. To use the
items' values in `Flush`, collect them in `Accumulate` with `key.From(ctx)`.

An instance has one set of items: `Flush` or `Discard()` ends it, and the next item gets a
new one. A follow-up given to `Partition` runs once for each instance, when it has ended and
all that it submitted is done. An accumulator that passes on results from `Accumulate`
should return `Discard()` each time: an instance that goes on holds up the follow-ups of
every item that it ever took in.

The follow-ups of the items then run at the same time, so what they share needs a lock. Those of one
item keep their order: a follow-up registered inside another ends first. Each sees the flow
that was around its registration, with the item's values, and nothing of the other items.

A scope opened in `Accumulate` belongs to the current item: all work in it sees the
item's values. What it submits to a scope around it leaves them behind, as a submit from
`Accumulate` does. In both places, what you add with `WithFlow` goes along, so add an item's value
again where the result is about that item alone.

An accumulator that does not combine its items, but holds them back, reorders or routes them,
takes the option `EndFlows()`: `NewFunnel(factory, EndFlows())`. The flow of each item then ends at the
funnel, unless `Accumulate` keeps it with `PinFlow` and continues it later with
`WithFlow(..., ContinueFlow(pin))`. A `Resequencer` is made this way.

A follow-up of a *value* does not wait for the instance. To run something when all that
came from an item is done, use the follow-up of a tag, or `FlowFollowUpFn`.

### Where a follow-up belongs

A follow-up belongs to the place where it was registered.

| Registered | It is for | Runs | Error | Submits |
|---|---|---|---|---|
| with a context of a scope | work of that scope | on a worker | to a drain | to the scope's default wave, unless `In` names one |
| outside any scope | the caller's own ends, such as a trace span | where the flow ends | returned there, or to a drain if a scope's work ended the flow | none: a submit panics |

- After `WithFlow` returns, a follow-up of a scope may still have to run. Only a drain makes sure.
- The wave whose work ended the flow waits for the follow-up, but not for what that submits. If a wave `w` has to
  wait for that too, pin it: `w.Pin()` before `WithFlow`, and `w.Unpin()` in a follow-up registered before the one
  that submits with `In(w)`. Without a pin, `w` may be done by then, and the submit returns `ErrWaveDone`.
- `op.InDefaultWave(ctx)` names the default wave of a scope, for a body in another wave.
- A follow-up can wait without holding up the scope's goroutine or a resequencer. But each one that waits has a
  goroutine.

### Restoring order

A `Resequencer` takes values with sequence numbers in any order and hands them to its
handler in sequence, one at a time, each under its own flow. If the handler returns an
error, it has not taken the value: the same one is offered again at a later submit, and a
last time when the wave closes. A handler that gives up on a value submits the error
elsewhere and returns nil. A sequence ends with its wave, so each stream needs one.

Every value is delivered, and the handler gets its `Position`: `Late()` says that the sequence had passed it already,
as for a duplicate, and `Missing()` how many were skipped right before it. A gap holds up what comes after it until
the wave closes, or until a limit is reached: `MaxDelay(d)` for how long a value waits, `MaxPending(n)` for how many do.
A `RangeResequencer` does the same for ranges, which may overlap; `Range.Overlap()` says how much of one is not new.

### Nested workflows and reentrancy

Any body — a Launcher handler, a Funnel accumulate/flush, or a Skimmer handler — may
submit more work and may drive work of its own in an **inner scope**
(`streampool.Run(ctx, ...)` with its ctx, a `NewWave` there, `op.In(sub)`, and
`sub.Drain`). This lets a workflow branch dynamically on intermediate results while keeping
structured-concurrency guarantees.

## Key rules

### Only a scope's top level pumps it

The one structural restriction on reentrancy: only a scope's top-level ctx creates
waves and pumps the scope (`Drain`, `TrySkim`, `TrySkimAll`); a body or skim handler
panics there — pumping its own scope is the only thing that would make a drain wait,
transitively, on itself. Driving an inner scope of your own with `Run` is fine;
submitting into any wave of your own scope is fine; a dispatch into a wave of another
scope panics, since scopes may not depend on each other at run time.

### Who runs a skim body

A scope's results are processed one at a time per pumping goroutine, in
completion order, whichever wave of the scope they belong to. Any goroutine at the
scope's top level may pump it: a drain or `TrySkim` caller, and also a `Submit`
caller, which relieves the scope's backpressure by running pending skim bodies
inline before it adds. A goroutine inside one of the scope's own bodies is never
eligible (the reentrancy rule above). Serialization is therefore the caller's:
with one goroutine at the scope's top level, skim bodies run strictly serially and
need no synchronization; with several — concurrent drainers, or submitters racing
a drainer — skim bodies must be concurrency-safe. Order is the caller's too: with
one goroutine at the top level, results that one source submits one after another
to a skimmer are handled in that order; with several, they can be handled out of
order, and nothing reports it. A top-level `Submit` is enough to make a goroutine
one of them. If the scope was opened by a body that holds permits, several goroutines
also share those permits, which are lent while any of them waits: they do not
reliably cover what the skim bodies do, so a skim body that needs a limited resource
launches a task for it. Keep skim bodies efficient either way, as they are the sequential
stage.

### Deadlock freedom

streampool prevents the classic concurrency deadlocks structurally, not by asking
you to order locks. Dispatch is separated from execution — an always-live manager
keeps admitting work, so a blocking body never stalls the dispatcher; permits form a
deadlock-free-per-limiter cache; limiters gate *intake* only, never the drain; and
the skim rule above forecloses the only reentrant cycle. The mechanics live in
`permit-core.md` and `dispatch-execution-split.md`.

## New work waits outside

A server opens a scope for each request. If every request could go in at once, they would
pile up inside, each with its goroutines and memory, and each slower than the last. So `Run`
waits before it calls `fn` while work that has started cannot go on:

- while submits wait inside a scope beside this one, at a bottleneck that scopes opened from
  the same place in the code have waited at before. A request that does not use the slow
  resource comes from another place, or names another `Regulator`, and goes in.
- while the processors are never idle (not on Windows).

So give requests that need different resources their own calls of `Run`, or their own `Regulator`
(`RegulatedBy`). If one call serves them all, such as one in a handler for every route, then while
one resource is overloaded the requests that do not need it wait too.

Scopes are beside each other if they were opened in the same scope, or both outside any.
A scope never waits for the scope that it is in, or for one inside it.

`TryRun(ctx, deadline, fn)` is `Run` with a limit on that wait: it returns `false, nil` if `fn`
did not run. Use it to turn a request down instead of letting it wait. The deadline does not
apply to `fn`; the ctx does.

For an `http.Server`, `streamhttp.Handler(next, maxWait)` does all this for a route: a scope for
each request, and a 503 after `maxWait`. Call it on a line of its own for each route, or pass
`streamhttp.RegulatedBy`, so that one route does not hold up another.

One pattern can block for good: work that is inside calls `Run` with a context from outside,
such as by a request to its own server, and then waits for the result. Pass the ctx of the body
where you can; where you cannot, use `TryRun`.

A **Runner** is `Run` as an op: `NewRunner(handler)` has the methods of a launcher, but runs its
handler on the calling goroutine, in a scope of its own, and returns when all of it is done.

## Concurrency control: Limiters

User-facing concurrency is expressed with **Limiters**, attached to an op:

```go
slowAPI := streampool.NewSemaphore(5) // at most 5 concurrent

fetcher := streampool.NewLauncher(fetchFn).WithLimits(slowAPI)

reporter := streampool.NewTaskRunner(reportFn).WithLimits(slowAPI)
```

A limiter is a standalone value. The same `Limiter` shared across ops expresses
"these collectively cap at N concurrent"; several on one op compose with AND
semantics, admitted jointly in a global order (deadlock-free, automatic — no
coordinator to construct). Launchers and runners may carry limits (`WithLimits`, `WithWeightLimits`). A
limiter models a resource a body uses *while it executes*; it does not model a
resource that lives on along a flow, such as the memory a value occupies while it
waits in a queue between two bodies — bound that with backpressure on intake.
Funnels and skimmers take no limits, as they add no concurrency: an accumulator or a
skim handler launches a task for work that needs a limited resource. Worker-pool sizing is automatic — limiters bound *your* concurrency, not the pool.

## Errors and cancellation

- **Body errors** propagate to the wave; a Skimmer body can inspect the `err`
  argument alongside the value and decide whether to surface or absorb it.
- **The errors of bodies come back as a `*HandlerError`**, once, to whoever pumps the scope: a drain, `TrySkim`, or a
  submit from the scope's top level. Such a submit has not accepted its own value and can be made again; other errors
  are about the submit itself. `OpPC` says where the op was created, and `Flow` shows the flow values that the body
  saw: `destination.From(he.Flow)`. See `HandlerError` for the loop. An outcome that is expected, such as a delivery that failed, is better
  passed on as a value: an error that nobody records is lost.
- **Context cancellation** propagates through all in-flight work by context
  ancestry; cancel the ctx you dispatched the work with (usually the same ctx you
  drive the wave with) to abort. The Wave owns no context of its own.
- **Panics** in a body are not recovered — they unwind normally (framework
  cleanup along the unwind keeps accounting sound). A body that wants per-task
  isolation recovers for itself; the framework never masks a bug as an error.
- **Cleanup is guaranteed**: a wave's drain does not return until its work (and its
  child waves) complete, even under cancellation — no leaked goroutines.

## Configuration and observability

- **Concurrency** is controlled with Limiters; worker-pool sizing is automatic and
  adaptive — there is no pool to tune.
- **Funnel flushing** is per accumulator, at a deadline or when the wave closes.
- **Instrumentation**: streampool emits structured events (work lifecycle, queue
  depth, throughput) for monitoring and bottleneck analysis, and result processing
  is deterministic within a drain, which aids reproducible testing.

## See also

- `permit-core.md` — the permit allocation model (the hierarchical cache).
- `dispatch-execution-split.md` — the dispatch/execution architecture.
- `docs/decisions/ARCHITECTURE_COMPARISON.md` — how streampool compares to other concurrency
  libraries and to its internal foundations.
