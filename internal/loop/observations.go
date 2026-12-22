package loop

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// `loopctl observations [<loop>]` — the read side of the runner's self-observation ledger.
//
// The runner appends one note per detected signal per cycle to `<log>.observations.jsonl`. This aggregates them: one block per signal, ranked by the money on the cycles that carried it, with the lever and the worst example. That block is what an improvement pass starts from, so it has to say what happened, how often, what it cost, and what to change — in that order, because that is the order those questions get asked in.
//
// Notes are never rewritten or deduplicated on disk. Aggregating on READ keeps the writer a pure append (no read-modify-write from a process that can be killed mid-cycle) and keeps every occurrence's date, which is what makes "is this getting worse" answerable at all.

// observation mirrors the runner's record. It is duplicated rather than shared because this package must not import the runner (the runner imports this one), and the file is the contract between them — a JSONL line, not a Go type.
type observation struct {
	TS      int64   `json:"ts"`
	Loop    string  `json:"loop"`
	Cycle   int     `json:"cycle"`
	Signal  string  `json:"signal"`
	Detail  string  `json:"detail"`
	CostUSD float64 `json:"cost_usd"`
	// Tok is the cycle's fresh tokens, the ranking key. cost_usd stays in the file (older notes carry only it) but cannot rank a fleet where one provider reports $0 for real work.
	Tok   int    `json:"tok,omitempty"`
	Lever string `json:"lever"`
	Model string `json:"model,omitempty"`
}

// signalGroup is every note carrying one signal, folded.
type signalGroup struct {
	Signal    string
	Count     int
	CostUSD   float64 // kept for older notes that carry no token count
	Tok       int     // the tokens on cycles that carried this signal. NOT an estimate of waste: those are different numbers and only one of them is measured.
	First     time.Time
	Last      time.Time
	Lever     string
	Worst     observation // the costliest occurrence, as the concrete example to go look at
	Loops     map[string]int
	LastCycle int
}

// Observations prints the aggregated ledger for one loop, or for every loop when cfgs holds more than one.
func (a *App) Observations(cfgs []Config) error {
	var notes []observation
	for _, c := range cfgs {
		notes = append(notes, readObservations(observationsPath(c.Log))...)
	}
	// Trends come from the usage ledger, not the notes, so they are worth printing even when no signal has fired — a loop can decay without any single cycle looking wrong.
	var trends []Trend
	for _, c := range cfgs {
		if t, ok := deriveTrend(c.Key, c.Log); ok {
			trends = append(trends, t)
		}
	}
	if out := renderTrends(trends); out != "" {
		a.printf("%s", out)
	}
	if len(notes) == 0 {
		a.println("no observations recorded yet.")
		a.println("The runner writes one per detected signal at the end of each cycle, beside the usage ledger.")
		return nil
	}
	groups := foldObservations(notes)
	a.printf("%s", renderObservations(groups, len(notes)))
	return nil
}

// observationsPath mirrors runner.ObservationsPath: the notes sit beside the log, like the usage ledger.
func observationsPath(logPath string) string {
	if logPath == "" {
		return ""
	}
	return strings.TrimSuffix(logPath, ".log") + ".observations.jsonl"
}

// readObservations loads a notes file. A missing file is simply a loop that has not tripped anything.
func readObservations(path string) []observation {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []observation
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var o observation
		if json.Unmarshal(sc.Bytes(), &o) == nil && o.Signal != "" {
			out = append(out, o)
		}
	}
	return out
}

// foldObservations groups notes by signal, keeping the costliest occurrence of each as its example.
func foldObservations(notes []observation) []signalGroup {
	bySignal := map[string]*signalGroup{}
	for _, o := range notes {
		g := bySignal[o.Signal]
		if g == nil {
			g = &signalGroup{Signal: o.Signal, Loops: map[string]int{}, First: time.Unix(o.TS, 0)}
			bySignal[o.Signal] = g
		}
		g.Count++
		g.CostUSD += o.CostUSD
		g.Tok += o.Tok
		g.Loops[o.Loop]++
		if o.Lever != "" {
			g.Lever = o.Lever
		}
		if t := time.Unix(o.TS, 0); t.Before(g.First) {
			g.First = t
		} else if t.After(g.Last) {
			g.Last = t
		}
		if o.Tok > g.Worst.Tok || (o.Tok == g.Worst.Tok && o.CostUSD > g.Worst.CostUSD) {
			g.Worst = o
		}
	}
	out := make([]signalGroup, 0, len(bySignal))
	for _, g := range bySignal {
		out = append(out, *g)
	}
	// Ranked by tokens, because that is the order an improvement pass should spend its attention in — and the one measure both providers report. Notes written before tokens were recorded rank on cost, which keeps a pre-existing ledger readable instead of flattening it to zero.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tok != out[j].Tok {
			return out[i].Tok > out[j].Tok
		}
		if out[i].CostUSD != out[j].CostUSD {
			return out[i].CostUSD > out[j].CostUSD
		}
		return out[i].Signal < out[j].Signal
	})
	return out
}

// renderObservations draws the report. Pure, so the layout is testable.
func renderObservations(groups []signalGroup, total int) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("%d observation(s) across %d signal(s) — what the loops noticed about themselves\n\n", total, len(groups)))
	for _, g := range groups {
		loops := make([]string, 0, len(g.Loops))
		for k := range g.Loops {
			loops = append(loops, k)
		}
		sort.Strings(loops)
		b.WriteString(fmt.Sprintf("%s  ×%d · %s tok on cycles carrying it · %s\n",
			g.Signal, g.Count, tokLabel(g.Tok), strings.Join(loops, ", ")))
		if !g.First.IsZero() {
			span := g.First.Format("Jan 2")
			if g.Last.After(g.First) {
				span += " → " + g.Last.Format("Jan 2")
			}
			b.WriteString(fmt.Sprintf("  seen      %s\n", span))
		}
		if g.Worst.Detail != "" {
			b.WriteString(fmt.Sprintf("  worst     %s cycle %d, %s tok: %s\n", g.Worst.Loop, g.Worst.Cycle, tokLabel(g.Worst.Tok), g.Worst.Detail))
		}
		if g.Lever != "" {
			b.WriteString(fmt.Sprintf("  lever     %s\n", g.Lever))
		}
		b.WriteString("\n")
	}
	b.WriteString("  These are the runner's own notes, not conclusions: it records, you decide what to change.\n")
	return b.String()
}
