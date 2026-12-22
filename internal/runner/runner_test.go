package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/noelruault/loopctl/internal/loop"
)

// --- fakes --------------------------------------------------------------------

// fakeExec scripts per-cycle outputs. Each runCycle pops the next script entry and records the CLAUDE_CONFIG_DIR it was invoked with, so a change of login would be observable.
// A missing script entry (ran off the end) returns a benign default so a test that under-scripts fails loudly rather than hanging.
type fakeExec struct {
	outputs     []string // one per runCycle call, in order
	calls       int
	seenConfigs []string // CLAUDE_CONFIG_DIR env observed on each call
	seenPrompts []string
	dflt        string // returned when outputs is exhausted
	timeouts    []bool // per call: true -> return exec.ExitError(124), i.e. killed by CYCLE_TIMEOUT
}

func (f *fakeExec) runCycle(env []string, spec cycleSpec) (string, error) {
	f.seenPrompts = append(f.seenPrompts, spec.Prompt)
	cfg := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") {
			cfg = strings.TrimPrefix(kv, "CLAUDE_CONFIG_DIR=")
		}
	}
	f.seenConfigs = append(f.seenConfigs, cfg)
	i := f.calls
	f.calls++
	var err error
	if i < len(f.timeouts) && f.timeouts[i] {
		err = timeoutErr()
	}
	if i < len(f.outputs) {
		return f.outputs[i], err
	}
	return f.dflt, err
}

// timeoutErr produces the exact shape `timeout` hands the executor when it fires — a real
// *exec.ExitError carrying 124, from a real process, so the test exercises the same errors.As path production does rather than a hand-rolled stand-in.
func timeoutErr() error { return exec.Command("sh", "-c", "exit 124").Run() }

// fakeClock is a virtual clock: now() returns a monotonically advancing time, sleep(d) advances it. It never blocks and records total slept + a per-duration count so tests can assert "slept 30s N times".
type fakeClock struct {
	t          time.Time
	slept      time.Duration
	sleepCalls []time.Duration
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 7, 2, 3, 0, 0, 0, time.Local)}
}
func (c *fakeClock) now() time.Time { return c.t }
func (c *fakeClock) sleep(d time.Duration) {
	c.slept += d
	c.sleepCalls = append(c.sleepCalls, d)
	c.t = c.t.Add(d)
}

// fakeNet scripts connectivity: it pops from `seq` (true=online) each online() call; once seq is exhausted it returns `after`.
type fakeNet struct {
	seq   []bool
	calls int
	after bool
}

func (n *fakeNet) online() bool {
	i := n.calls
	n.calls++
	if i < len(n.seq) {
		return n.seq[i]
	}
	return n.after
}

// fakePauser records pauseSelf calls without actually SIGSTOPping the test process (which would freeze the test run). pauseSelf returns immediately, standing in for an instant resume.
type fakePauser struct{ calls int }

func (p *fakePauser) pauseSelf() { p.calls++ }

// fakeLog collects log lines.
type fakeLog struct{ lines []string }

func (l *fakeLog) write(line string) { l.lines = append(l.lines, line) }
func (l *fakeLog) joined() string    { return strings.Join(l.lines, "\n") }
func (l *fakeLog) count(sub string) int {
	n := 0
	for _, ln := range l.lines {
		if strings.Contains(ln, sub) {
			n++
		}
	}
	return n
}

// newTestRunner wires a Runner with all fakes, and a real prompt file in a temp dir. It returns the runner plus its fakes for assertions.
func newTestRunner(t *testing.T, cfg loop.Config, ex executor, ck *fakeClock, net *fakeNet, lg *fakeLog) *Runner {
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
		Clock:       ck,
		Net:         net,
		Pauser:      &fakePauser{},
		log:         lg,
	}
}

func testCfg() loop.Config {
	return loop.Config{
		Key:          "demo",
		Label:        "Demo",
		Target:       "/tmp",
		Branch:       "main",
		Log:          "/dev/null",
		CycleTimeout: 1800,
	}
}

// --- happy path ---------------------------------------------------------------

