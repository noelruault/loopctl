package loop

// Reading a codex cycle's live transcript, the codex half of transcript.go.
//
// codex writes a per-session JSONL "rollout" under `$CODEX_HOME/sessions/<YYYY>/<MM>/<DD>/rollout-<ts>-<id>.jsonl`, and it grows while the cycle runs. Every shape below was read off a real codex cycle, not inferred.
//
// It carries one thing claude's transcript does not: the account's usage window (`rate_limits.primary.used_percent` + `resets_at`) on every token_count. That IS the bound on a codex loop, since it reports no dollar cost.

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// codexHome resolves where codex keeps sessions and auth. loopctl never rewrites CODEX_HOME — a codex loop uses whichever login the operator's environment points at.
func codexHome(getenv func(string) string) string {
	if h := getenv("CODEX_HOME"); h != "" {
		return h
	}
	if h := getenv("HOME"); h != "" {
		return filepath.Join(h, ".codex")
	}
	return ""
}

// codexHomes lists every home a cycle's rollout could be under, most authoritative first.
// The runner and the cockpit are separate processes, so the one watching need not have been launched with the CODEX_HOME the one running has — that mismatch is exactly how the cockpit goes blind at the moment an operator is looking, so the runner's own environment is asked first.
func codexHomes(getenv func(string) string, runnerPID int) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range []string{codexHomeOfPID(runnerPID), getenv("CODEX_HOME"), filepath.Join(getenv("HOME"), ".codex")} {
		if h == "" || h == ".codex" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

// codexHomeOfPID reads CODEX_HOME out of a running loop-runner's environment. Best-effort: `ps -E` only reports the environment of a process with the same uid, and a miss just falls through to the caller's own env.
func codexHomeOfPID(pid int) string {
	if pid <= 0 {
		return ""
	}
	out, err := exec.Command("ps", "-E", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	for _, field := range strings.Fields(string(out)) {
		if v, ok := strings.CutPrefix(field, "CODEX_HOME="); ok {
			return v
		}
	}
	return ""
}

// findCodexRollout picks the newest rollout written by a HEADLESS run in target.
// Both halves matter: `originator: codex_exec` is the analog of claude's `promptSource: "sdk"` and keeps a human's interactive session in the same repo from being read as the cycle.
func findCodexRollout(homes []string, target string) (string, bool) {
	if target == "" {
		return "", false
	}
	var files []string
	for _, home := range homes {
		found, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "*.jsonl"))
		files = append(files, found...)
	}
	sort.Slice(files, func(i, j int) bool { return fileModTime(files[i]).After(fileModTime(files[j])) })
	// Only the newest handful can be the cycle in flight; the rest is session history going back years.
	if len(files) > 20 {
		files = files[:20]
	}
	for _, f := range files {
		if isCodexCycleRollout(f, target) {
			return f, true
		}
	}
	return "", false
}

// isCodexCycleRollout reads only the session_meta record, which is the file's first line.
func isCodexCycleRollout(path, target string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 256*1024), 8*1024*1024)
	for sc.Scan() {
		var row struct {
			Type    string `json:"type"`
			Payload struct {
				CWD        string `json:"cwd"`
				Originator string `json:"originator"`
			} `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil || row.Type != "session_meta" {
			continue
		}
		return row.Payload.CWD == target && row.Payload.Originator == "codex_exec"
	}
	return false
}

// codexRow is the narrow view of one rollout record: the fields observed in a real cycle, nothing inferred.
type codexRow struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Payload   struct {
		Type   string `json:"type"`
		Model  string `json:"model"`
		Name   string `json:"name"`
		Input  string `json:"input"`
		CallID string `json:"call_id"`
		Info   struct {
			Total struct {
				InputTokens  int `json:"input_tokens"`
				CachedTokens int `json:"cached_input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"total_token_usage"`
		} `json:"info"`
		RateLimits struct {
			Primary struct {
				UsedPercent float64 `json:"used_percent"`
				ResetsAt    int64   `json:"resets_at"`
			} `json:"primary"`
		} `json:"rate_limits"`
	} `json:"payload"`
}

