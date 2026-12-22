package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The transcript is an EXTERNAL CONTRACT: claude writes it, we only read it, and a CLI upgrade can change it under us. So the fixture below is a byte-shaped copy of records observed in a real cycle transcript on 2026-08-03 (claude 2.1.220) rather than something invented to suit the parser. If a future CLI changes these shapes, these tests are where that shows up — which is the point of having them.
const cycleTranscriptFixture = `{"type":"last-prompt","leafUuid":"x","sessionId":"s"}
{"type":"user","promptSource":"sdk","message":{"role":"user","content":"Demo BUILDER loop. Run ONE cycle now. Purposeful work.\n\nCWD = /repo/app."},"timestamp":"2026-08-03T21:27:02.000Z","cwd":"/home/loopctl"}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":2,"output_tokens":1400,"cache_read_input_tokens":65689},"content":[{"type":"tool_use","name":"Bash","input":{"command":"cd /repo/app && go test ./..."}}]},"timestamp":"2026-08-03T21:27:10.000Z"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","is_error":false}]},"timestamp":"2026-08-03T21:27:55.000Z"}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":1,"output_tokens":600,"cache_read_input_tokens":70000},"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/repo/app/src/rig.go"}}]},"timestamp":"2026-08-03T21:28:00.000Z"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","is_error":true}]},"timestamp":"2026-08-03T21:28:04.000Z"}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":3,"output_tokens":200,"cache_read_input_tokens":80000},"content":[{"type":"tool_use","name":"Bash","input":{"command":"cd /repo/app && git commit -am wip"}}]},"timestamp":"2026-08-03T21:29:00.000Z"}
`

// A human's interactive session in the same directory. It must never be mistaken for a cycle.
const typedTranscriptFixture = `{"type":"user","promptSource":"typed","origin":{"kind":"human"},"message":{"role":"user","content":"how is loopctl parser doing?"},"timestamp":"2026-08-03T21:19:44.000Z"}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"output_tokens":10},"content":[]},"timestamp":"2026-08-03T21:19:50.000Z"}
`

// An SDK session that merely QUOTED the prompt (this very session did, by reading the file). Containing the text is not the same as having been driven by it.
const quotingTranscriptFixture = `{"type":"user","promptSource":"sdk","message":{"role":"user","content":"Please review this file:\n\nDemo BUILDER loop. Run ONE cycle now. Purposeful work."},"timestamp":"2026-08-03T21:00:00.000Z"}
`

// TestProjectDirNameMatchesClaudesEncoding pins the encoding a transcript's directory is keyed on: every `/` and `.` becomes `-`. Verified against the real directory for the acme target.
func TestProjectDirNameMatchesClaudesEncoding(t *testing.T) {
	got := projectDirName("/home/dev/src/github.com/acme/app")
	want := "-home-dev-src-github-com-acme-app"
	if got != want {
		t.Errorf("projectDirName = %q, want %q", got, want)
	}
}

