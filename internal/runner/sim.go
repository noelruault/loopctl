package runner

// Deterministic loop simulator — the experiment harness (autoresearch-style).
//
// It drives the REAL Runner.Run through the same seams the tests use, but with
// a cost/difficulty model of the agent+repo behind the executor seam. Every
// branch runs the identical scripted workload, so metrics are comparable
// across experiment branches with zero tokens burned:
//
//	go run ./cmd/loopsim            # standard scenario -> metrics JSON
//
// The model: a backlog of tickets with difficulty 1..5. A cycle picks the top
// unshipped ticket; the "model" running the cycle has a capability and a $/turn.
// capability >= difficulty ships the ticket; otherwise the cycle is WASTED
// (the spend still happens — exactly like a cheap model failing the green gate).
// Turns and wall-clock scale with difficulty. Everything is deterministic.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/noelruault/loopctl/internal/loop"
)

// SimTicket is one backlog item.
type SimTicket struct {
	ID         string `json:"id"`
	Difficulty int    `json:"difficulty"` // 1 easy .. 5 hard
}

// SimModel prices one claude model inside the simulation.
type SimModel struct {
	Capability  int     `json:"capability"`    // ships tickets with difficulty <= this
	CostPerTurn float64 `json:"cost_per_turn"` // $ per agent turn
	SecsPerTurn int     `json:"secs_per_turn"` // wall clock per turn
}

// Scenario is a full scripted workload.
type Scenario struct {
	Tickets []SimTicket         `json:"tickets"`
	Models  map[string]SimModel `json:"models"`
	Default string              `json:"default_model"` // model used when spec.Model == ""
}

// StandardScenario is THE benchmark workload. Experiments must not change it —
// results across branches are only comparable on the same scenario.
func StandardScenario() Scenario {
	diffs := []int{1, 2, 1, 3, 2, 4, 1, 5, 2, 3, 4, 2}
	ts := make([]SimTicket, len(diffs))
	for i, d := range diffs {
		ts[i] = SimTicket{ID: fmt.Sprintf("T%02d", i+1), Difficulty: d}
	}
	return Scenario{
		Tickets: ts,
		Models: map[string]SimModel{
			// Rough relative economics; absolute numbers don't matter, ratios do.
			"opus":   {Capability: 5, CostPerTurn: 0.100, SecsPerTurn: 40},
			"sonnet": {Capability: 4, CostPerTurn: 0.030, SecsPerTurn: 30},
			"haiku":  {Capability: 2, CostPerTurn: 0.008, SecsPerTurn: 15},
		},
		Default: "opus",
	}
}

// SimMetrics is the comparable result of one simulated run.
type SimMetrics struct {
	Shipped      int     `json:"shipped"`
	Cycles       int     `json:"cycles"`
	WastedCycles int     `json:"wasted_cycles"`
	CostUSD      float64 `json:"cost_usd"`
	SimHours     float64 `json:"sim_hours"`
	Pauses       int     `json:"pauses"`
	Workers      int     `json:"workers"`
	// Backlog is the FINAL ticket count. It equals the original 12 for a plain run, but a safe-mode diagnostic split replaces one ticket with two, so it can grow. The completeness check is Shipped >= Backlog (all work, original + decomposed, drained) — not a hard-coded 12.
	Backlog int `json:"backlog"`
	Splits  int `json:"splits"`
	// Faults counts executor calls answered by a FaultSchedule() window (0 outside -faults mode).
	Faults int `json:"faults,omitempty"`
	// FaultsBurned counts the fault calls the runner charged to its cycle budget instead of rolling back — the ones that cost the loop a cycle it never gets back.
	// Derived rather than observed: every non-fault call is always a counted cycle, so whatever the runner counted beyond those must have been a fault it failed to roll back.
	FaultsBurned int `json:"faults_burned,omitempty"`
}

