package runner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/router"
)

// Self-observation: the runner records its own structural waste, per cycle, where a LEVER EXISTS.
//
// A finding printed to a terminal nobody is watching is lost.
//
// So the runner writes what it notices to `<log>.observations.jsonl`, beside the usage ledger, and `loopctl observations` reads it back aggregated. An improvement pass then starts from measured, dated, per-loop evidence instead of from whatever anyone remembers.
//
// TWO LIMITS, both deliberate, and both about not claiming more than this can do.
//
// The runner does not tune itself from this file. It is deterministic Go: it detects and records, and a human (or an improvement pass) chooses what to change. Anything else would be a self-tuning claim the program cannot honour.
//
// No signal without a lever. A detector that reports something nobody can act on trains its reader to ignore the file, and an ignored ledger is worse than none. Every signal below names the specific change that answers it.

// Observation is one dated, measured note about a cycle. Fields stay flat and small: this file is appended to on every cycle for the life of a loop, and read by tooling, not just eyes.
type Observation struct {
	TS      int64   `json:"ts"`
	Loop    string  `json:"loop"`
	Cycle   int     `json:"cycle"`
	Signal  string  `json:"signal"`
	Detail  string  `json:"detail"`   // the numbers that fired it, so the note is re-checkable
	CostUSD float64 `json:"cost_usd"` // what the cycle carrying this signal cost. NOT an estimate of waste — those two are not the same number, and pretending otherwise would put a fabricated figure into an improvement pass.
	// Tok is that cycle's fresh tokens, and it is the ranking key: cost is claude-only, so a fleet ranked on dollars sorts every codex cycle to the bottom at $0 however much it burned.
	Tok   int    `json:"tok,omitempty"`
	Lever string `json:"lever"` // the specific change that answers it
	Model string `json:"model,omitempty"`
	// The context decomposition, when it was available. Kept structured as well as in Detail so a later analysis pass can aggregate across loops without re-parsing prose.
	Turns      int    `json:"turns,omitempty"`
	CacheTok   int    `json:"cache_tok,omitempty"`
	BaseTok    int    `json:"base_tok,omitempty"`
	BaseRepaid int    `json:"base_repaid,omitempty"`
	TopTool    string `json:"top_tool,omitempty"`
	TopRepaid  int    `json:"top_repaid,omitempty"`
}

// obsInput is everything the detectors need from a finished cycle, gathered by the run loop.
type obsInput struct {
	Loop        string
	Cycle       int
	Model       string
	Rec         router.UsageRecord // the record just ledgered
	MedianCost  float64            // this loop's median cycle cost, 0 when there is no baseline yet
	MedianCache int                // this loop's median cache-read tokens per cycle, 0 when there is no baseline
	MedianTok   int                // this loop's median fresh tokens per cycle; the baseline the detectors fall back to when the provider reports no cost
	StallTicks  int                // heartbeat's worst stretch with no commit or edit, in ticks
	Class       MsgClass           // how the classifier read this cycle's output
	// Bill is the cycle's context decomposition, when its transcript could be read. It turns the context-tax lever from a guess into an attribution: a cycle's cache read is base x turns plus every addition multiplied by the turns that followed it, and whichever term dominates names a DIFFERENT fix.
	Bill    loop.ContextBill
	HasBill bool
}

// Thresholds come from 859 ledgered cycles, not from round numbers: a detector that fires on everything is one nobody reads.
const (
	// A multiple of the loop's own median, because cache SHARE does not discriminate: the median cycle is 98.3% cache read.
	// At 2x plus the $1 floor this fired on 12.3% of those cycles; at 3x, on 4.2%.
	contextTaxMultiple = 2.0
	contextTaxMinCost  = 1.00
	// An outlier is relative to this loop's own median, with a floor so a loop of $0.10 cycles does not report every $0.25 one.
	outlierMultiple = 2.0
	outlierMinCost  = 5.00
	// Provisional floors for a provider that reports no cost, taken from a handful of codex cycles; they apply only when cost is 0.
	contextTaxMinTok = 50_000
	outlierMinTok    = 100_000
	// Two heartbeat ticks with no commit or edit is 10 minutes of a cycle producing nothing recoverable.
	stallTicks = 2
)

