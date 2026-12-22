package runner

import "testing"

// TestScoreContextIsAdditiveAcrossTerms pins the one property the whole comparison rests on: because base, Read and Bash are disjoint terms of the same bill, a combination must remove exactly what its parts remove separately.
// If this ever fails, combinations in the matrix are double-counting and every "C1+C2" number in EXPERIMENTS.md is inflated.
func TestScoreContextIsAdditiveAcrossTerms(t *testing.T) {
	c1 := ScoreContext("c1", ContextLevers{SliceDocs: 0.756})
	c2 := ScoreContext("c2", ContextLevers{TrimPrompt: 0.30})
	both := ScoreContext("both", ContextLevers{SliceDocs: 0.756, TrimPrompt: 0.30})
	sum := c1.CutPct + c2.CutPct
	if diff := both.CutPct - sum; diff > 0.5 || diff < -0.5 {
		t.Fatalf("combination is not additive: C1 %.1f%% + C2 %.1f%% = %.1f%%, combined scored %.1f%%", c1.CutPct, c2.CutPct, sum, both.CutPct)
	}
}

// TestScoreContextBaselineRemovesNothing guards the obvious regression: an empty lever set must be a no-op, or every candidate is scored against a moved baseline.
func TestScoreContextBaselineRemovesNothing(t *testing.T) {
	b := ScoreContext("baseline", ContextLevers{})
	if b.CutPct != 0 || b.BeforeK != b.AfterK {
		t.Fatalf("baseline is not a no-op: cut %.2f%%, %dk -> %dk", b.CutPct, b.BeforeK, b.AfterK)
	}
}

// TestSliceDocsCannotExceedTheDocsHalfOfReads pins the honest ceiling on docs-slice: it can never remove more than the docs fraction of the Read term, however good the slicing gets.
// Written because the plan's first draft priced slicing against the WHOLE read, which is where a 2x overstatement would come from.
func TestSliceDocsCannotExceedTheDocsHalfOfReads(t *testing.T) {
	perfect := ScoreContext("perfect slicing", ContextLevers{SliceDocs: 1.0})
	var ceiling, total float64
	for _, c := range ContextCorpus() {
		ceiling += float64(c.CacheK) * c.ReadShare * c.DocsOfRead
		total += float64(c.CacheK)
	}
	want := ceiling / total * 100
	if perfect.CutPct > want+0.5 {
		t.Fatalf("slicing scored %.1f%% but the docs half of reads is only %.1f%% of the bill", perfect.CutPct, want)
	}
}
