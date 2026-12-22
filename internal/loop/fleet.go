package loop

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The FLEET overview: one line per loop, no scrolling, sorted by what needs attention.
//
// It replaces a list of states with a list of ANSWERS. A state word tells you a loop is alive; this tells you what it is doing, how long it has been doing it, what it has cost, and — via the bar of recent cycle durations — whether that is normal for this loop. A stall reads as a shape rather than as a number you have to remember the previous value of.

// sparkGlyphs are the eight block heights, low to high.
var sparkGlyphs = []rune("▁▂▃▄▅▆▇█")

// sparkline renders values as block glyphs, scaled so the window's own max is full height. Scaling per window rather than globally is deliberate: the question is "is this cycle unusual FOR THIS LOOP", and a loop whose cycles are all ~3 minutes should still show its 20-minute outlier as a full bar.
// An empty window renders as nothing at all, which is honest — there is no history to show.
func sparkline(values []int) string {
	if len(values) == 0 {
		return ""
	}
	max := 0
	for _, v := range values {
		if v > max {
			max = v
		}
	}
	if max <= 0 {
		return strings.Repeat(string(sparkGlyphs[0]), len(values))
	}
	var b strings.Builder
	for _, v := range values {
		if v < 0 {
			v = 0
		}
		i := (v * (len(sparkGlyphs) - 1)) / max
		b.WriteRune(sparkGlyphs[i])
	}
	return b.String()
}

// recentSecs returns the durations of the last n ledgered cycles, oldest first.
func recentSecs(s Spend, n int) []int {
	if len(s.Recent) <= n {
		return s.Recent
	}
	return s.Recent[len(s.Recent)-n:]
}

