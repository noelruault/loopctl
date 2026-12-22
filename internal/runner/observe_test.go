package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/router"
)

var obsNow = time.Date(2026, 8, 4, 0, 30, 0, 0, time.Local)

func signalsOf(obs []Observation) []string {
	var out []string
	for _, o := range obs {
		out = append(out, o.Signal)
	}
	return out
}

// TestObserveCacheShareIsNotADiscriminator is the measurement that set this detector's shape, kept as a test so nobody "fixes" it back into a percentage. Across 859 real ledgered cycles, 100% were >=50% cache read and the median was 98.3%: prompt caching means re-reading is what a cycle DOES. A cycle at
// 99% share that read a NORMAL amount for its loop is not a finding, and must not file one.
func TestObserveCacheShareIsNotADiscriminator(t *testing.T) {
	normal := obsInput{
		Loop: "demo", Cycle: 7, MedianCost: 5, MedianCache: 5_000_000,
		Rec: router.UsageRecord{CostUSD: 4, CacheTk: 5_100_000, OutTok: 30_000, Turns: 20, Secs: 300},
	}
	if share, _ := cacheShare(normal.Rec); share < 0.99 {
		t.Fatalf("fixture share = %.3f, want a high share so the test means what it says", share)
	}
	if got := observe(normal, obsNow); len(got) != 0 {
		t.Errorf("a 99%%-share cycle that read a normal volume filed %v — that fires on essentially every cycle and trains the reader to ignore the ledger", signalsOf(got))
	}
}

// TestObserveContextTaxFiresOnVolume: the finding is "this cycle re-read far more than this loop normally does", which is what separates parser's 37.8M-token cycle from its 5.22M median.
func TestObserveContextTaxFiresOnVolume(t *testing.T) {
	in := obsInput{
		Loop: "demo", Cycle: 5, Model: "opus", MedianCost: 5.23, MedianCache: 5_374_200,
		Rec: router.UsageRecord{CostUSD: 37.16, CacheTk: 33_079_700, OutTok: 157_900, Turns: 171, Secs: 3031},
		// A read-dominated bill, so this case also pins that the lever follows the attribution.
		HasBill: true,
		Bill: loop.ContextBill{Turns: 171, CacheTok: 33_079_700, BaseTok: 45_000, ContextEnd: 300_000,
			BaseRepaid: 7_695_000, Top: "Read", TopRepaid: 18_000_000, TopCalls: 40, TopAdded: 120_000},
	}
	got := observe(in, obsNow)
	var tax *Observation
	for i := range got {
		if got[i].Signal == "context-tax" {
			tax = &got[i]
		}
	}
	if tax == nil {
		t.Fatalf("no context-tax in %v", signalsOf(got))
	}
	if !strings.Contains(tax.Detail, "6.2x") {
		t.Errorf("detail must carry the multiple that fired it, got %q", tax.Detail)
	}
	// The lever is chosen from the bill, not fixed: a read-dominated cycle gets the slicing advice, and TestContextLeverIsAttributedNotGuessed covers the other terms.
	if !strings.Contains(tax.Lever, "FILE READS") || !strings.Contains(tax.Lever, "docs-slice.sh") {
		t.Errorf("a signal without a lever is noise; lever = %q", tax.Lever)
	}
	if tax.CostUSD != 37.16 {
		t.Errorf("CostUSD = %v — the note carries what the cycle cost, not a fabricated waste estimate", tax.CostUSD)
	}
	// No baseline, no claim: a loop with under five ledgered cycles must stay silent rather than call its second cycle an outlier of its first.
	noBase := in
	noBase.MedianCache, noBase.MedianCost = 0, 0
	if got := observe(noBase, obsNow); len(got) != 0 {
		t.Errorf("fired without a baseline: %v", signalsOf(got))
	}
	// A cheap cycle is not worth a note however lopsided it looks.
	cheap := in
	cheap.Rec.CostUSD = 0.40
	for _, s := range signalsOf(observe(cheap, obsNow)) {
		if s == "context-tax" {
			t.Error("filed a context-tax note on a $0.40 cycle")
		}
	}
}