// TestRunHappyPath: executor returns the stop sentinel on cycle 2 -> loop stops after consuming exactly 2 cycles, and logs "backlog empty — stopping".
func TestRunHappyPath(t *testing.T) {
	ex := &fakeExec{outputs: []string{
		"shipped ticket 1\nall green",
		"shipped ticket 2\nbacklog empty",
	}}
	ck := newFakeClock()
	net := &fakeNet{after: true} // always online
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)

	got := r.Run(100)
	if got != 2 {
		t.Fatalf("consumed %d cycles, want 2", got)
	}
	if ex.calls != 2 {
		t.Errorf("executor called %d times, want 2", ex.calls)
	}
	if lg.count("backlog empty — stopping") != 1 {
		t.Errorf("expected exactly one stop log line, got:\n%s", lg.joined())
	}
	if lg.count("done after 2 cycle(s)") != 1 {
		t.Errorf("expected 'done after 2 cycle(s)', got:\n%s", lg.joined())
	}
	// One inter-cycle sleep of 5s (after cycle 1; cycle 2 stops before its sleep).
	if ck.slept != 5*time.Second {
		t.Errorf("total slept = %v, want 5s", ck.slept)
	}
}

// TestRunReachesMax: no sentinel ever -> loop runs exactly n cycles.
func TestRunReachesMax(t *testing.T) {
	ex := &fakeExec{dflt: "did some work, still going"}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)

	if got := r.Run(3); got != 3 {
		t.Fatalf("consumed %d cycles, want 3", got)
	}
	if ex.calls != 3 {
		t.Errorf("executor called %d times, want 3", ex.calls)
	}
	if lg.count("done after 3 cycle(s)") != 1 {
		t.Errorf("want 'done after 3 cycle(s)', got:\n%s", lg.joined())
	}
}

// --- offline gate -------------------------------------------------------------

// TestOfflineGate: net is down 3 times then up. The offline gate must wait 30s ×3
// WITHOUT consuming a cycle, then run exactly one (sentinel) cycle.
func TestOfflineGate(t *testing.T) {
	ex := &fakeExec{outputs: []string{"backlog empty"}}
	ck := newFakeClock()
	// online() sequence: false,false,false (gate spins 3×), true (gate passes), then true for any later check.
	net := &fakeNet{seq: []bool{false, false, false, true}, after: true}
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)

	got := r.Run(100)
	if got != 1 {
		t.Fatalf("consumed %d cycles, want 1 (offline waits burn no cycle)", got)
	}
	if ex.calls != 1 {
		t.Errorf("executor called %d times, want 1", ex.calls)
	}
	if n := lg.count("offline — waiting 30s (no cycle consumed)"); n != 3 {
		t.Errorf("offline log lines = %d, want 3", n)
	}
	// 3 offline sleeps of 30s = 90s; the single cycle hits the sentinel so no 5s settle.
	if ck.slept != 90*time.Second {
		t.Errorf("total slept = %v, want 90s (3×30s offline)", ck.slept)
	}
}

// --- network error mid-cycle --------------------------------------------------

// TestNetworkErrorRollback: cycle 1 output is a network error -> counter rolls back (no cycle burned), loop waits for connectivity, then cycle 1 (re-run) returns the sentinel. Net final result: exactly 1 cycle consumed.
func TestNetworkErrorRollback(t *testing.T) {
	ex := &fakeExec{outputs: []string{
		"Error: unable to connect to API",
		"backlog empty",
	}}
	ck := newFakeClock()
	// Sequence of online() checks:
	//  - offline gate before cycle 1: true
	//  - after net error: wait-for-connectivity loop: false, true
	//  - offline gate before the retried cycle: true
	net := &fakeNet{seq: []bool{true, false, true, true}, after: true}
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)

	got := r.Run(100)
	if got != 1 {
		t.Fatalf("consumed %d cycles, want 1 (network error rolls back)", got)
	}
	if ex.calls != 2 {
		t.Errorf("executor called %d times, want 2 (error + retry)", ex.calls)
	}
	if lg.count("network error mid-cycle — waiting for connectivity (no cycle consumed)") != 1 {
		t.Errorf("missing network-error log, got:\n%s", lg.joined())
	}
	// Two "cycle 1/100" begin lines: the rolled-back one and the retry both use i=1.
	if lg.count("cycle 1/100 — building next ticket") != 2 {
		t.Errorf("expected 2 'cycle 1/100' begin lines (rollback reran i=1), got:\n%s", lg.joined())
	}
}

// --- spin guard: fast + empty output = startup/auth fault ---------------------

