package router

// Cycle-output classification: recognize what one `claude -p` result means so an executor can keep going, wait out a reset, retry a provider fault, or stop for a human.
// The executor owns the reaction; the recognition lives here once, measured against a frozen corpus (MessageCorpus).
//
// Extracted from loopctl so every executor shares one classifier.

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MsgClass is the ground-truth category of one cycle-output blob. The three non-normal classes want opposite reactions, and confusing two of them is how an unattended executor either spins or stalls.
type MsgClass int

const (
	// ClassNormal is ordinary cycle output — a ticket summary, a sentinel.
	ClassNormal MsgClass = iota
	// ClassTransient is a PROVIDER-side failure: overload, throttle, 5xx, timeout, dropped connection.
	// Nothing is wrong with the account or the work, so retry without charging the cycle.
	ClassTransient
	// ClassLimit is account exhaustion: the session, weekly or model window is spent. Wait for the reset.
	ClassLimit
	// ClassFatal needs a human: bad credentials, no credit, org policy. Every retry of these is pure waste, and retrying a bad key is how you get a credential lockout instead of an error message.
	ClassFatal
)

func (c MsgClass) String() string {
	switch c {
	case ClassTransient:
		return "transient"
	case ClassLimit:
		return "limit"
	case ClassFatal:
		return "fatal"
	default:
		return "normal"
	}
}

// networkErrRe matches the transient-connectivity errors that mean "the network dropped mid-cycle" — a cycle hit while claude could not reach the API. A match rolls the cycle counter back and waits for connectivity (no cycle burned). Ported verbatim (case-insensitive) from loop-runner.sh:
//
//	unable to connect to api|connection refused|connect(ion)? error|
//	ECONNREFUSED|getaddrinfo|network is (down|unreachable)|fetch failed
var networkErrRe = regexp.MustCompile(`(?i)unable to connect to api|connection refused|connect(ion)? error|ECONNREFUSED|getaddrinfo|network is (down|unreachable)|fetch failed`)

// limitRe matches ACCOUNT EXHAUSTION: the session/weekly/model window is spent, and the only fix is to wait for a reset.
//
// The CLI renders all of these from one table, so the label set is knowable rather than guessable:
//
//	BPt = {five_hour:"session limit", seven_day:"weekly limit", seven_day_opus:"Opus limit",
//	       seven_day_sonnet:"Sonnet limit", seven_day_overage_included:"Fable 5 limit",
//	       overage:"usage credit limit"}
//
// displayed as `${label[0].toUpperCase()}${label.slice(1)} reached`.
// The previous pattern caught two of those seven, because it looked for loose substrings like "usage limit" rather than the shape the CLI actually emits.
// The five it missed were treated as ordinary cycles and burned one each until the stall guard parked the loop.
//
// Requiring the full "<label> limit reached" shape is also what makes the rule safe in the other direction.
// The same binary ships "Context limit reached", "Budget limit reached ($N)", "Subagent spawn limit reached (N agents spawned)" and "Concurrent subagent limit reached", none of which mean the account is out, and a `.* limit reached` rule would park a healthy loop on all four.
// The enumeration is the point, not an accident of transcription.
//
// The legacy tail after the modern alternatives is kept on purpose. Those forms ("usage limit exceeded", bare "spend limit", "monthly limit", "organization…limit") are inherited from the bash port and could not be found in the 2.1.220 binary, so they may well be dead. They stay because the two error directions are not symmetric: a missed limit costs a burned cycle every ~20s until the stall guard parks the loop, while an over-eager match costs one wait. TestIsAccountLimit pins them, and the corpus proves they cost nothing there.
// The one that WAS loose enough to misfire — bare "usage limit", which matched both the provider's "not your usage limit" throttle and any ticket whose text mentions a usage limit — is now required to be followed by "exceeded".
var limitRe = regexp.MustCompile(`(?i)\b(?:session|weekly|usage credit|usage|opus|sonnet|fable\s*[0-9]*|[0-9]+[ -]?hour|monthly spend|monthly(?:\s+usage)?|spend|organization)\s+limit reached|limit reached\|[0-9]{9,11}|hit your (?:session|usage|weekly|5[ -]?hour) limit|usage limit exceeded|spend limit|monthly limit|organization.{0,30}limit`)

