[![Go Reference][godev-badge]][godev]
[![CI][ci-badge]][ci]
[![Coverage][coverage-badge]][coverage]
[![License][license-badge]][license]

# streampool

**A Go worker pool whose tasks return values — and can submit more tasks
without deadlocking.** Results stream back to your code as they complete.

If you've reached for [`errgroup`][errgroup], [`conc`][conc],
[`ants`][ants], [`pond`][pond], or [`workerpool-go`][workerpool-go] and hit
one of these walls:

- "I want my tasks to return values, not just errors."
- "When my tasks try to submit child tasks, the pool deadlocks."
- "I want to handle results as they arrive, not wait for everything."
- "Rate-limited API calls and heavy local work share one concurrency limit
  and starve each other."

…this library is built for you.

> **Status: alpha.** The API can change in any release before v1.0.0. The
> [changelog](CHANGELOG.md) names each change that breaks code. streampool
> requires Go 1.26 or later.

## Hello world

``` go
greet := streampool.NewFnLauncher(func(ctx context.Context, name string, _ error) error {
	fmt.Println("Hello,", name)
	return nil
})
err := streampool.Run(ctx, func(ctx context.Context) error {
	for _, name := range []string{"Ana", "Bo", "Cy"} {
		if err := greet.Submit(ctx, name); err != nil {
			return err
		}
	}
	return nil
})
```

The tasks run at the same time. `Run` returns when all of them are done, with
their errors.

Tasks can return values. They submit them to a skimmer, whose handler gets one
result at a time:

``` go
total := 0
add := streampool.NewFnSkimmer(func(_ context.Context, n int, err error) error {
	total += n // one result at a time: no lock needed
	return err
})
square := streampool.NewFnLauncher(func(ctx context.Context, n int, _ error) error {
	return add.Submit(ctx, n*n)
})
```

`Run` is the same as before, with `square.Submit(ctx, n)` in the loop. When it
returns, `total` is ready to use.

The worker pool is implicit and automatically sized; you don't construct
or tune it. For a richer walkthrough see the [Observable example][observable-source]
and the rest of the [reference documentation][godev], and `docs/programming-model.md`
for the full guide.

## The model

streampool enables frictionless execution of recursive streams of work
in hierarchical waves with granular visibility and control of individual
flows. The parts are:

- **Scope** — `streampool.Run(ctx, fn)` runs `fn` in a scope
  and returns when all its work is done. Its ctx is the scope's top level: only
  it creates waves and pumps the scope (`wave.Drain`, `streampool.Drain`,
  `streampool.TrySkim`). A body that needs to drive work of its own calls
  `Run` with its ctx; the inner scope is independent of the outer one.
  `Run` is also where new work waits: while submits wait inside at a
  bottleneck, or the processors are never idle, further calls wait before they
  call `fn`. `streampool.TryRun(ctx, deadline, fn)` limits that wait.
- **`Wave`** — a batch of work to be completed together, in a scope; the
  user-primary type. `streampool.NewWave(ctx)` creates one from the scope's
  ctx; it owns no context and has no `Cancel` — the lifecycle is the
  **drain**. Ops route work into a wave (the ambient wave inside a body, or
  `op.In(w)`); `wave.Close` lets it end once its work is done, and `wave.Drain` closes
  it and runs the scope's handlers until it is done. Waves of a scope may
  overlap freely.
- **`Flow`** — optional, ctx-borne lifecycle entity for a single
  workflow instance. Refcounted, can span multiple Waves. Use a Flow
  to attach trace context, audit metadata, or cleanup hooks to a
  logical unit of work that may cross batch boundaries.
- **Pool** — the workers. Internal and fungible: a process-wide default
  is used implicitly, sized automatically (adaptive with demand from zero,
  retiring idle workers; lifecycle is refcount-driven). You don't construct
  or tune it — per-op concurrency is controlled with Limiters instead.

Ops are **wave-agnostic** — define them once (no wave at construction) and reuse
them; three op types compose pipelines:

- **`Launcher[T]`** — stateless dispatch. Each `Submit` runs the body
  (`Handler[T]` / `HandlerFunc[T]`) on the pool's workers, in parallel.
- **`Funnel[T]`** — stateful aggregation. A factory returns accumulators,
  each with private state, that fold inputs and emit on flush. A value is
  accumulated on the goroutine that submits it, so a funnel adds no
  concurrency. `NewFunnel` has one accumulator for each wave;
  `NewMultiFunnel` has as many as are in use at once, for partial
  aggregates in parallel.
- **`Skimmer[T]`** — terminal sink. Its body runs, one value at a time, on
  whichever goroutine is pumping the scope from its top level: a drain or
  `TrySkim` caller, or a `Submit` caller relieving the scope's
  backpressure. With one such goroutine the body runs strictly serially;
  with several it must be concurrency-safe.

