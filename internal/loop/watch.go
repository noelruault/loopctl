package loop

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"
)

// COCKPIT: `loopctl watch [<loop>]` — one cycle, in depth, redrawn every second.
//
// `status` answers "how is this loop doing" from files the runner writes when a cycle ENDS. This answers the question those files cannot: what is the cycle doing right now, and is that normal. Both halves matter — "17 minutes in" means nothing until you know this loop's cycles usually take three, which is why the elapsed bar is drawn against the p50/p90 of its own ledgered history rather than against a round number somebody picked.
//
// It costs nothing to run: no model call, no daemon, no writes. One stat + read per file, once a second.

// cockpit is everything one frame needs, gathered before rendering so the render stays pure and testable.
type cockpit struct {
	Cfg        Config
	State      State
	PID        int
	Prog       Progress
	Spend      Spend
	Act        CycleActivity
	CycleStart time.Time
	HaveStart  bool
	Now        time.Time
	P50, P90   int // seconds, from this loop's own ledger
	MaxSeen    int
	Commits    int
	Dirty      bool
}

// Watch runs the cockpit. once renders a single frame and returns, which is what tests and scripts use; otherwise it redraws until interrupted.
func (a *App) Watch(c Config, args []string) error {
	once := false
	for _, arg := range args {
		if arg == "--once" {
			once = true
		}
	}
	for {
		frame := renderCockpit(a.gatherCockpit(c))
		if once {
			a.printf("%s", frame)
			return nil
		}
		// Home + clear-to-end rather than a full clear: the frame is a fixed height, so overwriting in place does not flicker the way erasing the screen first does.
		a.printf("\033[H\033[J%s", frame)
		a.Ctl.sleep(time.Second)
	}
}

// gatherCockpit reads every source once. Nothing here writes, and nothing here calls a model.
func (a *App) gatherCockpit(c Config) cockpit {
	pid, running, paused := probeState(a.Prober, c.Pat)
	prog := deriveProgress(c)
	cp := cockpit{
		Cfg:   c,
		State: deriveState(running, paused, prog, c.Log),
		PID:   pid,
		Prog:  prog,
		Spend: deriveSpend(c.Log),
		Now:   a.now(),
	}
	cp.CycleStart, cp.HaveStart = cycleStart(c.Log)
	cp.P50, cp.P90, cp.MaxSeen = durationBands(cp.Spend.Recent)
	if running {
		if c.Provider == ProviderCodex {
			cp.Act = readCodexActivity(c, os.Getenv, pid)
		} else {
			cp.Act = readActivity(c, a.Reg.LoopsDir+"/"+c.Key+".prompt", a.Reg.Home, a.Reg.claudeConfigDirs(os.Getenv))
		}
		if cp.HaveStart {
			cp.Commits = a.Git.commitsSince(c.Target, cp.CycleStart.Format(time.RFC3339))
		}
		cp.Dirty = a.Git.isDirty(c.Target)
	}
	return cp
}

// durationBands returns the p50, p90 and max of a loop's ledgered cycle durations. Fewer than five cycles is no baseline at all and reports zeros, because a band drawn from two samples invites more confidence than it earns.
func durationBands(secs []int) (p50, p90, max int) {
	if len(secs) < 5 {
		for _, v := range secs {
			if v > max {
				max = v
			}
		}
		return 0, 0, max
	}
	sorted := append([]int(nil), secs...)
	sort.Ints(sorted)
	// NEAREST-RANK (ceil), not index-interpolation: the cockpit claims a full bar means "slower than 9 in 10 cycles", and only the nearest-rank definition makes that sentence true. Interpolating put p90 of six cycles at the fifth, which quietly understates the tail the loop actually has.
	pick := func(q float64) int {
		i := int(math.Ceil(q*float64(len(sorted)))) - 1
		if i < 0 {
			i = 0
		}
		if i >= len(sorted) {
			i = len(sorted) - 1
		}
		return sorted[i]
	}
	return pick(0.5), pick(0.9), sorted[len(sorted)-1]
}

