package loop

import (
	"os"
	"strings"
)

// State is the derived run-state of a loop, matching the bash dot vocabulary.
type State string

const (
	StateRunning State = "running"
	StatePaused  State = "paused"
	StateWaiting State = "waiting" // alive but idling: waiting out a usage-limit reset / offline / auth back-off
	StateStopped State = "stopped"
	StateDone    State = "done"
)

// dot returns the glyph the overview prints for a state.
func (s State) dot() string {
	switch s {
	case StateRunning:
		return "●"
	case StatePaused:
		return "◐"
	case StateWaiting:
		return "◔"
	case StateDone:
		return "✓"
	default:
		return "○"
	}
}

// Progress is the ledger-derived counts for a loop.
type Progress struct {
	Shipped int  // built.md lines matching ^(- [a-z]|`)
	Open    int  // backlog.md ^- [ ] lines whose id is NOT ledgered in built.md
	Tot     int  // Shipped+Open, only when backlog.md exists (else 0)
	HasTot  bool // whether Tot is meaningful (Progress dir + backlog.md present)
}

// countShipped counts built.md ledger lines: those starting with "- " + a lowercase letter, or a backtick. A missing file counts as 0.
// countShipped counts shipped TICKETS, not ledger lines: a grouped ship closes several ids on one line, and counting lines reported 0/39 for a loop that had shipped seven.
func countShipped(builtPath string) int {
	n := 0
	data, err := os.ReadFile(builtPath)
	if err != nil {
		return 0
	}
	// Deliberately NOT trimmed: an indented line is not a ledger entry, and isShippedLine's leading-space rejection is what says so.
	for line := range strings.SplitSeq(string(data), "\n") {
		if !isShippedLine(line) {
			continue
		}
		if ids := len(backtickedIDs(line)); ids > 0 {
			n += ids
			continue
		}
		n++
	}
	return n
}

func isShippedLine(line string) bool {
	if strings.HasPrefix(line, "`") {
		return true
	}
	if strings.HasPrefix(line, "- ") && len(line) > 2 {
		c := line[2]
		// A backtick counts too: the selector in the target repos matches ids by backtick, so a grouped ship writes "- `id` `id` <sha> — …" and the plain-prefix form alone read it as prose.
		return c == '`' || (c >= 'a' && c <= 'z')
	}
	return false
}

// countOpen counts backlog.md open-ticket lines ("- [ ] "), excluding tickets already ledgered in built.md. Runner loops leave the checkbox unchecked and record ships in built.md only, so a shipped ticket's line still reads
// "- [ ] `id` ..."; counting it open double-counts it in Tot (7 of 9 read as 7/16). Id semantics mirror the selector's (router's unexported ticketID/builtIDs). A line with no backticked id (plain checklist) stays open.
func countOpen(backlogPath, builtPath string) int {
	built := builtIDSet(builtPath)
	return countMatchingLines(backlogPath, func(line string) bool {
		if !strings.HasPrefix(line, "- [ ] ") {
			return false
		}
		if id := backtickedID(line); id != "" && built[id] {
			return false
		}
		return true
	})
}

// backtickedID extracts the first `backticked-id` from a line ("" if none), mirroring router's ticketID.
func backtickedID(s string) string {
	if ids := backtickedIDs(s); len(ids) > 0 {
		return ids[0]
	}
	return ""
}

// backtickedIDs extracts EVERY `backticked-id` on a line.
// Tickets ship in groups, so one ledger line routinely closes several ids; reading only the first left the rest counted as open forever, and the same first-id-only bug in the target repos' loop-next.sh re-served work that was already built.
func backtickedIDs(s string) []string {
	var ids []string
	for {
		i := strings.IndexByte(s, '`')
		if i < 0 {
			return ids
		}
		j := strings.IndexByte(s[i+1:], '`')
		if j < 0 {
			return ids
		}
		if id := s[i+1 : i+1+j]; id != "" {
			ids = append(ids, id)
		}
		s = s[i+j+2:]
	}
}

