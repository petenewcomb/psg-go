# The gate at the entry of `Run`

Status: built (12-31), except for classes and shedding. What is marked *proposed* or *open* waits for PN's review.

`streampool.Run(ctx, fn)` was `WithPool` until 12-31, and what it creates is a *scope*. A prototype exists on a
scratch copy of worktree `after`; its code and data are in `.claude/evidence-2026-12-27-entry/`. Dates in parentheses are PN's rulings.

## The concept

**New work waits outside while older work inside waits** (12-27). Today the framework holds back submits, but nothing holds back
`Run`. A server that opens a scope for each request lets in every request, and they pile up inside: 2,900 at a limiter
in overload, where about 30 are enough to keep it busy.

**The time from the call of `Run` to the start of `fn` is then the sign of saturation** (12-27). It is the time spent waiting for
older work. A server can shed load by it before clients time out.

**"Older" follows from nesting.** Calls of `Run` nest perfectly. A sibling scope that is already open came in before this call, and
so did everything inside it, at any depth. What waits further up the caller's own goroutine is never inside a sibling, so a
call cannot wait for itself. So priority counts "only among siblings at a level" (12-27). The first prototype waited for all work
inside, and hung in 8 of 8 simulations.

## The surface

```go
func Run(ctx context.Context, fn func(ctx context.Context) error, opts ...RegulationOption) error
func TryRun(ctx context.Context, deadline time.Time, fn func(ctx context.Context) error, opts ...RegulationOption) (bool, error)

func NewRunner[T any](handler Handler[T], opts ...RegulationOption) Runner[T]
func NewFnRunner[T any](handle func(ctx context.Context, value T, err error) error, opts ...RegulationOption) Runner[T]
func NewTaskRunner(task func(ctx context.Context) error, opts ...RegulationOption) TaskRunner            // Runner[struct{}]
func NewErrRunner(handle func(ctx context.Context, err error) error, opts ...RegulationOption) ErrRunner // Runner[struct{}]

func (r Runner[T]) Submit(ctx context.Context, value T) error
func (r Runner[T]) SubmitErr(ctx context.Context, err error) error
func (r Runner[T]) SubmitResult(ctx context.Context, value T, err error) error
func (r Runner[T]) Run(ctx context.Context) error // no value, as Launcher.Start
// and TrySubmit, TrySubmitErr, TrySubmitResult and TryRun, with a deadline
```

- `Run` waits for as long as it takes, or until `ctx` ends; then `fn` does not run and the cause is returned.
- `TryRun` is `Run` with a deadline (12-27), as `TrySubmit` is to `Submit`. The deadline covers only the wait. `false` and no error
  means that `fn` did not run because the deadline passed.
- The options are those of a launcher: `RegulatedBy` and `RegulatedAtCaller`. A wrapper that calls `Run` for all routes keeps them apart
  with these.
- **`Runner[T]` is the op of the family that runs its handler on the caller's goroutine** (PN's idea, 12-28), beside the launcher, the skimmer
  and the funnel. It always opens a scope of its own, and takes limiters (12-29; see "The rule", 6). It is sugar over `Run` with
  `RegulatedBy`, and stays because it makes the model coherent and shows how to save the search for the calling place (about 0.35 us on the
  laptop). The other way round, `Run` over a runner, allocates twice for each call: the function escapes through the handler
  interface, also when every step is inlined (Go 1.27.5, `v11/`).
- **A runner has the methods and constructors of a launcher** (PN, 12-28): `Run` and `TryRun` are what `Start` and `TryStart` are there, and so are the methods
  for limits (12-29). No `In`. The values go through `Submit`, `SubmitErr` and `SubmitResult`, the names they have on
  every op (12-28). To be documented: the error of a launcher's `Submit` may come from a skim handler that it pumped, and then its own
  handler has not been invoked. The error of a runner's `Submit` normally comes from its own handler, or from other work in the scope that it
  opened; if `ctx` ended while it waited, the handler did not run. The boolean of the `Try` forms says for both whether the submit went through.
- **Allocations** are those of any op: a handler built for each call allocates, one built once and given values does not. `Run` with a function
  literal is the exception that does not allocate either.
- `fn` stays a plain function: it is called only before `Run` returns, and must not escape (12-28, `DEVELOPMENT.md`).

**A call that the work inside is waiting for** can hang if its context comes from outside: a detached context in a
body, or a request to the program's own server. The framework cannot see that dependency. It is user error (12-27: "recursive
services are rare", and it is "an obvious deadlock vs. a silent performance killer"). To be documented at `Run`:

> Run waits while the process is saturated. Do not call it with a context from outside if work already running waits for the
> result, for example through a request to your own server. If you cannot avoid that, use TryRun.

## The rule

One rule for every call, nested or not (12-27).

**1. What a call waits for.** Either of these closes the gate:

- *A submit held back inside a sibling scope*, at a bottleneck that this place has met. Each place in the code that calls `Run`
  learns the bottlenecks its scopes have waited at, and waits only for those (12-27). One count for all of them
  made every request as slow as the most loaded limiter.
