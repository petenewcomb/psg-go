// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"
	"github.com/stretchr/testify/require"
)

// gatedSkimFixture builds the shape every gated-skimmer pin starts from: a task
// and a skimmer sharing one limiter at a ceiling the two cannot share. The task
// submits one result to the skimmer (a nested submit, so the item lands on the
// wave's queue), reports that it holds the permit, and blocks until released.
// The handler records whether it ran before the release.
// gatedSkimBinder binds the fixture's skimmer and task to the limiter under test.
type gatedSkimBinder = func(streampool.Skimmer[int], streampool.TaskLauncher) (
	streampool.Skimmer[int], streampool.TaskLauncher,
)

type gatedSkimFixture struct {
	wave     streampool.Wave
	task     streampool.TaskLauncher
	holding  chan struct{}
	release  chan struct{}
	released atomic.Bool
	ranEarly atomic.Int32
	handled  atomic.Int32
}

func newGatedSkimFixture(ctx context.Context, bind gatedSkimBinder) *gatedSkimFixture {
	f := &gatedSkimFixture{
		wave:    streampool.NewWave(ctx),
		holding: make(chan struct{}),
		release: make(chan struct{}),
	}
	sk := streampool.NewFnSkimmer(func(context.Context, int, error) error {
		if !f.released.Load() {
			f.ranEarly.Add(1)
		}
		f.handled.Add(1)
		return nil
	})
	task := streampool.NewTaskLauncher(func(ctx context.Context) error {
		if err := sk.Submit(ctx, 1); err != nil {
			return err
		}
		close(f.holding)
		<-f.release
		return nil
	})
	sk, task = bind(sk, task)
	f.task = task.In(f.wave)
	return f
}

// bindPlainCapOne binds both ops to one plain ceiling-1 limiter.
var bindPlainCapOne gatedSkimBinder = func(sk streampool.Skimmer[int], task streampool.TaskLauncher) (
	streampool.Skimmer[int], streampool.TaskLauncher,
) {
	lim := streampool.NewSemaphore(1)
	return sk.WithLimits(lim), task.WithLimits(lim)
}

func (f *gatedSkimFixture) letGo() {
	f.released.Store(true)
	close(f.release)
}

// TestGatedSkimmer_HandlerWaitsForPermit proves a skim handler behind a limiter
// waits for its permit: while the task holds the shared limiter, the drain pumps
// the item, misses the gate, and parks; the handler runs only after the task
// releases. Plain and weighted bindings share one shape.
func TestGatedSkimmer_HandlerWaitsForPermit(t *testing.T) {
	cases := map[string]gatedSkimBinder{
		"plain": bindPlainCapOne,
		"weighted": func(sk streampool.Skimmer[int], task streampool.TaskLauncher) (
			streampool.Skimmer[int], streampool.TaskLauncher,
		) {
			wl := streampool.NewWeightedSemaphore(3)
			return sk.WithWeightLimits(streampool.NewWeightLimiter(wl, func(int) int { return 2 })),
				task.WithWeightLimits(streampool.NewWeightLimiter(wl, func(struct{}) int { return 2 }))
		},
	}
	for name, bind := range cases {
		t.Run(name, func(t *testing.T) {
			chk := require.New(t)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			inPool(t, ctx, func(ctx context.Context) {
				f := newGatedSkimFixture(ctx, bind)

				chk.NoError(f.task.Start(ctx))
				<-f.holding // the task holds the limiter with the skim item queued behind it

				done := make(chan error, 1)
				go func() { done <- f.wave.Drain(ctx) }()
				time.Sleep(50 * time.Millisecond) // the drain has pumped the item and parked on its gate
				f.letGo()
				chk.NoError(<-done)

				chk.Zero(f.ranEarly.Load(), "the handler must not run while the task holds the limiter")
				chk.Equal(int32(1), f.handled.Load())
			})
		})
	}
}

