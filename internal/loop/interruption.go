package loop

import (
	"encoding/json"
	"os"
	"strings"
)

// Interruption preserves the repository state of a cycle that ended before it could hand off cleanly.
type Interruption struct {
	TS       int64  `json:"ts"`
	Loop     string `json:"loop"`
	Run      string `json:"run,omitempty"`
	Cycle    int    `json:"cycle"`
	Class    string `json:"class"`
	Acct     string `json:"acct"`
	Branch   string `json:"branch"`
	Head     string `json:"head"`
	Dirty    int    `json:"dirty"`
	WaitSecs int    `json:"wait_secs,omitempty"`
	Tail     string `json:"tail,omitempty"`
	Resolved bool   `json:"resolved,omitempty"`
}

// InterruptedPath keeps recovery state beside the loop log so lifecycle commands and the runner resolve the same checkpoint.
func InterruptedPath(logPath string) string {
	if logPath == "" {
		return ""
	}
	return strings.TrimSuffix(logPath, ".log") + ".interrupted.jsonl"
}

// AppendInterruption is best-effort because failure to write recovery metadata must not strand a loop at its provider reset boundary.
func AppendInterruption(path string, rec Interruption) {
	if path == "" {
		return
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// UnresolvedInterruption returns the newest checkpoint without a later resolution record for the same cycle.
func UnresolvedInterruption(path string) (Interruption, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Interruption{}, false
	}
	type checkpoint struct {
		run   string
		cycle int
	}
	resolved := map[checkpoint]bool{}
	var open []Interruption
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec Interruption
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if rec.Resolved {
			resolved[checkpoint{run: rec.Run, cycle: rec.Cycle}] = true
			continue
		}
		open = append(open, rec)
	}
	for i := len(open) - 1; i >= 0; i-- {
		if !resolved[checkpoint{run: open[i].Run, cycle: open[i].Cycle}] {
			return open[i], true
		}
	}
	return Interruption{}, false
}
