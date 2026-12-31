# X5-unit_rows

unit_rows, 2000 buyers, 200 units: **linearizable**: one order of all requests explains every answer.


| Requests | Count |
|---|---|
| Sent | 13703 |
| Checked, with repeats counted once | 1193 |
| Told "nothing free right now", which promises nothing | 2482 |
| No answer, but the database shows that they happened | 2 |
| No answer, and they had no effect | 8662 |

The search took 0.0 s. Commit 643b95b.
