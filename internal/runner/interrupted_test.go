package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestInterruptedPath: the record sits beside the usage + observation ledgers, same convention.
func TestInterruptedPath(t *testing.T) {
	if got := InterruptedPath("/tmp/x/crawler.log"); got != "/tmp/x/crawler.interrupted.jsonl" {
		t.Fatalf("InterruptedPath = %q", got)
	}
	if got := InterruptedPath(""); got != "" {
		t.Fatalf("empty log must yield empty path, got %q", got)
	}
}

// TestUnresolvedInterruption is the recovery queue's whole contract: an interruption stays visible until something resolves it, and a resolving record clears exactly the cycle it names.
//
// The negative controls are the last two subtests. If resolution were ignored, "resolved clears it" would still report an open record and the next cycle would keep summoning a recovery judge for work already recovered — an infinite recovery loop, which is worse than not recording at all.
func TestUnresolvedInterruption(t *testing.T) {
	write := func(t *testing.T, lines ...string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "l.interrupted.jsonl")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("no file: nothing open", func(t *testing.T) {
		if _, ok := UnresolvedInterruption(filepath.Join(t.TempDir(), "absent.jsonl")); ok {
			t.Fatal("a missing ledger must not report an interruption")
		}
	})

	t.Run("one open record is returned", func(t *testing.T) {
		p := write(t, `{"ts":1,"loop":"demo","cycle":7,"class":"limit","dirty":3,"head":"abc1234"}`)
		rec, ok := UnresolvedInterruption(p)
		if !ok || rec.Cycle != 7 || rec.Dirty != 3 || rec.Class != "limit" {
			t.Fatalf("got %+v ok=%v, want cycle 7 / dirty 3 / limit", rec, ok)
		}
	})

	t.Run("newest open record wins", func(t *testing.T) {
		p := write(t,
			`{"ts":1,"loop":"demo","cycle":7,"class":"limit"}`,
			`{"ts":2,"loop":"demo","cycle":9,"class":"limit"}`)
		rec, ok := UnresolvedInterruption(p)
		if !ok || rec.Cycle != 9 {
			t.Fatalf("got cycle %d ok=%v, want 9", rec.Cycle, ok)
		}
	})

	t.Run("resolved clears it", func(t *testing.T) {
		p := write(t,
			`{"ts":1,"loop":"demo","cycle":7,"class":"limit"}`,
			`{"ts":2,"loop":"demo","cycle":7,"resolved":true}`)
		if rec, ok := UnresolvedInterruption(p); ok {
			t.Fatalf("a resolved cycle must not stay open, got %+v", rec)
		}
	})

	t.Run("resolving one cycle leaves another open", func(t *testing.T) {
		p := write(t,
			`{"ts":1,"loop":"demo","cycle":7,"class":"limit"}`,
			`{"ts":2,"loop":"demo","cycle":9,"class":"timeout"}`,
			`{"ts":3,"loop":"demo","cycle":9,"resolved":true}`)
		rec, ok := UnresolvedInterruption(p)
		if !ok || rec.Cycle != 7 {
			t.Fatalf("got cycle %d ok=%v, want 7 still open", rec.Cycle, ok)
		}
	})

	t.Run("the same cycle number in another run stays open", func(t *testing.T) {
		p := write(t,
			`{"ts":1,"loop":"demo","run":"run-a","cycle":7,"class":"limit"}`,
			`{"ts":2,"loop":"demo","run":"run-b","cycle":7,"class":"limit"}`,
			`{"ts":3,"loop":"demo","run":"run-b","cycle":7,"resolved":true}`)
		rec, ok := UnresolvedInterruption(p)
		if !ok || rec.Run != "run-a" {
			t.Fatalf("checkpoint = %+v, %v; want run-a still open", rec, ok)
		}
	})

	t.Run("a corrupt line does not hide the records around it", func(t *testing.T) {
		p := write(t, `{"ts":1,"loop":"demo","cycle":7,"class":"limit"}`, `{not json`, ``)
		if _, ok := UnresolvedInterruption(p); !ok {
			t.Fatal("a truncated trailing write must not swallow the ledger")
		}
	})
}

// TestAppendInterruptionRoundTrip: what the runner writes is what a recovery reads back.
func TestAppendInterruptionRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "l.interrupted.jsonl")
	appendInterruption(p, Interruption{Loop: "demo", Cycle: 4, Class: "limit", Acct: "work", Head: "deadbee", Dirty: 2, WaitSecs: 900, Tail: "Session limit reached"})
	rec, ok := UnresolvedInterruption(p)
	if !ok {
		t.Fatal("appended record not readable")
	}
	if rec.Acct != "work" || rec.Head != "deadbee" || rec.WaitSecs != 900 || !strings.Contains(rec.Tail, "Session limit") {
		t.Fatalf("round-trip lost fields: %+v", rec)
	}
	// Best-effort by design: an unwritable path must not panic or block the reset wait.
	appendInterruption(filepath.Join(p, "not-a-dir", "x.jsonl"), Interruption{Cycle: 1})
	appendInterruption("", Interruption{Cycle: 1})
}

// TestTailOf: one record stays one JSON line, and a clipped tail is marked as clipped.
func TestTailOf(t *testing.T) {
	if got := tailOf("a\n  b\tc  "); got != "a b c" {
		t.Fatalf("tailOf collapsed wrong: %q", got)
	}
	long := strings.Repeat("x", tailBytes+50)
	got := tailOf(long)
	if len(got) > tailBytes+len("…") {
		t.Fatalf("tail not capped: %d bytes", len(got))
	}
	if !strings.HasPrefix(got, "…") {
		t.Fatal("a clipped tail must say so, or a reader mistakes it for the whole reply")
	}
}

