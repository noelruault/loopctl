# Contributing

## Layout

- `cmd/loopctl`: the command line. `cmd/loop-runner`: the process behind one running loop. `cmd/loopsim`: the benchmark.
- `internal/loop`: configuration, process control, reports, and the templates `loopctl init` writes.
- `internal/runner`: the run loop, the agent adapters and the simulator.

## Checks

`make check` runs vet, gofmt and the tests, and CI runs the same. `make build` puts the binaries in the checkout; a `loops/` directory beside them is then used instead of `~/.loopctl`.

## Rules

- **Tests never run an agent CLI, signal a real process or sleep.** Every effect sits behind an interface (`executor`, `clock`, `netProbe`, `pauser`, `prober`); inject a fake as the existing tests do.
- **The benchmark scenario is frozen.** `StandardScenario()`, `FaultSchedule()` and the simulated prices do not change, or old results stop being comparable. CI fails when the baseline moves off `cost_usd: 13.8`.
- **Cycle output sorts into limit, transient or normal, in that order.** A provider's own throttle is not the user's usage limit. The patterns and their labelled strings live in [router](https://github.com/noelruault/router); a new pattern needs a string a CLI really printed.
- **loopctl never changes login by itself.** A usage limit is waited out.
- **An agent CLI is an adapter.** `PROVIDER` picks an executor, a decoder and a "did no work" test when the runner is built; the run loop does not know which one it has.
- **Never invent a price.** A provider that reports no cost is recorded as zero, because the budget guard acts on that number.
- **The ticket rules exist twice**, in `scripts/loop-next.sh` (written by `init`) and in the runner's routing. `selectorparity_test.go` fails when they disagree.
- **Process patterns end in a space** (`loop-runner <name> `), so `app` never matches `app-two`.

Dependencies are vendored: after `go get`, run `go mod vendor`.
