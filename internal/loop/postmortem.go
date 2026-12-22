package loop

// `loopctl <loop> postmortem` — every run this loop has ever had, folded from the four files the runner already writes: the run ledger, the usage ledger, the observations and the interruptions.
//
// This is the read side of "improve after each run". `status` answers how the loop is doing NOW and `observations` ranks waste across the estate; neither can say what one RUN did, which is the unit a retro is actually about.

import (
	"fmt"
	"strings"
	"time"

	"github.com/noelruault/router"
)

// Postmortem prints the run history for each config given.
func (a *App) Postmortem(cfgs []Config) error {
	for i, c := range cfgs {
		if i > 0 {
			a.println("")
		}
		a.printf("%s", renderPostmortem(c, a.gatherRuns(c), a.now()))
	}
	return nil
}

func (a *App) gatherRuns(c Config) []Run {
	return foldRuns(
		readRuns(RunsPath(c.Log)),
		readLedger(router.UsagePath(c.Log)),
		readObservations(observationsPath(c.Log)),
	)
}

// renderPostmortem draws the report. Pure, so the layout is testable.
func renderPostmortem(c Config, runs []Run, now time.Time) string {
	var b strings.Builder
	b.WriteString(c.Key + " — postmortem\n\n")
	if len(runs) == 0 {
		b.WriteString("no runs recorded yet.\n")
		b.WriteString("The runner writes one record when it starts and one when it stops, beside the usage ledger (" + RunsPath(c.Log) + ").\n")
		b.WriteString("Runs that predate this ledger are still in the usage ledger; they simply have no run boundaries.\n")
		return b.String()
	}

	totTok, totCache, totCycles := 0, 0, 0
	for _, r := range runs {
		tok, cache := r.Tok()
		totTok, totCache, totCycles = totTok+tok, totCache+cache, totCycles+len(r.Cycles)
	}
	b.WriteString(fmt.Sprintf("%d run(s) · %d cycles · %s tok (cache %s)\n\n",
		len(runs), totCycles, tokLabel(totTok), tokLabel(totCache)))

	for _, r := range runs {
		tok, cache := r.Tok()
		span := r.Started.Format("Jan 2 15:04")
		end := r.Ended
		if r.Live {
			end = now
		}
		if !end.IsZero() {
			span += " → " + end.Format("15:04") + " (" + compactDur(end.Sub(r.Started)) + ")"
		}
		who := strings.TrimSpace(strings.Join(nonEmpty(providerLabel(r), r.Model, r.Acct, laneLabel(r)), " · "))
		b.WriteString(fmt.Sprintf("run %s  %s  %s\n", r.Run, span, who))
		b.WriteString(fmt.Sprintf("  %d cycles · %s tok (cache %s) · %s\n",
			len(r.Cycles), tokLabel(tok), tokLabel(cache), endLabel(r)))

		for _, cyc := range r.Cycles {
			b.WriteString("    " + metricLine(cyc) + "\n")
		}
		for _, n := range dedupeSignals(r.Notes) {
			b.WriteString(fmt.Sprintf("    ! %s ×%d — %s\n", n.Signal, n.Count, n.Lever))
		}
		b.WriteString("\n")
	}
	b.WriteString("full detail: " + router.UsagePath(c.Log) + " · " + observationsPath(c.Log) + "\n")
	return b.String()
}

// endLabel says how a run finished, and says plainly when it did not finish at all: a run with no end record was killed or is still going, and reporting that as a clean stop is the one thing a postmortem must not do.
func endLabel(r Run) string {
	switch {
	case r.Rebuilt:
		return "rebuilt from the usage ledger — no boundary was recorded"
	case r.Live && r.Reason == "":
		return "no end record — killed, or still running"
	case r.Reason == "":
		return "ended"
	default:
		return "ended: " + r.Reason
	}
}

// providerLabel leaves a rebuilt run's provider BLANK rather than defaulting it to claude: a postmortem that invents which CLI produced a run is worse than one that admits it does not know.
func providerLabel(r Run) string {
	switch {
	case r.Provider != "":
		return r.Provider
	case r.Rebuilt:
		return ""
	default:
		return ProviderClaude
	}
}

func laneLabel(r Run) string {
	if r.Lane == "" {
		return ""
	}
	return "lane " + r.Lane
}

func nonEmpty(in ...string) []string {
	var out []string
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// signalCount is one signal folded within a single run — a retro wants "context-tax fired 4 times, here is the lever", not four identical lines.
type signalCount struct {
	Signal string
	Count  int
	Lever  string
}

func dedupeSignals(notes []observation) []signalCount {
	var out []signalCount
	idx := map[string]int{}
	for _, n := range notes {
		if i, ok := idx[n.Signal]; ok {
			out[i].Count++
			continue
		}
		idx[n.Signal] = len(out)
		out = append(out, signalCount{Signal: n.Signal, Count: 1, Lever: n.Lever})
	}
	return out
}
