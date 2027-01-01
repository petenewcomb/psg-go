// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package sim

// A SelfTime wait can end late: its goroutine waits for a processor, or for a
// netpoll or timer check. The pacer is meant to keep that overshoot bounded
// (docs/plan/intrinsic-resources.md), so the sim records each wait's
// overshoot and fails a run whose largest overshoot is over its profile's
// bound. A profile is one processor or more, with or without the race
// detector, and with or without a clear of the detector's memory during the
// wait: their maximums differ by an order of magnitude.

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/petenewcomb/streampool/internal/trace"
)

// lateLog is the overshoot from which a wait is logged to the trace.
const lateLog = 5 * time.Millisecond

// The bounds come from the largest overshoots on daneel (88 processors, 11 sim
// processes at once, 2026-12-23).
//
// Without the race detector (90 sequences): 21 ms with more than one processor.
// A garbage collection alone can hold a sleep for about 20 ms: an idle mark
// worker does not look at the timers of its processor, so it runs until it is
// preempted, a slice of 10 ms after the monitor thread first sees it, and the
// monitor sleeps for up to 10 ms between looks. With one processor: 40 ms for a
// sleep, in a collection too, and 26 ms for a kernel wait.
//
// With the race detector (the same 50 sequences twice), without a clear: 85 ms,
// and 101 ms with one processor. A clear takes longer the more memory the process
// has used, 243 ms at most, so raceClearBound only catches a wait that hardly
// ends. It also holds where clears are not known.
const (
	npBound            = 30 * time.Millisecond
	oneProcBound       = 60 * time.Millisecond
	oneProcKernelBound = 40 * time.Millisecond
	raceBound          = 100 * time.Millisecond
	raceOneProcBound   = 150 * time.Millisecond
	raceClearBound     = 2 * time.Second
)

func overshootBound(kind SelfTimeKind, oneProc, cleared bool) time.Duration {
	switch {
	case raceEnabled && (cleared || !raceClearsKnown):
		return raceClearBound
	case raceEnabled && oneProc:
		return raceOneProcBound
	case raceEnabled:
		return raceBound
	case oneProc && kind == SelfTimeKernel:
		return oneProcKernelBound
	case oneProc:
		return oneProcBound
	}
	return npBound
}

type selfTimeStat struct {
	n, want, got, maxOver atomic.Int64
}

// selfTimeStats is indexed by kind, by whether the wait saw one processor
// (GOMAXPROCS was 1 when it started or when it ended), and by whether the race
// detector cleared its memory during the wait.
var selfTimeStats [SelfTimeSleep + 1][2][2]selfTimeStat

func recordSelfTime(ctx context.Context, kind SelfTimeKind, oneProc, cleared bool, want, got time.Duration) {
	p, c := 0, 0
	if oneProc {
		p = 1
	}
	if cleared {
		c = 1
	}
	s := &selfTimeStats[kind][p][c]
	s.n.Add(1)
	s.want.Add(int64(want))
	s.got.Add(int64(got))
	over := int64(got - want)
	if got-want >= lateLog {
		trace.Logf(ctx, "sim.selftime", "LATE kind=%v oneProc=%v cleared=%v want=%v got=%v over=%v",
			kind, oneProc, cleared, want, got, got-want)
	}
	for {
		m := s.maxOver.Load()
		if over <= m || s.maxOver.CompareAndSwap(m, over) {
			return
		}
	}
}

// TakeSelfTimeReport returns the waits recorded since the last call and
// clears them, with an error naming each profile whose largest overshoot is
// over its bound. Each entry names its profile: the kind, "1p" or "np" for one
// processor or more, "race" when the race detector is built in, and "clear"
// when the detector cleared its memory during the wait. The
// records are process-wide: with plans running at once, a run's report also
// holds the waits of the plans beside it.
func TakeSelfTimeReport() (string, error) {
	var b strings.Builder
	var errs []string
	race := ""
	if raceEnabled {
		race = "/race"
	}
	for k := range selfTimeStats {
		for p, procs := range [2]string{"np", "1p"} {
			for c, clear := range [2]string{"", "/clear"} {
				s := &selfTimeStats[k][p][c]
				n := s.n.Swap(0)
				want, got, maxOver := s.want.Swap(0), s.got.Swap(0), time.Duration(s.maxOver.Swap(0))
				if n == 0 {
					continue
				}
				name := fmt.Sprintf("%v/%s%s%s", SelfTimeKind(k), procs, race, clear)
				fmt.Fprintf(&b, " %s: n=%d want=%v got=%v meanOver=%v maxOver=%v",
					name, n, time.Duration(want), time.Duration(got), time.Duration((got-want)/n), maxOver)
				if bound := overshootBound(SelfTimeKind(k), p == 1, c == 1); maxOver > bound {
					errs = append(errs, fmt.Sprintf("%s overshoot %v > bound %v", name, maxOver, bound))
				}
			}
		}
	}
	if errs != nil {
		return b.String(), fmt.Errorf("self-time overshoot: %s", strings.Join(errs, "; "))
	}
	return b.String(), nil
}
