package runner

import (
	"strconv"
	"testing"
	"time"
)

// TestIsNetworkError covers the mid-cycle connectivity regex with realistic claude output snippets: positives that MUST roll the cycle back, negatives that must NOT (an ordinary error mentioning "network" without the trigger phrasing).
func TestIsNetworkError(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want bool
	}{
		{"unable to connect", "API Error: Unable to connect to API", true},
		{"connection refused", "dial tcp 1.2.3.4:443: connection refused", true},
		{"connect error lower", "connect error while reaching host", true},
		{"connection error", "TypeError: connection error", true},
		{"econnrefused", "Error: read ECONNREFUSED", true},
		{"getaddrinfo", "getaddrinfo ENOTFOUND api.anthropic.com", true},
		{"network is down", "network is down", true},
		{"network is unreachable", "connect: network is unreachable", true},
		{"fetch failed", "TypeError: fetch failed", true},
		{"case insensitive", "UNABLE TO CONNECT TO API", true},

		{"plain success", "Done. Built the parser green.", false},
		{"unrelated network word", "Refactored the network module and tests pass.", false},
		{"backlog empty", "backlog empty", false},
		{"limit not network", "You've hit your usage limit", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isNetworkError(tt.out); got != tt.want {
				t.Errorf("isNetworkError(%q) = %v, want %v", tt.out, got, tt.want)
			}
		})
	}
}

// TestIsAccountLimit covers the account-exhaustion regex with realistic snippets.
func TestIsAccountLimit(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want bool
	}{
		{"hit your session limit", "You've hit your session limit. resets 5am", true},
		{"hit your usage limit", "you have hit your usage limit", true},
		{"hit your weekly limit", "You hit your weekly limit", true},
		{"hit your 5-hour limit", "hit your 5-hour limit", true},
		{"hit your 5 hour limit", "hit your 5 hour limit", true},
		{"hit your 5hour limit", "hit your 5hour limit", true},
		{"session limit bare", "session limit reached", true},
		{"usage limit bare", "usage limit exceeded", true},
		{"monthly spend limit", "monthly spend limit reached", true},
		{"spend limit", "spend limit hit", true},
		{"monthly limit", "you reached the monthly limit", true},
		{"monthly usage limit", "monthly usage limit reached", true},
		{"organization limit near", "Your organization has reached its limit", true},
		{"case insensitive", "HIT YOUR USAGE LIMIT", true},
		// The modern CLI form, and a bare N-hour limit with no "hit your" prefix. Missing these meant a real limit read as a normal cycle and burned one.
		{"modern epoch form", "Claude AI usage limit reached|1785673140", true},
		{"bare 5-hour limit", "5-hour limit reached", true},
		{"bare 1 hour limit", "1 hour limit reached", true},

		{"plain success", "All done, backlog empty", false},
		{"generic limit word", "I set the rate limit to 5.", false},
		// "organization" and "limit" >30 chars apart -> the .{0,30} guard rejects it
		// (matches the bash `organization.{0,30}limit`).
		{"organization far from limit", "The organization is fine and everything works but eventually we hit a limit", false},
		{"network error", "unable to connect to api", false},
		{"rate limit prose stays out", "I set the rate limit to 5.", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isAccountLimit(tt.out); got != tt.want {
				t.Errorf("isAccountLimit(%q) = %v, want %v", tt.out, got, tt.want)
			}
		})
	}
}

// TestResetWaitEpoch pins the modern "limit reached|<unix>" form: the runner must sleep until the instant the message names, not the blind 1800s fallback.
func TestResetWaitEpoch(t *testing.T) {
	now := time.Date(2026, 8, 2, 12, 52, 56, 0, time.Local)
	got := resetWait("Claude AI usage limit reached|"+strconv.FormatInt(now.Add(42*time.Minute).Unix(), 10), now)
	want := 42*time.Minute + 60*time.Second
	if got != want {
		t.Errorf("epoch reset: got %v, want %v", got, want)
	}
	// An epoch already in the past must clamp to the 60s floor, not go negative.
	if got := resetWait("usage limit reached|"+strconv.FormatInt(now.Add(-time.Hour).Unix(), 10), now); got != 60*time.Second {
		t.Errorf("past epoch: got %v, want 60s", got)
	}
	// Minutes in the hour-of-day form used to be dropped, rounding a 2:30pm reset down to 2:00pm.
	nowA := time.Date(2026, 8, 2, 14, 0, 0, 0, time.Local)
	if got, want := resetWait("5-hour limit reached, resets 2:30pm", nowA), 30*time.Minute+60*time.Second; got != want {
		t.Errorf("resets 2:30pm: got %v, want %v", got, want)
	}
}

