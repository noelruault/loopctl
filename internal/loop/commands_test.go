package loop

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stoppedProber reports nothing running, so state derivation is driven purely by the ledgers/logs — the deterministic path for output tests.
type stoppedProber struct{}

func (stoppedProber) matchPIDs(string) []int            { return nil }
func (stoppedProber) ppidOf(int) (int, bool)            { return 0, false }
func (stoppedProber) stateOf(int) string                { return "" }
func (stoppedProber) childPIDs(int) []int               { return nil }
func (stoppedProber) cmdOf(int) string                  { return "" }
func (stoppedProber) etimeOf(int) (time.Duration, bool) { return 0, false }

// newTestApp builds an App over a temp home with an injected prober and a captured output buffer.
func newTestApp(t *testing.T, pr prober) (*App, *bytes.Buffer, string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "loopctl")
	if err := os.MkdirAll(filepath.Join(home, "loops"), 0o755); err != nil {
		t.Fatal(err)
	}
	buf := &bytes.Buffer{}
	// A no-op controller keeps read/archive tests from ever touching a real process; control tests swap in a recording fakeController. A fake git runner keeps init dispatch off real git; init tests swap in a scripted one.
	app := &App{Reg: NewRegistry(home), Prober: pr, Ctl: &fakeController{}, Git: &fakeGit{}, Out: buf}
	return app, buf, home
}

func seedLoop(t *testing.T, home, key, body string) {
	t.Helper()
	writeFile(t, filepath.Join(home, "loops", key+".loop"), body)
}

func TestListLoopsFilenameOrdering(t *testing.T) {
	// Reproduces the bash `ls *.loop` quirk: '-' (0x2d) < '.' (0x2e), so
	// "app-review.loop" sorts before "app.loop".
	app, _, home := newTestApp(t, stoppedProber{})
	seedLoop(t, home, "app", "TARGET=\"/t\"\n")
	seedLoop(t, home, "app-review", "TARGET=\"/t\"\n")
	loops, _ := app.Reg.ListLoops()
	if len(loops) != 2 || loops[0] != "app-review" || loops[1] != "app" {
		t.Errorf("ordering = %v, want [app-review app]", loops)
	}
}

func TestArchiveUnarchiveRoundtrip(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})

	// Fake target repo with a ledger so archive keeps the log/ledger intact.
	target := filepath.Join(t.TempDir(), "repo")
	writeFile(t, filepath.Join(target, "docs", "built.md"), "- a\n- b\n")

	body := "NAME=\"Mine\"\nKIND=runner\nTARGET=\"" + target + "\"\nDOCS=\"docs\"\n"
	seedLoop(t, home, "mine", body)
	// Companion files that must move with the config.
	writeFile(t, filepath.Join(home, "loops", "mine.prompt"), "prompt body\n")
	writeFile(t, filepath.Join(home, "loops", "mine.persona"), "persona body\n")
	// DEFAULT points at the loop we archive -> must be cleared.
	writeFile(t, filepath.Join(home, "loops", "DEFAULT"), "mine\n")

	c, err := app.Reg.Load("mine", "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := app.Archive(c); err != nil {
		t.Fatalf("Archive: %v", err)
	}

	// Config trio moved into archived/.
	for _, suf := range []string{".loop", ".prompt", ".persona"} {
		if fileExists(filepath.Join(home, "loops", "mine"+suf)) {
			t.Errorf("mine%s still in loops/ after archive", suf)
		}
		if !fileExists(filepath.Join(home, "loops", "archived", "mine"+suf)) {
			t.Errorf("mine%s missing from archived/ after archive", suf)
		}
	}
	// Dangling DEFAULT cleared.
	if fileExists(filepath.Join(home, "loops", "DEFAULT")) {
		t.Error("DEFAULT not cleared after archiving the default loop")
	}
	if !strings.HasPrefix(buf.String(), "archived mine (parked in loops/archived/;") {
		t.Errorf("archive message = %q", buf.String())
	}
	// Unarchive brings everything back.
	buf.Reset()
	if err := app.Unarchive("mine"); err != nil {
		t.Fatalf("Unarchive: %v", err)
	}
	for _, suf := range []string{".loop", ".prompt", ".persona"} {
		if !fileExists(filepath.Join(home, "loops", "mine"+suf)) {
			t.Errorf("mine%s not restored to loops/ after unarchive", suf)
		}
		if fileExists(filepath.Join(home, "loops", "archived", "mine"+suf)) {
			t.Errorf("mine%s still in archived/ after unarchive", suf)
		}
	}
	if !strings.HasPrefix(buf.String(), "unarchived mine —") {
		t.Errorf("unarchive message = %q", buf.String())
	}
}

