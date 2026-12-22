package loop

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGit records every git call and scripts the read-only answers init needs (branch existence, current branch, remote/origin presence, path existence). It never shells to git or touches a real repo. Defaults model the common case: target IS a work tree, already on the requested branch, no origin, no remote branch, review worktree path absent.
type fakeGit struct {
	notWorkTree     bool
	curBranch       string          // "" -> report the requested branch (on-branch); set to force a mismatch
	curBranchFailed bool            // currentBranch returns ok=false
	localBranches   map[string]bool // refs/heads/<b>
	remoteBranches  map[string]bool // refs/remotes/origin/<b>
	hasOriginFlag   bool
	existingPaths   map[string]bool // pathExists answers (worktree guard)
	commits         int             // commitsSince answer
	dirty           bool            // isDirty answer
	staged          map[string]bool // dir -> hasStagedChanges answer (default true so a commit fires)

	calls []string // ordered log of "verb dir args..." for assertions
}

func (g *fakeGit) log(parts ...string) { g.calls = append(g.calls, strings.Join(parts, " ")) }

func (g *fakeGit) isWorkTree(dir string) bool { g.log("isWorkTree", dir); return !g.notWorkTree }

func (g *fakeGit) currentBranch(dir string) (string, bool) {
	g.log("currentBranch", dir)
	if g.curBranchFailed {
		return "", false
	}
	return g.curBranch, true
}

func (g *fakeGit) hasLocalBranch(dir, b string) bool {
	g.log("hasLocalBranch", dir, b)
	return g.localBranches[b]
}

func (g *fakeGit) hasRemoteBranch(dir, b string) bool {
	g.log("hasRemoteBranch", dir, b)
	return g.remoteBranches[b]
}

func (g *fakeGit) createBranch(dir, b string) error {
	g.log("createBranch", dir, b)
	if g.localBranches == nil {
		g.localBranches = map[string]bool{}
	}
	g.localBranches[b] = true
	return nil
}

func (g *fakeGit) hasOrigin(dir string) bool { g.log("hasOrigin", dir); return g.hasOriginFlag }

func (g *fakeGit) pathExists(p string) bool { g.log("pathExists", p); return g.existingPaths[p] }

// commits/dirty are the cockpit's "is this cycle landing anything" probes.
func (g *fakeGit) commitsSince(dir, since string) int {
	g.log("commitsSince", dir, since)
	return g.commits
}
func (g *fakeGit) isDirty(dir string) bool { g.log("isDirty", dir); return g.dirty }

func (g *fakeGit) addPaths(dir string, paths ...string) error {
	g.log("addPaths", dir, strings.Join(paths, ","))
	return nil
}

func (g *fakeGit) hasStagedChanges(dir string) bool {
	g.log("hasStagedChanges", dir)
	if g.staged == nil {
		return true // default: something to commit
	}
	return g.staged[dir]
}

func (g *fakeGit) commit(dir, msg string) error { g.log("commit", dir, msg); return nil }

func (g *fakeGit) pushUpstream(dir, b string) error { g.log("pushUpstream", dir, b); return nil }

func (g *fakeGit) worktreeAdd(dir, b, path, base string) error {
	g.log("worktreeAdd", dir, b, path, base)
	return nil
}

func (g *fakeGit) allowPushToCheckedOut(dir string) error {
	g.log("allowPushToCheckedOut", dir)
	return nil
}

func (g *fakeGit) called(verb string) bool {
	for _, c := range g.calls {
		if strings.HasPrefix(c, verb+" ") || c == verb {
			return true
		}
	}
	return false
}

// --- argument parsing / validation ------------------------------------------

