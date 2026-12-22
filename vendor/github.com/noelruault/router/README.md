# router

router works through a markdown checklist with [Claude Code](https://claude.com/claude-code), one item at a time, and picks the Claude model for each item from how hard it is. You set which model takes easy, medium and hard work, and a command that must pass before an item counts as done. Every run records what it cost.

It is a command-line tool and a Go library. [loopctl](https://github.com/noelruault/loopctl) uses the library for loops that run unattended; the command is for a plan you want finished while you watch.

This is an independent project. It is not affiliated with or endorsed by Anthropic.

## Install

You need Go 1.26 or newer, and Claude Code installed and logged in for real runs.

```sh
go install github.com/noelruault/router/cmd/router@latest
```

## First run, without spending anything

The repository has a stand-in for the `claude` command that makes no network call. Copy the example out of the checkout and run it:

```sh
git clone https://github.com/noelruault/router
cp -R router/examples /tmp/router-demo && cd /tmp/router-demo
export PATH="$PWD/fake-claude:$PATH"

router run plan.md -routes "1-2:haiku,3-4:sonnet,5:opus" -dry
router run plan.md -routes "1-2:haiku,3-4:sonnet,5:opus" -gate "ls *.txt"
```

The first command prints the model each item would use and runs nothing. The second prints one line per item, with the costs invented by the stand-in:

```
$0.01 · 3 turns · 1.5k tok (cache read 45.0k, create 0) · 0m00s · greet
$0.01 · 3 turns · 1.5k tok (cache read 45.0k, create 0) · 0m00s · parse
$0.01 · 3 turns · 1.5k tok (cache read 45.0k, create 0) · 0m00s · queue
all items done
```

`plan.md` now has every box ticked, and `plan.usage.jsonl` has one record per item. Open a new terminal before a real run, so that the stand-in is no longer on your `PATH`.

## A real run

Read [Safety](#safety) first. Write a checklist in the directory where the work should happen:

```markdown
- [ ] `fix-typo` [d1] Fix the spelling of "recieve" in README.md.
- [ ] `add-flag` [d3] Add a -version flag that prints the module version, with a test.
```

```sh
router run plan.md -routes "1-2:haiku,3-4:sonnet,5:opus" -gate "go test ./..." -budget-usd 5
```

- `[d1]` to `[d5]` is the difficulty, and `-routes` maps it to a model. Items without a marker are marked first by one cheap cycle; `-no-triage` skips that.
- Each open item is one `claude -p` cycle, run in the checklist's directory. Items run from top to bottom.
- An item is done when Claude reports no error and the `-gate` command exits 0. Only then is its box ticked.
- A failure stops the run with exit code 1, and running it again continues from that item. `-escalate` first retries the item once, one difficulty band higher.
- `-max 1` runs a single item, which is a good way to start.

`router help` has every flag. `router agent` prints a guide you can give to a coding agent so that it writes plans router can run.

## Safety

- **By default router runs Claude with `--dangerously-skip-permissions`.** Claude can then run any command and change any file your user can, without asking. Use it on work you can throw away or restore, under version control, and preferably in a container or as a separate user.
- **The checklist is a set of instructions.** Do not run a plan you have not read.
- **The gate is a shell command that runs code Claude has just written**, with your environment.
- **It spends real money or plan usage.** `-budget-usd` is checked before each cycle and not during one, so the last cycle can go over it. If a cycle's cost cannot be read or recorded, a run with a budget stops. A cycle has no time limit.

### `-isolated-worker` is not a sandbox

This flag is for programs that already run router inside a boundary of their own.

- It turns off your Claude customizations with flags to `claude`, passes the login through a file descriptor, and removes the known Claude login variables from the gate's environment. Every other environment variable still reaches both Claude and the gate.
- Claude, the gate and router run as the same user, so code the model writes could still read another process's data.
- Whoever runs it must supply the real boundary: a container or a separate user, with a minimal environment and a short-lived token.

## Does routing save money?

Sometimes. It depends on how mixed the plan is. These are small measurements with real Claude cycles on two Go plans in this repository; an item counts as accepted when it passes tests that Claude never saw.

| plan | routed | one model for everything |
|---|---|---|
| [`hardgo`](eval/workloads/hardgo), 4 items, one that Haiku failed in both tries | **$1.69, 4 of 4** (added up from per-item runs, with the best model picked for each item) | Sonnet $2.35, 4 of 4; Haiku $0.49, 2 of 4 |
| [`tinygo`](eval/workloads/tinygo), 5 easy items | $1.39, 5 of 5 | Haiku **$0.35**, 5 of 5; Sonnet $1.48, 5 of 5; Opus $1.93, 5 of 5 |

On the mixed plan the best possible routing cost 28% less than Sonnet alone. On the easy plan it cost four times more than Haiku alone. Each number comes from one or two runs, so treat them as directions. The table suggested in [REFERENCES.md](REFERENCES.md) is not that best routing: on `hardgo` it would cost at least $2.11. `-escalate` has not been measured.

The runs are logged in [eval/EXPERIMENTS.md](eval/EXPERIMENTS.md), with raw records in [eval/results](eval/results). [eval/README.md](eval/README.md) explains how to repeat them, which costs money.

## Library

```sh
go get github.com/noelruault/router
```

- `ParseRoutes("1-2:haiku:low,3-4:sonnet,5:opus:high")` returns a table; `Lookup(d)` gives the model and effort for a difficulty.
- `ParseEnvelope` reads the output of `claude -p --output-format json`: cost, tokens, turns, models used and the result text.
- `Classify` tells a usage limit from a provider fault and from ordinary output.
- `AppendLedger`, `SumLedger` and `SummarizeOutcomes` write and read the cost records.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE). The difficulty rubric is adapted from [Kimchi](https://github.com/getkimchi/kimchi) by CAST AI Group, Inc., under the Apache License 2.0; see [NOTICE](NOTICE) and [LICENSE-Apache-2.0.txt](LICENSE-Apache-2.0.txt).
