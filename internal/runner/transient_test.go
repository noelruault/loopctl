package runner

// Tests for the provider-side transient arm.
//
// The shape under test is the one the stall guard structurally cannot catch.
// That guard needs the summary to REPEAT, and a degraded provider does not repeat itself: it emits a 529, then a 503, then a timeout.
// Before this arm existed, every one of those was scored as ordinary work and charged to the cycle budget.

import (
	"testing"
	"time"
)

// A provider degraded with NON-REPEATING error text must cost zero cycles and must not park the loop.
// Each of these messages is distinct, so the stall guard never fires; if the transient arm regresses, they are charged as normal cycles and the loop grinds through its whole budget doing nothing.
func TestNonRepeatingProviderErrorsCostNoCycles(t *testing.T) {
	degraded := []string{
		"Repeated 529 Overloaded errors",
		"API Error: 503 Service Unavailable",
		"Request timed out",
		"upstream overloaded",
		"API Error: 500 Internal server error",
		"Server is temporarily limiting requests (not your usage limit)",
		"upstream rate limit exceeded",
		"Opus is experiencing high load, please use /model to switch to Sonnet",
		// The mid-response family: all three arms of one CLI ternary. One of them was charged as work for seven consecutive cycles before it was classified.
		"API Error: Connection closed mid-response. The response above may be incomplete.",
		"API Error: Server error mid-response. The response above may be incomplete.",
		"API Error: Response stalled mid-stream. The response above may be incomplete.",
	}
	// After the outage, one clean cycle ends the run.
	ex := &fakeExec{outputs: append(degraded, "shipped T01 green\nbacklog empty"), dflt: "backlog empty"}
	ck := newFakeClock()
	lg := &fakeLog{}
	cfg := testCfg()
	cfg.StallLimit = 3 // the guard is ARMED, and must still not fire: no two messages repeat
	cfg.MinCycleSecs = 120
	r := newTestRunner(t, cfg, ex, ck, &fakeNet{after: true}, lg)
	pauser := &fakePauser{}
	r.Pauser = pauser

	got := r.Run(100)

	if got != 1 {
		t.Errorf("consumed %d cycles, want 1 — only the clean cycle should be charged, all %d provider failures roll back", got, len(degraded))
	}
	if pauser.calls != 0 {
		t.Errorf("loop paused %d times; a provider outage must not need a human", pauser.calls)
	}
	if ex.calls != len(degraded)+1 {
		t.Errorf("executor called %d times, want %d (every failure retried, then one clean cycle)", ex.calls, len(degraded)+1)
	}
}

// The settle between retries must escalate and then cap, so a long outage is not hammered at full speed and is not backed off to infinity either.
func TestProviderSettleEscalatesAndCaps(t *testing.T) {
	var degraded []string
	for i := 0; i < 15; i++ {
		degraded = append(degraded, "Repeated 529 Overloaded errors")
	}
	ex := &fakeExec{outputs: append(degraded, "backlog empty"), dflt: "backlog empty"}
	ck := newFakeClock()
	cfg := testCfg()
	cfg.StallLimit = 0 // isolate the settle: no stall guard interference
	r := newTestRunner(t, cfg, ex, ck, &fakeNet{after: true}, &fakeLog{})
	r.Run(100)

	// The clock only ever sleeps here for the settle (net is up, so the connectivity loop never sleeps) plus the 5s inter-cycle settle after the final clean cycle.
	var settles []time.Duration
	for _, d := range ck.sleepCalls {
		if d != 5*time.Second {
			settles = append(settles, d)
		}
	}
	if len(settles) != len(degraded) {
		t.Fatalf("got %d settles, want one per failure (%d): %v", len(settles), len(degraded), settles)
	}
	for i, want := range []time.Duration{30 * time.Second, 60 * time.Second, 90 * time.Second} {
		if settles[i] != want {
			t.Errorf("settle %d = %v, want %v (escalation is what stops a tight retry loop)", i+1, settles[i], want)
		}
	}
	if last := settles[len(settles)-1]; last != 300*time.Second {
		t.Errorf("settle capped at %v, want 5m — an unattended loop must keep retrying an outage, not back off forever", last)
	}
}