- *The netpoll gate* of the pacer, which closes when the processors are never idle. All calls share it: they share the processors.

**2. The key is the calling place**, as for launchers (12-28). "Better defined and one rule to learn rather than two." The same
function called from two places can learn different bottlenecks; at worst they learn the same.

**3. The order is that of arrival within a class** (12-28; classes: next section). With no classes given, all calls are in one, and the order is
that of arrival, as in the prototype: one line for each place, and one for all at the netpoll gate, behind every submit that waits there. The sign
of saturation needs it: if a newcomer of the same class can slip in, the shortest wait says nothing. The prototype has no order between
the lines of two places.

**4. How calls get in.** One out, one in:

- a `Run` that returns lets in the next call of its line;
- while the gate is open, more get in, one after the other;
- while it is closed, every second hand over is skipped (12-27), so that the number inside shrinks.

**5. Permits.** A body that waits in `Run` lends its permits, as at any other wait (it follows from the ruling of 12-28, `pot-at-park.md`; so in the prototype).

**6. Limiters** (12-29). A `Runner` takes limiters, and its handler runs under their permits. Without one, a server that
only wraps its handlers in `TryRun` and calls its database directly in `fn` has no protection there: nothing waits inside for the gate to learn,
and the processors are idle. A permit covers all of `fn`, or, with a `Run` around the query alone, only the query; the outer call then learns from
the waits of the inner one.

- *Nesting:* a permit that the caller holds covers the inner call too, so the same limiter in both does not deadlock. The principle is older: a body has
  its permits whenever its goroutine runs user code (12-28, `pot-at-park.md`), and work inside may use what its parent holds ("inheritance",
  `docs/permit-core.md`, a design since replaced).
- *An inner call that needs more than the caller holds* (12-29), a larger weight of the same limiter or a permit of another one: it lends the caller's permits
  and then waits for everything together, the caller's and its own, in one joint acquisition, as a launcher with several limiters does. If it kept the caller's
  permits while it waits, two calls that hold and want the reverse could deadlock.
- Only a `Runner` takes limits, with the methods that a launcher has (12-31, in place of an option for `Run` and `TryRun`). So there
  is one way to set limits, and a weight function of the wrong type does not compile.

Two consequences to know. A skim handler that opens a scope holds up its pump while it waits. And a scope whose `fn` goes on
submitting new work, such as an accept loop, passes this gate once: the gates at its submits stay necessary.

## A correction: what a "bottleneck" is

In our talk I said that a place learns *limiters*. It learns what Regulators learn: the backlog of a Regulator, which by default is one
place that builds a launcher. Two launchers built at two places and using the same limiter are two bottlenecks. A call that has met only
one of them does not wait for the other. No test covers that case.

## `Run` has a Regulator

Agreed (12-28). It has the key, the learning and the forgetting already. Today the body of `Run` has none (`regulatorOf` returns nil at
the top level), because `Run` never waited; the prototype keeps a list of its own beside the Regulators, which goes.

- **Every `Run` around a waiting submit learns the bottleneck** (12-28), not only the Regulator of the body that submits. Hop by hop, a `Run` that
  starts only a task or two might never be held back itself, and so never learn.
- **The launcher of a body that opens the scope learns it too**, as for any submit of the body, and so does that of a body that waits at the entry.
  Without that, bodies pile up at the entry: 4,600 of 5,000 in a test, against about 10 (12-31).
- **Forgetting:** a Regulator drops a bottleneck that it finds open (11-30) and learns it again at the next wait. For `Run` this
  means that a few calls too many get in each time. Not measured; the prototype never forgets.

## Classes: which new work goes first

Agreed (12-28), not built and not in the prototype. A class has two properties with separate jobs:

- **Share: how much it is entitled to.** The shares of all classes together are the whole machine. One set for all ranks.
- **Rank: how soon it gets it.** It counts only while the class is within its share (PN: first "unless it has exceeded its share").

The rule: among the waiting classes that have not exceeded their share, the highest rank goes first; within a class, by arrival. What a class leaves unused goes
to the others in proportion to their shares. So no class starves another, and no ceiling is needed. Old work is outside of
this and goes first, nested calls of `Run` included. How long a call is worth waiting for is its deadline (12-28), not a third property.

Rejected: rank alone (a flood takes the whole machine); share alone (how soon and how much are tied together, and "first" can only be written as
a very large number).

**A share is a share of admissions, and can be changed while the program runs** (12-28). The core does no cost accounting. An operator, or a helper on a
timer, sees from outside what a call of each class costs, for example from the processor time of the process and the number of calls, and converts: 70% and 30% of the
processors, with calls that cost 1 and 10, are 70 to 3 admissions. *Proposed:* a setter, as `SetMaxConcurrency` is for a semaphore, and not a callback: the
gate would call that at each choice, on whatever goroutine makes room.

Open: how a call names its class (an option on `Run` and on `NewRunner`); the order between places that wait for the same bottleneck. Saturation is taken for
each class.

## Saturation is the server's matter

The core gets no API for it (12-28). A server takes the time before the call and at the top of the handler; nothing about it is known only to the
core. `streamhttp` does it for its users.

