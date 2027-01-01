# X4

| Strategy | Buyers | Units | Most units oversold at once | Audits with violations | Reserves/s in the first 30 s | Time until no unit was free | Reserves/s until then | Successful reserve p50 / p99 | Busy answers | No answer |
|---|---|---|---|---|---|---|---|---|---|---|
| unit_rows | 15000 | 2000 | 0 | 0 of 464 | 59 | 9.1 s | 220 | 938 / 4264 ms | 42.2 % | 0.0 % |

The run is valid and gave the expected result.

Final audit of I1, I2, I3, I4, I5, I6, I7: 0 violations, 1176 orders paid, 0 charged twice.

| Recovery path | Times needed |
|---|---|
| Hold ran out | 5833 |
| Order cancelled by the buyer | 120 |
| Repeated request answered from its key | 114 |
| Buyer told that they already have an order | 30 |
| Request turned away as busy | 144110 |
| Duplicate webhook ignored | 307 |
| Lost webhook made up for by asking | 409 |
| Payment created, but its answer lost | 267 |
| Payment that was never created | 2065 |
| Payment cancelled at the deadline | 0 |
| Unit released while the provider was silent | 1496 |
| Late payment refunded | 90 |
| Duplicate mail ignored | 0 |
| Message sent again | 194 |
| Database transaction run again | 0 |

![units over time](units.png)

Commit c40723a, windows/amd64, 12 CPUs, user scale 0.3.
