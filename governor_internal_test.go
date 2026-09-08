// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petenewcomb/streampool/internal/permits"
	"github.com/petenewcomb/streampool/internal/rdvq"
	"github.com/petenewcomb/streampool/internal/workq"
	"github.com/stretchr/testify/require"
)

// gateFiller is a work item accepted onto a wave's queue to build backlog. It
// models a gated skim handler: while its gate is closed it returns unstarted
// and, under a controller, plants the queue's relay in the gate's listener
// set — so a yield cannot clear it, and opening the gate re-drives the queue
// the way a real resource does.
type gateFiller struct {
	workq.WorkItem
	open      *atomic.Bool
	listeners *rdvq.Listeners
	ran       *atomic.Int32
}

func (w *gateFiller) Execute(_ context.Context, ex workq.Execution[permits.Wake]) error {
	if !w.open.Load() {
		if l := ex.Listener(); l != nil {
			l.AddTo(w.listeners)
			if !w.open.Load() {
				return nil
			}
		} else {
			return nil
		}
	}
	ex.Starting()
	w.ran.Add(1)
	return nil
}

func (w *gateFiller) Free() {}

// gatedBacklog is n fillers accepted onto a wave's queue with their gate
// closed: with n at or above governorThreshold the wave's gate is closed and
// nothing can skim it down until Open.
type gatedBacklog struct {
	open      atomic.Bool
	listeners rdvq.Listeners
	ran       atomic.Int32
}

func closeGate(wv *waveImpl, n int) *gatedBacklog {
	b := &gatedBacklog{}
	b.listeners.Init()
	for range n {
		w := &gateFiller{open: &b.open, listeners: &b.listeners, ran: &b.ran}
		w.Init(workq.NewGroupID())
		wv.workQueue.Accept(w)
	}
	return b
}

// Open lets the fillers run and fires the relays a controller planted, as a
// resource does when it frees.
func (b *gatedBacklog) Open() {
	b.open.Store(true)
	b.listeners.NotifyAll()
}

// A closed gate refuses a top-level try of every op — launcher, funnel, and
// direct skimmer alike — at the dispatch seam, and admits them again once the
// backlog is skimmed down. The skimmer's try is the unambiguous oracle: its
// post never refuses for any other reason. A launcher's or funnel's try can
// also fail for want of a parked executor, so their closed-gate refusals are
// counted at the gate, and their open-gate probes are blocking submits.
func TestGovernor_GatesEveryTopLevelTry(t *testing.T) {
	chk := require.New(t)
	ctx := context.Background()
	w := NewWave()
	wv := waveImplOf(w)
	defer func() { chk.NoError(w.CloseAndSkimAll(ctx)) }()

	launcher := NewTaskLauncher(func(context.Context) error { return nil }).In(w)
	skimmer := NewFnSkimmer(func(context.Context, int, error) error { return nil }).In(w)
	funnel := NewFnFunnel(w, func() Accumulator[int] {
		return &FuncAccumulator[int]{
			AccumulateFn: func(context.Context, int, error) (time.Time, error) { return time.Time{}, nil },
		}
	})

	backlog := closeGate(wv, governorThreshold)
	deadline := time.Now().Add(time.Second)
	refusals := workq.Census.PostponeGovernor.Load()
	ok, err := launcher.TrySubmit(ctx, deadline, struct{}{})
	chk.NoError(err)
	chk.False(ok, "launcher try must report cannot while the gate is closed")
	ok, err = skimmer.TrySubmit(ctx, deadline, 1)
	chk.NoError(err)
	chk.False(ok, "direct skimmer try must report cannot while the gate is closed")
	ok, err = funnel.TrySubmit(ctx, deadline, 1)
	chk.NoError(err)
	chk.False(ok, "funnel try must report cannot while the gate is closed")
	chk.Equal(refusals+3, workq.Census.PostponeGovernor.Load(), "each try was refused at the gate")

	// Open the fillers' gate and skim the backlog down: the wave's gate
	// opens and every op is admitted.
	backlog.Open()
	chk.NoError(w.TrySkimAll(ctx))
	chk.Equal(int32(governorThreshold), backlog.ran.Load())
	ok, err = skimmer.TrySubmit(ctx, deadline, 2)
	chk.NoError(err)
	chk.True(ok, "the gate is open once the backlog is skimmed")
	chk.NoError(launcher.Submit(ctx, struct{}{}))
	chk.NoError(funnel.Submit(ctx, 2))
	chk.Equal(refusals+3, workq.Census.PostponeGovernor.Load(), "no further refusal")
}

// A blocking top-level submit at a closed gate is not merely held: it parks
// in block-and-help and skims the backlog down itself, until the backlog is
// below the threshold, then proceeds.
func TestGovernor_BlockedSubmitHelpsSkimTheBacklog(t *testing.T) {
	chk := require.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	w := NewWave()
	wv := waveImplOf(w)
	defer func() { chk.NoError(w.CloseAndSkimAll(context.Background())) }()

	backlog := closeGate(wv, 2*governorThreshold)

	// The submitter parks at the closed gate in block-and-help. Opening the
	// fillers' gate re-drives the wave's queue through the relays the
	// submitter's own sweep planted; the submitter, the only pump this wave
	// has, skims the backlog down and is then admitted.
	launcher := NewTaskLauncher(func(context.Context) error { return nil }).In(w)
	submitted := make(chan error, 1)
	go func() { submitted <- launcher.Submit(ctx, struct{}{}) }()
	select {
	case err := <-submitted:
		t.Fatalf("submit returned %v with the gate closed", err)
	case <-time.After(50 * time.Millisecond):
	}
	backlog.Open()
	select {
	case err := <-submitted:
		chk.NoError(err)
	case <-ctx.Done():
		t.Fatal("submit never returned after the backlog opened")
	}
	chk.Equal(int32(governorThreshold+1), backlog.ran.Load(),
		"the blocked submitter must skim the backlog below the threshold itself before it is admitted")
}
