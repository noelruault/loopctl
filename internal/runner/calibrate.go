package runner

// Calibration: how far loopsim's frozen cost model sits from the loops it draws conclusions about.
// It never touches StandardScenario — it bounds what a sim result may be quoted for (EXPERIMENTS.md, the calibration axis).

import "fmt"

// LoopTurns is one real loop's turn distribution over its PAID cycles ($0 cycles are provider no-ops, not work — see step 7c).
// Measured from the usage ledgers of ten loops, 865 paid cycles; the names are placeholders.
type LoopTurns struct {
	Loop   string `json:"loop"`
	Cycles int    `json:"cycles"`
	P50    int    `json:"p50"`
	P90    int    `json:"p90"`
	Max    int    `json:"max"`
}

// TurnsCorpus is the frozen measurement. It may GROW as more loops ledger cycles; entries are never edited.
func TurnsCorpus() []LoopTurns {
	return []LoopTurns{
		{"loop-a", 391, 13, 17, 59},
		{"loop-b", 90, 28, 67, 99},
		{"loop-c", 84, 22, 37, 73},
		{"loop-d", 63, 45, 77, 173},
		{"loop-e", 55, 32, 40, 61},
		{"loop-f", 52, 28, 41, 62},
		{"loop-g", 50, 52, 116, 192},
		{"loop-h", 33, 31, 51, 94},
		{"loop-i", 25, 69, 139, 232},
		{"loop-j", 22, 70, 100, 104},
	}
}

// SimTurns is the frozen sim's cost model, duplicated here as a plain expression so the comparison cannot silently follow a change to the sim.
func SimTurns(difficulty int) int { return 4 + 3*difficulty }

// CalibrationRow is one loop measured against the sim's whole range.
type CalibrationRow struct {
	LoopTurns
	SimMax       int     `json:"sim_max"`        // turns the sim charges its hardest ticket (d5)
	P50OverSim   float64 `json:"p50_over_sim"`   // real median turns / sim d5 turns
	InsideSim    bool    `json:"inside_sim"`     // does the sim's range cover this loop's median at all
	OrientPctSim float64 `json:"orient_pct_sim"` // the sim's orientation constant as a share of a d5 cycle
}

// CalibrateBench scores every measured loop against the frozen model.
func CalibrateBench() []CalibrationRow {
	simMax := SimTurns(5)
	rows := make([]CalibrationRow, 0, len(TurnsCorpus()))
	for _, l := range TurnsCorpus() {
		rows = append(rows, CalibrationRow{
			LoopTurns:    l,
			SimMax:       simMax,
			P50OverSim:   float64(l.P50) / float64(simMax),
			InsideSim:    l.P50 <= simMax,
			OrientPctSim: 4.0 / float64(simMax) * 100,
		})
	}
	return rows
}

// CalibrationVerdict is the one line worth quoting when citing a sim result.
func CalibrationVerdict() string {
	rows := CalibrateBench()
	inside, worst := 0, 0.0
	for _, r := range rows {
		if r.InsideSim {
			inside++
		}
		if r.P50OverSim > worst {
			worst = r.P50OverSim
		}
	}
	return fmt.Sprintf("%d of %d measured loops have a median cycle inside the sim's whole turn range (%d-%d); the worst runs %.1fx the sim's hardest ticket. Sim conclusions are comparative, not absolute.",
		inside, len(rows), SimTurns(1), SimTurns(5), worst)
}
