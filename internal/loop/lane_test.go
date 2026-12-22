package loop

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// laneProber reports one pid per argv line, so a test can model "the serial runner plus two lanes" exactly as pgrep + ps would see it.
type laneProber struct{ cmds map[int]string }

func (p laneProber) matchPIDs(string) []int {
	pids := make([]int, 0, len(p.cmds))
	for pid := range p.cmds {
		pids = append(pids, pid)
	}
	return pids
}
func (p laneProber) ppidOf(int) (int, bool)            { return 1, true }
func (p laneProber) stateOf(int) string                { return "S" }
func (p laneProber) childPIDs(int) []int               { return nil }
func (p laneProber) cmdOf(pid int) string              { return p.cmds[pid] }
func (p laneProber) etimeOf(int) (time.Duration, bool) { return 0, false }

func laneTestCfg(target string) Config {
	return Config{
		Key: "parser", Kind: "runner", Target: target, Branch: "parser",
		Docs: "docs/parser", Log: target + "/.backups/parser.log",
		Progress: target + "/docs/parser", Built: target + "/docs/parser/built.md",
		Pat: `loop-runner parser `, DefaultMax: 100,
	}
}

// TestLaneConfigIsolatesTreeButNotTheLedger pins the split that makes a lane both safe and reportable: its own worktree, branch, log and docs — but the LOOP's usage ledger, so one loop keeps one lifetime spend however many lanes ran.
func TestLaneConfigIsolatesTreeButNotTheLedger(t *testing.T) {
	c := laneTestCfg("/repo/acme")
	lane := LaneConfig(c, "grp-03")

	if lane.Target != "/repo/acme-grp-03" {
		t.Errorf("Target = %q", lane.Target)
	}
	if lane.Branch != "parser-grp-03" {
		t.Errorf("Branch = %q", lane.Branch)
	}
	if lane.Log != "/repo/acme/.backups/parser-grp-03.log" {
		t.Errorf("Log = %q — a lane sharing the loop's log interleaves lines with the serial runner", lane.Log)
	}
	// Docs re-root into the worktree: the lane reads and writes ITS OWN copies.
	if lane.Built != "/repo/acme-grp-03/docs/parser/built.md" {
		t.Errorf("Built = %q", lane.Built)
	}
	if lane.Progress != "/repo/acme-grp-03/docs/parser" {
		t.Errorf("Progress = %q", lane.Progress)
	}
	// The serial config must be untouched — LaneConfig takes a copy.
	if c.Target != "/repo/acme" || c.Branch != "parser" {
		t.Error("LaneConfig mutated the loop's own config")
	}
}

// TestLaneGateRefusals: parallel work is opt-in, and half of the opt-in is a usage error rather than a silent fallback to serial — a second full runner on the loop's own tree means two cycles sharing one git index.
func TestLaneGateRefusals(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"only without parallel", []string{"--only", "grp-03"}, "needs --parallel"},
		{"parallel without only", []string{"--parallel"}, "needs --only"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app, buf, home := newTestApp(t, stoppedProber{})
			target := t.TempDir()
			seedLoop(t, home, "parser", "KIND=runner\nTARGET=\""+target+"\"\n")
			c, err := app.Reg.Load("parser", "")
			if err != nil {
				t.Fatal(err)
			}
			err = app.Start(c, tt.args)
			if ee, ok := err.(ExitError); !ok || ee.Code != 2 {
				t.Fatalf("err = %v, want ExitError{2}", err)
			}
			if !strings.Contains(buf.String(), tt.want) {
				t.Errorf("message = %q, want it to mention %q", buf.String(), tt.want)
			}
			if ctl := app.Ctl.(*fakeController); len(ctl.launches) != 0 {
				t.Error("a refused lane still launched a process")
			}
		})
	}
}

// TestSerialStartIsUnchangedWithoutParallel is the plan's first bar: with no lane flags, nothing about the launch changes — same argv, same dir, no worktree, no lane suffixes.
func TestSerialStartIsUnchangedWithoutParallel(t *testing.T) {
	app, _, home := newTestApp(t, stoppedProber{})
	target := t.TempDir()
	seedLoop(t, home, "parser", "KIND=runner\nTARGET=\""+target+"\"\nDOCS=\"docs/parser\"\n")
	g := &fakeGit{}
	app.Git = g
	c, _ := app.Reg.Load("parser", "")

	_ = app.Start(c, []string{"25"})

	ctl := app.Ctl.(*fakeController)
	if len(ctl.launches) != 1 {
		t.Fatalf("launches = %d, want 1", len(ctl.launches))
	}
	want := []string{filepath.Join(app.Reg.Home, "loop-runner"), "parser", "25"}
	got := ctl.launches[0].argv
	if len(got) != len(want) {
		t.Fatalf("argv = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("argv = %v, want %v", got, want)
		}
	}
	if g.called("worktreeAdd") {
		t.Error("a serial start created a worktree")
	}
}

