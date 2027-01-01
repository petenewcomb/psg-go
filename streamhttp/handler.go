// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package streamhttp runs the requests of an [http.Server] in streampool scopes.
//
// [Handler] wraps an [http.Handler], so it goes with any server, router and
// middleware:
//
//	mux.Handle("POST /events", streamhttp.Handler(ingest, time.Second))
//
// Each request then has a scope of its own, and waits outside while earlier requests of
// its route wait inside for a resource that the route uses.
package streamhttp

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/petenewcomb/streampool"
)

// Option is an option of [Handler].
type Option interface{ apply(h *handler) }

type optionFunc func(h *handler)

func (f optionFunc) apply(h *handler) { f(h) }

// RegulatedBy makes r the [streampool.Regulator] of the requests, in place of that of the
// line that calls [Handler]. Use it to keep routes apart that one line wraps, or to let
// routes that use the same resources share one. r must outlive the request: what it learns
// from one helps the next. A middleware that runs for each request can take r from a map, such as
// by the request's Pattern. It panics if r is nil.
func RegulatedBy(r *streampool.Regulator) Option {
	regulation := streampool.RegulatedBy(r)
	return optionFunc(func(h *handler) { h.regulation = regulation })
}

// OnError makes f take the errors that would otherwise break off the response (see
// [Handler]). r is the request as the server gave it. All work of the request is done when f
// runs, but the wrapped handler may have sent a response already, or a part of it. If f
// returns, the response ends normally. To break it off, f panics with
// [http.ErrAbortHandler].
//
// err includes the cancellation of the request's context, so f is also called when the client
// left early. It panics if f is nil.
func OnError(f func(w http.ResponseWriter, r *http.Request, err error)) Option {
	if f == nil {
		panic("streamhttp: OnError(nil)")
	}
	return optionFunc(func(h *handler) { h.onError = f })
}

// Handler returns a handler that serves each request with next, in a new scope
// ([streampool.Run]). The context of the request that next gets is the top level of the
// scope: next launches work with it, and collects the results and errors with
// [streampool.Drain]. The request ends when all work in the scope is done, so
// [http.Server.Shutdown] waits for that too. next gets the server's own
// ResponseWriter.
//
// A request waits before next runs while earlier requests wait inside for a resource that
// this route has waited for before, and while the processors are never idle. If that takes
// longer than maxWait, next does not run, and the client gets the status 503. With a maxWait of
// zero, a request that would have to wait gets it at once. Keep maxWait short: the server may not
// notice that a client has left until the body of its request is read, so such a request
// waits to the end.
//
// As for the ops of streampool, the line of code that calls Handler decides which requests
// wait for the same resources ([streampool.Regulator]). So Handler also works in a middleware that
// wraps the handler again for each request, as some routers make it do. But routes that one
// line wraps, such as in a loop or in a middleware for a whole router, hold up each other: if
// one waits, all do. Wrap each route by a line of its own, or give each its own Regulator with
// [RegulatedBy].
//
// An error that next did not collect, such as that of a task that failed after next
// returned, comes too late to choose a status. Handler then writes it to the server's
// ErrorLog and breaks off the response, so that a client that has not got all of it does not
// take it for a success. It does not log the cancellation of the request's context.
// [OnError] replaces all this.
func Handler(next http.Handler, maxWait time.Duration, opts ...Option) http.Handler {
	if next == nil {
		panic("streamhttp: Handler(nil)")
	}
	h := &handler{maxWait: maxWait, onError: breakOff}
	for _, opt := range opts {
		if opt != nil {
			opt.apply(h)
		}
	}
	// A nil regulation leaves the Regulator of the line that called Handler.
	h.runner = streampool.NewFnRunner(func(ctx context.Context, x exchange, _ error) error {
		next.ServeHTTP(x.w, x.r.WithContext(ctx))
		return nil
	}, streampool.RegulatedAtCaller(1), h.regulation)
	return h
}

// exchange is a request and its response.
type exchange struct {
	w http.ResponseWriter
	r *http.Request
}

type handler struct {
	runner     streampool.Runner[exchange]
	maxWait    time.Duration
	regulation streampool.RegulationOption
	onError    func(w http.ResponseWriter, r *http.Request, err error)
}

// ServeHTTP implements [http.Handler].
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ran, err := h.runner.TrySubmit(r.Context(), time.Now().Add(h.maxWait), exchange{w, r})
	if !ran {
		// Also if the context ended meanwhile: that can be a time limit, and not the client.
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		h.onError(w, r, err)
	}
}

// breakOff is the default of [OnError].
func breakOff(_ http.ResponseWriter, r *http.Request, err error) {
	if !onlyCancelled(err, context.Cause(r.Context())) {
		logf := log.Printf
		if srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok && srv.ErrorLog != nil {
			logf = srv.ErrorLog.Printf
		}
		logf("streamhttp: %s %q from %s: %v", r.Method, r.URL.Path, r.RemoteAddr, err)
	}
	panic(http.ErrAbortHandler)
}

// onlyCancelled reports whether all errors in err are cause, which is nil if the request was
// not cancelled.
func onlyCancelled(err, cause error) bool {
	if cause == nil {
		return false
	}
	for err != nil {
		if joined, ok := err.(interface{ Unwrap() []error }); ok { //nolint:errorlint // this level only
			return !slices.ContainsFunc(joined.Unwrap(), func(e error) bool { return !onlyCancelled(e, cause) })
		}
		if err == cause { //nolint:errorlint // this level only
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}