// observe runs every detector over one finished cycle. Pure: no clock, no files, no writes — the run loop supplies the timestamp, which is what makes this table-testable.
func observe(in obsInput, now time.Time) []Observation {
	var out []Observation
	add := func(signal, detail, lever string) {
		out = append(out, Observation{
			TS: now.Unix(), Loop: in.Loop, Cycle: in.Cycle, Signal: signal,
			Detail: detail, CostUSD: in.Rec.CostUSD, Tok: in.Rec.InTok + in.Rec.OutTok, Lever: lever, Model: in.Model,
			Turns: in.Bill.Turns, CacheTok: in.Bill.CacheTok, BaseTok: in.Bill.BaseTok,
			BaseRepaid: in.Bill.BaseRepaid, TopTool: in.Bill.Top, TopRepaid: in.Bill.TopRepaid,
		})
	}

	// 1. CONTEXT TAX — re-read far more than this loop normally does, NOT "the share was high" (see the constant for why share cannot carry this).
	if in.MedianCache > 0 && bigEnough(in.Rec, contextTaxMinCost, contextTaxMinTok) &&
		float64(in.Rec.CacheTk) >= contextTaxMultiple*float64(in.MedianCache) {
		detail := fmt.Sprintf("read %s of cache against a %s median for this loop (%.1fx), %s out",
			router.KTok(in.Rec.CacheTk), router.KTok(in.MedianCache), float64(in.Rec.CacheTk)/float64(in.MedianCache), router.KTok(in.Rec.OutTok))
		if share, ok := cacheShare(in.Rec); ok {
			detail += fmt.Sprintf(" [share %.0f%%, for reference only]", share*100)
		}
		if in.HasBill {
			detail += " · " + billSummary(in.Bill)
		}
		add("context-tax", detail, contextLever(in))
	}

	// 2. OUTLIER SPEND — a multiple of this loop's normal cycle, usually a group too big to be one cycle.
	const outlierLever = "split the group, or mark the ticket HUGE so the selector dispatches it alone. A group whose members do not share context pays orientation twice and gets neither done."
	tok := in.Rec.InTok + in.Rec.OutTok
	switch {
	case in.MedianCost > 0 && in.Rec.CostUSD >= outlierMinCost && in.Rec.CostUSD >= outlierMultiple*in.MedianCost:
		add("outlier-spend",
			fmt.Sprintf("$%.2f against a $%.2f median (%.1fx), %d turns in %s", in.Rec.CostUSD, in.MedianCost, in.Rec.CostUSD/in.MedianCost, in.Rec.Turns, secsLabel(in.Rec.Secs)),
			outlierLever)
	case in.Rec.CostUSD == 0 && in.MedianTok > 0 && tok >= outlierMinTok && float64(tok) >= outlierMultiple*float64(in.MedianTok):
		add("outlier-spend",
			fmt.Sprintf("%s tok against a %s median (%.1fx), %d turns in %s", router.KTok(tok), router.KTok(in.MedianTok), float64(tok)/float64(in.MedianTok), in.Rec.Turns, secsLabel(in.Rec.Secs)),
			outlierLever)
	}

	// 3. NO PROGRESS — the cycle ran, but nothing landed for a long stretch. A killed cycle then loses all of it.
	if in.StallTicks >= stallTicks {
		add("no-progress",
			fmt.Sprintf("longest stretch with no commit or edit was %s of a %s cycle", heartbeatEvery*time.Duration(in.StallTicks), secsLabel(in.Rec.Secs)),
			"commit per coherent step so a kill costs the current step, not the cycle. If the cycle was thinking, the ticket needs decomposing before it is dispatched again.")
	}

	// 4. ERROR AS WORK: the output reads as a provider fault or a limit, yet it was ledgered as work, so the classifier has a gap.
	if in.Class == ClassLimit || in.Class == ClassTransient {
		add("error-as-work",
			fmt.Sprintf("output classified %s but the cycle was charged anyway: %q", in.Class, router.CapRunes(in.Rec.Summary, 80)),
			"a classified fault must roll the cycle back before it reaches the ledger. If the class is right and the charge is wrong, the run loop's order is wrong; if the class is wrong, add the byte-exact string to MessageCorpus() with its provenance and widen the pattern.")
	}
	return out
}

