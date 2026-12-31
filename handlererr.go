// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"

	"github.com/petenewcomb/streampool/internal/cerr"
)

// HandlerError is an error of user code that the framework called: a handler, an
// accumulator or a follow-up. Whoever pumps the scope (see [Run]) gets it, once: a drain,
// [TrySkim], [TrySkimAll], or a submit from the scope's top level.
//
// A submit that returns one has not accepted its own value, and can be made again. Other
// errors are about the submit itself. So a loop that goes on past the errors of handlers:
//
//	for {
//		err := op.Submit(ctx, value)
//		var he *streampool.HandlerError
//		if ctx.Err() != nil || !errors.As(err, &he) {
//			return err
//		}
//		report(he) // of another value
//	}
//
// The check of ctx comes first, as ctx may have been cancelled with a HandlerError as its
// cause, which Submit then returns.
//
// If a body returns a HandlerError, such as one from the drain of an inner scope, that is
// wrapped as any other error. So the outermost one is of the body that ended with the
// error, and the innermost one of the body where it began:
//
//	for errors.As(he.Err, &he) {
//	}
//
// A resequencer has two as well, both of its op: the outer one is of the submit that
// released the value, and the inner one, with the flow of the value, of the call of the
// handler for it.
type HandlerError struct {
	// Err is the error as the user code returned it, or one that matches [ErrTerminated]
	// if that did not return.
	Err error

	// OpPC is what the PC method of the op returns ([Launcher.PC]). It is 0 for a
	// follow-up. [runtime.CallersFrames] gives its file and line; runtime.FuncForPC can
	// give the wrong line.
	OpPC uintptr

	// Flow shows the values and tags of the flow that the user code saw, to
	// [FlowKey.From] and [FlowTag.InFlow], and nothing else. It is a copy: it does not
	// hold up the follow-ups of the flow, so what they clean up may be gone. It is
	// cancelled, and a submit with it fails.
	Flow context.Context //nolint:containedctx // see above
}

// Error returns the text of Err.
func (e *HandlerError) Error() string { return e.Err.Error() }

// Unwrap returns Err.
func (e *HandlerError) Unwrap() error { return e.Err }

const errFlowForReading = cerr.Error("streampool: HandlerError.Flow is only for reading a flow")

// flowForReading is the ancestor of every HandlerError.Flow.
var flowForReading = func() context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errFlowForReading)
	return ctx
}()

// newHandlerError wraps err, which is not nil, of the user code that ran under ctx.
func newHandlerError(ctx context.Context, opPC uintptr, err error) error {
	e := &HandlerError{Err: err, OpPC: opPC, Flow: flowForReading}
	if m, ok := metaFromContext(ctx); ok && m.flow() != nil {
		// As the severed copy of a hold: never recycled.
		flow := newHoldMeta(severedRiders(m.flow()))
		e.Flow = metaCtxPool.WithValue(flowForReading, flow) //nolint:contextcheck // it is not a child of ctx
		flow.selfCtx = e.Flow
	}
	return e
}
