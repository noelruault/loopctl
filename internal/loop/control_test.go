package loop

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// --- fakes ------------------------------------------------------------------

// launchRecord captures a single controller.launch call for assertions.
type launchRecord struct {
	argv    []string
	dir     string
	env     []string
	logPath string
}

// sigRecord captures a single controller.signal call (which signal hit which pid).
type sigRecord struct {
	pid int
	sig syscall.Signal
}

// fakeController records launches, signals, and sleeps and never touches a real process. launchErr, when set, makes launch fail (to exercise the start-failure path).
type fakeController struct {
	launches  []launchRecord
	signals   []sigRecord
	sleeps    []time.Duration
	launchErr error
}

func (c *fakeController) launch(argv []string, dir string, env []string, logPath string) error {
	c.launches = append(c.launches, launchRecord{argv, dir, env, logPath})
	return c.launchErr
}

func (c *fakeController) signal(pid int, sig syscall.Signal) error {
	c.signals = append(c.signals, sigRecord{pid, sig})
	return nil
}

func (c *fakeController) sleep(d time.Duration) { c.sleeps = append(c.sleeps, d) }

// sigPIDs / sigList are small helpers to assert on the recorded signal stream.
func (c *fakeController) sigList() []syscall.Signal {
	out := make([]syscall.Signal, len(c.signals))
	for i, s := range c.signals {
		out[i] = s.sig
	}
	return out
}

// staticProber is a fixed tree: driver pid 100 with child 200. paused controls the reported state so pause/resume branches can be exercised.
func staticProber(paused bool) fakeProber {
	st := "S"
	if paused {
		st = "T"
	}
	return fakeProber{
		matched:  []int{100, 200},
		ppid:     map[int]int{100: 1, 200: 100},
		state:    map[int]string{100: st, 200: st},
		children: map[int][]int{100: {200}},
	}
}

// stagedProber returns a different tree on successive probeState calls. probeState calls matchPIDs exactly once per invocation, so matchPIDs advances the stage; the topology accessors (ppidOf/stateOf/childPIDs) report the stage that the MOST RECENT matchPIDs returned. That models a real snapshot: within one probeState the tree is fixed once matchPIDs has run, and a signalTree that follows (e.g. inside Stop, after the guard probe) signals that same live tree. stages[i] is used for the i-th probe; the last stage repeats for any further probes. This lets a test model "alive, then dead after SIGTERM".
type stagedProber struct {
	stages []fakeProber
	next   *int // index of the stage the NEXT matchPIDs will return
}

func newStagedProber(stages ...fakeProber) *stagedProber {
	next := 0
	return &stagedProber{stages: stages, next: &next}
}

func (s *stagedProber) stageAt(i int) fakeProber {
	if i >= len(s.stages) {
		i = len(s.stages) - 1
	}
	if i < 0 {
		i = 0
	}
	return s.stages[i]
}

// cur is the stage the most recent matchPIDs returned (next-1), used by the topology accessors so they agree with the last matchPIDs snapshot.
func (s *stagedProber) cur() fakeProber { return s.stageAt(*s.next - 1) }

func (s *stagedProber) matchPIDs(string) []int {
	r := s.stageAt(*s.next).matched
	*s.next++
	return r
}
func (s *stagedProber) ppidOf(pid int) (int, bool) {
	p, ok := s.cur().ppid[pid]
	return p, ok
}
func (s *stagedProber) stateOf(pid int) string  { return s.cur().state[pid] }
func (s *stagedProber) childPIDs(pid int) []int { return s.cur().children[pid] }
func (s *stagedProber) cmdOf(int) string        { return "" }
func (s *stagedProber) etimeOf(pid int) (time.Duration, bool) {
	d, ok := s.cur().etime[pid]
	return d, ok
}

var deadProber = fakeProber{} // nothing matched -> not running

// --- ParseStartArgs ---------------------------------------------------------

func TestParseStartArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		def  int
		want StartArgs
	}{
		{"defaults", nil, 100000, StartArgs{Max: 100000}},
		{"max only", []string{"50"}, 1000, StartArgs{Max: 50}},
		{"profile then max", []string{"--profile", "work", "25"}, 1000, StartArgs{Profile: "work", Max: 25}},
		{"max then inline profile", []string{"25", "--profile=work"}, 1000, StartArgs{Profile: "work", Max: 25}},
		{"parallel lane", []string{"--parallel", "--only", "grp-03"}, 1000, StartArgs{Max: 1000, Parallel: true, Only: "grp-03"}},
		{"only without parallel still parses", []string{"--only", "grp-03"}, 5, StartArgs{Max: 5, Only: "grp-03"}},
		// A group id that looks numeric must land in Only, not in Max.
		{"numeric group id is not a max", []string{"--parallel", "--only", "42"}, 7, StartArgs{Max: 7, Parallel: true, Only: "42"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseStartArgs(tt.args, tt.def)
			if err != nil || got != tt.want {
				t.Errorf("ParseStartArgs(%v, %d) = %+v, %v, want %+v", tt.args, tt.def, got, err, tt.want)
			}
		})
	}
}

// TestParseStartArgsRejects: every one of these would otherwise start an unattended run with a cap, model or login nobody asked for.
func TestParseStartArgsRejects(t *testing.T) {
	for _, args := range [][]string{
		{"status"}, {"0"}, {"-3"}, {"3", "9"}, {"12x"}, {"--profil", "work"},
		{"--profile"}, {"--profile="}, {"--profile", "--model", "opus"}, {"--model"}, {"--parallel", "--only"},
	} {
		if got, err := ParseStartArgs(args, 100000); err == nil {
			t.Errorf("ParseStartArgs(%v) = %+v, want an error", args, got)
		}
	}
}

// --- startCommand: runner vs loop -------------------------------------------

func TestStartCommandRunner(t *testing.T) {
	c := Config{Key: "demo", Kind: "runner", Target: "/repo"}
	argv, dir := startCommand(c, StartArgs{Profile: "work", Max: 42}, NewRegistry("/home/loopctl"))
	wantArgv := []string{"/home/loopctl/loop-runner", "demo", "42", "--profile", "work"}
	if !reflect.DeepEqual(argv, wantArgv) {
		t.Errorf("runner argv = %v, want %v", argv, wantArgv)
	}
	if dir != "/home/loopctl" {
		t.Errorf("runner dir = %q, want /home/loopctl", dir)
	}
}

func TestStartCommandLoop(t *testing.T) {
	// DRIVER word-splits (bash unquoted $DRIVER), then max is appended.
	c := Config{Key: "mine", Kind: "loop", Target: "/proj", Driver: "./drive.sh --flag"}
	argv, dir := startCommand(c, StartArgs{Max: 5}, NewRegistry("/home/loopctl"))
	wantArgv := []string{"./drive.sh", "--flag", "5"}
	if !reflect.DeepEqual(argv, wantArgv) {
		t.Errorf("loop argv = %v, want %v", argv, wantArgv)
	}
	if dir != "/proj" {
		t.Errorf("loop dir = %q, want /proj (TARGET)", dir)
	}
}

func TestSplitFields(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"one", []string{"one"}},
		{"  a   b\tc\n", []string{"a", "b", "c"}},
		{"./drive.sh --flag x", []string{"./drive.sh", "--flag", "x"}},
	}
	for _, tt := range tests {
		if got := splitFields(tt.in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("splitFields(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i >= 0 {
			m[kv[:i]] = kv[i+1:]
		}
	}
	return m
}

func assertEnv(t *testing.T, env []string, want map[string]string) {
	t.Helper()
	m := envMap(env)
	for k, v := range want {
		if m[k] != v {
			t.Errorf("env[%q] = %q, want %q", k, m[k], v)
		}
	}
}

func assertEnvAbsent(t *testing.T, env []string, keys ...string) {
	t.Helper()
	m := envMap(env)
	for _, k := range keys {
		if _, ok := m[k]; ok {
			t.Errorf("env[%q] present, want absent", k)
		}
	}
}

// --- Start ------------------------------------------------------------------

func TestStartRefusesWhenRunning(t *testing.T) {
	app, buf, home := newTestApp(t, staticProber(false))
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "busy", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("busy", "")

	err := app.Start(c, nil)
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("Start while running err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "busy already running (pid 100). 'loopctl busy status'.") {
		t.Errorf("message = %q", buf.String())
	}
	if len(ctl.launches) != 0 {
		t.Errorf("launched despite running: %+v", ctl.launches)
	}
}

