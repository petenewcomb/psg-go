// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streamhttp_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/petenewcomb/streampool/streamhttp"
	"github.com/stretchr/testify/require"
)

const long = time.Minute

var errLate = errors.New("late")

// syncBuffer is a log that the server and the test use at the same time.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func serve(t *testing.T, h http.Handler) (url string, errorLog *syncBuffer) {
	t.Helper()
	errorLog = &syncBuffer{}
	s := httptest.NewUnstartedServer(h)
	s.Config.ErrorLog = log.New(errorLog, "", 0)
	s.Start()
	t.Cleanup(s.Close)
	return s.URL, errorLog
}

func get(t *testing.T, url string) (status int, body string, err error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func TestHandler_CollectsErrors(t *testing.T) {
	url, errorLog := serve(t, streamhttp.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		task := streampool.NewTaskLauncher(func(context.Context) error { return errLate })
		err := errors.Join(task.Start(r.Context()), streampool.Drain(r.Context()))
		if errors.Is(err, errLate) {
			http.Error(w, "the task failed", http.StatusBadGateway)
			return
		}
	}), long))
	status, body, err := get(t, url)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadGateway, status)
	require.Equal(t, "the task failed\n", body)
	require.Empty(t, errorLog.String())
}

// failLate is a handler that answers, and does not collect the error of its task.
func failLate(w http.ResponseWriter, r *http.Request) {
	_, _ = io.WriteString(w, "fine")
	_ = streampool.NewTaskLauncher(func(context.Context) error { return errLate }).Start(r.Context())
}

func TestHandler_BreaksOffTheResponse(t *testing.T) {
	url, errorLog := serve(t, streamhttp.Handler(http.HandlerFunc(failLate), long))
	_, _, err := get(t, url+"/path")
	require.Error(t, err)
	require.Contains(t, errorLog.String(), `GET "/path"`)
	require.Contains(t, errorLog.String(), "late")
}

func TestHandler_BreaksOffAStartedResponse(t *testing.T) {
	url, _ := serve(t, streamhttp.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "part")
		_ = http.NewResponseController(w).Flush()
		failLate(w, r)
	}), long))
	status, _, err := get(t, url)
	require.Equal(t, http.StatusOK, status)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
}

func TestOnError(t *testing.T) {
	errs := make(chan error, 1)
	url, errorLog := serve(t, streamhttp.Handler(http.HandlerFunc(failLate), long,
		streamhttp.OnError(func(_ http.ResponseWriter, _ *http.Request, err error) { errs <- err })))
	status, body, err := get(t, url)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "fine", body)
	require.ErrorIs(t, <-errs, errLate)
	require.Empty(t, errorLog.String())
}

// The client leaves while the handler runs. That is not logged.
func TestHandler_ClientLeaves(t *testing.T) {
	running, ended := make(chan struct{}), make(chan struct{})
	h := streamhttp.Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_ = streampool.NewTaskLauncher(func(ctx context.Context) error {
			close(running)
			<-ctx.Done()
			return context.Cause(ctx)
		}).Start(r.Context())
	}), long)
	url, errorLog := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(ended)
		h.ServeHTTP(w, r)
	}))
	ctx, leave := context.WithCancel(t.Context())
	go func() { <-running; leave() }()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, context.Canceled)
	<-ended
	require.Empty(t, errorLog.String())
}

func TestHandler_Overload(t *testing.T) {
	const requests, most = 12, 5
	limit := streampool.NewSemaphore(1)
	release := make(chan struct{})
	end := sync.OnceFunc(func() { close(release) })
	var inside atomic.Int32
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inside.Add(1)
		task := streampool.NewTaskLauncher(func(context.Context) error { <-release; return nil }).WithLimits(limit)
		if err := errors.Join(task.Start(r.Context()), streampool.Drain(r.Context())); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux := http.NewServeMux()
	regulator := streamhttp.RegulatedBy(streampool.NewRegulator())
	mux.Handle("/slow", streamhttp.Handler(slow, 20*time.Millisecond, regulator))
	mux.Handle("/fast", streamhttp.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "fast")
	}), long))
	url, _ := serve(t, mux)
	t.Cleanup(end) // before the server's, which waits for the requests

	// A few go in. The others find that those wait.
	statuses := make(chan int, requests)
	for range requests {
		go func() {
			status, _, err := get(t, url+"/slow")
			if err != nil {
				t.Error(err)
			}
			statuses <- status
		}()
		time.Sleep(10 * time.Millisecond)
	}
	for range requests - most {
		require.Equal(t, http.StatusServiceUnavailable, <-statuses)
	}
	status, body, err := get(t, url+"/fast")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "fast", body)

	// A time limit from outside that passes during the wait is no success either.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	w := httptest.NewRecorder()
	streamhttp.Handler(slow, long, regulator).ServeHTTP(w,
		httptest.NewRequestWithContext(ctx, http.MethodGet, "/", http.NoBody))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)

	end()
	ok := 0
	for range most {
		if <-statuses == http.StatusOK {
			ok++
		}
	}
	require.Equal(t, int(inside.Load()), ok)
	w = httptest.NewRecorder() // with time to wait for a busy processor
	streamhttp.Handler(slow, long, regulator).ServeHTTP(w,
		httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
	require.Equal(t, http.StatusOK, w.Code)
}

// The line that calls Handler is the identity of its requests: a middleware can call it for each
// request. RegulatedBy keeps the routes of one line apart.
func TestHandler_Identity(t *testing.T) {
	const requests, most = 12, 5
	ownRegulators := map[string]streamhttp.Option{
		"/slow": streamhttp.RegulatedBy(streampool.NewRegulator()),
		"/fast": streamhttp.RegulatedBy(streampool.NewRegulator()),
	}
	for name, test := range map[string]struct {
		middleware func(path string, next http.Handler) http.Handler
		fastWaits  bool
	}{
		"one line": {func(_ string, next http.Handler) http.Handler {
			return streamhttp.Handler(next, 50*time.Millisecond)
		}, true},
		"RegulatedBy": {func(path string, next http.Handler) http.Handler {
			return streamhttp.Handler(next, 50*time.Millisecond, ownRegulators[path])
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			limit := streampool.NewSemaphore(1)
			release := make(chan struct{})
			var inside atomic.Int32
			slow := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				inside.Add(1)
				_ = streampool.NewTaskLauncher(func(context.Context) error { <-release; return nil }).
					WithLimits(limit).Start(r.Context())
			})
			ask := func(path string, next http.Handler) int {
				w := httptest.NewRecorder()
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
				test.middleware(path, next).ServeHTTP(w, r)
				return w.Code
			}
			var all sync.WaitGroup
			for range requests {
				all.Go(func() { ask("/slow", slow) })
				time.Sleep(20 * time.Millisecond)
			}
			require.LessOrEqual(t, inside.Load(), int32(most))
			fast := func() bool {
				return ask("/fast", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})) == http.StatusOK
			}
			if test.fastWaits {
				require.False(t, fast())
			} else {
				require.Eventually(t, fast, long, time.Millisecond) // not at once if the processors are busy
			}
			close(release)
			all.Wait()
		})
	}
}

func TestHandler_PanicsPass(t *testing.T) {
	h := streamhttp.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}), long)
	require.PanicsWithValue(t, http.ErrAbortHandler, func() {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
	})
}

func TestHandler_BadArguments(t *testing.T) {
	require.Panics(t, func() { streamhttp.Handler(nil, 0) })
	require.Panics(t, func() { streamhttp.OnError(nil) })
	require.Panics(t, func() { streamhttp.RegulatedBy(nil) })
}