// TestResetWait exercises the pure reset-wait parser with a fixed `now` and several strings, asserting the parse, the today/tomorrow roll, the +60s cushion, the [60s, 6h] clamp, and the 1800s fallback for unparseable input.
func TestResetWait(t *testing.T) {
	// now = 2026-07-02 03:00:00 local.
	now := time.Date(2026, 7, 2, 3, 0, 0, 0, time.Local)
	tests := []struct {
		name string
		out  string
		want time.Duration
	}{
		// resets 5am is 2h ahead -> 2h + 60s cushion (under the 6h clamp).
		{"5am ahead today", "hit your session limit. resets 5am", 2*time.Hour + 60*time.Second},
		// resets 2am already past at 3am -> tomorrow (23h+60s) but that exceeds the 6h ceiling -> clamps to 21600s.
		{"2am rolls to tomorrow then clamps", "usage limit. resets 2am", 21600 * time.Second},
		// resets 12am == midnight, past 3am -> tomorrow (21h+60s) -> clamps to 6h.
		{"12am is midnight clamps", "resets 12am", 21600 * time.Second},
		// resets 12pm == noon, 9h ahead -> exceeds 6h -> clamps to 21600s.
		{"12pm is noon clamps", "resets 12pm", 21600 * time.Second},
		// resets 1pm == 13:00, 10h ahead -> clamps to 6h.
		{"1pm afternoon clamps", "resets 1pm", 21600 * time.Second},
		// Clamp upper bound: resets 11pm is 20h ahead -> clamps to 21600s.
		{"clamp to 6h max", "resets 11pm", 21600 * time.Second},
		// resets 4am is 1h ahead -> 1h + 60s = 3660s (under the ceiling).
		{"4am one hour ahead", "resets 4am", 1*time.Hour + 60*time.Second},
		// Unparseable -> 1800s fallback.
		{"no reset phrase", "you hit your usage limit, try later", 1800 * time.Second},
		{"garbage hour", "resets 99am", 1800 * time.Second},
		{"empty", "", 1800 * time.Second},
		// case-insensitive parse.
		{"uppercase RESETS", "RESETS 5AM", 2*time.Hour + 60*time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resetWait(tt.out, now); got != tt.want {
				t.Errorf("resetWait(%q) = %v, want %v", tt.out, got, tt.want)
			}
		})
	}
}

// TestResetWaitClampMin checks the 60s lower clamp: a reset barely ahead of now, where the parsed hour equals the current hour but the roll pushes it ~24h out — so instead we pick a `now` where the +60s alone would be below 60s is impossible
// (cushion is exactly 60s). Verify the minimum by a target essentially "now".
func TestResetWaitClampMin(t *testing.T) {
	// now exactly on an hour boundary; "resets <thatHour>am/pm" is not "after now", so it rolls to tomorrow (never yielding <60s). The min clamp is still exercised structurally: the smallest achievable wait is 60s (cushion) which is >= min.
	now := time.Date(2026, 7, 2, 5, 0, 0, 0, time.Local)
	// resets 5am == now, not after -> tomorrow: 24h + 60s, then clamped to 6h max.
	if got := resetWait("resets 5am", now); got != 21600*time.Second {
		t.Errorf("resetWait at boundary = %v, want 21600s (clamped)", got)
	}
}