// bigEnough is the "this cycle was substantial" floor, in whichever unit the provider actually reports.
// The token arm applies ONLY at $0, so claude keeps the dollar threshold its 859-cycle measurement was taken against and codex stops being invisible to every detector.
func bigEnough(rec router.UsageRecord, minCost float64, minTok int) bool {
	if rec.CostUSD > 0 {
		return rec.CostUSD >= minCost
	}
	return rec.InTok+rec.OutTok >= minTok
}

// billSummary states the decomposition in the note itself, so the evidence for the lever travels with it.
func billSummary(b loop.ContextBill) string {
	base := fmt.Sprintf("prompt %s over %d turns", pctOf(b.BaseRepaid, b.CacheTok), b.Turns)
	if b.Top == "" {
		return "context " + router.KTok(b.BaseTok) + " -> " + router.KTok(b.ContextEnd) + ", " + base + " is the largest term"
	}
	return fmt.Sprintf("context %s -> %s, %s re-paid %s (%d calls, +%s) vs %s",
		router.KTok(b.BaseTok), router.KTok(b.ContextEnd), b.Top, pctOf(b.TopRepaid, b.CacheTok), b.TopCalls, router.KTok(b.TopAdded), base)
}

func pctOf(part, total int) string {
	if total <= 0 {
		return "-"
	}
	return fmt.Sprintf("%d%%", 100*part/total)
}

// contextLever picks the fix from the decomposition rather than naming all of them and hoping.
//
// Every token in the context is re-paid on every later turn, so what matters is which term put it there: large command output and a large prompt need opposite fixes.
func contextLever(in obsInput) string {
	const generic = "the cycle re-read far more than this loop's median. Its transcript could not be read, so the term cannot be attributed — run `loopctl <loop> watch` during a cycle to see the split live."
	if !in.HasBill || in.Bill.CacheTok == 0 {
		return generic
	}
	b := in.Bill
	share := func(part int) int { return 100 * part / b.CacheTok }
	switch {
	case b.Top == "" || share(b.BaseRepaid) >= share(b.TopRepaid):
		return fmt.Sprintf("THE PROMPT is the largest term: %s re-paid over %d turns (%s of the read). Trim the prompt itself — every line in it is paid once per turn, so a 5k cut saves 5k x %d. Slicing docs will not touch this.",
			router.KTok(b.BaseTok), b.Turns, pctOf(b.BaseRepaid, b.CacheTok), b.Turns)
	case b.Top == "Bash":
		return fmt.Sprintf("COMMAND OUTPUT is the largest term: Bash results added %s and were re-paid %s of the read across %d calls. Redirect the noisy ones and read only what matters (`cmd >/tmp/out 2>&1; tail -20 /tmp/out`) — a build log pasted whole at turn 20 of %d is paid %d more times.",
			router.KTok(b.TopAdded), pctOf(b.TopRepaid, b.CacheTok), b.TopCalls, b.Turns, b.Turns-20)
	case b.Top == "Read":
		return fmt.Sprintf("FILE READS are the largest term: %s added over %d reads, re-paid %s of the read. Slice instead of reading whole (scripts/docs-slice.sh), and read tails rather than files where the tail is the answer.",
			router.KTok(b.TopAdded), b.TopCalls, pctOf(b.TopRepaid, b.CacheTok))
	default:
		return fmt.Sprintf("%s is the largest term: %s added over %d calls, re-paid %s of the read. Whatever that tool returns is riding in context for the rest of the cycle — return less of it, or do it later in the cycle where fewer turns follow.",
			b.Top, router.KTok(b.TopAdded), b.TopCalls, pctOf(b.TopRepaid, b.CacheTok))
	}
}

// secsLabel formats a cycle duration for a note.
func secsLabel(secs int) string {
	return (time.Duration(secs) * time.Second).Round(time.Second).String()
}

