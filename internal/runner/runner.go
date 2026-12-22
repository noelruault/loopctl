// Package runner is the CYCLE ENGINE.
// It drives one loop: repeatedly run `claude -p` for a self-deciding cycle, gate on connectivity, wait out usage limits without burning a cycle, and stop when the prompt signals the backlog is empty.
//
// The three real-world effects are behind injected interfaces so tests never run the real claude CLI, hit the network, sleep, or start a process:
//   - executor: runs one cycle (claude under a timeout) -> combined output + err.
//   - clock:    now() + sleep(d).
//   - netProbe: online() connectivity gate.
package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/router"
)

// Runner holds a resolved loop plus its injected effect seams. Build one with New (live seams) or construct directly in tests with fakes.
type Runner struct {
	Cfg         loop.Config
	PromptFile  string // <loopsdir>/<name>.prompt (re-read each cycle)
	LoopFile    string // <loopsdir>/<name>.loop; only LOOP_BUDGET_USD is re-read from it, after a budget pause (empty = never reload)
	PersonaFile string // <loopsdir>/persona.md (optional --append-system-prompt)
	Home        string // the loopctl home = this process's cwd, which is where claude keys the cycle transcript

	Exec   executor
	Clock  clock
	Net    netProbe
	Pauser pauser
	Git    gitBrancher // lane-mode write guard only; nil disables it

	// Envelope decodes one cycle's raw output, ZeroWork decides whether that envelope did nothing, and Wait says how long a usage limit should be waited out. All three are per-provider (see codex.go) and nil means the claude defaults, so a Runner built by hand in a test keeps working.
	Envelope func(string) router.Envelope
	ZeroWork func(router.Envelope) bool
	Wait     func(out string, now time.Time) time.Duration

	// Lane is the backlog group this runner is pinned to, or "" for the serial runner. Set only by `start --parallel --only <group>`. See lane.go for what it changes.
	Lane string
	// Ledger overrides where cycle spend is appended. Empty means "beside the log". A lane points it at the LOOP's ledger so one loop keeps one lifetime spend, however many lanes ran.
	Ledger string

	// PinModel is `start --model <name>`: run every cycle of THIS launch on one model, overriding both the config's MODEL and its ROUTES table. Empty means "use the config", which is the normal path.
	// It beats routing on purpose — the flag exists to say "do this whole run on opus/fable" without editing the .loop, and per-ticket routing silently undoing that would make the flag a lie.
	// Passed through to `claude --model` verbatim, so any alias or full id the CLI takes works here.
	PinModel string

	// profile labels the login this run uses and acct is its resolved environment. Both are fixed for the life of the process: a usage limit is waited out, never dodged by switching logins.
	profile string
	acct    loop.AccountEnv
	// Progress fingerprints the target repo so the heartbeat can tell a working cycle from a stalled one. Nil means no heartbeat (tests that do not care).
	Progress progressProbe

	// lastWasTimeout latches a CYCLE_TIMEOUT kill so the first is forgiven and a second in a row counts, rather than a too-big ticket retrying forever.
	lastWasTimeout bool

	// fails counts consecutive fast-empty cycles (startup/auth faults) for the spin guard's escalating back-off. Reset by any clean cycle.
	fails int
	// transients counts consecutive provider-side failures (overload, 5xx, throttle, dropped connection) and drives their escalating settle. Reset by any clean cycle, so a blip costs one short wait and a real outage costs progressively longer ones.
	transients int
	// apiErrors counts consecutive cycles that came back as an is_error envelope — a well-formed JSON result the CLI flagged as failed (a model refusal/safeguard block, an unavailable or misrouted --model, a logged-out account, an org-policy block). Such a cycle does no work yet parses as clean, so without a guard it is ledgered as success and the loop spins on it forever. Reset by any cycle that is not an is_error envelope. This is the general zombie backstop (step 7b).
	apiErrors int
	// noWork counts consecutive zero-work cycles (step 7c), the half of the zombie backstop that does not depend on is_error being set.
	noWork int
	// prevSummary is the last cycle's summary line and stall counts how many cycles in a row it has repeated — the no-progress stall guard (step 9b).
	prevSummary string
	stall       int
	// diagNext is the safe-mode watchdog latch: a red cycle sets it so the NEXT cycle runs as a cheap diagnostic split (SAFE_MODEL) instead of retrying the blocked ticket at full power. One diagnostic cycle clears it — red -> diagnostic -> normal.
	diagNext bool

	// log is where log() lines go. Defaults to Cfg.Log opened for append; tests point it at a buffer.
	log logSink
}

