// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"
)

// Execution is what a running [Work] may ask of the driver executing it.
// There are three drivers: a queue's controller, which attempts delivered
// and fresh items and parks; [Inline], which runs one work on the caller's
// goroutine; and [Registering], one non-blocking attempt on the caller's
// goroutine that may leave the work registered at a resource.
//
// A work that finds a resource it needs busy asks two questions. A driver
// that offers a relay (`Relay() (*Relay[N], Work)`, typed on its
// queue's wake and reached by asserting the execution for it) permits
// registering: arm an attendant at the resource that relays the completion
// wake, with the item beside it, through the relay; re-check once; and
// return unstarted — the item rests at the resource, whose completion
// delivers it to the relay's queue. MayBlock means blocking is permitted —
// only the inline driver's blocking dispatch grants it; a controller's
// passes never block. Neither means return unstarted; the driver decides
// what that means (an item resting at a resource, or a "cannot" report).
type Execution interface {
	// Starting confirms the work runs. Call it before running, never after
	// a miss.
	Starting()
	// Started reports whether Starting was called.
	Started() bool
	// MayBlock reports whether the work may block.
	MayBlock() bool
	// Delivered reports whether this attempt is a delivery: the driver took
	// the item from a resource's completion wake, or from the queue where a
	// refused delivery left it. The attempt then runs under the delivery's
	// own accounting at the resource.
	Delivered() bool
}

// Securer is a driver's first-body hook: Secure fires exactly once per
// drive, just before the first work body runs, on every path work reaches
// execution. A func is one ([SecureFunc]); a pooled object is another, and
// neither allocates on the way in.
type Securer interface {
	Secure()
}

// SecureFunc adapts a func to [Securer].
type SecureFunc func()

func (f SecureFunc) Secure() { f() }

// Inline drives one work item on the caller's goroutine, outside any queue:
// [Inline.Run] for a dispatch that may block until it starts, [Inline.Try]
// for a one-shot attempt that reports whether it started. Registering is
// never permitted (no queue would receive the delivery). The zero value is
// ready; a driver is reusable after either call returns.
type Inline struct {
	started  bool
	mayBlock bool
}

func (d *Inline) Starting()       { d.started = true }
func (d *Inline) Started() bool   { return d.started }
func (d *Inline) MayBlock() bool  { return d.mayBlock }
func (d *Inline) Delivered() bool { return false }

// Run executes w to started-or-error, blocking as w needs, and frees it. A w
// that neither starts nor errors is a framework bug (a dispatch that may
// block has no third outcome) and panics.
func (d *Inline) Run(ctx context.Context, w Work) error {
	d.started, d.mayBlock = false, true
	defer w.Free() // w can run other work while it waits, and that can panic
	err := w.Execute(ctx, d)
	if err == nil && !d.started {
		panic("workq: Inline.Run dispatch neither started nor errored")
	}
	return err
}

// Try executes w once without blocking and reports whether it started. An
// unstarted w is returned to the caller unfreed, to retry or drop.
func (d *Inline) Try(ctx context.Context, w Work) (bool, error) {
	d.started, d.mayBlock = false, false
	err := w.Execute(ctx, d)
	if !d.started {
		return false, err
	}
	w.Free()
	return true, err
}

// Registering drives one non-blocking attempt on the caller's goroutine
// that may register: the work arms the given relay as its attendant at a
// resource that refuses it, and the resource's completion delivers the item
// to the relay's queue. It is the nested dispatch's driver, whose miss no
// longer belongs to the dispatcher. The zero value is ready; a driver is
// reusable after Try returns.
type Registering[N Notification] struct {
	Inline
	relay   *Relay[N]
	work    Work
	bracket Securer
}

// ParkBracket is the park bracket of a [Registering.TryParking] dispatch,
// nil for [Registering.Try]. Non-nil means the work may park for a
// resource, as its own attendant, without helping: the bracket's Secure
// opens the dispatcher's park bracket before the first wait.
func (d *Registering[N]) ParkBracket() Securer { return d.bracket }

// TryParking is [Registering.Try] for a dispatch from a body, which may also
// park for a resource (candidate A, WORKING_NOTES PN 10-24/25). bracket
// opens the body's park bracket at the first wait that really parks; the
// caller closes it after Try returns, after the hand-off.
// MayBlock stays false: the hand-off off an executor goroutine never blocks.
func (d *Registering[N]) TryParking(ctx context.Context, relay *Relay[N], w Work, bracket Securer) (bool, error) {
	d.bracket = bracket
	defer func() { d.bracket = nil }()
	return d.Try(ctx, relay, w)
}

// Relay is the relay the work arms and the work itself, for the attendant.
func (d *Registering[N]) Relay() (*Relay[N], Work) { return d.relay, d.work }

// Try executes w once without blocking, with relay on offer, and reports
// whether it started. A started w is freed. An unstarted w that returns no
// error rests at the resource that refused it, registered with the relay
// armed, and is nobody's to touch: the resource's completion delivers it.
// An errored w is returned unfreed for the caller to fail.
func (d *Registering[N]) Try(ctx context.Context, relay *Relay[N], w Work) (bool, error) {
	d.started, d.mayBlock = false, false
	d.relay, d.work = relay, w
	err := w.Execute(ctx, d)
	d.relay, d.work = nil, nil
	if !d.started {
		return false, err
	}
	w.Free()
	return true, err
}