func TestParseInitArgs(t *testing.T) {
	t.Run("no name is usage", func(t *testing.T) {
		if _, err := parseInitArgs(nil); err == nil {
			t.Fatal("want usage error, got nil")
		} else if _, ok := err.(initUsageErr); !ok {
			t.Errorf("err = %v, want initUsageErr", err)
		}
	})
	t.Run("name starting with dash is usage", func(t *testing.T) {
		if _, err := parseInitArgs([]string{"--target"}); err == nil {
			t.Fatal("want usage error")
		} else if _, ok := err.(initUsageErr); !ok {
			t.Errorf("err = %v, want initUsageErr", err)
		}
	})
	t.Run("unknown flag dies", func(t *testing.T) {
		_, err := parseInitArgs([]string{"feat", "--nope"})
		if de, ok := err.(initDieErr); !ok || !strings.Contains(de.msg, "unknown arg: --nope") {
			t.Errorf("err = %v, want initDieErr(unknown arg)", err)
		}
	})
	t.Run("flags parse with defaults", func(t *testing.T) {
		o, err := parseInitArgs([]string{"feat", "--target", "/t", "--branch", "b", "--source", "/s"})
		if err != nil {
			t.Fatal(err)
		}
		if o.Name != "feat" || o.Target != "/t" || o.Branch != "b" || o.Source != "/s" {
			t.Errorf("opts = %+v", o)
		}
		if o.Force || o.DryRun {
			t.Errorf("force/dry defaults should be false: %+v", o)
		}
	})
	t.Run("force and dry-run booleans", func(t *testing.T) {
		o, _ := parseInitArgs([]string{"feat", "--force", "--dry-run"})
		if !o.Force || !o.DryRun {
			t.Errorf("opts = %+v", o)
		}
	})
	t.Run("trailing flag with no value is empty (bash ${2:-})", func(t *testing.T) {
		o, err := parseInitArgs([]string{"feat", "--branch"})
		if err != nil {
			t.Fatal(err)
		}
		if o.Branch != "" {
			t.Errorf("Branch = %q, want empty", o.Branch)
		}
	})
}

func TestInitMissingRequiredFlags(t *testing.T) {
	for _, args := range [][]string{
		{"feat"},                          // no target, no branch
		{"feat", "--branch", "b"},         // no target
		{"feat", "--target", "/does/not"}, // no branch (target also invalid but flags check first)
	} {
		app, _, _ := newTestApp(t, stoppedProber{})
		err := app.Init(args)
		if ee, ok := err.(ExitError); !ok || ee.Code != 2 {
			t.Errorf("Init(%v) err = %v, want ExitError{2}", args, err)
		}
	}
}

func TestInitTargetNotDir(t *testing.T) {
	app, _, _ := newTestApp(t, stoppedProber{})
	err := app.Init([]string{"feat", "--target", "/no/such/dir", "--branch", "b"})
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("err = %v, want ExitError{1}", err)
	}
}

func TestInitTargetNotWorkTree(t *testing.T) {
	app, _, _ := newTestApp(t, stoppedProber{})
	target := t.TempDir()
	app.Git = &fakeGit{notWorkTree: true}
	err := app.Init([]string{"feat", "--target", target, "--branch", "b"})
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("err = %v, want ExitError{1}", err)
	}
}

func TestInitForceGuard(t *testing.T) {
	app, _, home := newTestApp(t, stoppedProber{})
	target := t.TempDir()
	// Pre-existing loop config -> refuse without --force.
	seedLoop(t, home, "feat", "TARGET=\"/t\"\n")
	app.Git = &fakeGit{}
	err := app.Init([]string{"feat", "--target", target, "--branch", "feat"})
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("without --force err = %v, want ExitError{1}", err)
	}
}

// --- derivation ---------------------------------------------------------------

func TestDeriveInit(t *testing.T) {
	o, _ := parseInitArgs([]string{"my-cool-feature", "--target", "/x/app", "--branch", "feat"})
	d := deriveInit(o, "/x/app", "")
	if d.Docs != "my-cool-feature" {
		t.Errorf("Docs default = %q, want my-cool-feature", d.Docs)
	}
	if d.Label != "MyCoolFeature" {
		t.Errorf("Label default = %q, want MyCoolFeature", d.Label)
	}
	if d.SourceLine != "" {
		t.Errorf("SourceLine = %q, want empty (no source)", d.SourceLine)
	}
}

