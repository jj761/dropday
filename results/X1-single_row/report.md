# X1-single_row

| Strategy | Buyers | Units | Most units oversold at once | Audits with violations | Reserves/s in the first 30 s | Time until no unit was free | Reserves/s until then | Successful reserve p50 / p99 | Busy answers | No answer |
|---|---|---|---|---|---|---|---|---|---|---|
| single_row | 15000 | 10000 | 0 | 0 of 402 | 75 | never | - | 2124 / 3338 ms | 94.1 % | 0.0 % |

The run is valid and gave the expected result.

Final audit of I1, I2, I3, I4, I5, I6, I7: 0 violations, 2969 orders paid, 0 charged twice.

| Recovery path | Times needed |
|---|---|
| Hold ran out | 1733 |
| Order cancelled by the buyer | 141 |
| Repeated request answered from its key | 38 |
| Buyer told that they already have an order | 9 |
| Request turned away as busy | 109596 |
| Duplicate webhook ignored | 0 |
| Lost webhook made up for by asking | 0 |
| Payment created, but its answer lost | 0 |
| Payment that was never created | 315 |
| Payment cancelled at the deadline | 0 |
| Unit released while the provider was silent | 0 |
| Late payment refunded | 0 |
| Duplicate mail ignored | 0 |
| Message sent again | 0 |
| Database transaction run again | 0 |

![units over time](units.png)

Commit c40723a, windows/amd64, 12 CPUs, user scale 0.03.
