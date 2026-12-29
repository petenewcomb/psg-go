// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

// Package rdvq provides lock-free rendezvous primitives: a value or a
// notification is handed directly to a waiting receiver, and a party with
// nothing to receive parks under a register-then-recheck protocol so that
// nothing delivered between its last check and its park is missed.
//
// # Primary Types
//
//	Handoff[T]   - Rendezvous with a backlog: a blocking push waits until a
//	               receiver takes the value directly; a non-blocking push
//	               rests in the backlog the next receiver drains (the
//	               scheduler→executor hand-off); LIFO consumer selection for
//	               scale-to-zero
//	Waiters[N]   - Parked goroutines waiting for a notification; FIFO wake
//	               order for fairness, Notify wakes one, NotifyAll every one
//	ShardedWaiters[N]
//	             - Waiters in several lists, for a set many goroutines use at
//	               the same time; FIFO wake order in each list only
//	Listener[N]  - A reusable relay a queue arms as a demand's attendant
//	Notification - The constraint on the values a rendezvous carries: Forward
//	               settles a value its receiver could not use
//
// All of them share one inbox tier (inboxOnlyQueue): a receiver borrows a
// pooled, generation-stamped inbox, registers it, re-checks its condition, and
// then blocks on the inbox's channel; a sender delivers straight into a
// registered inbox. The only buffer is the Handoff's backlog, and it is
// unbounded: the rendezvous never refuses and never admits; where admission
// must be limited, the owner gates it, not the transport.
//
// # Thread Safety and Ownership
//
// All operations are safe for concurrent use without external
// synchronization. Each primitive owns and pools its inboxes, so callers hold
// no per-goroutine handles. A received [Notification] is the receiver's to
// settle — used, or forwarded — and an inbox abandoned mid-park is drained by
// whoever finds it (docs/rdvq-inbox-reclamation.md).
package rdvq
