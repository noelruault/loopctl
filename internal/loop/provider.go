package loop

// The agent CLI that runs a cycle, selected per loop with `PROVIDER=` in the .loop file.
// All of codex's specifics live in internal/runner/codex.go; deleting that file and the dispatch block in runner.New detaches the provider.
const (
	ProviderClaude = "claude"
	// ProviderCodex is single-account (its login is CODEX_HOME, which loopctl never rewrites) and, on a plan login, bills by usage window rather than per token — so its cycles ledger $0 and the USD budgets are inert. A codex loop is bounded by the usage-limit wait, not by LOOP_BUDGET_USD.
	ProviderCodex = "codex"
)
