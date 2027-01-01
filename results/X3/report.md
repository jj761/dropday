# X3

| Strategy | Buyers | Units | Most units oversold at once | Audits with violations | Reserves/s in the first 30 s | Time until no unit was free | Reserves/s until then | Successful reserve p50 / p99 | Busy answers | No answer |
|---|---|---|---|---|---|---|---|---|---|---|
| unit_rows | 15000 | 10000 | 0 | 0 of 532 | 223 | never | - | 814 / 2599 ms | 85.4 % | 0.0 % |

The run is valid and gave the expected result.

Final audit of I1, I2, I3, I4, I5, I6, I7: 0 violations, 1856 orders paid, 0 charged twice.

| Recovery path | Times needed |
|---|---|
| Hold ran out | 6037 |
| Order cancelled by the buyer | 218 |
| Repeated request answered from its key | 74 |
| Buyer told that they already have an order | 58 |
| Request turned away as busy | 139964 |
| Duplicate webhook ignored | 600 |
| Lost webhook made up for by asking | 247 |
| Payment created, but its answer lost | 108 |
| Payment that was never created | 1908 |
| Payment cancelled at the deadline | 21 |
| Unit released while the provider was silent | 823 |
| Late payment refunded | 148 |
| Duplicate mail ignored | 134 |
| Message sent again | 363 |
| Database transaction run again | 233 |

![units over time](units.png)

Commit c40723a, windows/amd64, 12 CPUs, user scale 0.03.
