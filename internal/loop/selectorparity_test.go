package loop

// Cross-repo selector parity: the SHELL selector a target repo runs (scripts/loop-next.sh) and the GO selector the runner routes with (router.TopTicketDifficulty) must agree on which ticket is next.
// They drifted once: the shell script ignored `(needs:)` gating entirely while the Go side skipped gated tickets, which routes a cycle by a DIFFERENT ticket than the one it builds.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noelruault/router"
)

// renderSelector writes scripts/loop-next.sh into a fresh git repo with the given backlog and built ledger, and returns the repo root.
func renderSelector(t *testing.T, backlog, built string) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"scripts", filepath.Join("docs", "demo")} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tmpl, err := os.ReadFile(filepath.Join("templates", "loop", "loop-next.sh.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(string(tmpl), "{{DOCS}}", "demo")
	if err := os.WriteFile(filepath.Join(root, "scripts", "loop-next.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(root, "docs", "demo", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("backlog.md", backlog)
	write("built.md", built)
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return root
}

// firstDispatched runs the shell selector and returns the first id it would build ("DONE" when the backlog is drained).
func firstDispatched(t *testing.T, root string) string {
	t.Helper()
	cmd := exec.Command("bash", "scripts/loop-next.sh", "demo")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("loop-next.sh: %v", err)
	}
	lines := strings.Fields(strings.TrimSpace(string(out)))
	if len(lines) == 0 {
		t.Fatal("selector printed nothing")
	}
	return lines[0]
}

// difficultyOf reads the [dN] marker off the backlog line carrying id.
func difficultyOf(t *testing.T, backlog, id string) (int, bool) {
	t.Helper()
	for line := range strings.SplitSeq(backlog, "\n") {
		if strings.Contains(line, "`"+id+"`") {
			return router.DifficultyMarker(line)
		}
	}
	return 0, false
}

// TestSelectorParityOnNeedsGating is the invariant's negative control, and it is the case that had already drifted.
// `t01` is gated on an unbuilt dependency: the Go side skips it and routes on `t02`'s d5, so if the shell dispatches `t01` the cycle builds a d1 ticket on an opus route and nobody sees it.
func TestSelectorParityOnNeedsGating(t *testing.T) {
	backlog := "# backlog\n\n" +
		"- [ ] `t01` [d1] a small fix that depends on unfinished work (needs: `t99`)\n" +
		"- [ ] `t02` [d5] the hard one\n"
	root := renderSelector(t, backlog, "# built\n")

	shellID := firstDispatched(t, root)
	shellDiff, ok := difficultyOf(t, backlog, shellID)
	if !ok {
		t.Fatalf("dispatched %q carries no [dN] marker", shellID)
	}
	goDiff, goOK := router.TopTicketDifficulty(filepath.Join(root, "docs", "demo", "backlog.md"), filepath.Join(root, "docs", "demo", "built.md"))
	if !goOK {
		t.Fatal("router.TopTicketDifficulty found no eligible ticket where the shell selector dispatched one")
	}
	if shellDiff != goDiff {
		t.Fatalf("selector drift: shell dispatches %q (d%d) but routing keys on d%d — the cycle would build one ticket at another's price", shellID, shellDiff, goDiff)
	}
}

// TestSelectorParityOnBuiltLedger pins the agreement that already held, so a fix to the gating case cannot quietly break the ordinary one.
func TestSelectorParityOnBuiltLedger(t *testing.T) {
	backlog := "# backlog\n\n" +
		"- [ ] `t01` [d2] already shipped, ledgered in built.md\n" +
		"- [ ] `t02` [d4] the next real one\n"
	root := renderSelector(t, backlog, "# built\n\n- `t01` (abc1234) shipped\n")

	shellID := firstDispatched(t, root)
	if shellID != "t02" {
		t.Fatalf("shell selector dispatched %q, want t02 (t01 is in built.md)", shellID)
	}
	shellDiff, _ := difficultyOf(t, backlog, shellID)
	goDiff, ok := router.TopTicketDifficulty(filepath.Join(root, "docs", "demo", "backlog.md"), filepath.Join(root, "docs", "demo", "built.md"))
	if !ok || shellDiff != goDiff {
		t.Fatalf("selector drift on the built-ledger path: shell d%d, routing d%d (ok=%v)", shellDiff, goDiff, ok)
	}
}
