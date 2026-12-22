package runner

// Context-tax scoring: what a proposed read-less change would have saved on cycles that already ran.
//
// `loopctl observations` names a lever per cycle, but a lever is a direction, not a number.
// This is the number: a frozen corpus of real cycle bills, decomposed with the repo's own validated model, and a scorer that applies a candidate to it.
// It answers "is this change worth making" BEFORE the change is made and before any cycle is paid for.
//
// The model, within 0.5% of a real 360-turn cycle:
//
//	total cache read = base × turns + Σ(added × turns remaining)
//
// Every token entering the context is re-paid on every later turn, so a term's SHARE of the bill is what a lever can remove.
// The terms are disjoint by construction — base is the prompt, the rest is per-tool accumulation — so combining candidates that hit different terms is additive, and the scorer relies on that.
//
// What this cannot do: predict behaviour. It says a lever removes N% of the read; it cannot say the cycle still ships with less context.
// A live before/after on `loopctl observations` is the confirmation, and this is the thing that decides which candidate is worth paying for that confirmation.

import "fmt"

// ContextCycle is one real cycle's bill, decomposed into the terms a lever can attack.
// Shares are fractions of that cycle's total cache read and sum to ~1.
//
// Provenance is load-bearing, as it is for MessageCorpus: every entry was measured from the transcript of a real cycle.
// A hand-written entry must not score a point, so the corpus may GROW but never be edited.
type ContextCycle struct {
	Src        string  // label of the measured cycle
	Turns      int     // assistant turns carrying usage
	CacheK     int     // total cache read, thousands of tokens
	BaseShare  float64 // the prompt, re-paid every turn: base × turns / cache read
	ReadShare  float64 // Read-tool additions, re-paid over the turns that follow them
	BashShare  float64 // Bash-output additions, same
	OtherShare float64 // Edit/Write/Agent/Glob/Grep additions
	DocsOfRead float64 // fraction of Read additions whose path is a .md or under docs/ — the only part docs-slice can reach
}

// ContextCorpus is the frozen set, measured from eleven cycles of one loop.
func ContextCorpus() []ContextCycle {
	return []ContextCycle{
		{"cycle-01", 135, 20383, 0.32, 0.44, 0.22, 0.06, 0.50},
		{"cycle-02", 142, 26226, 0.33, 0.40, 0.23, 0.05, 0.73},
		{"cycle-03", 146, 23281, 0.38, 0.32, 0.26, 0.05, 0.72},
		{"cycle-04", 61, 6180, 0.48, 0.42, 0.07, 0.07, 0.67},
		{"cycle-05", 88, 10382, 0.52, 0.34, 0.13, 0.04, 0.86},
		{"cycle-06", 92, 10414, 0.54, 0.30, 0.13, 0.05, 0.98},
		{"cycle-07", 144, 29057, 0.30, 0.47, 0.15, 0.08, 0.84},
		{"cycle-08", 120, 21071, 0.35, 0.38, 0.22, 0.06, 0.51},
		{"cycle-09", 163, 32389, 0.31, 0.12, 0.16, 0.43, 0.93},
		{"cycle-10", 166, 26237, 0.39, 0.26, 0.29, 0.06, 0.49},
		{"cycle-11", 120, 14751, 0.50, 0.25, 0.22, 0.05, 1.00},
	}
}

// ContextLevers is one candidate, or a combination of them, expressed as the fraction each removes from the term it attacks.
type ContextLevers struct {
	// SliceDocs is the fraction of DOCS read bytes a slicing tool removes. docs-slice.sh measured 0.756 on one real docs directory.
	SliceDocs float64
	// TrimPrompt is the fraction of the per-cycle prompt removed. It attacks base, which is re-paid on every turn, so its saving scales with turns.
	TrimPrompt float64
	// BoundBash is the fraction of Bash output removed by reading tails instead of whole outputs.
	BoundBash float64
}

// ContextScore is one candidate's result over the whole corpus.
type ContextScore struct {
	Name     string  `json:"name"`
	BeforeK  int     `json:"before_k"`  // cache read across the corpus, thousands
	AfterK   int     `json:"after_k"`   // same, with the levers applied
	CutPct   float64 `json:"cut_pct"`   // percent of cache read removed
	WorstPct float64 `json:"worst_pct"` // the cycle it helps least, so a mean cannot hide a lever that only works on one shape of cycle
	BestPct  float64 `json:"best_pct"`
}

// ScoreContext applies levers to every corpus cycle and totals the saving.
// Terms are disjoint, so a combination is the sum of what each lever removes — no interaction term, which is exactly why combinations are worth scoring here rather than guessing at them.
func ScoreContext(name string, l ContextLevers) ContextScore {
	s := ContextScore{Name: name, WorstPct: 100}
	for _, c := range ContextCorpus() {
		cut := c.BaseShare*l.TrimPrompt + c.ReadShare*c.DocsOfRead*l.SliceDocs + c.BashShare*l.BoundBash
		before := float64(c.CacheK)
		after := before * (1 - cut)
		s.BeforeK += c.CacheK
		s.AfterK += int(after)
		pct := cut * 100
		s.WorstPct = min(s.WorstPct, pct)
		s.BestPct = max(s.BestPct, pct)
	}
	if s.BeforeK > 0 {
		s.CutPct = float64(s.BeforeK-s.AfterK) / float64(s.BeforeK) * 100
	}
	return s
}

// ContextBench scores every candidate and every combination that hits distinct terms.
// SliceDocs is fixed at docs-slice.sh's own measured ratio; the prompt trim is swept because nobody has committed to a trim size yet, and the sweep is what says how big a trim would have to be to matter.
func ContextBench() []ContextScore {
	const sliced = 0.756 // docs-slice.sh, measured on a real corpus
	out := []ContextScore{
		ScoreContext("baseline", ContextLevers{}),
		ScoreContext("C1 docs-slice", ContextLevers{SliceDocs: sliced}),
	}
	for _, trim := range []float64{0.10, 0.20, 0.30, 0.50} {
		out = append(out, ScoreContext(fmt.Sprintf("C2 prompt-trim %.0f%%", trim*100), ContextLevers{TrimPrompt: trim}))
	}
	out = append(out,
		ScoreContext("C3 bound-bash 50%", ContextLevers{BoundBash: 0.50}),
		ScoreContext("C1+C2 (slice + trim 30%)", ContextLevers{SliceDocs: sliced, TrimPrompt: 0.30}),
		ScoreContext("C1+C3 (slice + bash)", ContextLevers{SliceDocs: sliced, BoundBash: 0.50}),
		ScoreContext("C1+C2+C3 (all three)", ContextLevers{SliceDocs: sliced, TrimPrompt: 0.30, BoundBash: 0.50}),
	)
	return out
}