// TestGatedSkimmer_DispatchWaitsForGatedBacklog pins the intake gate on a
// gated skim backlog: a top-level dispatch into a wave whose skim item waits
// at a permit parks until that item claims, and no handler runs early (PN
// 2026-11-29: one rule for anything gated by permits).
func TestGatedSkimmer_DispatchWaitsForGatedBacklog(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inPool(t, ctx, func(ctx context.Context) {
		f := newGatedSkimFixture(ctx, bindPlainCapOne)
		chk.NoError(f.task.Start(ctx))
		<-f.holding

		other := streampool.NewTaskLauncher(func(context.Context) error { return nil }).In(f.wave)
		started := make(chan error, 1)
		go func() { started <- other.Start(ctx) }()
		select {
		case err := <-started:
			chk.NoError(err)
			t.Fatal("a top-level dispatch went past a skim item waiting at a permit")
		case <-time.After(200 * time.Millisecond):
		}
		chk.Zero(f.ranEarly.Load(), "the gated handler must not run while the task holds the limiter")

		f.letGo()
		select {
		case err := <-started:
			chk.NoError(err)
		case <-time.After(5 * time.Second):
			t.Fatal("the dispatch stayed parked after the gated item could claim")
		}
		chk.NoError(f.wave.Drain(ctx))
		chk.Equal(int32(1), f.handled.Load())
	})
}

// TestGatedSkimmer_CompletionWakeRedrivesParkedDrain pins the re-drive: the
// limiter is held by a task in ANOTHER pool, so nothing about the skimmer's own
// wave changes while its drain parks on the gated item. Only the completion
// wake — delivered through the demand's attendant, the wave queue's relay — can
// wake the drain. Without the arm the drain sleeps until the context expires.
func TestGatedSkimmer_CompletionWakeRedrivesParkedDrain(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lim := streampool.NewSemaphore(1)

	holding := make(chan struct{})
	release := make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- streampool.WithPool(ctx, func(ctx context.Context) error {
			return streampool.NewTaskLauncher(func(context.Context) error {
				close(holding)
				<-release
				return nil
			}).WithLimits(lim).Start(ctx)
		})
	}()
	<-holding

	inPool(t, ctx, func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		var handled atomic.Int32
		sk := streampool.NewFnSkimmer(func(context.Context, int, error) error {
			handled.Add(1)
			return nil
		}).WithLimits(lim).In(wave)
		chk.NoError(sk.Submit(ctx, 1)) // top level: the yield pumps past the gated item

		done := make(chan error, 1)
		go func() { done <- wave.Drain(ctx) }()
		time.Sleep(50 * time.Millisecond) // the drain has missed the gate and parked
		close(release)
		chk.NoError(<-done, "the completion wake must re-drive the parked drain")
		chk.Equal(int32(1), handled.Load())
	})
	chk.NoError(<-holderDone)
}

// TestGatedSkimmer_SharedLimiterReachesDone is the liveness smoke test: a launcher and
// the skimmer its tasks feed share a ceiling-1 limiter, so every result waits for
// the task after it to release and every task waits for the handler before it.
// The wave still drains to Done with every result handled.
func TestGatedSkimmer_SharedLimiterReachesDone(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	inPool(t, ctx, func(ctx context.Context) {
		wave := streampool.NewWave(ctx)
		lim := streampool.NewSemaphore(1)
		var handled atomic.Int32
		sk := streampool.NewFnSkimmer(func(context.Context, int, error) error {
			handled.Add(1)
			return nil
		}).WithLimits(lim)
		task := streampool.NewFnLauncher(func(ctx context.Context, v int, _ error) error {
			return sk.Submit(ctx, v)
		}).WithLimits(lim).In(wave)

		const n = 20
		for i := range n {
			chk.NoError(task.Submit(ctx, i))
		}
		chk.NoError(wave.Drain(ctx))
		chk.Equal(int32(n), handled.Load())
	})
}
