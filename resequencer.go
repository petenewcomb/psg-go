// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"container/heap"
	"context"
	"errors"
	"slices"
	"time"
)

// Resequencer reimposes order on out-of-order arrivals. Values are submitted
// with caller-assigned sequence numbers (via [Resequencer.Submit]) and delivered
// to a handler in ascending sequence order, regardless of the order in which they
// were submitted. Values that arrive early are buffered until their predecessors
// arrive.
//
// It packages the scatter-then-resequence pattern: fan work out to tasks
// tagged with monotonic sequence numbers, let it complete in any order, and have
// a single sink observe the results in the original order — writing ordered
// HTTP/1.1 pipelined responses, committing records in submission order, etc.
//
// Every value is delivered, at its turn, or at once if its turn has passed. The handler
// gets the [Position] of the value, which says whether it is late or comes after a gap.
// So a second value for a sequence number is delivered too, as late.
//
// A missing value holds up all higher ones, by default until the wave closes. Then what
// still waits is delivered in order, with the gaps. [MaxDelay] and [MaxPending] limit
// that wait: the sequence then goes on past the gap, and a missing value that comes after
// all is delivered as late. A handler that ignores its Position takes a sequence with a
// gap for a complete one.
//
// # Errors
//
// An error of the handler means that it did not take the value. The error goes to the
// wave's drain, and the handler is offered the same value again at some later submit,
// and a last time when the wave closes. No higher value is offered before it is taken, also
// past the limits of MaxDelay and MaxPending, and if it is not taken at the close, it is
// dropped with those behind it, without a report. So
// a handler must be safe to call again with a value after it returned an error for it.
// One that is not, or that gives up on a value, submits the error elsewhere, such as to
// a [Skimmer], and returns nil. One that needs its own timing for retries submits a task
// to a [Launcher] that does them, and returns nil; the values behind it are then handled
// meanwhile. A wait in the handler holds up the whole resequencer.
//
// If the handler panics, the values that wait are dropped, and the sequence of the wave
// begins again at the start value.
//
// # Flows
//
// The handler sees the flow of its own value, as it was at the submit, and what it
// submits carries that. The follow-ups of a value wait until the handler has taken it.
//
// # Streams
//
// A sequence ends with its wave. Where streams come and go, such as the connections of a
// server, give each one a wave of its own and close that when the stream ends, or a scope
// of its own ([Run]) if its errors must reach the code that has the stream.
//
// Resequencer is the unit-width case of [RangeResequencer] (every value occupies
// one position). A Resequencer is a thin handle over a [Funnel] made by [NewFunnel]:
// it keeps one sequence for each wave, and is safe to copy.
type Resequencer[T any] struct {
	funnel Funnel[rangeItem[T]]
}

// ResequencerOption is an option of the constructors of resequencers.
type ResequencerOption interface{ isResequencerOption() }

// NewResequencer returns a Resequencer that hands each submitted value to handler, in
// ascending sequence order, beginning at start (the first sequence number it will
// deliver — usually 0).
//
// In one wave, handler is invoked sequentially. A handler that keeps state of its
// own needs synchronization only if the Resequencer is used in several waves at once.
//
// A submit goes to the wave set with [Resequencer.In], or else to the wave of the body
// it runs in. opts may have [MaxDelay] and [MaxPending], besides those of every op.
func NewResequencer[T any](start uint64, handler ResequencerHandler[T], opts ...ResequencerOption) Resequencer[T] {
	handle := func(ctx context.Context, at Range, value T, err error) error {
		return handler.Handle(ctx, Position{Seq: at.Offset, Next: at.Next}, value, err)
	}
	return Resequencer[T]{funnel: newResequenceFunnel(start, handle, atCaller(opts))}
}

// NewFnResequencer is [NewResequencer] with a function handler.
func NewFnResequencer[T any](
	start uint64,
	handle func(ctx context.Context, at Position, value T, err error) error,
	opts ...ResequencerOption,
) Resequencer[T] {
	return NewResequencer[T](start, ResequencerHandlerFunc[T](handle), atCaller(opts)...)
}

// In returns a copy of the Resequencer whose submits go to wave.
func (r Resequencer[T]) In(wave Wave) Resequencer[T] {
	r.funnel = r.funnel.In(wave)
	return r
}

// InDefaultWave is [Resequencer.In] for the default wave of ctx's scope (see [Run]), which is
// where an op without a wave submits to at the scope's top level. It panics if ctx has no
// scope. In a follow-up the scope is the one where that was registered.
func (r Resequencer[T]) InDefaultWave(ctx context.Context) Resequencer[T] {
	r.funnel = r.funnel.InDefaultWave(ctx)
	return r
}

