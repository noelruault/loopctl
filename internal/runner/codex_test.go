package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/router"
)

// Every stream below is output captured from codex-cli 0.147.0, with only the ids replaced. Same discipline as router's MessageCorpus: a fixture with no provenance is an assumption wearing a test's clothes, and the fold is only worth anything if it is folding what the CLI really emits.

// codexRealRun: an `echo hello` + "reply DONE_OK" run, exit 0. The leading plain-text line is codex's own, on the same stream as the JSONL.
const codexRealRun = `Reading additional input from stdin...
{"type":"thread.started","thread_id":"thread-ok"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Running requested command."}}
{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc 'echo hello'","aggregated_output":"","exit_code":null,"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc 'echo hello'","aggregated_output":"hello\n","exit_code":0,"status":"completed"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"DONE_OK"}}
{"type":"turn.completed","usage":{"input_tokens":36265,"cached_input_tokens":24064,"cache_write_input_tokens":0,"output_tokens":120,"reasoning_output_tokens":0}}
`

// codexTurnFailed: the same command against a CODEX_HOME with no login. Trimmed to one reconnect line; the ERROR lines are codex's tracing, unparseable on purpose.
const codexTurnFailed = `{"type":"thread.started","thread_id":"thread-failed"}
{"type":"turn.started"}
2026-08-12T11:02:17.569426Z ERROR codex_api::endpoint::responses_websocket: failed to connect to websocket: HTTP error: 401 Unauthorized, url: wss://api.openai.com/v1/responses
{"type":"error","message":"Reconnecting... 2/5 (unexpected status 401 Unauthorized: Missing bearer or basic authentication in header, url: wss://api.openai.com/v1/responses, cf-ray: a29efcaf7895cc39-MAD)"}
{"type":"item.completed","item":{"id":"item_0","type":"error","message":"Falling back from WebSockets to HTTPS transport. unexpected status 401 Unauthorized: Missing bearer or basic authentication in header, url: wss://api.openai.com/v1/responses, cf-ray: a29efcf2affff3fc-MAD"}}
{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized: Missing bearer or basic authentication in header, url: https://api.openai.com/v1/responses, cf-ray: a29efd664971ad4e-MAD, request id: req_example"}}
`

// codexStartupError: `CODEX_HOME=/nonexistent-codex-home codex exec --json …`, exit 1. No JSON at all — the case ParseEnvelope's raw-text fallback exists for.
const codexStartupError = `WARNING: proceeding, even though we could not create PATH aliases: CODEX_HOME points to "/nonexistent-codex-home", but that path does not exist
Error finding codex home: CODEX_HOME points to "/nonexistent-codex-home", but that path does not exist
`

func TestCodexEnvelopeRealRun(t *testing.T) {
	ev := codexEnvelope(codexRealRun)
	if !ev.OK || ev.IsError {
		t.Fatalf("OK=%v IsError=%v, want true/false", ev.OK, ev.IsError)
	}
	if ev.Result != "DONE_OK" {
		t.Errorf("Result = %q, want the LAST agent_message %q", ev.Result, "DONE_OK")
	}
	if ev.Turns != 3 {
		t.Errorf("Turns = %d, want 3 completed items (item.started must not count)", ev.Turns)
	}
	// input_tokens is the total and cached_input_tokens a subset of it, so the non-cached input is the difference.
	if ev.InTok != 12201 || ev.CacheTok != 24064 || ev.OutTok != 120 {
		t.Errorf("tokens in/cache/out = %d/%d/%d, want 12201/24064/120", ev.InTok, ev.CacheTok, ev.OutTok)
	}
	if ev.CostUSD != 0 {
		t.Errorf("CostUSD = %v, want 0 — codex reports no dollar cost and one must never be invented", ev.CostUSD)
	}
	if ev.SessionID != "thread-ok" {
		t.Errorf("SessionID = %q, want the thread_id", ev.SessionID)
	}
}

