# Changelog

The `psg` project adheres to [Semantic Versioning]. This file documents all
notable changes to this project and generally follows the [Keep a Changelog]
format.

## [Unreleased]

### Added

- Dependabot configuration
- GitHub workflows based on petenewcomb/ci-go
- .githooks folder and pre-commit script
- Test coverage for various expected panic conditions
- Job.CancelAndWait to ensure that task goroutines have fully shut down
- Job.Close and Job.CloseAndGatherAll
- Combine, et. al. for scalable aggregation of task results before passing to gather operations
- Flow riders (`WithFlow`, `FlowKey`, `FlowTag`, follow-ups) for path- and DAG-scoped context propagation and end-of-flow lifecycle hooks (subsumes the removed psgwf package)
- `OriginFlow`: the composable read of the originating flow — the context of whatever made this body run (the dispatcher, the skim drive, the last accumulate) — one causal branch point per application
- `HandlerError`, which wraps the errors of handlers, accumulators and follow-ups that drains, `TrySkim` and submits return, with the program counter of the call that made the op, as the new method `PC` of every op returns it (a `Regulator` has one too), and a copy of the flow. Compare errors with `errors.Is`, not `==`
- `MaxDelay` and `MaxPending`, options of resequencers that let the sequence go on past a gap
- `Wave.Pin` and `Wave.Unpin`, which keep a wave from being done while something outside it is still to submit to it
- `InDefaultWave(ctx)` on every op, which names the default wave of a pool
- Flow retention: `PinFlow`/`UnpinFlow`, the pooled in-place primitive (extent rules apply), and `HoldFlow`, the GC-owned safe tier — a cancelable held context whose cancel fires follow-ups, merges their errors into the cancellation cause, and leaves the handle fully usable as a snapshot (no undefined behavior, before or after release)
- otpsg module providing OpenTelemetry integration and observability patterns
- Comprehensive options pattern implementation via psgopt package
- SetOptions methods for atomic configuration updates across all components
- `PSGTRACEINTERNALS` environment variable to enable and configure `runtime/trace` instrumentation of PSG internals
- `Wave` type as the user-facing batch primitive, hosting op references; replaces direct Pool ops at the user surface
- Universal `Handler[T]` interface across Launcher and Skimmer (single interface; per-op-type vocabulary distinction)
- Wave-at-construction with nil-sentinel: ops bind to a Wave at construction, nil defers binding to the dispatching ctx (one op reusable across many waves); resolved transparently from inside any op body (task / accumulate / skim handler)
- `AccumulatorFactory[T]` interface with `Close() error`; framework calls Close on the last reference drop of the bound Funnel
- Per-op-type constructor progression: interface form (alloc-free hot path) → closure form (`NewFn*`) → no-arg specialization (`NewTask*`) → err-only specialization (`NewErr*`)
- Void-T type aliases for intent-naming: `Task`, `ErrHandler`, `ErrAccumulator`, `ErrAccumulatorFactory`, `TaskLauncher`, `ErrLauncher`, `ErrSkimmer`, `ErrFunnel`
- `FuncErrAccumulator`: err-only direct-fn-storage adapter that avoids framework-added signature-adapter closures
- `Submit` / `SubmitErr` / `SubmitResult` dispatch family with Try variants on all sinks; each name describes its args (frequency-ordered: value-only > err-only > both)
- `psg.Forever` sentinel — `time.Time` value for "block until success" deadline semantics. Used internally by `Submit` / `SubmitErr` / `SubmitResult` non-Try sugars to make the intent explicit at the call site. `Pool.block` treats `Forever` the same as zero (no timer installation; block until ctx cancellation or notification). Full Try*-honoring-deadline behavior is deferred pending Pool/workq consolidation (see WORKING_NOTES "Thread C — blocked on Pool/workq consolidation")
- `ErrTerminated`: a user function ended by a panic or `runtime.Goexit`; the text of the error names the function. Match it with `errors.Is`
- `ErrExtentEnded`: the cancellation cause of a context used after its extent, and what a submit with it returns. With the race detector such a submit is always refused, so tests find the mistake
- `ErrNewAccumulatorReturnedNil`
- `NewMultiFunnel`, `Funnel.In`, `Resequencer.In` and `RangeResequencer.In`. An accumulator may have a method `ConfirmFlush`, which is asked before a flush at a deadline
- `EndFlows`: an option of `NewFunnel` and `NewMultiFunnel` for accumulators that do not combine their items: instances take on nothing of the flows of their items
- `ContinueFlow`: a `WithFlow` option that puts a pinned flow in place of the current one

### Changed

