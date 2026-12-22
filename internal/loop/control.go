package loop

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

// controller is the seam for the side effects of process control: launching a detached child, sending signals to pids, and the deliberate waits (the bash sleep 1 / sleep 2 / sleep 1). Production uses sysController; tests inject a fake that records launches + signals and never touches a real process. This mirrors the existing prober seam.
type controller interface {
	// launch starts cmd (argv[0] + argv[1:]) detached from the controlling terminal, with its working directory set to dir, its environment set to env, and stdout+stderr appended to logPath. It mirrors the bash `nohup ... >> "$LOG" 2>&1 & disown`.
	launch(argv []string, dir string, env []string, logPath string) error
	// signal sends sig to a single pid. Errors are swallowed by callers (the bash pipes `kill` to /dev/null), so the return value exists only for the fake to assert against.
	signal(pid int, sig syscall.Signal) error
	// sleep waits for d, matching the bash post-launch / post-TERM / post-KILL settles. The fake makes it instant.
	sleep(d time.Duration)
}

// sysController is the live controller: real fork/exec, real signals, real sleeps.
type sysController struct{}

func (sysController) launch(argv []string, dir string, env []string, logPath string) error {
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer logf.Close()

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = logf
	cmd.Stderr = logf
	// Detach: new session (setsid) so the child survives loopctl exiting and is not killed by a terminal hangup — the Go equivalent of nohup + disown.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Release the child so it becomes a background/detached process (no zombie, no wait).
	return cmd.Process.Release()
}

func (sysController) signal(pid int, sig syscall.Signal) error {
	// The bash sends `kill -SIG <pids>` to each pid individually; a stale pid just fails harmlessly. We keep the same per-pid granularity.
	return syscall.Kill(pid, sig)
}

func (sysController) sleep(d time.Duration) { time.Sleep(d) }

// signalTree sends sig to every pid in root's live tree (bash `kill -SIG $(tree_pids "$p")`). It snapshots the tree via the prober, then signals each pid in tree order.
func (a *App) signalTree(root int, sig syscall.Signal) {
	_, children := snapshotTree(a.Prober, []int{root})
	for _, p := range treePIDs(root, children) {
		a.Ctl.signal(p, sig)
	}
}
