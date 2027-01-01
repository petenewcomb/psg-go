// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool"

	"github.com/stretchr/testify/assert"
)

func TestNewLauncherNilTaskPanic(t *testing.T) {
	chk := assert.New(t)

	chk.PanicsWithValue("handler must be non-nil", func() {
		// Nil handler should panic at construction.
		streampool.NewLauncher[struct{}](nil)
	})
}

func TestSkimScatterNilSkimPanic(t *testing.T) {
	chk := assert.New(t)
	chk.PanicsWithValue("handler must be non-nil", func() {
		streampool.NewSkimmer[int](nil)
	})
}

// Nil-sentinel resolution: a Skimmer constructed with nil wave is
// wave-independent. At top level it is bound explicitly via
// op.In(wave), which resolves the target wave for dispatch.
func TestSkimmerNilWaveResolvesFromCtx(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		var got int
		skimmer := streampool.NewFnSkimmer(
			func(_ context.Context, v int, err error) error {
				chk.NoError(err)
				got = v
				return nil
			},
		)
		chk.NoError(skimmer.In(wave).Submit(ctx, 42))
		chk.NoError(wave.Drain(ctx))
		chk.Equal(42, got)
	})
}

// Dispatching a nil-wave Skimmer on a ctx with no wave panics.
func TestSkimmerNilWaveDispatchWithoutCtxWavePanics(t *testing.T) {
	chk := assert.New(t)
	skimmer := streampool.NewFnSkimmer(
		func(_ context.Context, _ int, _ error) error { return nil },
	)
	chk.PanicsWithValue(
		"op constructed with nil wave dispatched without op.In(wave) and outside any wave body",
		func() { _ = skimmer.Submit(context.Background(), 1) },
	)
}

// Same nil-sentinel resolution for Launcher0.
func TestLauncherNilWaveResolvesFromCtx(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		ran := false
		runner := streampool.NewTaskLauncher(func(_ context.Context) error {
			ran = true
			return nil
		})
		chk.NoError(runner.In(wave).Start(ctx))
		chk.NoError(wave.Drain(ctx))
		chk.True(ran)
	})
}

// Nil-wave Skimmer dispatched from inside a task body resolves to
// the dispatching wave via the worker plumbing: taskWork carries
// the dispatching wave and Execute stamps it onto the worker's
// ctxMeta around task.Run.
func TestSkimmerNilWaveResolvesFromTaskBodyCtx(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		var got int
		skimmer := streampool.NewFnSkimmer(
			func(_ context.Context, v int, err error) error {
				chk.NoError(err)
				got = v
				return nil
			},
		)
		runner := streampool.NewTaskLauncher(func(taskCtx context.Context) error {
			return skimmer.Submit(taskCtx, 99)
		})
		chk.NoError(runner.In(wave).Start(ctx))
		chk.NoError(wave.Drain(ctx))
		chk.Equal(99, got)
	})
}

// Nil-wave dispatch from inside a Funnel streampool.Accumulator body. Verifies
// that the ctx reaching Accumulate carries the dispatching wave so
// downstream nil-wave ops resolve.
func TestSkimmerNilWaveResolvesFromAccumulateBodyCtx(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		var got int
		downstream := streampool.NewFnSkimmer(
			func(_ context.Context, v int, err error) error {
				chk.NoError(err)
				got = v
				return nil
			},
		)
		funnel := streampool.NewMultiFunnel(streampool.NewAccumulatorFactory(func() streampool.Accumulator[int] {
			return streampool.FuncAccumulator[int]{
				AccumulateFn: func(accCtx context.Context, v int, _ error) (streampool.FlushPlan, error) {
					return streampool.FlushPlan{}, downstream.Submit(accCtx, v+1)
				},
			}
		})).In(wave)
		chk.NoError(funnel.Submit(ctx, 100))
		chk.NoError(wave.Drain(ctx))
		chk.Equal(101, got)
	})
}

