# Drop Day

A flash sale puts a few thousand units in front of hundreds of thousands of people in the same second. This is the backend for such a sale, written in Go on top of Postgres, together with the tools that try to prove it wrong: a simulated crowd, a payment provider that misbehaves, servers that get killed in the middle of the sale, and an auditor that checks every second whether anything was oversold, charged twice or lost.

## The problem

Selling the last unit once is easy with one buyer. It gets hard when thousands press the button together and machines fail at the same time:

- **Overselling.** Two requests read "1 left" and both take it.
- **Double charges.** A payment request times out, is sent again, and both go through.
- **Lost stock.** A server dies after a unit was reserved, and nobody can ever buy it.
- **Money without goods.** The payment succeeds, but only after the unit has gone back on sale.

## Three ways to sell a unit

The same crowd can be sent against three implementations:

| Strategy | Idea | Result |
|---|---|---|
| `naive` | Read the stock, then write it back. | Sells the same unit to several people. It is here to show the problem. |
| `single_row` | One counter that everybody locks. | Correct, but every buyer waits in one line. |
| `unit_rows` | One row per unit. A buyer takes any row that nobody else is holding (`FOR UPDATE SKIP LOCKED`). | Correct, and buyers do not wait for each other. |

## How the final design works

- **Postgres is the only truth.** Redis holds a hint that can say "nothing left" early, which keeps most of the crowd away from the database. A wrong hint costs a retry, never a wrong sale.
- **A repeated request gets the stored answer.** The answer is saved under the buyer's key in the same transaction as the reservation.
- **The payment key follows from the order.** However often a payment is created, the provider makes at most one.
- **Webhooks and the reconciler use one function** to apply a payment result, so lost, repeated and late webhooks all end in the same state.
- **If the provider is silent at the deadline, the unit goes back on sale.** Should the payment turn out to have worked, the money is refunded automatically.
- **Mail and refunds go through an outbox** that is written with the order, so a crash cannot lose them.
- **No background job has a leader.** Any worker can be killed at any time.

More in [ARCHITECTURE](docs/ARCHITECTURE.md), [DESIGN](docs/DESIGN.md) and [API](docs/API.md).

## How do we know that it is correct?

