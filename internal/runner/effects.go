package runner

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// isCycleTimeout reports whether a cycle was KILLED by CYCLE_TIMEOUT rather than finishing. `timeout` exits 124 when it fires and 137 (128+SIGKILL) when the -k grace also elapses. The run loop needs this because it otherwise cannot tell the two apart: a cut-off 30-minute cycle logged
// `done in 30m1s — ` with a blank summary and consumed one of N, reading exactly like a no-op.
func isCycleTimeout(err error) bool {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode() == 124 || ee.ExitCode() == 137
	}
	return false
}

// --- executor: run one cycle (bash timeout/gtimeout + claude) -----------------

// sysExecutor is the live executor. It runs
//
//	timeout -k 20 <CYCLE_TIMEOUT>s claude -p --dangerously-skip-permissions --output-format json [--model M] [--effort E] [--max-budget-usd N] [--append-system-prompt <persona>] <prompt>
//
// when a `timeout`/`gtimeout` binary is on PATH, else claude directly. Combined stdout+stderr is captured (bash `2>&1`). A non-zero exit is returned as err but the captured output is still returned (the run loop inspects the text either way). --output-format json turns the cycle result into a machine-readable envelope (cost, tokens, turns) the runner ledgers; parseEnvelope falls back to raw text if the JSON never arrives (killed run, startup error).
type sysExecutor struct {
	timeoutBin string // resolved `timeout`/`gtimeout` path, or "" if neither present
	claude     string // resolved `claude` path (may be "" — caller checks upstream)
}

func newSysExecutor() *sysExecutor {
	e := &sysExecutor{timeoutBin: lookTimeout()}
	if p, err := exec.LookPath("claude"); err == nil {
		e.claude = p
	}
	return e
}

// diagnosticDirective steers a safe-mode diagnostic cycle: instead of attempting the blocked (red) ticket at full power, decompose it into two smaller, independently-shippable sub-tickets in the backlog and stop. The next normal cycle then builds the smaller work.
const diagnosticDirective = "SAFE MODE (diagnostic cycle): the top backlog ticket failed its green gate. Do NOT attempt to build it. Instead, split it into two smaller, independently-shippable sub-tickets of roughly half the scope each, replace it in the backlog with those two, and stop. Keep this cheap."

func (e *sysExecutor) runCycle(env []string, spec cycleSpec) (string, error) {
	claudeArgs := []string{"-p", "--dangerously-skip-permissions", "--output-format", "json"}
	if spec.Model != "" {
		claudeArgs = append(claudeArgs, "--model", spec.Model)
	}
	if spec.Effort != "" {
		claudeArgs = append(claudeArgs, "--effort", spec.Effort)
	}
	if spec.BudgetUSD > 0 {
		claudeArgs = append(claudeArgs, "--max-budget-usd", strconv.FormatFloat(spec.BudgetUSD, 'f', -1, 64))
	}
	if spec.Persona != "" {
		claudeArgs = append(claudeArgs, "--append-system-prompt", spec.Persona)
	}
	if spec.Diagnostic {
		// Safe-mode diagnostic cycle: re-scope, don't retry. Steer the cheap model to decompose the blocked ticket rather than attempt it whole.
		claudeArgs = append(claudeArgs, "--append-system-prompt", diagnosticDirective)
	}
	claudeArgs = append(claudeArgs, spec.Prompt)

	return runUnderTimeout(e.timeoutBin, e.claudeBin(), claudeArgs, env, spec.Timeout)
}

// runUnderTimeout runs bin under `timeout -k 20 <secs>s` when a timeout binary was found, else directly, and returns its combined stdout+stderr. A non-zero exit comes back as err WITH the output: the run loop inspects the text either way, and isCycleTimeout reads the 124/137 that only this wrapper can produce.
func runUnderTimeout(timeoutBin, bin string, args, env []string, d time.Duration) (string, error) {
	var cmd *exec.Cmd
	if timeoutBin != "" {
		secs := strconv.Itoa(int(d.Seconds())) + "s"
		cmd = exec.Command(timeoutBin, append([]string{"-k", "20", secs, bin}, args...)...)
	} else {
		cmd = exec.Command(bin, args...)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// lookTimeout resolves the GNU `timeout` (or macOS coreutils `gtimeout`) that wraps a cycle, or "" when neither is installed.
func lookTimeout() string {
	if p, err := exec.LookPath("timeout"); err == nil {
		return p
	}
	if p, err := exec.LookPath("gtimeout"); err == nil {
		return p
	}
	return ""
}

// claudeBin returns the resolved claude path, or the bare name if lookup failed (the caller gates on claude presence before Run, matching the bash `command -v claude`).
func (e *sysExecutor) claudeBin() string {
	if e.claude != "" {
		return e.claude
	}
	return "claude"
}

// --- clock --------------------------------------------------------------------

// sysClock is the live clock: wall time + real sleeps.
type sysClock struct{}

func (sysClock) now() time.Time { return time.Now() }
func (sysClock) sleep(d time.Duration) {
	if d > 0 {
		time.Sleep(d)
	}
}

// --- self-pause ---------------------------------------------------------------

// sysPauser realizes a self-pause by SIGSTOPping the runner's own process — the same signal `loopctl <name> pause` sends, so `loopctl status` shows the loop as paused and `loopctl <name> resume` (SIGCONT) continues it exactly where it parked. A stopped process burns nothing until then.
type sysPauser struct{}

func (sysPauser) pauseSelf() { _ = syscall.Kill(syscall.Getpid(), syscall.SIGSTOP) }

// --- log sink -----------------------------------------------------------------

// fileSink appends log lines to the logfile (bash `printf ... >> "$LOG"`). It also echoes to stdout when stdout is a TTY — optional per the spec, but cheap and matches the bash `[ -t 1 ]` live-view behavior; the load-bearing part is the append.
type fileSink struct{ path string }

func newFileSink(path string) *fileSink { return &fileSink{path: path} }

func (s *fileSink) write(line string) {
	if f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		f.WriteString(line + "\n")
		f.Close()
	}
	if isTTY(os.Stdout) {
		os.Stdout.WriteString(line + "\n")
	}
}

// isTTY reports whether f is a character device (a terminal), the Go equivalent of the bash `[ -t 1 ]`.
func isTTY(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