Function bodies route values explicitly by calling `sink.Submit(ctx, v)`
(or `sink.SubmitErr(ctx, v, err)` for value+error pairs) on any downstream op
it has. No declarative wiring step; the dataflow lives in the code that
produces values. Inside a body, `Submit` targets the ambient wave; use
`op.In(wave)` to place work at top level or redirect into another wave —
routing never disturbs the ctx, so a Flow rides along across the hop.

## What you get

- **Tasks return values.** Provide a `Handler[T]` (or a `HandlerFunc[T]`
  closure) whose body calls `sink.Submit(ctx, value)` on whatever
  destinations matter. Multiple outputs, conditional routing, and
  dynamic destinations all work naturally — none of which fit through
  a `.To(sink)` wiring step.
- **Streaming results.** Your skimmer's `Handler` runs on each value
  as it arrives. You can validate, aggregate, or short-circuit
  incrementally instead of waiting for a full slice.
- **Recursive task submission.** Inside any body you can `Submit` to any
  sink you have, and drive child Waves you create. The one structural
  rule is that you can't skim a Wave you are part of (own or ancestor) —
  which is exactly the cycle that would deadlock. Useful for tree walks,
  crawlers, and multi-stage pipelines.
- **Composable concurrency limits.** Bind one or more `Limiter`s to an
  op via `WithLimits(...)`. Limiters compose: an op can be subject to a
  per-API semaphore *and* a global one at the same time. Multiple
  ops can share a Limiter to express a collective cap.
- **Adaptive pool sizing.** The worker pool scales with demand from zero and
  retires goroutines when idle — automatically, with no pool to construct or
  tune.
- **End-to-end backpressure.** A submit waits while work it leads to is held
  up further down: by a limiter at its cap, a busy accumulator, or results
  that nobody has handled yet. So a pipeline keeps the pace of its slowest
  stage, with no buffer sizes to choose.
- **Requests wait outside an overloaded server.** `Run` starts new work only when
  the work that is already inside can go on. The package `streamhttp` does this
  for each route of an `http.Server`, and answers 503 after a wait that you
  choose.
- **Allocation-free hot path.** Op bindings, funnel state, queue nodes,
  and skim-callback wrappers are all recycled through pooled storage.
  With a typed argument (or a pooled argument struct), the user's
  dispatch loop runs near zero allocations per call — see the
  allocation-sensitive dispatch section in the reference docs.
- **Type-safe.** Generics throughout; no `interface{}` round trips.
- **Context-aware.** Cancellation propagates by context ancestry: a body runs
  under a context descended from the `ctx` that dispatched it, so cancelling that
  ctx stops the work. The Wave owns no context of its own.
- **Panics are not hidden.** A panic in your code unwinds normally, and one
  in a task ends the process unless your task recovers it. The library keeps
  its own state sound on the way.

## How it compares

| | `errgroup` | `conc` | `ants` / `pond` | `workerpool-go` | streampool |
|---|:---:|:---:|:---:|:---:|:---:|
| Tasks return values | ❌ | partial<sup>1</sup> | ❌ | ✅ | ✅ |
| Results stream as they arrive | ❌ | partial<sup>2</sup> | ❌ | ✅<sup>3</sup> | ✅<sup>4</sup> |
| Workers can submit child tasks safely | ⚠️<sup>5</sup> | ⚠️<sup>5</sup> | ⚠️<sup>5</sup> | ⚠️<sup>5</sup> | ✅ |
| Composable concurrency limits | one<sup>6</sup> | one | one | one<sup>7</sup> | ✅<sup>8</sup> |
| Adaptive pool sizing | ❌ | ❌ | ✅<sup>9</sup> | ✅ | ✅<sup>10</sup> |
| End-to-end backpressure | ❌ | ❌ | ❌<sup>11</sup> | partial<sup>12</sup> | ✅<sup>13</sup> |
| Steady-state contention | low | medium | med-high / high<sup>14</sup> | medium<sup>15</sup> | low<sup>16</sup> |
| Per-task allocations | high | low | low / med-high<sup>17</sup> | low-medium | near-zero<sup>18</sup> |
| Recovers panics of tasks | ❌ | ✅ | ✅ | ❌ | ❌ |
| Generics | ❌ | ✅ | partial | ✅ | ✅ |
| Actively maintained (as of 2026) | ✅ | ⚠️<sup>19</sup> | ✅ | ✅ | ✅ |

<sup>1</sup> `conc.ResultPool` collects results into a slice; ordered streaming is
a separate type (`stream`) that doesn't surface results.

