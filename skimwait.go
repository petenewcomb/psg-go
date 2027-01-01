// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/timerp"
)

// bodySkims counts the skim values of one body that no pump has taken yet. A
// body's submit to a skimmer always queues its value if the body has none
// there, so a pump finds the value without a wake. If the body has one there
// and the gate is closed, the submit waits until a pump takes one of them, so a
// body that submits in a loop goes at the pump's pace (PN 2026-12-24). A value
// for an outer scope does not count: that scope's pump may be waiting for the
// body's own scope to end, so the body must not wait for it.
type bodySkims struct {
	pending atomic.Int32
	parked  atomic.Int32 // submits of the body that wait; waiters is ready if it is not zero
	once    sync.Once
	waiters rdvq.Waiters[permits.Wake]
}

// taken notes that a pump took one of the body's values, or that it was freed.
func (b *bodySkims) taken() {
	if b.pending.Add(-1) < 0 {
		panic("streampool: body's skim count decremented below zero")
	}
	b.wake()
}

func (b *bodySkims) wake() {
	if b.parked.Load() > 0 {
		b.waiters.Notify(permits.Wake{})
	}
}

// skimBody returns the meta whose skim values a submit from cm counts with: the
// body it runs in, in the submitter's own scope.
func (cm *ctxMeta) skimBody() *ctxMeta {
	start, rs := cm.party()
	for m := start; m != nil && (m.wave == nil || m.wave.scope == rs); m = m.syncParent() {
		if m.reg != nil {
			return m
		}
	}
	return start
}

// holdsSkim reports whether a submit of a skim value from body waits, and
// teaches the body's domain the closed grounding also if it does not: the
// submits that start such bodies are then held back, though no body parks.
func (g *gateCheck) holdsSkim(body *ctxMeta) bool {
	m := g.member(nil)
	if m == nil {
		return false
	}
	regulatorOf(body).learn(m)
	return body.skims.pending.Load() > 0
}

// waitTaken parks the body, its permits given back, while holdsSkim says so.
func (g *gateCheck) waitTaken(ctx context.Context, body *ctxMeta, bracket *lazyPark, deadline time.Time) error {
	if expired(deadline) {
		return errExpired
	}
	bracket.Secure()
	b := &body.skims
	b.once.Do(b.waiters.Init)
	b.parked.Add(1)
	defer b.parked.Add(-1)
	ctxDone := waitDone(ctx)
	timer := deadlineTimer(deadline)
	defer timerp.Put(timer)
	timeout := timerCh(timer)
	holds := func() bool { return g.holdsSkim(body) }
	for holds() {
		_, woken := b.waiters.WaitFunc(holds, func(ch <-chan permits.Wake) (permits.Wake, bool) {
			select {
			case n := <-ch:
				return n, true
			case <-ctxDone:
				return permits.Wake{}, false
			case <-timeout:
				return permits.Wake{}, false
			}
		})
		err := ctx.Err()
		if err == nil && expired(deadline) {
			err = errExpired
		}
		if err != nil {
			if woken {
				b.wake() // for another submit of the same body
			}
			return err
		}
	}
	return nil
}