// cycleSpec is everything one cycle invocation needs beyond the env: the prompt, the optional persona (`--append-system-prompt`), the optional model/effort routing (`--model`/`--effort`), the optional per-cycle dollar cap (`--max-budget-usd`), and the wall-clock timeout.
type cycleSpec struct {
	Prompt    string
	Persona   string
	Model     string
	Effort    string
	BudgetUSD float64
	Timeout   time.Duration
	// Diagnostic marks a safe-mode diagnostic cycle: instead of building the head ticket, decompose it into smaller sub-tickets. The executor gets a decomposition directive; the simulator splits the head ticket into two of ceil(d/2) at the diagnostic model's cheap rate.
	Diagnostic bool
}

// executor runs ONE cycle and returns claude's combined stdout+stderr plus any run error. env is the account-scoped child environment. The real impl shells out to timeout/gtimeout+claude with --output-format json; the fake scripts outputs.
type executor interface {
	runCycle(env []string, spec cycleSpec) (out string, err error)
}

// clock is the time seam: now() for reset-wait math and log stamps, sleep(d) for the offline/limit/inter-cycle waits. The fake advances a virtual clock and never blocks.
type clock interface {
	now() time.Time
	sleep(d time.Duration)
}

// logSink receives one formatted log line (already newline-free). Production appends to the logfile; the fake collects lines for assertions.
type logSink interface {
	write(line string)
}

// pauser parks the loop until a human resumes it. Production SIGSTOPs the runner's own process (see sysPauser); the fake records the call and returns so tests never freeze themselves. pauseSelf returns when the process is resumed (SIGCONT), so the run loop continues from where it paused.
type pauser interface {
	pauseSelf()
}

// New builds a live Runner for cfg: real executor (timeout/gtimeout+claude), real clock, HTTP connectivity probe, logfile sink, and paths derived from the registry. profile names an entry in profiles.conf, or "" for the login claude already uses; an unknown one is an error.
func New(reg *loop.Registry, cfg loop.Config, profile string) (*Runner, error) {
	acct, err := reg.ResolveProfile(cfg, profile)
	if err != nil {
		return nil, err
	}
	exec, envelope, zeroWork := executor(newSysExecutor()), router.ParseEnvelope, router.IsZeroWork
	var wait func(string, time.Time) time.Duration
	if cfg.Provider == loop.ProviderCodex {
		exec, envelope, zeroWork = newCodexExecutor(cfg.Target), codexEnvelope, codexZeroWork
		wait = codexResetWait(cfg)
	}
	return &Runner{
		Cfg:         cfg,
		PromptFile:  filepath.Join(reg.LoopsDir, cfg.Key+".prompt"),
		LoopFile:    filepath.Join(reg.LoopsDir, cfg.Key+".loop"),
		PersonaFile: filepath.Join(reg.LoopsDir, "persona.md"),
		Home:        reg.Home,
		Exec:        exec,
		Envelope:    envelope,
		ZeroWork:    zeroWork,
		Wait:        wait,
		Clock:       sysClock{},
		Net:         httpProbe{},
		Git:         sysGit{},
		Progress:    sysProgress{},
		Pauser:      sysPauser{},
		profile:     profile,
		acct:        acct,
		log:         newFileSink(cfg.Log),
	}, nil
}

// envelope and zeroWork resolve the provider seams, defaulting to claude's so a hand-built Runner (every test) needs neither field.
func (r *Runner) envelope(raw string) router.Envelope {
	if r.Envelope != nil {
		return r.Envelope(raw)
	}
	return router.ParseEnvelope(raw)
}

