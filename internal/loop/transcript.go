package loop

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Reading the live cycle transcript.
//
// `claude -p` writes a JSONL transcript PER CYCLE under `<CLAUDE_CONFIG_DIR>/projects/<encoded cwd>/`, and it GROWS WHILE THE CYCLE RUNS — verified on a live cycle, 952,290 → 964,246 B over eight seconds, 101 assistant records deep.
// A finished cycle simply stops growing, and the next cycle opens a new file.
// That file is the only place the runner's own logs cannot reach: what the cycle is doing right now, which tool it is in, and how many tokens it has burned before the cycle ends and ledgers itself.
// Reading it costs nothing and needs no change to the runner, which is why `loopctl watch` prefers it over re-plumbing the cycle's output format.
//
// Everything parsed here is a field observed in a real transcript on 2026-08-03: `timestamp`, `message.model`, `message.usage.{input,output,cache_read}_tokens`, and `message.content[]` blocks of type `tool_use` / `tool_result`.
// Fields the format MIGHT carry but that were not observed are deliberately absent: no transcript examined contained `isSidechain` or a `Task` call, so nothing here claims to count subagents.

// CycleActivity is what one transcript says about the cycle in flight.
type CycleActivity struct {
	Model    string    // the model the cycle is actually running on, as the API reported it
	Started  time.Time // first timestamped record
	Latest   time.Time // last timestamped record; a stale Latest is itself the signal that nothing is happening
	Turns    int       // assistant messages
	InTok    int
	OutTok   int
	CacheTok int
	Tool     string     // the tool call still open, "" when the cycle is thinking rather than acting
	ToolArg  string     // that call's identifying argument
	ToolAt   time.Time  // when that open call started, for its running duration
	Recent   []ToolCall // completed calls, oldest first
	Path     string     // the transcript this came from
	Found    bool

	// The account's usage window (codex only, zero = unknown): the only real bound on a loop whose provider reports no dollar cost, so the cockpit shows it where a budget would go.
	LimitPct    float64
	LimitResets time.Time

	// The context decomposition: WHY this cycle's cache read is the size it is.
	//
	// A cycle's cache-read total is not one number you can act on. It decomposes exactly, and the decomposition names the lever:
	//
	//	total cache read  =  base x turns  +  SUM over additions of (added_i x turns remaining after i)
	//
	// Every token that enters the context is re-paid on every later turn, so a 5k tool result at turn 20 of 300 costs 1.4M. Validated against a real 360-turn cycle: the model predicted 63,073,231 tokens against 62,762,204 actually ledgered, 0.5% out.
	// This is what makes the difference between "slice the docs" and "stop pasting command output" a measurement rather than a guess.
	BaseTok    int        // context at turn 1: the prompt, the system preamble, whatever was loaded before the first tool call
	ContextEnd int        // context at the last turn, so growth is visible
	BaseRepaid int        // BaseTok x turns — what the prompt cost over the whole cycle
	ByTool     []ToolCost // per tool, ranked by what it cost re-paying
}

// ToolCost is one tool's contribution to a cycle's context bill.
type ToolCost struct {
	Tool     string
	Calls    int
	AddedTok int // tokens this tool's results put INTO the context
	Repaid   int // those tokens multiplied by the turns that followed — the actual cost
}

// ToolCall is one finished tool use: what it was, on what, and how long it took.
type ToolCall struct {
	Name   string
	Detail string // the most identifying argument — a command, a path, a pattern
	At     time.Time
	Dur    time.Duration
	Failed bool
}

// projectDirName is claude's encoding of a working directory into a projects/ subdir name: every `/` and `.` becomes `-`. Verified against real directories.
func projectDirName(target string) string {
	r := strings.NewReplacer("/", "-", ".", "-")
	return r.Replace(target)
}

