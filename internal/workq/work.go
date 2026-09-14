// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/rdvq"
)

// WorkFunc is a work item that either executes now or arranges to be retried.
// It must call ex.Starting before starting execution to confirm it will
// execute, and must not call it if it cannot. When it cannot execute under
// a driver that offers a relay ([Execution]), it registers for the retry
// before its final re-check — arming its attendant at the gating resource —
// and re-checks after registering, so a condition that turns true between
// the check and the registration is not missed (register-then-confirm,
// docs/notification-conservation.md).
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
// holds the demand rides beside it. The engine asks the wake, not the item,
// because the item it carries may have started and been recycled by
// another attempt while the wake was held; the wake answers against the
// live item the engine holds.
type Carrier interface {
	// Announces reports whether the wake announces w's attempt: it carries
	// w, and names a registration w still holds.
	Announces(w Work) bool
}

// announces reports whether n is a [Carrier] announcing w.
func announces[N Notification](n N, w Work) bool {
	c, ok := any(n).(Carrier)
	return ok && c.Announces(w)
}

type Work interface {
	ID() WorkID
	Group() GroupID
	Execute(context.Context, Execution) error

	// Free is called exactly once when this Work is no longer needed. After
	// the call to Free is initiated, no further access to the Work will be
	// attempted. This allows Free to deallocate or pool resources associated
	// with the Work, including the Work itself.
	Free()
}

var workIDCounter atomic.Int64

type WorkID int64
type GroupID int64

const InvalidWorkID = WorkID(0)
const InvalidGroupID = GroupID(0)

func NewWorkID() WorkID {
	return WorkID(workIDCounter.Add(1))
}

func NewGroupID() GroupID {
	return GroupID(workIDCounter.Add(1))
}

type WorkItem struct {
	id    WorkID
	group GroupID
}

func (wi *WorkItem) Init(group GroupID) {
	wi.id = NewWorkID()
	if group <= InvalidGroupID {
		panic("must supply valid group ID")
	}
	wi.group = group
}

func (wi *WorkItem) ID() WorkID {
	return wi.id
}

func (wi *WorkItem) Group() GroupID {
	return wi.group
}

func (wi *WorkItem) Free() {
}

func (wi *WorkItem) String() string {
	return fmt.Sprintf("WorkItem#%d", wi.id)
}