1. **An auditor** checks [eight invariants](docs/INVARIANTS.md) from outside, some of them every second during the sale. It compares the shop with the payment provider's own books and with everything the buyers were told.
2. **Chaos.** Experiment X3 kills a server every ten seconds, restarts the database and the cache, slows the network down and silences the payment provider, all during one sale.
3. **An order check.** Experiment X5 records every request and lets the [Porcupine](https://github.com/anishathalye/porcupine) checker look for an order that explains all answers.
4. **Planted bugs.** A checker that never fails proves nothing. Experiment X6 switches on eight bugs, one at a time, and a checker has to notice each.

## Results

Every number comes from a recorded run in [results](results). Runs in which the measuring tools were the bottleneck are not used. [EXPERIMENTS](docs/EXPERIMENTS.md) explains the method and its limits.

![Four results: units promised twice, contention, violations during the chaos sale, and its money](results/headline.png)

- With the same crowd, the naive shop promised up to 946 units to more than one buyer. The other two never did.
- The final design made 276 reservations per second in the first 30 seconds, the counter row 75.
- In the chaos sale, 532 audits found nothing wrong, and nobody was charged twice. 148 payments that came too late were sent back.
- On one laptop most requests are still told to come back in a moment: 68.5 % for the final design in X1, 94.1 % for the counter row. Each sale was run once, and the speeds only compare the designs with each other.

<!-- results:begin, written by `task report:final` -->

| Sale | Buyers | Units | Paid | Most units oversold at once | Charged twice | Broken invariants at the end | Reserves/s in the first 30 s | Successful reserve p50 / p99 |
|---|---|---|---|---|---|---|---|---|
| X1-naive (naive) | 15000 | 10000 | 4324 | 946 | 0 | 5102 | 112 | 2021 / 2689 ms |
| X1-single_row (single_row) | 15000 | 10000 | 2969 | 0 | 0 | 0 | 75 | 2124 / 3338 ms |
| X1-unit_rows (unit_rows) | 15000 | 10000 | 6556 | 0 | 0 | 0 | 276 | 872 / 3584 ms |
| X3 (unit_rows) | 15000 | 10000 | 1856 | 0 | 0 | 0 | 223 | 814 / 2599 ms |
| X4 (unit_rows) | 15000 | 2000 | 1176 | 0 | 0 | 0 | 59 | 938 / 4264 ms |

| Order check | Requests checked | Linearizable |
|---|---|---|
| X5-unit_rows | 1193 | yes |
| X5-naive | 3470 | no, as expected |

| Contention (X2) | Workers | Reserves/s | p99 |
|---|---|---|---|
| single_row | 8 | 51 | 322 ms |
| single_row | 16 | 52 | 677 ms |
| single_row | 32 | 52 | 915 ms |
| single_row | 64 | 50 | 1435 ms |
| single_row | 128 | 50 | 2245 ms |
| single_row | 256 | 49 | 2908 ms |
| unit_rows, random start | 8 | 229 | 65 ms |
| unit_rows, random start | 16 | 253 | 76 ms |
| unit_rows, random start | 32 | 266 | 112 ms |
| unit_rows, random start | 64 | 254 | 204 ms |
| unit_rows, random start | 128 | 226 | 465 ms |
| unit_rows, random start | 256 | 274 | 598 ms |
| unit_rows, everyone starts at unit 1 | 8 | 239 | 54 ms |
| unit_rows, everyone starts at unit 1 | 16 | 277 | 72 ms |
| unit_rows, everyone starts at unit 1 | 32 | 268 | 116 ms |
| unit_rows, everyone starts at unit 1 | 64 | 245 | 281 ms |
| unit_rows, everyone starts at unit 1 | 128 | 292 | 324 ms |
| unit_rows, everyone starts at unit 1 | 256 | 284 | 581 ms |

| Planted bug (X6) | Noticed by |
|---|---|
| none | nobody, as it should be |
| no_skip_locked_check | I2, I4, I5, I7 |
| idempotency_off | I7 |
| random_provider_key | I4, I5, I7 |
| webhook_no_dedupe | I6 |
| sweeper_no_lock | I2, I4, I5, I7 |
| refund_skip | I4 |
| outbox_after_commit | I6 |
| soldout_on_skip | I8 |

<!-- results:end -->

## Try it

You need Docker, [Go](https://go.dev/dl/) and [Task](https://taskfile.dev). The commands are the same in PowerShell and in a Linux shell.

```
task up          # start everything and wait until it is healthy
task dashboard   # shows the address: http://localhost:8099
task demo        # the naive shop and the real one side by side, with the same crowd
```

Watch "oversold" climb on one side and stay at zero on the other. Then:

```
task smoke            # a tiny sale with an audit, four to seven minutes
task bench -- X3      # the chaos sale; add --scale-users 0.03 on a laptop
task down
```

The shop listens on port 8080. If that is taken, set `DD_HTTP_PORT`.

Tests: `task check` needs no database. `task test:integration` needs `task up`.

## Limits

- One Postgres. Sales could be spread over several, because no transaction spans two sales.
- One unit per person and sale.
- The order check covers a few thousand requests, not a whole sale.
- Everything was measured on one laptop that ran the crowd, the shop and the database together, so the speeds compare designs with each other and say little about real servers.
- There are no real logins, payments or mails.

## Roadmap

Nothing here is started. The order is by how much it would help.

1. **A waiting room** in front of the shop, which lets in only as many buyers as it can serve. In the unit_rows run of X1, 68.5 % of the requests were told to come back in a moment.
2. **Measure on separate machines,** with the crowd, the shop and the database apart, each experiment several times, and the 500,000 buyers that the experiments are written for.
3. **Find the limit of one Postgres.** In X2 it used all of the processor time it was given. The next question is what a reservation spends that time on.
4. **Several Postgres servers,** with each sale on one of them.
5. **More than one unit per person.** The sale already has a field for the limit, but only 1 is accepted.
6. **An order check that includes payments.** It covers reserving and cancelling so far.
