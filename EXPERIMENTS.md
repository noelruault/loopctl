# Experiments

How the defaults were chosen: a fixed workload, one set of metrics, keep what wins, record what loses.

## Harness

`go run ./cmd/loopsim` drives the real run loop through fake effects over a frozen scenario of 12 tickets, difficulty 1 to 5, with three priced models. It is free and calls no model. The prices are simulated, so read every result as a ratio between configurations.

Rules: the scenario is never edited, a run must ship all 12 tickets to count, and the primary metric is `cost_usd`, then `sim_hours`, then `wasted_cycles`.

Single-worker runs are deterministic. Runs with `-workers` depend on goroutine scheduling and vary, so they are given as the range over several runs.

## Cost

| Flags | Cost | Simulated hours | Wasted cycles |
|---|---|---|---|
| none (strongest model) | $13.80 | 1.56 | 0 |
| `-routes "1-2:haiku,3-4:sonnet,5:opus"` | $4.13 | 0.98 | 0 |
| `-model sonnet -safe-mode` | $4.94 | 1.40 | 1 |
| `-routes "1-2:haiku,3-4:sonnet" -model sonnet -safe-mode` | $3.59 | 1.15 | 1 |
| `-workers 4 -claims` | $13.80 to $14.40 | 0.45 to 0.56 | 0 to 3 |
| `-routes "1-2:haiku,3-4:sonnet,5:opus" -workers 4 -claims` | $7.59 to $8.86 | 0.45 to 0.63 | 3 to 6 |
| `-model haiku` | never finishes | | |

- **Routing by difficulty: adopted.** The author of the backlog marks each ticket `[d1]` to `[d5]` and the runner picks the model. It is the largest saving and wastes nothing, but it needs the marks.
- **Safe mode: adopted, off by default.** After a failed gate, one cheap cycle splits the ticket instead of retrying it at full price. It needs no marks.
- **Several workers with file-based claims: simulator only.** It finishes about three times faster at roughly the same cost. With routing it costs about twice as much as one worker, because collisions waste cycles. Real loops get [parallel lanes](README.md#parallel-lanes) instead.
- **Slowing down as spending rises: rejected.** It reached $5.52 with 4 wasted cycles. It finds out a ticket's difficulty by failing at it, which routing and safe mode both avoid.

`loopctl init` pins the strongest model rather than a routed table, because the simulator scores cost and cannot score a wrong decision. Set `ROUTES` when your tickets are specified well enough for cheaper models.

## Reliability

The cost scenario has no provider failures, so two more modes cover them.

`-classify` scores the classifier that decides between "carry on", "wait for the reset" and "back off and retry" against labelled messages, most of them exact strings from the agent CLIs. `-faults` replays the scenario with a fixed schedule of overloads, throttles, usage limits and dropped connections.

| | Two-way classifier | Three-way classifier |
|---|---|---|
| `-faults` cycles (13 is the clean run) | 153 | 13 |
| `-faults` pauses that need a person | 46 | 0 |
| `-faults` simulated hours | 2.78 | 3.07 |

- **The simulated hours went up, and that is correct.** The loop now sleeps through a limit instead of calling the provider again and again.
- **Cost did not move** ($13.80 in both), because a failed call reports no usage. A benchmark that only watches cost cannot see this kind of failure.
- **Known gap.** `-classify` reads 45 of 53 messages correctly. The 8 it misses are fatal errors, such as a bad key or no credit, which it treats as normal output. The guard against repeated fast cycles then parks the loop after three. No message in a class the loop acts on is missed.

The two-way column was measured before the change and cannot be reproduced from this repository.

Sorting errors three ways, and refusing to read a bare number as an HTTP status, follow the design of [kimchi](https://github.com/getkimchi/kimchi) (Apache-2.0, CAST AI). No code was copied. Its circuit breaker, which gives up after repeated failures, was rejected: a loop's job is to outlast an outage.

## How far the simulator is from real loops

`-calibrate` compares the simulator's cycle length, 7 to 19 turns, with 865 paid cycles from ten real loops:

| Loop | Cycles | Median turns | 90th percentile | Longest |
|---|---|---|---|---|
| loop-a | 391 | 13 | 17 | 59 |
| loop-b | 90 | 28 | 67 | 99 |
| loop-c | 84 | 22 | 37 | 73 |
| loop-d | 63 | 45 | 77 | 173 |
| loop-e | 55 | 32 | 40 | 61 |
| loop-f | 52 | 28 | 41 | 62 |
| loop-g | 50 | 52 | 116 | 192 |
| loop-h | 33 | 31 | 51 | 94 |
| loop-i | 25 | 69 | 139 | 232 |
| loop-j | 22 | 70 | 100 | 104 |

Nine of ten loops have a median cycle longer than the simulator's longest. Comparisons between configurations still hold, because the same error applies to both sides. Absolute numbers do not.

## Reading less

`-context` takes eleven recorded cycles, split as described in [EFFICIENCY.md](EFFICIENCY.md), and computes how much cache read each idea would have removed:

| Idea | Average | Worst cycle | Best cycle |
|---|---|---|---|
| Slice documents (`docs-slice.sh`) | 17.7% | 8.4% | 29.8% |
| Trim the prompt by 30% | 11.1% | 9.0% | 16.2% |
| Halve command output | 10.2% | 3.5% | 14.5% |
| All three | 39.0% | 25.7% | 46.3% |

These are projections. They say what would have been removed, not whether the cycle would still have shipped.

## The cost of loopctl itself

`make bench` times the code around the agent call. Medians of 5 on an Apple M5 Pro with Go 1.26.4, on a machine that was also running a loop:

| Step | Input | Time |
|---|---|---|
| Pick the model | 94 tickets, 588 shipped | 0.29 ms |
| Classify the output | 33 KB | 10.6 ms |
| Check the budget | 588 ledger records | 1.09 ms |
| Append to the ledger | 1 record | 2.64 ms |
| Whole sequence, once per cycle | | 17.1 ms |

A cycle lasts minutes, so there is nothing here worth optimising. The only repeated cost is `loopctl <name> watch`, which reads the transcript again every second: 14 ms for a typical 5.7 MB file.
