// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/idlepool"
	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/pushlist"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/timerp"
	"github.com/petenewcomb/streampool/internal/walklist"
	"github.com/petenewcomb/streampool/internal/workq"
)

// This file has the accumulates of a funnel: which goroutine runs a value, and on
// which instance (docs/plan/funnel.md, "Accumulates"). The instances and their ends
// are in funnelinst.go, and the wave's flush task is in funnelflush.go.

// funnelCore is the part of a funnel's state in one wave that does not depend on the
// type of its values.
//
// The turn is the right to accumulate in a [NewFunnel]'s wave, and to use its
// instance. One party has it at a time. Whoever gives it up looks for what waits for
// it (leave), and whoever waits registers first and then tries to take it, so neither
// can miss the other. A [NewMultiFunnel] does not use it.
type funnelCore struct {
	walklist.Link[*funnelCore]
	id    *funnelIdent
	wave  *waveImpl
	reg   *Regulator
	pc    uintptr // of the op, see [HandlerError]
	multi bool
	impl  funnelImpl // the funnelQueue[T] that this is part of

	turn    atomic.Bool
	waiters rdvq.Waiters[permits.Wake] // submitters; a notification passes the turn
	// list has the values of submits that did not wait.
	list pushlist.List[listedValue]
	// due has the instances that the flush task found at their turn, for the party
	// that has the turn to settle.
	due pushlist.List[dueInstance]
}

type funnelImpl interface {
	// sweep flushes the idle instances, at the close of the wave.
	sweep(ee *workerExEnv)
	// recycle ends the funnel's life in its wave.
	recycle()
}

// listedValue is a [funnelValue] of any type.
type listedValue interface {
	ListLink() *pushlist.Link[listedValue]
}

func (c *funnelCore) tryTurn() bool {
	return !c.turn.Load() && c.turn.CompareAndSwap(false, true)
}

// accumulating is the part of a [ctxMeta] that says that its body is one of a funnel.
type accumulating struct {
	// queue is the funnel whose accumulate runs under the meta, or nil.
	queue *funnelCore
	// session is that of the submit whose own value, or a value caused by it, the
	// accumulate has; zero for a value of another submit (see funnelQueue.session).
	session uint64
	// flush marks the body of a flush.
	flush bool
	// nested has the values that came back to the running accumulate of a
	// [NewMultiFunnel].
	nested nestedValues
}

func (a *accumulating) reset() {
	a.queue, a.session, a.flush = nil, 0, false
	a.nested.n.Store(0)
}

// nestedValues is a list that ends with the accumulate that it belongs to. Its values
// come from the accumulate's own goroutine, or from others that the accumulator
// started with its context.
type nestedValues struct {
	n    atomic.Int32 // the values pushed or about to be; -1 after the end
	list pushlist.List[listedValue]
}

// push adds v, unless the accumulate has ended.
func (nv *nestedValues) push(v listedValue) bool {
	for {
		n := nv.n.Load()
		if n < 0 {
			return false
		}
		if nv.n.CompareAndSwap(n, n+1) {
			nv.list.Push(v)
			return true
		}
	}
}

// end closes the list if it is empty, and reports whether it did.
func (nv *nestedValues) end() bool { return nv.n.CompareAndSwap(0, -1) }

// place says where a submit from meta stands towards the funnel: run is the meta of
// the funnel's accumulate that the submit comes from, or nil, and holds is set if the
// caller is inside an accumulate, a flush or a skim handler, whose instance or pump
// others may need.
//
// The walk goes down the caller's stack, and from a task to the body that waits for
// the task's scope to end, since that body cannot go on before the task does. It stops
// where it would leave the funnel's scope for the one around it: a body there waits for
// this scope, and nothing in this scope can wait for it.
func (c *funnelCore) place(meta *ctxMeta) (run *ctxMeta, holds bool) {
	rs := c.wave.scope
	for m := meta; m != nil; {
		if m.accum.queue == c {
			return m, true
		}
		holds = holds || m.accum.queue != nil || m.accum.flush || m.pumpHandler
		next := m.syncParent()
		if m.wave != nil {
			switch {
			case m.wave.scope != rs:
				if next == nil {
					next = m.wave.scope.meta.parent
				}
			case next != nil && next.wave != nil && next.wave.scope != rs && !m.upward:
				return nil, holds
			}
		}
		m = next
	}
	return nil, holds
}