func TestStartLaunchesRunnerAndSucceeds(t *testing.T) {
	// Probe 1 (initial guard): dead. Probe 2 (post-launch re-check): alive.
	pr := newStagedProber(deadProber, staticProber(false))
	app, buf, home := newTestApp(t, pr)
	ctl := &fakeController{}
	app.Ctl = ctl
	writeFile(t, app.Reg.ProfilesPath, "work=/profiles/work\n")
	seedLoop(t, home, "demo", "KIND=runner\nTARGET=\"/repo\"\nDEFAULT_MAX=\"100000\"\n")
	c, _ := app.Reg.Load("demo", "")

	if err := app.Start(c, []string{"--profile", "work", "42"}); err != nil {
		t.Fatalf("Start = %v, want nil", err)
	}
	if len(ctl.launches) != 1 {
		t.Fatalf("launches = %d, want 1", len(ctl.launches))
	}
	lr := ctl.launches[0]
	wantArgv := []string{filepath.Join(app.Reg.Home, "loop-runner"), "demo", "42", "--profile", "work"}
	if !reflect.DeepEqual(lr.argv, wantArgv) {
		t.Errorf("launch argv = %v, want %v", lr.argv, wantArgv)
	}
	if lr.dir != app.Reg.Home {
		t.Errorf("launch dir = %q, want %q", lr.dir, app.Reg.Home)
	}
	if lr.logPath != c.Log {
		t.Errorf("launch log = %q, want %q", lr.logPath, c.Log)
	}
	assertEnv(t, lr.env, map[string]string{"CLAUDE_CONFIG_DIR": "/profiles/work", "LOOPCTL_HOME": app.Reg.Home})
	if len(ctl.sleeps) != 1 || ctl.sleeps[0] != time.Second {
		t.Errorf("sleeps = %v, want [1s]", ctl.sleeps)
	}
	if !strings.Contains(buf.String(), "demo started (max=42, pid 100, profile work). log: "+c.Log) {
		t.Errorf("message = %q", buf.String())
	}
}