// TestIsCycleTranscriptRejectsHumanAndQuotingSessions is the discovery rule, and it exists because both wrong answers were observed live: the target repo's newest transcript was a HUMAN asking "how is loopctl parser doing?", and a session that had merely read the prompt file matched a contains-check.
// Only `promptSource: sdk` plus a content PREFIX identifies the cycle.
func TestIsCycleTranscriptRejectsHumanAndQuotingSessions(t *testing.T) {
	dir := t.TempDir()
	mark := "Demo BUILDER loop. Run ONE cycle now."
	cases := []struct {
		name, body string
		want       bool
	}{
		{"cycle.jsonl", cycleTranscriptFixture, true},
		{"typed.jsonl", typedTranscriptFixture, false},
		{"quoting.jsonl", quotingTranscriptFixture, false},
	}
	for _, c := range cases {
		p := filepath.Join(dir, c.name)
		writeFile(t, p, c.body)
		if got := isCycleTranscript(p, mark); got != c.want {
			t.Errorf("isCycleTranscript(%s) = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestParseTranscriptReadsTheCycleInFlight covers everything the cockpit shows: the model, the turn count, summed tokens, completed calls with their durations, and the one call still OPEN — which is how "now" is known at all.
func TestParseTranscriptReadsTheCycleInFlight(t *testing.T) {
	a := parseTranscript(strings.NewReader(cycleTranscriptFixture), "/repo/app")

	if a.Model != "claude-opus-5" {
		t.Errorf("Model = %q", a.Model)
	}
	if a.Turns != 3 {
		t.Errorf("Turns = %d, want 3 (one per assistant record)", a.Turns)
	}
	if a.OutTok != 2200 || a.CacheTok != 215689 || a.InTok != 6 {
		t.Errorf("tokens out=%d cache=%d in=%d — usage must sum across messages, that is what the ledger records", a.OutTok, a.CacheTok, a.InTok)
	}
	// Two calls completed; the third has no tool_result yet, so it is what the cycle is doing NOW.
	if len(a.Recent) != 2 {
		t.Fatalf("completed calls = %d, want 2: %+v", len(a.Recent), a.Recent)
	}
	if a.Tool != "Bash" || !strings.Contains(a.Detail(), "git commit") {
		t.Errorf("open call = %q %q, want the uncompleted Bash", a.Tool, a.Detail())
	}
	// A `cd <target> &&` prefix identifies nothing and eats the column.
	if a.Recent[0].Name != "Bash" || a.Recent[0].Detail != "go test ./..." {
		t.Errorf("first call detail = %q, want the command with its cd stripped", a.Recent[0].Detail)
	}
	if a.Recent[0].Dur != 45*time.Second {
		t.Errorf("duration = %v, want 45s (tool_use to tool_result)", a.Recent[0].Dur)
	}
	// Paths read relative to the loop's repo.
	if a.Recent[1].Detail != "src/rig.go" {
		t.Errorf("path detail = %q, want it relative to the target", a.Recent[1].Detail)
	}
	if !a.Recent[1].Failed {
		t.Error("a tool_result with is_error must be marked failed — a failing gate is the thing you are watching for")
	}
	if a.Started.IsZero() || a.Latest.Before(a.Started) {
		t.Errorf("Started/Latest = %v/%v", a.Started, a.Latest)
	}
}

// TestParseTranscriptSurvivesJunk: transcripts carry metadata records the parser does not model, and a live file's last line can be half-written. Neither may lose the records around them.
func TestParseTranscriptSurvivesJunk(t *testing.T) {
	body := cycleTranscriptFixture + `{"type":"file-history-snapshot","x":1}` + "\n" + `{"type":"assistant","message":{"mod`
	a := parseTranscript(strings.NewReader(body), "/repo/app")
	if a.Turns != 3 || a.Tool != "Bash" {
		t.Errorf("junk changed the picture: turns=%d tool=%q", a.Turns, a.Tool)
	}
}

// TestFindTranscriptPrefersTheRunnersCwd pins the discovery fact that cost the most to learn: a cycle's transcript is keyed on the loopctl home (the runner's cwd), NOT the loop's target repo — the prompt tells the agent to cd, which does not move the process.
func TestFindTranscriptPrefersTheRunnersCwd(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "loopctl")
	target := filepath.Join(root, "app")
	cfgDir := filepath.Join(root, "claude-home", ".claude")

	// The cycle's transcript, under the RUNNER's cwd.
	writeFile(t, filepath.Join(cfgDir, "projects", projectDirName(home), "cycle.jsonl"), cycleTranscriptFixture)
	// A human's session, under the TARGET, and newer.
	human := filepath.Join(cfgDir, "projects", projectDirName(target), "typed.jsonl")
	writeFile(t, human, typedTranscriptFixture)
	if err := os.Chtimes(human, time.Now().Add(time.Hour), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	promptFile := filepath.Join(root, "demo.prompt")
	writeFile(t, promptFile, "Demo BUILDER loop. Run ONE cycle now. Purposeful work.\n\nmore\n")

	got, ok := findTranscript([]string{cfgDir}, []string{home, target}, promptFile)
	if !ok {
		t.Fatal("no transcript found; the cycle's own file is under the runner's cwd")
	}
	if filepath.Base(got) != "cycle.jsonl" {
		t.Errorf("picked %s, want cycle.jsonl — a newer human session must not win", filepath.Base(got))
	}
}

// contextFixture is a five-turn cycle whose context is deliberately built so the arithmetic is checkable by hand: a 100k prompt (written to the cache on turn 1, so it appears as cache_creation, not cache_read), then a Bash result adding 50k at turn 2 and a Read adding 10k at turn 4.
//
//	base x turns            = 100k x 5   = 500k
//	Bash  50k added at turn 2 -> 3 turns follow = 150k
//	Read  10k added at turn 4 -> 1 turn follows =  10k
const contextFixture = `{"type":"user","promptSource":"sdk","message":{"role":"user","content":"Demo BUILDER loop. Run ONE cycle now. Purposeful work."},"timestamp":"2026-08-04T10:00:00.000Z"}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"input_tokens":0,"output_tokens":10,"cache_read_input_tokens":0,"cache_creation_input_tokens":100000},"content":[{"type":"tool_use","name":"Bash","input":{"command":"go build"}}]},"timestamp":"2026-08-04T10:00:01.000Z"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result"}]},"timestamp":"2026-08-04T10:00:02.000Z"}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"output_tokens":10,"cache_read_input_tokens":150000},"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]},"timestamp":"2026-08-04T10:00:03.000Z"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result"}]},"timestamp":"2026-08-04T10:00:04.000Z"}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"output_tokens":10,"cache_read_input_tokens":150000},"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/repo/app/docs/findings.md"}}]},"timestamp":"2026-08-04T10:00:05.000Z"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result"}]},"timestamp":"2026-08-04T10:00:06.000Z"}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"output_tokens":10,"cache_read_input_tokens":160000},"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/repo/app/src/a.go"}}]},"timestamp":"2026-08-04T10:00:07.000Z"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result"}]},"timestamp":"2026-08-04T10:00:08.000Z"}
{"type":"assistant","message":{"model":"claude-opus-5","usage":{"output_tokens":10,"cache_read_input_tokens":160000},"content":[]},"timestamp":"2026-08-04T10:00:09.000Z"}
`

// TestContextAttributionIsExact pins the decomposition that makes the context lever a measurement instead of a guess: a cycle's cache read is base x turns plus every addition multiplied by the turns that FOLLOWED it. Validated against a real 360-turn cycle at 0.5% error before it was written down; the fixture here makes the arithmetic checkable by hand.
func TestContextAttributionIsExact(t *testing.T) {
	a := parseTranscript(strings.NewReader(contextFixture), "/repo/app")

	if a.Turns != 5 {
		t.Fatalf("turns = %d, want 5", a.Turns)
	}
	// The prompt is CACHE CREATION on turn 1, not a read. Ignoring that field reports a base of zero and blames the tools for the prompt's cost.
	if a.BaseTok != 100_000 {
		t.Errorf("BaseTok = %d, want 100000 from cache_creation on the first message", a.BaseTok)
	}
	if a.ContextEnd != 160_000 {
		t.Errorf("ContextEnd = %d, want 160000", a.ContextEnd)
	}
	if a.BaseRepaid != 500_000 {
		t.Errorf("BaseRepaid = %d, want 100k x 5 turns", a.BaseRepaid)
	}
	if len(a.ByTool) != 2 {
		t.Fatalf("ByTool = %+v, want Bash and Read", a.ByTool)
	}
	// Ranked by what it cost re-paying, not by what it added: Read added 10k late and Bash added 50k early.
	if a.ByTool[0].Tool != "Bash" || a.ByTool[0].Repaid != 150_000 {
		t.Errorf("first term = %+v, want Bash re-paid 150000 (50k added at turn 2, 3 turns follow)", a.ByTool[0])
	}
	if a.ByTool[1].Tool != "Read" || a.ByTool[1].Repaid != 10_000 {
		t.Errorf("second term = %+v, want Read re-paid 10000", a.ByTool[1])
	}
	// Calls count every invocation, not just the ones that grew the context: reporting 1 Read when it made 2 would misdirect the lever.
	if a.ByTool[1].Calls != 2 {
		t.Errorf("Read calls = %d, want 2", a.ByTool[1].Calls)
	}
}

// TestCycleContextPicksTheDominantTerm: the exported bill names the biggest term, and when the PROMPT is the biggest it must say so by leaving Top empty — the fix for a costly prompt is not the fix for a costly tool.
func TestCycleContextPicksTheDominantTerm(t *testing.T) {
	a := parseTranscript(strings.NewReader(contextFixture), "/repo/app")
	// In the fixture the prompt (500k) dwarfs Bash (150k).
	if a.BaseRepaid <= a.ByTool[0].Repaid {
		t.Fatal("fixture no longer has a prompt-dominated bill")
	}
	root := t.TempDir()
	cfgDir := filepath.Join(root, "claude-home", ".claude")
	home := filepath.Join(root, "loopctl")
	writeFile(t, filepath.Join(cfgDir, "projects", projectDirName(home), "cycle.jsonl"), contextFixture)
	promptFile := filepath.Join(root, "demo.prompt")
	writeFile(t, promptFile, "Demo BUILDER loop. Run ONE cycle now. Purposeful work.\n")

	bill, ok := CycleContext(Config{Target: "/repo/app"}, promptFile, home, AccountEnv{ConfigDir: cfgDir})
	if !ok {
		t.Fatal("CycleContext found no transcript")
	}
	if bill.Top != "" {
		t.Errorf("Top = %q, want empty so the note blames the prompt rather than a tool", bill.Top)
	}
	if bill.BaseRepaid != 500_000 || bill.Turns != 5 {
		t.Errorf("bill = %+v", bill)
	}
}

func TestStripLeadingCdAndRelTo(t *testing.T) {
	if got := stripLeadingCd("cd /repo/app && go build && echo ok"); got != "go build && echo ok" {
		t.Errorf("stripLeadingCd = %q", got)
	}
	// Only a LEADING cd is a prefix worth dropping.
	if got := stripLeadingCd("git log && cd /x"); got != "git log && cd /x" {
		t.Errorf("stripLeadingCd rewrote a non-prefix: %q", got)
	}
	if got := relTo("/repo/app/src/rig.go", "/repo/app"); got != "src/rig.go" {
		t.Errorf("relTo = %q", got)
	}
	if got := relTo("src/rig.go", ""); got != "src/rig.go" {
		t.Errorf("relTo with no target must pass through: %q", got)
	}
}
