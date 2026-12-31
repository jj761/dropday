# Results

| Sale | Buyers | Units | Paid | Most units oversold at once | Charged twice | Broken invariants at the end | Reserves/s in the first 30 s | Successful reserve p50 / p99 |
|---|---|---|---|---|---|---|---|---|
| X1-unit_rows (unit_rows) | 15000 | 10000 | 6556 | 0 | 0 | 0 | 276 | 872 / 3584 ms |

| Order check | Requests checked | Linearizable |
|---|---|---|
| X5-unit_rows | 1193 | yes |
| X5-naive | 3470 | no, as expected |

No valid run yet: X1-naive, X1-single_row, X3, X4, X2, X6.
