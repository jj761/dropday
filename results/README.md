# Results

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
