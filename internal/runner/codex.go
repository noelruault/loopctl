package runner

// The codex provider: everything that differs between `claude -p` and `codex exec`, in one file.
// Delete this file plus the codex block in New and the provider is gone.
//
// The contract below was read off codex-cli 0.147.0 on 2026-08-12, not assumed. `codex exec --json` streams JSONL EVENTS rather than printing one result envelope, so the fold in codexEnvelope is what lets the rest of the run loop keep working on a router.Envelope:
//
//	{"type":"thread.started","thread_id":"019ff5a8-…"}
//	{"type":"turn.started"}
//	{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Running requested command."}}
//	{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc 'echo hello'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
//	{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc 'echo hello'","aggregated_output":"hello\n","exit_code":0,"status":"completed"}}
//	{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"DONE_OK"}}
//	{"type":"turn.completed","usage":{"input_tokens":36265,"cached_input_tokens":24064,"cache_write_input_tokens":0,"output_tokens":120,"reasoning_output_tokens":0}}

import (
	"bufio"
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/router"
)

// codexExecutor runs one cycle as `codex exec --json`. target becomes `-C`, which is codex's workspace root and the directory whose AGENTS.md it reads — the prompt's own `cd` moves the agent's shell, not the process.
type codexExecutor struct {
	timeoutBin string
	codex      string
	target     string
}

func newCodexExecutor(target string) *codexExecutor {
	e := &codexExecutor{timeoutBin: lookTimeout(), target: target}
	if p, err := exec.LookPath("codex"); err == nil {
		e.codex = p
	}
	return e
}

func (e *codexExecutor) runCycle(env []string, spec cycleSpec) (string, error) {
	bin := e.codex
	if bin == "" {
		bin = "codex"
	}
	return runUnderTimeout(e.timeoutBin, bin, codexArgs(e.target, spec), env, spec.Timeout)
}

// codexArgs builds one cycle's argv. spec.BudgetUSD is dropped: codex has no per-cycle dollar cap, so CYCLE_BUDGET_USD is inert for this provider.
func codexArgs(target string, spec cycleSpec) []string {
	// --dangerously-bypass-approvals-and-sandbox is codex's --dangerously-skip-permissions: without it an unattended cycle blocks on the first approval prompt.
	args := []string{"exec", "--json", "--dangerously-bypass-approvals-and-sandbox"}
	if target != "" {
		args = append(args, "-C", target)
	}
	if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}
	if spec.Effort != "" {
		// codex has no --effort flag; the same knob is a config override whose value is parsed as TOML, so it is quoted to stay a string.
		args = append(args, "-c", `model_reasoning_effort="`+spec.Effort+`"`)
	}
	return append(args, codexPrompt(spec))
}

// codexPrompt folds the persona and the safe-mode directive into the prompt text, because codex has no --append-system-prompt. Order matches claude's: system-ish text first, the cycle prompt last.
func codexPrompt(spec cycleSpec) string {
	var b strings.Builder
	if spec.Persona != "" {
		b.WriteString(spec.Persona)
		b.WriteString("\n\n")
	}
	if spec.Diagnostic {
		b.WriteString(diagnosticDirective)
		b.WriteString("\n\n")
	}
	b.WriteString(spec.Prompt)
	return b.String()
}

