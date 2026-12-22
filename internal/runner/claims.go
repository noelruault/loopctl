package runner

// STIGMERGY — file-based ticket coordination (ant pheromone trails).
//
// The idealized sim shares one queue through an in-memory mutex, so N workers
// never duplicate work. But REAL parallel runners on one repo have no shared
// mutex: they'd both grab the same top ticket and collide. Stigmergy coordinates
// through the ENVIRONMENT instead — the backlog file is the shared medium (the
// pheromone trail), with no coordinator:
//
//   - CLAIM: before building, a worker atomically claims the top unclaimed
//     unshipped ticket by writing a marker into its backlog line —
//     " [claim:worker-N:unixts]" — under an O_EXCL lockfile (models the
//     filesystem atomicity real runners would use: rename / O_EXCL).
//   - SKIP: a ticket already carrying a live claim by another worker is passed
//     over, so two workers never build the same ticket.
//   - EVAPORATE: a claim older than a TTL has faded (a dead ant's pheromone),
//     so a crashed worker's ticket returns to the pool — crucial for crash
//     recovery. TTL must exceed the longest single build so an in-flight claim
//     is never reclaimed under it.
//
// When every unshipped ticket is already live-claimed by other workers, the
// worker has nothing to claim though the backlog isn't drained: that is the
// real coordination cost, charged as a short wasted cycle (claimBlocked).

import (
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// claimRe matches the marker embedded in a backlog line: [claim:worker-N:unixts].
var claimRe = regexp.MustCompile(`\[claim:worker-(\d+):(\d+)\]`)

// claimStore coordinates workers purely through the backlog file. It holds no
// ticket state itself — every decision is read back from the file each cycle, so
// two independent OS processes sharing the file would coordinate identically.
type claimStore struct {
	backlog string        // shared backlog.md — the pheromone medium
	lock    string        // O_EXCL lockfile guarding each read-modify-write
	ttl     time.Duration // a claim older than this has evaporated
}

// claimResult is the outcome of a claim attempt.
type claimResult int

const (
	claimGot     claimResult = iota // holds a ticket to build (id returned)
	claimDrained                    // every ticket is shipped — stop
	claimBlocked                    // unshipped tickets remain but all live-claimed by others
)

// backlogLine is one parsed backlog row.
type backlogLine struct {
	raw      string // the full original line (mutated in place when claiming/shipping)
	isTicket bool
	shipped  bool
	id       string
	claimW   int   // worker index holding the claim, or -1 if none
	claimTS  int64 // unix seconds the claim was written
}

// parseBacklog parses the backlog into rows, preserving every line verbatim in
// raw so a rewrite reproduces the file (only claim/box edits change).
func parseBacklog(data string) []backlogLine {
	parts := strings.Split(data, "\n")
	lines := make([]backlogLine, 0, len(parts))
	for _, ln := range parts {
		bl := backlogLine{raw: ln, claimW: -1}
		if strings.HasPrefix(ln, "- [") && len(ln) >= 5 {
			bl.isTicket = true
			bl.shipped = ln[3] == 'x' || ln[3] == 'X'
			if i := strings.IndexByte(ln, '`'); i >= 0 {
				if j := strings.IndexByte(ln[i+1:], '`'); j >= 0 {
					bl.id = ln[i+1 : i+1+j]
				}
			}
			if m := claimRe.FindStringSubmatch(ln); m != nil {
				bl.claimW, _ = strconv.Atoi(m[1])
				bl.claimTS, _ = strconv.ParseInt(m[2], 10, 64)
			}
		}
		lines = append(lines, bl)
	}
	return lines
}

// setClaim writes (or refreshes) worker w's claim marker on a line.
func setClaim(raw string, w int, ts int64) string {
	return removeClaim(raw) + fmt.Sprintf(" [claim:worker-%d:%d]", w, ts)
}

// removeClaim strips any claim marker (and its leading space) from a line.
func removeClaim(raw string) string {
	loc := claimRe.FindStringIndex(raw)
	if loc == nil {
		return raw
	}
	start := loc[0]
	if start > 0 && raw[start-1] == ' ' {
		start--
	}
	return raw[:start] + raw[loc[1]:]
}

// setShipped flips an unshipped box to [x] (no-op if already shipped).
func setShipped(raw string) string {
	return strings.Replace(raw, "- [ ]", "- [x]", 1)
}

// acquire spins on an O_EXCL lockfile until it holds the exclusive lock. The
// critical section is a single in-memory read-modify-write (no clock advance),
// so contention resolves in a few scheduler yields — this is the real filesystem
// primitive, not a shared in-process mutex.
func (c *claimStore) acquire() {
	for {
		if f, err := os.OpenFile(c.lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
			f.Close()
			return
		}
		runtime.Gosched()
	}
}

func (c *claimStore) release() { os.Remove(c.lock) }

// write persists the rows via a temp file + atomic rename (mirrors how a real
// runner would replace the backlog without a torn read).
func (c *claimStore) write(lines []backlogLine) {
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l.raw)
	}
	tmp := c.backlog + ".tmp"
	if os.WriteFile(tmp, []byte(b.String()), 0o644) == nil {
		os.Rename(tmp, c.backlog)
	}
}