// transcriptCandidates lists transcript files that could belong to a loop, newest first, across the given claude config directories (a cycle's transcript lands under whichever profile it runs on).
//
// keys are working directories: claude keys projects/ on the PROCESS cwd, which for a cycle is the loopctl home, because the prompt's `cd` into the target does not move the process.
func transcriptCandidates(dirs, keys []string) []string {
	seen := map[string]bool{}
	var files []string
	for _, d := range dirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		for _, key := range keys {
			if key == "" {
				continue
			}
			found, _ := filepath.Glob(filepath.Join(d, "projects", projectDirName(key), "*.jsonl"))
			files = append(files, found...)
		}
	}
	sort.Slice(files, func(i, j int) bool { return fileModTime(files[i]).After(fileModTime(files[j])) })
	return files
}

func fileModTime(p string) time.Time {
	info, err := os.Stat(p)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// findTranscript picks the transcript of the loop's CURRENT cycle.
//
// Newest-file-wins is not enough, and neither is "contains the prompt". A human running claude in the same directory writes transcripts to the same place, and any session that merely READ the prompt file contains its text too — this session did, and matched. Two properties together are decisive, and both sit in the file's first user record:
//   - `promptSource: "sdk"`, which is what a headless `claude -p` run records and a typed session never does;
//   - the message content STARTS WITH the prompt's first line, because for a cycle the prompt IS the input rather than something quoted inside it.
//
// One transcript is written per cycle, so newest-that-matches is the cycle in flight, and a finished cycle simply stops growing.
func findTranscript(dirs, keys []string, promptFile string) (string, bool) {
	mark := promptFingerprint(promptFile)
	for _, f := range transcriptCandidates(dirs, keys) {
		if isCycleTranscript(f, mark) {
			return f, true
		}
	}
	return "", false
}

// isCycleTranscript reports whether a transcript was written by a headless cycle running this loop's prompt. It reads only as far as the first user record, which sits near the top of the file, so testing a dozen candidates stays cheap enough to do on every redraw.
func isCycleTranscript(path, mark string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 256*1024), 8*1024*1024)
	for sc.Scan() {
		var row struct {
			Type         string `json:"type"`
			PromptSource string `json:"promptSource"`
			Message      struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &row) != nil || row.Type != "user" {
			continue
		}
		if row.PromptSource != "sdk" {
			return false // a typed session, however recent
		}
		if mark == "" {
			return true
		}
		var text string
		if json.Unmarshal(row.Message.Content, &text) != nil {
			return false // a content array means tool traffic, not the opening prompt
		}
		return strings.HasPrefix(strings.TrimSpace(text), mark)
	}
	return false
}

// promptFingerprint is the prompt's first line, which the runner hands to claude verbatim.
func promptFingerprint(promptFile string) string {
	data, err := os.ReadFile(promptFile)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(data), "\n")
	line = strings.TrimSpace(line)
	if len(line) > 60 {
		line = line[:60]
	}
	return line
}

// transcript row shapes, narrowed to the fields observed in a real file.
type tRow struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Message   struct {
		Model   string     `json:"model"`
		Content []tContent `json:"content"`
		Usage   usage      `json:"usage"`
	} `json:"message"`
}

// usage is the per-message token accounting. cache_creation matters as much as cache_read: on the FIRST call of a cycle the prompt is being written to the cache, so it shows up as creation and a reader that ignored it would report a base of zero.
type usage struct {
	In          int `json:"input_tokens"`
	Out         int `json:"output_tokens"`
	CacheRead   int `json:"cache_read_input_tokens"`
	CacheCreate int `json:"cache_creation_input_tokens"`
}

func (u usage) hasAny() bool { return u.In+u.Out+u.CacheRead+u.CacheCreate > 0 }

type tContent struct {
	Type    string          `json:"type"`
	Name    string          `json:"name"`
	Input   json.RawMessage `json:"input"`
	IsError bool            `json:"is_error"`
}