// TestObserveErrorAsWork is the tripwire for the defect class that cost real money: a cycle whose output reads as a provider fault or an account limit, charged as work anyway. Replaying the ledgers found 23 of them across five loops, including two of a phrasing that had only ever been read out of the
// CLI binary, never observed live.
func TestObserveErrorAsWork(t *testing.T) {
	for _, msg := range []string{
		"API Error: Connection closed mid-response. The response above may be incomplete.",
		"API Error: Response stalled mid-stream. The response above may be incomplete.",
		"Claude AI usage limit reached|1785673140",
	} {
		in := obsInput{Loop: "demo", Cycle: 3, Rec: router.UsageRecord{CostUSD: 2, Summary: msg}, Class: classifyOutput(msg)}
		found := false
		for _, o := range observe(in, obsNow) {
			if o.Signal == "error-as-work" {
				found = true
				if !strings.Contains(o.Detail, "classified") {
					t.Errorf("detail must name the class: %q", o.Detail)
				}
			}
		}
		if !found {
			t.Errorf("no error-as-work note for %q (class %v)", msg, classifyOutput(msg))
		}
	}
	// An ordinary ship must not trip it.
	ok := obsInput{Loop: "demo", Cycle: 4, Rec: router.UsageRecord{CostUSD: 2, Summary: "grp-02-direction"}, Class: ClassNormal}
	if got := observe(ok, obsNow); len(got) != 0 {
		t.Errorf("a clean ship filed %v", signalsOf(got))
	}
}

// TestContextLeverIsAttributedNotGuessed is the point of the whole decomposition: the same "this cycle re-read too much" signal must name a DIFFERENT fix depending on which term dominates.
// Measured on two real cycles, the answer differed — a 360-turn cycle was Bash output at 34%, a 117-turn cycle was the prompt itself at 47% — and those need opposite changes.
func TestContextLeverIsAttributedNotGuessed(t *testing.T) {
	base := obsInput{
		Loop: "demo", Cycle: 5, MedianCost: 5, MedianCache: 5_000_000,
		Rec:     router.UsageRecord{CostUSD: 20, CacheTk: 12_000_000, OutTok: 50_000, Turns: 117},
		HasBill: true,
	}
	cases := []struct {
		name string
		bill loop.ContextBill
		want string
	}{
		{"prompt dominates", loop.ContextBill{Turns: 117, CacheTok: 12_000_000, BaseTok: 48_000, ContextEnd: 143_000, BaseRepaid: 5_720_000, Top: "Bash", TopRepaid: 3_320_000, TopCalls: 43, TopAdded: 56_000}, "THE PROMPT is the largest term"},
		{"command output dominates", loop.ContextBill{Turns: 360, CacheTok: 62_000_000, BaseTok: 44_000, ContextEnd: 252_000, BaseRepaid: 16_000_000, Top: "Bash", TopRepaid: 21_500_000, TopCalls: 78, TopAdded: 100_000}, "COMMAND OUTPUT is the largest term"},
		{"file reads dominate", loop.ContextBill{Turns: 200, CacheTok: 30_000_000, BaseTok: 40_000, ContextEnd: 300_000, BaseRepaid: 8_000_000, Top: "Read", TopRepaid: 15_000_000, TopCalls: 31, TopAdded: 90_000}, "FILE READS are the largest term"},
		{"another tool dominates", loop.ContextBill{Turns: 100, CacheTok: 10_000_000, BaseTok: 30_000, ContextEnd: 200_000, BaseRepaid: 3_000_000, Top: "Agent", TopRepaid: 5_000_000, TopCalls: 2, TopAdded: 60_000}, "Agent is the largest term"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := base
			in.Bill = c.bill
			var lever, detail string
			for _, o := range observe(in, obsNow) {
				if o.Signal == "context-tax" {
					lever, detail = o.Lever, o.Detail
					if o.BaseRepaid != c.bill.BaseRepaid || o.TopTool != c.bill.Top {
						t.Errorf("note lost the structured split: %+v", o)
					}
				}
			}
			if !strings.Contains(lever, c.want) {
				t.Errorf("lever = %q, want it to name %q", lever, c.want)
			}
			// The evidence for the lever must travel with it, or the note is an assertion.
			if !strings.Contains(detail, "context ") || !strings.Contains(detail, "prompt ") {
				t.Errorf("detail lost the decomposition: %q", detail)
			}
		})
	}
	// No transcript, no attribution: say so rather than picking a lever at random.
	noBill := base
	noBill.HasBill = false
	for _, o := range observe(noBill, obsNow) {
		if o.Signal == "context-tax" && !strings.Contains(o.Lever, "cannot be attributed") {
			t.Errorf("without a bill the lever must admit it: %q", o.Lever)
		}
	}
}

