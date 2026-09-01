// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/petenewcomb/streampool/internal/rdvq"
)

// TODO: update
// WorkFunc represents a work item that will execute immediately or provide
// notification for later retry. If ex.Starting is nil, the work function is
// being abandoned and must release any acquired resources and exit without
// executing its work. Otherwise, the work function must call ex.Starting before
// starting execution to confirm it will execute, and must not call ex.Starting
// if it cannot execute. If not executing immediately and ex.AddToListeners is not
// nil, it must call ex.AddToListeners to register for notification when execution
// should be retried (e.g., when resources become available).
//
// IMPORTANT: After calling ex.AddToListeners the work function must re-check the
// condition that caused it to not execute and execute anyway if the condition
// allows. This avoids a race in which the condition becomes true between the
// initial check and the registration of the ReadyFn.
type WorkFunc[N Notification] func(context.Context, Execution[N]) error

// Notification is the constraint on this package's wake values: the
// transport's settle ([rdvq.Notification]) plus conservation — the hold
// decision and the settle bookkeeping are this package's own uses.
type Notification interface {
	rdvq.Notification
	// Conserved reports whether the wake is a value somebody owes a settle.
	Conserved() bool
}

type Work[N Notification] interface {
	ID() WorkID
	Group() GroupID
	Execute(context.Context, Execution[N]) error

	// Free is called exactly once when this Work is no longer needed. After
	// the call to Free is initiated, no further access to the Work will be
	// attempted. This allows Free to deallocate or pool resources associated
	// with the Work, including the Work itself.
	Free()
}

// Announced is implemented by work whose attempt a conserved wake can
// announce — work gated on a pool demand, which the pool's completion wake
// names. The driving controller asks it to settle the wake it holds: the
// announced work's start consumes the wake, its postpone forwards the wake
// at once, and any other work's start forwards it (the announced attempt is
// not this one). Work that never registers a demand need not implement it.
type Announced[N Notification] interface {
	AnnouncedBy(N) bool
}

func announcedBy[N Notification](w Work[N], n N) bool {
	a, ok := w.(Announced[N])
	return ok && a.AnnouncedBy(n)
}

// Stats counts sweeps and attempts by what drove them, and how held wakes
// were settled. Measurement for the selectivity decision (whether a sweep
// woken by a named wake should attempt only the named work); not part of
// the design.
var Stats struct {
	NamedSweeps, NamedAttempts atomic.Int64 // the sweep held a conserved wake
	OtherSweeps, OtherAttempts atomic.Int64 // every other sweep
	AnnouncedStarts            atomic.Int64 // wake consumed by the announced work's start
	AnnouncedPostpones         atomic.Int64 // wake forwarded at the announced work's postpone
	StrangerStarts             atomic.Int64 // wake forwarded at another work's start
	ParkForwards               atomic.Int64 // wake forwarded at park-commit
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