// TestEmptyOutputDoesNotSpin: an instant-empty cycle means the agent CLI never started (missing or not logged in). It must not burn a cycle, and each one in a row backs off longer.
func TestEmptyOutputDoesNotSpin(t *testing.T) {
	ex := &fakeExec{outputs: []string{"", "   \n ", "backlog empty"}}
	ck := newFakeClock()
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, &fakeNet{after: true}, lg)

	if got := r.Run(100); got != 1 {
		t.Fatalf("consumed %d cycles, want 1 (empty faults never burn a cycle)", got)
	}
	if ex.calls != 3 {
		t.Errorf("executor called %d times, want 3", ex.calls)
	}
	if lg.count("not logged in") != 2 {
		t.Errorf("want 2 'not logged in' warnings, got:\n%s", lg.joined())
	}
	if want := []time.Duration{30 * time.Second, 60 * time.Second}; !reflect.DeepEqual(ck.sleepCalls, want) {
		t.Errorf("back-off = %v, want %v", ck.sleepCalls, want)
	}
}

// --- usage limits ---------------------------------------------------------------

// TestLimitWaitsForReset: a usage limit is waited out on the login the run started with. It burns no cycle, and it never moves the run to another configured profile.
func TestLimitWaitsForReset(t *testing.T) {
	ex := &fakeExec{outputs: []string{
		"hit your session limit. resets 5am",
		"hit your session limit. resets 5am",
		"backlog empty",
	}}
	ck := newFakeClock() // 03:00 local, so the first wait is 2h + 60s and the second, asked at 05:01, is for tomorrow
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, &fakeNet{after: true}, lg)
	r.profile, r.acct = "work", loop.AccountEnv{ConfigDir: "/profiles/work"}

	if got := r.Run(100); got != 1 {
		t.Fatalf("consumed %d cycles, want 1 (limits never burn a cycle)", got)
	}
	if lg.count("profile work limited — waiting 7260s for reset (no cycle consumed)") != 1 {
		t.Errorf("missing reset-wait log, got:\n%s", lg.joined())
	}
	if lg.count("limited — waiting") != 2 {
		t.Errorf("want one wait per limit, got:\n%s", lg.joined())
	}
	for _, d := range ck.sleepCalls {
		if d > 60*time.Second {
			t.Errorf("reset sleep chunk %v exceeds 60s, the bound on how stale the wall-clock check gets", d)
		}
	}
	if want := []string{"/profiles/work", "/profiles/work", "/profiles/work"}; !reflect.DeepEqual(ex.seenConfigs, want) {
		t.Errorf("cycles ran on %v, want %v", ex.seenConfigs, want)
	}
}

// TestPersonaAppended: when the persona file is readable, its contents are passed to the executor as the persona arg (which the real impl turns into
// --append-system-prompt). Verify via a recording executor.
func TestPersonaAppended(t *testing.T) {
	dir := t.TempDir()
	promptPath := filepath.Join(dir, "p.prompt")
	personaPath := filepath.Join(dir, "persona.md")
	os.WriteFile(promptPath, []byte("do the thing"), 0o644)
	os.WriteFile(personaPath, []byte("be terse"), 0o644)

	var gotPersona, gotPrompt string
	rec := &recordExec{fn: func(prompt, persona string) string {
		gotPrompt, gotPersona = prompt, persona
		return "backlog empty"
	}}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	r := &Runner{
		Cfg:         testCfg(),
		PromptFile:  promptPath,
		PersonaFile: personaPath,
		Exec:        rec,
		Clock:       ck,
		Net:         net,
		log:         lg,
	}
	r.Run(100)
	if gotPrompt != "do the thing" {
		t.Errorf("prompt = %q, want 'do the thing'", gotPrompt)
	}
	if gotPersona != "be terse" {
		t.Errorf("persona = %q, want 'be terse'", gotPersona)
	}
}

// recordExec is a minimal executor for capturing the prompt/persona args.
type recordExec struct {
	fn func(prompt, persona string) string
}

func (e *recordExec) runCycle(env []string, spec cycleSpec) (string, error) {
	return e.fn(spec.Prompt, spec.Persona), nil
}

// TestMissingPromptAborts: a missing prompt file logs FATAL and stops before any cycle is consumed.
func TestMissingPromptAborts(t *testing.T) {
	ex := &fakeExec{dflt: "unused"}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)
	r.PromptFile = filepath.Join(t.TempDir(), "does-not-exist.prompt")

	if got := r.Run(5); got != 0 {
		t.Fatalf("consumed %d cycles, want 0 (missing prompt aborts)", got)
	}
	if ex.calls != 0 {
		t.Errorf("executor must not run without a prompt, ran %d times", ex.calls)
	}
	if lg.count("FATAL: no prompt file") != 1 {
		t.Errorf("want FATAL prompt log, got:\n%s", lg.joined())
	}
}

// --- pause guards -------------------------------------------------------------

