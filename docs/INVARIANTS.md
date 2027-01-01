# Invariants

The auditor checks these from outside. It reads the shop's tables, the provider's ledger, the received mail and what the simulated buyers were told. Its queries are in `internal/audit`.

| | Invariant | Checked |
|---|---|---|
| I1 | Available, reserved and sold units add up to the size of the sale. | every second and at the end |
| I2 | No unit belongs to more than one live order, and orders and units agree about each other. | every second and at the end |
| I3 | No user has more live orders in a sale than allowed. | every second and at the end |
| I4 | For a paid order the provider kept exactly the price. For any other order it kept nothing. No charge belongs to an unknown order. | at the end |
| I5 | Once everything has settled, no order is open and no unit is merely held. | at the end |
| I6 | Every paid order got exactly one confirmation mail, and no other order got one. | at the end |
| I7 | What a buyer was told is still true in the database, and a repeated request got the same answer. | at the end |
| I8 | The answers could have come from a shop that serves one request at a time. | experiment X5 |

## Why overselling is counted by orders

The heart of I2:

```sql
SELECT unit_id, count(*)
FROM orders
WHERE sale_id = $1 AND status IN ('reserved', 'payment_pending', 'paid') AND unit_id IS NOT NULL
GROUP BY unit_id
HAVING count(*) > 1;
```

It does not use the owner stored with the unit. When two buyers take the same unit, the unit only remembers the last one, but both orders still exist.

## All queries of one audit see the same moment

They run in one read-only `REPEATABLE READ` transaction. Otherwise a reservation that commits between two queries would look like a violation.

## "The end"

Money and mail can only be judged after everything has settled. The experiment ends all faults and waits until no hold, payment, refund, message or webhook is open. If that does not happen within 15 minutes, the run fails.

## I8: linearizability

I1 to I7 look at stored state. They cannot see an answer that was wrong only at the moment it was given, such as "sold out" while a unit was free. For I8, buyers reserve and cancel while servers are killed, and each request is recorded with the time it was sent and answered. The [Porcupine](https://github.com/anishathalye/porcupine) checker then looks for an order of all requests that respects those times and explains every answer.

- Copies of one request count as one operation.
- A request without an answer is settled from the database. If it took effect, that may have been at any later time.
- "Nothing free right now" promises nothing and is not checked. "Sold out" is checked.
- A search over all 200 units at once takes too long. So each unit and each buyer is checked alone first. If one of them cannot be explained, the whole history cannot be either. The same is true if a buyer was told "sold out", although one unit or another was free for certain at every moment between the request and the answer. Otherwise the orders of the units are merged into one order of everything, which is replayed on the full model. If every answer fits, that order is the proof. Only if neither settles the matter does the full search run. A test compares this with the full search on thousands of random histories.

## Do the checks work?

Experiment X6 plants one bug at a time and requires the named checker to notice. A control run without a bug must stay clean.

| Planted bug | Must be noticed by |
|---|---|
| A unit is claimed without checking that it is still free | I2 |
| A repeated reserve is treated as a new one | I2, I3 or I7 |
| The payment is created under a random key | I4 |
| A repeated webhook takes effect again | I4 or I6 |
| Old holds are released without locking the order | I1 or I2 |
| A late payment is kept instead of refunded | I4 |
| Mail is sent after the commit instead of through the outbox | I6 |
| "Nothing found" is reported as "sold out" | I8 |
