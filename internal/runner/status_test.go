package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noelruault/loopctl/internal/loop"
)

// fakeGit returns a fixed branch name for any dir.
type fakeGit struct {
	name string
	sha  string
	// changed is what changedSince reports — the paths a lane's cycle committed.
	changed []string
}

func (g fakeGit) branch(string) string                 { return g.name }
func (g fakeGit) head(string) string                   { return g.sha }
func (g fakeGit) changedSince(string, string) []string { return g.changed }

// TestStatus builds a temp TARGET with a docs dir (backlog.md + built.md) and a log, then asserts the one-line summary counts (open = backlog "- [ ] " lines, shipped = built "- " lines) and the "--- last log ---" + last-6-lines block.
func TestStatus(t *testing.T) {
	target := t.TempDir()
	docs := filepath.Join(target, "docs")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	// 2 open tickets (- [ ] ...), plus a done one that must NOT count as open.
	os.WriteFile(filepath.Join(docs, "backlog.md"), []byte(
		"# Backlog\n- [ ] first\n- [ ] second\n- [x] done\nnot a bullet\n"), 0o644)
	// 3 shipped lines (- ...); a heading and a blank must not count.
	os.WriteFile(filepath.Join(docs, "built.md"), []byte(
		"# Built\n- shipped one\n- shipped two\n- shipped three\n\n"), 0o644)

	logPath := filepath.Join(target, "run.log")
	var lb strings.Builder
	for i := 1; i <= 8; i++ {
		lb.WriteString("line ")
		lb.WriteByte(byte('0' + i))
		lb.WriteByte('\n')
	}
	os.WriteFile(logPath, []byte(lb.String()), 0o644)

	cfg := loop.Config{
		Key:    "demo",
		Label:  "Demo",
		Target: target,
		Log:    logPath,
	}
	var out bytes.Buffer
	if err := Status(cfg, docs, &out, fakeGit{name: "develop"}); err != nil {
		t.Fatalf("Status returned error: %v", err)
	}
	got := out.String()

	wantHeader := "Demo  branch=develop  open=2  shipped=3  log=" + logPath
	if !strings.Contains(got, wantHeader) {
		t.Errorf("summary line missing/incorrect.\n got: %q\nwant contains: %q", got, wantHeader)
	}
	if !strings.Contains(got, "--- last log ---") {
		t.Errorf("missing '--- last log ---' marker in:\n%s", got)
	}
	// Last 6 of 8 lines: lines 3..8.
	if strings.Contains(got, "line 2\n") {
		t.Errorf("log tail should not include line 2 (only last 6):\n%s", got)
	}
	for i := 3; i <= 8; i++ {
		want := "line " + string(rune('0'+i))
		if !strings.Contains(got, want) {
			t.Errorf("log tail missing %q:\n%s", want, got)
		}
	}
}

// TestStatusMissingTarget: a missing TARGET dir prints the diagnostic and errors.
func TestStatusMissingTarget(t *testing.T) {
	cfg := loop.Config{
		Key:    "demo",
		Label:  "Demo",
		Target: filepath.Join(t.TempDir(), "nope"),
		Log:    "/dev/null",
	}
	var out bytes.Buffer
	err := Status(cfg, "", &out, fakeGit{name: "x"})
	if err == nil {
		t.Fatal("expected error for missing TARGET")
	}
	if !strings.Contains(out.String(), "TARGET") || !strings.Contains(out.String(), "missing") {
		t.Errorf("missing-target diagnostic wrong:\n%s", out.String())
	}
}

// TestStatusNoDocs: with no docs dir, open/shipped are both 0.
func TestStatusNoDocs(t *testing.T) {
	target := t.TempDir()
	cfg := loop.Config{Key: "d", Label: "D", Target: target, Log: filepath.Join(target, "l.log")}
	var out bytes.Buffer
	if err := Status(cfg, "", &out, fakeGit{name: "main"}); err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !strings.Contains(out.String(), "open=0  shipped=0") {
		t.Errorf("want open=0 shipped=0 with no docs, got:\n%s", out.String())
	}
}
