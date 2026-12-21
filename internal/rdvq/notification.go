// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

// Notification is the constraint on the wake values a rendezvous carries.
// The rendezvous is transport: it moves values to their owners, including a
// value that lands as its owner withdraws (received late), and settles
// none; what a wake means — identity, conservation, the verdict a forward
// delivers — belongs to the domain that instantiates it. The
// zero value of an implementation is its valueless wake: Forward on it is
// a no-op.
type Notification interface {
	// Forward settles the wake unused, returning it to whatever minted it.
	Forward()
}

// Nudge is the transport's own wake: the valueless "look again" its queues
// and handoffs send on their internal wait channels. It carries nothing
// and settles to nothing.
type Nudge struct{}

// Forward implements [Notification]: a nudge settles to nothing.
func (Nudge) Forward() {}
