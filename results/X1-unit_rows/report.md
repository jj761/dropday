# X1-unit_rows

| Strategy | Buyers | Units | Most units oversold at once | Audits with violations | Reserves/s in the first 30 s | Time until no unit was free | Reserves/s until then | Successful reserve p50 / p99 | Busy answers | No answer |
|---|---|---|---|---|---|---|---|---|---|---|
| unit_rows | 15000 | 10000 | 0 | 0 of 498 | 276 | 48.6 s | 211 | 872 / 3584 ms | 68.5 % | 0.0 % |

The run is valid and gave the expected result.

Final audit of I1, I2, I3, I4, I5, I6, I7: 0 violations, 6556 orders paid, 0 charged twice.

| Recovery path | Times needed |
|---|---|
| Hold ran out | 3771 |
| Order cancelled by the buyer | 370 |
| Repeated request answered from its key | 76 |
| Buyer told that they already have an order | 64 |
| Request turned away as busy | 189418 |
| Duplicate webhook ignored | 0 |
| Lost webhook made up for by asking | 0 |
| Payment created, but its answer lost | 0 |
| Payment that was never created | 635 |
| Payment cancelled at the deadline | 0 |
| Unit released while the provider was silent | 0 |
| Late payment refunded | 0 |
| Duplicate mail ignored | 18 |
| Message sent again | 18 |
| Database transaction run again | 0 |

![units over time](units.png)

Commit a1b9fcb, windows/amd64, 12 CPUs, user scale 0.03.
