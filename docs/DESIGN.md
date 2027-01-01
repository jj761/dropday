# Design decisions

Each entry says what was chosen, what else was possible, and why.

## One row per unit, claimed with SKIP LOCKED
**Instead of:** a counter in one row, or a counter in Redis.
A counter row is correct, but every buyer waits for the same lock. With one row per unit, a buyer skips rows that somebody else is claiming. Two transactions can never hold the same row, so overselling is impossible by construction. Buyers start their search at a random unit, so that they rarely meet. In X2 this made no measurable difference: with everyone starting at unit 1 the shop was as fast, probably because `SKIP LOCKED` passes over locked rows cheaply. It does no harm, so it stays.

A counter in Redis is fast, but the order still has to be stored in Postgres. If a process dies between the two, a unit is lost or sold twice.

## SKIP LOCKED cannot prove that nothing is left
A skipped row may belong to a transaction that is about to roll back. So "nothing found" is never reported as "sold out". The shop reads the committed counts first, and says "sold out" only when no unit is free and none is merely held. Otherwise the buyer hears "unavailable, try again".

## Redis only ever says "no" early
Most of the crowd gets nothing, and answering them must not load the database. The hint can be old or missing. A wrong hint costs a retry or a query, never a wrong sale.

## The provider key follows from the order
**Instead of:** a random key for each attempt.
The key is `pay-<order>`. However often a payment is created, by a double click, a retry or a second process, the provider makes at most one. A random key would also make it impossible to ask later what became of a request whose answer was lost.

## One function applies every payment result
Webhooks repeat, arrive out of order, or never arrive. Webhook and reconciler use the same function. It ignores events with an old sequence number, and the state machine makes a repeat harmless.

## At the deadline the unit goes back, even without an answer
**Instead of:** holding the unit until the provider is back.
An outage would otherwise freeze the sale. If the payment turns out to have worked, the money is sent back automatically. The buyer loses the unit but never the money.

## The outbox
**Instead of:** sending the mail after the commit.
A process can die between the commit and the send, and the mail would be lost. Sending before the commit can confirm an order that is then rolled back. The outbox stores the message with the change, and a worker sends it at least once. The receiver ignores repeats, so the effect happens once.

## Work is leased, not locked
A worker that takes a message or a payment check moves its next due time forward and commits. No database connection is held during a network call. If the worker dies, the item simply becomes due again.

## Every deadline uses the database clock
Replicas can disagree about the time. The database decides when a hold ends, with `clock_timestamp()` where a transaction may have waited for a lock.

## Few database connections
Each process has eight. Postgres does more work with a few busy connections than with hundreds that compete for its processors. The rest of the crowd waits in the shop for a moment, and beyond a limit is asked to come back.

## Two planner settings
`enable_seqscan` is off: a sale starts with empty tables, and until statistics exist Postgres would scan a growing table. That setting makes unavoidable scans look extremely expensive, which would trigger query compilation, so `jit` is off too.

## The auditor is separate
It has its own read-only database user and its own queries. If it used the shop's code, both could share a mistake.

## Planted bugs
A checker that has never failed proves nothing. Eight mistakes can be switched on with `DD_BUG`, and experiment X6 requires a checker to notice each. The switches are single `if` statements at the place of the mistake.

## Limits
- One Postgres. Sales could be divided over several databases, since no transaction spans two sales.
- One live order per user and sale. The database enforces it with a partial unique index.
- The order check covers a few thousand operations, because the search grows quickly.
- All measurements come from one laptop that runs the crowd, the shop and the database together.