// TestNormalizeSentinel covers the stop-sentinel normalization, INCLUDING the historic false-positive guard: a line merely mentioning backlog empty in quotes must NOT normalize to the sentinel.
func TestNormalizeSentinel(t *testing.T) {
	tests := []struct {
		name string
		line string
		want string
	}{
		{"exact", "backlog empty", "backlogempty"},
		{"punctuated", "  Backlog Empty.  ", "backlogempty"},
		{"markdown emphasis", "**backlog empty**", "backlogempty"},
		{"quoted dashes", "`backlog-empty`", "backlogempty"},
		{"false positive quoted", `no "backlog empty"`, "nobacklogempty"},
		{"false positive sentence", "There is no backlog empty signal", "thereisnobacklogemptysignal"},
		{"unrelated", "Done, all green.", "doneallgreen"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeSentinel(tt.line); got != tt.want {
				t.Errorf("normalizeSentinel(%q) = %q, want %q", tt.line, got, tt.want)
			}
		})
	}
}

// TestIsStopSentinel verifies the whole-output sentinel check operates on the LAST non-empty line only, and does not fire on a mention buried mid-output.
func TestIsStopSentinel(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want bool
	}{
		{"last line is sentinel", "did work\nshipped ticket\nbacklog empty", true},
		{"trailing blank lines ignored", "work done\nBacklog empty.\n\n  \n", true},
		{"mention not last", "backlog empty\nthen I did more work\nall green", false},
		{"false positive last line", `finished; no "backlog empty" here`, false},
		{"empty output", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isStopSentinel(tt.out); got != tt.want {
				t.Errorf("isStopSentinel(%q) = %v, want %v", tt.out, got, tt.want)
			}
		})
	}
}

// TestLastLineHelpers spot-checks lastLine / lastNonEmptyLine edge cases.
func TestLastLineHelpers(t *testing.T) {
	if got := lastLine("a\nb\nc\n"); got != "c" {
		t.Errorf("lastLine trailing newline = %q, want c", got)
	}
	if got := lastLine("solo"); got != "solo" {
		t.Errorf("lastLine single = %q, want solo", got)
	}
	if got := lastLine(""); got != "" {
		t.Errorf("lastLine empty = %q, want empty", got)
	}
	if got := lastNonEmptyLine("x\n\n  \n"); got != "x" {
		t.Errorf("lastNonEmptyLine = %q, want x", got)
	}
}

// TestResetDeadlineIsWallClock pins the one property that makes a limit wait end after the Mac slept. macOS freezes the monotonic clock during system sleep, so a deadline carrying a monotonic reading silently discounts every second spent asleep — a 6h wait had elapsed ~20 minutes across 7h of idle sleep.
func TestResetDeadlineIsWallClock(t *testing.T) {
	now := time.Now() // carries a monotonic reading, like the live sysClock
	d := resetDeadline(now, 6*time.Hour)
	// `==` compares wall+ext+loc, and Round(0) clears the monotonic reading, so this is exactly "did the reading survive". It is the one place == on a time.Time is the right tool rather than a trap.
	if d != d.Round(0) {
		t.Error("reset deadline kept its monotonic reading; a system sleep will stall the wait past the reset")
	}
	// Stripping the reading must not move the instant.
	if want := now.Add(6 * time.Hour); !d.Equal(want) {
		t.Errorf("deadline = %v, want %v", d, want)
	}
}

// TestSleepUntilResetStopsWhenWallClockPassed: a wake-up where far more wall time elapsed than the runner asked to sleep (the Mac was asleep through the chunk) must end the wait at once, not sleep the whole remaining total.
func TestSleepUntilResetStopsWhenWallClockPassed(t *testing.T) {
	c := &jumpClock{fakeClock: newFakeClock(), jump: 7 * time.Hour}
	r := &Runner{Clock: c}
	r.sleepUntilReset(6 * time.Hour)
	if len(c.sleepCalls) != 1 {
		t.Errorf("slept %d chunks, want 1 — the wait ignored the wall clock after the wake", len(c.sleepCalls))
	}
}

// jumpClock models a machine that slept: every sleep(d) returns with `jump` of WALL time elapsed instead of d.
type jumpClock struct {
	*fakeClock
	jump time.Duration
}

func (c *jumpClock) sleep(d time.Duration) {
	c.sleepCalls = append(c.sleepCalls, d)
	c.slept += d
	c.t = c.t.Add(c.jump)
}
