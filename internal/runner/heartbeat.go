package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"time"
)

// Tier 1 of the cycle-progress story: OBSERVE, never intervene.
//
// A cycle used to be judged by a clock alone — CYCLE_TIMEOUT fired and the work died, whether the cycle was productively grinding through a large group or spinning on a gate it could not pass.
// Both look identical from outside, which is why the clock was the wrong judge.
//
// The heartbeat asks a cheaper question at intervals: IS ANYTHING HAPPENING? Now that cycles commit each green step, progress has an exact definition — the branch tip moved, or the working tree changed. That is a pure git question, no model call. It replaces the hand-written per-pair watchdog scripts this repo used to carry ("Pure git + loopctl, no model calls").
//
// It deliberately does NOT kill, extend, or pause. Its whole job is to record how often a cycle is
// ALIVE BUT NOT PROGRESSING, because that frequency is the evidence for whether Tier 2 — a police agent that judges a stalled cycle — is worth owning the child process for. Building the judge before knowing the rate would be guessing at a threshold, which this repo does not do.

// heartbeatEvery is how often the cycle is asked whether anything moved.
// Five minutes is long enough that a slow-but-working step does not spam the log, and short enough that a 30-minute cycle produces six data points rather than one.
const heartbeatEvery = 5 * time.Minute

// progressProbe fingerprints a repo's work-in-progress. Any change to the fingerprint — a commit, an edit, a staged file — counts as progress.
type progressProbe interface {
	snapshot(dir string) string
}

// sysProgress reads real git state. HEAD covers committed work; the porcelain status covers edits not yet committed, which matters because a long step is uncommitted right up until it is green.
type sysProgress struct{}

func (sysProgress) snapshot(dir string) string {
	h := sha256.New()
	for _, args := range [][]string{{"rev-parse", "HEAD"}, {"status", "--porcelain"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.Output() // an error here (not a repo yet, git missing) yields a stable empty digest
		if err == nil {
			h.Write(out)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// heartbeat watches one cycle. `ticks` is injected so tests drive it deterministically rather than waiting on a real clock.
type heartbeat struct {
	probe progressProbe
	dir   string
	every time.Duration
	logf  func(format string, args ...any)

	stalls int // consecutive ticks with no change — the number Tier 2's decision rests on
}

// watch blocks until `done` closes, logging one line per tick. Returns the longest stall it saw, in ticks, so the caller can ledger it.
func (h *heartbeat) watch(ticks <-chan time.Time, done <-chan struct{}) int {
	prev := h.probe.snapshot(h.dir)
	worst := 0
	for {
		select {
		case <-done:
			return worst
		case <-ticks:
			cur := h.probe.snapshot(h.dir)
			if cur != prev {
				if h.stalls > 0 {
					h.logf("heartbeat: work resumed after %s with no change", h.every*time.Duration(h.stalls))
				}
				h.stalls = 0
				prev = cur
				continue
			}
			h.stalls++
			if h.stalls > worst {
				worst = h.stalls
			}
			// Say it plainly and keep going.
			// A stalled cycle may still be thinking; the point of Tier 1 is to find out how often this happens, not to act on it.
			h.logf("heartbeat: alive but no commit or edit for %s (tick %d)", h.every*time.Duration(h.stalls), h.stalls)
		}
	}
}