// parseCodexRollout folds a rollout into the same CycleActivity the cockpit already renders.
// Token totals are CUMULATIVE per record, so the last one wins: summing would multiply the bill by the number of model responses.
// No context decomposition (BaseTok/ByTool) — attributing it honestly needs per-response deltas the rollout does not carry.
func parseCodexRollout(r io.Reader, target string) CycleActivity {
	a := CycleActivity{}
	var pendingName, pendingDetail, pendingID string
	var pendingAt time.Time
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 256*1024), 8*1024*1024)
	for sc.Scan() {
		var row codexRow
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue
		}
		if !row.Timestamp.IsZero() {
			if a.Started.IsZero() {
				a.Started = row.Timestamp.Local()
			}
			a.Latest = row.Timestamp.Local()
		}
		p := row.Payload
		switch {
		case row.Type == "turn_context" && p.Model != "":
			a.Model = p.Model
		case p.Type == "token_count":
			a.Turns++
			a.InTok = p.Info.Total.InputTokens - p.Info.Total.CachedTokens
			a.CacheTok = p.Info.Total.CachedTokens
			a.OutTok = p.Info.Total.OutputTokens
			a.LimitPct = p.RateLimits.Primary.UsedPercent
			if p.RateLimits.Primary.ResetsAt > 0 {
				a.LimitResets = time.Unix(p.RateLimits.Primary.ResetsAt, 0).Local()
			}
		case p.Type == "custom_tool_call":
			pendingName, pendingDetail, pendingID, pendingAt = p.Name, codexToolDetail(p.Input, target), p.CallID, row.Timestamp.Local()
		case p.Type == "custom_tool_call_output":
			if pendingName == "" || (p.CallID != "" && p.CallID != pendingID) {
				continue
			}
			a.Recent = append(a.Recent, ToolCall{
				Name: pendingName, Detail: pendingDetail, At: pendingAt,
				Dur: row.Timestamp.Local().Sub(pendingAt),
			})
			pendingName, pendingDetail, pendingID = "", "", ""
		}
	}
	a.Tool, a.ToolArg, a.ToolAt = pendingName, pendingDetail, pendingAt
	return a
}

// codexCmdRe pulls the shell command out of a tool call. codex passes tool input as a JS snippet wrapping a JSON object (`await tools.exec_command({"cmd":"…","workdir":…})`), so the argument is found by key rather than by decoding the whole string.
var codexCmdRe = regexp.MustCompile(`"(?:cmd|command|path|file_path|search_query|query|url)"\s*:\s*("(?:[^"\\]|\\.)*")`)

func codexToolDetail(input, target string) string {
	if m := codexCmdRe.FindStringSubmatch(input); m != nil {
		var s string
		if json.Unmarshal([]byte(m[1]), &s) == nil {
			return firstLine(relTo(stripLeadingCd(s), target), 46)
		}
	}
	return firstLine(strings.TrimSpace(input), 46)
}

// CodexResetAt reports when the account's usage window reopens, as codex last recorded it.
// The runner needs this because codex's limit MESSAGE carries no reset time: without it a limit six days out is waited out in blind 30-minute retries, hundreds of them.
func CodexResetAt(c Config) (time.Time, bool) {
	a := readCodexActivity(c, os.Getenv, 0)
	if !a.Found || a.LimitResets.IsZero() {
		return time.Time{}, false
	}
	return a.LimitResets, true
}

// readCodexActivity is readActivity's codex counterpart.
func readCodexActivity(c Config, getenv func(string) string, runnerPID int) CycleActivity {
	path, ok := findCodexRollout(codexHomes(getenv, runnerPID), c.Target)
	if !ok {
		return CycleActivity{}
	}
	f, err := os.Open(path)
	if err != nil {
		return CycleActivity{}
	}
	defer f.Close()
	a := parseCodexRollout(f, c.Target)
	a.Path, a.Found = path, true
	return a
}
