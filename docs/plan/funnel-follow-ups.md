# Follow-ups of the items of a funnel

Status: built (2026-12-31).

## Concepts

- A flow follows one piece of work. Its follow-up runs once, when everything that carries the flow has ended (`docs/decisions/flow-design.md`).
- **Nested follow-ups run from the inside out**, as `defer` does: the outer one waits for the inner one and for what that started (the same document, "Nested lifetimes").
- **A funnel instance joins the flows of its items.** Their follow-ups wait until the instance has ended and what was submitted from it is done (`funnel.md`, "Flows"). They wait for the same thing, and
  have nothing else to do with each other.

## What was wrong

A flow is kept as a chain, in which each entry is *inside* the ones behind it. An instance puts the tags of all its items in one such chain (`instanceFlow.addTag`), so unrelated items look nested.
Measured on the laptop, 2026-12-31:

1. **They run one after the other.** 500 items, each with a follow-up of 2 ms: 1,141 ms, and never two at once. With a pin for each item (`EndFlows`): 9 ms, up to 336 at once.
2. **The cost is quadratic**. Each follow-up that runs takes a reference on all behind it, and each item searches the chain for its tags. 16,000 items: 6 s with one tag, 15 to 17 s with
   a tag for each. With pins: 0.2 s.
3. **Follow-ups that are nested lose their order.** The tags of an item go in one by one, each in front, so the outer one ends up inside. The outer follow-up ran before the work that the inner one had
   started in 400 of 400 runs, and in none of 400 if the flow went through a task.
4. **A follow-up sees tags of other items**, those behind it in the chain, and not the values around its own registration, which it does see after a task.

## Rules

1. The follow-ups of different items are independent: they start together when what they wait for is done, and none waits for another.
2. The follow-ups of one item keep their order, inner before outer, also through funnels.
3. A follow-up of an item sees the flow that was around its registration, with the values. It sees nothing of the other items, of the partition or of what came after the funnel (PN; see "What a follow-up goes on from").
4. As today: what is submitted from an instance carries the tags of the items taken in so far. An item that comes later does not wait for what was submitted before it.
5. As today: a tag's own follow-up (`NewFlowTag(followUp)`) runs once for all items of an instance.

## Structure

**A group** (`flowGroup`) is a follow-up instance that has others as members and runs nothing itself. A carrier has one reference on the group, whatever its size, and the group has one on each member. So all code
that takes, releases or hands on the references of a chain needs no change.

- An instance has its group in one node at the head of its chain. The node also has the list of the different tags, for `FlowTag.InFlow`. A follow-up without a tag (`FlowFollowUp`) is a member and needs no entry in the list.
- An item adds its follow-ups to the group as long as only the instance has a reference on it. If work that was submitted earlier has one too, the instance opens a new group, which has a reference on the one before (rule 4).
- When the last reference on a group ends, it releases its members, and then the group before it. A member that nothing else holds goes to a worker. An outer follow-up is still held by its inner one,
  as outside funnels (`flowInstance.holds`), which gives rule 2.
- A member runs with the chain of its registration (`flowInstance.enclosing`), not with a copy of the last carrier's (rule 3).
- **A funnel after a funnel** takes in the group as one member, or the member itself if there is only one. Else an item that goes round through funnels would be in a group inside a group and so on.
- An instance takes on each follow-up and each tag once. It finds those that it has with a map, or in an array while they are few.
- `Suppress` of a tag makes a new group without the members of that tag. It costs time in proportion to the group.

What stays as it is: the chain outside funnels, the merge of a tag's own follow-ups, `Partition`, `EndFlows`, pins, where a follow-up runs and which wave waits for it (`follow-ups.md`).

## What it changes for users

- Follow-ups of a batch run at the same time, so they need the same care as tasks. Today a program could rely on one at a time by accident. How many run at once is not limited (PN 12-30); one that needs a limit starts a task
  with one.
- Acknowledging each event with a follow-up becomes usable for large batches. Measured on the laptop: 16,000 items with a follow-up each take 65 to 80 ms in all (4 to 5 us an item), where they took 6 to 17 s. Pins take 8 us an item.
  500 follow-ups of 2 ms take 8 ms, up to 347 at once.

## Weak spots

- An instance that submits from each `Accumulate` and never ends makes a group for each item. That is a list as long as the items, as today. `Discard` is still the answer (`funnel.md`).
- With a tag of its own for each item, a second funnel copies the list of different tags once for each of its instances. One tag for all items, which is the usual way, has a list of one.
- `Suppress` in a `Flush` or in work after it copies the group, once for each `WithFlow` with it.
- The follow-up of a partition no longer sees the tags of the items. It runs after them, and is about the instance; no rule said what it sees.

## Rejected

- *A chain with the order repaired.* It cures 3, not 1 and 2.
- *One group for the life of the instance.* An item would wait for work that was submitted before it came.
- *Only advice to use pins.* It is right for accumulators that pass items on one by one, but the simple way should not fail at scale, and 3 is a bug in any case.

## What a follow-up goes on from

On 11-29 PN ruled that a follow-up goes on from the last work that carried its flow: it sees, and what it submits extends, that work's flow. Inside a funnel the last work is about the whole batch, and the follow-up about one
item. So there it goes on from its registration (PN, 12-31). The other way was to show it both, its own flow in front and that of the batch's work behind, without the other items: a follow-up could then read a value of
the partition, and one of the partition would wait for what the items' follow-ups submit.

## Tests

`funnelfollowup_test.go` has each rule, with one funnel and two, and every way in which an instance ends. `TestInstanceFlow_Random` compares the flow of an instance, and of work that was submitted on the way, with a model.
In the simulation each `WithFlow` has a follow-up inside the one that is checked, and that one fails if the inner one has not ended.
