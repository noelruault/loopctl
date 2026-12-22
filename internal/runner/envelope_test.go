package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noelruault/router"
)

// specExec captures the cycleSpec of each call and returns scripted output.
type specExec struct {
	specs []cycleSpec
	out   string
}

func (e *specExec) runCycle(env []string, spec cycleSpec) (string, error) {
	e.specs = append(e.specs, spec)
	return e.out, nil
}

// TestModelEffortBudgetThreaded: MODEL/EFFORT/CYCLE_BUDGET_USD from the config reach the executor's spec.
func TestModelEffortBudgetThreaded(t *testing.T) {
	dir := t.TempDir()
	promptPath := filepath.Join(dir, "demo.prompt")
	os.WriteFile(promptPath, []byte("build"), 0o644)

	cfg := testCfg()
	cfg.Model = "claude-haiku-4-5"
	cfg.Effort = "low"
	cfg.CycleBudgetUSD = 1.5
	ex := &specExec{out: "backlog empty"}
	r := &Runner{
		Cfg:        cfg,
		PromptFile: promptPath,
		Exec:       ex,
		Clock:      newFakeClock(),
		Net:        &fakeNet{after: true},
		log:        &fakeLog{},
	}
	r.Run(3)
	if len(ex.specs) != 1 {
		t.Fatalf("cycles = %d, want 1", len(ex.specs))
	}
	s := ex.specs[0]
	if s.Model != "claude-haiku-4-5" || s.Effort != "low" || s.BudgetUSD != 1.5 {
		t.Errorf("spec routing lost: %+v", s)
	}
}

// TestCycleSpendLedgered: a JSON-envelope cycle appends a ledger record beside the log.
func TestCycleSpendLedgered(t *testing.T) {
	dir := t.TempDir()
	promptPath := filepath.Join(dir, "demo.prompt")
	os.WriteFile(promptPath, []byte("build"), 0o644)

	cfg := testCfg()
	cfg.Log = filepath.Join(dir, "demo.log")
	ex := &specExec{out: `{"result":"backlog empty","session_id":"s","total_cost_usd":0.33,"num_turns":9,"usage":{"input_tokens":100,"output_tokens":200,"cache_read_input_tokens":5000}}`}
	lg := &fakeLog{}
	r := &Runner{
		Cfg:        cfg,
		PromptFile: promptPath,
		Exec:       ex,
		Clock:      newFakeClock(),
		Net:        &fakeNet{after: true},
		log:        lg,
	}
	r.Run(5)
	data, err := os.ReadFile(router.UsagePath(cfg.Log))
	if err != nil {
		t.Fatalf("no ledger written: %v", err)
	}
	if !strings.Contains(string(data), `"cost_usd":0.33`) {
		t.Errorf("ledger missing spend: %s", data)
	}
	// The cost still goes to the ledger; the LOG leads with tokens, the one figure both providers report.
	if !strings.Contains(lg.joined(), "tok (cache") {
		t.Errorf("log line missing the token metric: %s", lg.joined())
	}
}

// TestLoopBudgetPauses: cumulative ledger spend >= LOOP_BUDGET_USD parks the loop before the next cycle instead of burning tokens.
func TestLoopBudgetPauses(t *testing.T) {
	dir := t.TempDir()
	promptPath := filepath.Join(dir, "demo.prompt")
	os.WriteFile(promptPath, []byte("build"), 0o644)

	cfg := testCfg()
	cfg.Log = filepath.Join(dir, "demo.log")
	cfg.LoopBudgetUSD = 0.5
	// Pre-seed the ledger past the cap: the gate must trip on cycle one.
	router.AppendLedger(router.UsagePath(cfg.Log), router.UsageRecord{Cycle: 1, CostUSD: 0.60})

	ex := &specExec{out: "should never run"}
	lg := &fakeLog{}
	// The gate re-reads the ledger after every pause, so a pauser that returns with the ledger unchanged would loop forever. clearingPauser models the human intervention a budget pause waits for: on resume the ledger has been reset.
	pzClear := &clearingPauser{path: router.UsagePath(cfg.Log)}
	r := &Runner{
		Cfg:        cfg,
		PromptFile: promptPath,
		Exec:       ex,
		Clock:      newFakeClock(),
		Net:        &fakeNet{after: true},
		Pauser:     pzClear,
		log:        lg,
	}
	r.Run(2)
	if pzClear.calls == 0 {
		t.Fatal("budget gate never paused")
	}
	if len(ex.specs) == 0 {
		t.Fatal("loop never ran after ledger reset")
	}
	if !strings.Contains(lg.joined(), "loop budget reached") {
		t.Errorf("missing budget log: %s", lg.joined())
	}
}

// clearingPauser simulates the human intervention a budget pause waits for: on resume the ledger has been reset, so the loop may continue.
type clearingPauser struct {
	path  string
	calls int
}

func (p *clearingPauser) pauseSelf() {
	p.calls++
	os.Remove(p.path)
}

// TestLoopBudgetReloadsCeilingOnResume: the human raises LOOP_BUDGET_USD in the .loop while the loop is parked; on resume the gate reads the new ceiling and the loop continues, ledger untouched. Before this the check re-fired against the launch-time value and re-parked in the same second.
func TestLoopBudgetReloadsCeilingOnResume(t *testing.T) {
	dir := t.TempDir()
	promptPath := filepath.Join(dir, "demo.prompt")
	os.WriteFile(promptPath, []byte("build"), 0o644)
	loopPath := filepath.Join(dir, "demo.loop")
	os.WriteFile(loopPath, []byte("TARGET=\"/x\"\nLOOP_BUDGET_USD=0.5\n"), 0o644)

	cfg := testCfg()
	cfg.Log = filepath.Join(dir, "demo.log")
	cfg.LoopBudgetUSD = 0.5
	router.AppendLedger(router.UsagePath(cfg.Log), router.UsageRecord{Cycle: 1, CostUSD: 0.60})

	ex := &specExec{out: "should run once the ceiling is raised"}
	lg := &fakeLog{}
	pz := &raisingPauser{path: loopPath}
	r := &Runner{
		Cfg:        cfg,
		PromptFile: promptPath,
		LoopFile:   loopPath,
		Exec:       ex,
		Clock:      newFakeClock(),
		Net:        &fakeNet{after: true},
		Pauser:     pz,
		log:        lg,
	}
	r.Run(1)
	if pz.calls != 1 {
		t.Fatalf("budget gate paused %d times, want exactly 1", pz.calls)
	}
	if len(ex.specs) == 0 {
		t.Fatal("loop never ran after the ceiling was raised")
	}
	if r.Cfg.LoopBudgetUSD != 5 {
		t.Errorf("ceiling not reloaded: got %v", r.Cfg.LoopBudgetUSD)
	}
	if !strings.Contains(lg.joined(), "loop budget ceiling now $5.00") {
		t.Errorf("missing reload log: %s", lg.joined())
	}
}

// raisingPauser simulates the human raising LOOP_BUDGET_USD in the .loop while the loop is parked.
type raisingPauser struct {
	path  string
	calls int
}

func (p *raisingPauser) pauseSelf() {
	p.calls++
	os.WriteFile(p.path, []byte("TARGET=\"/x\"\nLOOP_BUDGET_USD=5\n"), 0o644)
}
