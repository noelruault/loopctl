package loop

import (
	"os/exec"
	"regexp"
)

// cycleRe matches "cycle <N>" occurrences in a log, mirroring the bash
// `grep -oE 'cycle [0-9]+'` used by cmd_status.
var cycleRe = regexp.MustCompile(`cycle [0-9]+`)

// runPS runs `ps -o pid,ppid,state,etime,command -p <csv>` for the process tree and returns its raw output. Isolated here so it is the only OS touch in the status detail path.
func runPS(pidsCSV string) (string, error) {
	out, err := exec.Command("ps", "-o", "pid,ppid,state,etime,command", "-p", pidsCSV).Output()
	return string(out), err
}

// lookTail resolves the absolute path of `tail` on PATH, for the exec in cmd_log.
func lookTail() (string, error) { return exec.LookPath("tail") }

// ExitError carries a process exit code out of a command. The CLI maps it to os.Exit; a nil error means exit 0.
type ExitError struct{ Code int }

func (e ExitError) Error() string { return "exit " + itoa(e.Code) }

func errExit(code int) error { return ExitError{Code: code} }