func TestCodexEnvelopeTurnFailed(t *testing.T) {
	ev := codexEnvelope(codexTurnFailed)
	if !ev.OK || !ev.IsError {
		t.Fatalf("OK=%v IsError=%v, want true/true — a failed turn is a decoded envelope, not raw output", ev.OK, ev.IsError)
	}
	// Every error line is kept: a limit or a 5xx can arrive on an `error` event while turn.failed carries only the generic tail, and the classifier reacts to the wrong one if it never sees the first.
	for _, want := range []string{"Reconnecting... 2/5", "Falling back from WebSockets", "request id: req_example"} {
		if !strings.Contains(ev.Result, want) {
			t.Errorf("Result missing %q:\n%s", want, ev.Result)
		}
	}
	if got := lastNonEmptyLine(ev.Result); !strings.HasPrefix(got, "unexpected status 401") {
		t.Errorf("last line = %q, want the turn.failed message (what the runner logs as the detail)", got)
	}
}

func TestCodexEnvelopeStartupErrorFallsBackToRaw(t *testing.T) {
	ev := codexEnvelope(codexStartupError)
	if ev.OK {
		t.Fatalf("OK = true for output with no turn end; the raw-text fallback is what lets the stall guard see the repeated failure")
	}
	if ev.Result != codexStartupError {
		t.Errorf("Result = %q, want the raw output verbatim", ev.Result)
	}
}

// The stop sentinel has to survive the fold, or a codex loop can never finish: the runner only stops when the LAST non-empty line of ev.Result is the sentinel.
func TestCodexEnvelopeCarriesStopSentinel(t *testing.T) {
	stream := `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"nothing left to build\nbacklog empty"}}
{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":10,"output_tokens":5,"reasoning_output_tokens":0}}`
	ev := codexEnvelope(stream)
	if !isStopSentinel(ev.Result) {
		t.Errorf("isStopSentinel(%q) = false", ev.Result)
	}
}

// codex's own exhaustion wording lives in router's MessageCorpus (provenance "codex:…") as of v0.4.0, so `loopsim -classify` scores it on every run and this package does not re-test recognition.

// A single event past the scanner's buffer must not ledger a cycle assembled from the part that fit.
func TestCodexEnvelopeTornScanFallsBackToRaw(t *testing.T) {
	huge := `{"type":"item.completed","item":{"id":"item_0","type":"command_execution","aggregated_output":"` + strings.Repeat("x", 9*1024*1024) + `"}}
{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":10,"output_tokens":5}}`
	if ev := codexEnvelope(huge); ev.OK {
		t.Errorf("OK = true on a torn scan; want the raw fallback")
	}
}

// A codex limit message with no date and no rollout to read leaves only router's answer, and that must still be an answer rather than nothing.
func TestCodexResetWaitFallsBackWhenNoRolloutExists(t *testing.T) {
	wait := codexResetWait(loop.Config{Target: t.TempDir()})
	now := time.Date(2026, 8, 12, 14, 0, 0, 0, time.Local)
	if got := wait("You've hit your usage limit.", now); got != 1800*time.Second {
		t.Errorf("wait = %v, want router's 1800s fallback", got)
	}
	if got := wait("Session limit reached · resets 5pm", now); got != 3*time.Hour+time.Minute {
		t.Errorf("wait = %v, want the hour parsed out of the message (3h1m)", got)
	}
}

// A zero-credit account whose rollout reports no rate_limits window at all, so there is no resets_at to read. The message itself names the instant.
func TestCodexResetWaitReadsTryAgainDateFromMessage(t *testing.T) {
	const msg = "You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/codex/settings/usage to purchase more credits or try again at Sep 7th, 2026 3:21 PM."
	wait := codexResetWait(loop.Config{Target: t.TempDir()})
	far := time.Date(2026, 9, 4, 23, 46, 31, 0, time.Local)
	if got := wait(msg, far); got != 6*time.Hour {
		t.Errorf("wait = %v, want the 6h ceiling while the date is days out", got)
	}
	near := time.Date(2026, 9, 7, 13, 0, 0, 0, time.Local)
	if got := wait(msg, near); got != 2*time.Hour+22*time.Minute {
		t.Errorf("wait = %v, want 2h21m to the date plus the 1m cushion", got)
	}
	past := time.Date(2026, 9, 7, 16, 0, 0, 0, time.Local)
	if got := wait(msg, past); got != 1800*time.Second {
		t.Errorf("wait = %v, want router's fallback once the date has passed", got)
	}
}