- The context that `WithPool` gives its function is cancelled when `WithPool` returns
- An accumulate runs on the goroutine of its submit, before that returns. A funnel adds no concurrency
- `NewFunnel` has one accumulator instance for each wave. For several in parallel use `NewMultiFunnel`. Funnels and resequencers take no wave at construction
- `Accumulator.Accumulate` returns a `FlushPlan` (`FlushAt`, `FlushAtClose`, `Discard`) in place of a time. `Flush` is not called on the goroutine of a submit, and the flushes of a wave run one after the other
- A flush, and what an accumulator submits, has the flow around `WithPool`, what `Funnel.Partition` added, and the tags of all items of the instance. It has no flow values of the items or of a scope around the wave
- In a pool opened in an accumulate, all work sees the flow values of the current item. What it submits to a pool around it does not carry them
- `Funnel.Partition` takes flow options (values, tags, follow-ups) for the instances of the partition. A follow-up runs once for each instance
- Resequencers deliver every value, also duplicates, late ones, ranges that overlap, and at the close those behind a gap. Their handlers have a type of their own (`ResequencerHandler`, `RangeResequencerHandler`) and get the `Position` or `Range` of the value
- A submit into a closed wave is accepted until the wave is done, and then returns `ErrWaveDone`. It no longer panics
- A follow-up registered in a pool runs on a worker, also at the end of a `WithFlow` and in `UnpinFlow`, and its error goes to a drain. What it submits without `In` goes to the default wave of that pool. One registered outside any pool cannot submit
- A resequencer's handler sees the flow of its own value. A value that it did not take is offered a last time when the wave closes
- A panic or `runtime.Goexit` that unwinds `WithPool` cancels the pool's context with the cause `ErrTerminated` and does not wait for running bodies
- A submit from a body waits until its work has its permits, as at top level. It no longer leaves one unit of work waiting at a limiter
- `TrySubmit`, `TrySubmitErr`, `TrySubmitResult` and `TryStart` wait until their deadline, and with `Forever` do what the plain methods do. A deadline that has passed still gets one attempt
- A submit that a cancellation refuses or ends returns the cause that the user gave for it, not `context.Canceled`
- `GatherOne()` → `Gather()` and `TryGatherOne()` → `TryGather()`
- `psg.Gather[T]` → `psg.GatherOp[T]`, `NewGather()` → `NewGatherOp()`
- `Job.Gather()` now returns `error` instead of `(bool, error)`, with `ErrJobDone` indicating job completion
- `Job.TryGather()` and `Job.TryGatherAll()` now return `ErrJobDone` when the job is done
- TestBySimulation completely refactored to increase correctness, coverage,
  precision, stability, and maintainablility (#3, #6)
- SyncJob merged with Job, because in-flight counters must always be thread-safe
  after all (see below deadlock fix)
- GatherAll now returns without error only after a call to Job.Close
- Pool renamed to TaskPool for clarity vs. the new CombinerPool type
- Significant performance improvements: up to 73% throughput increase and 32% memory reduction
- Pool.SetLimit → TaskPool.SetOptions with WithMaxConcurrency option
- Op trio rename: `Gather`/`Gatherer` → `Skim`/`Skimmer`, `Combiner` → `Funnel`, `TaskRunner` → `Launcher`. Coheres with the streampool nautical theme; drops the academic `scatter-gather` vocabulary
- `Launcher` collapses from per-arity types (Launcher0/Launcher[T]/Launcher2) to a single `Launcher[T]` taking `Handler[T]`; zero-arg via `T=struct{}` with `psgfn.Task` adapter; multi-arg via user struct
- `psgfn` package folded into top-level `psg`; all user-facing function types (Handler, HandlerFunc, Task, ErrHandler, Accumulator, FuncAccumulator, NewAccumulator) are now `psg.*`
- Funnel factory becomes interface: `psgfn.FunnelFactory[T] = func() Accumulator[T]` → `psg.AccumulatorFactory[T]` interface with `NewAccumulator() Accumulator[T]` and `Close() error`
- Permit engine rebuilt on the pot-at-park reservation model: a body parked by the framework (driving a nested wave, a blocking dispatch, a block-and-help wait) releases its permits for the duration and reclaims them on return, so parked work never holds capacity; admission assembles reservations through directed front-first delivery per limiter (FIFO service order) instead of cached-permit stealing
- Weighted limiters now refuse a demand whose weight can never fit the current capacity with `ErrWeightExceedsCapacity` once the pool is provably still, instead of waiting forever

### Fixed

- Require Go 1.24 to avoid need for GOEXPERIMENT=aliastypeparams
- Fixed deadlocks that could occur when scattering tasks during gather operations
- The follow-ups of the items of a funnel instance run at the same time and not one after the other, nested ones keep their order (the outer one could run first), and their cost no longer grows with the square of the number of items. Each sees the flow of its registration, with the values, and no tags of other items
- A `runtime.Goexit` in a body (such as `t.FailNow`), or a panic that the caller recovers in a handler, a follow-up or a weight function, no longer keeps its pool from ending
- Contexts under a parent that is never cancelled no longer stay in memory for good

### Removed

- Limits on funnels and resequencers: `WithLimits`, `WithWeightLimits`, `WithLimiterSet`, `WithWeightLimiterSet`, `WithFlushLimits`, `WithFlushLimiterSet`. An accumulator launches a task for work that needs a limited resource
- `NewFnFunnel`, `NewErrFunnel`, `NewErrAccumulatorFactory`, `FuncAccumulatorFactory`, `FuncErrAccumulatorFactory`
- Job.MultiGatherAll and Job.TryMultiGatherAll
- `psgfn.Task0`, `psgfn.Task[T]`, `psgfn.Task2[T1, T2]` interfaces and their `TaskFunc*` adapters; replaced by the universal `Handler[T]` plus `psg.Task` named adapter (closure form for `T=struct{}` with short-circuit-on-err semantics)
- `psgfn` package (all types moved to top-level `psg`)
- `Launcher0` and `Launcher2[T1, T2]` types (collapsed to single `Launcher[T]`)

## [0.0.1] - 2025-04-09

### Added

- Initial codebase

[unreleased]: https://github.com/petenewcomb/psg-go/compare/v0.0.1...HEAD
[0.0.1]: https://github.com/petenewcomb/psg-go/releases/tag/v0.0.1
[Keep a Changelog]: https://keepachangelog.com/en/1.1.0/
[Semantic Versioning]: https://semver.org/spec/v2.0.0.html