func TestArchiveNothingToArchive(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	// A config that exists so Load works, but we remove it before Archive to simulate "nothing to move".
	seedLoop(t, home, "ghost", "TARGET=\"/t\"\n")
	c, _ := app.Reg.Load("ghost", "")
	os.Remove(filepath.Join(home, "loops", "ghost.loop"))

	err := app.Archive(c)
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("Archive nothing-to-move err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "nothing to archive for ghost") {
		t.Errorf("message = %q", buf.String())
	}
}

func TestUnarchiveErrors(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})

	// No name.
	if err := app.Unarchive(""); err == nil || err.(ExitError).Code != 2 {
		t.Errorf("Unarchive(\"\") err = %v, want ExitError{2}", err)
	}
	if !strings.Contains(buf.String(), "usage: loopctl unarchive <name>") {
		t.Errorf("no-name message = %q", buf.String())
	}

	// Not archived.
	buf.Reset()
	if err := app.Unarchive("nope"); err == nil || err.(ExitError).Code != 1 {
		t.Errorf("Unarchive(nope) err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "no archived loop 'nope'") {
		t.Errorf("not-archived message = %q", buf.String())
	}

	// Already active: seed both an active and an archived config.
	buf.Reset()
	seedLoop(t, home, "dup", "TARGET=\"/t\"\n")
	writeFile(t, filepath.Join(home, "loops", "archived", "dup.loop"), "TARGET=\"/t\"\n")
	if err := app.Unarchive("dup"); err == nil || err.(ExitError).Code != 1 {
		t.Errorf("Unarchive(dup) err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "'dup' is already active") {
		t.Errorf("already-active message = %q", buf.String())
	}
}

func TestArchiveRefusesWhileRunning(t *testing.T) {
	// A prober that reports a live process for any pattern.
	running := fakeProber{
		matched: []int{100},
		ppid:    map[int]int{100: 1},
		state:   map[int]string{100: "S"},
	}
	app, buf, home := newTestApp(t, running)
	target := filepath.Join(t.TempDir(), "repo")
	seedLoop(t, home, "busy", "TARGET=\""+target+"\"\n")
	c, _ := app.Reg.Load("busy", "")
	err := app.Archive(c)
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("Archive while running err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "busy is running (pid 100) — stop it first") {
		t.Errorf("message = %q", buf.String())
	}
	// The config must NOT have moved.
	if !fileExists(filepath.Join(home, "loops", "busy.loop")) {
		t.Error("busy.loop moved despite running")
	}
}

func TestDispatchPairInitRemoved(t *testing.T) {
	// pair-init is a retired name, so it must be an unknown command: exit 2 and no scaffolding.
	app, _, _ := newTestApp(t, stoppedProber{})
	err := app.Dispatch([]string{"pair-init"})
	if ee, ok := err.(ExitError); !ok || ee.Code != 2 {
		t.Errorf("pair-init dispatch err = %v, want ExitError{2} (unknown command)", err)
	}
}

// TestDispatchRoutesProcessControl checks the dispatch wiring reaches the ported commands (behaviour is covered in control_test.go). A stopped prober makes pause/resume/stop deterministic without touching a real process.
func TestDispatchRoutesProcessControl(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	app.Ctl = &fakeController{}
	seedLoop(t, home, "x", "TARGET=\"/t\"\n")

	// pause on a stopped loop -> "not running." exit 1 (proves it is NOT deferred).
	buf.Reset()
	err := app.Dispatch([]string{"x", "pause"})
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("pause dispatch err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "x not running.") {
		t.Errorf("pause dispatch out = %q", buf.String())
	}

	// stop on a stopped loop -> "not running." exit 0.
	buf.Reset()
	if err := app.Dispatch([]string{"x", "stop"}); err != nil {
		t.Errorf("stop dispatch err = %v, want nil", err)
	}
	if !strings.Contains(buf.String(), "x not running.") {
		t.Errorf("stop dispatch out = %q", buf.String())
	}
}

func TestDispatchStartHelpDoesNotLaunch(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "demo", "TARGET=\"/repo\"\n")

	if err := app.Dispatch([]string{"demo", "start", "--help"}); err != nil {
		t.Fatalf("Dispatch start --help: %v", err)
	}
	if len(ctl.launches) != 0 {
		t.Fatalf("start --help launched a process: %+v", ctl.launches)
	}
	if !strings.Contains(buf.String(), "loopctl — autonomous build-loop supervisor") {
		t.Fatalf("start --help output = %q, want command reference", buf.String())
	}
}

