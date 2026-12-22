package loop

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Tickets ship in GROUPS, so one ledger line closes several ids. Counting lines reported 0/39 for a loop that had shipped seven, and reading only the first id left the rest counted open forever.
func TestCountShippedGroupedLine(t *testing.T) {
	dir := t.TempDir()
	built := filepath.Join(dir, "built.md")
	body := "# Built ledger — ArchShowcase\n\n" +
		"One line per shipped ticket, appended by the builder: `- <id> <sha> — summary`.\n\n" +
		"- `g-01-workspace` `g-02-templates` `g-09-verify-cites` d2debd5 — three closures\n" +
		"- `g-06-compose-ui` a8cd41b — one closure\n" +
		"- t07 deadbeef — the plain unbackticked form still counts once\n"
	if err := os.WriteFile(built, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := countShipped(built); got != 5 {
		t.Errorf("countShipped = %d, want 5 (3 + 1 + 1; the prose line is not a ship)", got)
	}

	backlog := filepath.Join(dir, "backlog.md")
	open := "- [ ] `g-01-workspace` [d2] — done\n- [ ] `g-02-templates` [d2] — done\n" +
		"- [ ] `g-09-verify-cites` [d2] — done\n- [ ] `g-06-compose-ui` [d2] — done\n" +
		"- [ ] `g-07-conformance-core` [d4] — still open\n"
	if err := os.WriteFile(backlog, []byte(open), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := countOpen(backlog, built); got != 1 {
		t.Errorf("countOpen = %d, want 1 — every id on a grouped line is shipped, not just the first", got)
	}
}

func TestCountShipped(t *testing.T) {
	dir := t.TempDir()
	built := filepath.Join(dir, "built.md")
	writeFile(t, built, ""+
		"# Built log\n"+
		"- added parser\n"+ // matches "- " + lowercase
		"- Fixed thing\n"+ // no: uppercase after "- "
		"`abc-ticket`\n"+ // matches backtick
		"* bullet\n"+ // no
		"  - indented\n"+ // no (leading space)
		"- z last\n") // matches
	if got := countShipped(built); got != 3 {
		t.Errorf("countShipped = %d, want 3", got)
	}
	if got := countShipped(filepath.Join(dir, "missing.md")); got != 0 {
		t.Errorf("countShipped(missing) = %d, want 0", got)
	}
}

func TestCountOpen(t *testing.T) {
	dir := t.TempDir()
	backlog := filepath.Join(dir, "backlog.md")
	writeFile(t, backlog, ""+
		"- [ ] open one\n"+
		"- [x] done one\n"+
		"- [ ] open two\n"+
		"-[ ] no space\n"+
		"random\n")
	if got := countOpen(backlog, filepath.Join(dir, "missing-built.md")); got != 2 {
		t.Errorf("countOpen = %d, want 2", got)
	}
}

// Runner loops leave the checkbox unchecked and ledger ships in built.md, so an open line whose backticked id is ledgered must NOT count as open.
func TestCountOpenExcludesLedgered(t *testing.T) {
	dir := t.TempDir()
	backlog := filepath.Join(dir, "backlog.md")
	built := filepath.Join(dir, "built.md")
	writeFile(t, backlog, ""+
		"- [ ] `t01-baseline` first\n"+ // ledgered plain form -> not open
		"- [ ] `exp-06-x` [d3] second\n"+ // ledgered backticked form -> not open
		"- [ ] `t06-dist` third\n"+ // not ledgered -> open
		"- [ ] plain no id\n") // no backticked id -> stays open
	writeFile(t, built, ""+
		"- t01-baseline abc123 — summary\n"+
		"- reviewed `exp-06-x` def456\n")
	if got := countOpen(backlog, built); got != 2 {
		t.Errorf("countOpen = %d, want 2 (ledgered tickets excluded)", got)
	}
}

func TestDeriveProgress(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "repo")
	docs := filepath.Join(target, "docs")
	writeFile(t, filepath.Join(docs, "built.md"), "- a\n- b\n")
	writeFile(t, filepath.Join(docs, "backlog.md"), "- [ ] x\n- [ ] y\n- [ ] z\n")

	c := Config{
		Built:    filepath.Join(docs, "built.md"),
		Progress: docs,
	}
	p := deriveProgress(c)
	if p.Shipped != 2 || p.Open != 3 || p.Tot != 5 || !p.HasTot {
		t.Errorf("deriveProgress = %+v, want shipped=2 open=3 tot=5 hasTot=true", p)
	}

	// No backlog.md -> Tot not meaningful.
	c2 := Config{Built: filepath.Join(docs, "built.md"), Progress: filepath.Join(dir, "empty")}
	p2 := deriveProgress(c2)
	if p2.Shipped != 2 || p2.HasTot || p2.Tot != 0 {
		t.Errorf("deriveProgress no-backlog = %+v, want shipped=2 hasTot=false tot=0", p2)
	}
}

func TestDeriveState(t *testing.T) {
	dir := t.TempDir()
	logEmpty := filepath.Join(dir, "empty.log")
	writeFile(t, logEmpty, "cycle 1\nworking...\n")
	logDone := filepath.Join(dir, "done.log")
	writeFile(t, logDone, "cycle 5\nBacklog Empty — nothing to build\n")
	logWait := filepath.Join(dir, "wait.log")
	writeFile(t, logWait, "cycle 9 begin\nprofile default limited — waiting 1800s for reset (no cycle consumed)\n")

	tests := []struct {
		name    string
		running bool
		paused  bool
		prog    Progress
		logPath string
		want    State
	}{
		{"running beats everything", true, false, Progress{}, logDone, StateRunning},
		{"waiting when live but last line is a limit wait", true, false, Progress{}, logWait, StateWaiting},
		{"paused beats waiting", true, true, Progress{}, logWait, StatePaused},
		{"paused when running+paused", true, true, Progress{}, logDone, StatePaused},
		{"stopped plain", false, false, Progress{}, logEmpty, StateStopped},
		{"done via fully-shipped backlog", false, false, Progress{Shipped: 3, Open: 0, Tot: 3, HasTot: true}, logEmpty, StateDone},
		{"not done when open remain", false, false, Progress{Shipped: 3, Open: 2, Tot: 5, HasTot: true}, logEmpty, StateStopped},
		{"done via log backlog empty", false, false, Progress{}, logDone, StateDone},
		{"tot zero and no log signal -> stopped", false, false, Progress{HasTot: true, Tot: 0}, logEmpty, StateStopped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := deriveState(tt.running, tt.paused, tt.prog, tt.logPath); got != tt.want {
				t.Errorf("deriveState = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStateDot(t *testing.T) {
	cases := map[State]string{
		StateRunning: "●",
		StatePaused:  "◐",
		StateWaiting: "◔",
		StateStopped: "○",
		StateDone:    "✓",
	}
	for s, want := range cases {
		if got := s.dot(); got != want {
			t.Errorf("%s.dot() = %q, want %q", s, got, want)
		}
	}
}

func TestLogHelpers(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "x.log")
	writeFile(t, log, "line1\nline2\nline3\n")
	if got := lastLogLine(log); got != "line3" {
		t.Errorf("lastLogLine = %q, want line3", got)
	}
	if got := logTail(log, 2); len(got) != 2 || got[0] != "line2" || got[1] != "line3" {
		t.Errorf("logTail(2) = %v", got)
	}
	if got := lastLogLine(filepath.Join(dir, "none.log")); got != "" {
		t.Errorf("lastLogLine(missing) = %q, want empty", got)
	}
}

func TestPauseIntended(t *testing.T) {
	dir := t.TempDir()
	recorded := filepath.Join(dir, "recorded.log")
	writeFile(t, recorded, "2026-08-06 12:00:00 [Demo] cycle 7/100 — building next ticket\n2026-08-06 12:01:00 [Demo] operator pausing loop (resume: loopctl demo resume)\n")
	stray := filepath.Join(dir, "stray.log")
	writeFile(t, stray, "2026-08-06 12:00:00 [Demo] cycle 7/100 — building next ticket\n")

	if !pauseIntended(recorded) {
		t.Error("pauseIntended(recorded) = false, want true — the marker line is the last one")
	}
	if pauseIntended(stray) {
		t.Error("pauseIntended(stray) = true, want false — nothing announced a pause before the freeze")
	}
	if pauseIntended(filepath.Join(dir, "missing.log")) {
		t.Error("pauseIntended(missing) = true, want false")
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("hello world", 5); got != "hello" {
		t.Errorf("truncateRunes = %q, want hello", got)
	}
	if got := truncateRunes("hi", 5); got != "hi" {
		t.Errorf("truncateRunes short = %q, want hi", got)
	}
}