// evaporate drops any stale claim (older than now-ttl) not held by self; it
// returns whether the backlog was modified. A worker never evaporates its own
// claim — it refreshes it on the hold path.
func evaporate(lines []backlogLine, self int, cutoff int64) bool {
	changed := false
	for i := range lines {
		l := &lines[i]
		if l.isTicket && !l.shipped && l.claimW >= 0 && l.claimW != self && l.claimTS <= cutoff {
			l.raw = removeClaim(l.raw)
			l.claimW = -1
			changed = true
		}
	}
	return changed
}

// claim resolves worker w's ticket for this cycle, purely from the file:
//  1. evaporate stale claims (dead ants' pheromone fades),
//  2. if every ticket is shipped -> claimDrained,
//  3. if w already holds a live claim on an unshipped ticket -> keep building it
//     (refresh the timestamp),
//  4. else claim the TOP unclaimed unshipped ticket -> claimGot,
//  5. else every unshipped ticket is live-claimed by others -> claimBlocked.
func (c *claimStore) claim(w int, now time.Time) (id string, res claimResult) {
	c.acquire()
	defer c.release()

	data, _ := os.ReadFile(c.backlog)
	lines := parseBacklog(string(data))
	changed := evaporate(lines, w, now.Add(-c.ttl).Unix())

	unshipped := 0
	for i := range lines {
		if lines[i].isTicket && !lines[i].shipped {
			unshipped++
		}
	}
	if unshipped == 0 {
		if changed {
			c.write(lines)
		}
		return "", claimDrained
	}

	// 3. resume a ticket this worker already holds (e.g. a red build kept its claim).
	for i := range lines {
		if l := &lines[i]; l.isTicket && !l.shipped && l.claimW == w {
			l.raw = setClaim(l.raw, w, now.Unix())
			c.write(lines)
			return l.id, claimGot
		}
	}
	// 4. claim the top unclaimed unshipped ticket.
	for i := range lines {
		if l := &lines[i]; l.isTicket && !l.shipped && l.claimW < 0 {
			l.raw = setClaim(l.raw, w, now.Unix())
			c.write(lines)
			return l.id, claimGot
		}
	}
	// 5. contention: nothing left to claim, but the backlog isn't drained.
	if changed {
		c.write(lines)
	}
	return "", claimBlocked
}

// ship marks id shipped and clears its claim. It returns true only on a real
// unshipped->shipped transition, so a double-build (which the TTL prevents) can
// never inflate the shipped count.
func (c *claimStore) ship(id string) (transitioned bool) {
	c.acquire()
	defer c.release()

	data, _ := os.ReadFile(c.backlog)
	lines := parseBacklog(string(data))
	for i := range lines {
		if l := &lines[i]; l.isTicket && l.id == id {
			if l.shipped {
				return false
			}
			l.raw = removeClaim(setShipped(l.raw))
			c.write(lines)
			return true
		}
	}
	return false
}
