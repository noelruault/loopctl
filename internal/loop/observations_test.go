package loop

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestObservationsRanksByTokensAndKeepsTheWorstExample: an improvement pass reads this top-down and stops when it runs out of appetite, so the heaviest signal has to be first, and each block has to name one concrete cycle worth opening. Ranking is on TOKENS, the one measure both providers report — on dollars every codex cycle sorts to the bottom at $0 however much it burned.
func TestObservationsRanksByTokensAndKeepsTheWorstExample(t *testing.T) {
	notes := []observation{
		{TS: 1783000000, Loop: "docs", Cycle: 3, Signal: "error-as-work", Detail: "classified transient", CostUSD: 0.85, Tok: 12_000, Lever: "widen the pattern"},
		{TS: 1783100000, Loop: "docs", Cycle: 4, Signal: "error-as-work", Detail: "classified transient", CostUSD: 0.85, Tok: 12_000, Lever: "widen the pattern"},
		{TS: 1783200000, Loop: "parser", Cycle: 5, Signal: "context-tax", Detail: "read 33079.7k against a 5374.2k median (6.2x)", CostUSD: 37.16, Tok: 410_000, Lever: "read slices"},
		{TS: 1783300000, Loop: "parser", Cycle: 6, Signal: "context-tax", Detail: "read 11000.0k against a 5374.2k median (2.0x)", CostUSD: 4.00, Tok: 90_000, Lever: "read slices"},
	}
	groups := foldObservations(notes)
	if len(groups) != 2 || groups[0].Signal != "context-tax" {
		t.Fatalf("ranking = %v, want the 500k-token signal first", groups)
	}
	if groups[0].Tok != 500_000 {
		t.Errorf("group tokens = %d, want 500000", groups[0].Tok)
	}
	if groups[0].Count != 2 || groups[0].CostUSD != 41.16 {
		t.Errorf("group = ×%d $%.2f, want ×2 $41.16", groups[0].Count, groups[0].CostUSD)
	}
	if groups[0].Worst.Cycle != 5 {
		t.Errorf("worst example = cycle %d, want the costliest one (5)", groups[0].Worst.Cycle)
	}

	out := renderObservations(groups, len(notes))
	for _, want := range []string{
		"4 observation(s) across 2 signal(s)",
		"context-tax  ×2 · 500.0k tok on cycles carrying it · parser",
		"worst     parser cycle 5, 410.0k tok: read 33079.7k",
		"lever     read slices",
		"error-as-work  ×2 · 24.0k tok",
		"it records, you decide what to change", // the report must never read as a conclusion
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
	// The span is what makes "is this getting worse" answerable, so both ends must survive the fold.
	if !strings.Contains(out, "seen      ") || !strings.Contains(out, "→") {
		t.Errorf("report lost the date span:\n%s", out)
	}
}

// TestObservationsHandlesAnEmptyAndTornLedger: notes are appended by a process that can be killed mid-cycle, so a half-written last line must not hide the rest, and a loop that has tripped nothing must say so plainly rather than printing an empty report.
func TestObservationsHandlesAnEmptyAndTornLedger(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "demo.observations.jsonl")
	writeFile(t, path, `{"ts":1783000000,"loop":"demo","cycle":1,"signal":"context-tax","detail":"d","cost_usd":2,"lever":"l"}`+"\n"+`{"ts":1783,"sig`)
	if got := readObservations(path); len(got) != 1 {
		t.Errorf("read %d notes past a torn line, want 1", len(got))
	}
	if got := readObservations(filepath.Join(dir, "missing.jsonl")); got != nil {
		t.Errorf("a loop with no notes file must read as no notes, got %v", got)
	}

	app, buf, home := newTestApp(t, stoppedProber{})
	target := t.TempDir()
	seedLoop(t, home, "quiet", "KIND=runner\nTARGET=\""+target+"\"\n")
	c, _ := app.Reg.Load("quiet", "")
	if err := app.Observations([]Config{c}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "no observations recorded yet") {
		t.Errorf("silent loop printed %q", buf.String())
	}
}

// TestObservationsPathMirrorsTheRunner: the two packages agree on the filename by convention, not by a shared symbol (the runner imports this package, so it cannot be the other way round). If they drift, the writer writes where the reader never looks, and the whole mechanism goes quiet without failing.
func TestObservationsPathMirrorsTheRunner(t *testing.T) {
	if got := observationsPath("/x/.backups/parser.log"); got != "/x/.backups/parser.observations.jsonl" {
		t.Errorf("observationsPath = %q — must match runner.ObservationsPath exactly", got)
	}
	if got := observationsPath(""); got != "" {
		t.Errorf("no log, no notes file: %q", got)
	}
}
