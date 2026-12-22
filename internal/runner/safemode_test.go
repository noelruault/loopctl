package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/noelruault/loopctl/internal/loop"
)

// scriptSpecExec returns scripted per-cycle outputs AND records the cycleSpec of
// each call, so a test can assert BOTH the state transitions (what the loop did
// next) and the routing (which model / diagnostic flag each cycle carried).
type scriptSpecExec struct {
	outputs []string
	dflt    string
	specs   []cycleSpec
	calls   int
}

func (e *scriptSpecExec) runCycle(env []string, spec cycleSpec) (string, error) {
	e.specs = append(e.specs, spec)
	i := e.calls
	e.calls++
	if i < len(e.outputs) {
		return e.outputs[i], nil
	}
	return e.dflt, nil
}

// newSpecRunner wires a Runner around a scriptSpecExec with all other seams faked
// and a real prompt file, mirroring newTestRunner.
func newSpecRunner(t *testing.T, cfg loop.Config, ex *scriptSpecExec) *Runner {
	t.Helper()
	dir := t.TempDir()
	promptPath := filepath.Join(dir, "p.prompt")
	if err := os.WriteFile(promptPath, []byte("build the next ticket"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &Runner{
		Cfg:         cfg,
		PromptFile:  promptPath,
		PersonaFile: filepath.Join(dir, "nonexistent-persona.md"),
		Exec:        ex,
		Clock:       newFakeClock(),
		Net:         &fakeNet{after: true},
		Pauser:      &fakePauser{},
		log:         &fakeLog{},
	}
}

func safeModeCfg() loop.Config {
	c := testCfg()
	c.Model = "sonnet"
	c.SafeMode = true
	c.SafeModel = "haiku"
	return c
}

// TestSafeModeStateMachine is the core red -> diagnostic -> normal transition.
// Cycle 1 (normal, sonnet) comes back RED. Safe mode must NOT retry at full
// power: cycle 2 is a DIAGNOSTIC cycle on the cheap SAFE_MODEL (haiku). Cycle 3
// resumes NORMAL ops on the primary model (sonnet) — the latch clears after one
// diagnostic cycle.
func TestSafeModeStateMachine(t *testing.T) {
	ex := &scriptSpecExec{outputs: []string{
		"gate red on T08 (attempt 1): tests failing", // 1: normal cycle, red
		"safe mode: split T08 into T08a+T08b",        // 2: diagnostic cycle
		"shipped T08a green\nbacklog empty",          // 3: normal cycle, stop
	}}
	r := newSpecRunner(t, safeModeCfg(), ex)

	if got := r.Run(100); got != 3 {
		t.Fatalf("consumed %d cycles, want 3", got)
	}
	if len(ex.specs) != 3 {
		t.Fatalf("exec called %d times, want 3", len(ex.specs))
	}
	// Cycle 1: normal, primary model.
	if ex.specs[0].Diagnostic {
		t.Errorf("cycle 1 should be normal, got Diagnostic=true")
	}
	if ex.specs[0].Model != "sonnet" {
		t.Errorf("cycle 1 Model = %q, want sonnet", ex.specs[0].Model)
	}
	// Cycle 2: diagnostic on the safe model.
	if !ex.specs[1].Diagnostic {
		t.Errorf("cycle 2 should be the diagnostic cycle, got Diagnostic=false")
	}
	if ex.specs[1].Model != "haiku" {
		t.Errorf("cycle 2 Model = %q, want haiku (SAFE_MODEL)", ex.specs[1].Model)
	}
	// Cycle 3: back to normal on the primary model — latch cleared.
	if ex.specs[2].Diagnostic {
		t.Errorf("cycle 3 should be normal again, got Diagnostic=true")
	}
	if ex.specs[2].Model != "sonnet" {
		t.Errorf("cycle 3 Model = %q, want sonnet", ex.specs[2].Model)
	}
	if r.diagNext {
		t.Errorf("diagNext should be cleared after the diagnostic cycle")
	}
}

// TestSafeModeOffIsUnchanged: with SAFE_MODE off, a red cycle is followed by a
// normal cycle on the primary model (the historic retry-at-full-power behavior) —
// no diagnostic cycle is ever issued.
func TestSafeModeOffIsUnchanged(t *testing.T) {
	cfg := testCfg()
	cfg.Model = "sonnet"
	cfg.SafeMode = false
	ex := &scriptSpecExec{outputs: []string{
		"gate red on T08 (attempt 1): tests failing",
		"shipped T08 green\nbacklog empty",
	}}
	r := newSpecRunner(t, cfg, ex)

	r.Run(100)
	for i, s := range ex.specs {
		if s.Diagnostic {
			t.Errorf("cycle %d Diagnostic=true, want false (safe mode off)", i+1)
		}
		if s.Model != "sonnet" {
			t.Errorf("cycle %d Model = %q, want sonnet", i+1, s.Model)
		}
	}
	if r.diagNext {
		t.Errorf("diagNext must stay false when SAFE_MODE is off")
	}
}

// TestSafeModeReArmsPerRedCycle: a diagnostic cycle never re-arms itself (it is
// not red), but a SUBSEQUENT normal red cycle arms a fresh diagnostic. The
// machine is strictly red -> diagnostic -> normal, repeatable: F,T,F,T,F.
func TestSafeModeReArmsPerRedCycle(t *testing.T) {
	ex := &scriptSpecExec{outputs: []string{
		"gate red on T08: tests failing",  // 1 normal red -> arm
		"safe mode: split T08",            // 2 diagnostic (not red)
		"gate red on T08a: tests failing", // 3 normal red again -> arm
		"safe mode: split T08a",           // 4 diagnostic
		"backlog empty",                   // 5 normal, stop
	}}
	r := newSpecRunner(t, safeModeCfg(), ex)

	r.Run(100)
	want := []bool{false, true, false, true, false}
	if len(ex.specs) != len(want) {
		t.Fatalf("exec called %d times, want %d", len(ex.specs), len(want))
	}
	for i, w := range want {
		if ex.specs[i].Diagnostic != w {
			t.Errorf("cycle %d Diagnostic = %v, want %v", i+1, ex.specs[i].Diagnostic, w)
		}
	}
}

// TestSafeModelDefaultsToHaiku: an empty SAFE_MODEL falls back to haiku at the
// diagnostic cycle (matches the doc default).
func TestSafeModelDefaultsToHaiku(t *testing.T) {
	cfg := testCfg()
	cfg.Model = "sonnet"
	cfg.SafeMode = true
	cfg.SafeModel = "" // unset
	ex := &scriptSpecExec{outputs: []string{
		"gate red on T08: tests failing",
		"backlog empty",
	}}
	r := newSpecRunner(t, cfg, ex)

	r.Run(100)
	if len(ex.specs) < 2 {
		t.Fatalf("want >=2 cycles, got %d", len(ex.specs))
	}
	if !ex.specs[1].Diagnostic || ex.specs[1].Model != "haiku" {
		t.Errorf("diagnostic cycle model = %q (diag=%v), want haiku", ex.specs[1].Model, ex.specs[1].Diagnostic)
	}
}

// TestIsGateRed table-checks the red-gate probe.
func TestIsGateRed(t *testing.T) {
	tests := []struct {
		out  string
		want bool
	}{
		{"gate red on T08 (attempt 1): tests failing", true},
		{"GATE RED", true},
		{"the red gate blocked the ship", true},
		{"gate: red", true},
		{"3 tests failing after the change", true},
		{"shipped T01 green", false},
		{"backlog empty", false},
		{"all gates green, tests passing", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isGateRed(tt.out); got != tt.want {
			t.Errorf("isGateRed(%q) = %v, want %v", tt.out, got, tt.want)
		}
	}
}