// simState is the shared "repo": the ticket queue + a backlog.md on disk that
// experiments may read for routing decisions (difficulty is annotated [dN],
// the way a producer loop would annotate it for a consumer).
//
// In the default (mutex) mode next/mu ARE the coordination: a worker pops the
// queue head under the lock. In STIGMERGY (claims != nil) coordination is 100%
// file-based via the claimStore; mu then guards ONLY the metric counters (cost,
// wasted, shipped) — the aggregation a real fleet would do from its ledgers, not
// the ticket assignment.
type simState struct {
	mu      sync.Mutex
	sc      Scenario
	next    int // index of first unshipped ticket (mutex mode)
	wasted  int
	splits  int // safe-mode diagnostic splits performed
	shipped int // shipped count (claims mode; mutex mode reports next)
	cost    float64
	backlog string      // path of the generated backlog.md ("" = skip)
	claims  *claimStore // non-nil = STIGMERGY file-based claiming instead of the queue head
	faults  int         // executor calls answered by a FaultSchedule() window
	calls   int         // total executor calls (fault + real), for the FaultsBurned derivation
}

func (s *simState) writeBacklog() {
	if s.backlog == "" {
		return
	}
	var b strings.Builder
	for i, t := range s.sc.Tickets {
		box := " "
		if i < s.next {
			box = "x"
		}
		fmt.Fprintf(&b, "- [%s] `%s` [d%d] — simulated ticket\n", box, t.ID, t.Difficulty)
	}
	os.WriteFile(s.backlog, []byte(b.String()), 0o644)
}

// simExec implements executor against the shared state. Each worker owns one,
// with its own clock so elapsed time is realistic for the stall guard, and its
// own index w (the worker-N identity written into claim markers).
type simExec struct {
	st    *simState
	clock *simClock
	w     int
}

// modelFor resolves the priced model for a cycle spec.
func (e *simExec) modelFor(spec cycleSpec) SimModel {
	name := spec.Model
	if name == "" {
		name = e.st.sc.Default
	}
	if m, ok := e.st.sc.Models[name]; ok {
		return m
	}
	return e.st.sc.Models[e.st.sc.Default]
}

func (e *simExec) runCycle(env []string, spec cycleSpec) (string, error) {
	if e.st.claims != nil {
		return e.runCycleClaims(spec)
	}
	st := e.st
	st.mu.Lock()
	defer st.mu.Unlock()

	name := spec.Model
	if name == "" {
		name = st.sc.Default
	}
	m, ok := st.sc.Models[name]
	if !ok {
		m = st.sc.Models[st.sc.Default]
	}

	if st.next >= len(st.sc.Tickets) {
		// Backlog drained: the agent notices instantly and stops — one cheap turn.
		e.clock.advance(time.Duration(m.SecsPerTurn) * time.Second)
		return envelopeJSON("backlog empty", m.CostPerTurn, 1, m), nil
	}

	t := st.sc.Tickets[st.next]

	// Safe-mode diagnostic cycle: don't attempt the blocked head ticket — a cheap
	// agent re-scopes it. Replace it in place with two sub-tickets of ceil(d/2)
	// each, at a small fixed diagnostic cost (2 turns at this model's rate). This
	// is the sim mirror of "split the stuck ticket into smaller work". It is not a
	// wasted cycle and it does not advance `next` (the sub-tickets are now at the
	// head, ready for the next normal cycle to ship).
	if spec.Diagnostic {
		const diagTurns = 2
		cost := float64(diagTurns) * m.CostPerTurn
		st.cost += cost
		e.clock.advance(time.Duration(diagTurns*m.SecsPerTurn) * time.Second)
		half := (t.Difficulty + 1) / 2 // ceil(d/2)
		a := SimTicket{ID: t.ID + "a", Difficulty: half}
		b := SimTicket{ID: t.ID + "b", Difficulty: half}
		spliced := make([]SimTicket, 0, len(st.sc.Tickets)+1)
		spliced = append(spliced, st.sc.Tickets[:st.next]...)
		spliced = append(spliced, a, b)
		spliced = append(spliced, st.sc.Tickets[st.next+1:]...)
		st.sc.Tickets = spliced
		st.splits++
		st.writeBacklog()
		return envelopeJSON(fmt.Sprintf("safe mode: split %s (d%d) into %s+%s (d%d each)", t.ID, t.Difficulty, a.ID, b.ID, half), cost, diagTurns, m), nil
	}

	turns := 4 + 3*t.Difficulty
	cost := float64(turns) * m.CostPerTurn
	st.cost += cost
	e.clock.advance(time.Duration(turns*m.SecsPerTurn) * time.Second)

	if m.Capability >= t.Difficulty {
		st.next++
		st.writeBacklog()
		return envelopeJSON(fmt.Sprintf("shipped %s green", t.ID), cost, turns, m), nil
	}
	st.wasted++
	// Distinct summary per attempt so the baseline's stall guard reflects real
	// life (a failing agent reports different red output each try).
	return envelopeJSON(fmt.Sprintf("gate red on %s (attempt %d): tests failing", t.ID, st.wasted), cost, turns, m), nil
}

