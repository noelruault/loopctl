# Contributing to router

The library is in the repository root (`route.go`, `triage.go`, `envelope.go`, `backlog.go`, `classify.go`, `outcomes.go`). The command is in `cmd/router`. The measurement harness is in `eval`.

## Commands

- Check before a commit: `make check` (vet, gofmt and tests). CI runs the same steps.
- One test: `go test -run TestWalkThreeItems ./cmd/router`
- Build: `go build ./cmd/router`

## Rules

- **Tests never call the real `claude` command or the network.** The command goes through the package variables `execClaude` and `execClaudeWithOAuth`, which tests replace. `eval/` is the one program that spends money: it does nothing without `-run`, and its own tests replace the same calls.
- **Measure a change to routing.** Changing `router.TriagePrompt`, `router.DifficultyBands`, the routes format or the handling of failures needs an A/B run with `eval/`. Record the result in `REFERENCES.md`, also when it shows no difference.
- **Read `eval/SCOPE.md` before you propose an experiment**, and add each run to `eval/EXPERIMENTS.md` without changing earlier entries.
- **The usage ledger is a public format.** Add fields to `UsageRecord` freely; never rename or remove one.
- **The checklist format is fixed**: `- [ ]` for an open item, a backticked id, `[dN]` right after the id, `(needs: ...)` for a dependency, and `- <id> <sha>` lines in `built.md`. loopctl reads the same format.
- **`(needs: ...)` is honoured by `TopTicketDifficulty` and not by the command**, which runs items from top to bottom. The difference is intended.
- **`ParseEnvelope` keeps its raw-text fallback**, for older versions of Claude Code and for cycles that were killed.
- **`helpText` and `agentDoc` are part of the contract.** When behaviour changes, change the text and its tests in the same commit.
- **`MessageCorpus` only grows**, and each entry says where its text came from.

## Releases

Tag with semantic versions. A change that breaks the ledger, the envelope or the checklist format is a breaking change.
