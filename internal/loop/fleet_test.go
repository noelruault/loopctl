package loop

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fleetNow is the fixed clock every view test renders against, so countdowns and elapsed times are assertable strings rather than moving targets.
var fleetNow = time.Date(2026, 8, 3, 23, 47, 19, 0, time.Local)

func TestSparklineScalesToItsOwnWindow(t *testing.T) {
	// The window's own max is full height: the question is "unusual FOR THIS LOOP", so a loop of 3-minute cycles must still show its 20-minute outlier as a full bar.
	if got := sparkline([]int{60, 300, 1200}); got != "▁▂█" {
		t.Errorf("sparkline = %q, want ▁▂█", got)
	}
	// No history draws nothing, rather than a flat line that implies twelve identical cycles.
	if got := sparkline(nil); got != "" {
		t.Errorf("empty sparkline = %q, want empty", got)
	}
	// All-zero durations would divide by zero.
	if got := sparkline([]int{0, 0}); got != "▁▁" {
		t.Errorf("zero sparkline = %q", got)
	}
	// Only the tail is drawn, oldest first.
	s := Spend{Recent: []int{1, 2, 3, 4, 5}}
	if got := recentSecs(s, 3); len(got) != 3 || got[0] != 3 || got[2] != 5 {
		t.Errorf("recentSecs = %v, want the last three in order", got)
	}
}