// ticket returns the scenario ticket with the given id (zero value if absent).
func (sc Scenario) ticket(id string) SimTicket {
	for _, t := range sc.Tickets {
		if t.ID == id {
			return t
		}
	}
	return SimTicket{}
}

// collisionTurns is the cost of a claim-collision cycle: a worker woke up, found
// every unshipped ticket already claimed, and burned a short diagnostic cycle
// with no ticket built. This is the honest coordination cost stigmergy pays.
const collisionTurns = 2

// runCycleClaims is the STIGMERGY executor: coordination is entirely file-based
// (claimStore), not the mutex-protected queue head. st.mu here guards only the
// metric counters, never the ticket choice.
func (e *simExec) runCycleClaims(spec cycleSpec) (string, error) {
	st := e.st
	m := e.modelFor(spec)

	id, res := st.claims.claim(e.w, e.clock.now())
	switch res {
	case claimDrained:
		// Backlog drained: the worker notices instantly and stops — one cheap turn.
		e.clock.advance(time.Duration(m.SecsPerTurn) * time.Second)
		return envelopeJSON("backlog empty", m.CostPerTurn, 1, m), nil
	case claimBlocked:
		// Claim-collision: nothing left to claim though the backlog isn't drained.
		cost := float64(collisionTurns) * m.CostPerTurn
		e.clock.advance(time.Duration(collisionTurns*m.SecsPerTurn) * time.Second)
		st.mu.Lock()
		st.wasted++
		n := st.wasted
		st.cost += cost
		st.mu.Unlock()
		// Distinct summary per attempt so the stall guard never mistakes honest
		// contention waits for a stuck loop.
		return envelopeJSON(fmt.Sprintf("claim collision (attempt %d): all tickets claimed", n), cost, collisionTurns, m), nil
	}

	// claimGot: build the claimed ticket.
	t := st.sc.ticket(id)
	turns := 4 + 3*t.Difficulty
	cost := float64(turns) * m.CostPerTurn
	e.clock.advance(time.Duration(turns*m.SecsPerTurn) * time.Second)

	if m.Capability >= t.Difficulty {
		st.claims.ship(id) // clears the claim; TTL rules out a double-ship
		st.mu.Lock()
		st.shipped++
		st.cost += cost
		st.mu.Unlock()
		return envelopeJSON(fmt.Sprintf("shipped %s green", id), cost, turns, m), nil
	}
	// Red build: keep the claim so this worker retries the same ticket next cycle.
	st.mu.Lock()
	st.wasted++
	n := st.wasted
	st.cost += cost
	st.mu.Unlock()
	return envelopeJSON(fmt.Sprintf("gate red on %s (attempt %d): tests failing", id, n), cost, turns, m), nil
}

func envelopeJSON(result string, cost float64, turns int, m SimModel) string {
	return fmt.Sprintf(`{"result":%q,"session_id":"sim","total_cost_usd":%f,"num_turns":%d,"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d}}`,
		result, cost, turns, turns*800, turns*400, turns*20000)
}

