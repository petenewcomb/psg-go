# Context extent and the context pool

Status: built (2026-12-23).

> **DECIDED with PN 2026-12-21 to 12-23.** Replaces the pooling parts of
> [`body-context-pool.md`](body-context-pool.md) and
> [`meta-context-migration.md`](meta-context-migration.md). What those records say about
> waves without a context and about the lookup of metadata stays valid.

## Concepts

- **Extent.** The time during which a context from the framework is valid: the call of
  the body or handler that received it, the call of the function given to `WithPool` or
  `WithFlow`, or the time from `PinFlow` to `UnpinFlow`. The term is from Common Lisp
  (CLtL2 chapter 3): a scope is a region of text, an extent is an interval of time. It is
  not "lifetime", because the pooled object lives on after its extent, and not "scope",
  which already names a pool's and a flow's (PN 2026-12-21).
- **A framework context is valid only in its extent.** That was the contract before this
  design, and it is what lets the framework use the same object again.
  `PinFlow` is the paid way to keep a context for longer
  ([`context-pinning-and-origin-access.md`](context-pinning-and-origin-access.md),
  2026-07-10).
- **Cancellation belongs to the user's context.** A wave has no context, and a user who
  wants to cancel a pool gives `WithPool` a context that they can cancel (2026-12-21).
- **No allocation in the steady state,** except where the user's code allocates too
  (PN 2026-12-19, refined 12-21).

## Problem

The pool of 2026-06-21 kept a list of child contexts for each parent *object*, and each
child stayed under that parent. An entry went away when its parent was cancelled. A parent
that is never cancelled therefore kept its entry for good, and each body that submitted
work was a new parent.

## Design

**One pool, any parent.** `internal/ctxpool` has a context type of its own. A child gets
its parent at each borrow, so one process-wide pool serves all parents.

- A child under another child holds only an atomic pointer to the topmost child, which
  holds the user's context under a mutex. `Done` takes no mutex, and `Err` takes one only
  after a cancellation. A user value or the deadline takes it at each lookup.
- An idle child acts as cancelled, with the cause `ErrExtentEnded`. It never panics: the
  timer of a forgotten `WithTimeout` calls it from a goroutine that the runtime starts, and
  a panic there ends the process and names no body.

**Free lists for contexts whose `Done` was called.** For a parent that it does not
recognize, the `context` package starts a goroutine that calls `Done` and, later, `Err`. It
can do that after the extent, also for user code that cancels all that it derives. If the
child has another borrower by then, `Err` can be nil after the channel closed, and the
package panics. So a child whose `Done` user code called belongs to that channel:

- While it is idle it shows the channel, and it is lent again only under the same one.
- When the channel closes, its idle children go to the garbage collector.
- When a child leaves the shared pool in this way, a new one takes its place at once.
  Without it, a processor whose part of the `sync.Pool` is empty searches the parts of all
  the others.

This is the main idea of the 2026-06-21 pool again, with the `Done` channel as the key in
place of the parent object, and only for the children that need it.

**A cancel context of the pool's own, made at the first use.** User code gets the user's
own `Done` channel where it can, so that the `context` package registers what derives from
it directly with the user's context. Two contexts get a cancel context of ours instead,
made when user code first calls `Done` or derives a context:

- The context of each `WithPool`. It is cancelled when `WithPool` returns, so goroutines
  that were left behind wake.
- A context directly under a user's `Done` channel that the `context` package does not know.

**A channel for each party that waits.** A `select` locks the channel of each of its cases,
so one `Done` channel in the selects of many goroutines is a lock that they share. The
framework waits on channels of its own, and `internal/canceltree` passes a cancellation
down to them. A party joins the tree only when it is about to park.

**No waiting after a panic.** A panic or `runtime.Goexit` that unwinds `WithPool` cancels
the pool's context with the cause `ErrTerminated` and frees the work that has not started.
It does not wait for running bodies: a body can wait for an event that comes only after the
unwind, such as the end of the HTTP request whose handler is unwinding. An abnormal end of
a body does not cancel its pool (PN 2026-12-22).

## Use after the extent

The results are undefined for the code that does it.

- Mostly the context acts as cancelled, with the cause `ErrExtentEnded`.
- If user code called its `Done`, it can still look valid.
- If another body has borrowed it, it acts as that body's context. Work submitted with it
  then runs in that body's pool. That pool waits for the work and gets its errors.

The last case cannot be detected without giving up the reuse: both callers hold the same
object. Two measures limit the harm (PN 2026-12-23):

- A submit takes a reference on the source context's metadata before it counts any work. If
  the extent has ended, it returns `ErrExtentEnded`. Without this, a late submit could count
  work and then fail, and its pool never ended.
- **With the race detector, a freed context is never lent again.** A late submit then always
  gets `ErrExtentEnded`, so tests find the mistake. `-sim.reuse` turns the reuse on again
  for our own simulation.

## Rejected

| Alternative | Reason |
|---|---|
| A panic on late use | See the timer above. |
| Copying the user's context into each child | The copy takes the parent's mutex at each borrow, and all submits of a pool share it: p99 dispatch 1,082 µs against 598. |
| The user's context and its channel in an immutable pair | One allocation at each borrow directly under a user's context. |
| A cancel context at every level | All bodies register with the same parent: p99 0.6 → 487 ms when bodies call `Done` under a derived context. |
| No cancel context at all | Goroutines left behind by a pool would wait until the user's own cancellation, perhaps for good. |
| Recognizing the `context` package's call | Wrappers can nest without limit, so the search of the stack has no bound. |
| No reuse after user code calls `Done` | One allocation for each body that selects on its context. |
| Handing a submit's reference on to the body | Measured: no gain. |
| No reference during a submit | One of 240 runs of the late-submit test crashed. |

## Accepted costs

Measured with 88 processors, short sleeps as bodies, balanced load.

| Cost | Against |
|---|---|
| `WithPool` allocates 4 times if its code uses the cancellation, else not at all | `3d09ebd` |
| A pool in each body, whose inner body calls `Done`: 4.2 → 5.2 allocations for each task | `a4c924b` |
| The reference at each submit: about 2% of the throughput of a flat pool (three campaigns: −5.0, −3.9 and −0.2%) | `158e42a` |
| A cancellable wait in every pool, also under `Background`: −9.5% throughput of unlimited skim | `ba1e5ec` |

- p99 dispatch of unlimited skim has two regimes, about 2.4 and 4.8 ms. Several of these
  changes moved it from one to the other. The cause is not known.
- A user's `Done` channel that never closes keeps its entries in `ctxpool` and `canceltree`
  for good. The `context` package already documents such a context as a leak (accepted by PN
  2026-12-23).
- Two parts depend on a detail of the `context` package: the key of its own lookup.
  `ctxpool` reads that key from the package at start, and panics if it finds none.