func (r *Runner) zeroWork(ev router.Envelope) bool {
	if r.ZeroWork != nil {
		return r.ZeroWork(ev)
	}
	return router.IsZeroWork(ev)
}

func (r *Runner) waitFor(out string, now time.Time) time.Duration {
	if r.Wait != nil {
		return r.Wait(out, now)
	}
	return resetWait(out, now)
}

// logf formats + timestamps a line the way the bash log() does — "<F T> [<Label>] <msg>" — and hands it to the sink. The bash date format '+%F %T' is "2006-01-02 15:04:05".
func (r *Runner) logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	line := fmt.Sprintf("%s [%s] %s", r.Clock.now().Format("2006-01-02 15:04:05"), r.Cfg.Label, msg)
	r.log.write(line)
}

// Run is the ported run loop (bash run()). It executes up to n cycles, applying:
//  1. offline gate (never burns a cycle while the net is down),
//  2. per-cycle prompt re-read + optional persona,
//  3. network-error rollback (wait for connectivity, retry),
//  4. usage-limit reset-wait (never burns a cycle on a limit),
//  5. stop when the last output line is the "backlog empty" sentinel.
//
// It returns the number of cycles actually consumed (for tests/callers). Real side effects (claude, sleeps, connectivity) are all behind the injected seams.

// apiErrorStreakLimit is how many consecutive is_error cycles (a refusal, an unavailable model, a logged-out account, an org-policy block) park the loop. Small on purpose: an errored cycle does no work, so a short streak is enough to prove it is stuck rather than unlucky — and pausing wastes far less than the 284 spun cycles this guard exists to prevent. Not configurable: a safety backstop, not a tuning knob.
const apiErrorStreakLimit = 3

