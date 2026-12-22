package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Records taken from a real codex cycle, with names replaced, and trimmed to one of each shape. Same provenance rule as the runner's codex fixtures: a made-up record proves nothing about a format nobody controls.
const codexRollout = `{"timestamp":"2026-08-12T11:33:24.607Z","type":"session_meta","payload":{"session_id":"session-1","cwd":"/repo","originator":"codex_exec","cli_version":"0.147.0","source":"exec"}}
{"timestamp":"2026-08-12T11:33:27.332Z","type":"turn_context","payload":{"turn_id":"turn-1","cwd":"/repo","approval_policy":"never","model":"gpt-5.6-sol"}}
{"timestamp":"2026-08-12T11:33:33.344Z","type":"response_item","payload":{"type":"custom_tool_call","id":"ctc_0e2c","status":"completed","call_id":"call_y8JN","name":"exec","input":"const r = await tools.exec_command({\"cmd\":\"bash scripts/loop-next.sh demo\",\"workdir\":\"/repo\",\"yield_time_ms\":10000});\n"}}
{"timestamp":"2026-08-12T11:33:33.536Z","type":"response_item","payload":{"type":"custom_tool_call_output","id":"ctco_019f","call_id":"call_y8JN","output":[{"type":"input_text","text":"Script completed"}]}}
{"timestamp":"2026-08-12T11:33:33.537Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":21364,"cached_input_tokens":12032,"cache_write_input_tokens":0,"output_tokens":182,"reasoning_output_tokens":64,"total_tokens":21546},"model_context_window":258400},"rate_limits":{"limit_id":"codex","primary":{"used_percent":25.0,"window_minutes":10080,"resets_at":1787038708}}}}
{"timestamp":"2026-08-12T11:40:12.100Z","type":"response_item","payload":{"type":"custom_tool_call","id":"ctc_1f3a","status":"in_progress","call_id":"call_ZZZZ","name":"exec","input":"const r = await tools.exec_command({\"cmd\":\"go build ./...\",\"workdir\":\"/repo\"});\n"}}
{"timestamp":"2026-08-12T11:40:12.900Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":913690,"cached_input_tokens":811776,"cache_write_input_tokens":0,"output_tokens":5891,"reasoning_output_tokens":3234,"total_tokens":919581}},"rate_limits":{"limit_id":"codex","primary":{"used_percent":27.0,"window_minutes":10080,"resets_at":1787038708}}}}
`

func TestParseCodexRollout(t *testing.T) {
	a := parseCodexRollout(strings.NewReader(codexRollout), "/repo")

	if a.Model != "gpt-5.6-sol" {
		t.Errorf("Model = %q, want gpt-5.6-sol", a.Model)
	}
	if a.Turns != 2 {
		t.Errorf("Turns = %d, want 2 (one per token_count)", a.Turns)
	}
	// Cumulative totals: the LAST record wins. Summing would report 935k input for a cycle that used 913k.
	if a.InTok != 101914 || a.CacheTok != 811776 || a.OutTok != 5891 {
		t.Errorf("tokens in/cache/out = %d/%d/%d, want 101914/811776/5891", a.InTok, a.CacheTok, a.OutTok)
	}
	if a.LimitPct != 27 || a.LimitResets.Unix() != 1787038708 {
		t.Errorf("usage window = %.0f%% resets %v, want 27%% at 1787038708", a.LimitPct, a.LimitResets)
	}
	// The open call is what the cockpit's "now" line shows; the closed one is history.
	if a.Tool != "exec" || a.ToolArg != "go build ./..." {
		t.Errorf("open call = %q %q, want exec / go build ./...", a.Tool, a.ToolArg)
	}
	if len(a.Recent) != 1 || a.Recent[0].Detail != "bash scripts/loop-next.sh demo" {
		t.Errorf("completed calls = %+v, want the selector call", a.Recent)
	}
}

// A human running codex interactively in the same repo writes a rollout to the same tree; only the headless cycle carries originator codex_exec.
func TestFindCodexRolloutIgnoresInteractiveSessions(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "08", "12")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, originator, cwd string) string {
		p := filepath.Join(dir, name)
		body := `{"timestamp":"2026-08-12T11:33:24.607Z","type":"session_meta","payload":{"cwd":"` + cwd + `","originator":"` + originator + `"}}` + "\n"
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	want := write("rollout-cycle.jsonl", "codex_exec", "/repo")
	write("rollout-typed.jsonl", "codex_cli_rs", "/repo")
	write("rollout-other-repo.jsonl", "codex_exec", "/elsewhere")

	got, ok := findCodexRollout([]string{home}, "/repo")
	if !ok || got != want {
		t.Errorf("findCodexRollout = %q (%v), want %q", got, ok, want)
	}
	if _, ok := findCodexRollout([]string{home}, "/nothing-here"); ok {
		t.Error("matched a rollout for a repo with no cycle")
	}
}

// The runner waits out a limit on this, because codex's limit message says nothing about when the window reopens.
func TestCodexResetAt(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "2026", "08", "12")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(codexRollout, `"cwd":"/repo"`, `"cwd":"`+home+`"`)
	if err := os.WriteFile(filepath.Join(dir, "rollout-cycle.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)

	at, ok := CodexResetAt(Config{Target: home})
	if !ok || at.Unix() != 1787038708 {
		t.Errorf("CodexResetAt = %v (%v), want the rollout's resets_at", at, ok)
	}
	if _, ok := CodexResetAt(Config{Target: "/no/cycle/here"}); ok {
		t.Error("reported a reset time for a repo with no cycle")
	}
}

func TestCodexHome(t *testing.T) {
	env := map[string]string{"CODEX_HOME": "/explicit", "HOME": "/home/me"}
	getenv := func(k string) string { return env[k] }
	if got := codexHome(getenv); got != "/explicit" {
		t.Errorf("codexHome = %q, want the explicit CODEX_HOME", got)
	}
	// The cockpit searches both: it is a different process from the runner and need not share its CODEX_HOME.
	if got := codexHomes(getenv, 0); len(got) != 2 || got[0] != "/explicit" || got[1] != "/home/me/.codex" {
		t.Errorf("codexHomes = %v, want both homes, explicit first", got)
	}
	delete(env, "CODEX_HOME")
	if got := codexHome(getenv); got != "/home/me/.codex" {
		t.Errorf("codexHome = %q, want $HOME/.codex", got)
	}
	if got := codexHomes(getenv, 0); len(got) != 1 {
		t.Errorf("codexHomes = %v, want one home when CODEX_HOME is unset", got)
	}
}