<sup>2</sup> See [sourcegraph/conc#115](https://github.com/sourcegraph/conc/issues/115).

<sup>3</sup> Via a `Results` channel the caller must consume concurrently or
deadlock.

<sup>4</sup> The framework calls your skimmer's handler with each result; there is no
consumer goroutine to manage.

<sup>5</sup> All bounded pools can deadlock if a task blocks waiting on a child
task that can't be scheduled because the pool is full.

<sup>6</sup> errgroup added `SetLimit` after launch; remains a single limit per
group.

<sup>7</sup> Pool-level concurrency cap only; per-task limits and shared limits
across tasks aren't expressible.

<sup>8</sup> First-class `Limiter` type bound per-op via `WithLimits(...)`.
An op can have several (it needs a permit from each), and ops can share
one (a collective cap).

<sup>9</sup> Ceiling-only: workers spawn on demand up to a configurable maximum
and retire when idle. No configurable floor (`pond` removed `MinWorkers`
in v2). Ceiling is tunable at runtime (`ants.Tune`, `pond.Resize`).

<sup>10</sup> One worker pool for the process, which grows from zero with demand and
shrinks when idle; nothing to tune. You limit concurrency for each op with
`Limiter`s instead.

<sup>11</sup> Local queue-depth scaling; no awareness of downstream consumption.
Queues can fill while consumers fall behind.

<sup>12</sup> Detects when its own `Results` channel is blocked and reduces worker
count to `0.9 × current`; pipelines back-pressure between pools via
bounded blocking channels (`jobsNew` capacity 2). No coordination beyond
sequential pipelines.

<sup>13</sup> A submit waits while work it leads to is held up further down: by a limiter
at its cap, a busy accumulator, or results that nobody has handled yet.

<sup>14</sup> `ants` takes a spin lock on every submit *and* every completion;
`pond` takes a `sync.Mutex` on every submit and every `readTask`. Both
serialize dispatch through a single shared lock.

<sup>15</sup> All submissions, results, and scaling decisions flow through one
central `loop` goroutine multiplexing `select`; `jobsNew` channel
capacity is 2.

<sup>16</sup> The main queues are lock-free (Michael-Scott, with a 128-bit atomic
operation on amd64), so submits and workers rarely wait for each other.

<sup>17</sup> `ants` pools worker structs via `sync.Pool` and passes tasks as raw
`func()` through per-worker channels; `pond` allocates a `Future`, a
`resolve` closure, a `wrapTask` closure, and a buffer slot per Submit.

<sup>18</sup> Per-task wrappers, queue nodes, and value-pointers are recycled
through `omnipool` (`sync.Pool` + `Reset`). Bound Launcher+arg
dispatch keeps user closures off the heap on the hot path too.

<sup>19</sup> See [sourcegraph/conc#148](https://github.com/sourcegraph/conc/issues/148).

## When *not* to use streampool

- You just need to run N goroutines and wait. Use `errgroup`.
- All your tasks are the same shape, fire-and-forget, no results needed.
  Use `ants` or `pond`.
- Your task graph is fully known up front and result order matters more
  than streaming. Use `conc.ResultPool` or a fan-in pattern.

streampool pays off when results matter, when tasks aren't uniform, or
when one task's result determines whether you submit more.

## License

Copyright (c) Peter Newcomb. All rights reserved.

Licensed under the MIT License.

## Contributing

Contributions, including feedback, are welcome. Please feel free to start
or join a [discussion][discussions], create an [issue][issues], or submit a
[pull request][pull requests].

[godev-badge]: https://pkg.go.dev/badge/github.com/petenewcomb/streampool.svg
[godev]: https://pkg.go.dev/github.com/petenewcomb/streampool#section-documentation
[ci-badge]: https://github.com/petenewcomb/streampool/actions/workflows/ci.yml/badge.svg
[ci]: https://github.com/petenewcomb/streampool/actions/workflows/ci.yml
[coverage-badge]: https://github.com/petenewcomb/streampool/wiki/coverage.svg
[coverage]: https://raw.githack.com/wiki/petenewcomb/streampool/coverage.html
[license-badge]: https://img.shields.io/github/license/mashape/apistatus.svg
[license]: https://opensource.org/licenses/MIT
[observable-source]: ./example_observable_test.go
[errgroup]: https://pkg.go.dev/golang.org/x/sync/errgroup
[conc]: https://pkg.go.dev/github.com/sourcegraph/conc
[ants]: https://pkg.go.dev/github.com/panjf2000/ants
[pond]: https://pkg.go.dev/github.com/alitto/pond
[workerpool-go]: https://github.com/cmitsakis/workerpool-go
[discussions]: https://github.com/petenewcomb/streampool/discussions
[issues]: https://github.com/petenewcomb/streampool/issues
[pull requests]: https://github.com/petenewcomb/streampool/pulls