// onPump reports whether the goroutine that cm's code runs on is a pump of rs: it is
// at the scope's top level or in one of its skim handlers, however deep.
func (cm *ctxMeta) onPump(rs *runScope) bool {
	for m := cm; m != nil; m = m.syncParent() {
		if m.wave != nil && m.wave.scope == rs && (m.pumpHandler || m.ctxType == topLevelContext) {
			return true
		}
	}
	return false
}

// funnelQueue is a funnel's state in one wave.
type funnelQueue[T any] struct {
	funnelCore
	factory      AccumulatorFactory[T]
	flow         []FlowOption // what [Funnel.Partition] adds to each instance
	endFlows     bool         // see [EndFlows]
	instancePool *omnipool.Pool[funnelInstance[T]]
	valuePool    *omnipool.Pool[funnelValue[T]]

	// idle has the instances of a [NewMultiFunnel] that are not in use, and also
	// instances that the flush task has taken by their word (see funnelInstance).
	idle idlepool.Pool[*funnelInstance[T]]

	// The rest is for the party that has the turn.

	// cur is the instance of a [NewFunnel], or nil.
	cur *funnelInstance[T]
	// ready has the values taken from list and not run yet.
	ready valueFIFO[T]
	// session numbers the submits that had the turn, and own counts the values in
	// ready that the current one caused.
	session uint64
	own     int
}

// Init implements [omnipool.Initer].
func (q *funnelQueue[T]) Init() {
	q.impl = q
	q.waiters.Init()
	q.instancePool = omnipool.For[funnelInstance[T]]()
	q.valuePool = omnipool.For[funnelValue[T]]()
}

func (q *funnelQueue[T]) recycle() { omnipool.For[funnelQueue[T]]().Release(q) }

// Reset implements [omnipool.Resetter], at the end of the wave's life. The idle pool
// can hold only instances that have ended.
func (q *funnelQueue[T]) Reset() {
	if q.turn.Load() || q.cur != nil || !q.list.Empty() || !q.due.Empty() || q.ready.front != nil {
		panic("streampool: funnel recycled in use")
	}
	q.waiters.Reset()
	q.idle.Drain(func(fi *funnelInstance[T]) { q.instancePool.Release(fi) })
	q.idle.Reset()
	q.id, q.wave, q.reg, q.factory, q.flow = nil, nil, nil, nil, nil
	q.endFlows = false
	q.session, q.own = 0, 0
}

// submit has the value accumulated, or leaves it in a list where the caller may not
// wait for the instance. It reports whether the funnel took the value.
func (q *funnelQueue[T]) submit(
	ctx context.Context, meta *ctxMeta, value T, inputErr error, deadline time.Time,
) (bool, error) {
	// The work of the submit ends after its turn or its instance is given back: the
	// sweep at the close of the wave then finds every instance idle.
	q.wave.state.IncrementWork()
	defer q.wave.state.DecrementWork()

	run, holds := q.place(meta)
	if run != nil {
		v := q.newValue(ctx, meta, value, inputErr)
		if !q.multi {
			v.session = run.accum.session
			q.list.Push(v)
			q.open() // the accumulate may have ended, if another goroutine has its context
			return true, nil
		}
		if run.accum.nested.push(v) {
			return true, nil
		}
		v.free()
	}

	var bracket *lazyPark
	if meta.IsTopLevel() && !holds {
		// Old work first, then its own.
		bracket = newLazyPark(meta)
		defer bracket.end(ctx)
		if err := q.wave.yield(ctx, deadline, bracket); err != nil {
			return false, err
		}
	}
	if q.multi {
		q.runMulti(ctx, meta, value, inputErr)
		return true, nil
	}
	if !q.tryTurn() {
		if holds {
			q.list.Push(q.newValue(ctx, meta, value, inputErr))
			q.open()
			return true, nil
		}
		if bracket == nil {
			bracket = newLazyPark(meta)
			defer bracket.end(ctx)
		}
		if got, err := q.awaitTurn(ctx, meta, bracket, deadline); !got {
			return false, err
		}
	}
	defer q.leave()
	bracket.unpark(ctx)
	q.runTurn(ctx, meta, value, inputErr)
	return true, nil
}

// runTurn runs the values that are ahead of the submit's own, its own, and then the
// others up to the last one that its own caused.
func (q *funnelQueue[T]) runTurn(ctx context.Context, meta *ctxMeta, value T, inputErr error) {
	q.session++
	q.own = 0
	q.refill()
	for n := q.ready.n; n > 0; n-- {
		q.runListed(q.ready.pop(), 0, meta, meta.executionEnvironment)
	}
	q.runInline(ctx, meta, value, inputErr)
	for q.refill(); q.own > 0; q.refill() {
		v := q.ready.pop()
		session := v.session
		if session == q.session {
			q.own--
		} else {
			session = 0
		}
		q.runListed(v, session, meta, meta.executionEnvironment)
	}
}