// transientRe matches PROVIDER-side failure: the service is degraded, the account is fine, the work is fine.
// Without its own category, a provider fault is charged to the cycle budget as if it were ordinary work.
//
// Needing a third arm rather than two is the lesson taken from kimchi (src/llm-gateway-error.ts, Apache-2.0, CAST AI), which keeps auth/quota/usage-limit in a bucket that is deliberately NEITHER retryable NOR infrastructure, because retrying the wrong one "makes a bad API key retry-storm".
// The opposite mistake is as costly: "Server is temporarily limiting requests (not your usage limit)" is the provider's throttle, and reading it as the ACCOUNT's limit waits hours for a fault that clears in seconds.
//
// Every alternative is anchored to an observed phrase, and bare status numbers are deliberately excluded.
// That is kimchi's parseHttpStatusCode() discipline: accept a status only in status context, so a token count or a duration can never be read as a 429.
//
// The mid-response family is enumerated, not pattern-guessed, for the same reason the limit labels are.
// 2.1.220 renders it from ONE ternary — `${IT}: Response stalled mid-stream…` / `${IT}: Server error mid-response…` / `${IT}: Connection closed mid-response…`, all three ending "The response above may be incomplete." — so the set is knowable.
// Matching only the phrasing seen first would leave its two siblings to be read as ordinary output.
var transientRe = regexp.MustCompile(`(?i)overloaded|experiencing high load|temporarily limiting requests|too many requests|rate limit exceeded|rate limited \(|api error:\s*5[0-9]{2}|internal server error|service unavailable|bad gateway|gateway timeout|request timed out|stream ended (?:without|before)|(?:connection closed|server error) mid-response|response stalled mid-stream`)

// IsNetworkError reports whether cycle output looks like a transient connectivity failure.
func IsNetworkError(out string) bool { return networkErrRe.MatchString(out) }

// IsAccountLimit reports whether cycle output looks like an account-exhaustion limit.
func IsAccountLimit(out string) bool { return limitRe.MatchString(out) }

// Classify sorts one cycle's output into the reaction it needs.
// An executor switches on this and ClassifyBench scores it, so the benchmarked classifier and the shipped classifier cannot drift apart.
//
// Order is load-bearing, not stylistic. Cycle output is a whole blob and can mention more than one condition, so ties go to the more consequential reading: exhaustion (wait out a reset, possibly hours) outranks a provider blip (wait seconds).
// Reversing these two would read an exhausted account as a brief provider fault.
//
// Classify never returns ClassFatal today: the corpus carries fatal strings (bad key, expired token, org policy) as a recorded gap, but recognizing them is a behaviour change to be measured, not folded silently into a move. See classify_test.go / the eval Candidate.
func Classify(out string) MsgClass {
	if IsAccountLimit(out) {
		return ClassLimit
	}
	if transientRe.MatchString(out) || IsNetworkError(out) {
		return ClassTransient
	}
	return ClassNormal
}

// IsZeroWork reports whether an envelope did nothing, whatever the cause: only SOME of a refusal, a silent model fallback and a logged-out account set is_error, so keying on the cause would ledger the rest as successes.
// BOTH conditions are load-bearing: a real cycle can finish in one turn, and it costs money when it does.
// No refusal-text pattern: none has been captured byte-exact, and MessageCorpus takes no entry without provenance.
func IsZeroWork(e Envelope) bool { return e.OK && e.Turns <= 1 && e.CostUSD == 0 }

// CorpusEntry is one labelled cycle-output string plus where it came from.
// Src is load-bearing evidence, not a comment: a corpus entry with no provenance is an assumption wearing a test's clothes.
type CorpusEntry struct {
	Msg  string
	Want MsgClass
	Src  string
}