// TestLaneStartSpawnsPinnedWorktreeRunner: the lane gets its own worktree off the loop's branch, and the argv keeps `loop-runner <name> <max>` first (process patterns are space-anchored) with the lane flags appended.
func TestLaneStartSpawnsPinnedWorktreeRunner(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	target := t.TempDir()
	seedLoop(t, home, "parser", "KIND=runner\nTARGET=\""+target+"\"\nBRANCH=\"parser\"\nDOCS=\"docs/parser\"\nDEFAULT_MAX=100\n")
	g := &fakeGit{existingPaths: map[string]bool{}} // lane worktree absent -> must be created
	app.Git = g
	c, _ := app.Reg.Load("parser", "")

	_ = app.Start(c, []string{"--parallel", "--only", "grp-03"})

	ctl := app.Ctl.(*fakeController)
	if len(ctl.launches) != 1 {
		t.Fatalf("launches = %d, want 1: %s", len(ctl.launches), buf.String())
	}
	argv := strings.Join(ctl.launches[0].argv, " ")
	if !strings.Contains(argv, "loop-runner parser 100 --parallel --only grp-03") {
		t.Errorf("argv = %q — the lane flags must trail the unchanged serial argv", argv)
	}
	if !g.called("worktreeAdd") {
		t.Errorf("no worktree created; without one, two lanes share a git index and `git add -A` stages each other's work. calls: %v", g.calls)
	}
	// The lane's log, not the loop's, or the two interleave.
	if lp := ctl.launches[0].logPath; !strings.HasSuffix(lp, "parser-grp-03.log") {
		t.Errorf("log = %q, want the lane's own file", lp)
	}
}

// TestLanePatMatchesOnlyItsOwnLane is what lets a second lane start while the first is up: the loop's pattern matches every lane (so `stop` stops them all), the lane pattern matches exactly one.
func TestLanePatMatchesOnlyItsOwnLane(t *testing.T) {
	c := laneTestCfg("/repo/x")
	pat := LanePat(c, "grp-03")
	for _, tt := range []struct {
		argv string
		want bool
	}{
		{"loop-runner parser 100 --parallel --only grp-03", true},
		{"loop-runner parser 100 --parallel --only grp-04", false},
		{"loop-runner parser 100", false},
		// Prefix collision: grp-03x must not satisfy the grp-03 lane's guard.
		{"loop-runner parser 100 --parallel --only grp-03x", false},
	} {
		if got := matchedBy(pat, tt.argv); got != tt.want {
			t.Errorf("LanePat(%q) against %q = %v, want %v", "grp-03", tt.argv, got, tt.want)
		}
	}
}

// TestProbeSerialIgnoresLanes: the loop's own pattern matches lanes too, so without this the serial runner could never start alongside its own lanes, and status would call a lane-only loop "running".
func TestProbeSerialIgnoresLanes(t *testing.T) {
	pr := laneProber{cmds: map[int]string{
		4001: "loop-runner parser 100 --parallel --only grp-03",
		4002: "loop-runner parser 100 --profile work --parallel --only grp-04",
	}}
	if pid, running := probeSerial(pr, `loop-runner parser `); running {
		t.Errorf("probeSerial saw a lane as the serial runner (pid %d)", pid)
	}
	pr.cmds[4000] = "loop-runner parser 100"
	pid, running := probeSerial(pr, `loop-runner parser `)
	if !running || pid != 4000 {
		t.Errorf("probeSerial = (%d, %v), want (4000, true)", pid, running)
	}
	lanes := probeLanes(pr, `loop-runner parser `)
	if len(lanes["grp-03"]) != 1 || len(lanes["grp-04"]) != 1 || len(lanes[""]) != 1 {
		t.Errorf("probeLanes = %v, want one pid each for serial/grp-03/grp-04", lanes)
	}
}

// TestStatusListsLiveLanes: `loopctl <loop> status` stays the one command that answers "how is it doing", lanes included, without a registry file that could outlive a dead lane.
func TestStatusListsLiveLanes(t *testing.T) {
	target := filepath.Join(t.TempDir(), "repo")
	writeFile(t, filepath.Join(target, "docs", "parser", "built.md"), "- t1 shipped\n")
	writeFile(t, filepath.Join(target+"-grp-03", "docs", "parser", "built.md"), "- m1 shipped\n- m2 shipped\n")

	pr := laneProber{cmds: map[int]string{
		5000: "loop-runner parser 100",
		5001: "loop-runner parser 100 --profile work --parallel --only grp-03",
	}}
	app, buf, home := newTestApp(t, pr)
	seedLoop(t, home, "parser", "KIND=runner\nTARGET=\""+target+"\"\nBRANCH=\"parser\"\nDOCS=\"docs/parser\"\n")
	c, _ := app.Reg.Load("parser", "")

	if err := app.Status(c); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "lane:     grp-03 · parser-grp-03 · 2 shipped") {
		t.Errorf("status did not report the live lane:\n%s", out)
	}
	if strings.Count(out, "lane:") != 1 {
		t.Errorf("expected exactly one lane line:\n%s", out)
	}
}

// matchedBy reports whether pat (a pgrep -f ERE) matches argv, using Go's regexp — the same syntax family pgrep uses for the anchors these patterns rely on.
func matchedBy(pat, argv string) bool {
	re, err := regexp.Compile(pat)
	if err != nil {
		return false
	}
	return re.MatchString(argv)
}
