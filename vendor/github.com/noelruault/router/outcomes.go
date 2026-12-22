package router

// Route feedback from production instead of from a paid eval.
// Every cycle already ledgers the model it ran on, what it cost and whether it finished (Outcome), so "is this band routed to the right model" is answerable from cycles that were going to run anyway.
// eval/ answers the same question with real spend on a fixed workload; this answers it continuously on real work, and the two disagree usefully.

import (
	"bufio"
	"encoding/json"
	"os"
	"sort"
)

// ModelOutcome is one model's measured record over a ledger.
// CostPerSuccess is the number to compare bands on: an arm that ships less for less money has not won.
type ModelOutcome struct {
	Model          string  `json:"model"`
	Cycles         int     `json:"cycles"`
	Succeeded      int     `json:"succeeded"`
	Failed         int     `json:"failed"`
	Escalated      int     `json:"escalated"`
	ZeroWork       int     `json:"zero_work"` // ledgered cycles that did nothing — a routing choice that cannot run is a routing fact
	CostUSD        float64 `json:"cost_usd"`
	CostPerSuccess float64 `json:"cost_per_success"`
	ShipRate       float64 `json:"ship_rate"`
}

// SummarizeOutcomes folds a usage ledger into per-model performance, best ship-rate first.
// A ledger written before Outcome existed reports everything as succeeded; that is the honest reading, since those cycles recorded no failure either way.
func SummarizeOutcomes(path string) []ModelOutcome {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	by := map[string]*ModelOutcome{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var rec UsageRecord
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		model := rec.Model
		if model == "" {
			model = "(unrecorded)"
		}
		m := by[model]
		if m == nil {
			m = &ModelOutcome{Model: model}
			by[model] = m
		}
		m.Cycles++
		m.CostUSD += rec.CostUSD
		switch rec.Outcome {
		case "fail":
			m.Failed++
		case "escalated":
			m.Escalated++
		default:
			m.Succeeded++
		}
		// A cycle at one turn and no cost did nothing whatever its Outcome says, and it is the routing failure a cost total hides completely.
		if rec.Turns <= 1 && rec.CostUSD == 0 {
			m.ZeroWork++
		}
	}

	out := make([]ModelOutcome, 0, len(by))
	for _, m := range by {
		productive := m.Succeeded - m.ZeroWork
		if productive > 0 {
			m.CostPerSuccess = m.CostUSD / float64(productive)
		}
		if m.Cycles > 0 {
			m.ShipRate = float64(productive) / float64(m.Cycles)
		}
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ShipRate != out[j].ShipRate {
			return out[i].ShipRate > out[j].ShipRate
		}
		return out[i].Cycles > out[j].Cycles
	})
	return out
}
