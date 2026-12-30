// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/idlepool"
	"github.com/petenewcomb/streampool/internal/pushlist"
	"github.com/petenewcomb/streampool/internal/trace"
	"github.com/petenewcomb/streampool/internal/workq"
)

// FlushConfirmer is an optional interface of an [Accumulator]. If the accumulator has
// the method, it is called before a flush at a deadline, and what it returns decides:
//
//   - the zero [FlushPlan], or [FlushAt] with a time that has passed: Flush runs now
//     and the instance ends;
//   - [FlushAt] with a later time, or [FlushAtClose]: the instance stays;
//   - [Discard]: the instance ends without a Flush.
//
// It is not called when the wave closes, and if the wave closes while it runs, the
// instance is flushed whatever it returns, unless that is Discard. It may take as long
// as it needs. The instance is in use meanwhile: submits to a [NewFunnel] wait for it.
// If the instance of a [NewFunnel] is busy when its deadline comes, ConfirmFlush runs in
// a submit, right after the Accumulate that is running, and it can then overlap the Flush
// of another instance. Otherwise it runs where the wave's flushes do, and delays them.
type FlushConfirmer interface {
	ConfirmFlush(ctx context.Context) FlushPlan
}

// funnelInstance is one accumulator and what the framework keeps for it. It has one
// owner at a time. For a [NewFunnel] that is the party that has the turn, as long as
// the instance is the funnel's current one, and then the flush task. For a
// [NewMultiFunnel] its word says it.
//
// Its deadline's entry in the delay queue is a second path to it, and the instance is
// not recycled while that is open: from the entry's drain until the flush task has
// found the instance. While that is so, the instance also keeps its reference on the
// wave, if it has ended meanwhile.
type funnelInstance[T any] struct {
	// ScheduledWorkItem makes it an entry of the scheduler's delay queue.
	workq.ScheduledWorkItem
	// Links make it a member of its funnel's idle pool.
	idlepool.Links[*funnelInstance[T]]
	// Link is for the flush task's list and the funnel's due list, one at a time.
	pushlist.Link[dueInstance]

	queue       *funnelQueue[T]
	wave        *waveImpl // with a reference, and one on its state
	accumulator Accumulator[T]
	confirmer   FlushConfirmer // the accumulator, if it is one

	word atomic.Uint32 // for a NewMultiFunnel
	due  atomic.Uint32 // for a NewMultiFunnel

	// given is set while the instance is on its way to the flush task from the party
	// that had it, which has given it up.
	given bool

	// at is the deadline in effect, or zero.
	at time.Time

	// driver is the meta of the accumulate that set the plan in effect, or of the
	// first one: the flush continues it. driverRiders keeps its flow readable. The
	// instance has a reference on both.
	driver       *ctxMeta
	driverRiders *flowRiderNode

	// flow is what Flush sees and carries.
	flow batchFlow
}

// The words of an instance of a [NewMultiFunnel]. The flush task takes an idle instance
// in place, as the idle pool cannot give out a given member; whoever takes a member
// that is not idle then drops it, and tells the flush task if that still has it.
const (
	instanceIdle        uint32 = iota
	instanceHeld               // by a submit
	instanceFlushing           // by the flush task, and in the idle pool
	instanceFlushingOut        // by the flush task, and in no pool
	instanceEnded              // in the idle pool
)

// The states of an instance's way through the delay queue.
const (
	dueNone  uint32 = iota
	dueFound        // the flush task found it, in use: the holder settles it
	dueSpent        // it ended first: the flush task finishes it when it comes by
)

// newInstance makes an instance, in the hands of the caller.
func (q *funnelQueue[T]) newInstance(ctx context.Context) *funnelInstance[T] {
	made := false
	defer func() {
		if !made {
			q.emitErr(ctx, errNewAccumulatorTerminated)
		}
	}()
	accumulator := q.factory.NewAccumulator()
	made = true
	if accumulator == nil {
		q.emitErr(ctx, ErrNewAccumulatorReturnedNil)
		accumulator = errAccumulator[T]{err: ErrNewAccumulatorReturnedNil}
	}
	fi := q.instancePool.Get()
	fi.Init()
	fi.queue, fi.wave = q, q.wave
	fi.accumulator = accumulator
	fi.confirmer, _ = accumulator.(FlushConfirmer)
	fi.word.Store(instanceHeld)
	// They keep the wave from Done until the instance has ended.
	fi.wave.state.IncrementReference()
	fi.wave.AddRef()
	return fi
}

// Reset implements [omnipool.Resetter]. The links stay bound to the instance.
func (fi *funnelInstance[T]) Reset() {
	fi.ScheduledWorkItem = workq.ScheduledWorkItem{}
	fi.queue, fi.wave, fi.accumulator, fi.confirmer = nil, nil, nil, nil
	fi.word.Store(instanceIdle)
	fi.due.Store(dueNone)
	fi.given = false
	fi.at = time.Time{}
	if fi.driver != nil || fi.flow.started {
		panic("streampool: funnel instance recycled before its end")
	}
}

