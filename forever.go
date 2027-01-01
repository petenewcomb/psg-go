// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool

import (
	"time"

	"github.com/petenewcomb/streampool/internal/cerr"
	"github.com/petenewcomb/streampool/internal/timerp"
	"github.com/petenewcomb/streampool/internal/workq"
)

// Forever is the deadline that never passes. TrySubmit, TrySubmitErr,
// TrySubmitResult and TryStart with Forever do what Submit, SubmitErr,
// SubmitResult and Start do.
//
// A Try method is the plain method with a limit on how long it waits:
//
//   - It returns true if the work was admitted: it has its permits, and it
//     will run.
//   - It looks at the deadline only when the work cannot go on without
//     waiting. If the deadline has passed by then, it returns (false, nil),
//     and the work is dropped. So a deadline that is zero, in the past, or
//     that passes during the call still gets one full attempt.
//   - It waits where the plain method waits, in a body too. A body that waits
//     holds none of its own permits meanwhile, and gets them back before the
//     method returns, which can be after the deadline.
//   - At top level it first runs skim handlers that are ready, as the plain
//     method does. It runs no more of them once the deadline has passed, but
//     at least one.
//
// An error means something else than the deadline: a cancellation, or an
// error of a handler that ran.
var Forever = time.Date(9999, time.January, 1, 0, 0, 0, 0, time.UTC)

// isForever reports whether deadline is [Forever].
func isForever(deadline time.Time) bool {
	return deadline.Equal(Forever)
}

// expired reports whether deadline has passed.
func expired(deadline time.Time) bool {
	return !isForever(deadline) && !time.Now().Before(deadline)
}

// errExpired ends a submit that would have to wait after its deadline. It
// never reaches the user: ExecuteNowOrQueue turns it into "not admitted".
const errExpired = cerr.Error("submit deadline passed")

// deadlineTimer returns a timer for deadline, or nil for [Forever]. The caller
// gives it back with timerp.Put.
func deadlineTimer(deadline time.Time) *time.Timer {
	if isForever(deadline) {
		return nil
	}
	t := timerp.Get()
	timerp.Reset(t, max(0, time.Until(deadline)))
	return t
}

// timerCh returns t's channel, or nil for a nil t.
func timerCh(t *time.Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C
}

// limited is a driver whose dispatch has a deadline.
type limited interface {
	Deadline() (time.Time, bool)
}

// deadlineOf returns the deadline of the dispatch that ex drives, [Forever] if
// it has none.
func deadlineOf(ex workq.Execution) time.Time {
	if l, ok := ex.(limited); ok {
		if d, ok := l.Deadline(); ok {
			return d
		}
	}
	return Forever
}