func (r *Runner) Run(n int) int {
	if r.profile == "" {
		r.profile = loop.DefaultProfile
	}
	mode := ""
	if r.Lane != "" {
		mode += ", lane " + r.Lane + " (pinned group, no selector)"
	}
	if r.Cfg.Provider != "" && r.Cfg.Provider != loop.ProviderClaude {
		mode += ", provider " + r.Cfg.Provider
	}
	r.logf("start: up to %d cycles (profile %s%s, target %s, branch %s)", n, r.profile, mode, r.Cfg.Target, r.Cfg.Branch)

	// The RUN ledger, written BEFORE the first cycle so a run that is later killed still leaves proof it existed. The cycle counter below resets on every restart, so without a run boundary a postmortem cannot tell one long run from six short ones.
	runs := loop.RunsPath(r.Cfg.Log)
	runID := loop.RunID(os.Getpid(), r.Clock.now())
	loop.AppendRun(runs, loop.RunRecord{
		TS: r.Clock.now().Unix(), Run: runID, Event: "start", Loop: r.Cfg.Key,
		Provider: r.Cfg.Provider, Model: r.PinModel, Acct: r.profile, Lane: r.Lane,
		Max: n, PID: os.Getpid(),
	})
	i := 0
	endReason := "cycle cap reached"
	defer func() {
		loop.AppendRun(runs, loop.RunRecord{
			TS: r.Clock.now().Unix(), Run: runID, Event: "end", Loop: r.Cfg.Key,
			Reason: endReason, Cycles: i,
		})
	}()

	timeout := time.Duration(r.Cfg.CycleTimeout) * time.Second
	ledger := r.Ledger
	if ledger == "" {
		ledger = router.UsagePath(r.Cfg.Log)
	}
	observations := ObservationsPath(r.Cfg.Log)
	interruptions := InterruptedPath(r.Cfg.Log)
	ensureInterruptionIgnored(r.Cfg.Target, interruptions)
	spent := router.SumLedger(ledger) // lifetime spend so a restart keeps enforcing the cap

	for i < n {
		// 1. offline gate: never burn a cycle while the network is down.
		for !r.Net.online() {
			r.logf("offline — waiting 30s (no cycle consumed)")
			r.Clock.sleep(30 * time.Second)
		}

		// 1b. loop budget gate: an unattended loop must not overspend silently. When the ledger total reaches LOOP_BUDGET_USD, park the loop (visible in `loopctl status`) instead of starting another cycle; a human raises the budget or archives the loop.
		if r.Cfg.LoopBudgetUSD > 0 && spent >= r.Cfg.LoopBudgetUSD {
			r.pause(fmt.Sprintf("loop budget reached: $%.2f spent of $%.2f (LOOP_BUDGET_USD in the .loop — raise it and resume)", spent, r.Cfg.LoopBudgetUSD))
			r.reloadLoopBudget()
			spent = router.SumLedger(ledger) // human may have reset the ledger while paused
			continue
		}

		i++
		cstart := r.Clock.now()
		r.logf("[%s] cycle %d/%d — building next ticket", r.profile, i, n)

		// 3. re-read the prompt EACH cycle so live edits take effect.
		promptBytes, err := os.ReadFile(r.PromptFile)
		if err != nil {
			r.logf("FATAL: no prompt file %s", r.PromptFile)
			endReason = "no prompt file"
			return i - 1
		}
		prompt := string(promptBytes)
		interruption, recovering := UnresolvedInterruption(interruptions)
		if recovering {
			prompt = recoveryDirective(interruptions, interruption) + "\n\n" + prompt
			r.logf("[%s] recovery armed for interrupted cycle %d: %d uncommitted path(s) at %s", r.profile, interruption.Cycle, interruption.Dirty, interruption.Head)
		}
		// Lane mode overrides the prompt's CWD, its ticket selection and its write rules.
		if r.Lane != "" {
			prompt = lanePreamble(r.Cfg, r.Lane) + "\n\n" + prompt
		}

		// Remember the tip so the lane write-guard can ask what this cycle committed.
		headBefore := ""
		if r.Lane != "" && r.Git != nil {
			headBefore = r.Git.head(r.Cfg.Target)
		}

		// Optional persona -> --append-system-prompt (missing file = no-op).
		persona := ""
		if data, rerr := os.ReadFile(r.PersonaFile); rerr == nil {
			persona = string(data)
		}

		// 4. run one cycle under the account-scoped env + timeout. Model precedence:
		// diagnostic > routed > MODEL. Waggle routing (ROUTES set) reads the top unshipped ticket's difficulty and swaps in the routed model; safe-mode's latched diagnostic cycle (previous cycle came back red) overrides both —
		// ONE cheap split cycle on SAFE_MODEL, then the latch clears and normal ops resume.
		// A --model pin skips routing entirely rather than being overwritten by it: the operator asked for one model for the whole run, so the routed choice is not even computed.
		model, pinned := r.cycleModel()
		switch {
		case pinned:
			r.logf("[%s] model pinned to %s by --model (MODEL and ROUTES ignored for this run)", r.profile, model)
		case model != r.Cfg.Model:
			r.logf("[%s] waggle: routed this cycle to %s (top ticket difficulty)", r.profile, model)
		}
		diagnostic := false
		if r.Cfg.SafeMode && r.diagNext {
			diagnostic = true
			r.diagNext = false
			model = r.Cfg.SafeModel
			if model == "" {
				model = "haiku"
			}
			r.logf("[%s] safe mode: diagnostic cycle on %s — decomposing the blocked ticket into smaller sub-tickets", r.profile, model)
		}
		env := loop.ApplyAccountEnv(os.Environ(), r.acct)
		// Tier 1 heartbeat: observe whether the cycle is producing anything, and log it. Never acts.
		hbDone := make(chan struct{})
		var hbWorst int
		if r.Progress != nil {
			tick := time.NewTicker(heartbeatEvery)
			hb := &heartbeat{probe: r.Progress, dir: r.Cfg.Target, every: heartbeatEvery, logf: r.logf}
			go func() { hbWorst = hb.watch(tick.C, hbDone); tick.Stop() }()
		}

		raw, runErr := r.Exec.runCycle(env, cycleSpec{
			Prompt:     prompt,
			Persona:    persona,
			Model:      model,
			Effort:     r.Cfg.Effort,
			BudgetUSD:  r.Cfg.CycleBudgetUSD,
			Timeout:    timeout,
			Diagnostic: diagnostic,
		})

		close(hbDone)
		if hbWorst > 0 {
			r.logf("[%s] cycle %d: longest stretch with no commit or edit was %s", r.profile, i, heartbeatEvery*time.Duration(hbWorst))
		}

		// 4a. killed by CYCLE_TIMEOUT. Say so plainly, and give the cycle back: the model's edits are still in the working tree, so the next cycle continues from them rather than starting over.
		// Only the FIRST consecutive kill is forgiven — a ticket that cannot fit the budget would otherwise retry forever, invisibly, so the second one counts and the stall guard can see it.
		if isCycleTimeout(runErr) {
			branch, head, dirty := repoState(r.Cfg.Target)
			appendInterruption(interruptions, Interruption{TS: r.Clock.now().Unix(), Loop: r.Cfg.Key, Run: runID, Cycle: i, Class: "timeout", Acct: r.profile, Branch: branch, Head: head, Dirty: dirty, Tail: tailOf(raw)})
			if !r.lastWasTimeout {
				r.lastWasTimeout = true
				i--
				r.logf("[%s] cycle %d was KILLED by the %s timeout, not finished — its edits remain in the tree and the next cycle resumes from them (no cycle consumed)", r.profile, i+1, timeout)
				continue
			}
			r.logf("[%s] cycle %d KILLED by the %s timeout AGAIN — this ticket does not fit the budget; counting it so the stall guard can act", r.profile, i, timeout)
		} else {
			r.lastWasTimeout = false
		}

		// 4b. decode the JSON envelope (cost/tokens/turns). Every downstream check runs on the result TEXT — envelope.Result is the raw output when the JSON never arrived, so old CLIs and killed runs behave exactly as before.
		ev := r.envelope(raw)
		out := ev.Result

		// 5/6. sort the output into the reaction it needs. ClassifyBench scores this exact function against the labelled corpus, so the benchmark cannot drift from production.
		class := classifyOutput(out)

		// 5. provider-side failure mid-cycle: roll back, wait, retry. Never burns a cycle.
		// Two shapes land here and they need different waits. A dropped network clears when connectivity returns, so gate on the probe. A degraded provider (overload, 5xx, throttle) is reachable the whole time, so the probe returns instantly and gating on it alone would spin at full speed against a service that is asking for room.
		//
		// So both get an escalating settle on top: 30s, 60s, … capped at 5m, reset by any cycle that completes. That cap is the same shape as the login-fault back-off below, for the same reason — it bounds how fast the loop can hammer something that is already unhappy, without ever giving up on it. Giving up is wrong here: an outage ends on its own, and a loop that parks itself for one needs a human to undo something a human never had to do.
		if class == ClassTransient {
			i--
			r.transients++
			// The two causes get their own log line because they need different things from a human reading the log: one says check your link, the other says the provider is having a moment and the loop is already handling it.
			if isNetworkError(out) {
				r.logf("network error mid-cycle — waiting for connectivity (no cycle consumed)")
			} else {
				r.logf("[%s] provider error mid-cycle (%d in a row, no cycle consumed): %s",
					r.profile, r.transients, router.CapRunes(strings.TrimSpace(lastNonEmptyLine(out)), 90))
			}
			for !r.Net.online() {
				r.Clock.sleep(30 * time.Second)
			}
			settle := time.Duration(r.transients*30) * time.Second
			if settle > 300*time.Second {
				settle = 300 * time.Second
			}
			r.Clock.sleep(settle)
			continue
		}

		// 6. account exhaustion: wait for the reset.
		if class == ClassLimit {
			i-- // never burn a cycle on a limit
			branch, head, dirty := repoState(r.Cfg.Target)
			w := r.waitFor(out, r.Clock.now())
			appendInterruption(interruptions, Interruption{TS: r.Clock.now().Unix(), Loop: r.Cfg.Key, Run: runID, Cycle: i, Class: "limit", Acct: r.profile, Branch: branch, Head: head, Dirty: dirty, WaitSecs: int(w.Seconds()), Tail: tailOf(out)})
			if dirty > 0 {
				r.logf("[%s] limit hit with %d uncommitted path(s) at %s — recorded to %s; recovery is armed for the next cycle", r.profile, dirty, head, interruptions)
			}
			r.logf("profile %s limited — waiting %ds for reset (no cycle consumed)", r.profile, int(w.Seconds()))
			r.sleepUntilReset(w)
			continue
		}

		// 7. startup/auth fault: a real build cycle runs for minutes. An instant return with no output means claude never started: not installed, or not logged in. Don't burn the cycle: back off (capped 5m) so a broken login can't silently spin through thousands of no-ops.
		elapsed := r.Clock.now().Sub(cstart)
		if elapsed < 20*time.Second && strings.TrimSpace(raw) == "" {
			i--
			r.fails++
			r.logf("[%s] no output in %ds (%v) — the agent CLI is not installed or not logged in; run it once by hand. cycle not consumed",
				r.profile, int(elapsed.Seconds()), runErr)
			backoff := time.Duration(r.fails*30) * time.Second
			if backoff > 300*time.Second {
				backoff = 300 * time.Second
			}
			r.Clock.sleep(backoff)
			continue
		}
		r.fails = 0
		r.transients = 0 // a cycle that completed proves the provider is healthy again

		// 7b. error-envelope backstop: the CLI returned a clean envelope but flagged it is_error (a refusal, an unavailable --model, an expired login, an org policy), so the cycle did no work.
		// Count the streak rather than compare summaries, because a per-cycle request ID makes every summary different.
		if ev.OK && ev.IsError {
			r.apiErrors++
			detail := router.CapRunes(strings.TrimSpace(lastNonEmptyLine(out)), 200)
			r.logf("[%s] cycle %d returned is_error and did no work (%d in a row): %s", r.profile, i, r.apiErrors, detail)
			if r.apiErrors >= apiErrorStreakLimit {
				r.pause(fmt.Sprintf("%d cycles in a row came back is_error — the loop is doing no work (last: %q). Needs a human: a wrong or unavailable --model, a logged-out account, or a prompt the model refuses. Fix it, then resume.", r.apiErrors, detail))
			}
			continue // not progress: skip the ledger, the sentinel, and the summary-based stall guard
		}
		r.apiErrors = 0

		// 7c. zero-work backstop, the half of 7b that survives is_error being unset.
		// Recognition is router's (router.IsZeroWork, next to Classify) so every executor self-heals off one rule; the REACTION below — count the streak, park the loop — is the supervisor's half and stays here.
		if r.zeroWork(ev) {
			r.noWork++
			detail := router.CapRunes(strings.TrimSpace(lastNonEmptyLine(out)), 200)
			r.logf("[%s] cycle %d did no work: %d turn(s), $0 (%d in a row): %s", r.profile, i, ev.Turns, r.noWork, detail)
			if r.noWork >= apiErrorStreakLimit {
				r.pause(fmt.Sprintf("%d cycles in a row did no work — %d turn(s) and $0 each (last: %q). Needs a human: the model answered without doing anything, which has meant a silent model fallback, a refusal, or a logged-out account. Check it, then resume.", r.noWork, ev.Turns, detail))
			}
			continue // not progress: skip the ledger, the sentinel, and the summary-based stall guard
		}
		r.noWork = 0

		// 8. a clean cycle. When the JSON envelope arrived, ledger the spend (LOOP_BUDGET_USD reads this) and log cost+tokens so `tail -f` shows what each cycle actually burned.
		summary := lastLine(out)
		if ev.OK {
			spent += ev.CostUSD
			rec := router.UsageRecord{
				TS: r.Clock.now().Unix(), Cycle: i, Acct: r.profile, Model: model,
				CostUSD: ev.CostUSD, InTok: ev.InTok, OutTok: ev.OutTok, CacheTk: ev.CacheTok,
				Turns: ev.Turns, Secs: int(elapsed.Seconds()),
				Summary: router.CapRunes(summary, 120),
			}
			router.AppendLedger(ledger, rec)
			r.logf("[%s] cycle %d done in %s — %s tok (cache %s), %d turns — %s",
				r.profile, i, elapsed.Round(time.Second),
				router.KTok(ev.InTok+ev.OutTok), router.KTok(ev.CacheTok), ev.Turns, summary)

			// SELF-OBSERVATION. The numbers that just went into the ledger are also the only evidence an improvement pass will ever have about where this loop wastes money, and until now they were computed and dropped. Detect what has a lever, record it beside the ledger, and log one line so it is visible in the tail as well as in `loopctl observations`. The runner does not act on any of it: it records, a human decides.
			medCost, medCache, medTok := ledgerBaseline(ledger)
			bill, hasBill := loop.CycleContext(r.Cfg, r.PromptFile, r.Home, r.acct)
			notes := observe(obsInput{
				Loop: r.Cfg.Key, Cycle: i, Model: model, Rec: rec,
				MedianCost: medCost, MedianCache: medCache, MedianTok: medTok, StallTicks: hbWorst, Class: class,
				Bill: bill, HasBill: hasBill,
			}, r.Clock.now())
			appendObservations(observations, notes)
			for _, n := range notes {
				r.logf("[%s] observed %s — %s", r.profile, n.Signal, n.Detail)
			}
		} else {
			r.logf("[%s] cycle %d done in %s — %s", r.profile, i, elapsed.Round(time.Second), summary)
		}

		// 8b. safe-mode watchdog (spacecraft-style): a red cycle means the green gate failed. Retrying the same head ticket at full power just burns tokens on a ticket that's too big. Instead, latch a diagnostic cycle for next time — a cheap model re-scopes the blocked ticket into two smaller sub-tickets, then we resume normal ops on the decomposed work. Only a NORMAL red cycle arms it; a diagnostic cycle never re-arms itself, so the machine is strictly red -> diagnostic -> normal.
		if r.Cfg.SafeMode && !diagnostic && isGateRed(out) {
			r.diagNext = true
			r.logf("[%s] gate red — entering safe mode: next cycle will diagnose and split the blocked ticket (no full-power retry)", r.profile)
		}

		// 8c. lane write-guard. The preamble tells the cycle not to touch the shared append-only ledgers; this checks whether it did. A violation parks the lane rather than reverting it — the work may be good, and only a human should decide whether it moves to the integration branch.
		if r.Lane != "" && r.Git != nil {
			if bad := laneViolations(r.Git.changedSince(r.Cfg.Target, headBefore)); len(bad) > 0 {
				r.pause(fmt.Sprintf("lane %s wrote shared ledger file(s) %s — those are append-only on the integration branch and two lanes appending to them loses findings in the merge. Move the content to %s/findings/%s.md, then resume", r.Lane, strings.Join(bad, ", "), r.Cfg.Docs, r.Lane))
				continue
			}
		}

		if recovering && runErr == nil && !isGateRed(out) {
			if _, paused := pauseReason(out); !paused {
				branch, head, dirty := repoState(r.Cfg.Target)
				sameBranch := interruption.Branch == "" || branch == interruption.Branch
				if sameBranch && dirty == 0 {
					appendInterruption(interruptions, Interruption{TS: r.Clock.now().Unix(), Loop: r.Cfg.Key, Run: interruption.Run, Cycle: interruption.Cycle, Branch: branch, Head: head, Resolved: true})
					r.logf("[%s] recovery complete for interrupted cycle %d — repository clean at %s", r.profile, interruption.Cycle, head)
				} else {
					r.logf("[%s] recovery remains armed for interrupted cycle %d — branch %q, %d uncommitted path(s)", r.profile, interruption.Cycle, branch, dirty)
				}
			}
		}

		// 9. STOP only when the LAST non-empty line IS the sentinel.
		if isStopSentinel(out) {
			r.logf("backlog empty — stopping")
			endReason = "backlog empty"
			break
		}

		// 9b. agent-initiated pause: the cycle ended with `pause: <reason>` because the agent hit a blocker that will keep the loop from finishing (a human-required action, an unrecoverable error). Honor it — park the loop with the reason visible instead of spinning. Resume with `loopctl resume` once the blocker clears.
		if reason, ok := pauseReason(out); ok {
			branch, head, dirty := repoState(r.Cfg.Target)
			if dirty > 0 {
				appendInterruption(interruptions, Interruption{TS: r.Clock.now().Unix(), Loop: r.Cfg.Key, Run: runID, Cycle: i, Class: "pause", Acct: r.profile, Branch: branch, Head: head, Dirty: dirty, Tail: tailOf(out)})
			}
			r.pause("agent paused the loop: " + reason)
			continue
		}

		// 9c. stall guard (backstop for an agent that keeps churning instead of pausing): a real build runs for MINUTES and produces a DISTINCT summary each cycle (a new ticket id). A cycle that is BOTH suspiciously fast AND repeats the previous summary made no progress. StallLimit such cycles in a row -> park the loop. Both conditions must hold, so an occasional quick legit ticket (distinct summary) or a slow refine never trips it. Off when StallLimit=0; MinCycleSecs=0 drops the duration test (summary-repeat alone).
		fast := r.Cfg.MinCycleSecs <= 0 || elapsed < time.Duration(r.Cfg.MinCycleSecs)*time.Second
		if r.Cfg.StallLimit > 0 && fast && summary != "" && summary == r.prevSummary {
			r.stall++
			if r.stall >= r.Cfg.StallLimit {
				r.pause(fmt.Sprintf("no progress: %q repeated %d fast cycles — likely a blocker the loop can't clear itself (raise STALL_LIMIT/MIN_CYCLE_SECS in the .loop to override)", summary, r.stall))
				continue
			}
		} else {
			r.stall = 1
			r.prevSummary = summary
		}

		// 10. inter-cycle settle.
		r.Clock.sleep(5 * time.Second)
	}
	r.logf("done after %d cycle(s)", i)
	return i
}

