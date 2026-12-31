// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/pushlist"
)

// waveFlusher runs the flushes of one wave, one after the other, in a task on an
// executor (docs/plan/funnel.md, "Flushes"). The task runs from the time that an
// instance comes due, or the wave closes, until there is nothing left to do. It takes
// each instance only at its turn; until then the instance takes in more values.
type waveFlusher struct {
	wave *waveImpl
	// due has the instances whose deadline has come, and those that the party that had
	// them has given up for their flush.
	due pushlist.List[dueInstance]
	// sweep is set when the wave's work has ended: every idle instance is to flush.
	sweep   atomic.Bool
	running atomic.Bool

	// chain has the instances taken from due. It is the task's.
	chain pushlist.Chain[dueInstance]
}

// dueInstance is a [funnelInstance] of any type.
type dueInstance interface {
	ListLink() *pushlist.Link[dueInstance]
	// flushTurn is the instance's turn in the flush task.
	flushTurn(ee *workerExEnv)
}

// add gives the flush task an instance. The caller's right to touch the instance ends
// here, and with it what kept the wave.
func (f *waveFlusher) add(fi dueInstance) {
	wv := f.wave
	wv.AddRef()
	wv.state.IncrementReference() // over that of the instance
	f.due.Push(fi)
	f.start()
	wv.state.DecrementReference()
	wavePool.Release(wv)
}

// start starts the task if it does not run. The caller keeps the wave from its recycle.
func (f *waveFlusher) start() {
	if f.running.Load() || !f.running.CompareAndSwap(false, true) {
		return // the task looks again before it ends
	}
	// The task has references of its own. Without one to be had the wave is Done, and
	// every instance has ended.
	if !f.wave.state.TryIncrementReference() {
		f.running.Store(false)
		return
	}
	f.wave.AddRef()
	bodyExecutor.Accept(f)
}

// Run implements [execpool.Task].
func (f *waveFlusher) Run(ee *workerExEnv) {
	wv := f.wave
	ended := false
	defer func() {
		if !ended {
			// A Flush called runtime.Goexit. Another task goes on with the rest.
			bodyExecutor.Accept(f)
			return
		}
		wv.state.DecrementReference()
		wavePool.Release(wv)
	}()
	for {
		fi := f.chain.Pop()
		if fi == nil {
			f.chain = f.due.TakeAll()
			fi = f.chain.Pop()
		}
		switch {
		case fi != nil:
			fi.flushTurn(ee)
			continue
		case f.sweep.Load():
			f.sweep.Store(false)
			for q := wv.funnels.Front(); q != nil; q = wv.funnels.Next(q) {
				q.impl.sweep(ee)
			}
			continue
		}
		f.running.Store(false)
		if f.due.Empty() && !f.sweep.Load() || !f.running.CompareAndSwap(false, true) {
			ended = true
			return
		}
	}
}

// flushTurn implements dueInstance.
func (fi *funnelInstance[T]) flushTurn(ee *workerExEnv) {
	q := fi.queue
	switch given := fi.given; {
	case given && q.multi:
		fi.given = false
		fi.flushTaken(ee)
	case given:
		fi.flushAndFinish(ee)
	case q.multi:
		fi.flushTurnMulti(ee)
	default:
		// Whoever has the turn sees it, and settles the instance.
		q.due.Push(fi)
		if q.tryTurn() {
			q.flushDue(ee)
		}
	}
}

func (fi *funnelInstance[T]) flushAndFinish(ee *workerExEnv) {
	defer fi.finish()
	fi.flush(ee)
}

// flushDue settles the due list of a [NewFunnel]. The flush task has the turn.
func (q *funnelQueue[T]) flushDue(ee *workerExEnv) {
	c := q.due.TakeAll()
	flush := false
	for d := c.Pop(); d != nil; d = c.Pop() {
		fi := d.(*funnelInstance[T]) //nolint:forcetypeassert // the funnel's list has only its instances
		switch {
		case fi != q.cur:
			fi.finish()
		case fi.flushIsDue():
			flush = true
		default:
			fi.rearm()
		}
	}
	if flush {
		q.flushCurrent(ee)
	} else {
		q.leave()
	}
}