// refill moves the values of list to ready.
func (q *funnelQueue[T]) refill() {
	c := q.list.TakeAll()
	for v := c.Pop(); v != nil; v = c.Pop() {
		fv := v.(*funnelValue[T]) //nolint:forcetypeassert // the funnel's list has only its values
		if fv.session == q.session {
			q.own++
		}
		q.ready.push(fv)
	}
}

// runInline accumulates the submit's own value in the funnel's one instance.
func (q *funnelQueue[T]) runInline(ctx context.Context, meta *ctxMeta, value T, inputErr error) {
	ctx, m := q.inlineMeta(ctx, meta)
	defer unrefMeta(m)
	m.accum.session = q.session
	q.accumulate(ctx, m, value, inputErr)
}

// inlineMeta makes the meta of an accumulate that runs in its own submit. It takes no
// references on the flow: the submitter's cover the call.
func (q *funnelQueue[T]) inlineMeta(ctx context.Context, meta *ctxMeta) (context.Context, *ctxMeta) {
	m := newSealedCtxMeta()
	m.wave = q.wave
	m.ctxType = funnelContext
	m.parent = meta
	refMeta(meta)
	m.upward = meta.upward
	m.executionEnvironment = meta.executionEnvironment
	m.riders = meta.riders
	m.accum.queue = &q.funnelCore
	m.pumpHandler = meta.onPump(q.wave.scope)
	ctx = metaCtxPool.WithValue(ctx, m)
	m.selfCtx = ctx
	return ctx, m
}

// runListed accumulates a value from the list in the funnel's one instance. stack is
// the meta of the submit that runs it, or nil on an executor.
func (q *funnelQueue[T]) runListed(v *funnelValue[T], session uint64, stack *ctxMeta, ee executionEnvironment) {
	defer v.free()
	v.enter(q, stack, ee)
	v.meta.accum.session = session
	q.accumulate(v.ctx, v.meta, v.value, v.err)
}

// accumulate runs one value in the instance of a [NewFunnel], and makes the instance
// if there is none. The caller has the turn.
func (q *funnelQueue[T]) accumulate(ctx context.Context, m *ctxMeta, value T, inputErr error) {
	if q.cur == nil {
		q.cur = q.newInstance(ctx)
	}
	fi := q.cur
	goesOn := false
	defer func() {
		if !goesOn { // also if the accumulator panicked
			q.cur = nil
			fi.discard()
			q.settleDue()
		}
	}()
	goesOn = fi.accumulate(ctx, m, value, inputErr)
	if goesOn && !q.due.Empty() && q.settleDue() && q.confirmCurrent(m.executionEnvironment, m.syncParent()) {
		q.give(fi)
	}
}

// give hands an instance that is no longer the funnel's to the flush task, to flush.
func (q *funnelQueue[T]) give(fi *funnelInstance[T]) {
	fi.given = true
	q.wave.flusher.add(fi)
}

// settleDue settles the instances that the flush task found while the caller had the
// turn. An instance that is still due goes to the flush task, and the next value to a
// new one. It reports whether the funnel's instance is due and its accumulator is to be
// asked first ([FlushConfirmer]): the caller sees to that.
func (q *funnelQueue[T]) settleDue() (ask bool) {
	c := q.due.TakeAll()
	for d := c.Pop(); d != nil; d = c.Pop() {
		fi := d.(*funnelInstance[T]) //nolint:forcetypeassert // the funnel's list has only its instances
		switch {
		case fi != q.cur:
			fi.finish()
		case !fi.flushIsDue():
			fi.rearm()
		case fi.asksFirst():
			ask = true
		default:
			q.cur = nil
			q.give(fi)
		}
	}
	return ask
}

// leave gives the turn to the first submitter that waits, or, if values are left, to a
// task on an executor. If there is neither, the turn is free.
func (q *funnelQueue[T]) leave() {
	for {
		if !q.due.Empty() && q.settleDue() {
			// It came after the caller's last accumulate, which would have asked. The flush
			// task looks again: it finds the instance idle, or in an accumulate.
			q.wave.flusher.add(q.cur)
		}
		if q.waiters.Notify(permits.Wake{}) {
			return
		}
		if q.ready.n > 0 || !q.list.Empty() {
			q.wave.AddRef()
			q.wave.state.IncrementWork() // over that of the values left
			bodyExecutor.Accept(q)
			return
		}
		q.turn.Store(false)
		if q.waiters.Empty() && q.list.Empty() && q.due.Empty() || !q.tryTurn() {
			return
		}
	}
}

