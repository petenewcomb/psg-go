// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package streampool is a Go worker pool whose tasks return values — and can
// submit more tasks without deadlocking. Results stream back to your code as
// they complete, through bodies that run concurrently while aggregation stays
// as sequential (or as parallel) as you choose.
//
// # Model
//
// Three types compose:
//
//   - Pool scope — [WithPool] runs a function in a pool scope and returns when all
//     of its work is done. Its ctx is the pool's top level: only it creates waves
//     and pumps the pool ([Drain], [TrySkim], [TrySkimAll], [Wave.Drain]). A body
//     or skim handler that needs to drive work of its own calls [WithPool] with
//     its ctx; the inner pool is independent of the outer one.
//   - [Wave] — a batch of work you await, in a pool. Construct one with [NewWave]
//     from the pool's ctx; it owns no context. [Wave.Close] lets it end
//     once its work is done, and [Wave.Drain] closes it and runs the pool's handlers until it is
//     done. A dispatch from the pool's ctx with no op.In goes to the pool's
//     default wave.
//   - Flow — an optional, refcounted, context-borne handle for one logical unit
//     of work that may cross wave boundaries (trace context, audit metadata,
//     cleanup hooks). Most programs never construct one.
//   - Pool — the workers. Internal and fungible: a single process-wide pool is
//     used implicitly and sized automatically. You do not construct or tune it;
//     per-op concurrency is expressed with Limiters (see [Launcher.WithLimits]).
//
// Work is performed by ops. An op, short for operation, is a reusable definition of work:
// a handler or an accumulator factory, together with its settings. The New functions
// create ops: [Launcher], [Skimmer], [Funnel], [Resequencer] and [RangeResequencer].
// Submitting a value to an op puts work into a wave. The copies that In, WithLimits and
// similar methods return have other settings, but come from the same New call.
//
// Dispatch ops — [NewLauncher]
// (stateless dispatch) and [NewSkimmer] (terminal sink) — and aggregation ops —
// [NewFunnel] and [NewMultiFunnel] (stateful aggregation) and [NewResequencer]
// (restored order) — are wave-agnostic: constructed without a wave and bound to one
// later. An aggregation op keeps separate state for each wave. A body routes values
// by calling Submit on a downstream op; there is no separate wiring step.
//
// # Routing
//
// An op carries no wave until it is used. Inside a body,
// op.Submit(ctx, v) targets the body's ambient (framework-supplied) wave. At top
// level — or to redirect into a different wave — bind a wave with op.In(w), e.g.
// launcher.In(w).Submit(ctx, v). Routing is handle-level and never alters the ctx, so a Flow
// (and trace context) rides along across a redirect.
//
// # Context and cancellation
//
// Cancellation rides context ancestry, not the Wave. A body runs under a context
// descended from the ctx passed to the dispatching Submit/Start call, so
// cancelling that ctx (usually the same ctx you drive the wave with) stops the
// work. There is no Wave.Cancel and no framework force-abort: a Wave has no
// context to cancel. Cancelling the ctx passed to a drain makes the drain return
// that ctx's error and leaves queued work for the next drain. Cancelling the
// pool's ctx frees all queued work that has not started; in-flight bodies keep
// running until they return, and [WithPool] returns the cancellation's cause.
// A panic or [runtime.Goexit] that unwinds WithPool cancels the pool's ctx too,
// with the cause [ErrTerminated], and WithPool does not wait for its bodies.
//
// User code should propagate the context it is given rather than creating a fresh
// root (context.Background()) inside a body — doing so breaks cancellation,
// backpressure pacing, and the reentrancy guard.
//
// A body's submit that a cancellation refuses or ends returns the cancellation's
// cause ([context.Cause]).
//
// # Extent of a context
//
// A context from the framework is valid during its extent: the call of the body
// or handler that received it, the call of the function given to [WithPool] or
// [WithFlow], or the time from [PinFlow] to [UnpinFlow]. The framework then uses
// it again for other work. To keep one for longer, use [PinFlow] or [HoldFlow].
//
// Using a context after its extent is a bug with undefined results. It usually
// acts as cancelled, with the cause [ErrExtentEnded], but it can still look valid,
// or act as another body's context: work submitted with it can then run in an
// unrelated pool, which waits for it and gets its errors. In a build with the race
// detector, submitting work with it always returns [ErrExtentEnded].
//
// # Safety
//
//   - Reentrancy guard: only a pool's top level pumps it, so a body never runs
//     handlers of the pool it is part of — exactly the cycle that would deadlock —
//     and a dispatch into a wave of another pool panics. Such calls panic with a
//     descriptive message.
//   - Skim queuing: skim work is queued rather than run recursively, so a body
//     that submits more work cannot overflow the stack.
//   - Panics propagate: a panic in user code unwinds normally (internal cleanup
//     keeps accounting sound along the way) — the framework never recovers on
//     your behalf. Recover inside your own body if you want per-task isolation.
package streampool

//go:generate go build -C internal/cmd/benchnorm -o ../../bin/benchnorm
//go:generate go build -C internal/cmd/benchcmp -o ../../bin/benchcmp
//go:generate go build -C internal/cmd/chartgen -o ../../bin/chartgen
//go:generate go build -C internal/cmd/fmttrace -o ../../bin/fmttrace
//go:generate internal/bin/chartgen -o docs/charts bench.txt