// Thread C: TrySubmit with zero deadline fail-fasts when the
// dispatch path is contended.
func TestTrySubmitZeroDeadlineFailFast(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		// Saturate a limiter so the next TrySubmit can't dispatch
		// immediately.
		limit := streampool.NewSemaphore(1)
		blocking := make(chan struct{})
		released := make(chan struct{})
		runner := streampool.NewTaskLauncher(func(_ context.Context) error {
			close(blocking)
			<-released
			return nil
		}).WithLimits(limit)
		chk.NoError(runner.In(wave).Start(ctx))
		<-blocking // first task is now occupying the limiter permit

		// Zero deadline → fail-fast.
		contender := streampool.NewTaskLauncher(func(_ context.Context) error {
			return nil
		}).WithLimits(limit)
		ok, err := contender.In(wave).TryStart(ctx, time.Time{})
		chk.False(ok, "TryStart with zero deadline should fail-fast when contended")
		chk.NoError(err, "fail-fast should not return an error")

		close(released)
		chk.NoError(wave.Drain(ctx))
	})
}

// Thread C: Submit (non-Try) uses Forever internally; passes
// through the dispatch path as the "block until success" sentinel.
// Contended Submit (via limiter) blocks and then succeeds when the
// limiter is freed — verifies the Forever path through Wave.block.
func TestSubmitBlocksOnContendedLimiter(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		limit := streampool.NewSemaphore(1)
		blocking := make(chan struct{})
		released := make(chan struct{})
		runner := streampool.NewTaskLauncher(func(_ context.Context) error {
			close(blocking)
			<-released
			return nil
		}).WithLimits(limit)
		chk.NoError(runner.In(wave).Start(ctx))
		<-blocking

		contended := false
		contenderRan := make(chan struct{})
		go func() {
			contender := streampool.NewTaskLauncher(func(_ context.Context) error {
				return nil
			}).WithLimits(limit)
			err := contender.In(wave).Start(ctx) // uses Forever internally
			contended = err == nil
			close(contenderRan)
		}()

		time.Sleep(20 * time.Millisecond)
		close(released)
		<-contenderRan
		chk.True(contended, "Submit should block then succeed")

		chk.NoError(wave.Drain(ctx))
	})
}

// NewErrSkimmer convenience constructor + SubmitErr — exercises
// the named-intent err sink shape end-to-end.
func TestNewErrSkimmer(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		wantErr := errors.New("propagate me")
		var got error
		sink := streampool.NewErrSkimmer(func(_ context.Context, err error) error {
			got = err
			return nil
		})
		var _ streampool.ErrSkimmer = sink //nolint:staticcheck // intentional alias type-check
		chk.NoError(sink.In(wave).SubmitErr(ctx, wantErr))
		chk.NoError(wave.Drain(ctx))
		chk.ErrorIs(got, wantErr)
	})
}

// NewTaskLauncher convenience constructor + Start — exercises the
// no-arg launcher shape end-to-end.
func TestNewTaskLauncher(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		ran := false
		runner := streampool.NewTaskLauncher(func(_ context.Context) error {
			ran = true
			return nil
		})
		var _ streampool.TaskLauncher = runner //nolint:staticcheck // intentional alias type-check
		chk.NoError(runner.In(wave).Start(ctx))
		chk.NoError(wave.Drain(ctx))
		chk.True(ran)
	})
}

// NewErrLauncher convenience constructor + SubmitErr — exercises
// the worker-side err handling shape end-to-end.
func TestNewErrLauncher(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		wantErr := errors.New("propagate me")
		var got error
		sink := streampool.NewErrLauncher(func(_ context.Context, err error) error {
			got = err
			return nil
		})
		var _ streampool.ErrLauncher = sink //nolint:staticcheck // intentional alias type-check
		chk.NoError(sink.In(wave).SubmitErr(ctx, wantErr))
		chk.NoError(wave.Drain(ctx))
		chk.ErrorIs(got, wantErr)
	})
}

