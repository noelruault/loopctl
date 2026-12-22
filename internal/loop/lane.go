package loop

import (
	"path/filepath"
	"strings"
)

// A LANE is one parallel builder group: a second runner for the same loop, pinned to a single backlog group, working in its OWN git worktree on its own branch.
//
// Lanes exist only when a human passes `--parallel --only <group>` to `loopctl <loop> start`. The gate is deliberate: in the simulator, four parallel workers cost about twice as much as one and finished in a bit over half the time (EXPERIMENTS.md).
//
// The worktree is not decoration. Two runners in ONE tree cannot work: the cycle prompt commits with `git add -A`, so one lane would stage the other's half-finished edits, and claim markers in backlog.md (internal/runner/claims.go) prevent duplicate TICKETS, not a shared index. A worktree per lane gives each its own index, which is what makes `git add -A` safe again.
//
// Assignment is explicit for the same reason there is no coordinator: claims across worktrees would need a claim store in a location every worktree shares, and that decision is open. With `--only`, two lanes cannot collide on ticket choice at all — nobody consults the selector.

// LaneConfig derives the config a lane runs under from the loop's serial config: its own worktree, its own branch, its own log, and docs paths inside the worktree — while the usage LEDGER stays the loop's, so `loopctl <loop> status` keeps reporting one lifetime spend for the whole loop rather than one per lane.
func LaneConfig(c Config, group string) Config {
	lane := c
	lane.Target = c.Target + "-" + group
	lane.Branch = c.Branch + "-" + group
	lane.Log = laneLog(c.Log, group)
	// Docs live inside the lane's worktree: same relative paths, new root.
	lane.Progress = swapRoot(c.Progress, c.Target, lane.Target)
	lane.Built = swapRoot(c.Built, c.Target, lane.Target)
	return lane
}

// laneLog puts a lane's log beside the loop's, suffixed with the group, so two lanes and the serial runner never interleave lines in one file.
func laneLog(log, group string) string {
	if log == "" {
		return ""
	}
	ext := filepath.Ext(log) // ".log"
	return strings.TrimSuffix(log, ext) + "-" + group + ext
}

// swapRoot re-roots a path from oldRoot to newRoot, returning it unchanged when it does not live under oldRoot (a config that points its docs somewhere else keeps them).
func swapRoot(path, oldRoot, newRoot string) string {
	if path == "" || !strings.HasPrefix(path, oldRoot) {
		return path
	}
	return newRoot + strings.TrimPrefix(path, oldRoot)
}

// LanePat is the pgrep pattern matching ONE lane of a loop. The loop's own Pat matches every lane too (they all carry `loop-runner <name> `), which is what makes `stop` stop the whole loop; this narrower pattern is what lets a second lane start while the first is up.
func LanePat(c Config, group string) string {
	return c.Pat + `.*--only ` + group + `( |$)`
}
