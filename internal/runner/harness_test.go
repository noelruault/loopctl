package runner

// Tests for the benchmark harness itself.
// A benchmark whose invariants are unchecked stops being a benchmark the first time someone edits it, and the numbers keep looking authoritative while meaning something else.

import (
	"strings"
	"testing"
	"time"
)

// Every corpus entry must carry provenance.
// This is the rule that keeps the corpus from quietly growing entries invented to make a classifier look good; a message with no source is an assumption, and it must not be able to score a point.
func TestCorpusEntriesCarryProvenance(t *testing.T) {
	for _, e := range MessageCorpus() {
		if strings.TrimSpace(e.Msg) == "" {
			t.Errorf("corpus entry with empty message (src %q)", e.Src)
		}
		if strings.TrimSpace(e.Src) == "" {
			t.Errorf("corpus entry %q has no provenance", e.Msg)
		}
	}
}

// The corpus has to exercise all four classes, or a classifier can score well by never emitting one of them.
func TestCorpusCoversEveryClass(t *testing.T) {
	seen := map[MsgClass]int{}
	for _, e := range MessageCorpus() {
		seen[e.Want]++
	}
	for _, c := range []MsgClass{ClassNormal, ClassTransient, ClassLimit, ClassFatal} {
		if seen[c] == 0 {
			t.Errorf("corpus has no %s entries — that class is unmeasured", c)
		}
	}
}

// Duplicate messages would silently double-weight one case in the score.
func TestCorpusHasNoDuplicateMessages(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range MessageCorpus() {
		if seen[e.Msg] {
			t.Errorf("duplicate corpus message %q — it would count twice", e.Msg)
		}
		seen[e.Msg] = true
	}
}

// The scoreboard must add up: every entry is either correct or listed as a miss.
// Without this a bug in the counter could report a clean sheet while misses were being dropped on the floor.
func TestClassifyBenchAccounting(t *testing.T) {
	res := ClassifyBench()
	if res.Total != len(MessageCorpus()) {
		t.Errorf("Total = %d, want %d", res.Total, len(MessageCorpus()))
	}
	if res.Correct+len(res.Misses) != res.Total {
		t.Errorf("correct(%d) + misses(%d) = %d, want Total %d", res.Correct, len(res.Misses), res.Correct+len(res.Misses), res.Total)
	}
	nfn := 0
	for _, n := range res.FalseNeg {
		nfn += n
	}
	if nfn != len(res.Misses) {
		t.Errorf("false negatives total %d but there are %d misses", nfn, len(res.Misses))
	}
}

// Fault windows must be ordered and must not overlap.
// Overlapping windows would make the fired fault depend on slice order rather than on sim time, and the schedule would stop being frozen in any meaningful sense.
func TestFaultScheduleWindowsAreOrderedAndDisjoint(t *testing.T) {
	var prevEnd time.Duration
	for i, f := range FaultSchedule() {
		if f.Until <= f.From {
			t.Errorf("fault %d (%q) has an empty window %v..%v", i, f.Msg, f.From, f.Until)
		}
		if f.From < prevEnd {
			t.Errorf("fault %d (%q) starts at %v, inside the previous window ending %v", i, f.Msg, f.From, prevEnd)
		}
		if strings.TrimSpace(f.Src) == "" {
			t.Errorf("fault %d (%q) has no provenance", i, f.Msg)
		}
		prevEnd = f.Until
	}
}

// Every injected fault must be a LABELLED corpus entry.
// This is the coupling that stops the two halves of the harness drifting: a fault whose ground truth is not written down anywhere can be argued about after the fact, which is exactly what pre-registration exists to prevent.
func TestEveryFaultIsALabelledCorpusEntry(t *testing.T) {
	labelled := map[string]MsgClass{}
	for _, e := range MessageCorpus() {
		labelled[e.Msg] = e.Want
	}
	for _, f := range FaultSchedule() {
		if _, ok := labelled[f.Msg]; !ok {
			t.Errorf("fault %q is not in MessageCorpus() — its ground truth is unlabelled", f.Msg)
		}
	}
}

// The schedule's anti-rigging shape: it must inject more than one account limit and at least one purely provider-side fault.
// One limit alone could be gamed by a change that hard-codes it, and with no transient fault the schedule would never exercise the distinction the whole study is about.
func TestFaultScheduleShapeIsMeasurable(t *testing.T) {
	labelled := map[string]MsgClass{}
	for _, e := range MessageCorpus() {
		labelled[e.Msg] = e.Want
	}
	limits, transients := 0, 0
	for _, f := range FaultSchedule() {
		switch labelled[f.Msg] {
		case ClassLimit:
			limits++
		case ClassTransient:
			transients++
		}
	}
	if limits < 2 {
		t.Errorf("schedule injects %d account limits, want >= 2 (one the classifier catches, one it does not)", limits)
	}
	if transients < 1 {
		t.Errorf("schedule injects %d transient faults, want >= 1", transients)
	}
}

// faultExec must answer inside a window and delegate outside it, on both boundaries.
// From is inclusive and Until exclusive; getting either edge wrong shifts every fault by one cycle and quietly changes the workload.
func TestFaultExecFiresOnlyInsideItsWindow(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	faults := []Fault{{From: 10 * time.Minute, Until: 20 * time.Minute, Msg: "BOOM", Src: "test"}}

	for _, tc := range []struct {
		at        time.Duration
		wantFault bool
	}{
		{9 * time.Minute, false},
		{10 * time.Minute, true}, // From is inclusive
		{19 * time.Minute, true},
		{20 * time.Minute, false}, // Until is exclusive
		{30 * time.Minute, false},
	} {
		ck := &simClock{t: start.Add(tc.at)}
		st := &simState{}
		ex := &faultExec{inner: stubExec{}, clock: ck, start: start, faults: faults, st: st}
		out, _ := ex.runCycle(nil, cycleSpec{})
		gotFault := out == "BOOM"
		if gotFault != tc.wantFault {
			t.Errorf("at %v: fault=%v, want %v (out %q)", tc.at, gotFault, tc.wantFault, out)
		}
		if st.calls != 1 {
			t.Errorf("at %v: calls=%d, want 1 — the FaultsBurned derivation needs every call counted", tc.at, st.calls)
		}
		wantFaults := 0
		if tc.wantFault {
			wantFaults = 1
		}
		if st.faults != wantFaults {
			t.Errorf("at %v: faults=%d, want %d", tc.at, st.faults, wantFaults)
		}
	}
}

// stubExec stands in for the scenario executor so the window test measures only the fault gate.
type stubExec struct{}

func (stubExec) runCycle(env []string, spec cycleSpec) (string, error) { return "delegated", nil }
