// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package rdvq

// WakeSource is the party a forwarded wake returns to: the resource pool
// whose delivery minted the notification. ForwardWake re-runs the source's
// own evaluation — the source knows from its queues what else might need
// waking, so a wake that dies unused resumes the evaluation rather than
// hunting for another taker. ForwardWake takes the source's lock and must
// not be called with it held; it must be safe to call spuriously (a
// source's evaluation is idempotent at rest, so a late or duplicate
// forward is a no-op).
type WakeSource interface {
	ForwardWake()
}

// Notification is the value-struct wake handed to a consumer: a value type
// cannot be forgotten-and-leaked the way a bare signal can, so conservation
// is total by construction. The consumer that takes a wake owns it and
// settles it by outcome, exactly one of two ways:
//
//   - used it productively — the attempt the wake announced ran and
//     converted. Zero the value where it was stored; there is no explicit
//     consume call (a value receiver could not record one, so it would
//     enforce nothing).
//   - could not use it — [Notification.Forward] returns the wake to its
//     source, which resumes its evaluation.
//
// The zero value is the "no wake" sentinel and also the valueless wake:
// signals that announce durable state their taker re-derives (a work-supply
// nudge, a rendezvous ready signal, a broadcast) carry no source, and their
// Forward is a no-op. A source-carrying wake that misses delivery entirely
// (reported unlanded to the caller) dies with the report: the reporting
// source still holds its lock and its evaluation is live, so nothing is
// owed.
type Notification struct {
	src WakeSource
}

// NewNotification mints a wake owned by src: if the wake dies unused, its
// Forward resumes src's evaluation.
func NewNotification(src WakeSource) Notification {
	return Notification{src: src}
}

// Conserved reports whether the wake carries a source owed a settle — false
// for the zero value and for valueless wakes, whose Forward is a no-op.
func (n Notification) Conserved() bool {
	return n.src != nil
}

// From reports whether n was minted by src: a conserved wake names its
// source, and the party that owns the source can recognize its own wake.
func (n Notification) From(src WakeSource) bool {
	return n.src != nil && n.src == src
}

// Forward returns a wake the consumer could not use to its source, which
// resumes its evaluation. A no-op on the zero value, so consumers may
// forward unconditionally on their could-not-use paths. Must not be called
// with the source's lock held.
func (n Notification) Forward() {
	if n.src != nil {
		n.src.ForwardWake()
	}
}
