package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noelruault/loopctl/internal/loop"
)

// promptSpy records the prompt each cycle was given, so a test can assert what the lane preamble actually put in front of the model.
type promptSpy struct {
	prompts []string
	outputs []string
	n       int
}

func (p *promptSpy) runCycle(_ []string, spec cycleSpec) (string, error) {
	p.prompts = append(p.prompts, spec.Prompt)
	out := "backlog empty"
	if p.n < len(p.outputs) {
		out = p.outputs[p.n]
	}
	p.n++
	return out, nil
}

// laneRunner builds a Runner in lane mode over a temp home, with the prompt file seeded.
func laneRunner(t *testing.T, ex executor, git gitBrancher, group string) (*Runner, *fakeLog) {
	t.Helper()
	cfg := testCfg()
	cfg.Branch = "feat"
	cfg.Docs = "docs/feat"
	cfg.Log = filepath.Join(t.TempDir(), "feat.log")
	lane := loop.LaneConfig(cfg, group)
	lg := &fakeLog{}
	r := newTestRunner(t, lane, ex, newFakeClock(), &fakeNet{after: true}, lg)
	r.Lane = group
	r.Git = git
	r.Pauser = &fakePauser{}
	if err := os.WriteFile(r.PromptFile, []byte("THE LOOP PROMPT. Run scripts/loop-next.sh."), 0o644); err != nil {
		t.Fatal(err)
	}
	return r, lg
}

// TestLanePreamblePinsTheGroupAndForbidsSharedLedgers pins the three things the preamble must override, because each one is a way two lanes corrupt shared state: the CWD (its own worktree, so `git add -A` is safe), the ticket choice (no selector, because no coordinator can see the other lane), and the write set (no appends to the shared prose ledgers).
func TestLanePreamblePinsTheGroupAndForbidsSharedLedgers(t *testing.T) {
	ex := &promptSpy{}
	r, _ := laneRunner(t, ex, fakeGit{sha: "abc"}, "grp-03")
	r.Run(1)

	if len(ex.prompts) != 1 {
		t.Fatalf("cycles = %d, want 1", len(ex.prompts))
	}
	got := ex.prompts[0]
	for _, want := range []string{
		"PARALLEL LANE — grp-03",
		r.Cfg.Target,             // the worktree, not the loop's repo
		"Branch = **feat-grp-03", // its own branch
		"WORK ONLY GROUP grp-03",
		"do NOT run scripts/loop-next.sh",
		"DO NOT WRITE built.md, handoff.md, findings.md",
		filepath.Join("docs/feat", "findings", "grp-03.md"),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lane prompt missing %q\n---\n%s", want, got)
		}
	}
	// The loop's own prompt must still be there — the preamble overrides, it does not replace.
	if !strings.Contains(got, "THE LOOP PROMPT") {
		t.Error("lane preamble replaced the loop prompt instead of prefixing it")
	}
}

// TestSerialCycleGetsNoLanePreamble is the other half of the plan's first bar: with no lane, the prompt reaching claude is byte-identical to the file on disk.
func TestSerialCycleGetsNoLanePreamble(t *testing.T) {
	ex := &promptSpy{}
	cfg := testCfg()
	r := newTestRunner(t, cfg, ex, newFakeClock(), &fakeNet{after: true}, &fakeLog{})
	r.Pauser = &fakePauser{}
	body := "THE LOOP PROMPT."
	if err := os.WriteFile(r.PromptFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	r.Run(1)
	if len(ex.prompts) != 1 || ex.prompts[0] != body {
		t.Errorf("serial prompt = %q, want the file verbatim", ex.prompts)
	}
}

// TestLaneWritingASharedLedgerParksIt: the preamble is a directive, not an interlock. If a cycle commits built.md/handoff.md/findings.md anyway, the lane parks — two branches appending to a 196 KB prose file means an agent resolves the conflict, which is how a finding silently disappears. Parking, not reverting: the work may be good, and only a human decides whether it moves to the integration branch.
func TestLaneWritingASharedLedgerParksIt(t *testing.T) {
	ex := &promptSpy{outputs: []string{"shipped grp-03 green", "backlog empty"}}
	git := fakeGit{sha: "abc", changed: []string{"docs/feat/findings/grp-03.md", "docs/feat/built.md"}}
	r, lg := laneRunner(t, ex, git, "grp-03")
	pauser := &fakePauser{}
	r.Pauser = pauser

	r.Run(2)

	if pauser.calls == 0 {
		t.Fatal("lane wrote built.md and was not parked")
	}
	log := strings.Join(lg.lines, "\n")
	if !strings.Contains(log, "docs/feat/built.md") || !strings.Contains(log, "grp-03.md") {
		t.Errorf("pause reason must name the offending file and where the content belongs:\n%s", log)
	}
}

// TestLaneWritingOnlyItsOwnFindingsRunsOn: the guard must not fire on the file the lane is TOLD to write, or lane mode parks on its first successful cycle.
func TestLaneWritingOnlyItsOwnFindingsRunsOn(t *testing.T) {
	ex := &promptSpy{outputs: []string{"shipped grp-03 green", "backlog empty"}}
	git := fakeGit{sha: "abc", changed: []string{"docs/feat/findings/grp-03.md", "src/thing.go"}}
	r, _ := laneRunner(t, ex, git, "grp-03")
	pauser := &fakePauser{}
	r.Pauser = pauser

	r.Run(2)

	if pauser.calls != 0 {
		t.Errorf("guard parked a lane that only wrote its own findings file (%d pauses)", pauser.calls)
	}
}

// TestLaneViolations covers the matcher directly: base-name matching, so it holds whatever the docs subdir is called, and a per-group findings file is never a violation.
func TestLaneViolations(t *testing.T) {
	changed := []string{
		"docs/parser/findings/grp-03.md", // the lane's own file — fine
		"src/a.go",
		"docs/parser/handoff.md", // shared
		"docs/other/built.md",    // shared, any dir
		"findings.md",            // shared, repo root
	}
	got := laneViolations(changed)
	want := []string{"docs/parser/handoff.md", "docs/other/built.md", "findings.md"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("laneViolations = %v, want %v", got, want)
	}
	if len(laneViolations(nil)) != 0 {
		t.Error("no changes must be no violations")
	}
}
