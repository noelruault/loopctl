package loop

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// Pause mirrors bash cmd_pause: SIGSTOP the whole tree. Not-running is an error (exit 1); already-paused is a no-op success (exit 0).
func (a *App) Pause(c Config) error {
	pid, running, paused := probeState(a.Prober, c.Pat)
	if !running {
		a.printf("%s not running.\n", c.Key)
		return errExit(1)
	}
	if paused {
		a.printf("%s already paused.\n", c.Key)
		return nil
	}
	// Record intent BEFORE stopping the tree: a frozen process can't log anything after, so this is the only chance to tell a later `status` this freeze was ours.
	appendLog(c.Log, c.Label, a.now(), fmt.Sprintf("operator pausing loop (resume: loopctl %s resume)", c.Key))
	a.signalTree(pid, syscall.SIGSTOP)
	a.printf("%s paused (pid %d). resume: loopctl %s resume\n", c.Key, pid, c.Key)
	return nil
}

// Resume mirrors bash cmd_resume: SIGCONT the whole tree. Symmetric to Pause: not-running is an error (exit 1); not-paused is a no-op success (exit 0).
//
// It takes no options: the profile and model are fixed at launch, and accepting a flag here only to ignore it would leave the operator believing the loop had changed.
func (a *App) Resume(c Config, args []string) error {
	if len(args) > 0 {
		a.printf("loopctl: resume takes no options (got %q); to change the profile or model, stop %s and start it again.\n", args[0], c.Key)
		return errExit(2)
	}
	pid, running, paused := probeState(a.Prober, c.Pat)
	if !running {
		a.printf("%s not running.\n", c.Key)
		return errExit(1)
	}
	a.printRecoveryState(c)
	if !paused {
		a.printf("%s not paused.\n", c.Key)
		return nil
	}
	a.signalTree(pid, syscall.SIGCONT)
	a.printf("%s resumed (pid %d).\n", c.Key, pid)
	return nil
}

func (a *App) printRecoveryState(c Config) {
	if rec, ok := UnresolvedInterruption(InterruptedPath(c.Log)); ok {
		a.printf("%s recovery armed: interrupted cycle %d left %d uncommitted path(s) at %s; the next cycle will inspect and continue them before selecting new work.\n", c.Key, rec.Cycle, rec.Dirty, rec.Head)
	}
}

// Stop mirrors bash cmd_stop: SIGCONT (so a paused tree can receive TERM), then SIGTERM the tree, wait ~2s; if anything survives, SIGKILL and wait ~1s; report "stopped" or the survivors line. Not-running is a no-op success (exit 0), matching the bash `return 0`.
func (a *App) Stop(c Config) error {
	pid, running, _ := probeState(a.Prober, c.Pat)
	if !running {
		a.printf("%s not running.\n", c.Key)
		return nil
	}
	// SIGCONT first: a SIGSTOPped process won't act on SIGTERM until continued.
	a.signalTree(pid, syscall.SIGCONT)
	a.signalTree(pid, syscall.SIGTERM)
	a.Ctl.sleep(2 * time.Second)

	if p, alive, _ := probeState(a.Prober, c.Pat); alive {
		a.signalTree(p, syscall.SIGKILL)
		a.Ctl.sleep(1 * time.Second)
	}
	if _, alive, _ := probeState(a.Prober, c.Pat); alive {
		a.printf("%s stop: survivors — 'loopctl %s status'.\n", c.Key, c.Key)
		return nil
	}
	endRunForPID(RunsPath(c.Log), c.Key, pid, a.now(), "operator stop")
	a.printf("%s stopped.\n", c.Key)
	return nil
}

// Log mirrors bash cmd_log: exec `tail -f <LOG>`, replacing the current process so Ctrl-C behaves like the shell's. Not unit-tested — it never returns on success.
func (a *App) Log(c Config) error {
	tail, err := lookTail()
	if err != nil {
		return err
	}
	return syscall.Exec(tail, []string{"tail", "-f", c.Log}, os.Environ())
}

// appendLog appends one timestamped line to a loop's log, in the runner's own "<F T> [<Label>] <msg>" format. Best effort: an unwritable log must never block pause/resume/heal.
func appendLog(path, label string, now time.Time, msg string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s [%s] %s\n", now.Format("2006-01-02 15:04:05"), label, msg)
}

// healIfStray SIGCONTs root's tree when it is frozen with no pause recorded in the log — a stray SIGSTOP, a pause that raced the marker write, or an editor's job control. A recorded pause (self-pause or `loopctl pause`) is left alone: fighting a deliberate pause would be worse than the bug this closes.
func (a *App) healIfStray(c Config, root int) (healed bool) {
	if pauseIntended(c.Log) {
		return false
	}
	a.signalTree(root, syscall.SIGCONT)
	appendLog(c.Log, c.Label, a.now(), fmt.Sprintf("loopctl: resumed a stray freeze — no pause was recorded before pid %d stopped", root))
	return true
}