// TestObserveNoProgressAndOutlier covers the remaining two detectors, including that a cycle can carry more than one signal — a $37 cycle that also re-read 6x is both, and collapsing them would lose one of the two levers.
func TestObserveNoProgressAndOutlier(t *testing.T) {
	in := obsInput{
		Loop: "demo", Cycle: 9, MedianCost: 5, MedianCache: 5_000_000, StallTicks: 3,
		Rec: router.UsageRecord{CostUSD: 30, CacheTk: 30_000_000, OutTok: 10_000, Turns: 90, Secs: 3600},
	}
	got := signalsOf(observe(in, obsNow))
	for _, want := range []string{"context-tax", "outlier-spend", "no-progress"} {
		found := false
		for _, s := range got {
			if s == want {
				found = true
			}
		}
		if !found {
			t.Errorf("missing %s in %v", want, got)
		}
	}
	// One tick is five minutes and not yet a finding.
	quiet := in
	quiet.StallTicks = 1
	for _, s := range signalsOf(observe(quiet, obsNow)) {
		if s == "no-progress" {
			t.Error("one heartbeat tick filed a no-progress note")
		}
	}
}

// TestBackfillIsIdempotentAndKeepsLedgerDates: replaying must not double the counts (every count in the report would be wrong), and each note must carry the DATE OF ITS CYCLE, or the report's "seen" span collapses a loop's whole history onto today and "is this getting worse" becomes unanswerable.
func TestBackfillIsIdempotentAndKeepsLedgerDates(t *testing.T) {
	dir := t.TempDir()
	cfg := loop.Config{Key: "demo", Log: filepath.Join(dir, "demo.log")}
	ledger := router.UsagePath(cfg.Log)

	july := time.Date(2026, 7, 10, 12, 0, 0, 0, time.Local)
	var lines []string
	// Five ordinary cycles establish the baseline, then one that read 6x as much.
	for i := 1; i <= 5; i++ {
		lines = append(lines, string(mustJSON(router.UsageRecord{TS: july.AddDate(0, 0, i).Unix(), Cycle: i, CostUSD: 5, CacheTk: 5_000_000, OutTok: 20_000, Secs: 300, Summary: "t-0" + itoaTest(i)})))
	}
	lines = append(lines, string(mustJSON(router.UsageRecord{TS: july.AddDate(0, 0, 9).Unix(), Cycle: 6, CostUSD: 30, CacheTk: 30_000_000, OutTok: 20_000, Secs: 3000, Summary: "t-06"})))
	writeFileTest(t, ledger, strings.Join(lines, "\n")+"\n")

	n1, err := Backfill(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if n1 == 0 {
		t.Fatal("backfill wrote nothing from a ledger with an outlier in it")
	}
	n2, err := Backfill(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if n2 != n1 {
		t.Errorf("second backfill wrote %d notes, first wrote %d — replay must rebuild, not append", n2, n1)
	}
	body := readFileTest(t, ObservationsPath(cfg.Log))
	if got := strings.Count(strings.TrimSpace(body), "\n") + 1; got != n1 {
		t.Errorf("file holds %d lines after two backfills, want %d", got, n1)
	}
	var first Observation
	if err := json.Unmarshal([]byte(strings.SplitN(strings.TrimSpace(body), "\n", 2)[0]), &first); err != nil {
		t.Fatal(err)
	}
	if got := time.Unix(first.TS, 0); got.Year() != 2026 || got.Month() != time.July {
		t.Errorf("note dated %v, want the ledgered cycle's own July date", got)
	}
}

func TestObservationsPathSitsBesideTheLedger(t *testing.T) {
	if got := ObservationsPath("/x/.backups/parser.log"); got != "/x/.backups/parser.observations.jsonl" {
		t.Errorf("ObservationsPath = %q", got)
	}
	if got := ObservationsPath(""); got != "" {
		t.Errorf("no log, no notes file: %q", got)
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func itoaTest(n int) string { return string(rune('0' + n)) }

func writeFileTest(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFileTest(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