func TestDispatchBareIsStatusAll(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	seedLoop(t, home, "one", "TARGET=\"/t\"\n")
	if err := app.Dispatch(nil); err != nil {
		t.Fatalf("Dispatch(nil): %v", err)
	}
	// The fleet view leads with the loops themselves, and closes with a totals line naming how to go deeper.
	out := buf.String()
	if !strings.Contains(out, "one") || !strings.Contains(out, "1 loops") {
		t.Errorf("bare dispatch out = %q", out)
	}
	if !strings.Contains(out, "loopctl <name> watch") {
		t.Errorf("fleet footer lost the drill-down hint: %q", out)
	}
}

func TestDispatchNoLoopNoDefault(t *testing.T) {
	// Two loops (so no sole default) and an explicit-looking but unknown name.
	app, buf, home := newTestApp(t, stoppedProber{})
	seedLoop(t, home, "a", "TARGET=\"/t\"\n")
	seedLoop(t, home, "b", "TARGET=\"/t\"\n")
	// "ghost status": not a real loop, so not explicit; sub=status with no default -> status_all (bash: EXPLICIT=0 && $1==status).
	buf.Reset()
	if err := app.Dispatch([]string{"ghost", "start"}); err == nil {
		// ghost is not a loop file, so key=default="" -> "no loop given" exit 2.
		t.Fatalf("expected error, got nil")
	} else if ee, ok := err.(ExitError); !ok || ee.Code != 2 {
		t.Errorf("err = %v, want ExitError{2}", err)
	}
	if !strings.Contains(buf.String(), "unknown loop or command") {
		t.Errorf("out = %q", buf.String())
	}
}