// Err-only sink via streampool.ErrHandler + SubmitErr(ctx, err) — verifies
// the err-only convenience pair lands cleanly.
func TestSkimmerErrHandlerErrOnlySink(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		wantErr := errors.New("propagate me")
		var got error
		errSink := streampool.NewErrSkimmer(
			func(_ context.Context, err error) error {
				got = err
				return nil
			},
		)
		chk.NoError(errSink.In(wave).SubmitErr(ctx, wantErr))
		chk.NoError(wave.Drain(ctx))
		chk.ErrorIs(got, wantErr)
	})
}

// Launcher's err-only dispatch: streampool.Task adapter + SubmitErr should
// short-circuit (streampool.Task.Handle returns err immediately when non-nil),
// so the task body never runs.
func TestLauncherTaskShortCircuitsOnSubmitErr(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		bodyRan := false
		runner := streampool.NewTaskLauncher(func(_ context.Context) error {
			bodyRan = true
			return nil
		})
		chk.NoError(runner.In(wave).SubmitErr(ctx, errors.New("propagated")))
		// Drain should surface the propagated err.
		err := wave.Drain(ctx)
		chk.Error(err)
		chk.False(bodyRan, "streampool.Task body must not run when err is non-nil")
	})
}

// Nil-wave dispatch from inside a Skimmer handler body. Verifies
// that the ctx reaching the handler still carries the wave so
// downstream nil-wave ops resolve.
func TestSkimmerNilWaveResolvesFromSkimBodyCtx(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		var got int
		downstream := streampool.NewFnSkimmer(
			func(_ context.Context, v int, err error) error {
				chk.NoError(err)
				got = v
				return nil
			},
		)
		upstream := streampool.NewFnSkimmer(
			func(skimCtx context.Context, v int, _ error) error {
				return downstream.Submit(skimCtx, v*2)
			},
		)
		chk.NoError(upstream.In(wave).Submit(ctx, 21))
		chk.NoError(wave.Drain(ctx))
		chk.Equal(42, got)
	})
}

func TestLauncherStartFromTask(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		skimmer := streampool.NewFnSkimmer(
			func(ctx context.Context, result int, err error) error {
				chk.NoError(err)
				return nil
			},
		)
		var innerRan atomic.Bool
		innerRunner := streampool.NewTaskLauncher(func(ctx context.Context) error {
			innerRan.Store(true)
			return nil
		})
		outerRunner := streampool.NewTaskLauncher(func(ctx context.Context) error {
			// Task-to-task scatter into the ambient wave: dispatches inner, which runs
			// after this body returns and frees any shared permit.
			if err := innerRunner.Start(ctx); err != nil {
				return err
			}
			return skimmer.Submit(ctx, 0)
		})
		chk.NoError(outerRunner.In(wave).Start(ctx))
		chk.NoError(wave.Drain(ctx))
		chk.True(innerRan.Load(), "the task-to-task-scattered inner task must run")
	})
}

func TestTaskCanStartTaskInSubJob(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		parentWave := streampool.NewWave(ctx)

		// Variable to track execution flow
		subJobTaskRan := false

		skimmer := streampool.NewFnSkimmer(
			func(ctx context.Context, result bool, err error) error {
				chk.NoError(err)
				chk.True(result)
				return nil
			},
		)
		outerRunner := streampool.NewTaskLauncher(func(ctx context.Context) error {
			// Open a scope inside the task and create a sub-wave in it
			err := streampool.Run(ctx, func(ctx context.Context) error {
				subWave := streampool.NewWave(ctx)

				// This should succeed - dispatching a task to the sub-wave's scope
				subSkimmer := streampool.NewFnSkimmer(
					func(ctx context.Context, result bool, err error) error {
						chk.NoError(err)
						chk.True(result)
						return nil
					},
				)
				subRunner := streampool.NewTaskLauncher(func(ctx context.Context) error {
					subJobTaskRan = true
					return subSkimmer.Submit(ctx, true)
				})
				chk.NoError(subRunner.In(subWave).Start(ctx))

				// Skim all results in the sub-wave
				return subWave.Drain(ctx)
			})
			chk.NoError(err)

			return skimmer.Submit(ctx, true)
		})

		chk.NoError(outerRunner.In(parentWave).Start(ctx))
		chk.NoError(parentWave.Drain(ctx))

		// Verify the sub-wave task executed successfully
		chk.True(subJobTaskRan, "The task in the sub-wave should have run")
	})
}