// TestStallGuardPausesOnFastRepeats: StallLimit fast cycles with the SAME summary in a row -> the loop pauses itself once and logs a no-progress warning. (fakeClock never advances mid-cycle, so every cycle is "fast" under MinCycleSecs.)
func TestStallGuardPausesOnFastRepeats(t *testing.T) {
	ex := &fakeExec{dflt: "refined backlog"}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	cfg := testCfg()
	cfg.StallLimit = 3
	cfg.MinCycleSecs = 120
	r := newTestRunner(t, cfg, ex, ck, net, lg)
	fp := &fakePauser{}
	r.Pauser = fp

	r.Run(3) // 3 identical fast cycles == StallLimit -> pause on the 3rd, then loop hits max.
	if fp.calls != 1 {
		t.Fatalf("pauseSelf called %d times, want 1", fp.calls)
	}
	if lg.count("no progress") != 1 {
		t.Errorf("want one no-progress warning, got:\n%s", lg.joined())
	}
	if lg.count("resumed") != 1 {
		t.Errorf("want a resumed line after the pause, got:\n%s", lg.joined())
	}
}

// TestStallGuardIgnoresDistinctSummaries: fast cycles that each ship a DIFFERENT ticket are real progress and must never trip the guard.
func TestStallGuardIgnoresDistinctSummaries(t *testing.T) {
	ex := &fakeExec{outputs: []string{"built p01", "built p02", "built p03", "built p04"}}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	cfg := testCfg()
	cfg.StallLimit = 3
	cfg.MinCycleSecs = 120
	r := newTestRunner(t, cfg, ex, ck, net, lg)
	fp := &fakePauser{}
	r.Pauser = fp

	if got := r.Run(4); got != 4 {
		t.Fatalf("consumed %d cycles, want 4", got)
	}
	if fp.calls != 0 {
		t.Fatalf("distinct summaries must not pause; pauseSelf called %d times", fp.calls)
	}
}

// TestAgentPauseSentinel: a cycle ending in `pause: <reason>` parks the loop with the reason surfaced, regardless of the stall guard.
func TestAgentPauseSentinel(t *testing.T) {
	ex := &fakeExec{outputs: []string{"tried and failed\npause: token needs D1 + KV scope"}}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)
	fp := &fakePauser{}
	r.Pauser = fp

	r.Run(1)
	if fp.calls != 1 {
		t.Fatalf("pauseSelf called %d times, want 1", fp.calls)
	}
	if lg.count("agent paused the loop: token needs D1 + KV scope") != 1 {
		t.Errorf("want the agent's pause reason logged, got:\n%s", lg.joined())
	}
}

// errEnvelope builds a well-formed --output-format json envelope the CLI marks is_error, carrying a distinct Request ID per cycle.
// The distinct ID is the point: it is exactly what a real Opus-5 safeguard refusal emits, and it is what defeated the summary-repeat stall guard (each cycle's summary differed, so "repeated verbatim" never held) while 284 cycles did no work.
func errEnvelope(reqID string) string {
	return fmt.Sprintf(`{"is_error":true,"num_turns":1,"total_cost_usd":0,"session_id":%q,"result":%q}`,
		"sess-"+reqID, "API Error: Opus 5's safeguards flagged this message. Request ID: "+reqID)
}

// TestErrorEnvelopeStreakPausesRegardlessOfSummary is the general zombie guard's negative control.
// apiErrorStreakLimit is_error cycles in a row park the loop, even though each cycle's summary is distinct (so the stall guard cannot see it) and none of them matches the transient/limit classifiers.
// Remove the step-7b guard and these envelopes are ledgered as clean cycles: pauseSelf is never called and this fails, which is precisely the 284-cycle spin the guard exists to prevent.
func TestErrorEnvelopeStreakPausesRegardlessOfSummary(t *testing.T) {
	ex := &fakeExec{outputs: []string{errEnvelope("req_A"), errEnvelope("req_B"), errEnvelope("req_C")}}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)
	fp := &fakePauser{}
	r.Pauser = fp

	r.Run(apiErrorStreakLimit) // exactly the streak -> pause on the last one
	if fp.calls != 1 {
		t.Fatalf("pauseSelf called %d times, want 1 (%d is_error cycles == apiErrorStreakLimit)", fp.calls, apiErrorStreakLimit)
	}
	if lg.count("is_error and did no work") != apiErrorStreakLimit {
		t.Errorf("want each is_error cycle logged, got:\n%s", lg.joined())
	}
}

