// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package workq

import (
	"context"

	"github.com/petenewcomb/streampool/internal/rdvq"
)

// Execution is what a running [Work] may ask of the driver executing it. There
// are two drivers: a queue's controller, which postpones a busy work and
// retries it, and [Inline], which runs one work on the caller's goroutine.
//
// A work that finds a resource it needs busy asks two questions. Listener
// non-nil means registering is permitted: arm the relay at the resource (as a
// demand's attendant, or in a fallback set), re-check once, and return
// unstarted — the driver postpones and the relay re-drives it. MayBlock means
// blocking is permitted — only the inline driver's blocking dispatch grants
// it; a controller's passes never block. Neither true means return unstarted;
// the driver decides what that means (a postpone, or a "cannot" report).
//
// A controller's park is preceded by a confirm that only confirms: it
// re-attempts the work it holds with MayStart false, and a work that reaches
// its start point then reports Ready instead of starting. Any Ready report
// ends the confirm, the worker leaves the wait protocol — its registration
// is abandoned and a wake that lands in it is forwarded — and the next sweep
// starts the work outside any registration. A work never starts inside a
// registration, so a landed wake always promises an attempt the worker can
// make.
type Execution[N Notification] interface {
	// Starting confirms the work runs. Call it before running, never after
	// a miss, and never while MayStart is false.
	Starting()
	// Started reports whether Starting was called.
	Started() bool
	// Blocking announces the work is about to block; call it once, before
	// the first block, so a controller can release the rest of its sweep.
	Blocking()
	// MayBlock reports whether the work may block.
	MayBlock() bool
	// MayStart reports whether the work may start; false during a
	// controller's confirm, where a work that could start reports Ready.
	MayStart() bool
	// Ready reports that the work would start now. Valid only while MayStart
	// is false.
	Ready()
	// Listener is the driving queue's relay, to arm before the final
	// re-check of a miss; nil when registering is not permitted.
	Listener() *rdvq.Listener[N]
}

// Inline drives one work item on the caller's goroutine, outside any queue:
// [Inline.Run] for a dispatch that may block until it starts, [Inline.Try]
// for a one-shot attempt that reports whether it started. Registering is
// never permitted (no queue would be re-driven). The zero value is ready;
// a driver is reusable after either call returns.
type Inline[N Notification] struct {
	started  bool
	mayBlock bool
}

func (d *Inline[N]) Starting()      { d.started = true }
func (d *Inline[N]) Started() bool  { return d.started }
func (d *Inline[N]) Blocking()      {}
func (d *Inline[N]) MayBlock() bool { return d.mayBlock }
func (d *Inline[N]) MayStart() bool { return true }
func (d *Inline[N]) Ready() {
	panic("workq: Ready reported to an inline driver, which never probes")
}
func (d *Inline[N]) Listener() *rdvq.Listener[N] { return nil }

// Run executes w to started-or-error, blocking as w needs, and frees it. A w
// that neither starts nor errors is a framework bug (a dispatch that may
// block has no third outcome) and panics.
func (d *Inline[N]) Run(ctx context.Context, w Work[N]) error {
	d.started, d.mayBlock = false, true
	err := w.Execute(ctx, d)
	if err == nil && !d.started {
		panic("workq: Inline.Run dispatch neither started nor errored")
	}
	w.Free()
	return err
}

// Try executes w once without blocking and reports whether it started. An
// unstarted w is returned to the caller unfreed, to retry or drop.
func (d *Inline[N]) Try(ctx context.Context, w Work[N]) (bool, error) {
	d.started, d.mayBlock = false, false
	err := w.Execute(ctx, d)
	if !d.started {
		return false, err
	}
	w.Free()
	return true, err
}
