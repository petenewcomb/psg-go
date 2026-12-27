# Accumulates run on the submitter

Status: agreed, not built (`TODO.md`, A1).

Status when written: direction agreed with PN 2026-12-27. Not built. Open: limits (with the permits of
listed values; settled the same day, rule 4), the idle instances' structure, and the wave's counts for each processor.

## The concept

A launcher adds concurrency. A funnel and a skimmer bring it back together. So a funnel runs each
`Accumulate` on the goroutine that submits the value, before the submit returns, and a user who
wants slow accumulates to run beside the submitter puts a launcher in front.

This replaces the opt-in inline funnel of 2026-11-25/26 (branch `inline-funnel`), which kept the
hand-off to an executor as a second path.

## Rules

1. **An accumulate waits as its submitter could** (PN 2026-12-27). On a goroutine that pumps, at the
   top level or in a skim handler, its skim values go on the queue at once. Submitted from a task,
   it waits as a body does.
2. **A value that comes back to a running accumulate waits in its list** (PN 2026-12-27, in place of a
   panic agreed earlier that day). A submit to a funnel, under a context that belongs to an accumulate
   of the same funnel or to an accumulate or handler nested in it, puts the value in that accumulate's
   list and returns. When the accumulate ends, its submit runs the listed values one after the other
   on the same instance, in the order of their submits, and values that they add too. Then the outer
   submit returns.

   - The instance stays with the submit until the list is empty, so no later value gets in between,
     and a funnel with one instance keeps one.
   - No accumulate is entered while it runs, and accumulates nest no deeper than the number of
     different funnels in the chain.
   - Each value captures its own context at its submit, as a launch does, not that of the outer
     submit.
   - The context decides, not the goroutine: a goroutine that `Accumulate` starts and waits for may
     submit under its context, also at the same time as others, so the list takes concurrent adds.
     Use of the context after its body ended falls under the standing rule for body contexts.
   - The list has no bound, one submit may run many accumulates, and a context that the accumulate
     cancels on its way out cancels its values. The user can see these and design around them (PN).
     Plain recursion would make the submitter do the same work: the list is a kind of tail call.

3. **A flush that an accumulate makes due runs next, on the same goroutine** (PN 2026-12-27). When
   `Accumulate` returns a deadline that has passed, its submit runs `Flush` at once, before it runs
   listed values and before it returns. The listed values that are left go to another instance. A user
   who wants a slow flush off the submitter launches a task or submits to a skimmer from `Flush`. A
   flush that comes due later, or when the wave closes, has no submitter and runs on the executor.

   `Flush` keeps its signature (PN 2026-12-27). A parameter that says where it runs would give each
   slow accumulator two paths, to save one launch for each batch; if a need shows up, the context can
   carry it later. Calling `Flush` from schedulers and pumps was rejected: a `Flush` that waits could
   wait for work of its own scheduler, a timer may find no pump, and the sweep of a closing wave runs
   no user code. The doc of `Flush` gets this text with the build:

   > Flush may run on the goroutine of the submit that filled the batch, and that submit waits for
   > it. If it does I/O, launch a task with the batch, or accept that the submitter waits.

4. **A funnel has no limits** (PN 2026-12-27). `WithLimits`, `WithFlushLimits` and the other limit
   methods of `Funnel` go; limits belong to launchers and skimmers. This withdraws the funnel half of
   `gated-drain-side-ops.md`, whose premise was that an accumulate is a body of its own.

   - An accumulate is part of its submitter's execution, so a limited launcher in front bounds it.
   - One instance is what `NewFunnel` gives (`funnel-instances.md`). A limit of 1 does not: a permit is
     lent out while the accumulate waits, and a second instance can appear.
   - A user who wants to bound flushes launches them from `Flush` through a limited launcher.
   - Lost, and accepted: a batch no longer grows while its scheduled flush waits for a permit. An
     accumulator can get a part of it back with a try at that launcher when the batch is full.

## Why a cycle of accumulates is pointless

Claim: a submit from `Accumulate` to a funnel never adds parallelism, so a plain function call in
its place is never worse in work or in span.

Describe a run as a graph. Its vertices are pieces of code that run without a pause, weighted by
their time, and an edge says that one must end before another starts. *Work* is the sum of all
weights and *span* is the heaviest path.

1. A submit to a launcher is a fork: the task and the rest of the submitter have no edge between
   them, so they may run at the same time.
2. A submit to a funnel is not a fork. The accumulate starts after the submit is called, and the
   submitter goes on only after the accumulate ends. So the accumulate lies on the path of its
   submitter, between the code before the submit and the code after it.
3. Put a direct call in place of the submit. The user's vertices and the edges among them stay. The
   framework's vertices on that path go, and so do the edges that a wait for permits or for an
   instance adds from other goroutines. Taking away weight and edges cannot raise the work or the
   span.
4. The same step applies to each submit of a chain or a cycle of accumulates, so by induction the
   whole recursion can run as plain calls with no more work and no more span.

The result stays a permitted one. Without the cycle, a funnel may already split its values over its
instances in any way, and a direct call is the split in which the inner value goes to the instance
that is running.

For A to A the user can write that call. For A to B to A it is not a change of one line: an instance of
B serves many callers, so the value must carry the reference to the instance of A, and the call
enters that instance in the middle of its `Accumulate`. The claim holds all the same, since it does
not depend on the instance that takes the inner value.

What the claim does not say:

- It bounds work and span, not the time of each single run: a scheduler can by chance do worse with
  less work.
- It needs the concept above, that the accumulate runs on the submitter. With the hand-off to an executor, step
  2 is false, and a recursive funnel does add parallelism.
- It is about parallelism only. For a chain of different funnels, the submit still does what a call
  does not: it picks an instance, applies limits, and sets up the flush.

Step 2 is the only step about our code, so it is the one to test: every accumulate starts and ends
inside its own submit, on the same goroutine. The simulation can check it for each value.
