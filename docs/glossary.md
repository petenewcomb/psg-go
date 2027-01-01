# Glossary

Status: reference. Out of date on pump, skim and wake (`TODO.md`, B14).

A living reference for the project's settled vocabulary. Terms are added here
when their meaning has been agreed, and retired terms are listed at the bottom so
their replacements are discoverable. When code, comments, or docs conflict with
this file, this file states the intent and the conflict is a cleanup candidate.

## Roles and actions

- **op** — short for operation: a reusable definition of work, that is, a handler or an
  accumulator factory together with its settings. The `New…` functions create ops:
  `Launcher`, `Skimmer`, `Funnel`, `Resequencer` and `RangeResequencer`. Submitting a
  value to an op puts work into a wave; an op belongs to no wave itself. The copies
  that `In`, `WithLimits` and similar methods return have different settings, but come
  from the same `New…` call. One run of the work is not an op: it is a body.
- **worker** — any goroutine executing a queue's work-processing pass: a user
  goroutine working its wave's queue for the duration of a `Skim` call, a
  scheduler goroutine, an executor goroutine. The role attaches to the *queue*
  being worked — often a wave's own queue — not to the wave as such; a queue may
  have many workers, and most workers are passive (parked waiting for work) much
  of the time.
- **advance** — one iteration of a worker's loop: poll for work (what a
  resource delivered, then fresh) and act on at most one item found. What acting
  means depends on the queue: an advance of the scheduler's queue *dispatches*
  (admission); an advance of a wave's queue *executes* (handlers). The code's
  `ExecuteOne` is one advance; a worker whose poll comes up empty parks.
- **session** (`workq.Session`) — a worker's stay on a queue, from `Begin` to
  `End`. A parking advance (`Session.ExecuteOne`) runs only in a session; a try
  pump (`TryExecuteOne`) runs in none. `Skim`, `SkimAll`, block-and-help and
  each scheduler `Wait` open one. The caller owns the value.
- **responsive** — a queue is responsive when a notification it receives is
  guaranteed to reach a worker without waiting for a body to end: a queue with
  a spawner always is, as a spawner never makes a delivery wait for a body;
  any other queue is while at least one of its sessions is
  (`Accepted.readyWorkers`). A session is responsive unless it is executing a
  body. An owner's absence (`docs/plan/capital-movement.md`, rule 3) is read
  as a lack of responsiveness.
- **poll** — the looking half of an advance: checking the queue's sources for
  available work without blocking.
- **pump** — the user-facing act of advancing a wave's pending work and thereby
  relieving its backpressure: one stroke (`Pump`/`TryPump`) runs at most one
  pending item — a skimmer handler, a delivered retry — and includes the
  yield-to-scheduler breath. Submits pump the wave as needed before adding;
  the *Skimmer* op keeps its name (it defines what happens to results; pumping
  is what makes them happen).
- **drain** — pumping a wave until nothing is left (`Drain`/`TryDrain`,
  formerly `SkimAll`/`TrySkimAll`); does not itself close the intake — the
  terminal combination is `CloseAndDrain` (formerly `CloseAndSkimAll`).
- **retry** — a later attempt to execute a work item a resource refused.
  The item does not go back to its queue: it rests at the resource,
  registered, and the resource's completion wake carries it to the queue's
  relay (a **delivery**), whose taker attempts that item before any fresh
  work.
