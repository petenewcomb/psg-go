// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"slices"
	"time"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/trace"
)

// Funnel is an operation that aggregates: its [Accumulator] takes in the values that
// are submitted to it, and passes on what it makes of them by submitting to other
// ops. Errors that the accumulator returns go to the wave's drain.
//
// A funnel made by [NewFunnel] has one accumulator instance for each wave, so it
// aggregates all values of the wave. One made by [NewMultiFunnel] has as many as are
// in use at once, each with a part of the values. An instance is used by one
// goroutine at a time, so an accumulator needs no lock for state of its own.
//
// The instances belong to the wave: each one ends by its Flush, or by [Discard],
// before the wave is done, and is not touched after. So a Funnel needs no close and
// may outlive its waves, and the owner may release what a factory shares between its
// instances once the wave has drained (see [AccumulatorFactory]).
//
// A Funnel is a value and can be copied and used from several goroutines. Copies
// share the instances.
type Funnel[T any] struct {
	wave    Wave
	factory AccumulatorFactory[T]

	// id tells funnels apart: a wave keeps one queue for each. Copies share it, a
	// Partition has its own.
	id *funnelIdent

	// multi is set for a [NewMultiFunnel].
	multi bool

	// flow is what [Funnel.Partition] adds to the flow of each instance.
	flow []FlowOption

	// endFlows is set by [EndFlows].
	endFlows bool

	// queue holds the funnel's state in the wave set with In, and is nil without one.
	// It belongs to the wave, which recycles it at the end of its life: read it only
	// under a reference on the wave (resolveWave). It is nil also if that wave had
	// drained at the call of In.
	queue *funnelQueue[T]

	// reg is the op's backpressure domain (see [Regulator]); a Partition
	// keeps it.
	reg *Regulator
	// pc is where the op was made (see [HandlerError]).
	pc uintptr
}

// funnelIdent is the identity of a [Funnel]. Its address is what counts, so it must
// not be of size zero.
type funnelIdent struct{ _ byte }

// funnelErrSink is the framework-owned, wave-agnostic error sink for all funnels.
// Accumulator errors are routed through it; its handler returns the error as-is so it
// surfaces via the target wave's drain. It carries no wave — emitErr calls
// submit with the explicit target wave — so a single package-level sink serves every
// funnel on every wave.
var funnelErrSink = newInternalSkimmer[struct{}](NewErrHandler(func(_ context.Context, err error) error {
	return err
}))

// queueIn returns the funnel's state in wv, and makes it at the first call. The caller
// holds a reference on the wave.
func (f *Funnel[T]) queueIn(wv *waveImpl) *funnelQueue[T] {
	if q := wv.findFunnel(f.id); q != nil {
		return q.impl.(*funnelQueue[T]) //nolint:forcetypeassert // the id is of a Funnel[T]
	}
	wv.funnelMu.Lock()
	defer wv.funnelMu.Unlock()
	if q := wv.findFunnel(f.id); q != nil {
		return q.impl.(*funnelQueue[T]) //nolint:forcetypeassert // the id is of a Funnel[T]
	}
	q := omnipool.For[funnelQueue[T]]().Get()
	q.id, q.wave, q.reg, q.pc, q.multi, q.factory = f.id, wv, f.reg, f.pc, f.multi, f.factory
	q.flow, q.endFlows = f.flow, f.endFlows
	wv.funnels.Push(&q.funnelCore)
	return q
}

func (wv *waveImpl) findFunnel(id *funnelIdent) *funnelCore {
	for q := wv.funnels.Front(); q != nil; q = wv.funnels.Next(q) {
		if q.id == id {
			return q
		}
	}
	return nil
}

// NewFunnel returns a Funnel with one accumulator instance for each wave: every value
// submitted to it in a wave goes to the same instance, until that flushes or is
// discarded and the next one takes its place. That is right for every aggregation.
// Values that one source submits one after the other are accumulated in that order.
//
// While one value is accumulated, others wait for the instance. If that is too slow
// and what comes after accepts several partial aggregates, use [NewMultiFunnel].
//
// A submit goes to the wave set with [Funnel.In], or else to the wave of the body it
// runs in. opts set the op's [Regulator]: by default the one of this call's site; see
// [RegulatedBy] and [RegulatedAtCaller]. For an accumulator that does not combine its
// values, see [EndFlows].
func NewFunnel[T any](factory AccumulatorFactory[T], opts ...Option) Funnel[T] {
	vetNoResequencerOptions(opts)
	reg, pc := resolveSite(opts)
	return makeFunnel(factory, reg, pc, endsFlows(opts), false)
}

