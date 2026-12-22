// Command loopctl is the Go port of the loopctl supervisor. It ports the read + file-move commands (list, sync, archived, unarchive, status overview, per-loop status, archive), the per-loop process-control commands (start, pause, resume, stop, log), and init (scaffold ONE self-reviewing loop — review is a blocking step inside the cycle, not a separate pair). No command remains deferred.
package main

import (
	"fmt"
	"os"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/loopctl/internal/runner"
)

func main() {
	reg, err := loop.DiscoverRegistry()
	if err != nil {
		fmt.Fprintln(os.Stderr, "loopctl:", err)
		os.Exit(1)
	}
	app := loop.New(reg)

	// `observations --backfill` replays the existing usage ledgers through the detectors before reporting, so a newly-added detector has evidence today instead of in three days. It lives here rather than in the loop package because the detectors are the runner's, and the runner imports loop.
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "observations" && hasFlag(args, "--backfill") {
		args = dropFlag(args, "--backfill")
		for _, c := range app.Configs(args[1:]) {
			n, berr := runner.Backfill(c)
			if berr != nil {
				fmt.Fprintf(os.Stderr, "loopctl: backfill %s: %v\n", c.Key, berr)
				continue
			}
			if n > 0 {
				fmt.Printf("backfilled %d observation(s) for %s from its ledger\n", n, c.Key)
			}
		}
	}

	err = app.Dispatch(args)
	if err == nil {
		return
	}
	var exit loop.ExitError
	if asExit(err, &exit) {
		os.Exit(exit.Code)
	}
	fmt.Fprintln(os.Stderr, "loopctl:", err)
	os.Exit(1)
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func dropFlag(args []string, flag string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a != flag {
			out = append(out, a)
		}
	}
	return out
}

// asExit is a tiny errors.As shim kept inline so main stays dependency-light.
func asExit(err error, target *loop.ExitError) bool {
	if e, ok := err.(loop.ExitError); ok {
		*target = e
		return true
	}
	return false
}