// renderCockpit draws one frame.
func renderCockpit(cp cockpit) string {
	var b strings.Builder
	c := cp.Cfg

	// Header: who, which cycle, on what.
	head := []string{cp.State.dot() + " " + c.Key}
	if cyc := lastCycleLabel(c.Log); cyc != "" {
		head = append(head, cyc)
	}
	if cp.Act.Model != "" {
		head = append(head, shortModel(cp.Act.Model))
	} else if c.Model != "" {
		head = append(head, c.Model)
	}
	if cp.PID > 0 {
		head = append(head, fmt.Sprintf("pid %d", cp.PID))
	}
	head = append(head, fmt.Sprintf("%s shipped", countLabel(cp.Prog)))
	b.WriteString(strings.Join(head, " · ") + "\n\n")

	if cp.State != StateRunning {
		b.WriteString("  " + activity(c, cp.State, cp.Now, nil, nil) + "\n")
		if cp.Spend.Has {
			b.WriteString("  last cycle  " + metricLine(cp.Spend.Last) + "\n")
		}
		b.WriteString("\n  " + fmt.Sprintf("lifetime %s tok (cache %s) over %d cycles",
			tokLabel(cp.Spend.Tok), tokLabel(cp.Spend.Cache), cp.Spend.Cycles) + "\n")
		return b.String()
	}

	// Elapsed, against this loop's own history.
	elapsed := time.Duration(0)
	if cp.HaveStart {
		elapsed = cp.Now.Sub(cp.CycleStart)
	}
	b.WriteString(fmt.Sprintf("  elapsed  %s  %s\n", elapsedBar(elapsed, cp.P90, cp.MaxSeen), compactDur(elapsed)))
	if cp.P50 > 0 {
		b.WriteString(fmt.Sprintf("           p50 %s · p90 %s · slowest seen %s  (%d cycles)\n",
			compactDur(time.Duration(cp.P50)*time.Second),
			compactDur(time.Duration(cp.P90)*time.Second),
			compactDur(time.Duration(cp.MaxSeen)*time.Second), cp.Spend.Cycles))
	} else {
		b.WriteString("           no baseline yet — fewer than 5 ledgered cycles\n")
	}
	b.WriteString("\n")

	// What it is doing, and what it just did.
	if !cp.Act.Found {
		b.WriteString("  now      (no cycle transcript found — the cycle may be starting)\n")
	} else {
		if cp.Act.Tool != "" {
			b.WriteString(fmt.Sprintf("  %-8s %-6s %-46s %s\n", "now", cp.Act.Tool, cp.Act.Detail(), compactDur(cp.Now.Sub(cp.Act.ToolAt))))
		} else {
			b.WriteString(fmt.Sprintf("  %-8s %-6s %-46s %s\n", "now", "think", "", compactDur(cp.Now.Sub(cp.Act.Latest))+" since the last event"))
		}
		recent := cp.Act.Recent
		if len(recent) > 5 {
			recent = recent[len(recent)-5:]
		}
		for i := len(recent) - 1; i >= 0; i-- {
			label := ""
			if i == len(recent)-1 {
				label = "before"
			}
			t := recent[i]
			mark := ""
			if t.Failed {
				mark = "  failed"
			}
			b.WriteString(fmt.Sprintf("  %-8s %-6s %-46s %s%s\n", label, t.Name, t.Detail, compactDur(t.Dur), mark))
		}
		b.WriteString("\n")

		// The money view. NOT the cache SHARE: over 859 ledgered cycles 100% are >=50% cache read and the median is 98.3%, so a share reads as alarming on every healthy cycle and means nothing. The multiple against this loop's own median is what separates an expensive cycle from a normal one, and it is the same discriminator internal/runner/observe.go files a note on.
		line := fmt.Sprintf("  tokens   out %s · cache read %s", ktok(cp.Act.OutTok), ktok(cp.Act.CacheTok))
		if med := medianInt(cp.Spend.Caches); med > 0 {
			mult := float64(cp.Act.CacheTok) / float64(med)
			line += fmt.Sprintf(" · %.1fx this loop's median read (%s)", mult, ktok(med))
			if mult >= 2 {
				line += " ← re-reading far more than usual"
			}
		}
		b.WriteString(line + "\n")

		// WHY the read is that size. Every token that enters the context is re-paid on every later turn, so this names the lever instead of leaving "cache read is high" as the whole story.
		if cp.Act.Turns > 0 && cp.Act.BaseTok > 0 {
			b.WriteString(fmt.Sprintf("  context  %s at turn 1 → %s now, re-paid over %d turns\n",
				ktok(cp.Act.BaseTok), ktok(cp.Act.ContextEnd), cp.Act.Turns))
			parts := []string{fmt.Sprintf("prompt %s", pct(cp.Act.BaseRepaid, cp.Act.CacheTok))}
			for i, t := range cp.Act.ByTool {
				if i == 3 {
					break
				}
				parts = append(parts, fmt.Sprintf("%s %s (%d calls, +%s)", t.Tool, pct(t.Repaid, cp.Act.CacheTok), t.Calls, ktok(t.AddedTok)))
			}
			b.WriteString("  re-paid  " + strings.Join(parts, " · ") + "\n")
		}
		b.WriteString(fmt.Sprintf("  turns    %d\n", cp.Act.Turns))
	}

	// Pace: this cycle against what this loop's own cycles normally burn. The rate is the median of its ledgered history, so "is this one unusual" is answerable without a price list — which is the only form that works for both providers.
	if rate, ok := medianRate(cp.Spend); ok && elapsed > 0 {
		b.WriteString(fmt.Sprintf("  pace     ≈%s tok this cycle at %s/min (median for this loop) · %s avg/cycle · %s lifetime\n",
			tokLabel(int(rate*elapsed.Minutes())), tokLabel(int(rate)), tokLabel(cp.Spend.Tok/cp.Spend.Cycles), tokLabel(cp.Spend.Tok)))
	} else if cp.Spend.Has {
		b.WriteString(fmt.Sprintf("  pace     %s tok lifetime over %d cycles\n", tokLabel(cp.Spend.Tok), cp.Spend.Cycles))
	}

	tree := "clean"
	if cp.Dirty {
		tree = "dirty (work not committed yet)"
	}
	b.WriteString(fmt.Sprintf("  commits  %d since this cycle started · tree %s\n", cp.Commits, tree))
	// A provider that reports no cost would render a budget bar that can never move — an operator reading "$0.00 of $150.00" would take it for headroom rather than for a guard that cannot fire. codex reports the usage WINDOW instead, which is the thing that actually stops the loop.
	if cp.Cfg.Provider == ProviderCodex {
		switch {
		case cp.Act.LimitPct > 0 && !cp.Act.LimitResets.IsZero():
			b.WriteString(fmt.Sprintf("  usage    %.0f%% of the window · resets %s (no dollar cost reported)\n",
				cp.Act.LimitPct, cp.Act.LimitResets.Format("Mon 15:04")))
		case cp.Act.LimitPct > 0:
			b.WriteString(fmt.Sprintf("  usage    %.0f%% of the window (no dollar cost reported)\n", cp.Act.LimitPct))
		default:
			b.WriteString("  usage    n/a — codex reports no cost; the usage-limit wait is what bounds this loop\n")
		}
	} else if cp.Cfg.LoopBudgetUSD > 0 {
		left := cp.Cfg.LoopBudgetUSD - cp.Spend.Total
		b.WriteString(fmt.Sprintf("  budget   %s of %s · %s left\n", money(cp.Spend.Total), money(cp.Cfg.LoopBudgetUSD), money(left)))
	}
	return b.String()
}