// PC is as [Launcher.PC].
func (r Resequencer[T]) PC() uintptr { return r.funnel.PC() }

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
// A value is delivered once the sequence has reached its offset, or passed it, and the
// sequence then goes on to the end of the value's range, if that is further. So ranges may
// overlap and repeat. The handler gets the [Range] and can take only what is new of it:
//
//	func(ctx context.Context, at streampool.Range, chunk []byte, err error) error {
//		if at.Missing() > 0 {
//			return errGap
//		}
//		return write(chunk[at.Overlap():])
//	}
//
// This one is for a stream that must be whole. Without a limit there is a gap only when
// the wave closes, and the error then has the rest dropped.
//
// Gaps, [MaxDelay] and [MaxPending] are as for a Resequencer.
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
	start uint64, handler RangeResequencerHandler[T], opts ...ResequencerOption,
) RangeResequencer[T] {
	return RangeResequencer[T]{funnel: newResequenceFunnel(start, handler.Handle, atCaller(opts))}
}

// NewFnRangeResequencer is [NewRangeResequencer] with a function handler.
func NewFnRangeResequencer[T any](
	start uint64,
	handle func(ctx context.Context, at Range, value T, err error) error,
	opts ...ResequencerOption,
) RangeResequencer[T] {
	return NewRangeResequencer[T](start, RangeResequencerHandlerFunc[T](handle), atCaller(opts)...)
}

// In returns a copy of the RangeResequencer whose submits go to wave.
func (r RangeResequencer[T]) In(wave Wave) RangeResequencer[T] {
	r.funnel = r.funnel.In(wave)
	return r
}

// InDefaultWave is [RangeResequencer.In] for the default wave of ctx's scope (see [Run]), which is
// where an op without a wave submits to at the scope's top level. It panics if ctx has no
// scope. In a follow-up the scope is the one where that was registered.
func (r RangeResequencer[T]) InDefaultWave(ctx context.Context) RangeResequencer[T] {
	r.funnel = r.funnel.InDefaultWave(ctx)
	return r
}

// PC is as [Launcher.PC].
func (r RangeResequencer[T]) PC() uintptr { return r.funnel.PC() }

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
func newResequenceFunnel[T any](
	start uint64, handle func(context.Context, Range, T, error) error, opts []ResequencerOption,
) Funnel[rangeItem[T]] {
	var delay time.Duration
	var pending int
	ofSkimmer := []RegulationOption{RegulatedAtCaller(1)}
	ofFunnel := []FunnelOption{RegulatedAtCaller(1), EndFlows()}
	for _, o := range opts {
		switch o := o.(type) {
		case maxDelay:
			delay = time.Duration(o)
		case maxPending:
			pending = int(o)
		case RegulationOption:
			ofSkimmer, ofFunnel = append(ofSkimmer, o), append(ofFunnel, o)
		}
	}
	errs := NewErrSkimmer(func(_ context.Context, err error) error { return err }, ofSkimmer...)
	return NewFunnel[rangeItem[T]](
		AccumulatorFactoryFunc[rangeItem[T]](func() Accumulator[rangeItem[T]] {
			return &resequenceWindow[T]{
				next:       start,
				handle:     handle,
				errs:       errs,
				maxDelay:   delay,
				maxPending: pending,
			}
		}),
		ofFunnel...,
	)
}

// pendingRange is a value that waits, or is offered.
type pendingRange[T any] struct {
	rangeItem[T]
	err     error
	arrival uint64 // orders the values of one offset

	// Set only if there is a MaxDelay. The links are those of the list by age; next is
	// also that of the free list.
	since      time.Time
	prev, next *pendingRange[T]
}

// pendingHeap has the values by offset, and those of one offset by arrival.
type pendingHeap[T any] []*pendingRange[T]

func (h pendingHeap[T]) Len() int { return len(h) }
func (h pendingHeap[T]) Less(i, j int) bool {
	a, b := h[i], h[j]
	return a.offset < b.offset || a.offset == b.offset && a.arrival < b.arrival
}
func (h pendingHeap[T]) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *pendingHeap[T]) Push(x any)   { *h = append(*h, x.(*pendingRange[T])) } //nolint:forcetypeassert // see add
func (h *pendingHeap[T]) Pop() any {
	last := len(*h) - 1
	p := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	return p
}

// resequenceWindow is the accumulator behind both resequencers. It holds the values
// that the sequence has not reached, and offers each to handle at its turn.
type resequenceWindow[T any] struct {
	next    uint64
	pending pendingHeap[T]
	handle  func(context.Context, Range, T, error) error
	arrival uint64
	free    *pendingRange[T]

	maxDelay       time.Duration // or 0
	maxPending     int           // or 0
	oldest, newest *pendingRange[T]

	// refused is set while the handler has not taken the value that it was offered last.
	refused bool
	// errs takes the errors from ConfirmFlush, which returns none, to the drain.
	errs ErrSkimmer
	// unsent is an error of ConfirmFlush that could not be submitted.
	unsent error
}

func (w *resequenceWindow[T]) Accumulate(ctx context.Context, item rangeItem[T], err error) (FlushPlan, error) {
	item.flow = PinFlow(ctx)
	w.add(item, err)
	derr := w.deliver(ctx, false)
	return w.plan(), joinErrors(w.takeUnsent(), derr)
}

