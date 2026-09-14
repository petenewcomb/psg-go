// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

// Listener is a reusable wake relay owned by a single entity (typically a work
// queue, whose relay wakes one of its parked workers). A notifier that holds it
// (as a demand's attendant) fires it via [Listener.Notify].
type Listener[N Notification] struct {
	fn func(N) bool
}

// NewListener returns a Listener that runs fn when fired, relaying the
// carried wake onward. fn reports whether the relayed wake reached a party
// that will act without any further event (see [Waiters.Notify]).
func NewListener[N Notification](fn func(N) bool) *Listener[N] {
	return &Listener[N]{fn: fn}
}

// Notify fires the listener's relay with n, forwarding its report.
func (m *Listener[N]) Notify(n N) bool { return m.fn(n) }