var (
	// "waiting 21600s for reset" — the runner's own wording for a limit wait.
	waitSecsRe = regexp.MustCompile(`waiting (\d+)s`)
	// "WARN agent paused the loop: <reason>" / "WARN <reason> — pausing loop".
	pausedRe = regexp.MustCompile(`(?i)paused the loop: (.+)$`)
	// "done after 25 cycle(s)"
	doneCyclesRe = regexp.MustCompile(`done after (\d+) cycle`)
	// A log line's leading "2026-08-03 22:26:56" stamp.
	logStampRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})`)
)

// logStamp parses a log line's leading timestamp in the runner's own format, in local time (that is what the runner writes and what a human comparing against their clock expects).
func logStamp(line string) (time.Time, bool) {
	m := logStampRe.FindStringSubmatch(line)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", m[1], time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// activity is the right-hand column: what this loop is doing, in the terms that matter for that state.
// Each state gets a different sentence because each one has a different next question — a waiting loop prompts "until when", a paused one "why", a building one "for how long".
func activity(c Config, state State, now time.Time, act *CycleActivity, frozen *time.Duration) string {
	switch state {
	case StateRunning:
		s := "now"
		if start, ok := cycleStart(c.Log); ok {
			s += " " + compactDur(now.Sub(start))
		}
		switch {
		case act != nil && act.Tool != "":
			s += "  " + act.Tool
		case act != nil:
			s += "  think" // between tools: the model is composing, which is not the same as stuck
		}
		return s
	case StateWaiting:
		last := lastLogLine(c.Log)
		m := waitSecsRe.FindStringSubmatch(last)
		start, haveStart := logStamp(last)
		if m == nil || !haveStart {
			return tidyLogLine(last)
		}
		secs, _ := strconv.Atoi(m[1])
		end := start.Add(time.Duration(secs) * time.Second)
		if rem := end.Sub(now); rem > 0 {
			return fmt.Sprintf("waiting %s → %s", compactDur(rem), end.Format("15:04"))
		}
		// The deadline has passed and the loop has not logged since. Say so rather than printing a negative countdown: this is exactly the shape of the sleep-through-the-reset stall.
		return fmt.Sprintf("waiting · due %s, %s ago", end.Format("15:04"), compactDur(now.Sub(end)))
	case StatePaused:
		if frozen != nil {
			return "paused mid-cycle — " + stallText(c.Log, *frozen)
		}
		if m := pausedRe.FindStringSubmatch(lastPausedLine(c.Log)); m != nil {
			return "paused: " + truncateRunes(strings.TrimSpace(m[1]), 40)
		}
		return "paused"
	case StateDone:
		for _, l := range logTail(c.Log, 40) {
			if m := doneCyclesRe.FindStringSubmatch(l); m != nil {
				return "done " + m[1] + " cycles"
			}
		}
		return "done"
	default:
		// A stopped loop whose last act was a pause is PARKED, not merely off: the reason is why nobody has restarted it, and it is the most useful thing the row can say.
		if m := pausedRe.FindStringSubmatch(lastPausedLine(c.Log)); m != nil {
			return "parked: " + truncateRunes(strings.TrimSpace(m[1]), 38)
		}
		return tidyLogLine(lastLogLine(c.Log))
	}
}

// tidyLogLine turns a raw log line into a fleet cell: no timestamp, no label, no trailing em-dash left by an empty cycle summary.
func tidyLogLine(line string) string {
	s := strings.TrimSpace(stripStamp(line))
	s = strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "—")), "-")
	return truncateRunes(strings.TrimSpace(s), 44)
}

// stallText renders "cycle 7 stranded 1h11m" — shared wording so the fleet row and the full status line never drift apart.
func stallText(logPath string, frozen time.Duration) string {
	cyc := lastCycleLabel(logPath)
	if cyc == "" {
		cyc = "cycle ?"
	}
	return fmt.Sprintf("%s stranded %s", cyc, compactDur(frozen))
}

// lastPausedLine returns the most recent pause line in the log tail, so the reason survives the "resumed" line the runner writes after it.
func lastPausedLine(path string) string {
	found := ""
	for _, l := range logTail(path, 200) {
		if pausedRe.MatchString(l) {
			found = l
		}
	}
	return found
}

// stripStamp drops a log line's leading timestamp and "[Label] " prefix — in a fleet row the loop is already named by its own column.
func stripStamp(line string) string {
	if m := logStampRe.FindString(line); m != "" {
		line = strings.TrimSpace(line[len(m):])
	}
	if i := strings.Index(line, "] "); i >= 0 && strings.HasPrefix(line, "[") {
		line = line[i+2:]
	}
	return line
}

// cycleStart returns the timestamp of the most recent "cycle N/M — building next ticket" line, i.e. when the current cycle began.
func cycleStart(path string) (time.Time, bool) {
	for _, l := range reverse(logTail(path, 400)) {
		if cycleRe.MatchString(l) && strings.Contains(l, "building next ticket") {
			return logStamp(l)
		}
	}
	return time.Time{}, false
}

func reverse(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[len(in)-1-i] = s
	}
	return out
}

// compactDur formats a duration the way a glance wants it: minutes and seconds under an hour, hours and minutes above, days above that. Never more than two units.
func compactDur(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%02dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%02dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}

// statePriority orders the fleet by what needs a human: work in flight first (you want to see it moving), then anything parked (a wait may be stale, a pause needs a decision), then the finished.
// Alphabetical order is what the old overview used, and it buried the one loop that mattered.
func statePriority(s State) int {
	switch s {
	case StateRunning:
		return 0
	case StateWaiting:
		return 1
	case StatePaused:
		return 2
	case StateStopped:
		return 3
	default: // done
		return 4
	}
}

// fleetRow is one rendered loop plus the lanes under it.
type fleetRow struct {
	Key      string
	Dot      string
	State    State
	Count    string
	Tok      int
	HasTok   bool
	Spark    string
	Activity string
	Lanes    []fleetRow
}

// renderFleet lays the rows out into the final block: column widths from the content, a right-aligned window label over the bars, and a footer that totals the estate. Pure, so its layout is testable.
func renderFleet(rows []fleetRow, window int) string {
	keyW := 4
	for _, r := range rows {
		if n := len([]rune(r.Key)); n > keyW {
			keyW = n
		}
		for _, l := range r.Lanes {
			if n := len([]rune(l.Key)) + 7; n > keyW {
				keyW = n
			}
		}
	}
	countW, tokW := 5, 9
	for _, r := range rows {
		if n := len(r.Count); n > countW {
			countW = n
		}
		if n := len(tokLabel(r.Tok)) + 4; n > tokW {
			tokW = n
		}
	}

	var b strings.Builder
	// The bar column only earns a label when something has history to draw.
	if window > 0 {
		lead := 2 + keyW + 2 + countW + 2 + tokW + 2
		b.WriteString(strings.Repeat(" ", lead))
		b.WriteString(fmt.Sprintf("── last %d cycles ──\n", window))
	}

	line := func(r fleetRow, indent string) {
		key := indent + r.Key
		spend := ""
		if r.HasTok {
			spend = tokLabel(r.Tok) + " tok"
		}
		b.WriteString(fmt.Sprintf("%s %-*s  %*s  %*s  %-*s  %s\n",
			r.Dot, keyW, key, countW, r.Count, tokW, spend, window, r.Spark, r.Activity))
	}
	total := 0
	byState := map[State]int{}
	lanes := 0
	for _, r := range rows {
		line(r, "")
		total += r.Tok
		byState[r.State]++
		for _, l := range r.Lanes {
			line(l, "  └ lane ")
			total += l.Tok
			lanes++
		}
	}

	b.WriteString(strings.Repeat("─", 60) + "\n")
	parts := []string{
		fmt.Sprintf("%d loops", len(rows)),
		tokLabel(total) + " tok lifetime",
	}
	for _, s := range []State{StateRunning, StateWaiting, StatePaused, StateStopped, StateDone} {
		if n := byState[s]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, stateNoun(s)))
		}
	}
	if lanes > 0 {
		parts = append(parts, fmt.Sprintf("%d lane", lanes)+plural(lanes))
	}
	b.WriteString("  " + strings.Join(parts, " · ") + "\n")
	b.WriteString("  loopctl <name> status · loopctl <name> watch\n")
	return b.String()
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// stateNoun is the footer's word for a state — "building" rather than "running", because the footer is counting what the estate is DOING.
func stateNoun(s State) string {
	switch s {
	case StateRunning:
		return "building"
	case StateWaiting:
		return "waiting"
	case StatePaused:
		return "paused"
	case StateStopped:
		return "stopped"
	default:
		return "done"
	}
}

func money(v float64) string { return fmt.Sprintf("$%.2f", v) }

// sortFleet orders rows by attention, then by key so the output is stable between redraws.
func sortFleet(rows []fleetRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := statePriority(rows[i].State), statePriority(rows[j].State); a != b {
			return a < b
		}
		return rows[i].Key < rows[j].Key
	})
}