func TestTaskStartsTaskOnAmbientWave(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		parentWave := streampool.NewWave(ctx)

		skimmer := streampool.NewFnSkimmer(
			func(ctx context.Context, result bool, err error) error {
				chk.NoError(err)
				chk.True(result)
				return nil
			},
		)
		var innerRan atomic.Bool
		innerRunner := streampool.NewTaskLauncher(func(ctx context.Context) error {
			innerRan.Store(true)
			return nil
		})
		outerRunner := streampool.NewTaskLauncher(func(ctx context.Context) error {
			// The inner runner has no bound wave, so it resolves the ambient wave
			// (parentWave, the wave this body runs in) — task-to-task scatter, now allowed.
			if err := innerRunner.Start(ctx); err != nil {
				return err
			}
			return skimmer.Submit(ctx, true)
		})

		chk.NoError(outerRunner.In(parentWave).Start(ctx))
		chk.NoError(parentWave.Drain(ctx))
		chk.True(innerRan.Load(), "the task-to-task-scattered inner task must run")
	})
}

func TestTaskCannotSkim(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		wave := streampool.NewWave(ctx)

		skimmer := streampool.NewFnSkimmer(
			func(ctx context.Context, result bool, err error) error {
				chk.NoError(err)
				chk.True(result)
				return nil
			},
		)
		runner := streampool.NewTaskLauncher(func(ctx context.Context) error {
			chk.PanicsWithValue(errTrySkimFromTask, func() {
				_, _ = streampool.TrySkim(ctx)
			})
			return skimmer.Submit(ctx, true)
		})

		chk.NoError(runner.In(wave).Start(ctx))
		chk.NoError(wave.Drain(ctx))
	})
}

func TestTaskCannotSkimParentJob(t *testing.T) {
	chk := assert.New(t)
	inScope(t, context.Background(), func(ctx context.Context) {
		parentWave := streampool.NewWave(ctx)

		skimmer := streampool.NewFnSkimmer(
			func(ctx context.Context, result bool, err error) error {
				chk.NoError(err)
				chk.True(result)
				return nil
			},
		)
		outerRunner := streampool.NewTaskLauncher(func(ctx context.Context) error {
			err := streampool.Run(ctx, func(ctx context.Context) error {
				subWave := streampool.NewWave(ctx)

				subSkimmer := streampool.NewFnSkimmer(
					func(ctx context.Context, result bool, err error) error {
						chk.NoError(err)
						chk.True(result)
						return nil
					},
				)
				subRunner := streampool.NewTaskLauncher(func(ctx context.Context) error {
					// A body of the inner scope may not pump any scope, the
					// outer one included.
					chk.PanicsWithValue(errTrySkimFromTask, func() {
						_, _ = streampool.TrySkim(ctx)
					})
					return subSkimmer.Submit(ctx, true)
				})
				chk.NoError(subRunner.In(subWave).Start(ctx))
				return subWave.Drain(ctx)
			})
			chk.NoError(err)
			return skimmer.Submit(ctx, true)
		})

		chk.NoError(outerRunner.In(parentWave).Start(ctx))
		chk.NoError(parentWave.Drain(ctx))
	})
}

// errTrySkimFromTask is check 1's panic for a pump from a task body.
const errTrySkimFromTask = "streampool: TrySkim called from a task context; " +
	"only a scope's top level may pump it (use Run)"
