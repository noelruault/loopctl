package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/noelruault/loopctl/internal/loop"
)

// tailBytes caps how much of the cycle's final output is kept on the record. Enough to recognize the limit message and the last thing the cycle said; not so much that the ledger becomes a log file.
const tailBytes = 400

type Interruption = loop.Interruption

// InterruptedPath is where a loop's interruption records live: beside the usage and observation ledgers, same convention, so all three are found and archived together.
func InterruptedPath(logPath string) string {
	return loop.InterruptedPath(logPath)
}

// repoState reads the target's branch, tip and dirty count. Best-effort by design: a missing git, a path that is not a repo, or a detached head yields empty strings and a zero count rather than an error, because a failure to describe the repo must never be the thing that stops a limit from being recorded. Nothing here writes to the repo.
func repoState(dir string) (branch, head string, dirty int) {
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	branch = run("rev-parse", "--abbrev-ref", "HEAD")
	head = run("rev-parse", "--short", "HEAD")
	if st := run("status", "--porcelain"); st != "" {
		dirty = len(strings.Split(st, "\n"))
	}
	return branch, head, dirty
}

// tailOf returns the last tailBytes of the cycle output with whitespace collapsed, so one record stays one line of JSON. Truncation is marked so a reader never mistakes a clipped tail for the whole reply.
func tailOf(out string) string {
	s := strings.Join(strings.Fields(out), " ")
	if len(s) <= tailBytes {
		return s
	}
	return "…" + s[len(s)-tailBytes:]
}

// appendInterruption writes one record as a JSON line. Append-only and best-effort: if the ledger cannot be written the cycle still proceeds to its reset wait, because losing the note is bad and losing the loop is worse.
func appendInterruption(path string, rec Interruption) {
	loop.AppendInterruption(path, rec)
}

// UnresolvedInterruption returns the newest record in the ledger that nothing has resolved yet, and whether one exists. A later record naming the same cycle with Resolved=true clears it, so recovery is recorded by appending rather than by rewriting history.
func UnresolvedInterruption(path string) (Interruption, bool) {
	return loop.UnresolvedInterruption(path)
}

func recoveryDirective(path string, rec Interruption) string {
	return fmt.Sprintf(`RECOVERY REQUIRED BY LOOPCTL

Cycle %d was interrupted by %s on profile %s at branch %q, HEAD %q, with %d uncommitted path(s). Treat the existing working tree as in-flight work owned by that cycle.
Checkpoint ledger: %q. This is loopctl control state; inspect it when diagnosing recovery, but do not edit or resolve it yourself.

Before following the normal loop prompt:
1. Confirm the current branch and inspect git status plus the complete staged and unstaged diff.
2. Identify the in-progress ticket from the repository's own backlog and built ledgers.
3. Continue only the coherent work already in flight. Do not fetch, rebase, reset, clean, discard edits, demand a clean tree, or start another ticket.
4. If the branch or edits cannot be reconciled with that ticket, end with exactly "pause: recovery checkpoint does not match the working tree".
5. Otherwise finish that ticket, run its required gates, commit it, update its ledgers, and do not start a second ticket in this cycle.

Loopctl will keep this recovery checkpoint open until a successful cycle leaves the repository clean.`, rec.Cycle, rec.Class, rec.Acct, rec.Branch, rec.Head, rec.Dirty, path)
}

func ensureInterruptionIgnored(target, path string) {
	if target == "" || path == "" {
		return
	}
	rel, err := filepath.Rel(target, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) || strings.ContainsAny(rel, "\r\n") {
		return
	}
	check := exec.Command("git", "check-ignore", "-q", "--", rel)
	check.Dir = target
	if check.Run() == nil {
		return
	}
	gitPath := exec.Command("git", "rev-parse", "--git-path", "info/exclude")
	gitPath.Dir = target
	out, err := gitPath.Output()
	if err != nil {
		return
	}
	exclude := strings.TrimSpace(string(out))
	if !filepath.IsAbs(exclude) {
		exclude = filepath.Join(target, exclude)
	}
	f, err := os.OpenFile(exclude, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "\n/%s\n", filepath.ToSlash(rel))
}
