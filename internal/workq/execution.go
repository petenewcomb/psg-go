// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import "github.com/petenewcomb/streampool/internal/rdvq"

// Listeners is an alias for rdvq.Listeners for convenience
type Listeners = rdvq.Listeners

// Execution provides the interface for a work function to interact with
// the work queue system.
type Execution[N Notification] struct {
	Blocking func() // Call before blocking to release resources
	Starting func() // Call before starting execution to confirm execution

	// Listener is the wake relay of the queue whose controller is driving this
	// execution — the identity a gated work arms as its registered demand's
	// attendant, or plants in an unreserved resource's Listeners set, before
	// the final re-check of a listen-capable miss. Set for every
	// controller-driven execution; listen capability is CanListen, not this
	// field's presence.
	Listener *rdvq.Listener[N]

	// CanListen marks a listen-capable pass: a miss arms the queue's relay
	// as its registered demand's attendant. False on opportunistic
	// non-listening sweeps and inline one-shot tries, whose misses leave the
	// demand registered but unattended — the cycling caller's next
	// re-presentation is the attendance.
	CanListen bool

	// Queue queues a work item as fresh on the queue whose controller is
	// driving this execution. A work that runs user code installs it into the
	// meta's execution environment for the duration, so a nested dispatch made
	// inside the body (a skim handler) lands its sub-work on the driving queue
	// — synchronously, on the controller's own goroutine, so fresh stays
	// controller-written. Non-nil for controller-driven executions; nil for
	// inline one-shot tries.
	Queue QueueWorkFunc[N]

	started func() bool
}

func (ex Execution[N]) ShouldBlockOrPostpone() bool {
	return ex.CanListen
}

func (ex Execution[N]) Started() bool {
	return ex.started()
}

type Executor[N Notification] struct {
	baseEx     Execution[N] // avoid closure reallocations
	wasStarted bool
}

func (e *Executor[N]) BaseEx() Execution[N] {
	if e.baseEx.started == nil {
		e.baseEx = Execution[N]{
			Blocking: e.Blocking,
			Starting: e.Starting,
			started:  e.started,
		}
	}
	return e.baseEx
}

func (e *Executor[N]) Blocking() {
}

func (e *Executor[N]) Starting() {
	e.wasStarted = true
}

func (e *Executor[N]) started() bool {
	return e.wasStarted
}

func (e *Executor[N]) Reset() {
	e.wasStarted = false
}