// One clean cycle must reset the escalation, so an unrelated blip an hour later starts at 30s again rather than inheriting an old outage's back-off.
func TestCleanCycleResetsProviderSettle(t *testing.T) {
	ex := &fakeExec{outputs: []string{
		"Repeated 529 Overloaded errors",
		"Repeated 529 Overloaded errors",
		"shipped T01 green",
		"upstream overloaded",
		"backlog empty",
	}, dflt: "backlog empty"}
	ck := newFakeClock()
	cfg := testCfg()
	cfg.StallLimit = 0
	r := newTestRunner(t, cfg, ex, ck, &fakeNet{after: true}, &fakeLog{})
	r.Run(100)

	var settles []time.Duration
	for _, d := range ck.sleepCalls {
		if d != 5*time.Second {
			settles = append(settles, d)
		}
	}
	want := []time.Duration{30 * time.Second, 60 * time.Second, 30 * time.Second}
	if len(settles) != len(want) {
		t.Fatalf("got settles %v, want %v", settles, want)
	}
	for i := range want {
		if settles[i] != want[i] {
			t.Errorf("settle %d = %v, want %v (the third starts over because a cycle completed in between)", i+1, settles[i], want[i])
		}
	}
}

// The provider's own throttle must never be read as the ACCOUNT's limit.
// A false positive here sleeps until a usage reset, half an hour or more, over a fault that clears in seconds.
func TestProviderThrottleIsNotAUsageLimit(t *testing.T) {
	ex := &fakeExec{outputs: []string{
		"Server is temporarily limiting requests (not your usage limit)",
		"backlog empty",
	}, dflt: "backlog empty"}
	ck := newFakeClock()
	r := newTestRunner(t, testCfg(), ex, ck, &fakeNet{after: true}, &fakeLog{})
	r.Run(100)

	if ck.slept > time.Minute {
		t.Errorf("slept %v on a provider throttle, want only the short settle", ck.slept)
	}
}

// Every rate-limit label the CLI can render must drive the full exhaustion path, because a missed one is charged as a normal cycle and repeats until the stall guard parks the loop.
// The labels come from the CLI's own table; see MessageCorpus() for provenance.
func TestEveryRenderedLimitLabelWaits(t *testing.T) {
	for _, e := range MessageCorpus() {
		if e.Want != ClassLimit {
			continue
		}
		t.Run(e.Msg, func(t *testing.T) {
			ex := &fakeExec{outputs: []string{e.Msg}, dflt: "backlog empty"}
			ck := newFakeClock()
			cfg := testCfg()
			cfg.StallLimit = 0
			r := newTestRunner(t, cfg, ex, ck, &fakeNet{after: true}, &fakeLog{})
			pauser := &fakePauser{}
			r.Pauser = pauser

			if got := r.Run(100); got != 1 {
				t.Errorf("consumed %d cycles, want 1 — a limit may not be charged (%s)", got, e.Src)
			}
			if ck.slept < time.Minute {
				t.Errorf("slept %v on a usage limit, want a reset wait — the label was not recognised as exhaustion (%s)", ck.slept, e.Src)
			}
			if pauser.calls != 0 {
				t.Errorf("loop paused on a routine account limit (%s); it should wait out the reset unattended", e.Src)
			}
		})
	}
}

// The CLI's OTHER "... limit reached" messages are in-cycle conditions, not account exhaustion.
// Reading any of them as a limit would park a healthy loop for the reset wait.
func TestInCycleLimitsAreNotAccountExhaustion(t *testing.T) {
	for _, msg := range []string{
		"Context limit reached",
		"Budget limit reached ($2.00); stopping background agents.",
		"Subagent spawn limit reached (5 agents spawned)",
		"Concurrent subagent limit reached.",
	} {
		if got := classifyOutput(msg); got != ClassNormal {
			t.Errorf("classifyOutput(%q) = %s, want normal — this is a condition inside the cycle, not an exhausted account", msg, got)
		}
	}
}
