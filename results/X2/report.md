# X2: reservations per second with more and more workers

Each worker reserves a unit and gives it back at once. The sale has 10000 units, so they never run out.


| Variant | Workers | Reserves/s | p50 / p99 | Refused |
|---|---|---|---|---|
| single_row | 8 | 51 | 54 / 322 ms | 0 |
| single_row | 16 | 52 | 122 / 677 ms | 0 |
| single_row | 32 | 52 | 245 / 915 ms | 0 |
| single_row | 64 | 50 | 593 / 1435 ms | 0 |
| single_row | 128 | 50 | 1242 / 2245 ms | 0 |
| single_row | 256 | 49 | 2093 / 2908 ms | 88 |
| unit_rows, random start | 8 | 229 | 16 / 65 ms | 0 |
| unit_rows, random start | 16 | 253 | 26 / 76 ms | 0 |
| unit_rows, random start | 32 | 266 | 64 / 112 ms | 0 |
| unit_rows, random start | 64 | 254 | 119 / 204 ms | 0 |
| unit_rows, random start | 128 | 226 | 279 / 465 ms | 0 |
| unit_rows, random start | 256 | 274 | 486 / 598 ms | 0 |
| unit_rows, everyone starts at unit 1 | 8 | 239 | 16 / 54 ms | 0 |
| unit_rows, everyone starts at unit 1 | 16 | 277 | 24 / 72 ms | 0 |
| unit_rows, everyone starts at unit 1 | 32 | 268 | 62 / 116 ms | 0 |
| unit_rows, everyone starts at unit 1 | 64 | 245 | 117 / 281 ms | 0 |
| unit_rows, everyone starts at unit 1 | 128 | 292 | 213 / 324 ms | 0 |
| unit_rows, everyone starts at unit 1 | 256 | 284 | 456 / 581 ms | 0 |

Postgres used up to 104 % of its CPU limit.

![reserves per second](claims.png)

Commit c40723a.
