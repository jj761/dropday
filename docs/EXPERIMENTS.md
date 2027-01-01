# Experiments

## Method

One command, `task bench -- <name>`, carries out an experiment from `experiments/<name>.yaml`:

1. Start the stack with fixed limits for processor and memory (`docker-compose.bench.yml`).
2. Create a sale that opens a few seconds later, and set the faults of the payment provider.
3. Send the crowd. Each simulated buyer arrives at a planned moment, whether or not the shop keeps up. Latency counts from the moment a request is sent; how late requests were sent is measured separately.
4. Kill, restart and slow things down as planned.
5. End all faults, wait until nothing is open, and run the final audit.
6. Write `result.json`, `report.md` and a chart.

A run is **invalid**, whatever it shows, if

- requests were sent more than 100 ms late (p99),
- HAProxy, Toxiproxy or the crowd simulator used more than 85 % of its processor limit, since the tool may then have been the bottleneck,
- a container ran out of memory, or
- the code had uncommitted changes.

`task report:final` copies the newest valid run of each experiment to `results/` and leaves the others out.

## The experiments

| | Question | Setup |
|---|---|---|
| X1 | What does each strategy do with the same crowd? | No faults, 10,000 units |
| X2 | How many reservations per second can each design make when more and more buyers want one at once? | 8 to 256 workers that reserve and cancel; units never run out |
| X3 | Does anything break when everything fails? | A server killed every 10 s, two workers killed, Redis and Postgres restarted, 100 ms extra network delay for 20 s, 30 s without a payment provider |
| X4 | Is the money right when the provider is unreliable? | 20 % of answers lost, 30 % of webhooks lost, 30 % repeated, two minutes of silence |
| X5 | Could all answers have come from a shop that serves one request at a time? | 200 units, reserve and cancel, servers killed every 5 s |
| X6 | Do the checkers notice real bugs? | Eight planted bugs and a control run |

## Machine

One Windows laptop with 16 GB of memory. Docker got 11 processors and 11 GB. The crowd, the shop and the database share it, so the speeds are only good for comparing the designs with each other.

## Crowd size

The experiments are written for 500,000 buyers in 60 seconds. The laptop cannot send that many requests on time, so the crowd is scaled down with `--scale-users`. The number of buyers in the results is the number that took part. Whether an invariant holds does not depend on this number, but a larger crowd gives a mistake more chances to show.

## What X2 showed

- The counter row stays at about 50 reserves per second, with 8 workers as with 256. More workers only wait longer: the median rose from 54 ms to 2.1 s.
- One row per unit reached 226 to 292 per second, about five times as much. It does not grow with more workers either, because Postgres already used all of its processor limit.
- Starting at a random unit did not help. Everyone starting at unit 1 was slightly faster in five of the six comparisons, but each number comes from one run of 10 seconds, which is too little to call that a difference.
