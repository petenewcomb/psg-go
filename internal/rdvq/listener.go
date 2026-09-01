// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import (
	"context"
	"sync"

	"github.com/petenewcomb/streampool/internal/omnipool"
	"github.com/petenewcomb/streampool/internal/trace"
)

// Listener is a reusable wake relay owned by a single entity (typically a work
// queue, whose relay wakes one of its parked workers). It can be planted in
// multiple Listeners sets — each planting is one-shot, popped by the set's next
// walk — and it can be fired directly via [Listener.Notify] by a notifier that
// holds it (e.g. as a demand's attendant).
//
// The mutex protects the planted-set bookkeeping against concurrent walks
// firing from different goroutines.
type Listener[N Notification] struct {
	fn func(N) bool

	mu      sync.Mutex
	addedTo map[*Listeners]struct{}
}

// NewListener returns a Listener that runs fn when fired, relaying the
// carried wake onward. fn reports whether the relayed wake reached a party
// that will act without any further event (see [Waiters.Notify]); a set walk
// fires with a valueless wake and discards the report, a direct
// [Listener.Notify] forwards both value and report.
func NewListener[N Notification](fn func(N) bool) *Listener[N] {
	return &Listener[N]{fn: fn}
}

// Notify fires the listener's relay directly with n, forwarding its report.
func (m *Listener[N]) Notify(n N) bool { return m.fn(n) }

// listenerNotifyWrapper wraps the parameters needed to call Listener.notify,
// avoiding the allocation of a closure in Listener.AddTo. The wrapper is pooled
// and reused across calls.
// listenerFirer lets the pooled wrapper stay non-generic: firing needs no
// wake value (a listener fires its domain's zero wake itself).
type listenerFirer interface {
	notify(*Listeners)
}

type listenerNotifyWrapper struct {
	listener  listenerFirer
	listeners *Listeners

	notifyFn func() // avoid reallocating closure
}

func (w *listenerNotifyWrapper) Init() {
	w.notifyFn = w.notify
}

func (w *listenerNotifyWrapper) Reset() {
	*w = listenerNotifyWrapper{
		notifyFn: w.notifyFn,
	}
}

func (w *listenerNotifyWrapper) notify() {
	w.listener.notify(w.listeners)
	listenerNotifyWrapperPool.Release(w)
}

// AddTo plants this listener in the given Listeners set. If already planted
// there, this is a no-op. The planting is one-shot: the set's next walk pops
// and fires it, after which the owner re-plants on its next retry.
//
//nolint:contextcheck // background context used only for tracing
func (m *Listener[N]) AddTo(listeners *Listeners) {
	traceRegion := "rdvq.Listener.AddTo"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Listener=%p, listeners=%p", m, listeners)

	m.mu.Lock()
	_, alreadyAdded := m.addedTo[listeners]
	if !alreadyAdded {
		if m.addedTo == nil {
			m.addedTo = make(map[*Listeners]struct{})
		}
		m.addedTo[listeners] = struct{}{}
	}
	m.mu.Unlock()

	if !alreadyAdded {
		w := listenerNotifyWrapperPool.Get()
		w.listener = m
		w.listeners = listeners
		listeners.add(w.notifyFn)
	}
}

//nolint:contextcheck // background context used only for tracing
func (m *Listener[N]) notify(listeners *Listeners) {
	traceRegion := "rdvq.Listener.notify"
	defer trace.StartRegion(context.Background(), traceRegion).End()
	trace.Logf(context.Background(), traceRegion, "Listener=%p, listeners=%p", m, listeners)

	m.mu.Lock()
	delete(m.addedTo, listeners)
	fn := m.fn
	m.mu.Unlock()

	// A set walk is a broadcast: the wake carries no source, and every
	// recipient re-derives the announced state itself.
	fn(*new(N))
}

var listenerNotifyWrapperPool = omnipool.For[listenerNotifyWrapper]()