// MessageCorpus is the frozen labelled set. It must not be edited to make a classifier look better; it may only GROW, and only with strings that carry provenance.
//
// Provenance key:
//   - "cli:<name>" — a string constant in the claude CLI 2.1.220 binary, found by `strings`. The rate-limit labels come from the CLI's own table BPt.
//   - "loopctl" — a string an executor itself produces or documents (its own sentinels and summaries). These are the negative controls.
//   - "codex:<name>" — a string constant in the codex CLI 0.147.0 binary, found by `strings`, or captured from a real `codex exec --json` run. The classifier is not claude's alone: loopctl can run cycles on codex too.
func MessageCorpus() []CorpusEntry {
	return []CorpusEntry{
		// --- account exhaustion: every label the CLI can render -------------
		{"Session limit reached", ClassLimit, "cli:BPt.five_hour"},
		{"Weekly limit reached", ClassLimit, "cli:BPt.seven_day"},
		{"Opus limit reached", ClassLimit, "cli:BPt.seven_day_opus"},
		{"Sonnet limit reached", ClassLimit, "cli:BPt.seven_day_sonnet"},
		{"Fable 5 limit reached", ClassLimit, "cli:BPt.seven_day_overage_included"},
		{"Usage credit limit reached", ClassLimit, "cli:BPt.overage"},
		{"Usage limit reached", ClassLimit, "cli:Bcs fallback label"},
		{"Claude AI usage limit reached|1785673140", ClassLimit, "cli: epoch form, resetAtRe"},
		{"5-hour limit reached", ClassLimit, "cli:BPt.five_hour prose form"},

		// --- provider-side transient: NOT the account's fault ---------------
		// The first one is the trap: it contains the literal substring "usage limit" while explicitly saying it is not one.
		{"Server is temporarily limiting requests (not your usage limit)", ClassTransient, "cli:le_"},
		{"Repeated 529 Overloaded errors", ClassTransient, "cli:PYr"},
		{"Opus is experiencing high load, please use /model to switch to Sonnet", ClassTransient, "cli:Qlt"},
		{"Fable is experiencing high load, please use /model to switch to Sonnet", ClassTransient, "cli:Zlt"},
		{"API Error: 500 Internal server error", ClassTransient, "cli:IT + status text"},
		{"API Error: 503 Service Unavailable", ClassTransient, "cli:IT + status text"},
		{"API Error: 529 overloaded_error", ClassTransient, "cli:IT + overloaded_error"},
		{"Request timed out", ClassTransient, "cli:ect"},
		// All three arms of one ternary in 2.1.220 (IT renders as "API Error").
		{"API Error: Connection closed mid-response. The response above may be incomplete.", ClassTransient, "cli:IT + mid-response ternary"},
		{"API Error: Server error mid-response. The response above may be incomplete.", ClassTransient, "cli:IT + mid-response ternary"},
		{"API Error: Response stalled mid-stream. The response above may be incomplete.", ClassTransient, "cli:IT + mid-response ternary"},
		{"upstream overloaded", ClassTransient, "cli: gateway verdict"},
		{"upstream rate limit exceeded", ClassTransient, "cli: gateway verdict"},
		{"Rate limited (429). Polling too frequently.", ClassTransient, "cli: 429 handler"},

		// --- connectivity: also transient, and already handled today --------
		{"Unable to connect to API. Check your internet connection", ClassTransient, "cli: connect handler"},
		{"Unable to connect to API (ECONNREFUSED)", ClassTransient, "cli: connect handler"},
		{"Connection error.", ClassTransient, "cli:OM default message"},
		{"fetch failed", ClassTransient, "cli: transport failure"},

		// --- fatal: a human has to do something -----------------------------
		{"Credit balance too low · Add funds: https://platform.claude.com/settings/billing", ClassFatal, "cli: blocked classifier"},
		{"Invalid API key · Please run /login", ClassFatal, "cli: blocked classifier"},
		{"OAuth token expired", ClassFatal, "cli: blocked classifier"},
		{"Your organization has disabled Claude subscription access for Claude Code", ClassFatal, "cli:ce_"},
		{"401 Unauthorized", ClassFatal, "cli: blocked classifier"},

		// --- codex: account exhaustion, in that CLI's own words ------------- codex renders exhaustion as prose rather than as claude's "<label> limit reached" table, and the rule already covers it through its `hit your usage limit` arm — these entries are what keeps that true.
		{"You've hit your usage limit.", ClassLimit, "codex:usage_limit_reached"},
		{"You've hit your usage limit for ", ClassLimit, "codex:usage_limit_reached prefix form"},
		{"You've hit your usage limit. Upgrade to Plus to continue using Codex (https://chatgpt.com/explore/plus),", ClassLimit, "codex:usage_limit_reached plus upsell"},
		{"You've hit your usage limit. Visit https://chatgpt.com/codex/settings/usage to purchase more credits", ClassLimit, "codex:usage_limit_reached credits"},
		{"You've hit your usage limit. To get more access now, send a request to your admin", ClassLimit, "codex:usage_limit_reached admin"},

		// --- codex: fatal, and a recorded gap like claude's ------------------
		// Classify never returns ClassFatal, so these score as non-actionable misses.
		// Any future fatal rule has to be measured against what codex actually prints.
		{"unexpected status 401 Unauthorized: Missing bearer or basic authentication in header, url: https://api.openai.com/v1/responses", ClassFatal, "codex: captured turn.failed, logged-out home"},
		{"The 'gpt-5.1-codex' model is not supported when using Codex with a ChatGPT account.", ClassFatal, "codex: captured 400 on an unavailable model"},
		{`Error finding codex home: CODEX_HOME points to "/nonexistent-codex-home", but that path does not exist`, ClassFatal, "codex: captured startup failure"},

		// --- near misses: the CLI's OTHER "... limit reached" messages -------
		// These are the reason the limit rule enumerates its labels instead of matching `.* limit reached`.
		// Every one of them is an in-cycle condition that the loop should walk straight past; reading any of them as account exhaustion would park a perfectly healthy loop for half an hour.
		{"Context limit reached", ClassNormal, "cli: context overflow notice"},
		{"Budget limit reached ($2.00); stopping background agents.", ClassNormal, "cli: --max-budget-usd halt"},
		{"Subagent spawn limit reached (5 agents spawned)", ClassNormal, "cli:subagent_count_cap"},
		{"Concurrent subagent limit reached.", ClassNormal, "cli:subagent_concurrency_cap"},

		// --- negative controls: ordinary output must trip nothing ------------
		{"shipped T07 green", ClassNormal, "loopctl: sim summary"},
		{"refined backlog", ClassNormal, "loopctl: producer summary"},
		{"backlog empty", ClassNormal, "loopctl: stop sentinel"},
		{"gate red on T08 (attempt 1): tests failing", ClassNormal, "loopctl: red cycle, safe-mode's input"},
		{"built rev-04, rev-05, rev-06 — reviewer repairs landed", ClassNormal, "loopctl: grouped ship"},
		// The historic false-positive guard: a summary that TALKS about a limit is not a limit. A loop whose ticket is "handle usage limits" would otherwise classify its own success as exhaustion.
		{"shipped T03: handle the usage limit message in the runner", ClassNormal, "loopctl: ticket about limits"},
		{"pause: waiting on a human to rotate the deploy key", ClassNormal, "loopctl: agent-initiated pause"},
		// A bare status-looking number in ordinary prose must not fabricate a provider error.
		{"shipped T05: raise the retry cap from 429 to 529 ms", ClassNormal, "loopctl: bare-number trap"},
		// Agent prose that QUOTES an error is not that error happening.
		{"shipped T09: surface 'Invalid API key' more clearly in the log", ClassNormal, "loopctl: quoted-error trap"},
	}
}

