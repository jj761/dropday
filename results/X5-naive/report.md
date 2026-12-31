# X5-naive

naive, 2000 buyers, 200 units: **not linearizable**: no order of the requests explains the answers (see lin.html).


| Requests | Count |
|---|---|
| Sent | 78169 |
| Checked, with repeats counted once | 3470 |
| Told "nothing free right now", which promises nothing | 0 |
| No answer, but the database shows that they happened | 1 |
| No answer, and they had no effect | 9566 |

The search took 0.0 s. Commit 643b95b.