// elapsedBar draws elapsed against the p90 of this loop's own cycles, so a full bar means "this is already slower than 9 in 10 cycles" rather than an arbitrary fraction. Past p90 it keeps filling to the slowest cycle ever seen, then saturates.
func elapsedBar(elapsed time.Duration, p90, max int) string {
	const width = 24
	scale := p90
	if scale <= 0 {
		scale = max
	}
	if scale <= 0 {
		return strings.Repeat("·", width)
	}
	frac := elapsed.Seconds() / float64(scale)
	filled := int(frac * float64(width))
	if filled > width {
		filled = width
	}
	if filled < 0 {
		filled = 0
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

// pct renders a share of the cycle's cache read, or "-" when there is nothing to divide by.
func pct(part, total int) string {
	if total <= 0 {
		return "-"
	}
	return fmt.Sprintf("%d%%", 100*part/total)
}

// medianInt is the median of a sample, or 0 under five values — the same "no baseline from a thin sample" rule the duration bands use.
func medianInt(v []int) int {
	if len(v) < 5 {
		return 0
	}
	s := append([]int(nil), v...)
	sort.Ints(s)
	return s[len(s)/2]
}

// medianRate is this loop's median dollars-per-minute across ledgered cycles, used to estimate what the cycle in flight has spent. It needs at least three cycles; below that the estimate would be noise wearing a decimal point.
func medianRate(s Spend) (float64, bool) {
	if len(s.Rates) < 3 {
		return 0, false
	}
	r := append([]float64(nil), s.Rates...)
	sort.Float64s(r)
	return r[len(r)/2], true
}

// shortModel trims the API's model id to what an operator says out loud: claude-opus-5 -> opus.
func shortModel(m string) string {
	m = strings.TrimPrefix(m, "claude-")
	for _, name := range []string{"opus", "sonnet", "haiku", "fable"} {
		if strings.HasPrefix(m, name) {
			return name
		}
	}
	return m
}

// ktok renders a token count at the magnitude a human reads: 14.2k, 1.83M.
func ktok(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}
