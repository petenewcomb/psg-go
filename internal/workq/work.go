// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"fmt"

	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/trace"
)

// WorkFunc is a work item that either executes now or stays registered at
// the resource that refused it. It must call ex.Starting before starting
// execution to confirm it will execute, and must not call it if it cannot.
// When it cannot execute under a driver that offers a relay ([Execution]),
// it arms its attendant at the gating resource before its final re-check
// and re-checks after arming, so a condition that turns true between the
// check and the arm is not missed (register-then-confirm,
// docs/notification-conservation.md); the resource's completion then
// delivers the item to the relay's queue.
type WorkFunc func(context.Context, Execution) error

// Notification is the constraint on this package's wake values: the
// transport's settle ([rdvq.Notification]) plus conservation — the hold
// decision and the settle bookkeeping are this package's own uses.
type Notification interface {
	rdvq.Notification
	// Conserved reports whether the wake is a value somebody owes a settle.
	Conserved() bool
}

// Carrier is a wake that carries the work item its source enabled: a
// completion wake names the registered demand it filled, and the item that
// holds the demand rides beside it. The wake's taker attempts that item;
// while the wake is unsettled the item is registered and has not started,
// so the carried pointer is live.
type Carrier interface {
	// Item returns the carried work; nil for a wake that carries none.
	Item() Work
}

// carried returns the work n carries, or nil.
func carried[N Notification](n N) Work {
	if c, ok := any(n).(Carrier); ok {
		return c.Item()
	}
	return nil
}

type Work interface {
	Execute(context.Context, Execution) error

	// Free is called exactly once when this Work is no longer needed. After
	// the call to Free is initiated, no further access to the Work will be
	// attempted. This allows Free to deallocate or pool resources associated
	// with the Work, including the Work itself.
	Free()
}

// WorkItem supplies a [Work]'s trace identity: an ID drawn when the item is
// initialized while tracing is on, 0 otherwise.
type WorkItem struct {
	id trace.ID
}

func (wi *WorkItem) Init() {
	wi.id = 0
	if trace.IsEnabled() {
		wi.id = trace.NewID()
	}
}

func (wi *WorkItem) ID() trace.ID {
	return wi.id
}

func (wi *WorkItem) Free() {
}

func (wi *WorkItem) String() string {
	return fmt.Sprintf("WorkItem#%v", wi.id)
}
