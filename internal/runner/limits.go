package runner

import (
	"regexp"
	"strings"
	"time"
)

// Limit RECOGNITION (is this account exhaustion? how long until it resets?) moved to the router library — see classify.go for the forwards (isAccountLimit, resetWait) and router/classify.go for the implementation.
// What stays here is loop PROTOCOL and EXECUTION: the sleep-deadline math, and the sentinels the agent uses to talk to its own runner (gate-red, stop, pause) — loopctl's contract with its agent, not the CLI's output.

// resetDeadline is the wall-clock instant a limit wait ends. The monotonic reading is stripped DELIBERATELY: `Round(0)` drops it, and `Sub` falls back to the wall clock when only one operand carries one.
//
// macOS freezes the monotonic clock while the machine sleeps, so a deadline that kept its reading turned a 6h wait into 6h of awake time.
func resetDeadline(now time.Time, total time.Duration) time.Time { return now.Add(total).Round(0) }

// gateRedRe matches a cycle that reported a FAILED gate — the green-only gate came back red (build/tests/vet failing). Safe mode keys off this: instead of retrying the blocked ticket at full power, the runner arms one cheap diagnostic cycle to decompose it. Case-insensitive, matched against the whole cycle output like the network/limit probes.
var gateRedRe = regexp.MustCompile(`(?i)gate red|red gate|gate:\s*red|tests? failing|tests? fail\b`)

// isGateRed reports whether the cycle output signals a failed gate (a red cycle).
func isGateRed(out string) bool { return gateRedRe.MatchString(out) }

// normalizeSentinel is the PURE port of the bash stop-sentinel normalization: take a line, lowercase it, and strip all whitespace plus the punctuation set the bash strips (`. , " ' backtick * _ -`). The run loop feeds it the LAST non-empty line of the cycle output and stops only when the result equals "backlogempty".
//
// This guards the historic false-positive: a line like `no "backlog empty"` normalizes to `nobacklogempty`, which is NOT "backlogempty", so the loop keeps going — only a line that IS the sentinel (bar punctuation/space) stops it.
func normalizeSentinel(line string) string {
	var b strings.Builder
	b.Grow(len(line))
	for _, r := range strings.ToLower(line) {
		switch r {
		case ' ', '\t', '\n', '\r', '\v', '\f',
			'.', ',', '"', '\'', '`', '*', '_', '-':
			// stripped (bash: tr -d '[:space:].,"'"'"'`*_-')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isStopSentinel reports whether the full cycle output ends in the stop sentinel: its LAST non-empty line, normalized, equals "backlogempty".
func isStopSentinel(out string) bool {
	return normalizeSentinel(lastNonEmptyLine(out)) == "backlogempty"
}

// pauseReason reports whether the agent asked the loop to PAUSE and returns the reason it gave. The agent signals this by ending its output with a line beginning `pause:` (case-insensitive, leading whitespace tolerated) when it hits a blocker that will keep the loop from finishing (a human-required action, an unrecoverable error). The runner then SIGSTOPs itself so no tokens burn until a human fixes it and runs `loopctl <name> resume`.
//
// The `pause:` prefix (vs the exact-match stop sentinel) is deliberate: the agent must attach a reason, and a bare summary line ("refined backlog", a ticket id) never starts with it, so the false-positive risk that dogged the stop sentinel does not apply.
func pauseReason(out string) (reason string, ok bool) {
	line := strings.TrimSpace(lastNonEmptyLine(out))
	if len(line) >= 6 && strings.EqualFold(line[:6], "pause:") {
		return strings.TrimSpace(line[6:]), true
	}
	return "", false
}

// lastLine returns the final line of out (the bash `tail -n 1`), trailing newline dropped. Empty output yields "".
func lastLine(out string) string {
	s := strings.TrimSuffix(out, "\n")
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// lastNonEmptyLine returns the last line of out that is not blank/whitespace-only (the bash `grep -v '^[[:space:]]*$' | tail -n1`).
func lastNonEmptyLine(out string) string {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i]
		}
	}
	return ""
}
