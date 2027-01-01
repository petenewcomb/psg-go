// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streamhttp_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/petenewcomb/streampool/streamhttp"
)

// A route that asks two services at the same time, and answers when both have replied.
func ExampleHandler() {
	ask := func(_ context.Context, service string) (int, error) { return len(service), nil }

	total := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		sum := 0
		add := streampool.NewFnSkimmer(func(_ context.Context, n int, err error) error {
			sum += n // one result at a time: no lock needed
			return err
		})
		call := streampool.NewFnLauncher(func(ctx context.Context, service string, _ error) error {
			n, err := ask(ctx, service)
			return add.SubmitResult(ctx, n, err)
		})
		err := errors.Join(
			call.Submit(ctx, "stock"),
			call.Submit(ctx, "price"),
			streampool.Drain(ctx), // waits for both, and returns their errors
		)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_, _ = fmt.Fprintln(w, "total", sum)
	})

	mux := http.NewServeMux()
	mux.Handle("GET /total", streamhttp.Handler(total, time.Second))

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/total", http.NoBody))
	fmt.Print(w.Code, " ", w.Body)

	// Output:
	// 200 total 10
}