func TestStartFailsWhenChildDoesNotAppear(t *testing.T) {
	// Dead on both the guard probe and the post-launch re-check.
	pr := newStagedProber(deadProber)
	app, buf, home := newTestApp(t, pr)
	app.Ctl = &fakeController{}
	seedLoop(t, home, "demo", "KIND=runner\nTARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("demo", "")

	err := app.Start(c, nil)
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("Start failure err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "demo failed to start — check "+c.Log) {
		t.Errorf("message = %q", buf.String())
	}
}

func TestStartFailsWhenLaunchErrors(t *testing.T) {
	pr := newStagedProber(deadProber)
	app, buf, home := newTestApp(t, pr)
	app.Ctl = &fakeController{launchErr: syscall.ENOENT}
	seedLoop(t, home, "demo", "KIND=runner\nTARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("demo", "")

	err := app.Start(c, nil)
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("Start launch-error err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "demo failed to start: no such file or directory") {
		t.Errorf("message = %q", buf.String())
	}
}

// --- Pause / Resume ---------------------------------------------------------

func TestPause(t *testing.T) {
	app, buf, home := newTestApp(t, staticProber(false))
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")

	if err := app.Pause(c); err != nil {
		t.Fatalf("Pause = %v", err)
	}
	// SIGSTOP hits every pid in the tree (100 then 200).
	wantPIDs := []int{100, 200}
	gotPIDs := []int{ctl.signals[0].pid, ctl.signals[1].pid}
	if !reflect.DeepEqual(gotPIDs, wantPIDs) {
		t.Errorf("stopped pids = %v, want %v", gotPIDs, wantPIDs)
	}
	for _, s := range ctl.signals {
		if s.sig != syscall.SIGSTOP {
			t.Errorf("signal = %v, want SIGSTOP", s.sig)
		}
	}
	if !strings.Contains(buf.String(), "l paused (pid 100). resume: loopctl l resume") {
		t.Errorf("message = %q", buf.String())
	}
}

// TestPauseRecordsIntentBeforeStopping closes the incident's actual gap: a paused runner can't log anything about itself, so the record has to come from loopctl, written before the SIGSTOP the frozen process could never explain afterward.
func TestPauseRecordsIntentBeforeStopping(t *testing.T) {
	app, _, home := newTestApp(t, staticProber(false))
	app.Ctl = &fakeController{}
	target := t.TempDir()
	seedLoop(t, home, "l", "TARGET=\""+target+"\"\n")
	c, _ := app.Reg.Load("l", "")
	writeFile(t, c.Log, "2026-08-06 12:00:00 [l] cycle 1/100 — building next ticket\n") // a running loop already has a log

	if err := app.Pause(c); err != nil {
		t.Fatalf("Pause = %v", err)
	}
	if !pauseIntended(c.Log) {
		data, _ := os.ReadFile(c.Log)
		t.Errorf("log after Pause does not read as an intended pause: %q", data)
	}
}

func TestHealIfStrayResumesAnUnrecordedFreeze(t *testing.T) {
	app, _, home := newTestApp(t, staticProber(true)) // tree already stopped
	ctl := &fakeController{}
	app.Ctl = ctl
	target := t.TempDir()
	seedLoop(t, home, "l", "TARGET=\""+target+"\"\n")
	c, _ := app.Reg.Load("l", "")
	writeFile(t, c.Log, "2026-08-06 12:00:00 [l] cycle 7/100 — building next ticket\n")

	if healed := app.healIfStray(c, 100); !healed {
		t.Fatal("healIfStray = false, want true — the log never recorded a pause")
	}
	if len(ctl.signals) != 2 || ctl.signals[0].sig != syscall.SIGCONT {
		t.Errorf("signals = %+v, want SIGCONT across the tree", ctl.signals)
	}
	data, _ := os.ReadFile(c.Log)
	if !strings.Contains(string(data), "loopctl: resumed a stray freeze") {
		t.Errorf("log = %q, want a heal record", data)
	}
}

func TestHealIfStrayLeavesARecordedPauseAlone(t *testing.T) {
	app, _, home := newTestApp(t, staticProber(true))
	ctl := &fakeController{}
	app.Ctl = ctl
	target := t.TempDir()
	seedLoop(t, home, "l", "TARGET=\""+target+"\"\n")
	c, _ := app.Reg.Load("l", "")
	writeFile(t, c.Log, "2026-08-06 12:00:00 [l] operator pausing loop (resume: loopctl l resume)\n")

	if healed := app.healIfStray(c, 100); healed {
		t.Fatal("healIfStray = true, want false — a recorded pause is the operator's intent")
	}
	if len(ctl.signals) != 0 {
		t.Errorf("signals = %+v, want none — fighting a deliberate pause would be worse than the bug", ctl.signals)
	}
}

func TestPauseNotRunning(t *testing.T) {
	app, buf, home := newTestApp(t, deadProber)
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")

	err := app.Pause(c)
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("Pause not-running err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "l not running.") {
		t.Errorf("message = %q", buf.String())
	}
	if len(ctl.signals) != 0 {
		t.Errorf("signalled a dead loop: %+v", ctl.signals)
	}
}

func TestPauseAlreadyPaused(t *testing.T) {
	app, buf, home := newTestApp(t, staticProber(true)) // tree already SIGSTOPped
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")

	if err := app.Pause(c); err != nil { // already-paused is a success (exit 0)
		t.Errorf("Pause already-paused err = %v, want nil", err)
	}
	if !strings.Contains(buf.String(), "l already paused.") {
		t.Errorf("message = %q", buf.String())
	}
	if len(ctl.signals) != 0 {
		t.Errorf("re-signalled an already-paused loop: %+v", ctl.signals)
	}
}

// TestResumeRefusesOptions: a flag that resume cannot honor must fail loudly, or the operator believes the running loop changed profile.
func TestResumeRefusesOptions(t *testing.T) {
	app, _, home := newTestApp(t, staticProber(true))
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "demo", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("demo", "")
	err := app.Resume(c, []string{"--profile", "work"})
	if ee, ok := err.(ExitError); !ok || ee.Code != 2 {
		t.Errorf("Resume with a flag = %v, want ExitError{2}", err)
	}
	if len(ctl.signals) != 0 {
		t.Errorf("signalled the loop anyway: %v", ctl.signals)
	}
}

// TestStartRefusesAnUnknownProfile: nothing may launch, because the fall back would spend a login the user did not name.
func TestStartRefusesAnUnknownProfile(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "demo", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("demo", "")
	err := app.Start(c, []string{"--profile", "work"})
	if ee, ok := err.(ExitError); !ok || ee.Code != 2 {
		t.Errorf("Start = %v, want ExitError{2}", err)
	}
	if len(ctl.launches) != 0 || !strings.Contains(buf.String(), "no profile \"work\"") {
		t.Errorf("launches = %v, output = %q", ctl.launches, buf.String())
	}
}

func TestResume(t *testing.T) {
	app, buf, home := newTestApp(t, staticProber(true)) // paused -> can resume
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")

	if err := app.Resume(c, nil); err != nil {
		t.Fatalf("Resume = %v", err)
	}
	for _, s := range ctl.signals {
		if s.sig != syscall.SIGCONT {
			t.Errorf("signal = %v, want SIGCONT", s.sig)
		}
	}
	if len(ctl.signals) != 2 {
		t.Errorf("SIGCONT count = %d, want 2 (whole tree)", len(ctl.signals))
	}
	if !strings.Contains(buf.String(), "l resumed (pid 100).") {
		t.Errorf("message = %q", buf.String())
	}
}

func TestResumeReportsArmedRecovery(t *testing.T) {
	app, buf, home := newTestApp(t, staticProber(true))
	ctl := &fakeController{}
	app.Ctl = ctl
	logPath := filepath.Join(home, "recover.log")
	seedLoop(t, home, "recover", fmt.Sprintf("TARGET=\"/repo\"\nLOG=%q\n", logPath))
	c, _ := app.Reg.Load("recover", "")
	AppendInterruption(InterruptedPath(c.Log), Interruption{Loop: "recover", Cycle: 17, Class: "limit", Head: "deadbee", Dirty: 6})

	if err := app.Resume(c, nil); err != nil {
		t.Fatalf("Resume = %v", err)
	}
	if !strings.Contains(buf.String(), "recover recovery armed: interrupted cycle 17 left 6 uncommitted path(s) at deadbee") {
		t.Fatalf("resume hid the recovery checkpoint: %q", buf.String())
	}
	if !strings.Contains(buf.String(), "recover resumed (pid 100).") {
		t.Fatalf("resume did not continue after reporting recovery: %q", buf.String())
	}
}

func TestResumeNotPaused(t *testing.T) {
	app, buf, home := newTestApp(t, staticProber(false)) // running, not paused
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")

	if err := app.Resume(c, nil); err != nil { // not-paused is a success (exit 0)
		t.Errorf("Resume not-paused err = %v, want nil", err)
	}
	if !strings.Contains(buf.String(), "l not paused.") {
		t.Errorf("message = %q", buf.String())
	}
	if len(ctl.signals) != 0 {
		t.Errorf("signalled a non-paused loop: %+v", ctl.signals)
	}
}

func TestResumeNotRunning(t *testing.T) {
	app, buf, home := newTestApp(t, deadProber)
	app.Ctl = &fakeController{}
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")
	err := app.Resume(c, nil)
	if ee, ok := err.(ExitError); !ok || ee.Code != 1 {
		t.Errorf("Resume not-running err = %v, want ExitError{1}", err)
	}
	if !strings.Contains(buf.String(), "l not running.") {
		t.Errorf("message = %q", buf.String())
	}
}

// --- Stop -------------------------------------------------------------------

func TestStopTermSucceeds(t *testing.T) {
	// Probe 1 (guard): alive. Probe 2 (post-TERM+2s): dead. Probe 3 unreachable.
	pr := newStagedProber(staticProber(false), deadProber)
	app, buf, home := newTestApp(t, pr)
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")

	if err := app.Stop(c); err != nil {
		t.Fatalf("Stop = %v", err)
	}
	// Sequence: SIGCONT tree (2), SIGTERM tree (2), then dead so NO SIGKILL.
	wantSigs := []syscall.Signal{
		syscall.SIGCONT, syscall.SIGCONT,
		syscall.SIGTERM, syscall.SIGTERM,
	}
	if !reflect.DeepEqual(ctl.sigList(), wantSigs) {
		t.Errorf("signals = %v, want %v", ctl.sigList(), wantSigs)
	}
	// Exactly one 2s settle (no kill -> no second sleep).
	if len(ctl.sleeps) != 1 || ctl.sleeps[0] != 2*time.Second {
		t.Errorf("sleeps = %v, want [2s]", ctl.sleeps)
	}
	if !strings.Contains(buf.String(), "l stopped.") {
		t.Errorf("message = %q", buf.String())
	}
}

func TestStopClosesTheRunLedger(t *testing.T) {
	pr := newStagedProber(staticProber(false), deadProber)
	app, _, home := newTestApp(t, pr)
	app.Ctl = &fakeController{}
	app.Now = func() time.Time { return time.Unix(200, 0) }
	target := t.TempDir()
	seedLoop(t, home, "l", "TARGET=\""+target+"\"\n")
	c, _ := app.Reg.Load("l", "")
	if err := os.MkdirAll(filepath.Dir(RunsPath(c.Log)), 0o755); err != nil {
		t.Fatal(err)
	}
	AppendRun(RunsPath(c.Log), RunRecord{TS: 100, Run: "100-100", Event: "start", Loop: c.Key, PID: 100})

	if err := app.Stop(c); err != nil {
		t.Fatalf("Stop = %v", err)
	}
	recs := readRuns(RunsPath(c.Log))
	if len(recs) != 2 {
		t.Fatalf("run records = %+v, want start and end", recs)
	}
	end := recs[1]
	if end.Event != "end" || end.Run != "100-100" || end.Reason != "operator stop" || end.TS != 200 {
		t.Fatalf("end record = %+v", end)
	}
}

func TestStopEscalatesToKill(t *testing.T) {
	// Probe 1 (guard): alive. Probe 2 (post-TERM): still alive -> KILL.
	// Probe 3 (post-KILL): dead -> "stopped".
	pr := newStagedProber(staticProber(false), staticProber(false), deadProber)
	app, buf, home := newTestApp(t, pr)
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")

	if err := app.Stop(c); err != nil {
		t.Fatalf("Stop = %v", err)
	}
	wantSigs := []syscall.Signal{
		syscall.SIGCONT, syscall.SIGCONT,
		syscall.SIGTERM, syscall.SIGTERM,
		syscall.SIGKILL, syscall.SIGKILL,
	}
	if !reflect.DeepEqual(ctl.sigList(), wantSigs) {
		t.Errorf("signals = %v, want %v", ctl.sigList(), wantSigs)
	}
	// 2s (post-TERM) then 1s (post-KILL).
	wantSleeps := []time.Duration{2 * time.Second, time.Second}
	if !reflect.DeepEqual(ctl.sleeps, wantSleeps) {
		t.Errorf("sleeps = %v, want %v", ctl.sleeps, wantSleeps)
	}
	if !strings.Contains(buf.String(), "l stopped.") {
		t.Errorf("message = %q", buf.String())
	}
}

func TestStopSurvivors(t *testing.T) {
	// Alive on every probe: TERM, then KILL, then still alive -> survivors line.
	pr := newStagedProber(staticProber(false))
	app, buf, home := newTestApp(t, pr)
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")

	if err := app.Stop(c); err != nil { // survivors is still exit 0 (bash `echo`)
		t.Errorf("Stop survivors err = %v, want nil", err)
	}
	wantSigs := []syscall.Signal{
		syscall.SIGCONT, syscall.SIGCONT,
		syscall.SIGTERM, syscall.SIGTERM,
		syscall.SIGKILL, syscall.SIGKILL,
	}
	if !reflect.DeepEqual(ctl.sigList(), wantSigs) {
		t.Errorf("signals = %v, want %v", ctl.sigList(), wantSigs)
	}
	if !strings.Contains(buf.String(), "l stop: survivors — 'loopctl l status'.") {
		t.Errorf("message = %q", buf.String())
	}
}

func TestStopNotRunning(t *testing.T) {
	app, buf, home := newTestApp(t, deadProber)
	ctl := &fakeController{}
	app.Ctl = ctl
	seedLoop(t, home, "l", "TARGET=\"/repo\"\n")
	c, _ := app.Reg.Load("l", "")

	if err := app.Stop(c); err != nil { // not-running is exit 0 for stop
		t.Errorf("Stop not-running err = %v, want nil", err)
	}
	if !strings.Contains(buf.String(), "l not running.") {
		t.Errorf("message = %q", buf.String())
	}
	if len(ctl.signals) != 0 {
		t.Errorf("signalled a dead loop: %+v", ctl.signals)
	}
}