func TestCodexZeroWork(t *testing.T) {
	cases := []struct {
		name string
		ev   router.Envelope
		want bool
	}{
		{"one item, nothing generated", router.Envelope{OK: true, Turns: 1, OutTok: 0}, true},
		{"one item that generated a message", router.Envelope{OK: true, Turns: 1, OutTok: 12}, false},
		{"a real cycle", router.Envelope{OK: true, Turns: 3, OutTok: 120}, false},
		{"raw output is not an envelope to judge", router.Envelope{OK: false}, false},
	}
	for _, c := range cases {
		if got := codexZeroWork(c.ev); got != c.want {
			t.Errorf("%s: codexZeroWork = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCodexArgs(t *testing.T) {
	got := codexArgs("/repo", cycleSpec{Prompt: "build it", Model: "gpt-5.1-codex-max", Effort: "high", BudgetUSD: 5})
	want := []string{
		"exec", "--json", "--dangerously-bypass-approvals-and-sandbox",
		"-C", "/repo",
		"--model", "gpt-5.1-codex-max",
		"-c", `model_reasoning_effort="high"`,
		"build it",
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("codexArgs =\n%q\nwant\n%q", got, want)
	}
}

// codex has no --append-system-prompt, so the persona and the safe-mode directive have to reach the model through the prompt or they are silently dropped.
func TestCodexPromptFoldsPersonaAndDirective(t *testing.T) {
	got := codexPrompt(cycleSpec{Prompt: "build it", Persona: "you are terse", Diagnostic: true})
	if !strings.HasPrefix(got, "you are terse") {
		t.Errorf("persona not first:\n%s", got)
	}
	if !strings.Contains(got, diagnosticDirective) {
		t.Errorf("safe-mode directive dropped:\n%s", got)
	}
	if !strings.HasSuffix(got, "build it") {
		t.Errorf("cycle prompt is not last:\n%s", got)
	}
}

// The whole point of the provider seam: the SAME run loop, given codex's fold, stops on codex's sentinel and ledgers codex's tokens. Nothing in Run is provider-aware.
func TestRunWithCodexProvider(t *testing.T) {
	sentinel := `{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"backlog empty"}}
{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":10,"output_tokens":5,"reasoning_output_tokens":0}}`
	ex := &fakeExec{outputs: []string{codexRealRun, sentinel}, dflt: sentinel}
	ck, net, lg := newFakeClock(), &fakeNet{after: true}, &fakeLog{}
	cfg := testCfg()
	cfg.Provider = loop.ProviderCodex
	r := newTestRunner(t, cfg, ex, ck, net, lg)
	r.Envelope, r.ZeroWork = codexEnvelope, codexZeroWork

	if got := r.Run(5); got != 2 {
		t.Fatalf("consumed %d cycles, want 2", got)
	}
	if !strings.Contains(lg.joined(), "backlog empty — stopping") {
		t.Errorf("loop did not stop on the sentinel:\n%s", lg.joined())
	}
	if !strings.Contains(lg.joined(), "12.3k tok (cache 24.1k), 3 turns") {
		t.Errorf("cycle 1 did not ledger codex's tokens:\n%s", lg.joined())
	}
}

// A run leaves a boundary record at each end, which is what makes a postmortem able to say what ONE run did — the ledger's cycle counter restarts with every process.
func TestRunWritesItsRunBoundaries(t *testing.T) {
	dir := t.TempDir()
	cfg := testCfg()
	cfg.Log = filepath.Join(dir, "demo.log")
	cfg.Provider = loop.ProviderCodex
	ex := &fakeExec{dflt: "backlog empty"}
	r := newTestRunner(t, cfg, ex, newFakeClock(), &fakeNet{after: true}, &fakeLog{})
	r.Run(5)

	runs := readRunLines(t, loop.RunsPath(cfg.Log))
	if len(runs) != 2 {
		t.Fatalf("run records = %d, want a start and an end:\n%v", len(runs), runs)
	}
	if !strings.Contains(runs[0], `"event":"start"`) || !strings.Contains(runs[0], `"provider":"codex"`) {
		t.Errorf("start record = %s", runs[0])
	}
	if !strings.Contains(runs[1], `"event":"end"`) || !strings.Contains(runs[1], `"reason":"backlog empty"`) {
		t.Errorf("end record = %s", runs[1])
	}
}

func readRunLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no run ledger: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}