// noWorkEnvelope is a CLEAN envelope (is_error unset) reporting one turn and no spend, summarised by a distinct Request ID.
// It is what 7b cannot see and the stall guard cannot see either, so without step 7c they are ledgered as successful cycles.
func noWorkEnvelope(reqID string) string {
	return fmt.Sprintf(`{"is_error":false,"num_turns":1,"total_cost_usd":0,"session_id":%q,"result":%q}`,
		"sess-"+reqID, "Request ID: "+reqID)
}

// TestZeroWorkStreakPausesWithoutIsError is the 7c guard's negative control, and the 7b guard cannot substitute for it: every envelope here is is_error:false, so only the turns+cost test can see them.
// Remove step 7c and these are ledgered as clean cycles at 4 seconds each, for as long as the loop runs.
func TestZeroWorkStreakPausesWithoutIsError(t *testing.T) {
	ex := &fakeExec{outputs: []string{noWorkEnvelope("req_A"), noWorkEnvelope("req_B"), noWorkEnvelope("req_C")}}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)
	fp := &fakePauser{}
	r.Pauser = fp

	r.Run(apiErrorStreakLimit)
	if fp.calls != 1 {
		t.Fatalf("pauseSelf called %d times, want 1 (%d zero-work cycles == apiErrorStreakLimit)", fp.calls, apiErrorStreakLimit)
	}
	if lg.count("did no work: ") != apiErrorStreakLimit { // the colon keeps this off the pause line, which says "did no work —"
		t.Errorf("want each zero-work cycle logged, got:\n%s", lg.joined())
	}
}

// TestOneTurnCycleThatCostMoneyIsWork pins the conjunction that keeps 7c safe. A real cycle can report ONE turn, cost over a dollar and have done work, so turns alone must never park a loop.
func TestOneTurnCycleThatCostMoneyIsWork(t *testing.T) {
	paid := `{"is_error":false,"num_turns":1,"total_cost_usd":1.0939545,"session_id":"sess-paid","result":"Task 1 done: t01 loss. Baseline expected"}`
	ex := &fakeExec{outputs: []string{paid, paid, paid, "backlog empty"}}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)
	fp := &fakePauser{}
	r.Pauser = fp

	r.Run(10)
	if fp.calls != 0 {
		t.Fatalf("a one-turn cycle that cost money is work; pauseSelf called %d times", fp.calls)
	}
}

// TestSingleErrorThenWorkDoesNotPause guards the other edge: an occasional is_error (a one-off flagged prompt) must NOT park a healthy loop. One error, then a real cycle that resets the streak, then the stop sentinel — no pause. This is what stops the guard from being a hair-trigger that halts on any single hiccup.
func TestSingleErrorThenWorkDoesNotPause(t *testing.T) {
	ex := &fakeExec{outputs: []string{errEnvelope("req_once"), "built p01 green", "backlog empty"}}
	ck := newFakeClock()
	net := &fakeNet{after: true}
	lg := &fakeLog{}
	r := newTestRunner(t, testCfg(), ex, ck, net, lg)
	fp := &fakePauser{}
	r.Pauser = fp

	r.Run(10)
	if fp.calls != 0 {
		t.Fatalf("a lone is_error must not pause; pauseSelf called %d times", fp.calls)
	}
}

// TestCycleTimeoutIsVisibleAndNotBurned pins both halves of the fix. A cycle KILLED by CYCLE_TIMEOUT used to be indistinguishable from one that returned nothing: blank summary, cycle consumed. It must now SAY it was killed, and give the cycle back — the model's edits survive in the working tree, so the next cycle continues from them. The second consecutive kill must count, or a ticket too big for the budget retries forever.
func TestCycleTimeoutIsVisibleAndNotBurned(t *testing.T) {
	ex := &fakeExec{outputs: []string{"", "", "backlog empty"}, timeouts: []bool{true, true, false}}
	lg := &fakeLog{}
	r := newTestRunner(t, loop.Config{Key: "feat"}, ex, &fakeClock{}, &fakeNet{after: true}, lg)
	r.Run(3)

	if got := lg.count("no cycle consumed"); got != 1 {
		t.Errorf("first kill should be forgiven exactly once, got %d", got)
	}
	if got := lg.count("KILLED"); got < 2 {
		t.Errorf("both kills must be visible in the log, got %d mentions", got)
	}
	if got := lg.count("AGAIN"); got != 1 {
		t.Errorf("the second consecutive kill must count rather than loop, got %d", got)
	}
	if ex.calls < 3 {
		t.Errorf("the forgiven cycle should have been retried, only %d calls", ex.calls)
	}
}
