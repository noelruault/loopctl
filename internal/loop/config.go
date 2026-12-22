package loop

import (
	"bufio"

	"fmt"
	"github.com/noelruault/router"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config is a fully-derived loop definition, the Go mirror of the bash load_loop function. Every field is resolved to its final value here (defaults applied, paths joined) so the callers never repeat the KIND-aware logic.
type Config struct {
	Key          string // filename stem (the map key + NAME override in bash)
	Label        string // NAME field if present, else Key
	Kind         string // "runner" (default) or "loop"
	Provider     string // PROVIDER: which agent CLI runs the cycle (ProviderClaude, the default, or ProviderCodex)
	Target       string // TARGET (required)
	Branch       string // BRANCH (informational, logged at run start)
	Source       string // SOURCE (read-only reference dir; informational)
	Docs         string // DOCS (runner only, drives Progress)
	Log          string // resolved log path
	Pat          string // pgrep pattern
	Built        string // resolved built.md ledger path
	Driver       string // DRIVER (loop only, required)
	DefaultMax   int    // DEFAULT_MAX
	CycleTimeout int    // CYCLE_TIMEOUT seconds (default 1800)
	StallLimit   int    // STALL_LIMIT: self-pause after this many suspicious cycles in a row — fast AND repeating the same summary (default 3; 0 disables the stall guard)
	MinCycleSecs int    // MIN_CYCLE_SECS: a cycle finishing under this is "suspiciously fast" — a real build runs for minutes (default 120; 0 = don't use duration, fall back to summary-repeat alone)
	Progress     string // docs dir holding backlog.md + built.md (runner+DOCS only)

	// Token/cost routing (runner only; all optional). MODEL/EFFORT thread straight to `claude --model/--effort` so a review loop can run on a cheaper model at low effort. CYCLE_BUDGET_USD becomes `claude --max-budget-usd` (the CLI stops the cycle at the cap); LOOP_BUDGET_USD is enforced by the runner across cycles from the usage ledger — the loop self-pauses when cumulative spend reaches it, so an unattended loop can never overspend silently.
	Model          string  // MODEL -> claude --model (empty = CLI default)
	Effort         string  // EFFORT -> claude --effort (empty = CLI default)
	CycleBudgetUSD float64 // CYCLE_BUDGET_USD -> claude --max-budget-usd (0 = off)
	LoopBudgetUSD  float64 // LOOP_BUDGET_USD: pause loop when ledger total reaches this (0 = off)

	// When several runners share ONE repo they have no shared mutex, so they coordinate through the backlog file. CLAIMS=1 makes a worker atomically claim the top unclaimed ticket (a marker written into the backlog line) before building, skip tickets already claimed, and evaporate claims older than CLAIM_TTL_SECS (a dead worker's ticket returns to the pool). Consumed by the loop simulator today; the field is here so a real multi-runner loop can opt in the same way.
	Claims       bool // CLAIMS=1 -> file-based ticket claiming instead of a shared queue
	ClaimTTLSecs int  // CLAIM_TTL_SECS: evaporate a claim older than this (default 3600)

	// Safe mode (spacecraft watchdog). When a cycle comes back RED (a failed gate), retrying the same blocked ticket at full power just burns tokens. With SAFE_MODE on, the runner instead drops to a single cheap DIAGNOSTIC cycle (SAFE_MODEL) that decomposes the blocked ticket into two smaller sub-tickets, then exits safe mode and resumes normal ops on the decomposed work. Off by default = current behavior.
	SafeMode  bool   // SAFE_MODE: enable the red -> diagnostic-split -> normal watchdog (default off)
	SafeModel string // SAFE_MODEL: cheap model for the diagnostic cycle (empty -> "haiku")

	// Waggle routing (runner only, optional). ROUTES maps a backlog ticket's difficulty to the model that cycle should run on — cheap models for easy tickets, strong models for hard ones — the way a bee's waggle dance sizes the trip to the find. The producer annotates each ticket with a difficulty marker ([dN] in backlog.md); before each cycle the runner reads the top
	// unshipped ticket's difficulty and picks the routed model. Empty (default)
	// = routing off, every cycle uses MODEL. A route table too weak for a ticket wastes the whole cycle, so map each difficulty to a model that can ship it.
	Routes router.RouteTable // ROUTES e.g. "1-2:haiku,3-4:sonnet,5:opus" (nil = off)
}

// rawFields holds the literal KEY="value" assignments read from a .loop file.
//
// NOTE ON THE PARSING CEILING: the bash sources the .loop file (`. "$cfg"`), so in principle a config could use shell/variable expansion. In practice every field is a literal string assignment (KEY="value" or bare KEY=value, with an optional trailing " # comment"). This parser deliberately does NOT implement shell expansion: it treats every value as a literal. That matches all real configs; a config relying on $-expansion would parse differently here.
type rawFields map[string]string

// parseLoopFile reads a .loop file into its literal KEY=value assignments.
func parseLoopFile(path string) (rawFields, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fields := rawFields{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if key, val, ok := parseAssignment(sc.Text()); ok {
			fields[key] = val
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return fields, nil
}

// parseAssignment parses a single `KEY="value"` / `KEY=value` line, tolerating a trailing ` # comment` and surrounding whitespace. It returns ok=false for blank lines, comment lines, and anything that is not a simple assignment.
func parseAssignment(line string) (key, value string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	eq := strings.IndexByte(line, '=')
	if eq <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:eq])
	if !isShellName(key) {
		return "", "", false
	}
	return key, unquoteValue(line[eq+1:]), true
}

// unquoteValue strips a surrounding pair of quotes from a value. For a quoted value the trailing text after the closing quote (e.g. a " # comment") is dropped. For a bare value everything up to the first unquoted `#` (preceded by whitespace, matching how a comment reads) is kept, then trimmed.
func unquoteValue(s string) string {
	s = strings.TrimLeft(s, " \t")
	if s == "" {
		return ""
	}
	if q := s[0]; q == '"' || q == '\'' {
		if end := strings.IndexByte(s[1:], q); end >= 0 {
			return s[1 : 1+end]
		}
		// Unterminated quote: take the rest verbatim.
		return s[1:]
	}
	// Bare value: strip an inline comment (" #...") if present.
	if i := strings.Index(s, " #"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// isShellName reports whether s is a plausible shell variable name.
func isShellName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c == '_':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// derive turns literal fields into a fully-resolved Config, mirroring bash load_loop's KIND-aware defaulting. here is the loopctl home dir (the bash
// $HERE), needed for the runner's DIR (unused by the ported commands but kept for parity with the bash contract).
func derive(key string, fields rawFields) (Config, error) {
	c := Config{
		Key:        key,
		Label:      key,
		Kind:       "runner",
		DefaultMax: 0,
	}
	if v := fields["NAME"]; v != "" {
		c.Label = v // bash: LABEL="$NAME" when NAME set; NAME itself reset to key.
	}
	if v := fields["KIND"]; v != "" {
		c.Kind = v
	}
	c.Provider = strings.ToLower(strings.TrimSpace(fields["PROVIDER"]))
	if c.Provider == "" {
		c.Provider = ProviderClaude
	}
	// An unknown provider is an ERROR, never a silent fall back to claude: a typo would otherwise run a codex loop's prompt and model name through the claude CLI, which fails per cycle in a way that reads like a model problem.
	if c.Provider != ProviderClaude && c.Provider != ProviderCodex {
		return Config{}, fmt.Errorf("loopctl: %s.loop PROVIDER=%q — known providers are %q and %q", key, c.Provider, ProviderClaude, ProviderCodex)
	}
	c.Target = fields["TARGET"]
	c.Branch = fields["BRANCH"]
	c.Source = fields["SOURCE"]
	c.Docs = fields["DOCS"]
	c.CycleTimeout = atoiDefault(fields["CYCLE_TIMEOUT"], 1800)
	c.StallLimit = atoiDefault(fields["STALL_LIMIT"], 3)
	c.MinCycleSecs = atoiDefault(fields["MIN_CYCLE_SECS"], 120)
	c.Model = fields["MODEL"]
	c.Effort = fields["EFFORT"]
	c.CycleBudgetUSD = atofDefault(fields["CYCLE_BUDGET_USD"], 0)
	c.LoopBudgetUSD = atofDefault(fields["LOOP_BUDGET_USD"], 0)
	routes, err := router.ParseRoutes(fields["ROUTES"])
	if err != nil {
		return Config{}, err
	}
	c.Routes = routes
	c.SafeMode = atobDefault(fields["SAFE_MODE"], false)
	c.SafeModel = fields["SAFE_MODEL"]
	c.Claims = atobDefault(fields["CLAIMS"], false)
	c.ClaimTTLSecs = atoiDefault(fields["CLAIM_TTL_SECS"], 3600)
	if c.Target == "" {
		return Config{}, fmt.Errorf("loopctl: %s.loop must set TARGET", key)
	}

	c.Log = fields["LOG"]
	if c.Log == "" {
		c.Log = filepath.Join(c.Target, ".backups", key+".log")
	}

	if c.Kind == "runner" {
		c.Pat = fields["PAT"]
		if c.Pat == "" {
			// The trailing space keeps "docs" from matching a sibling loop's "docs-review", which made stop/pause/status target the wrong loop; argv is always `loop-runner <name> <max> …`, so a space always follows the name.
			c.Pat = `loop-runner ` + key + ` `
		}
		c.Built = fields["BUILT"]
		if c.Built == "" {
			// bash: $TARGET/$DOCS/built.md — with empty DOCS this collapses to
			// $TARGET/built.md, which filepath.Join reproduces.
			c.Built = filepath.Join(c.Target, c.Docs, "built.md")
		}
		c.DefaultMax = atoiDefault(fields["DEFAULT_MAX"], 100000)
		if c.Docs != "" {
			c.Progress = filepath.Join(c.Target, c.Docs)
		}
	} else {
		c.Pat = fields["PAT"]
		if c.Pat == "" {
			return Config{}, fmt.Errorf("loopctl: %s.loop KIND=loop needs PAT", key)
		}
		c.Driver = fields["DRIVER"]
		if c.Driver == "" {
			return Config{}, fmt.Errorf("loopctl: %s.loop KIND=loop needs DRIVER", key)
		}
		built := fields["BUILT"]
		if filepath.IsAbs(built) {
			c.Built = built
		} else {
			if built == "" {
				built = "docs/built.md"
			}
			c.Built = filepath.Join(c.Target, built)
		}
		c.DefaultMax = atoiDefault(fields["DEFAULT_MAX"], 1000)
	}
	return c, nil
}

// atoiDefault parses a base-10 int, falling back to def on any non-numeric input
// (matching bash's tolerance of an unset/garbled DEFAULT_MAX).
func atoiDefault(s string, def int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// atobDefault parses a shell-ish boolean flag: "1", "true", "yes", "on" (any case) are true; "0", "false", "no", "off" are false; anything else — empty, malformed — falls back to def. Matches how a .loop would toggle SAFE_MODE=1.
func atobDefault(s string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

// ReadLoopBudget re-reads only LOOP_BUDGET_USD from a .loop file.
// The runner calls it after a budget pause so "raise it and resume" is true without a relaunch; every other field stays fixed at launch.
func ReadLoopBudget(path string) (float64, error) {
	fields, err := parseLoopFile(path)
	if err != nil {
		return 0, err
	}
	return atofDefault(fields["LOOP_BUDGET_USD"], 0), nil
}

// atofDefault parses a non-negative decimal (budget dollars); anything else — empty, malformed, negative — falls back to def, same spirit as atoiDefault.
func atofDefault(s string, def float64) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return def
	}
	return f
}