func TestDeriveInitWithSourceAndOverrides(t *testing.T) {
	o, _ := parseInitArgs([]string{"feat", "--target", "/x/app", "--branch", "b", "--label", "Custom", "--docs", "sub"})
	d := deriveInit(o, "/x/app", "/ref/src")
	if d.Label != "Custom" {
		t.Errorf("Label override = %q", d.Label)
	}
	if d.Docs != "sub" {
		t.Errorf("Docs override = %q", d.Docs)
	}
	if d.SourceLine != " PORT FROM (read-only): /ref/src." {
		t.Errorf("SourceLine = %q", d.SourceLine)
	}
}

func TestTitleCaseName(t *testing.T) {
	cases := map[string]string{
		"feature":         "Feature",
		"my-cool-feature": "MyCoolFeature",
		"a":               "A",
		"already-Title":   "AlreadyTitle",
		"x2-y3":           "X2Y3",
	}
	for in, want := range cases {
		if got := titleCaseName(in); got != want {
			t.Errorf("titleCaseName(%q) = %q, want %q", in, got, want)
		}
	}
}

// --- template rendering (golden) ---------------------------------------------

func goldenVars() loopVars {
	return loopVars{
		Name:       "feat",
		Label:      "Feat",
		Target:     "/x/app",
		Branch:     "feat",
		Source:     "/ref/src",
		Docs:       "feat",
		SourceLine: " PORT FROM (read-only): /ref/src.",
	}
}