// ConfirmFlush goes on past a gap once a value has waited for the MaxDelay.
func (w *resequenceWindow[T]) ConfirmFlush(ctx context.Context) FlushPlan {
	if err := w.deliver(ctx, false); err != nil {
		if serr := w.errs.SubmitErr(ctx, err); serr != nil {
			w.unsent = joinErrors(w.unsent, err)
		}
	}
	return w.plan()
}

// Flush offers all that is left, with the gaps.
func (w *resequenceWindow[T]) Flush(ctx context.Context) error {
	err := w.deliver(ctx, true)
	return joinErrors(joinErrors(w.takeUnsent(), err), w.dropAll(ctx))
}

// plan has the wait of the oldest value end in time. A value that was refused waits for
// the next submit, not for a time.
func (w *resequenceWindow[T]) plan() FlushPlan {
	if w.oldest == nil || w.refused {
		return FlushAtClose()
	}
	return FlushAt(w.oldest.since.Add(w.maxDelay))
}

func (w *resequenceWindow[T]) takeUnsent() error {
	err := w.unsent
	w.unsent = nil
	return err
}

// deliver offers values to the handler until one has to wait or is not taken. An error
// from the end of a taken value's flow does not stop it.
func (w *resequenceWindow[T]) deliver(ctx context.Context, closing bool) (err error) {
	returned := false
	defer func() {
		if !returned {
			_ = w.dropAll(ctx) // the handler panicked: the instance ends
		}
	}()
	w.refused = false
	for len(w.pending) > 0 {
		p := w.pending[0]
		if p.offset > w.next && !closing && !w.overLimit() {
			break
		}
		taken, herr := w.offer(ctx, p)
		err = joinErrors(err, herr)
		if !taken {
			w.refused = true
			break
		}
	}
	returned = true
	return err
}

// overLimit reports whether the sequence is to go on past a gap.
func (w *resequenceWindow[T]) overLimit() bool {
	return w.maxPending > 0 && len(w.pending) > w.maxPending ||
		w.oldest != nil && time.Since(w.oldest.since) >= w.maxDelay
}

// offer calls the handler for p, the lowest value, under the flow of the value.
func (w *resequenceWindow[T]) offer(ctx context.Context, p *pendingRange[T]) (taken bool, err error) {
	handle := func(ctx context.Context) error {
		at := Range{Offset: p.offset, Length: p.length, Next: w.next}
		if herr := w.handle(ctx, at, p.value, p.err); herr != nil {
			// With the flow of this value: the accumulate shows that of the one that arrived.
			return w.handlerError(ctx, herr)
		}
		taken = true
		w.next = max(w.next, at.end())
		flow := p.flow
		w.removeLowest()
		return UnpinFlow(flow) //nolint:contextcheck // a pin has a context of its own
	}
	//nolint:contextcheck // the option takes only the flow of the pin
	err = WithFlow(ctx, handle, ContinueFlow(p.flow))
	return taken, err
}

// handlerError wraps an error of the handler, with the flow of its value: Accumulate has
// that of the value that arrived. One that is a HandlerError already, such as from a scope
// in the handler, shows the flow that it began with.
func (w *resequenceWindow[T]) handlerError(ctx context.Context, err error) error {
	var he *HandlerError
	if errors.As(err, &he) {
		return err
	}
	held, release := HoldFlow(ctx)
	release(nil) // held still shows the flow, and does not hold it up
	return &HandlerError{Err: err, OpPC: w.errs.PC(), Flow: held}
}

func (w *resequenceWindow[T]) add(item rangeItem[T], err error) {
	p := w.free
	if p == nil {
		p = new(pendingRange[T])
	} else {
		w.free, p.next = p.next, nil
	}
	p.rangeItem, p.err, p.arrival = item, err, w.arrival
	w.arrival++
	heap.Push(&w.pending, p)
	if w.maxDelay == 0 {
		return
	}
	p.since = time.Now()
	p.prev = w.newest
	if p.prev == nil {
		w.oldest = p
	} else {
		p.prev.next = p
	}
	w.newest = p
}

func (w *resequenceWindow[T]) removeLowest() {
	p := heap.Pop(&w.pending).(*pendingRange[T]) //nolint:forcetypeassert // see add
	if w.maxDelay > 0 {
		if p.prev == nil {
			w.oldest = p.next
		} else {
			p.prev.next = p.next
		}
		if p.next == nil {
			w.newest = p.prev
		} else {
			p.next.prev = p.prev
		}
	}
	*p = pendingRange[T]{next: w.free}
	w.free = p
}

func (w *resequenceWindow[T]) dropAll(ctx context.Context) (err error) {
	for len(w.pending) > 0 {
		item := w.pending[0].rangeItem
		w.removeLowest()
		err = joinErrors(err, item.endFlow(ctx))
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

// atCaller moves the site of an op to the caller of the function that calls atCaller to
// make it.
func atCaller(opts []ResequencerOption) []ResequencerOption {
	return append(slices.Clip(opts), RegulatedAtCaller(1))
}