// NewMultiFunnel returns a Funnel with as many accumulator instances in each wave as
// are in use at once, so that values are accumulated in parallel. Each instance makes
// a partial aggregate, and how many there are is not fixed: what comes after the
// funnel must accept that. The instances share no state and no order. Otherwise it is
// as [NewFunnel].
func NewMultiFunnel[T any](factory AccumulatorFactory[T], opts ...Option) Funnel[T] {
	vetNoResequencerOptions(opts)
	reg, pc := resolveSite(opts)
	return makeFunnel(factory, reg, pc, endsFlows(opts), true)
}

func makeFunnel[T any](
	factory AccumulatorFactory[T], reg *Regulator, pc uintptr, endFlows, multi bool,
) Funnel[T] {
	if factory == nil {
		panic("factory must be non-nil")
	}
	return Funnel[T]{
		factory:  factory,
		id:       new(funnelIdent),
		multi:    multi,
		endFlows: endFlows,
		reg:      reg,
		pc:       pc,
	}
}

// EndFlows is an option of [NewFunnel] and [NewMultiFunnel] for an accumulator that does
// not combine its items, but holds them back, reorders or routes them, each for itself.
// The flow of an item then ends at the funnel: its follow-ups can run as soon as
// Accumulate returns, unless other work carries the same flow. So an accumulator that
// keeps an item must keep its flow too, with [PinFlow] in Accumulate:
//
//	Accumulate:  item.flow = streampool.PinFlow(ctx)
//	later:       streampool.WithFlow(ctx, func(ctx context.Context) error {
//	                 return errors.Join(next.Submit(ctx, item), streampool.UnpinFlow(item.flow))
//	             }, streampool.ContinueFlow(item.flow))
//
// The instances take on neither the tags of their items nor the flow around the scope, so
// Flush, and what is submitted from Accumulate and Flush without ContinueFlow, has only
// what [Funnel.Partition] adds. Accumulate still shows the flow of its item. Without
// EndFlows the tags of all items go on with what the instance submits, and their
// follow-ups wait for that.
//
// Other ops panic if they are given this option.
func EndFlows() Option { return Option{endFlows: true} }

func endsFlows(opts []Option) bool {
	return slices.ContainsFunc(opts, func(o Option) bool { return o.endFlows })
}

// vetNoResequencerOptions is for the ops that are not resequencers.
func vetNoResequencerOptions(opts []Option) {
	if slices.ContainsFunc(opts, func(o Option) bool { return o.maxDelay > 0 || o.maxPending > 0 }) {
		panic("streampool: MaxDelay and MaxPending are options of resequencers")
	}
}

// vetNoFunnelOptions is for the ops that are not funnels.
func vetNoFunnelOptions(opts []Option) {
	vetNoResequencerOptions(opts)
	if endsFlows(opts) {
		panic("streampool: EndFlows is an option of funnels")
	}
}

// In returns a copy of the Funnel whose submits go to wave. The copy shares the
// instances that the Funnel has in that wave.
func (f Funnel[T]) In(wave Wave) Funnel[T] {
	f.wave = wave
	f.queue = nil
	if wv, ok := wave.h.Get(); ok {
		f.queue = f.queueIn(wv)
		wavePool.Release(wv)
	}
	return f
}

// InDefaultWave is [Funnel.In] for the default wave of ctx's scope (see [Run]), which is
// where an op without a wave submits to at the scope's top level. It panics if ctx has no
// scope. In a follow-up the scope is the one where that was registered.
func (f Funnel[T]) InDefaultWave(ctx context.Context) Funnel[T] {
	return f.In(defaultWaveOf(ctx))
}

// ErrFunnel is the [Funnel][struct{}] case viewed as an err
// aggregator — a funnel whose Accumulator receives err inputs (the
// value half is always void). See [NewErrAccumulator].
type ErrFunnel = Funnel[struct{}]

// Partition returns a copy of the Funnel with its own set of accumulator
// instances: submits to the copy never share an instance with submits to f
// or to another partition. The wave and the [Regulator] are kept, so the
// partitions share one backpressure domain. Use it to aggregate per key, and keep the
// copy: each call makes another partition.
//
// opts add values, tags and follow-ups to the flow of the partition's instances, in front
// of what f has. The context of Accumulate, ConfirmFlush and Flush shows them, and what
// is submitted from there carries them:
//
//	perTenant := f.Partition(tenant.Value(id))
//
// They apply to each instance by itself, as if it ran in a [WithFlow] call that ends
// with it. So a follow-up runs once for each instance, when that has ended and all that
// it submitted is done. It does not hold up the follow-ups of the items. Partition panics
// if an option takes something away or comes from [ContinueFlow].
func (f Funnel[T]) Partition(opts ...FlowOption) Funnel[T] {
	for i := range opts {
		switch opts[i].kind {
		case flowOptValue, flowOptFollowUp, flowOptInfuse:
		default:
			panic("streampool: Partition takes only options that add a value, a tag or a follow-up")
		}
	}
	f.flow = append(slices.Clip(f.flow), opts...)
	f.id = new(funnelIdent)
	if f.wave.h.Empty() {
		return f
	}
	return f.In(f.wave)
}

