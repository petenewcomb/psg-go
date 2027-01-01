// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

//go:build unix

package streampool_test

import (
	"context"
	"syscall"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// Goroutines that wait use no CPU: a drain, and a submit at a full limiter, at
// top level and in a body, plain and with a deadline.
func TestWaits_UseNoCPU(t *testing.T) {
	const d = 200 * time.Millisecond
	for name, submit := range map[string]func(ctx context.Context, w streampool.Launcher[struct{}]) error{
		"drain": func(ctx context.Context, w streampool.Launcher[struct{}]) error {
			return streampool.Run(ctx, func(ctx context.Context) error {
				if err := streampool.NewTaskLauncher(w.Start).Start(ctx); err != nil {
					return err
				}
				return streampool.Drain(ctx)
			})
		},
		"plain": func(ctx context.Context, w streampool.Launcher[struct{}]) error { return w.Start(ctx) },
		"try": func(ctx context.Context, w streampool.Launcher[struct{}]) error {
			_, err := w.TryStart(ctx, time.Now().Add(time.Hour))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := streampool.NewSemaphore(1)
			release := holdLimiter(t, l)
			ended := make(chan error, 2)
			w := streampool.NewTaskLauncher(func(context.Context) error { return nil }).WithLimits(l)
			top := func(ctx context.Context) error { return submit(ctx, w) }
			go func() { ended <- streampool.Run(context.Background(), top) }()
			go func() { ended <- streampool.Run(context.Background(), streampool.NewTaskLauncher(top).Start) }()
			time.Sleep(d / 10)
			before := cpuTime(t)
			time.Sleep(d)
			require.Less(t, cpuTime(t)-before, d/2)
			require.Empty(t, ended, "nothing waited")
			release()
			require.NoError(t, <-ended)
			require.NoError(t, <-ended)
		})
	}
}

// cpuTime is the CPU time that the process has used.
func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	var u syscall.Rusage
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &u))
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}
