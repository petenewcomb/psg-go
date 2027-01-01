# Accumulates run on the submitter

Status: superseded by `funnel.md`.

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
   list and returns. When the accumulate ends, its submit runs these values one after the other
   on the same instance, in the order of their submits, and values that they add too. Then the outer
   submit returns.

   - The instance stays with the submit until the list is empty, so no later value gets in between,
     and a funnel with one instance keeps one. Values of other chains in the list: rule 6.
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

3. **`Flush` is called only at a deadline or when the wave closes, and never on the submitter** (PN
   2026-12-27, in place of a flush right after the accumulate that made it due, agreed earlier that
   day). `Accumulate` runs on the submitter, `Flush` in the flush task of its wave (rule 5). An accumulator that wants to
   finish a batch on the submitter sends it from `Accumulate`, for example by calling its own `Flush`.

   `Accumulate` returns what happens to its instance next, in place of a time (the names are proposed):

   | Returned | Meaning |
   |---|---|
   | the zero value | no change |
   | `FlushAt(t)` | flush at `t`; if `t` has passed, as soon as its turn comes, without waiting for it |
   | `FlushAtClose()` | no deadline: flush when the wave closes |
   | `Discard()` | the instance is finished, and `Flush` is not called |

   So a fast flush is done in `Accumulate`, followed by `Discard()`, and a slow one is started with
   `FlushAt` and a time that has passed. An error does not imply a discard. An accumulator that has
   sent its batch and returns neither `Discard()` nor an empty state sends it again at the close.

   This replaces the `AtWaveClose` value and the zero-return rule of 2026-11-27, and leaves no case for "no flush
   on an unchanged deadline" of the same day.

   After `FlushAt` with a passed time the instance takes more values until its turn comes (rule 5). An
   accumulator with a hard limit on its size sends the batch from `Accumulate` and discards the
   instance.

   Removing `Flush` in favour of launches at a set time was considered and rejected (PN 2026-12-27): the user would have to
   guard the batch against the task, and the task would carry only the tags of the value that scheduled it.

   **Flow tags** (PN 2026-12-27). The context of `Accumulate` shows the flow of the current value only.
   What is submitted from `Accumulate` carries the tags of all values that the instance has taken in,
   and no value of a single item, as submits from `Flush` do. So follow-ups of earlier values wait
   for the batch wherever it is sent from.

4. **A funnel has no limits** (PN 2026-12-27). `WithLimits`, `WithFlushLimits` and the other limit
   methods of `Funnel` go; limits belong to launchers and skimmers. This withdraws the funnel half of
   `gated-drain-side-ops.md`, whose premise was that an accumulate is a body of its own.

   - An accumulate is part of its submitter's execution, so a limited launcher in front bounds it.
   - One instance is what `NewFunnel` gives (`funnel-instances.md`). A limit of 1 does not: a permit is
     lent out while the accumulate waits, and a second instance can appear.
   - A user who wants to bound flushes launches them from `Flush` through a limited launcher.
   - A batch still grows while the flushes before it wait for that launcher (rule 5).

5. **The flushes of a wave run one after the other, in one task** (PN 2026-12-27). When an instance of
   the wave comes due, or the wave closes, one task is launched for the wave. It takes a due instance out of use,
   runs its `Flush`, and goes on to the next until none is due. What comes due meanwhile joins the same
   task, also when another flush caused it, so a wave has at most one such task at a time.

   - *The concept is the one above:* a funnel adds no concurrency, a launcher does. For the user: "A
     wave's flushes run one at a time. If yours is slow, launch the slow part."
   - *Backpressure:* a `Flush` that waits for a launcher holds up the flushes behind it. Each instance is taken only when
     its turn comes, so those behind go on taking values, and closed batches do not pile up.
   - *One task for each wave, not for all that is due:* a `Flush` may drain a nested wave, whose flushes
     would otherwise wait behind the task that waits for them. A slow flush also delays only its own wave.
   - Each `Flush` still has a context of its own, with the tags of its instance.
   - *Costs:* flushes that are slow in themselves add up (88 instances of 5 ms each take 440 ms, not
     5); a slow flush delays the wave's other deadlines; a batch has no bound while the task waits, unless
     `Accumulate` sets one.
   - *To check:* that no flush can wait for another flush of its wave (no case is known, and there is no proof; the
     simulation is to test it), and the speed for short flushes, which is not measured.

6. **A submit to a busy `NewFunnel` waits only if its caller holds nothing that others may need** (PN
   2026-12-27). `NewMultiFunnel` makes another instance in place of a wait.

   | Submitting from | The only instance is busy |
   |---|---|
   | the top level | waits, and pumps meanwhile |
   | a task | waits, and lends out its permits meanwhile |
   | an accumulate, a flush or a skim handler | leaves the value in the instance's list (rule 2) and returns |

   Waiting everywhere would deadlock. An accumulate of A that submits to B and one of B that submits to
   A would each hold what the other waits for. A skim handler could wait for an accumulate that waits
   for the handler's own pump.

   **The submitter does not run the whole list.** It runs its own value, and then the list up to the last value
   of its own chain, which its context tells. If values are left, it hands over the instance with them and returns:

   - to the first submitter that waits for the instance, which runs the values ahead of its own, its own, and hands
     over in turn. Those values have to run before its own whoever runs them;
   - or, if none waits, to one task on an executor, which hands over to a submitter that starts to wait
     after the value it is at.

   So a submitter never runs a value that came after its own, except those of its own chain and what must
   run before them. It is what a top-level submit does with the skim queue: old work first, then
   its own. The implementation differs, because each listed value has its own context.

   - *It bends the concept:* the executor task runs beside the submitter that handed over. It is one task
     for each instance at most, and only for values whose submitters have gone on.
   - *It gives up a brake:* nothing holds back a handler or an accumulate that adds to the list. That is
     old work, as skim values on their queue are; new work still waits. To measure: how long the list gets
     when a fast skim handler feeds a slow funnel.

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