// PC is as [Launcher.PC].
func (f Funnel[T]) PC() uintptr { return f.pc }

// Submit posts a value to the Funnel. Sugar for
// SubmitResult(ctx, value, nil).
func (f Funnel[T]) Submit(
	ctx context.Context,
	value T,
) error {
	return f.SubmitResult(ctx, value, nil)
}

// SubmitErr posts an err-only result to the Funnel. Sugar for
// SubmitResult(ctx, *new(T), err). Meaningful primarily when
// T = struct{}; for other T, the Accumulator receives the type's
// zero value alongside the err.
func (f Funnel[T]) SubmitErr(
	ctx context.Context,
	err error,
) error {
	var zero T
	return f.SubmitResult(ctx, zero, err)
}

// SubmitResult posts a (value, err) pair to the Funnel. The pair
// is forwarded to the Accumulator as-is; sinks that genuinely want
// both halves of a Go result tuple use this form.
//
// The value is accumulated on the caller's goroutine before SubmitResult returns. If
// the funnel's one instance is in use, SubmitResult waits for it, and a body lends its
// permits meanwhile (see [Limiter]). A submit from an accumulate, a flush or a skim
// handler does not wait: it leaves the value to be accumulated later, in the order of
// the submits.
func (f Funnel[T]) SubmitResult(
	ctx context.Context,
	value T,
	err error,
) error {
	traceRegion := "Funnel.SubmitResult"
	defer trace.StartRegion(ctx, traceRegion).End()
	if trace.IsEnabled() {
		trace.Logf(ctx, traceRegion, "Funnel(queue=%p)", f.queue)
	}

	_, serr := f.TrySubmitResult(ctx, Forever, value, err)
	return serr
}

// TrySubmit is Submit that waits no longer than deadline (see [Forever]).
// Sugar for TrySubmitResult(ctx, deadline, value, nil).
func (f Funnel[T]) TrySubmit(
	ctx context.Context,
	deadline time.Time,
	value T,
) (bool, error) {
	return f.TrySubmitResult(ctx, deadline, value, nil)
}

// TrySubmitErr is SubmitErr that waits no longer than deadline. Sugar for TrySubmitResult(ctx, deadline, *new(T), err).
func (f Funnel[T]) TrySubmitErr(
	ctx context.Context,
	deadline time.Time,
	err error,
) (bool, error) {
	var zero T
	return f.TrySubmitResult(ctx, deadline, zero, err)
}

// TrySubmitResult is SubmitResult that waits no longer than deadline. It
// returns (true, nil) if the value was accepted, (false, nil) if it could not
// be before the deadline, and an error for any other failure. See [Forever]
// for the rules.
func (f Funnel[T]) TrySubmitResult(
	ctx context.Context,
	deadline time.Time,
	value T,
	err error,
) (bool, error) {
	traceRegion := "Funnel.TrySubmitResult"
	defer trace.StartRegion(ctx, traceRegion).End()
	if trace.IsEnabled() {
		trace.Logf(ctx, traceRegion, "Funnel(queue=%p)", f.queue)
	}

	src, srcErr := pinSource(ctx)
	if srcErr != nil {
		return false, srcErr
	}
	defer unrefMeta(src)
	target, pinned, ok := resolveWave(f.wave, ctx)
	if !ok {
		return false, ErrWaveDone // the bound wave has drained
	}
	defer target.releaseResolved(pinned)
	if err := target.vetScope(); err != nil {
		return false, err
	}
	// Mint-or-reuse a meta: in-body submits reuse the ambient body meta; a top-level
	// op.In(wave).Submit from a bare ctx mints a fresh top-level meta (and a
	// cross-wave submit redirects into the funnel's wave, recording the source as
	// parent). No ctx-type restriction — a value may be submitted to a funnel from
	// anywhere.
	ctx, meta, owned := target.topLevelCtxMeta(ctx, funnelContext, func(contextType) {})
	if owned {
		// The accumulate's meta has a reference on this one, and with it so has
		// what outlives the submit: work that the accumulate submitted, and the flush.
		defer releaseTopLevelContext(ctx)
	}
	q := f.queue
	if q == nil {
		q = f.queueIn(target)
	}
	ok, err = q.submit(ctx, meta, value, err, deadline)
	return ok, causeOf(ctx, err)
}

// errAccumulator is the framework's substitute Accumulator used when a user
// FunnelFactory misbehaves (returns nil or panics during construction).
// Every call simply surfaces the recorded error; nothing accumulates.
type errAccumulator[T any] struct {
	err error
}

func (a errAccumulator[T]) Accumulate(ctx context.Context, value T, err error) (FlushPlan, error) {
	return Discard(), a.err
}

func (a errAccumulator[T]) Flush(ctx context.Context) error {
	return nil
}