// ClassifyResult is the comparable outcome of one corpus run.
type ClassifyResult struct {
	Total    int            `json:"total"`
	Correct  int            `json:"correct"`
	FalsePos map[string]int `json:"false_pos"` // class -> got it, should not have
	FalseNeg map[string]int `json:"false_neg"` // class -> should have got it, did not
	Misses   []string       `json:"misses"`    // one human-readable line per wrong answer
	// Actionable counts only the misses in classes an executor acts on.
	// ClassFatal is measured but Classify deliberately never returns it, so its misses are a recorded gap rather than a regression; folding them into the pass/fail signal would make the bench cry wolf forever.
	Actionable int `json:"actionable_misses"`
}

// ClassifyBench runs the LIVE classifier over the corpus. It calls the same function an executor calls, so a number here cannot drift from production behaviour without a test noticing.
func ClassifyBench() ClassifyResult {
	res := ClassifyResult{
		FalsePos: map[string]int{},
		FalseNeg: map[string]int{},
	}
	for _, e := range MessageCorpus() {
		res.Total++
		got := Classify(e.Msg)
		if got == e.Want {
			res.Correct++
			continue
		}
		res.FalseNeg[e.Want.String()]++
		res.FalsePos[got.String()]++
		if actedOn(e.Want) || actedOn(got) {
			res.Actionable++
		}
		res.Misses = append(res.Misses, fmt.Sprintf("want %-9s got %-9s [%s] %q", e.Want, got, e.Src, e.Msg))
	}
	sort.Strings(res.Misses)
	return res
}