// parseTranscript folds a transcript into the activity picture. It is a full re-read rather than an incremental tail: a redraw is once a second and correctness after a mid-file rewrite is worth more than the milliseconds.
// Measured 2026-08-06 (EXPERIMENTS.md, the seam axis): 418 MB/s, so 14 ms for a typical 5.7 MB transcript and 64 ms for the largest observed (26.5 MB) — 1.4% to 6.4% of one core at a 1 Hz redraw. Go incremental only if a transcript is ever seen an order of magnitude past that.
func parseTranscript(r io.Reader, target string) CycleActivity {
	a := CycleActivity{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 256*1024), 8*1024*1024)
	// An open call is one tool_use with no tool_result yet; the transcript is strictly ordered, so a single pending slot is enough.
	var pendingName, pendingDetail string
	var pendingAt time.Time
	// Context accounting. prevCtx is the context size at the previous assistant message; a jump since then is what the last tool result added.
	prevCtx := -1
	lastTool := ""
	var adds []contextAdd
	for sc.Scan() {
		var row tRow
		if json.Unmarshal(sc.Bytes(), &row) != nil {
			continue // metadata rows and torn lines are not worth failing over
		}
		if !row.Timestamp.IsZero() {
			if a.Started.IsZero() {
				a.Started = row.Timestamp.Local()
			}
			a.Latest = row.Timestamp.Local()
		}
		if row.Type == "assistant" && row.Message.Usage.hasAny() {
			a.Turns++
			ctx := row.Message.Usage.CacheRead + row.Message.Usage.CacheCreate
			if a.BaseTok == 0 {
				a.BaseTok = ctx + row.Message.Usage.In
			}
			a.ContextEnd = ctx
			if prevCtx >= 0 && ctx > prevCtx && lastTool != "" {
				adds = append(adds, contextAdd{Turn: a.Turns, Tool: lastTool, Added: ctx - prevCtx})
			}
			prevCtx = ctx
			if row.Message.Model != "" && row.Message.Model != "<synthetic>" {
				a.Model = row.Message.Model
			}
			a.InTok += row.Message.Usage.In
			a.OutTok += row.Message.Usage.Out
			a.CacheTok += row.Message.Usage.CacheRead
		}
		for _, c := range row.Message.Content {
			switch c.Type {
			case "tool_use":
				pendingName, pendingDetail, pendingAt = c.Name, toolDetail(c.Input, target), row.Timestamp.Local()
				lastTool = c.Name
			case "tool_result":
				if pendingName == "" {
					continue
				}
				a.Recent = append(a.Recent, ToolCall{
					Name: pendingName, Detail: pendingDetail, At: pendingAt,
					Dur: row.Timestamp.Local().Sub(pendingAt), Failed: c.IsError,
				})
				pendingName, pendingDetail = "", ""
			}
		}
	}
	a.Tool, a.ToolArg, a.ToolAt = pendingName, pendingDetail, pendingAt
	a.attribute(adds)
	return a
}

// contextAdd is one observed jump in context size, and the tool call that preceded it.
type contextAdd struct {
	Turn  int
	Tool  string
	Added int
}

// attribute folds the observed context jumps into a per-tool bill. It runs after the scan because a token's cost depends on how many turns FOLLOWED it, which is only known once the transcript ends.
func (a *CycleActivity) attribute(adds []contextAdd) {
	if a.Turns == 0 {
		return
	}
	a.BaseRepaid = a.BaseTok * a.Turns
	byTool := map[string]*ToolCost{}
	for _, add := range adds {
		t := byTool[add.Tool]
		if t == nil {
			t = &ToolCost{Tool: add.Tool}
			byTool[add.Tool] = t
		}
		t.AddedTok += add.Added
		// Re-paid on every turn after the one that added it.
		if left := a.Turns - add.Turn; left > 0 {
			t.Repaid += add.Added * left
		}
	}
	for _, t := range byTool {
		a.ByTool = append(a.ByTool, *t)
	}
	sort.Slice(a.ByTool, func(i, j int) bool { return a.ByTool[i].Repaid > a.ByTool[j].Repaid })
	// Call counts come from the calls actually seen, not from the jumps: a tool can run without growing the context, and reporting 3 calls when it made 78 would misdirect the lever.
	counts := map[string]int{}
	for _, c := range a.Recent {
		counts[c.Name]++
	}
	if a.Tool != "" {
		counts[a.Tool]++
	}
	for i := range a.ByTool {
		if n := counts[a.ByTool[i].Tool]; n > 0 {
			a.ByTool[i].Calls = n
		}
	}
}