// codexEvent is the narrow view of one JSONL event: the fields observed in a real run, nothing inferred.
type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
	Item     struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Message string `json:"message"`
	} `json:"item"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
	Usage struct {
		InputTokens       int `json:"input_tokens"`
		CachedInputTokens int `json:"cached_input_tokens"`
		OutputTokens      int `json:"output_tokens"`
	} `json:"usage"`
}

// codexEnvelope folds a `codex exec --json` event stream into a router.Envelope, keeping ParseEnvelope's raw-text fallback for output with no turn end (a startup error, a killed run).
// CostUSD stays 0: a price table would put a fabricated number in the ledger the budget guard enforces.
func codexEnvelope(out string) router.Envelope {
	ev := router.Envelope{}
	var lastMessage string
	var problems []string
	sawTurnEnd := false

	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 256*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		// codex writes plain-text notices ("Reading additional input from stdin…") and tracing lines onto the same stream.
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var e codexEvent
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		switch e.Type {
		case "thread.started":
			ev.SessionID = e.ThreadID
		case "item.completed":
			// Items, not API turns: codex reports ONE turn per exec run, which would make every cycle look like a one-turn no-op to the zero-work guard.
			ev.Turns++
			switch e.Item.Type {
			case "agent_message":
				lastMessage = e.Item.Text
			case "error":
				problems = append(problems, e.Item.Message)
			}
		case "error":
			problems = append(problems, e.Message)
		case "turn.completed":
			sawTurnEnd = true
			// cached_input_tokens is a SUBSET of input_tokens — verified 2026-08-12 against the CLI's own "tokens used" (18064 − 6912 + 7 output = the 11,159 it printed).
			ev.InTok = max(0, e.Usage.InputTokens-e.Usage.CachedInputTokens)
			ev.CacheTok = e.Usage.CachedInputTokens
			ev.OutTok = e.Usage.OutputTokens
		case "turn.failed":
			sawTurnEnd = true
			ev.IsError = true
			problems = append(problems, e.Error.Message)
		}
	}
	// A torn scan (one event past the buffer) leaves a half-read stream, which is worth less than the raw text: fall back rather than ledger a cycle from the part that fit.
	if !sawTurnEnd || sc.Err() != nil {
		return router.Envelope{Result: out}
	}
	ev.OK = true
	if ev.IsError {
		// Every error line, not just the last: a usage limit or a 5xx can be reported by an `error` event while turn.failed carries only the generic tail, and the classifier has to see the whole thing to react to the right one.
		ev.Result = strings.Join(problems, "\n")
	} else {
		// The LAST agent_message is what the sentinel, the pause protocol and the ledger summary are all read from.
		ev.Result = lastMessage
	}
	return ev
}

// codexTryAgainRe reads the reset instant out of codex's exhaustion prose ("… or try again at Sep 7th, 2026 3:21 PM.").
// It is the only place codex states it when the rollout carries no rate_limits window (observed: primary and secondary both null on a zero-credit account).
var codexTryAgainRe = regexp.MustCompile(`try again at ([A-Z][a-z]{2}) (\d{1,2})(?:st|nd|rd|th)?, (\d{4}) (\d{1,2}:\d{2} [AP]M)`)

// codexTryAgainAt parses that instant in loc, because codex renders the time in the user's zone without naming it.
func codexTryAgainAt(out string, loc *time.Location) (time.Time, bool) {
	m := codexTryAgainRe.FindStringSubmatch(out)
	if m == nil {
		return time.Time{}, false
	}
	at, err := time.ParseInLocation("Jan 2 2006 3:04 PM", m[1]+" "+m[2]+" "+m[3]+" "+m[4], loc)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

// codexResetWait answers "how long until this account can work again" from the rollout's own resets_at, or failing that from the "try again at" date in the message, because router.ResetWait knows neither and would fall back to a blind 30 minutes against a window that can be days out.
// The 6h ceiling is router's, kept on purpose: the loop re-probes rather than committing to one long sleep, so a window that reopens early (a top-up, a plan change) is noticed.
func codexResetWait(cfg loop.Config) func(string, time.Time) time.Duration {
	return func(out string, now time.Time) time.Duration {
		at, ok := loop.CodexResetAt(cfg)
		if !ok || !at.After(now) {
			at, ok = codexTryAgainAt(out, now.Location())
		}
		if !ok || !at.After(now) {
			return router.ResetWait(out, now)
		}
		w := at.Sub(now) + time.Minute
		if w > 6*time.Hour {
			w = 6 * time.Hour
		}
		return w
	}
}

// codexZeroWork is router.IsZeroWork for a provider that reports no cost. Output tokens replace the $0 test: a cycle that generated nothing did nothing, and unlike cost that stays true on a plan login.
func codexZeroWork(e router.Envelope) bool { return e.OK && e.Turns <= 1 && e.OutTok == 0 }