// simClock is a virtual clock shared per worker; the executor advances it so a
// difficulty-5 opus cycle "takes" ~13 minutes of sim time.
type simClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *simClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *simClock) sleep(d time.Duration) { c.advance(d) }
func (c *simClock) advance(d time.Duration) {
	if d <= 0 {
		return
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type simNet struct{}

func (simNet) online() bool { return true }

// simPauser counts pauses and resumes immediately (a human who instantly clears
// every blocker — generous to the baseline).
type simPauser struct {
	mu    sync.Mutex
	calls int
}

func (p *simPauser) pauseSelf() { p.mu.Lock(); p.calls++; p.mu.Unlock() }

// RunSim executes scenario with `workers` concurrent runners sharing the queue
// and returns comparable metrics. cfg tweaks (Model, Effort, budgets, stall
// knobs) apply to every worker — experiments change Runner/Config behavior,
// not the scenario.
// Passing faults layers a provider-failure schedule over the same scenario (see faults.go); with none it is the frozen happy-path benchmark, byte-for-byte as before.
func RunSim(sc Scenario, cfg loop.Config, workers int, faults ...Fault) SimMetrics {
	if workers < 1 {
		workers = 1
	}
	dir, _ := os.MkdirTemp("", "loopsim-*")
	defer os.RemoveAll(dir)

	prompt := filepath.Join(dir, "sim.prompt")
	os.WriteFile(prompt, []byte("drain the backlog"), 0o644)

	st := &simState{sc: sc, backlog: filepath.Join(dir, "backlog.md")}
	st.writeBacklog()

	// STIGMERGY: enable file-based claiming instead of the mutex queue head.
	if cfg.Claims {
		ttl := time.Duration(cfg.ClaimTTLSecs) * time.Second
		if ttl <= 0 {
			ttl = time.Hour // must exceed the longest build so an in-flight claim never evaporates
		}
		st.claims = &claimStore{backlog: st.backlog, lock: st.backlog + ".lock", ttl: ttl}
	}

	if cfg.Key == "" {
		cfg.Key = "sim"
		cfg.Label = "Sim"
	}
	cfg.Target = dir
	cfg.Progress = dir
	if cfg.CycleTimeout == 0 {
		cfg.CycleTimeout = 3600
	}

	pauser := &simPauser{}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var maxEnd time.Time
	var cycles int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ck := &simClock{t: start}
			wcfg := cfg
			wcfg.Log = filepath.Join(dir, fmt.Sprintf("sim-%d.log", w))
			var ex executor = &simExec{st: st, clock: ck, w: w}
			if len(faults) > 0 {
				ex = &faultExec{inner: ex, clock: ck, start: start, faults: faults, st: st}
			}
			r := &Runner{
				Cfg:        wcfg,
				PromptFile: prompt,
				Exec:       ex,
				Clock:      ck,
				Net:        simNet{},
				Pauser:     pauser,
				log:        newFileSink(wcfg.Log),
			}
			n := r.Run(10000)
			mu.Lock()
			cycles += n
			if ck.now().After(maxEnd) {
				maxEnd = ck.now()
			}
			mu.Unlock()
		}(w)
	}
	wg.Wait()

	shipped := st.next
	if cfg.Claims {
		shipped = st.shipped
	}
	// A fault call the runner rolled back cost nothing; one it counted cost a cycle.
	// Every non-fault call is always counted, so cycles minus those is exactly the faults that got charged.
	// Only faultExec tracks st.calls, so this stays 0 on the frozen no-fault run and cannot move the baseline.
	burned := 0
	if len(faults) > 0 {
		if burned = cycles - (st.calls - st.faults); burned < 0 {
			burned = 0
		}
	}
	return SimMetrics{
		Shipped:      shipped,
		Cycles:       cycles,
		WastedCycles: st.wasted + burned,
		CostUSD:      st.cost,
		SimHours:     maxEnd.Sub(start).Hours(),
		Pauses:       pauser.calls,
		Workers:      workers,
		Backlog:      len(st.sc.Tickets),
		Splits:       st.splits,
		Faults:       st.faults,
		FaultsBurned: burned,
	}
}
