// loopsim runs the deterministic loop simulator (the experiment harness) and prints metrics JSON. Flags tweak the Runner config under test; the scenario itself is fixed so results are comparable across experiment branches.
//
//	go run ./cmd/loopsim go run ./cmd/loopsim -model haiku go run ./cmd/loopsim -workers 4 go run ./cmd/loopsim -workers 4 -claims   # honest file-based coordination
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/loopctl/internal/runner"
	"github.com/noelruault/router"
)

func main() {
	model := flag.String("model", "", "MODEL for every cycle (empty = scenario default)")
	effort := flag.String("effort", "", "EFFORT for every cycle")
	workers := flag.Int("workers", 1, "concurrent runners sharing the backlog")
	loopBudget := flag.Float64("loop-budget", 0, "LOOP_BUDGET_USD (0 = off)")
	routes := flag.String("routes", "", `waggle routing: per-ticket-difficulty model map, e.g. "1-2:haiku,3-4:sonnet,5:opus" (empty = off)`)
	safeMode := flag.Bool("safe-mode", false, "SAFE_MODE: on a red cycle, run a cheap diagnostic cycle that splits the blocked ticket instead of retrying at full power")
	safeModel := flag.String("safe-model", "haiku", "SAFE_MODEL: model for the diagnostic split cycle")
	claims := flag.Bool("claims", false, "STIGMERGY: file-based ticket claiming (honest multi-runner coordination) instead of the shared mutex queue")
	claimTTL := flag.Int("claim-ttl", 3600, "CLAIM_TTL_SECS: evaporate a claim older than this")
	faults := flag.Bool("faults", false, "RELIABILITY: replay the scenario with FaultSchedule() layered on — frozen provider failures (overload, throttle, account limits, a dropped connection) at fixed sim-time windows")
	classify := flag.Bool("classify", false, "CORRECTNESS: score the runner's live classifier against MessageCorpus() and report false positives/negatives; ignores every other flag")
	calibrate := flag.Bool("calibrate", false, "CALIBRATION: score the frozen sim cost model (turns = 4 + 3*difficulty) against TurnsCorpus() — real turn distributions from ledgered cycles — and report the gap; ignores every other flag")
	context := flag.Bool("context", false, "CONTEXT TAX: score read-less candidates against ContextCorpus() — real cycle bills decomposed per term — and report what each candidate and combination would have removed; ignores every other flag")
	flag.Parse()

	// -calibrate scores the frozen cost model against measured loops. It never fails: the gap is the answer, not a regression.
	if *calibrate {
		out, _ := json.MarshalIndent(runner.CalibrateBench(), "", "  ")
		fmt.Println(string(out))
		fmt.Println(runner.CalibrationVerdict())
		return
	}

	// -context is its own benchmark: no scenario and no cycles, just candidates against measured cycles.
	// It never exits non-zero — it scores proposals, and a proposal scoring badly is the answer, not a failure.
	if *context {
		out, _ := json.MarshalIndent(runner.ContextBench(), "", "  ")
		fmt.Println(string(out))
		return
	}

	// -classify is its own benchmark: no scenario and no cycles, just the classifier against the labelled corpus.
	if *classify {
		res := runner.ClassifyBench()
		out, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(out))
		// Fail only on a miss the run loop would ACT on.
		// A miss in a measured-but-unhandled class is a recorded gap rather than a regression, and failing on it forever would just get the bench unwired.
		if res.Actionable > 0 {
			os.Exit(1)
		}
		return
	}

	routeTable, err := router.ParseRoutes(*routes)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	cfg := loop.Config{
		Model:         *model,
		Effort:        *effort,
		LoopBudgetUSD: *loopBudget,
		Routes:        routeTable,
		Claims:        *claims,
		ClaimTTLSecs:  *claimTTL,
		StallLimit:    3,
		MinCycleSecs:  120,
		SafeMode:      *safeMode,
		SafeModel:     *safeModel,
	}
	var schedule []runner.Fault
	if *faults {
		// The fault schedule is written for one runner.
		// Concurrent workers would each meet the same wall-clock window and turn one provider outage into N different stories, which measures contention rather than fault handling.
		if *workers != 1 {
			fmt.Fprintln(os.Stderr, "-faults is a single-runner benchmark; drop -workers")
			os.Exit(2)
		}
		schedule = runner.FaultSchedule()
	}
	m := runner.RunSim(runner.StandardScenario(), cfg, *workers, schedule...)
	out, _ := json.MarshalIndent(m, "", "  ")
	fmt.Println(string(out))
	// Completeness = every ticket drained, ORIGINAL or decomposed. Safe-mode splits grow the backlog past 12, so compare against the run's final Backlog, not a hard-coded 12 (Shipped can legitimately exceed 12 after splits).
	if m.Shipped < m.Backlog {
		os.Exit(1) // incomplete run: metrics not comparable, fail loudly
	}
}
