# Architecture

```
 buyers ──> HAProxy ──> shop x3 ───┐
                          ▲        ├──> Toxiproxy ──> Postgres  (the truth)
              webhooks    │        │        ├───────> Redis     (hints only)
 payfake ─────────────────┘        │        └───────> payfake   (payment provider)
                        worker x2 ─┘
                              └──────────────────────> mailsink  (mail service)

 auditor ──> reads Postgres and the provider's ledger, serves the dashboard
 swarm   ──> thousands of simulated buyers, writes down every answer
 bench   ──> runs an experiment: sale, crowd, chaos, audit, report
```

## Programs

| Program | What it does |
|---|---|
| `shop serve` | The HTTP API. Any number of replicas; none of them remembers anything that matters. |
| `shop worker` | Background jobs: ends old holds, asks about payments and refunds, sends outbox messages, refreshes the hints. There is no leader, so any worker can die at any time. |
| `fakes` | `payfake`, a payment provider that can lose requests, lose answers, repeat or delay webhooks and go silent; and `mailsink`, a mail service that ignores a message it already has. |
| `auditor` | Checks the invariants every second and once more, in depth, at the end. It shares no code with the shop's write path. It also serves the dashboard. |
| `swarm` | Simulates the crowd and records every request with its answer in `history.jsonl`. |
| `bench` | Runs an experiment from `experiments/*.yaml` on the Compose stack. |
| `report` | Turns recorded runs into tables and charts. |

## One purchase

1. **Reserve.** The shop looks at the hint in Redis. If it says that nothing is free, the buyer is told so without a query. Otherwise one transaction inserts the order, claims a unit and stores the answer under the buyer's idempotency key.
2. **Checkout.** One transaction moves the order to `payment_pending` and creates the payment row. The buyer gets `202` and the provider is contacted afterwards.
3. **Result.** The provider's webhook, or the reconciler if the webhook is lost, says what happened. Both go through the same function. It moves the order, sells or releases the unit, and writes the mail or the refund to the outbox, all in one transaction.
4. **Outbox.** A worker sends the message. It may do so more than once, and the receiver ignores the copy.

## Order states

```
reserved ──checkout──> payment_pending ──success──> paid
   │                        │
   ├─cancel──> cancelled    ├─declined──────────────> payment_failed
   └─time up─> expired      └─deadline, no answer───> expired (payment unresolved)

expired, cancelled, payment_failed ──late success──> refund_pending ──> refunded
```

`reserved`, `payment_pending` and `paid` hold a unit. Leaving that group always releases it, in the same transaction.

## Packages

Dependencies point in one direction: `db`, `sales`, `orders`, `inventory`, then `payments`, `jobs` and `api`. `orders` is a pure state machine with storage and knows nothing about units. `inventory` carries out what a transition asks for.