// open has the list run if nobody has the turn.
func (q *funnelQueue[T]) open() {
	if q.tryTurn() {
		q.leave()
	}
}

// Run implements [execpool.Task]: it has the turn, and runs the values that are left
// until a submitter waits.
func (q *funnelQueue[T]) Run(ee *workerExEnv) {
	wv := q.wave
	defer func() {
		q.leave()
		wv.state.DecrementWork()
		wavePool.Release(wv)
	}()
	q.session++ // no value is its own
	for q.waiters.Empty() && q.due.Empty() {
		if q.ready.n == 0 {
			q.refill()
		}
		v := q.ready.pop()
		if v == nil {
			return
		}
		q.runListed(v, 0, nil, ee)
	}
}

// turnWait is one submitter's wait for the turn. It implements blockPoint.
type turnWait struct {
	core *funnelCore
	got  bool
}

func (w *turnWait) Reset() { *w = turnWait{} }

var turnWaitPool = omnipool.For[turnWait]()

// shouldWait takes the turn if it is free: that ends the wait.
func (w *turnWait) shouldWait() bool {
	w.got = w.core.tryTurn()
	return !w.got
}

func (w *turnWait) WaitFunc(
	confirmFn func() bool, selectFn rdvq.WaitSelectFunc[permits.Wake],
) (permits.Wake, bool) {
	return w.core.waiters.WaitFunc(confirmFn, selectFn)
}

// awaitTurn waits until the caller has the turn, ctx ends or deadline passes. The top
// level of a scope pumps meanwhile; a body waits with its permits lent.
func (q *funnelQueue[T]) awaitTurn(
	ctx context.Context, meta *ctxMeta, bracket *lazyPark, deadline time.Time,
) (got bool, err error) {
	if expired(deadline) {
		return false, nil
	}
	w := turnWaitPool.Get()
	defer turnWaitPool.Release(w)
	w.core = &q.funnelCore
	if meta.ShouldBlock() {
		got, err = w.help(ctx, meta, bracket, deadline)
	} else {
		got, err = w.park(ctx, meta, bracket, deadline)
	}
	if got && err != nil {
		q.leave()
		got = false
	}
	return got, err
}

func (w *turnWait) help(
	ctx context.Context, meta *ctxMeta, bracket *lazyPark, deadline time.Time,
) (bool, error) {
	s := skimSessionPool.Get()
	defer skimSessionPool.Release(s)
	s.Begin(&meta.wave.scope.workQueue)
	defer s.End()
	for {
		woken, _, err := meta.wave.blockAndHelp(ctx, s, deadline, w, bracket)
		if got := woken || w.got; got || err != nil || expired(deadline) {
			return got, err
		}
	}
}

// park is the wait of a body. The body is parked at the funnel's Regulator, and its own
// domain learns that, so that the submits that start such bodies are held back
// (Regulator.instanceWaiting).
func (w *turnWait) park(
	ctx context.Context, meta *ctxMeta, bracket *lazyPark, deadline time.Time,
) (bool, error) {
	at := &w.core.reg.instanceWaiting
	at.enter()
	at.park()
	defer func() {
		at.unpark(false)
		at.leave()
	}()
	regulatorOf(meta).learn(at)
	bracket.Secure()
	done := waitDone(ctx)
	timer := deadlineTimer(deadline)
	defer timerp.Put(timer)
	timeout := timerCh(timer)
	_, woken := w.WaitFunc(w.shouldWait, func(ch <-chan permits.Wake) (permits.Wake, bool) {
		select {
		case n := <-ch:
			return n, true
		case <-done:
			return permits.Wake{}, false
		case <-timeout:
			return permits.Wake{}, false
		}
	})
	return woken || w.got, ctx.Err()
}

// runMulti accumulates the submit's own value, and then those that it caused, in an
// instance of a [NewMultiFunnel].
func (q *funnelQueue[T]) runMulti(ctx context.Context, meta *ctxMeta, value T, inputErr error) {
	r := multiRun[T]{q: q}
	defer r.end(meta)
	func() {
		ctx, m := q.inlineMeta(ctx, meta)
		defer unrefMeta(m)
		r.accumulate(ctx, m, value, inputErr)
	}()
	r.runNested(meta)
}

// multiRun is the use of an instance by one submit to a [NewMultiFunnel].
type multiRun[T any] struct {
	q     *funnelQueue[T]
	fi    *funnelInstance[T] // nil before the first value and after an end
	ready valueFIFO[T]
}

