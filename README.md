# Drop Day

[![ci](https://github.com/jj761/dropday/actions/workflows/ci.yml/badge.svg)](https://github.com/jj761/dropday/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.27-1f6a5a)
![Postgres](https://img.shields.io/badge/Postgres-17-1f6a5a)
![Redis](https://img.shields.io/badge/Redis-7.4-1f6a5a)
[![License: MIT](https://img.shields.io/badge/license-MIT-6f9586)](LICENSE)

**A flash-sale backend that never sells the same unit twice, and the tools that try to prove it wrong.**

A flash sale puts a few thousand units in front of a huge crowd in the same second. Drop Day is the backend for such a sale, written in Go on top of Postgres. It comes with a simulated crowd, a payment provider that misbehaves, servers that get killed in the middle of the sale, and an auditor that checks every second whether anything was oversold, charged twice or lost.

[![Two shops sell to the same crowd. The naive one promises more and more units to several buyers, the final design none.](docs/media/preview.gif)](#video-walkthrough)

<p align="center"><b><a href="#video-walkthrough">Watch the 90 second walkthrough</a></b> (captions, no sound)</p>

| 946 | 0 | 0 | 8 of 8 |
|:---:|:---:|:---:|:---:|
| units promised to several buyers by the naive shop | by the final design, with the same crowd | by the final design while servers, database and payments were failing | bugs planted on purpose were noticed by the checks |

<sub>From the recorded runs in <a href="results">results</a>: 15,000 buyers and 10,000 units in each sale, on one laptop. The planted bugs ran in smaller sales.</sub>

## Quick start

You need Docker, [Go](https://go.dev/dl/) and [Task](https://taskfile.dev). The commands are the same in PowerShell and in a Linux shell.

```
git clone https://github.com/jj761/dropday
cd dropday
task up          # start everything and wait until it is healthy
task demo        # the naive shop and the final design side by side, with the same crowd
```

Open <http://localhost:8099> while the demo runs. On the left, squares turn red as units are promised to several buyers. On the right, none do.

| Command | What it does |
|---|---|
| `task demo` | Two shops, one crowd. About five minutes. |
| `task smoke` | A tiny sale with a full audit. Four to seven minutes. |
| `task bench -- X3 --scale-users 0.03` | The chaos sale, with a crowd that fits a laptop. About ten minutes. |
| `task check` | Vet, lint and unit tests. Needs Docker for the linter, but no database. |
| `task test:integration` | Tests against the real Postgres and Redis. Needs `task up`. |
| `task down` | Stops everything and keeps the data. |

The shop listens on port 8080. If that is taken, set `DD_HTTP_PORT`.

## Video walkthrough

https://github.com/user-attachments/assets/a31aee56-1d85-4c75-8aa2-e445d5038755

The video is drawn from two recorded sales with the real dashboard. It is also [in the repo](docs/media/dropday-demo.mp4) as a file to download.

| Time | What you see | What to look for |
|---|---|---|
| 0:00 | Both shops wait, then open at the same moment | 500 units and about 20,000 buyers in each |
| 0:12 | The naive shop looks at the stock first, then sells | Red squares: units that several buyers were promised |
| 0:21 | The final design, with one row per unit | The stock runs out, and every unit has one owner |
| 0:38 | The chaos sale at six times the speed | Servers are killed, the network slows down, payments go silent |
| 0:54 | The database restarts | The checks pause, and the page says so. Then they all pass |
| 1:08 | The measured results and the planted bugs | Why the checks can be trusted |

## The dashboard

One page shows everything while it happens. Red appears only when something is wrong. The pictures are drawn from two recorded sales, and a click opens them in full size.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/media/two-shops-dark.png">
  <img alt="Two shops side by side after 29 seconds. Left: 129 units promised to several buyers. Right: every unit has one owner." src="docs/media/two-shops-light.png">
</picture>

### Before the sale

Both shops wait with 500 free units. They open in the same second, for crowds of the same size.

![Two shops that are ready to open in 6 seconds, with all 500 units free](docs/media/before.png)

### How the naive shop goes wrong

Every red square is a unit that several buyers were promised. The shop still lists most of its stock as free.

| After 3 seconds | After 7 seconds | After 33 seconds |
|:---:|:---:|:---:|
| ![11 units promised to several buyers](docs/media/naive-3s.png) | ![29 units promised to several buyers](docs/media/naive-7s.png) | ![124 units promised to several buyers](docs/media/naive-33s.png) |

### Both shops in full, at the same second

<table>
<tr><th>The naive shop</th><th>The final design</th></tr>
<tr>
<td width="50%" valign="top" align="center"><img alt="The naive shop with all its parts: 129 units promised to several buyers, 789 problems, and two of them explained" src="docs/media/naive-card.png"></td>
<td width="50%" valign="top" align="center"><img alt="The final design with all its parts: 500 of 500 units taken, and every check passes" src="docs/media/final-card.png"></td>
</tr>
</table>

| Part | What it tells you |
|---|---|
| The line on top | The answer in one sentence: does every unit have one owner? |
| Stock | One square for each unit, or for 20 units in a large sale |
| Checks | What the auditor found in its last look, about once a second |
| Units taken over time | Reserved and sold units since the opening |
| Live crowd | How many buyers are there, what they were told, and the latest answers |
| See the exact problems | Which unit and which orders are wrong. It is there only if something is |

### The chaos sale

Here 10,000 units are sold while servers, network, cache, payments and the database fail on purpose.

![The chaos sale after about a minute: units taken over time, the live crowd, and a list of what was broken on purpose](docs/media/chaos.png)

<table>
<tr>
<td width="58%" valign="top"><b>The chart</b> has a small red mark for each break. Point at it to read the numbers of that second.<br><br><img alt="Units taken over time. The pointer shows 55 seconds: 7,162 reserved, 468 sold" src="docs/media/chaos-curve.png"></td>
<td width="42%" valign="top"><b>The crowd</b> with its latest answers.<br><br><img alt="7,511 buyers here now, 2,242 requests a second, and the last five answers" src="docs/media/chaos-crowd.png"></td>
</tr>
</table>

**The database is away.** The page does not pretend to know more than it does. It says how old its numbers are.

![The banner reads: No new check for 27 s](docs/media/quiet.png)

**Everything that was broken,** and how long each server and connection took to come back.

![18 breaks between second 11 and second 120: killed servers and workers, a slow database connection, restarts of the cache and the database, and a silent payment provider](docs/media/chaos-breaks.png)

**After the sale.** No unit is on hold any more, and every check still passes.

![Six minutes after the opening: 1,396 units sold, none reserved, 8,604 free, every check passes](docs/media/chaos-end.png)

### Dark, small and empty

The page follows the light or dark setting of your system, and a button switches it.

![The chaos sale in the dark theme](docs/media/chaos-dark.png)

<table>
<tr><th>On a phone</th><th>The list of breaks on a phone</th></tr>
<tr>
<td width="50%" valign="top" align="center"><img alt="The naive shop on a phone" src="docs/media/phone.png" width="320"></td>
<td width="50%" valign="top" align="center"><img alt="What was broken on purpose, on a phone" src="docs/media/phone-breaks.png" width="320"></td>
</tr>
</table>

Without a sale, the page says how to start one.

![No sale is running. The page offers the two commands to start one](docs/media/no-sale.png)

## The problem

Selling the last unit once is easy with one buyer. It gets hard when thousands press the button together and machines fail at the same time:

- **Overselling.** Two requests read "1 left" and both take it.
- **Double charges.** A payment request times out, is sent again, and both go through.
- **Lost stock.** A server dies after a unit was reserved, and nobody can ever buy it.
- **Money without goods.** The payment succeeds, but only after the unit has gone back on sale.

The same crowd can be sent against three ways to sell a unit:

| Strategy | Idea | Result |
|---|---|---|
| `naive` | Read the stock, then write it back. | Sells the same unit to several people. It is here to show the problem. |
| `single_row` | One counter that everybody locks. | Correct, but every buyer waits in one line. |
| `unit_rows` | One row per unit. A buyer takes any row that nobody else is holding (`FOR UPDATE SKIP LOCKED`). | Correct, and buyers do not wait for each other. |

## How it works

```mermaid
flowchart LR
  crowd([Simulated crowd]) --> lb[HAProxy] --> shop[Shop, 3 servers]
  shop --> net{{Toxiproxy<br>breaks the network}}
  worker[Workers, 2] --> net
  net --> pg[(Postgres<br>the only truth)]
  net --> redis[(Redis<br>hints only)]
  net --> pay[Payment provider<br>misbehaves on purpose]
  pay -- webhooks --> lb
  worker --> mail[Mail service]
  pg -. read by .-> auditor[Auditor]
  pay -. read by .-> auditor
  auditor --> page([Dashboard])
```

- **Postgres is the only truth.** Redis holds a hint that can say "nothing left" early, which keeps most of the crowd away from the database. A wrong hint costs a retry, never a wrong sale.
- **A repeated request gets the stored answer.** The answer is saved under the buyer's key in the same transaction as the reservation.
- **The payment key follows from the order.** However often a payment is created, the provider makes at most one.
- **Webhooks and the reconciler use one function** to apply a payment result, so lost, repeated and late webhooks all end in the same state.
- **If the provider is silent at the deadline, the unit goes back on sale.** Should the payment turn out to have worked, the money is refunded automatically.
- **Mail and refunds go through an outbox** that is written with the order, so a crash cannot lose them.
- **No background job has a leader.** Any worker can be killed at any time.

## How do we know that it is correct?

1. **An auditor** checks [eight invariants](docs/INVARIANTS.md) from outside, some of them every second during the sale. It compares the shop with the payment provider's own books and with everything the buyers were told.
2. **Chaos.** Experiment X3 kills a server every ten seconds, restarts the database and the cache, slows the network down and silences the payment provider, all during one sale.
3. **An order check.** Experiment X5 records every request and lets the [Porcupine](https://github.com/anishathalye/porcupine) checker look for an order that explains all answers.
4. **Planted bugs.** A checker that never fails proves nothing. Experiment X6 switches on eight bugs, one at a time, and a checker has to notice each.

## Results

Every number here comes from a recorded run in [results](results). Runs in which the measuring tools were the bottleneck are not used. The pictures and the video show other runs of the same sales, so their numbers differ. [EXPERIMENTS](docs/EXPERIMENTS.md) explains the method and its limits.

![Four results: units promised twice, contention, violations during the chaos sale, and its money](results/headline.png)

- With the same crowd, the naive shop promised up to 946 units to more than one buyer. The other two never did.
- The final design made 276 reservations per second in the first 30 seconds, the counter row 75.
- In the chaos sale, 532 audits found nothing wrong, and nobody was charged twice. 148 payments that came too late were sent back.
- On one laptop most requests are still told to come back in a moment: 68.5 % for the final design in X1, 94.1 % for the counter row. Each sale was measured once, and the speeds only compare the designs with each other.

### Every run as a chart

In the charts over time, green is free, blue is reserved, and red counts the units that several buyers hold at once.

| The naive shop | One counter that everybody locks |
|:---:|:---:|
| ![X1-naive: the red line climbs to 946](results/X1-naive/units.png) | ![X1-single_row: the red line stays at zero](results/X1-single_row/units.png) |
| **The final design** | **Contention, by number of workers** |
| ![X1-unit_rows: all units are taken, and the red line stays at zero](results/X1-unit_rows/units.png) | ![X2: reservations per second for 8 to 256 workers](results/X2/claims.png) |
| **The chaos sale** | **Payments that fail and go silent** |
| ![X3: the red line stays at zero](results/X3/units.png) | ![X4: 2,000 units, and the red line stays at zero](results/X4/units.png) |

<details>
<summary><b>All tables</b>: sales, order check, contention and planted bugs</summary>

<!-- results:begin, written by `task report:final` -->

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

<!-- results:end -->

</details>

## Find your way around

| Read | To learn |
|---|---|
| [ARCHITECTURE](docs/ARCHITECTURE.md) | The programs, one purchase step by step, and the order states |
| [DESIGN](docs/DESIGN.md) | Why it is built this way, and what was given up |
| [INVARIANTS](docs/INVARIANTS.md) | What the auditor checks, and how |
| [EXPERIMENTS](docs/EXPERIMENTS.md) | How the runs are measured, and when one does not count |
| [API](docs/API.md) | The HTTP interface of the shop |

| Folder | Holds |
|---|---|
| `cmd` | One small `main` for each program: shop, auditor, fakes, swarm, bench, report |
| `internal` | The code, with `inventory`, `orders` and `payments` at its heart |
| `experiments` | The sales, crowds and faults, as YAML |
| `deploy` | Docker Compose and the settings of Postgres, HAProxy, Toxiproxy and Prometheus |
| `results` | The recorded runs behind every number above |

## Limits

- One Postgres. Sales could be spread over several, because no transaction spans two sales.
- One unit per person and sale.
- The order check covers a few thousand requests, not a whole sale.
- Everything was measured on one laptop that ran the crowd, the shop and the database together, so the speeds compare designs with each other and say little about real servers.
- There are no real logins, payments or mails.

## Roadmap

Nothing here is started. The order is by how much it would help.

1. **A waiting room** in front of the shop, which lets in only as many buyers as it can serve. In the unit_rows run of X1, 68.5 % of the requests were told to come back in a moment.
2. **Measure on separate machines,** with the crowd, the shop and the database apart, each experiment several times, and the 500,000 buyers that the experiments are written for.
3. **Find the limit of one Postgres.** In X2 it used all of the processor time it was given. The next question is what a reservation spends that time on.
4. **Several Postgres servers,** with each sale on one of them.
5. **More than one unit per person.** The sale already has a field for the limit, but only 1 is accepted.
6. **An order check that includes payments.** It covers reserving and cancelling so far.

## License

[MIT](LICENSE)