// Detail is the open call's identifying argument, for the cockpit's "now" line.
func (a CycleActivity) Detail() string { return a.ToolArg }

// toolDetail picks the one argument that identifies a call, so a row reads like the work rather than like JSON. The keys are the tool schemas' own: command for Bash, file_path for the file tools, pattern for the searches.
//
// Paths are shown relative to the loop's target repo and a leading `cd <target> &&` is dropped, because every cycle command carries both and an absolute path eats the column before reaching the part that identifies the call.
func toolDetail(input json.RawMessage, target string) string {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "pattern", "path", "prompt", "description", "url"} {
		if v, ok := m[k].(string); ok && v != "" {
			return firstLine(relTo(stripLeadingCd(v), target), 46)
		}
	}
	return ""
}

// relTo strips the target repo prefix from a path or command so `…/app/src/main.go` reads as `src/main.go`.
func relTo(s, target string) string {
	if target == "" {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, target+"/", ""), target, ".")
}

// stripLeadingCd drops a `cd <path> && ` prefix. Every cycle command carries one because the prompt tells the agent to work in the target repo, and printing it costs the whole column while identifying nothing.
func stripLeadingCd(cmd string) string {
	if !strings.HasPrefix(cmd, "cd ") {
		return cmd
	}
	if i := strings.Index(cmd, "&& "); i > 0 {
		return strings.TrimSpace(cmd[i+3:])
	}
	return cmd
}

// readActivity finds and parses the loop's live transcript in one call. home is the loopctl home, which is the cycle process's cwd and therefore where its transcript is keyed; dirs are the claude config directories to look in.
func readActivity(c Config, promptFile, home string, dirs []string) CycleActivity {
	path, ok := findTranscript(dirs, []string{home, c.Target}, promptFile)
	if !ok {
		return CycleActivity{}
	}
	f, err := os.Open(path)
	if err != nil {
		return CycleActivity{}
	}
	defer f.Close()
	a := parseTranscript(f, c.Target)
	a.Path, a.Found = path, true
	return a
}

// ContextBill is the exported decomposition of a finished cycle's cache-read bill, for the runner's self-observation. It answers WHICH lever applies, which a single cache-read total cannot.
type ContextBill struct {
	Turns      int
	CacheTok   int
	BaseTok    int
	ContextEnd int
	BaseRepaid int
	Top        string // the tool that cost the most re-paying, "" when the prompt itself did
	TopRepaid  int
	TopCalls   int
	TopAdded   int
}

// CycleContext reads the loop's current cycle transcript and returns its context bill. Exported because the detectors live in the runner package and the transcript reader lives here; ok is false when no cycle transcript is found (a cycle that has not started writing one yet).
func CycleContext(c Config, promptFile, home string, acct AccountEnv) (ContextBill, bool) {
	a := readActivity(c, promptFile, home, []string{acct.claudeDir(os.Getenv)})
	if !a.Found || a.Turns == 0 {
		return ContextBill{}, false
	}
	b := ContextBill{
		Turns: a.Turns, CacheTok: a.CacheTok, BaseTok: a.BaseTok,
		ContextEnd: a.ContextEnd, BaseRepaid: a.BaseRepaid,
	}
	if len(a.ByTool) > 0 && a.ByTool[0].Repaid > a.BaseRepaid {
		t := a.ByTool[0]
		b.Top, b.TopRepaid, b.TopCalls, b.TopAdded = t.Tool, t.Repaid, t.Calls, t.AddedTok
	}
	return b, true
}