func (r *multiRun[T]) accumulate(ctx context.Context, m *ctxMeta, value T, inputErr error) {
	if r.fi == nil {
		r.fi = r.q.takeIdle()
	}
	if r.fi == nil {
		r.fi = r.q.newInstance(ctx)
	}
	fi := r.fi
	goesOn := false
	defer func() {
		if !goesOn { // also if the accumulator panicked
			r.fi = nil
			fi.discard()
		} else if fi.settleDue() {
			r.fi = nil
		}
		// The values that came back meanwhile.
		for nested := &m.accum.nested; !nested.end(); {
			c := nested.list.TakeAll()
			v := c.Pop()
			if v == nil {
				runtime.Gosched() // another goroutine is about to push
			}
			for ; v != nil; v = c.Pop() {
				r.ready.push(v.(*funnelValue[T])) //nolint:forcetypeassert // the funnel's own values
				nested.n.Add(-1)
			}
		}
	}()
	goesOn = fi.accumulate(ctx, m, value, inputErr)
}

func (r *multiRun[T]) runNested(stack *ctxMeta) {
	for v := r.ready.pop(); v != nil; v = r.ready.pop() {
		func() {
			defer v.free()
			v.enter(r.q, stack, stack.executionEnvironment)
			r.accumulate(v.ctx, v.meta, v.value, v.err)
		}()
	}
}

// end gives the instance back. Values are left only if an accumulator panicked or
// called runtime.Goexit: they run before the submit unwinds.
func (r *multiRun[T]) end(stack *ctxMeta) {
	if r.ready.n > 0 {
		defer r.end(stack) // for the case that another one panics
		r.runNested(stack)
		return
	}
	if r.fi != nil {
		r.q.putIdle(r.fi)
		r.fi = nil
	}
}

// funnelValue is a value that did not run in its own submit. It has a context of its
// own, taken at the submit, as a launched task has.
type funnelValue[T any] struct {
	poolWork
	pushlist.Link[listedValue]
	next *funnelValue[T] // in a valueFIFO

	pool    *omnipool.Pool[funnelValue[T]]
	wave    *waveImpl
	value   T
	err     error
	session uint64          // see accumulating
	ctx     context.Context //nolint:containedctx // borrowed at the submit, released in free
	meta    *ctxMeta
}

func (q *funnelQueue[T]) newValue(ctx context.Context, meta *ctxMeta, value T, err error) *funnelValue[T] {
	v := q.valuePool.Get()
	v.Init(q.wave) //nolint:contextcheck // it uses a context only for tracing
	v.pool, v.wave = q.valuePool, q.wave
	v.value, v.err = value, err
	v.ctx, v.meta = borrowBodyContext(ctx, meta, q.wave, funnelContext, nil, nil)
	return v
}

// enter readies the value's context for its run on the stack of the meta stack, or on
// an executor.
func (v *funnelValue[T]) enter(q *funnelQueue[T], stack *ctxMeta, ee executionEnvironment) {
	v.meta.executionEnvironment = ee
	v.meta.accum.queue = &q.funnelCore
	v.meta.stack = stack
	v.meta.pumpHandler = stack.onPump(q.wave.scope)
}

// free ends the value's context and its work.
func (v *funnelValue[T]) free() {
	v.meta.stack = nil
	releaseBodyContext(v.ctx)
	pool, wv := v.pool, v.wave
	v.Close(wv)
	pool.Release(v)
}

// Reset implements [omnipool.Resetter]. The list's link stays bound to the value.
func (v *funnelValue[T]) Reset() {
	var zero T
	v.poolWork = poolWork{}
	v.next, v.pool, v.wave = nil, nil, nil
	v.value, v.err, v.session = zero, nil, 0
	v.ctx, v.meta = nil, nil
}

// valueFIFO is a queue of values for one goroutine at a time.
type valueFIFO[T any] struct {
	front, back *funnelValue[T]
	n           int
}

func (f *valueFIFO[T]) push(v *funnelValue[T]) {
	if f.back == nil {
		f.front = v
	} else {
		f.back.next = v
	}
	f.back = v
	f.n++
}

// pop returns the first value, or nil.
func (f *valueFIFO[T]) pop() *funnelValue[T] {
	v := f.front
	if v == nil {
		return nil
	}
	f.front, v.next = v.next, nil
	if f.front == nil {
		f.back = nil
	}
	f.n--
	return v
}

var _ workq.ScheduledWork = (*funnelInstance[int])(nil)