func TestRenderBuilderLoop(t *testing.T) {
	v := goldenVars()
	got, err := v.render("builder.loop.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	want := `# loopctl config — Feat builder (KIND=runner). Generated by ` + "`" + `loopctl init` + "`" + `.
NAME="Feat"
KIND=runner
# PROVIDER=codex runs cycles on ` + "`" + `codex exec` + "`" + ` instead of ` + "`" + `claude -p` + "`" + ` (ledgers $0, no USD budgets — see README). Omitted here means claude.
TARGET="/x/app"
BRANCH="feat"
SOURCE="/ref/src"
DOCS="docs/feat"
LOG="/x/app/.backups/feat.log"
# 24h, so in practice off: killing a big group mid-way loses its reasoning. Kept non-zero so a hung cycle still dies eventually.
# It needs ` + "`" + `timeout` + "`" + ` or ` + "`" + `gtimeout` + "`" + ` (GNU coreutils) on PATH; without one there is no per-cycle limit.
CYCLE_TIMEOUT=86400
DEFAULT_MAX=100000

# Spending caps in USD, off until you uncomment them. The first stops one cycle, the second pauses the loop when its lifetime total gets there.
# CYCLE_BUDGET_USD=5
# LOOP_BUDGET_USD=50

# A cycle decides what the work IS and answers for the gate, so it runs on a strong model: a wrong decision made cheaply costs more than it saves.
MODEL="opus"
`
	if got != want {
		t.Errorf("builder.loop mismatch\n got:\n%s\nwant:\n%s", got, want)
	}
}

// TestScaffoldedLoopRunsStrong: the scaffold pins the cycle to a strong model and ships no table that routes it down.
func TestScaffoldedLoopRunsStrong(t *testing.T) {
	got, err := goldenVars().render("builder.loop.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `MODEL="opus"`) {
		t.Error("the cycle model is not pinned strong; a main thread routed down decides wrongly, confidently")
	}
	// The table may vary EFFORT but must never drop the cycle to a cheaper model — savings come from delegation inside the cycle, not from running the decision-maker cheap.
	for _, cheap := range []string{":haiku", ":sonnet", ":fable"} {
		if strings.Contains(got, "ROUTES=") && strings.Contains(strings.SplitN(got, "ROUTES=", 2)[1], cheap) {
			t.Errorf("cycle route table routes down to %s — that is the delegation table, not the cycle table", cheap)
		}
	}
}

func TestRenderNoUnsubstitutedTokens(t *testing.T) {
	v := goldenVars()
	for _, name := range []string{
		"builder.loop.tmpl", "builder.prompt.tmpl",
		"spec.md.tmpl", "backlog.md.tmpl", "built.md.tmpl", "loop-next.sh.tmpl",
		"docs-slice.sh.tmpl",
	} {
		got, err := v.render(name)
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		if strings.Contains(got, "{{") || strings.Contains(got, "}}") {
			t.Errorf("%s still has an unsubstituted token:\n%s", name, got)
		}
	}
}

func TestInitDryRun(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	target := t.TempDir()
	app.Git = &fakeGit{}
	err := app.Init([]string{"feat", "--target", target, "--branch", "feat", "--dry-run"})
	if err != nil {
		t.Fatalf("dry-run err = %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "init plan:") {
		t.Errorf("plan header missing:\n%s", out)
	}
	if !strings.Contains(out, "=== loops/feat.loop ===") {
		t.Errorf("dry-run should print the rendered loop:\n%s", out)
	}
	if strings.Contains(out, "feat-review") {
		t.Errorf("dry-run still scaffolds a reviewer loop; review is in-cycle now:\n%s", out)
	}
	if !strings.Contains(out, "(dry-run: no files written, no git changes)") {
		t.Errorf("dry-run footer missing:\n%s", out)
	}
	// Nothing written.
	if fileExists(filepath.Join(home, "loops", "feat.loop")) {
		t.Error("dry-run wrote a loop config")
	}
	if g := app.Git.(*fakeGit); g.called("commit") {
		t.Error("dry-run made git changes")
	}
}

// --- full happy path ----------------------------------------------------------

func TestInitFullScaffold(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	target := t.TempDir()
	g := &fakeGit{curBranch: "feat"}
	app.Git = g

	err := app.Init([]string{"feat", "--target", target, "--branch", "feat"})
	if err != nil {
		t.Fatalf("Init err = %v\nout:\n%s", err, buf.String())
	}

	// ONE loop, config + prompt. A `<name>-review` loop is exactly what must NOT appear: review is a blocking step inside this loop's cycle now, not a second loop with its own orientation cost, account and ticket queue.
	for _, f := range []string{"feat.loop", "feat.prompt"} {
		if !fileExists(filepath.Join(home, "loops", f)) {
			t.Errorf("missing loop config %s", f)
		}
	}
	for _, f := range []string{"feat-review.loop", "feat-review.prompt"} {
		if fileExists(filepath.Join(home, "loops", f)) {
			t.Errorf("scaffolded %s — init must not create an independent reviewer loop", f)
		}
	}
	// Docs seeded on the target.
	for _, f := range []string{"spec.md", "backlog.md", "built.md"} {
		if !fileExists(filepath.Join(target, "docs", "feat", f)) {
			t.Errorf("missing doc docs/feat/%s", f)
		}
	}
	// Both cycle scripts present and executable.
	for _, name := range []string{"loop-next.sh", "docs-slice.sh"} {
		info, err := os.Stat(filepath.Join(target, "scripts", name))
		if err != nil {
			t.Fatalf("%s missing: %v", name, err)
		}
		if info.Mode().Perm()&0o100 == 0 {
			t.Errorf("%s not executable: mode %v", name, info.Mode())
		}
	}
	if !g.called("commit") {
		t.Error("no commit made")
	}
	if !strings.Contains(buf.String(), "loop 'feat' ready.") {
		t.Errorf("summary missing:\n%s", buf.String())
	}
}

func TestInitWrongBranchDies(t *testing.T) {
	app, _, _ := newTestApp(t, stoppedProber{})
	target := t.TempDir()
	// hasLocalBranch true (so no create), but current branch differs -> die.
	app.Git = &fakeGit{
		curBranch:     "main",
		localBranches: map[string]bool{"feat": true},
	}
	err := app.Init([]string{"feat", "--target", target, "--branch", "feat"})
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("wrong-branch err = %v, want ExitError{1}", err)
	}
}

// --- the grouping rule ---------------------------------------------------------------------

// scaffoldPair renders a full pair into a temp target and returns (target, home). Shared by the selector tests below, which run the REAL rendered loop-next.sh rather than a copy of its logic — a test against a reimplementation of the script would pass while the shipped script was broken.
func scaffoldLoop(t *testing.T) (string, string) {
	t.Helper()
	app, buf, home := newTestApp(t, stoppedProber{})
	target := t.TempDir()
	reviewTarget := filepath.Join(filepath.Dir(target), filepath.Base(target)+"-review")
	g := &fakeGit{curBranch: "feat"}
	app.Git = g
	if err := os.MkdirAll(reviewTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	g.existingPaths = map[string]bool{}
	if err := app.Init([]string{"feat", "--target", target, "--branch", "feat"}); err != nil {
		t.Fatalf("Init err = %v\n%s", err, buf.String())
	}
	return target, home
}

// runSelector writes a backlog + built ledger and returns what the shipped script dispatches.
func runSelector(t *testing.T, target, backlog, built string) []string {
	t.Helper()
	docs := filepath.Join(target, "docs", "feat")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"backlog.md": backlog, "built.md": built} {
		if err := os.WriteFile(filepath.Join(docs, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// loop-next.sh resolves paths via `git rev-parse --show-toplevel`, so the target must be a repo.
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qm", "seed"}} {
		c := exec.Command("git", args...)
		c.Dir = target
		_ = c.Run()
	}
	// The script resolves its paths from `git rev-parse --show-toplevel`, which follows the PROCESS cwd — without this it reads loopctl's own tree and always answers DONE.
	cmd := exec.Command("bash", filepath.Join(target, "scripts", "loop-next.sh"), "feat")
	cmd.Dir = target
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("loop-next.sh: %v", err)
	}
	var ids []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			ids = append(ids, l)
		}
	}
	return ids
}

// TestSelectorDispatchesAGroup is the grouping rule itself: a cycle's cost is orientation, so the selector must hand over several tickets at once. One-ticket-per-cycle is the failure this exists to prevent.
func TestSelectorDispatchesAGroup(t *testing.T) {
	target, _ := scaffoldLoop(t)
	backlog := "- [ ] `a-one` — first\n- [ ] `b-two` — second\n- [ ] `c-three` — third\n- [ ] `d-four` — fourth\n"
	got := runSelector(t, target, backlog, "")
	if len(got) < 2 {
		t.Fatalf("selector dispatched %d id(s) %v — grouping is mandatory, not optional", len(got), got)
	}
	if got[0] != "a-one" {
		t.Errorf("group must start at the top of the backlog, got %v", got)
	}
}

// TestSelectorStopsBeforeHuge pins the one exception. A HUGE ticket fills a cycle by itself, so the batch must stop BEFORE it rather than swallow it into a group.
func TestSelectorStopsBeforeHuge(t *testing.T) {
	target, _ := scaffoldLoop(t)
	backlog := "- [ ] `a-one` — first\n- [ ] `b-huge` — HUGE, a whole cycle on its own\n- [ ] `c-three` — third\n"
	got := runSelector(t, target, backlog, "")
	for _, id := range got {
		if id == "b-huge" && len(got) > 1 {
			t.Fatalf("HUGE ticket was batched with others: %v", got)
		}
	}
	if len(got) != 1 || got[0] != "a-one" {
		t.Errorf("expected the batch to stop before the HUGE ticket, got %v", got)
	}
}

// TestSelectorDispatchesHugeAlone: when the HUGE ticket is next in line it still goes out, by itself.
// Stopping before it unconditionally would deadlock the backlog on that ticket forever.
func TestSelectorDispatchesHugeAlone(t *testing.T) {
	target, _ := scaffoldLoop(t)
	backlog := "- [ ] `a-huge` — HUGE, first in line\n- [ ] `b-two` — second\n"
	got := runSelector(t, target, backlog, "")
	if len(got) != 1 || got[0] != "a-huge" {
		t.Fatalf("a HUGE ticket at the head must dispatch alone, got %v", got)
	}
}

// TestSelectorSkipsBuiltIds guards the ledger contract: a group's members are named in ONE built.md line, and the selector greps by literal id. If that lookup breaks, finished work is redispatched.
func TestSelectorSkipsBuiltIds(t *testing.T) {
	target, _ := scaffoldLoop(t)
	backlog := "- [ ] `a-one` — first\n- [ ] `b-two` — second\n"
	got := runSelector(t, target, backlog, "- grp-01 abc123 — done (closed: `a-one`)\n")
	for _, id := range got {
		if id == "a-one" {
			t.Fatalf("redispatched an id already named in built.md: %v", got)
		}
	}
}

// TestSelectorSkipsBuiltIdsInALongLedger needs a ledger bigger than a pipe's buffer: a lookup that pipes the ids into `grep -q` then fails every time, and only now and then with a short one.
func TestSelectorSkipsBuiltIdsInALongLedger(t *testing.T) {
	target, _ := scaffoldLoop(t)
	var built strings.Builder
	built.WriteString("- grp-01 abc123 — done (closed: `a-one`)\n")
	for i := range 20000 {
		fmt.Fprintf(&built, "- grp-%d abc123 — done (closed: `older-ticket-%d`)\n", i, i)
	}
	got := runSelector(t, target, "- [ ] `a-one` — first\n- [ ] `b-two` — second\n", built.String())
	if len(got) != 1 || got[0] != "b-two" {
		t.Fatalf("got %v, want only the ticket that is not in built.md", got)
	}
}

// TestReviewIsInCycleAndFilesNoTickets pins the CONTRACT the prompt encodes since review stopped being its own loop: the cycle that builds a group also audits it, the audit BLOCKS the queue, it repairs what it finds, and it never files a review ticket. A template edit that drops any half fails silently — the loop keeps running and simply stops reviewing.
func TestReviewIsInCycleAndFilesNoTickets(t *testing.T) {
	_, home := scaffoldLoop(t)
	builder := readFileString(t, filepath.Join(home, "loops", "feat.prompt"))

	for _, want := range []string{"REVIEW GATE", "BLOCKING", "FIX WHAT YOU FOUND", "review.md"} {
		if !strings.Contains(builder, want) {
			t.Errorf("prompt lost %q — the group would ship unreviewed", want)
		}
	}
	if !strings.Contains(builder, "NEVER open a ticket") {
		t.Error("prompt lost the no-tickets rule; a review queue grows without bound")
	}
	if strings.Contains(builder, "feat-review") {
		t.Error("prompt still refers to a reviewer loop/branch")
	}
	if fileExists(filepath.Join(home, "loops", "feat-review.prompt")) {
		t.Error("a reviewer loop was scaffolded")
	}
}

func readFileString(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

// TestBuilderMayDelegateDown pins the cost strategy: a strong main thread is allowed to hand bulk, mechanically-specified work to `router run`, which routes each step by its own [dN]. Without this the loop pays top-tier rates for every mechanical edit. The guardrails matter as much as the permission — delegated output is a lead, not evidence — so pin those too.
func TestBuilderMayDelegateDown(t *testing.T) {
	got, err := goldenVars().render("builder.prompt.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"router run",             // the mechanism
		"-routes",                // routed per step, not one model for the lot
		"-gate",                  // the delegated run is still gated
		"-budget-usd",            // and capped
		"YOU REMAIN ACCOUNTABLE", // the builder still verifies and ledgers it
		"KEEP ON THIS THREAD",    // judgement work is not delegable
	} {
		if !strings.Contains(got, want) {
			t.Errorf("builder prompt lost %q from the delegation strategy", want)
		}
	}
}

// TestCyclesCommitIncrementally pins the survive-a-kill half. A cycle that saves one commit for the end loses everything when it is cut off; per-step commits cap the loss at the current step.
func TestCyclesCommitIncrementally(t *testing.T) {
	for _, tmpl := range []string{"builder.prompt.tmpl"} {
		got, err := goldenVars().render(tmpl)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "COMMIT AS YOU GO") {
			t.Errorf("%s lost the incremental-commit rule; a killed cycle would lose all its work", tmpl)
		}
	}
}
