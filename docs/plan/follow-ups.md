# Where a follow-up runs, and what it can submit to

Status: built

Agreed by PN, 2026-12-30. Points marked (PN) are PN's own rulings of that day.

## Principle

**A follow-up belongs to the place where it was registered** (PN).

- In a scope, it means "when everything for this item is finished, do this as part of the scope's work". It runs as work of a scope, and what it submits goes to the scope of its registration.
- Outside any scope, it means "when everything for this item is finished, finish something of the caller's": end a trace span, release a buffer, record a duration. The flow goes around the scope. It has nothing to submit.

The one thing that the end of the flow still decides is which wave waits for the follow-up itself, so that the `Drain` of the wave where the last work ran covers it.

## Why

A follow-up runs when the last carrier of its flow ends. Today that decides three things that its author cannot know:

- **The goroutine.** At the end of a task it is a worker. At the end of a `WithFlow` and in `UnpinFlow` it is the caller's, which can be the pump of the scope.
- **Whether it pumps.** A follow-up in `UnpinFlow` has no wave, so a submit with `In` is a top-level one. It ran another task's skim handler on a plain goroutine (test of 12-30).
- **The wave of a submit without `In`.** It is that of the last carrier, or there is none and the submit panics.

## Rules

1. **A follow-up runs on a worker if there is a scope to wait for it, and inline only if there is none** (PN, as "registered in a pool: worker; outside: inline").

   | The flow ends | Runs | Waits for it, and has its error |
   |---|---|---|
   | with a task, a handler or a flush | on a worker | the wave of that work, as today |
   | at the end of a `WithFlow` in a scope | on a worker | the wave of the `WithFlow` |
   | in `UnpinFlow` or the cancel of a hold, the scope of the registration runs | on a worker | the default wave of that scope |
   | otherwise | inline | the caller |

2. **It can run in place where the goroutine is known to be a worker** (PN): at the end of a `WithFlow` in a task or a flush. Not in an accumulate, whose goroutine can be the pump and whose instance would wait.
   The error goes to the wave all the same.
3. **A submit without `In` goes to the default wave of the scope where the follow-up was registered** (PN), not to that of the last carrier. The last carrier's wave still waits for the follow-up itself, so that
   `Drain` covers it, but not for what it submits. See "`In(w)` in a follow-up".
4. **If the scope of the registration has ended, or the follow-up runs outside it,** such a submit returns `ErrWaveDone`.
5. **A follow-up that was registered outside any scope cannot submit**, with or without `In`: it panics, and the message says to register it with the scope's context. It can open a scope of its own. This amends 10-22,
   which allowed `In` with a wave that is not closed. The case that it ends: a plain goroutine feeds a scope with `WithFlow(base, ...)` and its follow-up uses a captured wave. That goroutine uses `WithFlow(scopeCtx, ...)`.
6. **`InDefaultWave(ctx)`**, a method of each op beside `In`: a copy bound to the default wave of ctx's scope. It panics without a scope. In a follow-up it is the wave of rule 3. There is still no handle for the default
   wave (10-22), so nobody can close or drain it.

Waiting follow-ups are not limited (PN): the pacer orders their starts, and each open flow has at most its own. In a measurement of 10,000 flows that ended one after the other, 10,000 that wait had a goroutine each, and those
that compute for 100 us ran 11 at a time (laptop, 8 processors).

## `In(w)` in a follow-up

Found in the build; option 1 of two (PN, 12-30). If the `WithFlow` at the scope's top level is the last to end, its follow-up runs beside the code after it. If that is `w.Drain`, a submit with `In(w)` can come too late: 2,000 of
2,000 were refused when the `WithFlow` lasted 50 us or more. If a task of `w` is the last to end, `w` waits for the follow-up and the submit works. So:

- A follow-up submits without `In`, and the scope waits for that. `In(w)` is for a wave that is known to stay open.
- If `w` has to wait for it, `w` is pinned (`Wave.Pin`, 12-31). To put the `WithFlow` in a task of `w`, as first advised, is enough only if the flow also ends in `w`.
- A submit that comes too late returns `ErrWaveDone`. It never panics: the submit has a reference on the wave's state before it looks further, so it is in time or refused.

Not taken: to name a wave at the registration, which would keep it open until the flow ends. It adds an option for one case, where `Wave.Pin` serves others too, such as a callback from outside.

## Submits to a closed wave

PN, 2026-12-31: "submit after close should be fine, it's submit after done that should be an error". This replaces CLOSED MEANS NO TOP-LEVEL ADDS of 10-22, whose panic made the outcome of a late submit a matter of timing: a panic
while the wave was closed, `ErrWaveDone` once it was done. A closed wave is done when no work and no pin is left in it. Each submit that is not work of the wave itself takes a reference on the wave's state first, so it is in
time or refused.

## How

- An instance of a follow-up has a weak reference on the default wave of the scope of its registration: one atomic read, no allocation, and it keeps nothing alive. For an option of `Partition` it is the scope of the instance.
- The meta of a follow-up, and that of a `WithFlow` in it, has that reference. `resolveWave` takes it in place of the ambient wave.
- For an end in `UnpinFlow`, `TryIncrementReference` on the default wave decides whether the scope still runs.
- **A nested submit into a closed default wave is allowed** (since 12-31, any submit into any closed wave). Follow-ups often run while the scope ends, when that wave is closed, and today a submit from another wave panics. It is safe because each wave has a reference on the default
  wave until its own Done. Tested with a prototype: 1,500 scopes with the race detector, also while the default wave was flushing; no work was lost.

## Known limits

- A tag with a follow-up of its own that is infused in two scopes: if a funnel joins the flows, the follow-up has the scope of the flow that ends last.
- After `WithFlow` returns in a scope, a follow-up may still have to run. Only a drain makes sure.
- A follow-up that a user's call ends at the scope's top level costs a hand-off to a worker: about 3 us in place of 0.8 us
  (laptop, back to back). In a task and outside a scope it costs what it did, within 10%. No more allocations.
- A pin or a hold of a context is outside any scope, so a follow-up registered with one is too.

## Tests

The place and the wave for each row of the table; `UnpinFlow` on a plain goroutine, in a task, in a handler, and while the scope ends; no handler runs on the goroutine of an `UnpinFlow`; order of nested follow-ups; errors
to the drain; a slow follow-up of a value does not hold up a resequencer. Then the whole simulation gate, since it changes who waits for whom.

Result (12-30/31, daneel, against ce481ec): simulations 30/30 without and 140/140 with the race detector, control 30/30 and 80/80; one processor
100/100 each; stress 340/340. In the simulation no follow-up submits; `followup_scope_test.go` covers that.