// actedOn reports whether an executor changes behaviour for a class.
// Getting one of these wrong costs cycles or stalls the loop; getting ClassFatal wrong currently costs nothing beyond a slower path to the same pause.
func actedOn(c MsgClass) bool { return c == ClassLimit || c == ClassTransient }

// resetsRe extracts the reset hour from a limit message, e.g. "… resets 5am".
// Case-insensitive; captures the 1-2 digit hour and the am/pm marker separately.
var resetsRe = regexp.MustCompile(`(?i)resets\s+([0-9]{1,2})(?::([0-9]{2}))?\s*(am|pm)`)

// resetAtRe extracts an ABSOLUTE unix reset instant from the modern CLI message, which reports the limit as "Claude AI usage limit reached|1785673140" rather than "resets 5am".
// Without this the message still matches limitRe but carries no parseable hour, so ResetWait fell back to a blind 1800s, whenever the window actually reopens.
// 9-11 digits keeps it to plausible epoch seconds and will not grab a token count or a cost.
var resetAtRe = regexp.MustCompile(`(?i)limit reached\|([0-9]{9,11})`)

// ResetWait is the PURE port of the bash reset_wait: given cycle output and a reference time `now`, return how long to sleep until the parsed reset hour.
//
// It prefers an absolute epoch ("… limit reached|<unix>"); else finds the FIRST "resets <H>(am|pm)" (case-insensitive), converts <H> to a 24h hour (12am -> 0, 12pm -> 12, else +12 for pm), and computes the next occurrence of that wall-clock hour (or tomorrow if already at/past `now`), plus a 60s cushion. The result is clamped to [60s, 21600s] (6h). Anything unparseable falls back to 1800s (30m). now is injected so this is unit-testable with a fixed clock.
func ResetWait(out string, now time.Time) time.Duration {
	const (
		fallback = 1800 * time.Second
		minWait  = 60 * time.Second
		maxWait  = 21600 * time.Second
		cushion  = 60 * time.Second
	)

	// An absolute epoch beats an hour-of-day: it needs no today/tomorrow guess and survives the window reopening on a boundary the wall clock cannot express.
	if a := resetAtRe.FindStringSubmatch(out); a != nil {
		if secs, err := strconv.ParseInt(a[1], 10, 64); err == nil {
			w := time.Unix(secs, 0).Sub(now) + cushion
			if w < minWait {
				w = minWait
			}
			if w > maxWait {
				w = maxWait
			}
			return w
		}
	}

	m := resetsRe.FindStringSubmatch(out)
	if m == nil {
		return fallback
	}
	h, err := strconv.Atoi(m[1])
	if err != nil {
		return fallback
	}
	min := 0
	if m[2] != "" {
		if v, err := strconv.Atoi(m[2]); err == nil {
			min = v
		}
	}
	ampm := strings.ToLower(m[3])
	switch {
	case ampm == "pm" && h != 12:
		h += 12
	case ampm == "am" && h == 12:
		h = 0
	}
	if h < 0 || h > 23 {
		return fallback
	}

	target := time.Date(now.Year(), now.Month(), now.Day(), h, min, 0, 0, now.Location())
	// roll to tomorrow if that hour is already at/past now.
	if !target.After(now) {
		target = target.Add(24 * time.Hour)
	}
	w := target.Sub(now) + cushion

	if w < minWait {
		w = minWait
	}
	if w > maxWait {
		w = maxWait
	}
	return w
}