// emitErr sends an error of the accumulator to the wave's drain. It never waits, as
// the sink has no Regulator.
func (q *funnelQueue[T]) emitErr(ctx context.Context, err error) {
	if err == nil {
		return
	}
	ctx, meta := q.wave.ctxMeta(ctx)
	if _, serr := funnelErrSink.submit(ctx, meta, struct{}{}, err, Forever); serr != nil {
		panic(fmt.Sprintf("streampool: unexpected error from the error sink: %v", serr))
	}
}

// accumulate runs one value and applies the plan that the accumulator returns. It
// reports whether the instance goes on; the caller discards one that does not, also if
// the accumulator panics.
func (fi *funnelInstance[T]) accumulate(
	ctx context.Context, m *ctxMeta, value T, inputErr error,
) bool {
	traceRegion := "funnelInstance.accumulate"
	defer trace.StartRegion(ctx, traceRegion).End()

	// Reads see the item's flow, and what the accumulator submits carries the batch's.
	m.reads, m.split = m.riders, true
	if fi.driver == nil {
		fi.setDriver(m)
	}
	//nolint:contextcheck // a fire roots at the scheduler ctx by design
	if old := fi.flow.add(m.reads); old != nil {
		fi.release(old)
	}
	m.riders = fi.flow.head
	defer func() { m.riders = m.reads }() // what the end of the item releases

	returned := false
	defer func() {
		if !returned {
			fi.queue.emitErr(ctx, errAccumulateTerminated)
		}
	}()
	plan, err := fi.accumulator.Accumulate(ctx, value, inputErr)
	returned = true
	fi.queue.emitErr(ctx, err)

	switch plan.kind {
	case flushPlanKeep:
	case flushPlanAt:
		if !plan.at.Equal(fi.at) {
			fi.setDriver(m)
			fi.at = plan.at
			fi.schedule()
		}
	case flushPlanAtClose:
		if !fi.at.IsZero() {
			fi.setDriver(m)
			fi.at = time.Time{}
			defaultPool.Unschedule(fi)
		}
	case flushPlanDiscard:
		return false
	}
	return true
}

func (fi *funnelInstance[T]) setDriver(m *ctxMeta) {
	refMeta(m)
	nodeRef(m.reads)
	fi.dropDriver()
	fi.driver, fi.driverRiders = m, m.reads
}

func (fi *funnelInstance[T]) dropDriver() {
	unrefMeta(fi.driver)
	nodeUnref(fi.driverRiders)
	fi.driver, fi.driverRiders = nil, nil
}

// schedule has the flush task find the instance at its deadline. If it is on its way
// there already, the flush task or the holder reads the deadline then.
func (fi *funnelInstance[T]) schedule() {
	if time.Until(fi.at) > 0 {
		defaultPool.Reschedule(fi, fi.at)
	} else if defaultPool.ClaimForFlush(fi) {
		fi.wave.flusher.add(fi)
	}
}

// flushIsDue reports whether the instance, at its turn, is to be flushed.
func (fi *funnelInstance[T]) flushIsDue() bool {
	return fi.wave.state.IsFlushing() || !fi.at.IsZero() && time.Until(fi.at) <= 0
}

// asksFirst reports whether the accumulator is asked before the flush.
func (fi *funnelInstance[T]) asksFirst() bool {
	return fi.confirmer != nil && !fi.wave.state.IsFlushing()
}

// rearm ends the instance's way through the delay queue, which found that its deadline
// has moved, and starts another if it has one. The caller has the instance.
func (fi *funnelInstance[T]) rearm() {
	fi.due.Store(dueNone)
	fi.ScheduledWorkItem = workq.ScheduledWorkItem{}
	fi.Init()
	if !fi.at.IsZero() {
		fi.schedule()
	}
}

// Execute implements [workq.Work], on a scheduler: the deadline has come.
func (fi *funnelInstance[T]) Execute(_ context.Context, ex workq.Execution) error {
	fi.wave.flusher.add(fi)
	ex.Starting()
	return nil
}

// Free implements [workq.Work]. The scheduler calls it after Execute, when the instance
// may be anyone's.
func (fi *funnelInstance[T]) Free() {}

// takeIdle returns an idle instance of a [NewMultiFunnel], held, or nil.
func (q *funnelQueue[T]) takeIdle() *funnelInstance[T] {
	for {
		fi, ok := q.idle.Take()
		if !ok {
			return nil
		}
		for {
			if fi.word.CompareAndSwap(instanceIdle, instanceHeld) {
				return fi
			}
			if fi.word.CompareAndSwap(instanceFlushing, instanceFlushingOut) {
				break
			}
			if fi.word.Load() == instanceEnded {
				q.instancePool.Release(fi)
				break
			}
		}
	}
}