`streamhttp.Handler` (01-01) is the wrapper for a route: a scope for each request, the line that calls `Handler` as the identity, and a status 503 after a maximum
wait, which the caller must choose. The measured effect is in `docs/decisions/streamhttp.md`. What is left is to send clients to another server. For the rule:

- measured: saturated if the *shortest* wait in 100 ms is over 5 ms, taken for each route: over all requests, one overloaded route shows in only
  14% of the intervals;
- not settled: few requests in an interval, and whether it wants two intervals in a row;
- not tried: shedding itself, by `Connection: close`, which `net/http` turns into a GOAWAY for HTTP/2. The test needs a client that moves to
  another server or backs off.

## Open

1. **Work that a skim handler leaves resting at a gate** is not counted, only goroutines that wait. Should it hold back siblings?
2. **Without a netpoll gate** (Windows, where it is designed but not built) plain compute has no gate and no sign of saturation.

## What rests on the old premise

Until now "from outside" meant a submit at the top level of a scope. With the gate, new work also enters at `Run`. To check when building:

| Today | With the gate |
|---|---|
| a submit at the top level waits behind parked bodies (`after`) | stays, for scopes that go on taking in work |
| the body of `Run` has no Regulator | gets one |
| `doc.go` and the README say nothing about waiting in `Run` | the text above |
| the `streamhttp` trial gives requests the context of the serve task | its requests are siblings and wait properly; whether to simplify it is a separate question |

## What was measured

daneel, medians, 3 to 7 rounds; the server on 8 processors, with real HTTP. "Gate" is the rule above except where noted.

| Load | No gate | Gate |
|---|---|---|
| limiter at 120%: most requests inside | 2,945 | 27 |
| limiter at 120%: served/s | 2,792 | 2,794 |
| compute in tasks at 120%: p99 | 3.6 s | 1.2 s |
| compute in tasks at 120%: served/s | 11,161 | 11,632 |
| plain compute at 120%: served/s | 13,970 | 13,639 |
| plain compute at 80%: p99 | 2.2 ms | 2.2 ms |
| two limiters, one at 120%, a place for each: median of the requests on the other | 5.6 ms | 5.6 ms |
| the same with one place for both | 5.6 ms | 445 ms |
| 100 us at a limiter, 22 processors, from outside: time per call | 11.7 us | 8.9 us |
| 1 ms at a limiter, 22 processors, from outside: time per call | 73.4 us | 75.2 us |
| nested scope that launches one empty task, 1 / 8 / 22 processors | | +16 / +10 / +11% |
| 100 us of compute in a task, from outside: speed on 8 / 22 / 44 processors, against one | 8.0 / 21.6 / 41.9 | 7.8 / 21.3 / 40.5 |
| 1 ms of compute in a task: the same | 8.0 / 21.8 / 43.4 | 8.0 / 21.9 / 43.5 |

- **Sign of saturation** (5 ms, one count): 97-98% of the intervals at 120%, none at 80% and in bursts.
- **Two launchers on one limiter**, a place for each: they share it evenly, with 17 to 21 calls inside against 78.
- **Forgetting:** a place that no longer uses a busy limiter stops waiting for it, mostly within 0.2 s and at the latest after 1.4 s, and
  its calls take 0.1 ms longer until then.
- **Many places** (1 to 1,000, 100 us at a limiter): 7 to 18% faster than without the gate, but 27% slower for 100 places that each have a
  limiter with one permit. There every second call waits once more, at the entry, and the waits inside stay as they were, since each
  limiter has only four callers. All processors are busy with the framework, as the bodies only sleep.
- **Simulation** (against the same runs without the gate): 352 of 352 pass, half of them without the gate, one plan at a time and with twice as many
  programs as fit. With three plans at once 15 of 132 runs have late waits, and 17 of 132 without the gate.
- **Cost:** a third to two thirds of what the small nested scope pays is for finding the calling place, 0.5 to 1.2 us of processor time
  (prototype).
- **Recovery** from 120% to 80%: from 4 s after the drop the median is as without a gate; p99 for plain compute is 10 ms against 4 (prototype).

## Tried and rejected

| Tried | Why not |
|---|---|
| wait for all work inside | hangs on the caller's own submit |
| nested calls skip the gate | requests that share an outer scope get no gate, and nothing shows it |
| priority by depth | depth says nothing about age between two trees |
| let one in after a second without progress | lets in work unasked; `TryRun` leaves it to the caller |
| only `TryRun` waits | who does not ask gets no protection, and nothing shows it |
| one call on its way in at a time | no faster than one wake, 22 us; half the throughput at short holds |
| a fixed number at once | four was good on one machine; nothing says what it should be |
| a submit that stops waiting lets one call in | does nothing at short holds, lets in nearly all where calls start many tasks |
| each woken call lets in two | slower |
| hand over without skipping | the processors never go idle, and requests wait before their handler, where no gate sees them |
| the function passed to `Run` as the key | saves at most 1.2 us, needs `unsafe`, and Go does not guarantee it |