// Backfill replays a loop's EXISTING usage ledger through the detectors and writes the notes it would have written at the time. Without it, a freshly-added detector has nothing to say until the loop has run for days, and the evidence for an improvement pass is already sitting on disk.
//
// It is idempotent: the notes file is truncated first, then rebuilt from the ledger. Live notes are derived data, so rebuilding them is safe, and the alternative (appending a second copy on every run) makes every count wrong.
// Timestamps come from each ledgered record, not from now, or the report's "seen" span would collapse a loop's whole history onto today.
func Backfill(cfg loop.Config) (int, error) {
	ledger := router.UsagePath(cfg.Log)
	notes := BackfillNotes(cfg.Key, ledger)
	path := ObservationsPath(cfg.Log)
	if path == "" {
		return 0, nil
	}
	if len(notes) == 0 {
		return 0, nil
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		return 0, err
	}
	appendObservations(path, notes)
	return len(notes), nil
}

// BackfillNotes is the pure half: ledger in, notes out. The baseline is computed ONCE over the whole ledger rather than per-cycle, so a note means "unusual for this loop as it stands today" — replaying a growing baseline would report the loop's early cheap cycles as outliers of their own past.
func BackfillNotes(loopKey, ledger string) []Observation {
	medCost, medCache, medTok := ledgerBaseline(ledger)
	if medCost == 0 && medCache == 0 && medTok == 0 {
		return nil
	}
	f, err := os.Open(ledger)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Observation
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var rec router.UsageRecord
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		// StallTicks has no ledgered equivalent, so the no-progress detector cannot be replayed — better silent than invented. The class is recomputed from the ledgered summary, which is exactly how the seven mid-response cycles become visible in hindsight.
		out = append(out, observe(obsInput{
			Loop: loopKey, Cycle: rec.Cycle, Model: rec.Model, Rec: rec,
			MedianCost: medCost, MedianCache: medCache, MedianTok: medTok, Class: classifyOutput(rec.Summary),
		}, time.Unix(rec.TS, 0))...)
	}
	return out
}

// cacheShare is cache-read tokens as a fraction of the tokens that cost money. A cycle with no tokens recorded (an old CLI, a killed run) has no share, rather than a zero that would read as "no re-reading at all".
func cacheShare(r router.UsageRecord) (float64, bool) {
	total := r.CacheTk + r.OutTok + r.InTok
	if total <= 0 {
		return 0, false
	}
	return float64(r.CacheTk) / float64(total), true
}

// ObservationsPath is where a loop's self-observations live: beside its usage ledger, same convention, so the two are found and archived together.
func ObservationsPath(logPath string) string {
	if logPath == "" {
		return ""
	}
	return trimLogSuffix(logPath) + ".observations.jsonl"
}

func trimLogSuffix(p string) string {
	if len(p) > 4 && p[len(p)-4:] == ".log" {
		return p[:len(p)-4]
	}
	return p
}

// appendObservations writes each note as one JSON line. Best-effort, exactly like the usage ledger: observability is never worth failing a cycle over.
func appendObservations(path string, obs []Observation) {
	if path == "" || len(obs) == 0 {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	for _, o := range obs {
		b, err := json.Marshal(o)
		if err != nil {
			continue
		}
		f.Write(append(b, '\n'))
	}
}

// ledgerBaseline is what "normal for this loop" means: the median cycle cost and the median cache read. Medians rather than means, because every loop eventually has one cycle that cost twenty times the rest, and a mean would hide the NEXT one behind it. Under five cycles there is no baseline, and both detectors that need one stay silent rather than guessing.
func ledgerBaseline(ledger string) (medCost float64, medCache, medTok int) {
	if ledger == "" {
		return 0, 0, 0
	}
	f, err := os.Open(ledger)
	if err != nil {
		return 0, 0, 0
	}
	defer f.Close()
	var costs []float64
	var caches, toks []int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var rec router.UsageRecord
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		if rec.CostUSD > 0 {
			costs = append(costs, rec.CostUSD)
		}
		if rec.CacheTk > 0 {
			caches = append(caches, rec.CacheTk)
		}
		if t := rec.InTok + rec.OutTok; t > 0 {
			toks = append(toks, t)
		}
	}
	if len(costs) >= 5 {
		sort.Float64s(costs)
		medCost = costs[len(costs)/2]
	}
	if len(caches) >= 5 {
		sort.Ints(caches)
		medCache = caches[len(caches)/2]
	}
	// The token median is what keeps the detectors alive on a provider that reports no cost: without it a codex loop never trips a single one.
	if len(toks) >= 5 {
		sort.Ints(toks)
		medTok = toks[len(toks)/2]
	}
	return medCost, medCache, medTok
}
