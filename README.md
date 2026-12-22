# loopctl

loopctl runs a coding agent over a backlog, one fresh session at a time, until the backlog is empty.

You write a spec and a list of tickets in your repository. loopctl starts `claude -p` on them again and again. Each run (a *cycle*) builds a few tickets, runs your checks, reviews its own diff, commits and ends. The next cycle starts with a clean context and picks up from the committed files. Between cycles loopctl waits out usage limits and outages, records what everything cost, and parks the loop when it stops making progress.

It is for people who already use a coding agent from the terminal and have work that splits into small, testable tickets: a port, a migration, a test suite, a well-specified feature. It is a poor fit when you cannot say how a machine would check the result.

loopctl is an independent project. It is not affiliated with, endorsed by or supported by Anthropic or OpenAI. You bring your own account, and your use of it stays subject to your provider's terms.

**Read [Safety](#safety) before your first real run.** Cycles run with the agent's permission prompts turned off.

## Requirements

- macOS or Linux, with `git`, `bash`, `pgrep` and `ps`.
- Go 1.26 or later, only if you install without Homebrew.
- [Claude Code](https://docs.anthropic.com/en/docs/claude-code) as `claude` on your `PATH`, logged in. The [Codex CLI](https://github.com/openai/codex) also works, see [Running on codex](#running-on-codex).
- `timeout` or `gtimeout` on your `PATH`. Most Linux systems have it; on macOS, `brew install coreutils` if `command -v timeout gtimeout` prints nothing. Without it loopctl still runs, but `CYCLE_TIMEOUT` is not enforced.

## Install

With Homebrew, which also installs `coreutils` for the `timeout` command on macOS:

```bash
brew install noelruault/tap/loopctl
```

Or with Go, into `$(go env GOPATH)/bin`, which has to be on your `PATH`:

```bash
go install github.com/noelruault/loopctl/cmd/...@latest
```

You get:

- `loopctl`: the command you use.
- `loop-runner`: the process behind each running loop. `loopctl` starts it for you; keep the two in the same directory.
- `loopsim`: the benchmark, not needed to run loops and not part of the Homebrew install.

Loop configurations live in `~/.loopctl`. Set `LOOPCTL_HOME` to use another directory.

## Your first loop

This makes a small repository with two tickets and runs one cycle on it.

1. Create the repository and a branch for the loop. The loop is the only writer on that branch.

   ```bash
   mkdir hello && cd hello
   git init -b main && git commit --allow-empty -m "Start"
   git switch -c hello
   ```

2. Scaffold the loop.

   ```bash
   loopctl init hello --target "$PWD" --branch hello
   ```

   ```
   loop 'hello' ready.
     1. Fill docs/hello/spec.md (goal + GREEN GATE commands + DoD) and backlog.md (real tickets) in ~/hello.
     2. Run one cycle: loopctl hello start 1   (without a number it runs until the backlog is empty)
     Control: loopctl hello {status|log|pause|resume|stop}
   ```

   `init` adds `docs/hello/` and `scripts/` to the repository and commits them. **If the repository has a remote called `origin`, it also pushes the branch.** Use `--dry-run` to see the plan first.

3. In `docs/hello/spec.md`, say what you are building and put the commands that must pass under "Green gate", for example `sh test.sh`. In `docs/hello/backlog.md`, replace the example ticket with real ones and keep `final-dod` last:

   ```
   - [ ] `t-01-greeting` [d1] — print "hello, <name>" + `sh hello.sh Ana` prints "hello, Ana" + a test.
   - [ ] `t-02-default` [d1] — no argument greets "world" + `sh hello.sh` prints "hello, world" + a test.
   ```

   Then `git commit -am "Fill the backlog"`.

4. Set a spending cap: uncomment `LOOP_BUDGET_USD` in `~/.loopctl/loops/hello.loop` and pick a number.

5. Run one cycle and look at it.

   ```bash
   loopctl hello start 1
   loopctl hello status
   ```

   ```
   ○ hello stopped
     progress: 2/3 shipped · 1 open · cycle 1 this run
     ledger:   ~/hello/docs/hello/built.md
     tokens:   1.5k fresh · 45.0k cache read · 1 cycles · 1.5k/cycle
     last:     1.5k tok (cache 45.0k) · 3 turns · 0m02s · shipped t-01-greeting t-02-default
     log:
       2026-12-22 11:49:53 [Hello] [default] cycle 1/1 — building next ticket
       2026-12-22 11:49:56 [Hello] [default] cycle 1 done in 3s — 1.5k tok (cache 45.0k), 3 turns — shipped t-01-greeting t-02-default
       2026-12-22 11:50:01 [Hello] done after 1 cycle(s)
     start: loopctl hello start
   ```

6. Read the commits. If you like what you see, let it finish with `loopctl hello start 5`. It stops by itself when the agent reports `backlog empty`.

The output above comes from a real run of loopctl against [`examples/fake-claude`](examples/fake-claude/claude), a stand-in script that calls no model, with the paths shortened. A real cycle takes minutes and uses far more tokens. To rehearse for free the same way, clone this repository and put that directory first on your `PATH`:

```bash
PATH="/path/to/loopctl/examples/fake-claude:$PATH" loopctl hello start 1
```

## Safety

**What a loop can do.** Every cycle runs `claude -p --dangerously-skip-permissions` (or `codex exec --dangerously-bypass-approvals-and-sandbox`). Nobody approves its commands. It can run anything your user can run: edit or delete files outside the repository, use the network, and use any credential it can find. The branch, the green gate and the rules in the prompt are instructions to the model, not a sandbox.

- Run it in a container, a virtual machine or a separate user account, with only the credentials the work needs.
- Use a dedicated branch and protect your main one. The scaffolded prompt pushes the loop's branch to `origin` when that remote exists.
- Treat the text a loop reads (tickets, reference code, web pages) as able to steer it.
- Read the diff before you merge. The in-cycle review is the same model checking its own work.

**How to stop it.**

| Command | Effect |
|---|---|
| `loopctl <name> stop` | Ends the runner and the running cycle: SIGTERM, then SIGKILL if something survives. Uncommitted work stays in the tree. |
| `loopctl <name> pause` / `resume` | Freezes the processes and continues them later. |
| `loopctl <name> start N` | Runs at most N cycles. |
| `loopctl` | Lists every loop and its state, so you can check that nothing is running. |

A started loop keeps running after you close the terminal. On macOS it also holds off idle sleep while it runs.

**What it costs.** By default there is no spending cap and `start` without a number runs until the backlog is empty (at most 100,000 cycles). Set the limits in the `.loop` file:

- `LOOP_BUDGET_USD` pauses the loop when its lifetime total reaches the amount. It is checked between cycles, so the last cycle can go over it.
- `CYCLE_BUDGET_USD` is passed to `claude --max-budget-usd` for each cycle.
- `CYCLE_TIMEOUT` kills a cycle after that many seconds. The scaffold sets 24 hours.

If `ANTHROPIC_API_KEY` is set in your shell, `claude` may use it and bill that key. Unset it if you mean to use your subscription. The dollar figures are the ones `claude` reports; your bill is the authority.

**When it waits or parks by itself.** On a usage limit it waits for the reset, without spending a cycle. On an overload, a server error or a lost connection it backs off and retries. It pauses for you when the agent ends with `pause: <reason>`, when three cycles in a row do no work or return an error, or when three fast cycles in a row report the same thing.

**What it stores.** Logs, costs and run records are written to `.backups/` inside the target repository, with a `.gitignore` so they are not committed. loopctl sends no telemetry. Apart from the agent itself, its only network request is a plain connectivity check against `api.anthropic.com`.

## Everyday commands

```bash
loopctl                          # every loop on one line, the ones that need you first
loopctl <name> status            # progress, tokens and the last log lines
loopctl <name> watch             # live view of the running cycle against this loop's usual duration
loopctl <name> log               # follow the log
loopctl <name> start [N] [--model <model>]
loopctl <name> postmortem        # every run: what it shipped and how it ended
loopctl <name> observations      # cycles that cost far more than usual, and what to change
loopctl <name> archive           # park the configuration; loopctl unarchive <name> restores it
```

## Configuration

`loopctl init` writes `~/.loopctl/loops/<name>.loop` (settings) and `<name>.prompt` (what each cycle is told). Prompt edits apply from the next cycle, settings from the next `start`. Values are literal: shell expansion is not supported.

| Setting | Meaning |
|---|---|
| `TARGET`, `BRANCH`, `DOCS` | Repository, branch, and the directory with `spec.md`, `backlog.md` and `built.md` |
| `SOURCE` | Optional reference directory named in the prompt as read-only |
| `MODEL`, `EFFORT` | Passed to the agent CLI |
| `ROUTES` | Model by ticket difficulty, such as `1-2:haiku,3-4:sonnet,5:opus`, read from the `[d1]` to `[d5]` marker on the ticket |
| `LOOP_BUDGET_USD`, `CYCLE_BUDGET_USD`, `CYCLE_TIMEOUT` | Limits, see [Safety](#safety) |
| `STALL_LIMIT`, `MIN_CYCLE_SECS` | How many fast, identical cycles park the loop, and what counts as fast |
| `SAFE_MODE`, `SAFE_MODEL` | After a failed gate, spend one cheap cycle splitting the ticket instead of retrying it |
| `PROVIDER` | `claude` (default) or `codex` |

An optional `~/.loopctl/loops/persona.md` is appended to the system prompt of every loop.

### Tickets

- Ids are permanent. `scripts/loop-next.sh` treats every id that appears in backticks or at the start of a line in `built.md` as done, so never renumber.
- A cycle takes a group of three tickets by default, because most of its cost is reading the project before the first edit. Put `HUGE` on a ticket's line to give it a cycle of its own.
- `(needs: other-id)` holds a ticket back until the other one is built.

### Using another login

loopctl uses whatever login `claude` uses in your shell, including `CLAUDE_CONFIG_DIR` when it is set. If you keep separate Claude Code configuration directories, for example for work and personal projects, name them in `~/.loopctl/profiles.conf`:

```
work=~/.claude-for-work
```

`loopctl <name> start --profile work` then runs the loop with that directory. The profile is fixed for the whole run: loopctl never changes login on its own.

### Running on codex

`PROVIDER=codex` runs each cycle with `codex exec --json`. Codex reports tokens but no price, so cost shows as zero and **the two dollar budgets have no effect**: limit it with `start N`. To choose a login, export `CODEX_HOME` before `start`.

### Parallel lanes

`loopctl <name> start --parallel --only <ticket-id>` starts a second runner for one ticket in its own git worktree and branch. You merge that branch yourself. It saves time and costs more: about twice as much in the [simulator](EXPERIMENTS.md).

## Benchmark

`loopsim` drives the real run loop against a fixed simulated backlog. It is free and calls no model.

| Configuration | Simulated cost | Simulated hours |
|---|---|---|
| Every ticket on the strongest model | $13.80 | 1.56 |
| Routed by difficulty | $4.13 | 0.98 |
| Routed, with safe mode and no strongest model | $3.59 | 1.15 |

Read these as ratios between configurations, not as a forecast: real cycles are longer. [EXPERIMENTS.md](EXPERIMENTS.md) has the method and its limits, and [EFFICIENCY.md](EFFICIENCY.md) explains where the tokens of a long cycle go.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Model routing, output classification and the cost ledger come from [router](https://github.com/noelruault/router).

## License

[MIT](LICENSE). The vendored copy of router includes a difficulty rubric adapted from [Kimchi](https://github.com/getkimchi/kimchi) under the Apache License 2.0; see its [NOTICE](vendor/github.com/noelruault/router/NOTICE).