func TestDeleteRemovesActiveAndArchived(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	target := filepath.Join(t.TempDir(), "repo")
	writeFile(t, filepath.Join(target, "docs", "built.md"), "- a\n")

	// Active loop with prompt + DEFAULT pointing at it.
	seedLoop(t, home, "gone", "NAME=\"Gone\"\nKIND=runner\nTARGET=\""+target+"\"\nDOCS=\"docs\"\n")
	writeFile(t, filepath.Join(home, "loops", "gone.prompt"), "prompt\n")
	writeFile(t, filepath.Join(home, "loops", "DEFAULT"), "gone\n")
	// A parked copy too: delete must clear both dirs.
	writeFile(t, filepath.Join(home, "loops", "archived", "gone.persona"), "persona\n")

	if err := app.Delete("gone"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, p := range []string{
		filepath.Join(home, "loops", "gone.loop"),
		filepath.Join(home, "loops", "gone.prompt"),
		filepath.Join(home, "loops", "archived", "gone.persona"),
		filepath.Join(home, "loops", "DEFAULT"),
	} {
		if fileExists(p) {
			t.Errorf("%s still exists after delete", p)
		}
	}
	// TARGET repo docs untouched.
	if !fileExists(filepath.Join(target, "docs", "built.md")) {
		t.Error("delete touched the TARGET repo ledger")
	}
	if !strings.Contains(buf.String(), "deleted gone") {
		t.Errorf("message = %q", buf.String())
	}
}

func TestDeleteErrors(t *testing.T) {
	// Unknown loop -> exit 1.
	app, buf, _ := newTestApp(t, stoppedProber{})
	if ee, ok := app.Delete("nope").(ExitError); !ok || ee.Code != 1 {
		t.Errorf("Delete(nope) want ExitError{1}, got %v", buf.String())
	}
	// Missing name -> usage, exit 2.
	if ee, ok := app.Delete("").(ExitError); !ok || ee.Code != 2 {
		t.Error("Delete(\"\") want ExitError{2}")
	}

	// Running loop -> refuse, config intact.
	running := fakeProber{matched: []int{100}, ppid: map[int]int{100: 1}, state: map[int]string{100: "S"}}
	app2, buf2, home2 := newTestApp(t, running)
	seedLoop(t, home2, "busy", "TARGET=\""+t.TempDir()+"\"\n")
	if ee, ok := app2.Delete("busy").(ExitError); !ok || ee.Code != 1 {
		t.Errorf("Delete(busy) want ExitError{1}: %q", buf2.String())
	}
	if !fileExists(filepath.Join(home2, "loops", "busy.loop")) {
		t.Error("busy.loop deleted despite running")
	}
}

// frozenTreeProber models a loop-runner (100) with one stopped descendant (200, standing in for the `claude` subprocess a cycle runs) — the shape a mid-cycle `loopctl pause` leaves behind.
func frozenTreeProber(childEtime time.Duration) fakeProber {
	return fakeProber{
		matched:  []int{100},
		ppid:     map[int]int{100: 1},
		state:    map[int]string{100: "T", 200: "T"},
		children: map[int][]int{100: {200}},
		etime:    map[int]time.Duration{200: childEtime},
	}
}

// TestStatusPausedMidCycleShowsStrandedDetail closes the incident: `status` on a mid-cycle pause used to print bare "paused" with no sign a cycle had been frozen for over an hour.
func TestStatusPausedMidCycleShowsStrandedDetail(t *testing.T) {
	app, buf, home := newTestApp(t, frozenTreeProber(71*time.Minute))
	seedLoop(t, home, "demo", "TARGET=\""+t.TempDir()+"\"\n")
	c, _ := app.Reg.Load("demo", "")
	writeFile(t, c.Log, "2026-08-06 12:00:00 [demo] cycle 7/100 — building next ticket\n"+
		"2026-08-06 12:01:00 [demo] operator pausing loop (resume: loopctl demo resume)\n")

	if err := app.Status(c); err != nil {
		t.Fatalf("Status: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "paused mid-cycle — cycle 7 stranded 1h11m (resume: loopctl demo resume)") {
		t.Errorf("status = %q, want the stranded-cycle detail", out)
	}
	if ctl := app.Ctl.(*fakeController); len(ctl.signals) != 0 {
		t.Errorf("a recorded pause must not be touched, got signals %+v", ctl.signals)
	}
}

// TestStatusHealsAnUnrecordedFreeze: the same frozen tree, but nothing in the log announced a pause — a stray SIGSTOP, not `loopctl pause`. `status` must SIGCONT it rather than report it as a clean pause.
func TestStatusHealsAnUnrecordedFreeze(t *testing.T) {
	app, buf, home := newTestApp(t, frozenTreeProber(71*time.Minute))
	seedLoop(t, home, "demo", "TARGET=\""+t.TempDir()+"\"\n")
	c, _ := app.Reg.Load("demo", "")
	writeFile(t, c.Log, "2026-08-06 12:00:00 [demo] cycle 7/100 — building next ticket\n")

	if err := app.Status(c); err != nil {
		t.Fatalf("Status: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "stray freeze healed") {
		t.Errorf("status = %q, want a heal notice", out)
	}
	if strings.Contains(out, "paused mid-cycle") {
		t.Errorf("status = %q, should read as resumed once healed", out)
	}
	ctl := app.Ctl.(*fakeController)
	if len(ctl.signals) != 2 || ctl.signals[0].sig != syscall.SIGCONT {
		t.Errorf("signals = %+v, want SIGCONT across the tree", ctl.signals)
	}
}
