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
  in a **pool scope**. `streampool.WithPool(ctx, fn)` runs `fn` in a pool scope and
  returns when all its work is done; `streampool.NewWave(ctx)` creates a wave from
  the pool's ctx, and a Wave owns no context. Ops route work into a wave (ambient
  inside a body, or `op.In(w)`); `wave.Drain` closes it and runs the pool's handlers
  until it is done. Pools **nest**: a body that needs to drive work of its own calls
  `WithPool` with its ctx, and its drain keeps the outer drain waiting,
  transitively. The waves of a pool run concurrently. The lifecycle is the drain — there is no
  `Cancel` and no `Dup`; cancellation rides the driving context (below).
- **Flows** — the causal DAG of related work the framework already maintains as
  dispatches submit further work. Flows always exist and are never constructed; most
  programs never call the API. To attach a cross-cutting rider — a value such as a
  request context, or a completion hook that fires once all related work is done —
  open a lexical scope with `streampool.WithFlow(ctx, body, opts...)` and user-minted
  flow keys/tags. (Designed, not yet implemented; the full design is
  `docs/decisions/flow-design.md`.)
- **Pool** *(internal)* — the worker goroutines. A process-wide default Pool serves
  all work, sized automatically (spin up on demand, retire when idle). Not
  constructed or tuned; per-op concurrency is expressed with **Limiters**, not pool
  knobs.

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
  submitted values and flushes an aggregate downstream (on a threshold, a deadline,
  or when the wave drains). This is the map-reduce primitive.

`Handler[T]` is the universal body interface (`Handle(ctx, T, err) error`), and
`HandlerFunc[T]` adapts a closure. Implementing `Handler` on a struct lets the hot
path run allocation-free. By convention, name an op for its role as a noun distinct
from its output — Launcher: `fetcher`; Funnel: `aggregator` (+ `totals`); Skimmer:
`collector` (+ `results`) — so `op.Submit(...)` reads naturally.

## Hello world

```go
ctx := context.Background()

// Terminal sink: runs on whichever goroutine pumps the pool, one result at a time.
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
err := streampool.WithPool(ctx, func(ctx context.Context) error {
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
aggregator := streampool.NewFnFunnel(&wave,
    func() streampool.Accumulator[int] {
        var sum int
        return streampool.NewAccumulator(
            func(ctx context.Context, x int, err error) (time.Time, error) {
                if err != nil {
                    return time.Time{}, err
                }
                sum += x
                return time.Time{}, nil // no deadline; flushed when the wave drains
            },
            func(ctx context.Context) error { return results.Submit(ctx, sum) }, // final flush
        )
    },
)
```

`NewFnFunnel` takes the factory closure directly; `NewFunnel` takes the
`AccumulatorFactory` interface instead. Each
accumulator instance owns its own state (here `sum`); the framework creates instances
on demand by concurrency, so partial-aggregate memory is bounded by concurrency.
Flushing is the instance's job — a downstream `Submit` from the accumulate step
(incremental) or the final-flush step; the wave force-flushes any not-yet-flushed
instances at its drain. Finalize early or snapshot into another wave with
`aggregator.Flush(ctx)` / `aggregator.FlushTo(ctx, out)`.

### Nested workflows and reentrancy

Any body — a Launcher handler, a Funnel accumulate/flush, or a Skimmer handler — may
submit more work and may drive work of its own in a **sub-pool**
(`streampool.WithPool(ctx, ...)` with its ctx, a `NewWave` there, `op.In(sub)`, and
`sub.Drain`). This lets a workflow branch dynamically on intermediate results while keeping
structured-concurrency guarantees.

## Key rules

### Only a pool's top level pumps it

The one structural restriction on reentrancy: only a pool's top-level ctx creates
waves and pumps the pool (`Drain`, `TrySkim`, `TrySkimAll`); a body or skim handler
panics there — pumping its own pool is the only thing that would make a drain wait,
transitively, on itself. Driving a sub-pool of your own with `WithPool` is fine;
submitting into any wave of your own pool is fine; a dispatch into a wave of another
pool panics, since pools may not depend on each other at run time.

### Who runs a skim body

A pool's results are processed one at a time per pumping goroutine, in
completion order, whichever wave of the pool they belong to. Any goroutine at the
pool's top level may pump it: a drain or `TrySkim` caller, and also a `Submit`
caller, which relieves the pool's backpressure by running pending skim bodies
inline before it adds. A goroutine inside one of the pool's own bodies is never
eligible (the reentrancy rule above). Serialization is therefore the caller's:
with one goroutine at the pool's top level, skim bodies run strictly serially and
need no synchronization; with several — concurrent drainers, or submitters racing
a drainer — skim bodies must be concurrency-safe. Order is the caller's too: with
one goroutine at the top level, results that one source submits one after another
to a skimmer are handled in that order; with several, they can be handled out of
order, and nothing reports it. A top-level `Submit` is enough to make a goroutine
one of them. If the pool was opened by a body that holds permits, several goroutines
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

## Concurrency control: Limiters

User-facing concurrency is expressed with **Limiters**, attached to an op:

```go
slowAPI := streampool.NewSemaphore(5) // at most 5 concurrent

fetcher := streampool.NewLauncher(fetchFn, streampool.WithLimits(slowAPI))
```

A limiter is a standalone value. The same `Limiter` shared across ops expresses
"these collectively cap at N concurrent"; several on one op compose with AND
semantics, admitted jointly in a global order (deadlock-free, automatic — no
coordinator to construct). Launcher bodies and
Funnel accumulates may carry limits (`WithLimits`, `WithWeightLimits`),
and so may Funnel flushes (`WithFlushLimits`, plain only: a flush has nothing to weigh). A
limiter models a resource a body uses *while it executes*; it does not model a
resource that lives on along a flow, such as the memory a value occupies while it
waits in a queue between two bodies — bound that with backpressure on intake.
A Skimmer takes no limits: its handler
runs on the goroutine that pumps, and launches a task for work that needs a limited
resource. Worker-pool sizing is automatic — limiters bound *your* concurrency, not the pool.

## Errors and cancellation

- **Body errors** propagate to the wave; a Skimmer body can inspect the `err`
  argument alongside the value and decide whether to surface or absorb it.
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
- **Funnel flushing** is per accumulator (threshold / deadline) plus a force-flush
  at the wave's drain; finalize early or snapshot with `Flush` / `FlushTo`.
- **Instrumentation**: streampool emits structured events (work lifecycle, queue
  depth, throughput) for monitoring and bottleneck analysis, and result processing
  is deterministic within a drain, which aids reproducible testing.

## See also

- `permit-core.md` — the permit allocation model (the hierarchical cache).
- `dispatch-execution-split.md` — the dispatch/execution architecture.
- `docs/decisions/ARCHITECTURE_COMPARISON.md` — how streampool compares to other concurrency
  libraries and to its internal foundations.
