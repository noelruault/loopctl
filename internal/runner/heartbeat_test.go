package runner

import (
	"testing"
	"time"
)

// fakeProbe returns a scripted sequence of fingerprints, one per snapshot call.
type fakeProbe struct {
	seq []string
	i   int
}

func (p *fakeProbe) snapshot(string) string {
	if p.i >= len(p.seq) {
		return p.seq[len(p.seq)-1]
	}
	s := p.seq[p.i]
	p.i++
	return s
}

// drive feeds n ticks, then closes done, and returns the log lines plus the worst stall.
func drive(t *testing.T, seq []string, n int) ([]string, int) {
	t.Helper()
	var lines []string
	h := &heartbeat{
		probe: &fakeProbe{seq: seq},
		dir:   "/x",
		every: time.Minute,
		logf:  func(f string, a ...any) { lines = append(lines, f) },
	}
	ticks := make(chan time.Time, n)
	done := make(chan struct{})
	for i := 0; i < n; i++ {
		ticks <- time.Time{}
	}
	worstCh := make(chan int, 1)
	go func() { worstCh <- h.watch(ticks, done) }()
	for len(ticks) > 0 { // let the watcher drain every tick before we stop it
		time.Sleep(time.Millisecond)
	}
	close(done)
	return lines, <-worstCh
}

// TestHeartbeatSaysNothingWhileWorkMoves: a productive cycle must stay silent. A watcher that logs
// on every tick is noise, and noise is what stops anyone reading the signal it exists to produce.
func TestHeartbeatSaysNothingWhileWorkMoves(t *testing.T) {
	lines, worst := drive(t, []string{"a", "b", "c", "d"}, 3)
	if len(lines) != 0 {
		t.Errorf("a progressing cycle should log nothing, got %v", lines)
	}
	if worst != 0 {
		t.Errorf("worst stall should be 0 while work moves, got %d", worst)
	}
}

// TestHeartbeatReportsAStall is the whole point of Tier 1: name "alive but not progressing" when it
// happens, and count it, because that count is the evidence for whether Tier 2 is worth building.
func TestHeartbeatReportsAStall(t *testing.T) {
	lines, worst := drive(t, []string{"a", "a", "a", "a"}, 3)
	if len(lines) != 3 {
		t.Fatalf("expected one line per stalled tick, got %d: %v", len(lines), lines)
	}
	if worst != 3 {
		t.Errorf("worst stall should count every consecutive stalled tick, got %d", worst)
	}
}

// TestHeartbeatResetsWhenWorkResumes: a cycle that pauses to think and then commits is NOT stuck, so
// the counter must clear. Otherwise a single slow step would look identical to a hang, and the
// frequency data Tier 2's decision rests on would be inflated.
func TestHeartbeatResetsWhenWorkResumes(t *testing.T) {
	lines, worst := drive(t, []string{"a", "a", "a", "b", "b"}, 4)
	if worst != 2 {
		t.Errorf("worst stall should be the 2 ticks before work resumed, got %d", worst)
	}
	var resumed bool
	for _, l := range lines {
		if l == "heartbeat: work resumed after %s with no change" {
			resumed = true
		}
	}
	if !resumed {
		t.Errorf("resuming work must be reported so a stall can be read as transient, got %v", lines)
	}
}