func TestCompactDurNeverShowsMoreThanTwoUnits(t *testing.T) {
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{45 * time.Second, "45s"},
		{4*time.Minute + 12*time.Second, "04m12s"},
		{2*time.Hour + 14*time.Minute, "2h14m"},
		{50 * time.Hour, "2d02h"},
	} {
		if got := compactDur(tt.d); got != tt.want {
			t.Errorf("compactDur(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

// TestActivityAnswersTheQuestionEachStateRaises: a state word is not an answer. Each state gets the sentence its own next question needs, and the overdue-wait case is the one that matters most — it is the shape of a loop that slept through its reset, which cost a full day before it was fixed.
func TestActivityAnswersTheQuestionEachStateRaises(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "x.log")
	c := Config{Key: "demo", Log: logPath}

	t.Run("running shows elapsed and the open tool", func(t *testing.T) {
		writeFile(t, logPath, "2026-08-03 23:27:02 [Demo] [default] cycle 2/100000 — building next ticket\n")
		got := activity(c, StateRunning, fleetNow, &CycleActivity{Tool: "Bash"}, nil)
		if got != "now 20m17s  Bash" {
			t.Errorf("activity = %q", got)
		}
		// Between tools the model is composing, which is not the same as stuck.
		if got := activity(c, StateRunning, fleetNow, &CycleActivity{}, nil); !strings.HasSuffix(got, "think") {
			t.Errorf("activity between tools = %q", got)
		}
	})

	t.Run("waiting counts down to a clock time", func(t *testing.T) {
		writeFile(t, logPath, "2026-08-03 23:20:00 [Demo] profile default limited — waiting 3600s for reset (no cycle consumed)\n")
		got := activity(c, StateWaiting, fleetNow, nil, nil)
		if got != "waiting 32m41s → 00:20" {
			t.Errorf("activity = %q, want a countdown and the wake time", got)
		}
	})

	t.Run("an expired wait says so instead of counting negative", func(t *testing.T) {
		writeFile(t, logPath, "2026-08-03 15:20:48 [Demo] profile default limited — waiting 21600s for reset (no cycle consumed)\n")
		got := activity(c, StateWaiting, fleetNow, nil, nil)
		if !strings.Contains(got, "due 21:20") || !strings.Contains(got, "ago") {
			t.Errorf("activity = %q — an overdue wait is the sleep-through-the-reset stall and must read as one", got)
		}
	})

	t.Run("paused carries the reason", func(t *testing.T) {
		writeFile(t, logPath, "2026-08-03 22:00:00 [Demo] WARN agent paused the loop: reviewer debt\n")
		if got := activity(c, StatePaused, fleetNow, nil, nil); got != "paused: reviewer debt" {
			t.Errorf("activity = %q", got)
		}
	})

	t.Run("paused mid-cycle names the stranded cycle over the plain reason", func(t *testing.T) {
		writeFile(t, logPath, "2026-08-03 22:00:00 [Demo] cycle 7/100 — building next ticket\n")
		frozen := 71 * time.Minute
		if got := activity(c, StatePaused, fleetNow, nil, &frozen); got != "paused mid-cycle — cycle 7 stranded 1h11m" {
			t.Errorf("activity = %q", got)
		}
	})

	t.Run("a stopped loop that was paused reads as parked", func(t *testing.T) {
		writeFile(t, logPath, "2026-08-03 22:00:00 [Demo] WARN agent paused the loop: agent lane drain\n2026-08-03 22:00:01 [Demo] resumed\n")
		if got := activity(c, StateStopped, fleetNow, nil, nil); got != "parked: agent lane drain" {
			t.Errorf("activity = %q — the reason survives the resumed line, and is why nobody restarted it", got)
		}
	})

	t.Run("done reports how many cycles it took", func(t *testing.T) {
		writeFile(t, logPath, "2026-08-03 20:06:42 [Demo] done after 25 cycle(s)\n")
		if got := activity(c, StateDone, fleetNow, nil, nil); got != "done 25 cycles" {
			t.Errorf("activity = %q", got)
		}
	})

	t.Run("a bare log line loses its stamp and dangling dash", func(t *testing.T) {
		writeFile(t, logPath, "2026-08-03 10:48:03 [Demo] [default] cycle 6 done in 30m0s — \n")
		if got := activity(c, StateStopped, fleetNow, nil, nil); got != "[default] cycle 6 done in 30m0s" {
			t.Errorf("activity = %q", got)
		}
	})
}

// TestRenderFleetOrdersByAttention: work in flight first, finished last, alphabetical only within a state. The old overview sorted by filename, which buried the one loop that mattered under six that did not.
func TestRenderFleetOrdersByAttention(t *testing.T) {
	rows := []fleetRow{
		{Key: "zdone", Dot: "✓", State: StateDone, Count: "9/9", Tok: 1, HasTok: true, Activity: "done"},
		{Key: "abuilding", Dot: "●", State: StateRunning, Count: "1/9", Tok: 2, HasTok: true, Spark: "▁█", Activity: "now 01m00s  Bash",
			Lanes: []fleetRow{{Key: "grp-03", Dot: " ", State: StateRunning, Count: "2/5", Tok: 3, HasTok: true, Activity: "now 11m03s"}}},
		{Key: "mwaiting", Dot: "◔", State: StateWaiting, Count: "3/9", Tok: 4, HasTok: true, Activity: "waiting 30m00s → 00:20"},
	}
	sortFleet(rows)
	if rows[0].Key != "abuilding" || rows[1].Key != "mwaiting" || rows[2].Key != "zdone" {
		t.Fatalf("order = %s/%s/%s", rows[0].Key, rows[1].Key, rows[2].Key)
	}

	out := renderFleet(rows, 12)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if !strings.Contains(lines[0], "last 12 cycles") {
		t.Errorf("the bar column needs its label: %q", lines[0])
	}
	// A lane hangs off its loop: it is not a loop, it is extra capacity on one.
	laneLine := ""
	for _, l := range lines {
		if strings.Contains(l, "grp-03") {
			laneLine = l
		}
	}
	if !strings.Contains(laneLine, "└ lane grp-03") {
		t.Errorf("lane line = %q", laneLine)
	}
	// The footer totals the estate, including lane spend, and says where to go deeper.
	footer := strings.Join(lines[len(lines)-2:], "\n")
	for _, want := range []string{"3 loops", "10 tok lifetime", "1 building", "1 waiting", "1 done", "1 lane", "loopctl <name> watch"} {
		if !strings.Contains(footer, want) {
			t.Errorf("footer missing %q:\n%s", want, footer)
		}
	}
}

func TestDurationBandsRefuseAThinBaseline(t *testing.T) {
	// Four cycles is not a distribution. Reporting p50/p90 off it would invite more confidence than it earns, so the cockpit says "no baseline yet" instead.
	p50, p90, max := durationBands([]int{60, 120, 180, 240})
	if p50 != 0 || p90 != 0 || max != 240 {
		t.Errorf("thin baseline = %d/%d/%d, want 0/0/240", p50, p90, max)
	}
	p50, p90, max = durationBands([]int{60, 120, 180, 240, 300, 3600})
	if p50 != 180 || p90 != 3600 || max != 3600 {
		t.Errorf("bands = %d/%d/%d", p50, p90, max)
	}
}

func TestMedianRateIgnoresTheOutlierCycle(t *testing.T) {
	// Every loop eventually has one 5-hour cycle. A mean rate would be dragged by it; the cockpit's estimate uses the median so a normal cycle is priced normally.
	s := Spend{Total: 100, Cycles: 4, Rates: []float64{0.5, 0.4, 0.6, 9.0}}
	got, ok := medianRate(s)
	if !ok || got != 0.6 {
		t.Errorf("medianRate = %v (%v), want 0.6", got, ok)
	}
	if _, ok := medianRate(Spend{Rates: []float64{1, 2}}); ok {
		t.Error("two cycles must not produce a rate estimate")
	}
}

func TestElapsedBarSaturatesPastTheWorstCycle(t *testing.T) {
	// Full bar means "already slower than 9 in 10 cycles", and it cannot overflow past that.
	if got := elapsedBar(0, 600, 900); !strings.HasPrefix(got, "░") {
		t.Errorf("empty bar = %q", got)
	}
	full := elapsedBar(10*time.Hour, 600, 900)
	if strings.Contains(full, "░") || len([]rune(full)) != 24 {
		t.Errorf("saturated bar = %q, want 24 filled cells", full)
	}
	// No ledger, no scale: dots, not a fake fill.
	if got := elapsedBar(time.Minute, 0, 0); !strings.HasPrefix(got, "·") {
		t.Errorf("unscaled bar = %q", got)
	}
}

// TestRenderCockpitShowsWorkAndWhetherItIsNormal is the whole cockpit: what it is doing, how that compares to this loop's own history, what it has burned, and whether anything has landed.
func TestRenderCockpitShowsWorkAndWhetherItIsNormal(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "demo.log")
	writeFile(t, logPath, "2026-08-03 23:27:02 [Demo] [default] cycle 2/100000 — building next ticket\n")
	cp := cockpit{
		Cfg:   Config{Key: "demo", Log: logPath, Target: "/repo/app", LoopBudgetUSD: 400},
		State: StateRunning,
		PID:   29042,
		Prog:  Progress{Shipped: 30, Open: 4, Tot: 34, HasTot: true},
		Spend: Spend{Total: 216.97, Cycles: 36, Has: true, Recent: []int{60, 120, 300, 480, 1800, 1755}, Rates: []float64{0.4, 0.45, 0.5},
			Caches: []int{4_000_000, 4_500_000, 5_000_000, 5_100_000, 6_000_000, 7_000_000}},
		CycleStart: fleetNow.Add(-20 * time.Minute),
		HaveStart:  true,
		Now:        fleetNow,
		Commits:    2,
		Dirty:      true,
		Act: CycleActivity{
			Found: true, Model: "claude-opus-5", Turns: 114, OutTok: 163100, CacheTok: 16240000,
			Tool: "Bash", ToolArg: "go test ./...", ToolAt: fleetNow.Add(-38 * time.Second),
			Recent: []ToolCall{{Name: "Edit", Detail: "src/rig.go", Dur: 2 * time.Second, Failed: true}},
			Latest: fleetNow,
			// The decomposition: a 48k prompt re-paid over 114 turns, plus what each tool put in the context.
			BaseTok: 48_000, ContextEnd: 306_000, BaseRepaid: 5_472_000,
			ByTool: []ToolCost{
				{Tool: "Bash", Calls: 43, AddedTok: 56_000, Repaid: 3_320_000},
				{Tool: "Read", Calls: 2, AddedTok: 28_000, Repaid: 3_120_000},
			},
		},
	}
	cp.P50, cp.P90, cp.MaxSeen = durationBands(cp.Spend.Recent)

	out := renderCockpit(cp)
	for _, want := range []string{
		"● demo · cycle 2 · opus · pid 29042 · 30/34 shipped",
		"20m00s",                       // elapsed, from the log's own cycle line
		"p50 05m00s",                   // the band that makes "slow" a measured claim
		"now      Bash",                // what it is doing
		"go test ./...",                // on what
		"Edit   src/rig.go",            // and what it just did, relative to the repo
		"failed",                       // a failing call is the thing you are watching for
		"cache read 16.24M",            // the bill, in the terms the ledger proved matter
		"3.2x this loop's median read", // the multiple, NOT the share: share is >=90% on 98.3% of all cycles and so says nothing
		"pace     ≈",                   // an estimate, labelled as one
		"context  48.0k at turn 1 → 306.0k now, re-paid over 114 turns",
		"re-paid  prompt 33% · Bash 20% (43 calls, +56.0k) · Read 19% (2 calls, +28.0k)",
		"commits  2 since this cycle started · tree dirty",
		"budget   $216.97 of $400.00",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("cockpit missing %q\n---\n%s", want, out)
		}
	}
}

// TestRenderCockpitForAStoppedLoop: watch must stay useful when nothing is running — it reports why it stopped and what the last cycle cost, rather than an empty frame.
func TestRenderCockpitForAStoppedLoop(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "demo.log")
	writeFile(t, logPath, "2026-08-03 22:00:00 [Demo] WARN agent paused the loop: reviewer debt\n")
	out := renderCockpit(cockpit{
		Cfg:   Config{Key: "demo", Log: logPath},
		State: StateStopped,
		Prog:  Progress{Shipped: 65, Tot: 94, HasTot: true},
		Spend: Spend{Total: 231.69, Tok: 4_200_000, Cache: 91_000_000, Cycles: 90, Has: true},
		Now:   fleetNow,
	})
	if !strings.Contains(out, "parked: reviewer debt") {
		t.Errorf("stopped cockpit must say why:\n%s", out)
	}
	if !strings.Contains(out, "lifetime 4.2M tok (cache 91.0M) over 90 cycles") {
		t.Errorf("stopped cockpit must still report the bill:\n%s", out)
	}
}