// builtIDSet parses built.md into the set of shipped ids, accepting the same two line shapes router's builtIDs does: a `backticked` id anywhere, and the plain "- <id> ..." prefix form. Missing/empty file yields an empty set.
func builtIDSet(path string) map[string]bool {
	ids := map[string]bool{}
	data, err := os.ReadFile(path)
	if err != nil {
		return ids
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		t := strings.TrimSpace(line)
		for _, id := range backtickedIDs(t) {
			ids[id] = true
		}
		if rest, ok := strings.CutPrefix(t, "- "); ok {
			if f := strings.Fields(rest); len(f) > 0 {
				ids[f[0]] = true
			}
		}
	}
	return ids
}

func countMatchingLines(path string, match func(string) bool) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for line := range strings.SplitSeq(string(data), "\n") {
		if match(line) {
			n++
		}
	}
	return n
}

// deriveProgress reads the ledgers for a config into a Progress. Tot is only populated when the loop has a Progress dir and that dir holds a backlog.md
// (matching the bash guard around the `tot=$((sh + op))` line).
func deriveProgress(c Config) Progress {
	p := Progress{Shipped: countShipped(c.Built)}
	if c.Progress != "" {
		backlog := c.Progress + "/backlog.md"
		if fileExists(backlog) {
			p.Open = countOpen(backlog, c.Built)
			p.Tot = p.Shipped + p.Open
			p.HasTot = true
		}
	}
	return p
}

// deriveState folds the live run-state and the ledger progress into the final
// State, applying the bash "done" rule: a stopped loop is "done" when either the backlog is fully shipped (tot>0 && open==0) or the tail of the log says
// "backlog empty".
func deriveState(running, paused bool, p Progress, logPath string) State {
	switch {
	case running && paused:
		return StatePaused
	case running:
		// A live process whose latest log line is a wait (usage-limit reset, offline gate, or auth back-off) is idling, not building — surface that as "waiting" so it doesn't masquerade as active work.
		if isWaitingLine(lastLogLine(logPath)) {
			return StateWaiting
		}
		return StateRunning
	}
	if (p.HasTot && p.Tot > 0 && p.Open == 0) || logTailHasBacklogEmpty(logPath, 40) {
		return StateDone
	}
	return StateStopped
}

// isWaitingLine reports whether a log line is the runner announcing a non-productive wait: a usage-limit reset ("… limited — waiting …"), the offline gate, or the auth back-off ("… not logged in …").
func isWaitingLine(line string) bool {
	l := strings.ToLower(line)
	return strings.Contains(l, "waiting") ||
		strings.Contains(l, "backing off") ||
		strings.Contains(l, "not logged in")
}

// pauseIntended reports whether the log's last line already announces a deliberate pause. The runner's own pause() logs "... pausing loop ..." right before it SIGSTOPs itself, and `loopctl pause` now does the same before it SIGSTOPs the tree — a frozen process can't log anything after, so this phrase is exactly what an intentional pause leaves behind.
func pauseIntended(logPath string) bool {
	return strings.Contains(strings.ToLower(lastLogLine(logPath)), "pausing loop")
}

// logTailHasBacklogEmpty reports whether any of the last n lines of the log contain "backlog empty" (case-insensitive), mirroring `tail -n 40 | grep -qi`.
func logTailHasBacklogEmpty(path string, n int) bool {
	for _, line := range logTail(path, n) {
		if strings.Contains(strings.ToLower(line), "backlog empty") {
			return true
		}
	}
	return false
}

// logTail returns the last n lines of a file (fewer if shorter, none if unreadable). Trailing blank line from a final newline is dropped, matching how
// `tail` treats a newline-terminated file.
func logTail(path string, n int) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	s := string(data)
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// lastLogLine returns the final non-empty-file log line, or "".
func lastLogLine(path string) string {
	lines := logTail(path, 1)
	if len(lines) == 0 {
		return ""
	}
	return lines[len(lines)-1]
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