func TestRecoveryDirectivePrecedesTheLoopPrompt(t *testing.T) {
	target := initCleanRepo(t)
	logPath := filepath.Join(t.TempDir(), "demo.log")
	appendInterruption(InterruptedPath(logPath), Interruption{Loop: "demo", Cycle: 12, Class: "limit", Acct: "default", Branch: "main", Head: "abc1234", Dirty: 4})

	var prompt string
	ex := &recordExec{fn: func(got, _ string) string {
		prompt = got
		return "backlog empty"
	}}
	cfg := testCfg()
	cfg.Target = target
	cfg.Log = logPath
	r := newTestRunner(t, cfg, ex, newFakeClock(), &fakeNet{after: true}, &fakeLog{})

	r.Run(1)
	if !strings.HasPrefix(prompt, "RECOVERY REQUIRED BY LOOPCTL") {
		t.Fatalf("prompt did not start with the recovery contract:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Cycle 12 was interrupted") || !strings.Contains(prompt, "build the next ticket") {
		t.Fatalf("prompt lost checkpoint or base instructions:\n%s", prompt)
	}
	if !strings.Contains(prompt, InterruptedPath(logPath)) || !strings.Contains(prompt, "do not edit or resolve it yourself") {
		t.Fatalf("prompt did not give the agent a safe diagnostic path:\n%s", prompt)
	}
	if _, ok := UnresolvedInterruption(InterruptedPath(logPath)); ok {
		t.Fatal("a successful recovery cycle with a clean repository must resolve its checkpoint")
	}
}

func TestRecoveryStaysArmedWhileTheRepositoryIsDirty(t *testing.T) {
	target := initCleanRepo(t)
	logPath := filepath.Join(t.TempDir(), "demo.log")
	appendInterruption(InterruptedPath(logPath), Interruption{Loop: "demo", Cycle: 8, Class: "limit", Branch: "main", Head: "abc1234", Dirty: 1})
	if err := os.WriteFile(filepath.Join(target, "unfinished.txt"), []byte("still working\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := testCfg()
	cfg.Target = target
	cfg.Log = logPath
	r := newTestRunner(t, cfg, &fakeExec{dflt: "backlog empty"}, newFakeClock(), &fakeNet{after: true}, &fakeLog{})

	r.Run(1)
	if rec, ok := UnresolvedInterruption(InterruptedPath(logPath)); !ok || rec.Cycle != 8 {
		t.Fatalf("dirty recovery checkpoint = %+v, %v; want cycle 8 still armed", rec, ok)
	}
}

func TestTimeoutArmsRecoveryBeforeTheRetry(t *testing.T) {
	target := initCleanRepo(t)
	logPath := filepath.Join(t.TempDir(), "demo.log")
	cfg := testCfg()
	cfg.Target = target
	cfg.Log = logPath
	ex := &fakeExec{outputs: []string{"timed out", "backlog empty"}, timeouts: []bool{true, false}}
	r := newTestRunner(t, cfg, ex, newFakeClock(), &fakeNet{after: true}, &fakeLog{})

	r.Run(1)
	if len(ex.seenPrompts) != 2 {
		t.Fatalf("executor calls = %d, want timeout plus recovery retry", len(ex.seenPrompts))
	}
	if !strings.HasPrefix(ex.seenPrompts[1], "RECOVERY REQUIRED BY LOOPCTL") {
		t.Fatalf("retry did not receive recovery contract:\n%s", ex.seenPrompts[1])
	}
	if _, ok := UnresolvedInterruption(InterruptedPath(logPath)); ok {
		t.Fatal("clean timeout recovery did not resolve its checkpoint")
	}
}

func TestLimitArmsRecoveryForTheNextCycle(t *testing.T) {
	target := initCleanRepo(t)
	logPath := filepath.Join(t.TempDir(), "demo.log")
	cfg := testCfg()
	cfg.Target = target
	cfg.Log = logPath
	ex := &fakeExec{outputs: []string{"You've hit your usage limit", "backlog empty"}}
	r := newTestRunner(t, cfg, ex, newFakeClock(), &fakeNet{after: true}, &fakeLog{})

	r.Run(1)
	if len(ex.seenPrompts) != 2 {
		t.Fatalf("executor calls = %d, want the limited cycle plus its recovery", len(ex.seenPrompts))
	}
	if !strings.HasPrefix(ex.seenPrompts[1], "RECOVERY REQUIRED BY LOOPCTL") {
		t.Fatalf("the cycle after the wait did not carry the recovery contract:\n%s", ex.seenPrompts[1])
	}
}

func TestInterruptionLedgerDoesNotDirtyTheTarget(t *testing.T) {
	target := initCleanRepo(t)
	path := filepath.Join(target, ".backups", "demo.interrupted.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	ensureInterruptionIgnored(target, path)
	appendInterruption(path, Interruption{Cycle: 1})

	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = target
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("runner-owned recovery state dirtied the target: %s", out)
	}
}

func initCleanRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	commands := [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "loopctl@example.invalid"},
		{"config", "user.name", "Loopctl Test"},
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commands = append(commands, []string{"add", "README.md"}, []string{"commit", "-m", "initial"})
	for _, args := range commands {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	return dir
}
