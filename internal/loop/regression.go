package loop

// The trend half of self-observation: is this loop getting WORSE than it used to be?
//
// The runner's four signals are all per-CYCLE waste — they answer "what did this cycle do badly". None of them answers "is the loop degrading", because that is a comparison between two windows of history and no single cycle can see it.
// Everything needed is already ledgered, so this is a read-side fold like foldObservations, and it compares a loop only against ITSELF: loops differ so much (median cycle 13 to 70 turns across 10 of them) that a cross-loop threshold would fire on the wrong thing.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/noelruault/router"
)

// trendWindow is how many recent ledgered cycles count as "now". Small enough to notice a regression within a session, large enough that one expensive ticket cannot swing the median.
const trendWindow = 10

// regressionFactor is how much worse the window must be before it is worth a human's attention. Cycle cost is genuinely lumpy — a d5 ticket legitimately costs several times a d1 — so a tighter bar would report noise as decay.
const regressionFactor = 1.5

// Trend is one loop's recent window measured against its own prior history.
type Trend struct {
	Loop     string
	Window   int // cycles in the recent window
	Baseline int // cycles before it
	// Median cost of a PRODUCTIVE cycle, then and now. Zero-work cycles are excluded from both: they cost nothing, so leaving them in makes a degrading loop look cheaper.
	BaselineCost float64
	WindowCost   float64
	// Share of cycles that did no work, then and now.
	BaselineZero float64
	WindowZero   float64
	Findings     []string
}

// deriveTrend folds a loop's usage ledger into a window-vs-history comparison. ok=false when there is not enough history to say anything, which is the common case early in a loop's life and must not be reported as health.
func deriveTrend(name, logPath string) (Trend, bool) {
	path := router.UsagePath(logPath)
	if path == "" {
		return Trend{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return Trend{}, false
	}
	defer f.Close()

	var cycles []ledgerCycle
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var rec router.UsageRecord
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		cycles = append(cycles, ledgerCycle{cost: rec.CostUSD, zero: router.IsZeroWork(router.Envelope{OK: true, Turns: rec.Turns, CostUSD: rec.CostUSD})})
	}
	// A window plus a baseline of at least the same size, or the comparison is between two samples too small to mean anything.
	if len(cycles) < trendWindow*2 {
		return Trend{}, false
	}

	split := len(cycles) - trendWindow
	t := Trend{Loop: name, Window: trendWindow, Baseline: split}
	t.BaselineCost, t.BaselineZero = medianProductiveCost(cycles[:split]), zeroRate(cycles[:split])
	t.WindowCost, t.WindowZero = medianProductiveCost(cycles[split:]), zeroRate(cycles[split:])

	if t.BaselineCost > 0 && t.WindowCost >= t.BaselineCost*regressionFactor {
		t.Findings = append(t.Findings, fmt.Sprintf("cost per productive cycle is %.1fx its own baseline ($%.2f -> $%.2f over the last %d cycles)", t.WindowCost/t.BaselineCost, t.BaselineCost, t.WindowCost, trendWindow))
	}
	// Any sustained zero-work rate is a finding on its own: those cycles ship nothing, and the guard that parks the loop only fires on a CONSECUTIVE streak, so an intermittent one hides from it entirely.
	if t.WindowZero > 0.2 && t.WindowZero > t.BaselineZero {
		t.Findings = append(t.Findings, fmt.Sprintf("%.0f%% of the last %d cycles did no work (baseline %.0f%%) — a refusal, a model fallback or a logged-out account", t.WindowZero*100, trendWindow, t.BaselineZero*100))
	}
	return t, true
}

// ledgerCycle is the two facts a trend needs from a ledger line.
type ledgerCycle struct {
	cost float64
	zero bool
}

// medianProductiveCost is the median cost of the cycles that did something. The median rather than the mean, because every loop eventually has one five-hour cycle and a mean would let it stand in for the trend.
func medianProductiveCost(cycles []ledgerCycle) float64 {
	var costs []float64
	for _, c := range cycles {
		if !c.zero {
			costs = append(costs, c.cost)
		}
	}
	if len(costs) == 0 {
		return 0
	}
	sort.Float64s(costs)
	return costs[len(costs)/2]
}

// zeroRate is the share of cycles that did no work.
func zeroRate(cycles []ledgerCycle) float64 {
	if len(cycles) == 0 {
		return 0
	}
	n := 0
	for _, c := range cycles {
		if c.zero {
			n++
		}
	}
	return float64(n) / float64(len(cycles))
}

// renderTrends prints only the loops with something to report, because a trend block that lists healthy loops trains the reader to skip it.
func renderTrends(trends []Trend) string {
	var out string
	sort.Slice(trends, func(i, j int) bool { return len(trends[i].Findings) > len(trends[j].Findings) })
	for _, t := range trends {
		for _, f := range t.Findings {
			out += fmt.Sprintf("  %-14s %s\n", t.Loop, f)
		}
	}
	if out == "" {
		return ""
	}
	return "REGRESSIONS — a loop measured against its own history\n" + out + "\n"
}
