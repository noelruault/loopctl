package loop

import (
	"strings"
	"testing"
	"time"
)

// A budget bar that can never move reads as headroom. Under codex the ledger is always $0, so the cockpit has to say the guard is absent rather than draw it full.
func TestRenderCockpitBudgetLine(t *testing.T) {
	base := cockpit{Cfg: Config{Key: "demo", LoopBudgetUSD: 150}, State: StateRunning, Spend: Spend{}}

	claude := base
	claude.Cfg.Provider = ProviderClaude
	if got := renderCockpit(claude); !strings.Contains(got, "of $150.00") {
		t.Errorf("claude cockpit lost its budget line:\n%s", got)
	}

	codex := base
	codex.Cfg.Provider = ProviderCodex
	got := renderCockpit(codex)
	if !strings.Contains(got, "usage    n/a") {
		t.Errorf("codex cockpit still draws a budget it cannot enforce:\n%s", got)
	}
	if strings.Contains(got, "of $150.00") {
		t.Errorf("codex cockpit shows an inert cap as headroom:\n%s", got)
	}

	withWindow := codex
	withWindow.Act = CycleActivity{LimitPct: 27, LimitResets: time.Date(2026, 8, 19, 9, 18, 28, 0, time.Local)}
	if got := renderCockpit(withWindow); !strings.Contains(got, "usage    27% of the window · resets Wed 09:18") {
		t.Errorf("codex cockpit did not surface the usage window:\n%s", got)
	}
}
