# Entitlement by order

Status: built (8c7d5bb).

*Ruled by PN 2026-12-09 ("the order defines the entitlement already"; "just
build it"). Follows docs/plan/borrowable-capital.md (the reserve retired,
the same day) and revisits docs/plan/capital-movement.md and
docs/plan/directed-delivery.md where noted.*

## The problem

A unit the pool holds for its waiting parties rests in one of two places:
a party's reservation (`Account.reserved`), or borrowable. The two are
fungible; what differs is who may take them. Each place grew its own
movement rules: deliveries fill reservations front to tail and leave
partial balances; distribution, the claimant recall, and the fund walk
move units between reservations, each under its own rule of who may lend
to whom; borrowable is covered by order and offered. Much of the ledger's
complexity, and several of 2026-12-08's bugs (free units stranded beside a
waiter, a party skipped between two walks, hold-and-wait across limiters),
lived in the seams between the two.

The service order already says who is entitled to what: the head-most
parties whose needs the capital covers. Partial balances and party-to-party
transfers only approximate that.

## The concept

**Entitlement is by order.** The capital the pool holds for the waiting
parties — borrowable plus the parties' placed covers — covers the parties in
service order (claimants front to tail, present demands in seat order, then
second-tier demands in seat order). The covered prefix is entitled to it;
nobody beyond the first uncovered party is. A unit goes wherever the order
puts it, with no transfer rule of its own.

**Placed covers move when the committed ledger moved placed units** (PN
2026-12-10, after the first build). Under load a placed cover is held: the
first build let the order take it at every section, and a returning parked
body's draw then fell, one step removed, on placed parties whose owners were
on their way — 0.8 to 1.4 covers unplaced per registered claim, and on the
nested overload cell at 88 processors 63k → 20k tasks/s, p99 153 → 509 ms.
Placed covers move toward the order only at rest (the fund walk) and, tail
first, toward a front claimant that borrowable cannot cover (the claimant
recall). The decision whether they may move is O(1) under load: the first
build also walked the whole queue several times per section under the
mutex, which alone cost half the throughput of that cell.

**A reservation is whole or empty.** A party's reservation holds either its
whole weight — its cover, held for it — or nothing. Units short of a whole
cover rest in borrowable, toward the first uncovered party. There are no
partial balances.

**Storage stays in two counters, for the lock-free draw.** A held cover is
kept out of borrowable so that a returning parked body, which draws
borrowable with one CAS and no lock, cannot take it. That is the only
reason the two counters stay apart; neither carries any entitlement of its
own. (A single packed word for both was considered: it buys nothing the
split does not, and costs a 128-bit CAS on the release path.)

## The rules

1. **Placing** a cover draws the party's weight from borrowable into its
   reservation with one CAS, as today. It is done for the same parties as
   today (borrowable-capital.md, The bound): the front party once its
   allowance is spent, a party whose offer does not land, a second-tier
   party, and the evaluating owner's own demand. Also the front party at
   rest (nothing in use): no release is coming to offer again, so an offer
   its owner looked at and missed would stand unanswered. This is the
   backstop the fund walk gave by placing the head at rest; the sim gate
   found the deadlock without it (gateddrain 3012, 2026-12-09: the front
   offered and covered, its owner parked, nothing in use). Every other
   covered party is offered.
2. **Unplacing** is the only movement between parties, and it is always
   toward the order. At rest (nothing in use, no landed wake outstanding)
   every placed party past the covered prefix returns its cover to
   borrowable. When the front claimant stands short and borrowable cannot
   cover it, placed covers return tail first — demands, then the claimants
   behind it — until borrowable does. Otherwise placed covers are held.
3. **Arrivals**: a short arrival's partial draw goes to borrowable at
   registration (no distribution). A returning parked body's partial draw
   is its own while its claim draws the rest; if the claim misses, the
   partial goes to borrowable and the body waits as a claimant.
4. **Claims**: a demand converts its placed cover, or, if offered and
   within the boundary, draws its weight from borrowable. A claimant draws
   borrowable when it holds the claimant's shortfall, as ruled 2026-09-16
   (Q1); one that is neither the front party nor offered spends the front
   party's allowance, as a returning parked body does. (The first build
   let a claimant draw only when placed or offered; its finishes then
   failed 20 to 70 times as often.)
5. **Departure** of a placed party returns its cover to borrowable (new
   capacity for the rest: the epoch ticks), and the walk runs.

## Each check re-justified

| Mechanism (before) | After | Why |
|---|---|---|
| `deliver`/`fill`, partial fills front to tail | deposit to borrowable, then the walk places whole covers | rule 1; partials are capital toward the first uncovered party, which is what borrowable already was |
| `distribute`/`give` at registration | gone | rule 3; the walk covers by order |
| `recallToFront` | kept, as whole covers | rule 2: placed covers return tail first until borrowable covers the front claimant |
| `fundWalk`/`fundOne` (capital-movement rules 1, 2) | the walk at rest, plus one exception | at rest every placed cover past the prefix returns (rule 2); an absent or declined owner is second tier, so its cover yields to present parties by order. The exception kept: at rest, the evaluating owner may be placed past an uncoverable present head (rule 1's `self`) |
| `drain` | gone | no balances to move |
| front-loaded shape (doc.go) | by construction | the prefix is the shape |
| stillness: DRAINED RESERVATIONS | by construction | with the front uncovered, nobody past it is placed |
| stillness: gather of partials to the front | gone | no partials; the accounted sum is borrowable |
| stillness: NO PENDING MOTION | kept | a placed demand with a landed wake |
| claimant draws borrowable freely (ruled 2026-09-16, Q1) | kept | rule 4 |
| a claimant's draw past the front counts as a barging (2026-12-09) | kept | rule 4 |

## What does not change

The sentinel and the release's lock-free loop; the barrier gate on
arrivals; the bound (the head's allowance, spent by bargings); offers, the
boundary and the floor; second tier and the offer marker; presence (told,
rule 3 of capital movement); the completion and offer wakes and their
forwards; the Discount consult and its commit.

## Verification

The rapid model's invariants are restated: conservation (checked out =
borrowable + Σ reserved + in use + private draws), every reservation 0 or
its party's weight, the pot
empty while a first-tier party is uncovered. Gates: the permits and root
suites, the 110 seeds, the repeated gateddrain 3012 run, the one-processor
livelock plan, and the pinned bench against the commit before.
