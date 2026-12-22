package loop

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTrendLedger writes a ledger of n baseline cycles at baseCost followed by trendWindow recent cycles described by recent().
func writeTrendLedger(t *testing.T, baseline int, baseCost float64, recent func(i int) (float64, int)) string {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "trend.log")
	var b strings.Builder
	for i := range baseline {
		fmt.Fprintf(&b, `{"ts":%d,"cycle":%d,"model":"m","cost_usd":%f,"turns":40,"secs":600}`+"\n", 1785900000+i*600, i+1, baseCost)
	}
	for i := range trendWindow {
		cost, turns := recent(i)
		fmt.Fprintf(&b, `{"ts":%d,"cycle":%d,"model":"m","cost_usd":%f,"turns":%d,"secs":600}`+"\n", 1785990000+i*600, baseline+i+1, cost, turns)
	}
	if err := os.WriteFile(strings.TrimSuffix(logPath, ".log")+".usage.jsonl", []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return logPath
}

// TestTrendCatchesCostDecayAgainstTheLoopsOwnBaseline is the signal no per-cycle detector can see: every recent cycle looks individually normal, and only the comparison says the loop got worse.
func TestTrendCatchesCostDecayAgainstTheLoopsOwnBaseline(t *testing.T) {
	logPath := writeTrendLedger(t, 40, 2.0, func(int) (float64, int) { return 5.0, 40 })
	tr, ok := deriveTrend("demo", logPath)
	if !ok {
		t.Fatal("want a trend from 50 ledgered cycles")
	}
	if len(tr.Findings) == 0 {
		t.Fatalf("2.5x cost decay went unreported: baseline $%.2f, window $%.2f", tr.BaselineCost, tr.WindowCost)
	}
	if !strings.Contains(tr.Findings[0], "2.5x") {
		t.Errorf("want the multiple stated, got %q", tr.Findings[0])
	}
}

// TestTrendCatchesIntermittentZeroWork guards the gap the 7c guard cannot close: that guard needs a CONSECUTIVE streak, so a loop refusing every other cycle never trips it and only the rate shows it.
func TestTrendCatchesIntermittentZeroWork(t *testing.T) {
	logPath := writeTrendLedger(t, 40, 2.0, func(i int) (float64, int) {
		if i%2 == 0 {
			return 0, 1 // a refusal, alternating with real work so no streak ever forms
		}
		return 2.0, 40
	})
	tr, ok := deriveTrend("demo", logPath)
	if !ok {
		t.Fatal("want a trend")
	}
	var found bool
	for _, f := range tr.Findings {
		if strings.Contains(f, "did no work") {
			found = true
		}
	}
	if !found {
		t.Fatalf("intermittent zero-work went unreported: window rate %.2f, findings %v", tr.WindowZero, tr.Findings)
	}
}

// TestTrendStaysQuietOnAHealthyLoop is what keeps the block worth reading: a loop that costs what it always cost must report nothing at all.
func TestTrendStaysQuietOnAHealthyLoop(t *testing.T) {
	logPath := writeTrendLedger(t, 40, 2.0, func(int) (float64, int) { return 2.2, 40 })
	tr, ok := deriveTrend("demo", logPath)
	if !ok {
		t.Fatal("want a trend")
	}
	if len(tr.Findings) != 0 {
		t.Fatalf("healthy loop reported %v", tr.Findings)
	}
	if renderTrends([]Trend{tr}) != "" {
		t.Error("a healthy loop must render nothing, or the block trains the reader to skip it")
	}
}

// TestTrendNeedsEnoughHistory pins that a young loop is not reported as healthy OR degraded — there is simply nothing to compare against yet.
func TestTrendNeedsEnoughHistory(t *testing.T) {
	logPath := writeTrendLedger(t, 3, 2.0, func(int) (float64, int) { return 9.0, 40 })
	if _, ok := deriveTrend("demo", logPath); ok {
		t.Error("13 cycles is not enough history for a window-vs-baseline comparison")
	}
}
