package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noelruault/loopctl/internal/loop"
)

// newTestStore writes a backlog of n unshipped tickets (T01..Tn) and returns a
// store over it with the given TTL.
func newTestStore(t *testing.T, n int, ttl time.Duration) *claimStore {
	t.Helper()
	dir := t.TempDir()
	var b strings.Builder
	for i := 1; i <= n; i++ {
		b.WriteString("- [ ] `T")
		if i < 10 {
			b.WriteByte('0')
		}
		b.WriteString(itoa(i))
		b.WriteString("` [d1] — simulated ticket\n")
	}
	backlog := filepath.Join(dir, "backlog.md")
	if err := os.WriteFile(backlog, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return &claimStore{backlog: backlog, lock: backlog + ".lock", ttl: ttl}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [4]byte
	p := len(buf)
	for i > 0 {
		p--
		buf[p] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[p:])
}

func (c *claimStore) read(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(c.backlog)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestClaimTopUnclaimed(t *testing.T) {
	c := newTestStore(t, 3, time.Hour)
	now := time.Unix(1000, 0)

	id, res := c.claim(0, now)
	if res != claimGot || id != "T01" {
		t.Fatalf("worker 0 got (%q,%d), want T01/claimGot", id, res)
	}
	if !strings.Contains(c.read(t), "[claim:worker-0:1000]") {
		t.Fatalf("claim marker not written:\n%s", c.read(t))
	}
}

func TestClaimSkipsClaimed(t *testing.T) {
	c := newTestStore(t, 3, time.Hour)
	now := time.Unix(1000, 0)

	if _, res := c.claim(0, now); res != claimGot {
		t.Fatalf("worker 0 claim: %d", res)
	}
	// A different worker must skip T01 (live-claimed) and take T02.
	id, res := c.claim(1, now)
	if res != claimGot || id != "T02" {
		t.Fatalf("worker 1 got (%q,%d), want T02/claimGot", id, res)
	}
	if strings.Count(c.read(t), "[claim:") != 2 {
		t.Fatalf("want two distinct claims:\n%s", c.read(t))
	}
}

func TestClaimHoldsOwnTicket(t *testing.T) {
	c := newTestStore(t, 3, time.Hour)

	if id, res := c.claim(0, time.Unix(1000, 0)); res != claimGot || id != "T01" {
		t.Fatalf("first claim (%q,%d)", id, res)
	}
	// Re-claiming (e.g. after a red build) returns the SAME held ticket, refreshed.
	id, res := c.claim(0, time.Unix(1500, 0))
	if res != claimGot || id != "T01" {
		t.Fatalf("hold claim (%q,%d), want T01", id, res)
	}
	if !strings.Contains(c.read(t), "[claim:worker-0:1500]") {
		t.Fatalf("claim timestamp not refreshed:\n%s", c.read(t))
	}
	if strings.Count(c.read(t), "[claim:") != 1 {
		t.Fatalf("hold must not add a second marker:\n%s", c.read(t))
	}
}

func TestClaimBlockedIsCollision(t *testing.T) {
	c := newTestStore(t, 2, time.Hour)
	now := time.Unix(1000, 0)

	// Both tickets live-claimed by other workers.
	if _, res := c.claim(1, now); res != claimGot {
		t.Fatalf("worker 1: %d", res)
	}
	if _, res := c.claim(2, now); res != claimGot {
		t.Fatalf("worker 2: %d", res)
	}
	// Worker 0 has nothing to claim, but the backlog is NOT drained -> collision.
	if id, res := c.claim(0, now); res != claimBlocked || id != "" {
		t.Fatalf("worker 0 got (%q,%d), want claimBlocked", id, res)
	}
}

func TestClaimEvaporatesStale(t *testing.T) {
	c := newTestStore(t, 1, 100*time.Second)

	// Worker 1 claims the only ticket at t=1000, then "crashes" (never ships).
	if _, res := c.claim(1, time.Unix(1000, 0)); res != claimGot {
		t.Fatalf("worker 1: %d", res)
	}
	// At t=1050 (< TTL) the claim is still live -> worker 0 is blocked.
	if _, res := c.claim(0, time.Unix(1050, 0)); res != claimBlocked {
		t.Fatalf("premature evaporation: %d", res)
	}
	// At t=1101 (> TTL past ts) the pheromone has faded -> worker 0 reclaims it.
	id, res := c.claim(0, time.Unix(1101, 0))
	if res != claimGot || id != "T01" {
		t.Fatalf("stale claim not evaporated: got (%q,%d)", id, res)
	}
	if !strings.Contains(c.read(t), "[claim:worker-0:1101]") {
		t.Fatalf("reclaim marker wrong:\n%s", c.read(t))
	}
	if strings.Contains(c.read(t), "worker-1") {
		t.Fatalf("stale worker-1 claim not removed:\n%s", c.read(t))
	}
}

func TestClaimDrainedWhenAllShipped(t *testing.T) {
	c := newTestStore(t, 2, time.Hour)
	now := time.Unix(1000, 0)

	for _, id := range []string{"T01", "T02"} {
		if _, res := c.claim(0, now); res != claimGot {
			t.Fatalf("claim %s: %d", id, res)
		}
		if !c.ship(id) {
			t.Fatalf("ship %s did not transition", id)
		}
	}
	if _, res := c.claim(0, now); res != claimDrained {
		t.Fatalf("want claimDrained after all shipped, got %d", res)
	}
}

func TestShipTransitionOnce(t *testing.T) {
	c := newTestStore(t, 1, time.Hour)
	if _, res := c.claim(0, time.Unix(1000, 0)); res != claimGot {
		t.Fatalf("claim: %d", res)
	}
	if !c.ship("T01") {
		t.Fatalf("first ship should transition")
	}
	if c.ship("T01") {
		t.Fatalf("second ship must be a no-op (guards double-count)")
	}
	if !strings.Contains(c.read(t), "- [x] `T01`") {
		t.Fatalf("ship did not mark box:\n%s", c.read(t))
	}
	if strings.Contains(c.read(t), "[claim:") {
		t.Fatalf("ship left a stale claim marker:\n%s", c.read(t))
	}
}

// TestClaimsSimShipsAll is the end-to-end honesty check: file-based claiming
// drains the whole backlog with no duplicated work.
func TestClaimsSimShipsAll(t *testing.T) {
	cfg := loop.Config{StallLimit: 3, MinCycleSecs: 120, Claims: true, ClaimTTLSecs: 3600}
	m := RunSim(StandardScenario(), cfg, 4)
	if m.Shipped != len(StandardScenario().Tickets) {
		t.Fatalf("claims run shipped %d, want %d (must drain, exit 0)", m.Shipped, len(StandardScenario().Tickets))
	}
	if m.Workers != 4 {
		t.Fatalf("workers=%d", m.Workers)
	}
}
