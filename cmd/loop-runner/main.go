// Command loop-runner is the cycle engine that drives one build loop. `loopctl <name> start` is what normally launches it.
//
//	loop-runner <name> [status|N] [--profile <name>] [--model <name>] [--parallel --only <group>]
//
// <name> selects loops/<name>.loop; "status" prints the queue + last log; a bare integer N caps the cycle count (default DEFAULT_MAX from the config); --profile picks a claude config directory from profiles.conf.
// The argv must keep the prefix `loop-runner <name> <N>`, so the supervisor's process match finds it.
//
// `--parallel --only <group>` runs this process as a LANE: pinned to one backlog group, in the worktree `<TARGET>-<group>` on branch `<BRANCH>-<group>`, logging to its own file but ledgering to the LOOP's usage ledger so one loop still reports one lifetime spend. `loopctl <loop> start` is what normally passes these; both are required together (see internal/loop/lane.go).
package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/loopctl/internal/runner"
	"github.com/noelruault/router"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "" {
		usage()
		return 1
	}
	name := args[0]

	reg, err := loop.DiscoverRegistry()
	if err != nil {
		fmt.Fprintln(os.Stderr, "loopctl:", err)
		return 1
	}
	cfg, err := reg.Load(name, "")
	if err != nil {
		// bash: `[ -r "$CFG" ] || { echo "loopctl: no config $CFG"; exit 1; }`
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	if len(args) > 1 && args[1] == "status" {
		if serr := runner.Status(cfg, cfg.Progress, os.Stdout, runner.SysGit()); serr != nil {
			return 1
		}
		return 0
	}

	sa, err := loop.ParseStartArgs(args[1:], cfg.DefaultMax)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loop-runner:", err)
		usage()
		return 1
	}
	// Both or neither: a half-given lane would silently run a SECOND full runner against the loop's own tree, where two cycles share one git index.
	if sa.Parallel != (sa.Only != "") {
		fmt.Fprintln(os.Stderr, "loop-runner: --parallel and --only <group> must be given together")
		return 1
	}

	// The lane's ledger stays the LOOP's, so `loopctl <loop> status` keeps one lifetime spend for the whole loop however many lanes ran.
	ledger := router.UsagePath(cfg.Log)
	if sa.Parallel {
		cfg = loop.LaneConfig(cfg, sa.Only)
	}
	r, err := runner.New(reg, cfg, sa.Profile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	r.Lane, r.Ledger, r.PinModel = sa.Only, ledger, sa.Model

	keepAwake()
	r.Run(sa.Max)
	return 0
}

// keepAwake holds off macOS IDLE system sleep for as long as this runner lives, by spawning `caffeinate -i -w <our pid>` — it waits on us, so it exits with us and no power assertion leaks.
// On battery the Mac idle-slept between cycles and froze the loop mid-run until someone touched the machine. A lid close, a forced sleep or a flat battery still sleeps the Mac: that path is covered instead by the limit wait being wall-clock (runner.resetDeadline), which sees the elapsed time on wake.
// No seam and no test — one exec of a system tool, best-effort by design; if it is missing or fails the loop runs exactly as it did before.
func keepAwake() {
	if runtime.GOOS != "darwin" {
		return
	}
	bin, err := exec.LookPath("caffeinate")
	if err != nil {
		return
	}
	_ = exec.Command(bin, "-i", "-w", strconv.Itoa(os.Getpid())).Start()
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: loop-runner <name> [status|N] [--profile <name>] [--model <name>] [--parallel --only <group>]")
}
