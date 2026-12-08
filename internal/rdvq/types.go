// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

// ProcessValueFunc is called to process a value retrieved from a queue.
type ProcessValueFunc[T any] = func(value T)

// Recipient receives the notification that takes its listener registration
// ([Waiters.Listen]), on the notifying goroutine.
type Recipient[T any] interface {
	Receive(value T)
}

// Registration identifies one listener registration, for its owner to
// withdraw ([Waiters.Withdraw]). It is a value: it names the registration's
// inbox and the generation it was registered at, so it stays safe to use
// after the registration was taken and its inbox reused. The zero value
// names no registration.
type Registration[T any] struct {
	ib  *inbox[T]
	gen uint64
}
