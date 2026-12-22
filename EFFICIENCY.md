# Where the tokens of a long cycle go

[EXPERIMENTS.md](EXPERIMENTS.md) measures which model should run a ticket. This page is about the other half of the bill: what a cycle reads. The measurements come from the usage ledgers and transcripts of real loops, 859 cycles in total. They describe those loops, not every project.

## Every token is paid for again on every later turn

An agent turn re-sends the whole conversation, mostly as cache reads. So the cache read of a cycle has an exact shape:

```
total cache read = base × turns + Σ (tokens added × turns remaining after they were added)
```

`base` is the prompt. The rest is what tool results add along the way. On one 360-turn cycle this predicted the recorded total within 0.5%.

A build log of 10k tokens pasted at turn 20 of 360 costs 3.4M tokens of cache read by the end. Cutting 5k tokens from the prompt saves 1.8M on the same cycle.

## No single fix fits every cycle

| Cycle | Command output | Prompt | File reads |
|---|---|---|---|
| 360 turns | 34% | 26% | 21% |
| 117 turns | 27% | 47% | 26% |

The prompt grows with the number of turns and the accumulated results grow faster than that. Short cycles are dominated by the prompt, long ones by what the tools returned.

`loopctl observations` reads this split for cycles that cost far more than usual and names the matching fix: trim the prompt, send command output to a file and read its tail, or read a slice of a document instead of all of it.

## Volume is a signal, share is not

"99% of this cycle's tokens were re-read context" sounds alarming and means nothing. The median cycle was 98.3% cache read, and every one of the 859 was above 50%. What separates an expensive cycle is its volume against the same loop's median. loopctl flags a cycle at twice the median, with a floor of $1, which picked out 12.3% of them.

## Longer cycles are slightly cheaper per unit of work

Cache read grew as `turns^1.63`, but cost grew only as `turns^0.87`, because a cache read is much cheaper than a fresh token. By that fit one 60-turn cycle costs 1.83 times a 30-turn cycle, against 2.00 times for two separate ones, before counting the project files the second one has to read again. This is why tickets are dispatched in groups. The fit covers cycles of up to about 60 turns.

## Reading slices of long documents

A loop keeps its findings, handoffs and reviews in Markdown files that grow with every group. `loopctl init` installs `scripts/docs-slice.sh`, which prints only the sections that belong to the tickets in hand:

```bash
bash scripts/docs-slice.sh index findings        # headings with their line numbers
bash scripts/docs-slice.sh findings t-03 t-04    # those tickets' sections, original line numbers kept
```

- On one real set of documents a cycle's reading dropped from 403,312 to 98,414 bytes (−75.6%), and every line was still reachable through some ticket.
- Over eleven other cycles that would have removed 17.7% of all cache read. That is a projection from recorded cycles, not a before-and-after test.

Two things that look like good ideas and are not:

- **Splitting the documents into one file per ticket.** It breaks every `findings.md:223` citation elsewhere.
- **Shortening `built.md`.** The ticket selector reads the ids in it, so a shortened line can send finished work out again.

## What not to cut

The green gate at every commit, the review inside the cycle, and the record of what was tried and failed all cost tokens on purpose. A cheaper loop that ships wrong work is not cheaper.
