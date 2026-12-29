// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package bench

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
)

// BenchmarkPump runs bodies that each fan out to eight tasks in a pool of their own
// and pump the results, all under one limiter. A body has its permit while it
// runs a handler and lends it while it waits, so with a small limit the pumps and
// the tasks compete for the same permits. An op is one body.
func BenchmarkPump(b *testing.B) {
	const fan = 8
	procs := runtime.GOMAXPROCS(0)
	for _, limit := range []int{1, 4, procs, 4 * procs} {
		for _, work := range []time.Duration{0, 100 * time.Microsecond} {
			b.Run(fmt.Sprintf("limit=%d/work=%v", limit, work), func(b *testing.B) {
				b.ReportAllocs()
				lim := streampool.NewSemaphore(limit)
				use := func() {
					if work > 0 {
						time.Sleep(work)
					}
				}
				body := streampool.NewTaskLauncher(func(ctx context.Context) error {
					return streampool.WithPool(ctx, func(ctx context.Context) error {
						results := streampool.NewFnSkimmer(func(context.Context, int, error) error { return nil })
						task := streampool.NewFnLauncher(func(ctx context.Context, i int, _ error) error {
							use()
							return results.Submit(ctx, i)
						}).WithLimits(lim)
						for i := range fan {
							if err := task.Submit(ctx, i); err != nil {
								return err
							}
						}
						return streampool.Drain(ctx)
					})
				}).WithLimits(lim)
				err := streampool.WithPool(b.Context(), func(ctx context.Context) error {
					for b.Loop() {
						if err := body.Start(ctx); err != nil {
							return err
						}
					}
					return streampool.Drain(ctx)
				})
				if err != nil {
					b.Fatal(err)
				}
			})
		}
	}
}
