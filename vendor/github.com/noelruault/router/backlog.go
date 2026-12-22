package router

// Backlog reading: resolve the difficulty of the ticket the NEXT cycle will build from a markdown checklist. It follows the same rules as loopctl's ticket selector: an unchecked "- [ ]" line whose id is not already in the built.md ledger (runner loops leave the checkbox unchecked and ledger ships in built.md) and whose optional "(needs: `id`)" dependency IS built. Plain checklists without a ledger or needs-annotations degrade gracefully: the first unchecked line decides.

import (
	"os"
	"strings"
)

// TopTicketDifficulty reads backlogPath and returns the [dN] difficulty of the first ELIGIBLE unchecked ticket. builtPath may be "" (no ledger). ok=false when the file is missing, no ticket is eligible, or the eligible ticket carries no [dN] marker (don't skip to a deeper annotated one — routing must key off THE ticket the cycle builds).
func TopTicketDifficulty(backlogPath, builtPath string) (int, bool) {
	if backlogPath == "" {
		return 0, false
	}
	data, err := os.ReadFile(backlogPath)
	if err != nil {
		return 0, false
	}
	built := builtIDs(builtPath)
	for line := range strings.SplitSeq(string(data), "\n") {
		t := strings.TrimSpace(line)
		if !Unchecked(t) {
			continue
		}
		if id := TicketID(t); id != "" && built[id] {
			continue // shipped, ledgered in built.md
		}
		if dep := needsID(t); dep != "" && !built[dep] {
			continue // dependency-inverted ticket: selector skips it too
		}
		return DifficultyMarker(t)
	}
	return 0, false
}

// DifficultyMarker extracts N from the first "[dN]" marker in s (N one or more digits). ok=false when there is no such marker.
func DifficultyMarker(s string) (int, bool) {
	i := strings.Index(s, "[d")
	if i < 0 {
		return 0, false
	}
	j := i + 2
	n := 0
	digits := 0
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		n = n*10 + int(s[j]-'0')
		j++
		digits++
	}
	if digits == 0 || j >= len(s) || s[j] != ']' {
		return 0, false
	}
	return n, true
}

// Unchecked reports whether a checklist line is an open item ("- [ ]" or
// "* [ ]", leading whitespace tolerated). Exported so checklist executors
// (cmd/router) select items with exactly the selector's notion of "open" instead of growing a subtly different regex.
func Unchecked(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "- [ ]") || strings.HasPrefix(t, "* [ ]")
}

// TicketID extracts the first `backticked-id` from a backlog line ("" if none). Exported: it doubles as the ledger summary key for executors, so the same id links a checklist line to its usage record.
func TicketID(s string) string {
	i := strings.IndexByte(s, '`')
	if i < 0 {
		return ""
	}
	j := strings.IndexByte(s[i+1:], '`')
	if j < 0 {
		return ""
	}
	return s[i+1 : i+1+j]
}

// needsID extracts the dependency id from a "(needs: `id`)" annotation ("" if none), tolerating a missing backtick like the selector does.
func needsID(s string) string {
	i := strings.Index(s, "(needs:")
	if i < 0 {
		return ""
	}
	rest := strings.TrimLeft(s[i+len("(needs:"):], " `")
	end := strings.IndexAny(rest, "`) ")
	if end < 0 {
		end = len(rest)
	}
	return rest[:end]
}

// builtIDs parses the built.md ledger into the set of shipped ids, accepting both line shapes the selector does: a `backticked` id anywhere, and the plain "- <id> ..." prefix form.
func builtIDs(path string) map[string]bool {
	ids := map[string]bool{}
	if path == "" {
		return ids
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ids
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		t := strings.TrimSpace(line)
		// A group ships as ONE ledger line naming every member id, so collect every backticked id: missing a member makes TopTicketDifficulty route the next cycle on a shipped ticket's difficulty.
		for rest := t; ; {
			i := strings.IndexByte(rest, '`')
			if i < 0 {
				break
			}
			j := strings.IndexByte(rest[i+1:], '`')
			if j < 0 {
				break
			}
			if id := rest[i+1 : i+1+j]; id != "" {
				ids[id] = true
			}
			rest = rest[i+1+j+1:]
		}
		if rest, ok := strings.CutPrefix(t, "- "); ok {
			if f := strings.Fields(rest); len(f) > 0 {
				ids[f[0]] = true
			}
		}
	}
	return ids
}