- **postponed** (`workq.Accepted.postponed`, a wave's queue only) — the bare
  items whose delivery found no worker parked. A wave's workers can be
  captured for an unbounded time, so the delivery is honestly refused (a deaf
  report, which changes nothing at the resource) and the item waits here,
  owed one attempt by the next
  pass, which attempts it as the delivery's owner. A spawning queue never
  postpones: it holds the wake for the worker it spawns.
- **block-and-help** — how a top-level blocking gate waits: the goroutine
  parks at its block point composed with its wave's own queue, and runs
  (helps) the wave's pending work while it waits. The pump is deaf to its own
  block point while a helped item runs.

## Contexts

- **extent** — the time during which a context from the framework is valid: the
  call of the body or handler that received it, the call of the function given
  to `Run` or `WithFlow`, or the time from `PinFlow` to `UnpinFlow`. Not its
  *lifetime*: the pooled object lives on and is lent again. Not a *scope*
  (below): a `WithFlow` call has an extent and is no scope. See
  `decisions/context-extent.md`.
- **scope** — what `Run` creates and waits for: it holds waves, the skim queue,
  cancellation and the errors of its work, and all work in it is done when `Run`
  returns, unless a panic unwinds it. Scopes nest like calls: a body that calls
  `Run` with its ctx opens an inner scope. A `WithFlow` call is not a scope; it
  has an extent.

## Notifications

See `notification-conservation.md` for the model these terms belong to.

- **wake** — a value delivered into a parked party's registered wait. Two
  kinds: the **valueless wake** (a nudge — the state it announces is durable
  and the woken party re-derives it; the zero value of the domain's wake type,
  `rdvq.Nudge` on the transport's own channels) and the **completion wake**
  (below). The transport constraint is `rdvq.Notification` (`Forward`); the
  work queues add `Conserved`; the concrete value is `permits.Wake`.
- **completion wake** — the wake a permit pool fires exactly once when a fill
  completes a party's reservation. A demand's completion wake is **conserved**:
  it names the demand and the registration generation it was minted at, it is
  held by exactly one party at any moment, and the holder settles it by
  outcome. A claimant's completion wake names only the ledger.
- **attendant** (`permits.Attendant`) — a registered demand's wake target,
  written by the owner before the final re-check that precedes its park, which
  also tells whether the owner is absent (`Absent`): the parked owner's
  `rdvq.Waiter`, absent while the owner's session executes a helped body
  (`blockAttendant`), or the relay of the queue holding the demand's postponed
  work, absent while that queue is not responsive (`hintAttendant`). Nil while
  the owner is cycling.
- **offer** — a completing fill firing the demand's attendant. The offer's
  report is the only oracle of whether the owner will act.
- **landed** — the offer reached a party that will act without any further
  event: a parked waiter took it, or the relayed queue woke a parked worker or
  spawned one and holds the wake for it. A landing sets the demand's
  outstanding wake.
- **deaf** — the offer found an armed attendant with nobody engaged to take
  it. The wake dies with the report; to a present owner a deaf offer changes
  nothing, and the capital stays (`docs/plan/capital-movement.md`, rule 4).
- **cycling** — an owner between attempts, whose next re-presentation is its
  own attendance (attendant nil). A completion then is neither landed nor
  deaf.
- **outstanding wake** (`Demand.wakeOutstanding`) — a landed completion wake
  the owner has not yet settled: an obligation. A satisfied demand with one
  is **in motion**; without one it is **patient capital**.
- **motion / patient** — the two states of a satisfied registered demand. In
  motion: an attempt is imminent, so no evaluation may move its reservation.
  Patient: the drain discipline may borrow its balance, repaid by delivery
  order with a fresh completion wake on each re-completion.
- **settle** — what the holder of a conserved wake does when its attempt is
  over. **Consume**: the attempt converted (the announced work started; the
  claim retired the seat). **Forward**: it did not — the wake returns to the
  minting pool, which clears the obligation and re-proves under its own lock
  what its capital should do. A forwarded offer **declines** the party.
- **declined** (`Demand.declinedAt`) — the owner forwarded an offer it could
  not use. Until the pool gets new capacity the party is second tier, is not
  offered again, and is not funded by another party's evaluation; seat kept.
  Recorded as the pool's capacity epoch, so new capacity ends it without a
  sweep (`docs/plan/capital-movement.md`, the offer marker).
- **carried item** (`workq.Notification.Item`, the root package's `hint`) — the work
  a completion wake carries, whose demand it names: the item the fill
  enabled. The wake's taker attempts it and nothing else; its start consumes
  the wake and a miss forwards it.
- **hint attendant** (`hintAttendant`, root package) — an admission's
  attendant at the permit pool, one per admission on the head handle and
  shared by every rank: it wraps the pool's wake as a carried item and
  relays it through its queue's relay, and counts the attempt in flight so
  one attempt at a time runs under one delivery (an offer that finds an
  attempt in flight is refused, and the attempt runs again once per
  refused offer before it ends: `tryBeginAttempt`/`tryEndAttempt`).
- **held wake** (`workq.Accepted.heldWakes`) — a delivery that found no
  worker parked on a spawn-capable queue, kept as counted demand for the
  worker it spawns, which attempts the carried item.
- **late delivery** — a delivery that lands in a registration as its owner
  withdraws it (the confirm declined, or the select took another case). The
  transport hands it to the owner as received (`WaitFunc`); a worker of a work
  queue attempts it in its next pass, or, when its park ended its advance,
  delivers it to the queue again as its resource would (`Accepted.deliver`).
  Replaces *orphan* and the owner's orphan handler (2026-09-27).
- **relay** (`workq.Relay`) — a queue's reusable relay, the target a hint
  attendant relays through. Through its `rdvq.Listener` it hands the delivery
  to one parked worker of its queue, or keeps it for the next; it answers for
  the queue's responsiveness.
- **waiter** — a goroutine parked awaiting a wake: in a `Waiters` set (a
  queue's workers; a governor's blocked producers) or at a caller-owned
  `rdvq.Waiter` (a blocking gate's park point, armed as its demand's
  attendant).
- **register-then-confirm** — the park protocol: register the wait, re-check
  the condition, then block. A delivery that interleaves with the re-check
  finds a registered wait.

## Capacity

- **permit** — one unit of a limiter's concurrency capacity, drawn from a
  `permits.Pool` (formerly *slot* in the concurrency sense).
- **weighted acquisition** — an acquire of more than one permit at once; weights
  are unbounded.
- **demand** — the registered identity of one waiting acquisition in a permit
  pool's demand queue; retired by its claim or explicitly departed, never
  dropped (durable registration). The caller holds the identity, so
  re-presentations reach the same queue entry.
- **stamp** — the arbitration-clock reading a joint (multi-limiter) admission
  takes at its first gate miss and presents with every demand it registers;
  stamped demands stand in stamp order at every pool they share.
- **reservation** — units set aside for a specific party, recorded at its
  account while it stands in a pool's queues; a happy admission's whole
  draw stays private to its handle instead (`plan/pot-at-park.md`).
- **holder** — the party a reservation belongs to: a registered demand or a
  claimant.
- **shortfall** — the gap between a reservation's balance and its holder's
  weight.
- **pot** — a pool's free capacity: what stays checked in with the resource
  after every reservation and in-use unit is accounted. The pot is nonempty
  only when no shortfall stands in either queue.
- **delivery** — a release or capacity raise placing units into reservations
  under the pool mutex, in **service order**: claimant queue front to tail,
  then demand queue front to tail (presented parties, then the second tier:
  declined parties and parties whose owner is known absent), then the pot for
  the residue.
- **spill** — delivery continuing past satisfied reservations into successive
  shortfalls.
- **anchor** — the published boundary of the demand queue's front-loaded shape:
  the head-most unsatisfied demand, or nil. It gates the arrival fast path
  exactly when a shortfall exists.
- **drain (of a reservation)** — units leaving one reservation for another
  party's benefit: the front claimant's **recall**, or the fund walk's
  assembly. Distinct from the wave-drain sense above; context disambiguates.
- **fund walk** — the evaluation at proven rest: it funds the head (the
  front-most unsatisfied demand that is not declined) or the evaluating owner
  itself, passing beyond the head only if the head's owner is known absent;
  it completes a coverable shortfall from the queued patient capital and
  offers its completion wake (`docs/plan/capital-movement.md`, rule 1).
- **assembling** — a short senior whose partial balance is its own
  front-first assembly. Like all capital of a present owner, it never moves
  backward to a junior (`docs/plan/capital-movement.md`, rule 2).
- **claimant** — a party blocked at the claim gate: a registered admission
  whose reservation was drained before it could claim, or a returning parked
  body. Served before every demand.
- **claim** — the reserved → in-use conversion at the run boundary,
  immediately before the body executes; the claim retires a registered
  demand, always and only (`plan/directed-delivery.md`).
- **yield** — the pump ahead of every top-level dispatch into a wave: it
  skims the wave's queue empty before the dispatch adds more, and is the
  wave's sole backpressure; a wave whose user stops skimming therefore stops
  admitting new work. (The governor, a counted gate behind the yield, was
  retired 2026-09-09: `plan/workq-split.md` item G.)
- **stillness** — the proof state under which a pool consults its
  resource's discount policy: the front party is short, nothing is in
  use, no satisfied demand holds an outstanding wake, every other reservation
  is drained, and the pot is dry.
- **discount** — the gap between an admission's declared weight and the
  price it is charged, granted by a `DiscountingResource` at stillness;
  the discount arm is not yet wired (wait/refuse landed with the cut).

## Retired terms

- **drive / driver / re-drive** — retired 2026-07-16. "Driver" implied a single
  active puller where the reality is many, often passive, workers; it also got
  mis-applied to scheduler/executor goroutines, which execute work across waves
  and never relate to a single one. Use **worker** (of a queue), **pass**,
  **skim**, or **drain** as appropriate; for "re-drive" use **retry**, prompted
  by a **wake**.
- **slot** — retired 2026-07-16. Use **permit** for the concurrency-limit sense.
- **free outbox / outbox** — retired 2026-09-07 with `rdvq.Queue`: nothing in
  the transport buffers any more; skim work lands on the wave's queue and the
  governor gates admission on its **backlog**.
- **gather / scatter** — the pre-repositioning API vocabulary (see the rename
  series beginning at `b6641cc`); superseded by **submit**/**start** and the
  skim-then-pump result-processing vocabulary.
- **skim (as the API verb)** — retired 2026-07-17 in favor of **pump**/**drain**
  (`Skim`→`Pump`, `SkimAll`→`Drain`, `CloseAndSkimAll`→`CloseAndDrain`): a
  stroke may run any pending item, not only a result handler, so "skim"
  over-promised. The **Skimmer** op and its handlers keep the name.
- **readiness notification / notification token / productive consumption /
  forwarding (of a token) / re-probe** — the token-conservation vocabulary,
  retired 2026-07-19 (`notification-conservation.md` §History). A wake is
  either valueless or a **completion wake** with one holder; "forward" now
  means the holder's settle, a request for a re-proof at the minting pool.
- **owner (of units or a reservation)** — retired 2026-07-26 in favor of
  **holder**: the party a reservation belongs to. ("Owner" survives for the
  goroutine that carries a demand's identity — the demand's owner.)
- **bank / banked** — unendorsed coinage swept 2026-07-26. Deliveries
  **fill** reservations and drains empty them.
- **earmark** — retired 2026-07-26: a claimant's partially repaid units are
  simply its **reservation**; there is no separate concept.
- **missed-notification balance / missFn / credit** — retired 2026-08-28.
  The waiter set recorded misses for its next parker
  (`plan/conservation-rework.md` §Amendment); the rendezvous is a pure
  transport again. A work queue that mints workers keeps its own **held
  wakes**; on a queue that does not, a miss is a **decline** at the source.
- **park-as-reserved / idle account / registration attachment** — retired
  2026-08-08 with pot-at-park: a parked or postponed party's units no
  longer stay held in its own reservation behind discovery structures. A
  park releases (the parked body holds nothing) and a postponed admission
  is an ordinary registered demand, so every idle unit is visible in the
  pool's own queues or pot (`plan/pot-at-park.md`).
- **overdraft / episode / allowance** — retired 2026-08-09: the
  overdraft-as-loan model (a standing episode granting a transferable
  allowance of conjured units) died with park-as-reserved's premise. No
  negative quantity exists anywhere in the new design; the policy seam
  survives as the **discount** consult at **stillness**
  (`DiscountingResource`), whose wait/refuse arms landed with the cut.
- **lent / receivable / absentia lending** — retired 2026-08-08: with
  every holder of idle units queued, drains are plain ledger transfers
  repaid by delivery order; no pairwise debt exists to record.
- **suspended demand (Suspend / Resume)** — retired 2026-08-25. An owner-set
  "temporarily not in effect" bit (2026-08-16) that every writer kept equal
  to "no wake landed"; collapsed into the **outstanding wake**. Not to be
  confused with the long-retired eager permit suspend/reclaim protocol
  (`limiter-suspend-resume.md`, superseded at the cut).
- **attendance bounds registration** — retired 2026-08-31 as a rule
  (registration is durable; attendance bounds only the **offer**).