// putIdle gives back an instance that the caller holds.
func (q *funnelQueue[T]) putIdle(fi *funnelInstance[T]) {
	for {
		if fi.due.Load() == dueFound && fi.settleDue() {
			return
		}
		fi.word.Store(instanceIdle)
		if fi.due.Load() != dueFound || !fi.word.CompareAndSwap(instanceIdle, instanceHeld) {
			q.idle.Release(fi)
			return
		}
	}
}

// settleDue settles an instance of a [NewMultiFunnel] that the flush task found while
// the caller held it. It reports whether the instance went to the flush task.
func (fi *funnelInstance[T]) settleDue() bool {
	if !fi.flushIsDue() {
		fi.rearm()
		return false
	}
	fi.due.Store(dueNone)
	fi.word.Store(instanceFlushingOut)
	fi.given = true
	fi.wave.flusher.add(fi)
	return true
}

// discard ends the instance without a flush. The caller has the instance, and it is in
// no pool.
func (fi *funnelInstance[T]) discard() {
	fi.dropFlow()
	fi.retire()
}

// dropFlow releases what an instance that is not flushed has of its items' flows.
func (fi *funnelInstance[T]) dropFlow() {
	fi.release(fi.flow.take())
	fi.dropDriver()
}

// release releases a chain of the batch and the references on it. That can end flows,
// and their follow-ups then continue the instance, as after a flush.
func (fi *funnelInstance[T]) release(riders *flowRiderNode) {
	if !riders.hasFollowUps() {
		nodeUnref(riders)
		return
	}
	ctx, _ := fi.flushContext(nil, riders)
	releaseBodyContext(ctx)
}

// retire finishes an instance that has ended, now or when the flush task comes by.
func (fi *funnelInstance[T]) retire() {
	if defaultPool.ClaimForFlush(fi) {
		fi.finish()
	} else if fi.queue.multi && !fi.due.CompareAndSwap(dueNone, dueSpent) {
		fi.finish() // the flush task has come by
	}
}

// finish recycles an instance that has ended. The caller has it alone.
func (fi *funnelInstance[T]) finish() {
	wv := fi.wave
	fi.queue.instancePool.Release(fi)
	wv.state.DecrementReference()
	wavePool.Release(wv)
}

// flushContext makes the context of the instance's flush: it continues the driver, and
// has the flow riders. An upward submit's flush takes
// the cancellation of the wave's pool, as its body would (borrowBodyContext).
func (fi *funnelInstance[T]) flushContext(
	ee executionEnvironment, riders *flowRiderNode,
) (context.Context, *ctxMeta) {
	src := fi.driver.selfCtx
	var poolMeta *ctxMeta
	if fi.driver.upward {
		src, poolMeta = fi.wave.scope.ctx, fi.wave.scope.meta
	}
	ctx, m := newBorrowedMeta(src, fi.driver, fi.wave, funnelContext)
	refMeta(poolMeta)
	m.poolMeta = poolMeta
	m.reg = fi.queue.reg
	m.executionEnvironment = ee
	m.accum.flush = true
	m.riders = riders
	return ctx, m
}

// verdict is an accumulator's answer about its flush.
type verdict uint8

const (
	verdictFlush verdict = iota
	verdictStay
	verdictDiscard
)

// confirm asks the accumulator about the flush. stack is the meta of the submit on whose
// stack that is, or nil on an executor. The caller discards the instance if the
// accumulator panics.
func (fi *funnelInstance[T]) confirm(ee executionEnvironment, stack *ctxMeta) verdict {
	ctx, m := fi.flushContext(ee, fi.flow.head)
	m.stack = stack
	m.pumpHandler = stack.onPump(fi.wave.scope)
	// Not releaseBodyContext: the tags stay the instance's.
	defer func() {
		m.stack = nil
		unrefMeta(m)
	}()
	defer m.accounts.CloseAndSettle()
	returned := false
	defer func() {
		if !returned {
			fi.queue.emitErr(ctx, errConfirmFlushTerminated)
		}
	}()
	plan := fi.confirmer.ConfirmFlush(ctx)
	returned = true
	switch plan.kind {
	case flushPlanAt:
		if time.Until(plan.at) > 0 {
			fi.at = plan.at
			return verdictStay
		}
	case flushPlanAtClose:
		fi.at = time.Time{}
		return verdictStay
	case flushPlanDiscard:
		return verdictDiscard
	}
	return verdictFlush
}

// flush calls the accumulator's Flush, on the flush task. The caller has the instance,
// and finishes it after.
func (fi *funnelInstance[T]) flush(ee *workerExEnv) {
	// The context takes over the instance's references on the tags, so their
	// follow-ups can run once it is released.
	ctx, _ := fi.flushContext(ee, fi.flow.take())
	defer func() {
		releaseBodyContext(ctx)
		fi.dropDriver()
	}()
	returned := false
	defer func() {
		if !returned {
			fi.queue.emitErr(ctx, errFlushTerminated)
		}
	}()
	err := fi.accumulator.Flush(ctx)
	returned = true
	fi.queue.emitErr(ctx, err)
}