// flushCurrent flushes the funnel's instance, if its accumulator does not object. The
// flush task has the turn, and gives it back before the flush.
func (q *funnelQueue[T]) flushCurrent(ee *workerExEnv) {
	fi := q.cur
	flush := false
	func() {
		defer q.leave()
		flush = q.confirmCurrent(ee, nil)
	}()
	if flush {
		fi.flushAndFinish(ee)
	}
}

// confirmCurrent asks the accumulator of the funnel's instance about the flush that is
// due, if it wants to be asked, and does what it says. It reports whether the instance
// is to be flushed: it is then no longer the funnel's. The caller has the turn. For
// stack, see confirm.
func (q *funnelQueue[T]) confirmCurrent(ee executionEnvironment, stack *ctxMeta) (flush bool) {
	fi := q.cur
	answer := verdictDiscard // if the accumulator panics
	defer func() {
		if answer == verdictDiscard {
			q.cur = nil
			fi.dropFlow()
			fi.finish()
		}
	}()
	if !fi.asksFirst() {
		answer = verdictFlush
	} else {
		answer = fi.confirm(ee, stack)
	}
	switch answer {
	case verdictFlush:
		q.cur = nil
	case verdictStay:
		fi.rearm()
	case verdictDiscard:
	}
	return answer == verdictFlush
}

// flushTurnMulti takes the instance if it is idle, in place, and otherwise leaves it to
// the party that has it.
func (fi *funnelInstance[T]) flushTurnMulti(ee *workerExEnv) {
	for !fi.word.CompareAndSwap(instanceIdle, instanceFlushing) {
		if fi.word.CompareAndSwap(instanceHeld, instanceHeldDue) {
			return
		}
		if fi.word.Load() == instanceSpent {
			fi.finish()
			return
		}
	}
	if !fi.flushIsDue() {
		fi.rearm()
		fi.stay()
		return
	}
	fi.flushTaken(ee)
}

// flushTaken flushes an instance of a [NewMultiFunnel] that the flush task has, if its
// accumulator does not object.
func (fi *funnelInstance[T]) flushTaken(ee *workerExEnv) {
	if fi.asksFirst() {
		answer := verdictDiscard
		func() {
			defer func() {
				if answer == verdictDiscard {
					fi.dropFlow()
					fi.endTaken()
				}
			}()
			answer = fi.confirm(ee, nil)
		}()
		switch answer {
		case verdictDiscard:
			return
		case verdictStay:
			fi.rearm()
			fi.stay()
			return
		case verdictFlush:
		}
	}
	defer fi.endTaken()
	fi.flush(ee)
}

// stay gives an instance that the flush task has taken back to the idle pool.
func (fi *funnelInstance[T]) stay() {
	if !fi.word.CompareAndSwap(instanceFlushing, instanceIdle) {
		fi.word.Store(instanceHeld) // a submit dropped it from the pool
		fi.queue.putIdle(fi)
	}
}

// endTaken ends an instance that the flush task has taken. If it is still in the idle
// pool, whoever takes it from there recycles it.
func (fi *funnelInstance[T]) endTaken() {
	wv := fi.wave
	if fi.word.CompareAndSwap(instanceFlushing, instanceEnded) {
		wv.state.DecrementReference()
		wavePool.Release(wv)
		return
	}
	fi.finish()
}

// sweep implements funnelImpl. An instance that is in use is not missed: its user's
// work ends after it gives the instance back, and then the wave asks for a sweep again.
func (q *funnelQueue[T]) sweep(ee *workerExEnv) {
	if !q.multi {
		if !q.tryTurn() {
			return
		}
		fi := q.cur
		q.cur = nil
		q.leave()
		if fi != nil {
			fi.flushAndRetire(ee)
		}
		return
	}
	for fi := q.takeIdle(); fi != nil; fi = q.takeIdle() {
		fi.flushAndRetire(ee)
	}
}

func (fi *funnelInstance[T]) flushAndRetire(ee *workerExEnv) {
	defer fi.retire()
	fi.flush(ee)
}
