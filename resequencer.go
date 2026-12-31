// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"errors"
)

// Resequencer reimposes order on out-of-order arrivals. Values are submitted
// with caller-assigned sequence numbers (via [Resequencer.Submit]) and delivered
// to a handler in ascending sequence order, regardless of the order in which they
// were submitted. Values that arrive early are buffered until their predecessors
// arrive.
//
// It packages the scatter-then-resequence pattern: fan work out across the pool
// tagged with monotonic sequence numbers, let it complete in any order, and have
// a single sink observe the results in the original order — writing ordered
// HTTP/1.1 pipelined responses, committing records in submission order, etc.
//
// Sequence numbers must form a gap-free run starting at the constructor's start
// value, each submitted at most once: a value reaches handler only after every
// lower sequence number has. A permanent gap strands every higher one: they are
// buffered, never delivered, and discarded without a report when the wave closes.
//
// # Errors
//
// An error of the handler means that it did not take the value. The error goes to the
// wave's drain, and the handler is offered the same value again at some later submit,
// and a last time when the wave closes. No later value is offered before it is taken. So
// a handler must be safe to call again with a value after it returned an error for it.
// One that is not, or that gives up on a value, submits the error elsewhere, such as to
// a [Skimmer], and returns nil. One that needs its own timing for retries submits a task
// to a [Launcher] that does them, and returns nil; the values behind it are then handled
// meanwhile. A wait in the handler holds up the whole resequencer.
//
// If the handler panics, the sequence of the wave ends, and nothing more is delivered.
//
// # Flows
//
// The handler sees the flow of its own value, as it was at the submit, and what it
// submits carries that. The follow-ups of a value wait until the handler has taken it.
//
// # Streams
//
// A sequence ends with its wave. Where streams come and go, such as the connections of a
// server, give each one a wave of its own and close that when the stream ends, or a pool
// of its own ([WithPool]) if its errors must reach the code that has the stream.
//
// Resequencer is the unit-width case of [RangeResequencer] (every value occupies
// one position). A Resequencer is a thin handle over a [Funnel] made by [NewFunnel]:
// it keeps one sequence for each wave, and is safe to copy.
type Resequencer[T any] struct {
	funnel Funnel[rangeItem[T]]
}

// NewResequencer returns a Resequencer that hands each submitted value to handler, in
// ascending sequence order, beginning at start (the first sequence number it will
// deliver — usually 0).
//
// In one wave, handler is invoked sequentially. A handler that keeps state of its
// own needs synchronization only if the Resequencer is used in several waves at once.
//
// A submit goes to the wave set with [Resequencer.In], or else to the wave of the body
// it runs in.
func NewResequencer[T any](start uint64, handler Handler[T], opts ...Option) Resequencer[T] {
	var buf [4]Option
	return Resequencer[T]{funnel: newResequenceFunnel[T](start, handler, withCallerSkip(&buf, opts))}
}

// NewFnResequencer is [NewResequencer] with a function handler.
func NewFnResequencer[T any](
	start uint64,
	handle func(ctx context.Context, value T, err error) error,
	opts ...Option,
) Resequencer[T] {
	var buf [4]Option
	return NewResequencer[T](start, HandlerFunc[T](handle), withCallerSkip(&buf, opts)...)
}

// In returns a copy of the Resequencer whose submits go to wave.
func (r Resequencer[T]) In(wave Wave) Resequencer[T] {
	r.funnel = r.funnel.In(wave)
	return r
}

// InDefaultWave is [Resequencer.In] for the default wave of ctx's pool, which is where an op
// without a wave submits to at the pool's top level. It panics if ctx has no pool. In a
// follow-up the pool is the one where that was registered.
func (r Resequencer[T]) InDefaultWave(ctx context.Context) Resequencer[T] {
	return r.In(defaultWaveOf(ctx))
}

// Submit hands value to the resequencer at position seq. Sugar for
// SubmitResult(ctx, seq, value, nil).
func (r Resequencer[T]) Submit(ctx context.Context, seq uint64, value T) error {
	return r.SubmitResult(ctx, seq, value, nil)
}

// SubmitResult hands (value, err) to the resequencer at position seq; both are
// forwarded to handler when seq becomes deliverable.
func (r Resequencer[T]) SubmitResult(ctx context.Context, seq uint64, value T, err error) error {
	return r.funnel.SubmitResult(ctx, rangeItem[T]{offset: seq, length: 1, value: value}, err)
}

// RangeResequencer reimposes order on out-of-order arrivals that each occupy a
// half-open range [offset, offset+length) of an index space. It generalizes
// [Resequencer] to variable-width segments: think reassembling a byte stream or
// file from chunks read at known offsets, delivered in order once contiguous.
//
// Submitted ranges must tile the index space from the constructor's start value
// with no gaps and no overlaps (start..start+length0, then …). A value is
// delivered to handler once every position below its offset has been delivered;
// the next expected offset then advances by that value's length. A permanent gap
// strands everything above it.
//
// Like [Resequencer] it keeps one sequence for each wave, in which handler is invoked
// sequentially.
type RangeResequencer[T any] struct {
	funnel Funnel[rangeItem[T]]
}

// NewRangeResequencer returns a RangeResequencer beginning at start (the first
// offset it will deliver — usually 0). See [NewResequencer] for the
// rest, which is the same.
func NewRangeResequencer[T any](
	start uint64, handler Handler[T], opts ...Option,
) RangeResequencer[T] {
	var buf [4]Option
	return RangeResequencer[T]{funnel: newResequenceFunnel[T](start, handler, withCallerSkip(&buf, opts))}
}