// pause logs the reason as a warning, then parks the loop (SIGSTOPs the runner) so no tokens burn until a human runs `loopctl <name> resume`. pauseSelf returns when resumed; the stall state is cleared so the loop gets a clean run (the human presumably fixed the blocker) rather than re-tripping the guard on cycle one.
func (r *Runner) pause(reason string) {
	r.logf("WARN %s — pausing loop (resume: loopctl %s resume)", reason, r.Cfg.Key)
	r.Pauser.pauseSelf()
	r.stall = 0
	r.prevSummary = ""
	r.apiErrors = 0 // a human presumably fixed the model/login/prompt; start the streak fresh
	r.logf("resumed")
}

// reloadLoopBudget re-reads LOOP_BUDGET_USD after a budget pause.
// Without it the check re-fires against the launch-time ceiling the instant the human resumes, and the only way to continue was a relaunch or deleting the ledger.
// The .loop is otherwise read once at launch; only the ceiling is live.
func (r *Runner) reloadLoopBudget() {
	if r.LoopFile == "" {
		return
	}
	v, err := loop.ReadLoopBudget(r.LoopFile)
	if err != nil {
		r.logf("WARN could not re-read %s: %v — keeping $%.2f", r.LoopFile, err, r.Cfg.LoopBudgetUSD)
		return
	}
	if v != r.Cfg.LoopBudgetUSD {
		r.logf("loop budget ceiling now $%.2f (was $%.2f, re-read from the .loop)", v, r.Cfg.LoopBudgetUSD)
		r.Cfg.LoopBudgetUSD = v
	}
}

// sleepUntilReset sleeps for total, in short chunks, re-checking the wall-clock deadline between chunks (the bash `while now<end` loop). Chunks are 60s, not the bash's 300s: macOS freezes relative waits during system sleep, so the chunk size bounds how stale the re-check gets.
func (r *Runner) sleepUntilReset(total time.Duration) {
	end := resetDeadline(r.Clock.now(), total)
	for {
		remaining := end.Sub(r.Clock.now())
		if remaining <= 0 {
			return
		}
		chunk := remaining
		if chunk > 60*time.Second {
			chunk = 60 * time.Second
		}
		r.Clock.sleep(chunk)
	}
}
