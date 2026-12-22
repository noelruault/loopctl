package runner

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/noelruault/loopctl/internal/loop"
)

// Lane mode: this runner is a PARALLEL builder pinned to one backlog group, in its own git worktree on its own branch. Only `loopctl <loop> start --parallel --only <group>` creates one.
//
// Two things make a lane safe, and both live here because the runner is the only thing that can enforce them.
//
// It is PINNED. The lane never runs the selector, so two lanes cannot pick the same group with no coordinator between them.
//
// It does not touch the SHARED ledger files. `built.md`, `handoff.md` and `findings.md` are append-only prose that both branches would append to — `findings.md` is 196 KB of it, with 166 `findings.md:<line>` citations pointing into it from review-backlog.md, review.md and handoff.md. Two branches appending, then an agent resolving the conflict, is how a finding disappears silently. So a lane writes its findings to a NEW file per group, which cannot conflict, and the ledger + handoff lines are appended on the integration branch after the merge, by the merging cycle.

// forbiddenLaneFiles are the shared append-only ledgers a lane must not write. Base names, so the check is independent of the docs subdir.
var forbiddenLaneFiles = []string{"built.md", "handoff.md", "findings.md"}

// lanePreamble is prepended to the cycle prompt in lane mode. It overrides the three things the loop's own prompt would otherwise decide: where the work happens, how the ticket is chosen, and which files may be written.
func lanePreamble(cfg loop.Config, group string) string {
	findings := filepath.Join(cfg.Docs, "findings", group+".md")
	return fmt.Sprintf(`PARALLEL LANE — %s. This overrides the CWD, the ticket selection and the write rules in the prompt below. Everything else in it still applies, including the green gate and the in-cycle review.

CWD = %s (a git worktree of the loop's repo, dedicated to this lane). Branch = **%s**. You are the ONLY writer here.

WORK ONLY GROUP %s, and do NOT run scripts/loop-next.sh. You were assigned this group explicitly because there is no coordinator between lanes: another lane is building a different group right now, in its own worktree, and the selector cannot see it. Running the selector is how two lanes end up building the same tickets.

DO NOT WRITE %s — not one line, not even to append. Another lane is appending to those same files on its own branch, and merging two appends to a 196 KB prose file means an agent resolves the conflict, which is how a finding silently disappears. There are 166 `+"`findings.md:<line>`"+` citations pointing into findings.md, so its line numbers must not move either.

WRITE YOUR FINDINGS TO %s instead — a NEW file, so the merge is conflict-free. Everything you would have put in findings.md goes there, with the same standard: the numbers AND the argument for what they mean.

The ledger line, the handoff block and the review line for this group are written AFTER the merge, on the loop's own branch, by the cycle that integrates you. Do not write them here.

End with ONE line: %s, or `+"`pause: <reason>`"+` if the group cannot be finished.`,
		group, cfg.Target, cfg.Branch, group, strings.Join(forbiddenLaneFiles, ", "), findings, group)
}

// laneViolations returns the forbidden files a lane's commits touched. It reads git, so it catches a write the prompt was told not to make — a directive is not an interlock.
func laneViolations(changed []string) []string {
	var bad []string
	for _, f := range changed {
		for _, forbidden := range forbiddenLaneFiles {
			if filepath.Base(f) == forbidden {
				bad = append(bad, f)
			}
		}
	}
	return bad
}
