// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

import "sync/atomic"

// Stats is TEMPORARY census instrumentation (WORKING_NOTES 2026-09-01): it
// counts the unreserved-domain capacity-event walks the sweep census
// attributes valueless wakes to. Measurement only; removable with the
// selectivity/hints decision.
var Stats struct {
	OutboxFreedWalks atomic.Int64
}
