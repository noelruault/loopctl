package loop

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noelruault/router"
)

// A run's cycles are attributed by TIMESTAMP, never by the ledger's cycle number: that counter resets to 1 on every restart, so keying on it merges every run into one and a retro can never say what a single run did.
func TestFoldRunsAttributesCyclesByTime(t *testing.T) {
	recs := []RunRecord{
		{TS: 100, Run: "a", Event: "start", Loop: "demo", Provider: ProviderCodex, Model: "gpt-5.6-sol", Acct: "default"},
		{TS: 400, Run: "a", Event: "end", Loop: "demo", Reason: "backlog empty", Cycles: 2},
		{TS: 500, Run: "b", Event: "start", Loop: "demo", Provider: ProviderClaude},
	}
	cycles := []router.UsageRecord{
		{TS: 150, Cycle: 1, InTok: 1000, OutTok: 500, CacheTk: 9000, Summary: "t-01"},
		{TS: 300, Cycle: 2, InTok: 2000, OutTok: 500, CacheTk: 9000, Summary: "t-02"},
		{TS: 450, Cycle: 3, InTok: 9999, OutTok: 1, Summary: "orphan, between runs"},
		{TS: 600, Cycle: 1, InTok: 3000, OutTok: 500, CacheTk: 1000, Summary: "t-03"},
	}
	notes := []observation{{TS: 310, Signal: "context-tax", Lever: "read slices"}}

	runs := foldRuns(recs, cycles, notes)
	// Three: the two recorded runs, plus the cycle that fell between them — a ledgered cycle no run claims is itself evidence of a run nobody recorded, so it surfaces as rebuilt rather than being dropped or back-dated.
	if len(runs) != 3 {
		t.Fatalf("runs = %d, want 3", len(runs))
	}
	if len(runs[0].Cycles) != 2 || !runs[1].Rebuilt || len(runs[2].Cycles) != 1 {
		t.Errorf("cycles per run = %d/%d/%d (rebuilt %v) — cycle numbers restart, timestamps do not",
			len(runs[0].Cycles), len(runs[1].Cycles), len(runs[2].Cycles), runs[1].Rebuilt)
	}
	if runs[1].Cycles[0].Summary != "orphan, between runs" {
		t.Errorf("rebuilt run holds %q", runs[1].Cycles[0].Summary)
	}
	if tok, cache := runs[0].Tok(); tok != 4000 || cache != 18000 {
		t.Errorf("run a tokens = %d/%d, want 4000/18000", tok, cache)
	}
	if len(runs[0].Notes) != 1 {
		t.Errorf("run a notes = %d, want 1", len(runs[0].Notes))
	}
	// The last run has a start and no end: that asymmetry is the only durable evidence a run was killed.
	if !runs[2].Live || runs[0].Live {
		t.Errorf("live flags = %v/%v, want false/true", runs[0].Live, runs[2].Live)
	}
}

// Every run that predates the run ledger is still recoverable, because the cycle counter restarting at 1 is a relaunch.
func TestRebuildRunsSplitsOnTheCycleCounterRestarting(t *testing.T) {
	runs := foldRuns(nil, []router.UsageRecord{
		{TS: 100, Cycle: 1, InTok: 10, Summary: "a"},
		{TS: 200, Cycle: 2, InTok: 10, Summary: "b"},
		{TS: 300, Cycle: 1, InTok: 10, Summary: "c"},
		{TS: 400, Cycle: 2, InTok: 10, Summary: "d"},
		{TS: 500, Cycle: 3, InTok: 10, Summary: "e"},
	}, nil)
	if len(runs) != 2 {
		t.Fatalf("rebuilt runs = %d, want 2", len(runs))
	}
	if len(runs[0].Cycles) != 2 || len(runs[1].Cycles) != 3 {
		t.Errorf("cycles per rebuilt run = %d/%d, want 2/3", len(runs[0].Cycles), len(runs[1].Cycles))
	}
	// Provider and end reason are unknowable for a rebuilt run and must stay unclaimed.
	if runs[0].Provider != "" || runs[0].Reason != "" || !runs[0].Rebuilt {
		t.Errorf("rebuilt run invented detail: %+v", runs[0].RunRecord)
	}
}

func TestRenderPostmortem(t *testing.T) {
	c := Config{Key: "demo", Log: "/tmp/demo.log"}
	now := time.Unix(1000, 0)
	runs := foldRuns(
		[]RunRecord{
			{TS: 100, Run: "111-100", Event: "start", Loop: "demo", Provider: ProviderCodex, Model: "gpt-5.6-sol", Acct: "default"},
			{TS: 400, Run: "111-100", Event: "end", Loop: "demo", Reason: "backlog empty"},
			{TS: 500, Run: "222-500", Event: "start", Loop: "demo", Provider: ProviderCodex},
		},
		[]router.UsageRecord{{TS: 150, Cycle: 1, InTok: 260_000, OutTok: 6_000, CacheTk: 10_400_000, Turns: 94, Secs: 1329, Summary: "g-06-compose-ui"}},
		[]observation{{TS: 160, Signal: "context-tax", Lever: "read slices"}, {TS: 170, Signal: "context-tax", Lever: "read slices"}},
	)
	out := renderPostmortem(c, runs, now)
	for _, want := range []string{
		"2 run(s) · 1 cycles · 266.0k tok (cache 10.4M)",
		"codex · gpt-5.6-sol · default",
		"ended: backlog empty",
		"266.0k tok (cache 10.4M) · 94 turns · 22m09s · g-06-compose-ui",
		"! context-tax ×2 — read slices",
		"no end record — killed, or still running",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("postmortem missing %q:\n%s", want, out)
		}
	}
}

func TestPostmortemWithNoRunsSaysWhere(t *testing.T) {
	c := Config{Key: "demo", Log: filepath.Join(t.TempDir(), "demo.log")}
	out := renderPostmortem(c, nil, time.Unix(0, 0))
	if !strings.Contains(out, "no runs recorded yet") || !strings.Contains(out, ".runs.jsonl") {
		t.Errorf("empty postmortem must name the file it reads:\n%s", out)
	}
}

func TestRunsPath(t *testing.T) {
	if got := RunsPath("/x/y/demo.log"); got != "/x/y/demo.runs.jsonl" {
		t.Errorf("RunsPath = %q", got)
	}
	if got := RunsPath(""); got != "" {
		t.Errorf("RunsPath(empty) = %q, want empty", got)
	}
}