// NewFnRangeResequencer is [NewRangeResequencer] with a function handler.
func NewFnRangeResequencer[T any](
	start uint64,
	handle func(ctx context.Context, value T, err error) error,
	opts ...Option,
) RangeResequencer[T] {
	var buf [4]Option
	return NewRangeResequencer[T](start, HandlerFunc[T](handle), withCallerSkip(&buf, opts)...)
}

// In returns a copy of the RangeResequencer whose submits go to wave.
func (r RangeResequencer[T]) In(wave Wave) RangeResequencer[T] {
	r.funnel = r.funnel.In(wave)
	return r
}

// InDefaultWave is [RangeResequencer.In] for the default wave of ctx's pool, which is where an op
// without a wave submits to at the pool's top level. It panics if ctx has no pool. In a
// follow-up the pool is the one where that was registered.
func (r RangeResequencer[T]) InDefaultWave(ctx context.Context) RangeResequencer[T] {
	return r.In(defaultWaveOf(ctx))
}

// Submit hands value, covering [offset, offset+length), to the resequencer.
// Sugar for SubmitResult(ctx, offset, length, value, nil).
func (r RangeResequencer[T]) Submit(ctx context.Context, offset, length uint64, value T) error {
	return r.SubmitResult(ctx, offset, length, value, nil)
}

// SubmitResult hands (value, err) covering [offset, offset+length) to the
// resequencer; both are forwarded to handler when offset becomes deliverable.
func (r RangeResequencer[T]) SubmitResult(ctx context.Context, offset, length uint64, value T, err error) error {
	return r.funnel.SubmitResult(ctx, rangeItem[T]{offset: offset, length: length, value: value}, err)
}

// ── shared implementation ────────────────────────────────────────────────────

// rangeItem is the internal funnel input: a value occupying [offset, offset+length).
type rangeItem[T any] struct {
	offset uint64
	length uint64
	value  T
	// flow is the flow of the value, pinned from its accumulate until it is taken or
	// dropped.
	flow context.Context //nolint:containedctx // see above
}

// opts already carry the move to the exported constructor's caller; this
// helper adds its own frame.
func newResequenceFunnel[T any](start uint64, handler Handler[T], opts []Option) Funnel[rangeItem[T]] {
	var buf [4]Option
	opts = append(withCallerSkip(&buf, opts), EndFlows())
	return NewFunnel[rangeItem[T]](
		AccumulatorFactoryFunc[rangeItem[T]](func() Accumulator[rangeItem[T]] {
			return &resequenceWindow[T]{
				next:    start,
				pending: make(map[uint64]pendingRange[T]),
				handler: handler,
			}
		}),
		opts...,
	)
}

type pendingRange[T any] struct {
	rangeItem[T]
	err error
}

// resequenceWindow is the accumulator behind both resequencers. It buffers values by
// offset and offers each to handler once the next expected offset reaches it. Taken,
// it advances the offset by the value's length.
type resequenceWindow[T any] struct {
	next    uint64
	pending map[uint64]pendingRange[T]
	handler Handler[T]
}

func (w *resequenceWindow[T]) Accumulate(ctx context.Context, item rangeItem[T], err error) (FlushPlan, error) {
	var dropErr error
	if old, ok := w.pending[item.offset]; ok {
		dropErr = old.endFlow(ctx) // a second value for one offset takes the place of the first
	}
	item.flow = PinFlow(ctx)
	w.pending[item.offset] = pendingRange[T]{rangeItem: item, err: err}
	returned := false
	defer func() {
		if !returned {
			_ = w.dropAll(ctx) // the handler panicked: the instance ends
		}
	}()
	derr := w.deliver(ctx)
	returned = true
	return FlushAtClose(), joinErrors(dropErr, derr)
}

// Flush offers the next value a last time, and the ones behind it if that is taken.
func (w *resequenceWindow[T]) Flush(ctx context.Context) (err error) {
	defer func() { err = joinErrors(err, w.dropAll(ctx)) }()
	return w.deliver(ctx)
}

// deliver offers values to the handler until one is missing or not taken. An error from
// the end of a taken value's flow does not stop it.
func (w *resequenceWindow[T]) deliver(ctx context.Context) (err error) {
	for {
		p, ok := w.pending[w.next]
		if !ok {
			return err // wait for the missing predecessor
		}
		taken, herr := w.offer(ctx, &p)
		err = joinErrors(err, herr)
		if !taken {
			return err
		}
	}
}

// offer calls the handler for the next value, under the flow of the value.
func (w *resequenceWindow[T]) offer(ctx context.Context, p *pendingRange[T]) (taken bool, err error) {
	handle := func(ctx context.Context) error {
		if herr := w.handler.Handle(ctx, p.value, p.err); herr != nil {
			return herr
		}
		taken = true
		delete(w.pending, w.next)
		w.next += p.length
		return UnpinFlow(p.flow) //nolint:contextcheck // a pin has a context of its own
	}
	//nolint:contextcheck // the option takes only the flow of the pin
	err = WithFlow(ctx, handle, ContinueFlow(p.flow))
	return taken, err
}

func (w *resequenceWindow[T]) dropAll(ctx context.Context) (err error) {
	for offset, p := range w.pending {
		delete(w.pending, offset)
		err = joinErrors(err, p.endFlow(ctx))
	}
	return err
}

// endFlow releases the flow of a value that is dropped. ctx's wave waits for the
// follow-ups that end with it.
func (it *rangeItem[T]) endFlow(ctx context.Context) error {
	//nolint:contextcheck // as in offer
	return WithFlow(ctx, func(context.Context) error { return UnpinFlow(it.flow) }, ContinueFlow(it.flow))
}

// joinErrors is [errors.Join] that returns a single error as it is.
func joinErrors(a, b error) error {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	return errors.Join(a, b)
}
