package loop

// The RUN ledger: one dated record per launch of a runner, beside the per-cycle usage ledger.
//
// The cycle ledger alone cannot answer "how did that run go". Its `cycle` counter is per-process and resets on every restart, so twenty ledger lines could be one long run or six short ones, and nothing said which provider, model or account produced them, or how the run ENDED — the difference between "shipped the backlog" and "was killed four hours in" leaves no trace at all.
//
// A run is recorded twice: `start` when the runner begins and `end` when it leaves the loop normally. A run with no `end` was killed or is still going, and that asymmetry is the point — it is the only durable evidence a run died.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/noelruault/router"
)

// RunRecord is one line of `<log>.runs.jsonl`.
type RunRecord struct {
	TS    int64  `json:"ts"`
	Run   string `json:"run"`   // stable across this run's two records: "<pid>-<start unix>"
	Event string `json:"event"` // "start" | "end"
	Loop  string `json:"loop"`

	// Written on start.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Acct     string `json:"acct,omitempty"`
	Lane     string `json:"lane,omitempty"`
	Max      int    `json:"max,omitempty"`
	PID      int    `json:"pid,omitempty"`

	// Written on end.
	Reason string `json:"reason,omitempty"`
	Cycles int    `json:"cycles,omitempty"`
}

// RunsPath derives the run ledger from the logfile path, matching UsagePath's shape.
func RunsPath(logPath string) string {
	if logPath == "" {
		return ""
	}
	return strings.TrimSuffix(logPath, ".log") + ".runs.jsonl"
}

// RunID names a run by the two things that identify it without a random source: the process and when it started.
func RunID(pid int, start time.Time) string { return fmt.Sprintf("%d-%d", pid, start.Unix()) }

// AppendRun appends one record. Best-effort like the usage ledger: postmortem data is never worth failing a cycle over.
func AppendRun(path string, rec RunRecord) {
	if path == "" {
		return
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

// readLedger reads every cycle record. deriveSpend folds the same file into totals; the postmortem needs the rows themselves.
func readLedger(path string) []router.UsageRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []router.UsageRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var rec router.UsageRecord
		if json.Unmarshal(sc.Bytes(), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func readRuns(path string) []RunRecord {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []RunRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var rec RunRecord
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Run != "" {
			out = append(out, rec)
		}
	}
	return out
}

func endRunForPID(path, loopKey string, pid int, at time.Time, reason string) {
	recs := readRuns(path)
	ended := make(map[string]bool, len(recs))
	for _, rec := range recs {
		if rec.Event == "end" {
			ended[rec.Run] = true
		}
	}
	for i := len(recs) - 1; i >= 0; i-- {
		rec := recs[i]
		if rec.Event != "start" || rec.PID != pid || ended[rec.Run] {
			continue
		}
		AppendRun(path, RunRecord{TS: at.Unix(), Run: rec.Run, Event: "end", Loop: loopKey, Reason: reason})
		return
	}
}

// Run is one launch, folded: its start record, how it ended, and every cycle the usage ledger attributes to it.
type Run struct {
	RunRecord
	Started time.Time
	Ended   time.Time
	Reason  string
	Live    bool // no end record: killed, or still running
	Cycles  []router.UsageRecord
	Notes   []observation
	// Rebuilt marks a run inferred from the usage ledger rather than recorded: every run that predates the run ledger, recovered because the cycle counter restarting at 1 IS a relaunch. Its provider, model and end reason are unknowable and stay empty rather than being guessed.
	Rebuilt bool
}

// Tok and Cache total the run's ledgered cycles.
func (r Run) Tok() (tok, cache int) {
	for _, c := range r.Cycles {
		tok += c.InTok + c.OutTok
		cache += c.CacheTk
	}
	return tok, cache
}

// foldRuns pairs start/end records and attributes each ledgered cycle to the run that was live when it was written.
// Attribution is by TIMESTAMP, not by the ledger's cycle number, which resets to 1 on every restart and would otherwise merge six runs into one.
func foldRuns(recs []RunRecord, cycles []router.UsageRecord, notes []observation) []Run {
	byID := map[string]*Run{}
	var order []string
	for _, rec := range recs {
		r := byID[rec.Run]
		if r == nil {
			r = &Run{}
			byID[rec.Run] = r
			order = append(order, rec.Run)
		}
		switch rec.Event {
		case "start":
			r.RunRecord = rec
			r.Started = time.Unix(rec.TS, 0)
			r.Live = r.Ended.IsZero()
		case "end":
			r.Ended = time.Unix(rec.TS, 0)
			r.Reason = rec.Reason
			r.Live = false
			if r.RunRecord.Run == "" {
				r.RunRecord = rec
			}
		}
	}
	runs := make([]Run, 0, len(order))
	for _, id := range order {
		runs = append(runs, *byID[id])
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].Started.Before(runs[j].Started) })

	// A cycle belongs to the last run that had started before it was ledgered, bounded by that run's end when it has one.
	assign := func(ts int64) int {
		at := time.Unix(ts, 0)
		for i := len(runs) - 1; i >= 0; i-- {
			if at.Before(runs[i].Started) {
				continue
			}
			if !runs[i].Ended.IsZero() && at.After(runs[i].Ended) {
				return -1
			}
			return i
		}
		return -1
	}
	var orphans []router.UsageRecord
	for _, c := range cycles {
		if i := assign(c.TS); i >= 0 {
			runs[i].Cycles = append(runs[i].Cycles, c)
			continue
		}
		orphans = append(orphans, c)
	}
	runs = append(runs, rebuildRuns(orphans)...)
	sort.Slice(runs, func(i, j int) bool { return runs[i].Started.Before(runs[j].Started) })

	// Notes attach after the rebuild so a signal from a pre-ledger run lands on the run it belongs to instead of nowhere.
	for _, n := range notes {
		for i := range runs {
			if len(runs[i].Cycles) == 0 {
				continue
			}
			first, last := runs[i].Cycles[0].TS, runs[i].Cycles[len(runs[i].Cycles)-1].TS
			if n.TS >= first-cycleSlack && n.TS <= last+cycleSlack {
				runs[i].Notes = append(runs[i].Notes, n)
				break
			}
		}
	}
	return runs
}

// cycleSlack is how far after a cycle's ledger line its observation can land and still belong to it. Both are written in the same instant, so this only has to absorb a clock tick.
const cycleSlack = 120

// rebuildRuns recovers the runs that predate the run ledger, from the one relaunch signal the ledger already carries: the cycle counter is per-process, so a number that does not advance is a new process.
func rebuildRuns(cycles []router.UsageRecord) []Run {
	var out []Run
	prev := -1
	for _, c := range cycles {
		if c.Cycle <= prev || len(out) == 0 {
			// A ledger line is written when its cycle ENDS, so the run began at least one cycle earlier. Secs is recorded, so backing it out is arithmetic rather than a guess.
			out = append(out, Run{
				RunRecord: RunRecord{Run: fmt.Sprintf("rebuilt-%d", c.TS), Model: c.Model, Acct: c.Acct},
				Started:   time.Unix(c.TS-int64(c.Secs), 0),
				Rebuilt:   true,
			})
		}
		last := &out[len(out)-1]
		last.Cycles = append(last.Cycles, c)
		last.Ended = time.Unix(c.TS, 0)
		prev = c.Cycle
	}
	return out
}
