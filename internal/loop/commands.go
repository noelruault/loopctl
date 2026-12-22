package loop

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// App wires a Registry to a process prober, a process controller, a git runner, and an output writer. The CLI builds one; tests build one with a fake prober + fake controller (+ fake git for init) and a temp-dir registry.
type App struct {
	Reg    *Registry
	Prober prober
	Ctl    controller
	Git    gitRunner
	Out    io.Writer
	// Now is the clock. The fleet and cockpit views print elapsed times and countdowns, so tests pin it; production leaves it nil and gets time.Now.
	Now func() time.Time
}

// now is the App's clock, defaulting to the real one.
func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// New returns an App using the live system prober/controller/git and stdout.
func New(reg *Registry) *App {
	return &App{Reg: reg, Prober: sysProber{}, Ctl: sysController{}, Git: sysGit{}, Out: os.Stdout}
}

func (a *App) printf(format string, args ...any) { fmt.Fprintf(a.Out, format, args...) }
func (a *App) println(s string)                  { fmt.Fprintln(a.Out, s) }

// Configs resolves the loops named in args, or every subscribed loop when none are named. Exported for the CLI's pre-dispatch hooks (backfill), which must pick the same loops the command will report on.
func (a *App) Configs(args []string) []Config {
	var out []Config
	for _, name := range args {
		if c, err := a.Reg.Load(name, ""); err == nil {
			out = append(out, c)
		}
	}
	if len(out) > 0 {
		return out
	}
	return a.allConfigs()
}

// allConfigs loads every subscribed loop, skipping any whose config will not parse — the same tolerance the overview has.
func (a *App) allConfigs() []Config {
	keys, _ := a.Reg.ListLoops()
	var out []Config
	for _, k := range keys {
		if c, err := a.Reg.Load(k, ""); err == nil {
			out = append(out, c)
		}
	}
	return out
}

// List mirrors the bash `list` command.
func (a *App) List() error {
	a.println("subscribed loops:")
	loops, _ := a.Reg.ListLoops()
	for _, k := range loops {
		a.printf("  %s\n", k)
	}
	a.printf("default: %s\n", a.Reg.DefaultLoop())
	if archived, _ := a.Reg.ListArchived(); len(archived) > 0 {
		a.println("archived ('loopctl archived' for detail):")
		for _, k := range archived {
			a.printf("  %s\n", k)
		}
	}
	return nil
}

// Archived mirrors the bash `archived` detail roster.
func (a *App) Archived() error {
	a.println("archived loops (loopctl unarchive <name> to restore):")
	archived, _ := a.Reg.ListArchived()
	for _, k := range archived {
		c, err := a.Reg.Load(k, a.Reg.ArchiveDir)
		if err != nil {
			a.printf("  %-24s (config unreadable)\n", k)
			continue
		}
		sh := countShipped(c.Built)
		when := ""
		if info, err := os.Stat(c.Log); err == nil {
			when = "  · last ran " + info.ModTime().Format("2006-01-02 15:04")
		}
		a.printf("  %-24s %d shipped%s\n", k, sh, when)
	}
	if len(archived) == 0 {
		a.println("  (none)")
	}
	return nil
}

// StatusAll is the FLEET overview: one line per loop, ordered by what needs a human, with each loop's recent cycle durations drawn as a bar. It answers "is anything wrong anywhere" without a scroll, and it is what bare `loopctl` prints.
//
// It replaced an alphabetical list of state words. Two things were wrong with that: alphabetical order buried the one loop that mattered under six that did not, and a state word ("running", "waiting") never said for how long, so a loop parked past its own reset looked exactly like one that had just started waiting.
func (a *App) StatusAll() error {
	const window = 12
	loops, _ := a.Reg.ListLoops()
	now := a.now()
	var rows []fleetRow
	byKey := map[string]*fleetRow{}
	laneOf := map[string][]fleetRow{}

	for _, k := range loops {
		c, err := a.Reg.Load(k, "")
		if err != nil {
			continue // an unreadable config is skipped, as the bash did
		}
		pid, running, paused := probeState(a.Prober, c.Pat)
		if running && paused && a.healIfStray(c, pid) {
			paused = false
		}
		prog := deriveProgress(c)
		state := deriveState(running, paused, prog, c.Log)
		spend := deriveSpend(c.Log)

		// A running cycle's current tool comes from the live transcript; every other state is answered by the log alone, so nothing else pays for that read.
		var act *CycleActivity
		if state == StateRunning {
			if got := readActivity(c, a.Reg.LoopsDir+"/"+c.Key+".prompt", a.Reg.Home, a.Reg.claudeConfigDirs(os.Getenv)); got.Found {
				act = &got
			}
		}
		var frozen *time.Duration
		if state == StatePaused {
			if d, ok := probeFrozen(a.Prober, pid); ok {
				frozen = &d
			}
		}
		row := fleetRow{
			Key: c.Key, Dot: state.dot(), State: state,
			Count: countLabel(prog), Tok: spend.Tok, HasTok: spend.Has,
			Spark: sparkline(recentSecs(spend, window)), Activity: activity(c, state, now, act, frozen),
		}
		rows = append(rows, row)
		byKey[c.Key] = &rows[len(rows)-1]

		// Lanes hang off their loop rather than standing alone: a lane is not a loop, it is extra capacity on one.
		for group, pids := range probeLanes(a.Prober, c.Pat) {
			if group == "" || len(pids) == 0 {
				continue
			}
			lane := LaneConfig(c, group)
			lp := deriveProgress(lane)
			ls := deriveSpend(lane.Log)
			laneOf[c.Key] = append(laneOf[c.Key], fleetRow{
				Key: group, Dot: " ", State: StateRunning,
				Count: countLabel(lp), Tok: ls.Tok, HasTok: ls.Has,
				Spark: sparkline(recentSecs(ls, window)), Activity: activity(lane, StateRunning, now, nil, nil),
			})
		}
	}
	for key, lanes := range laneOf {
		sort.Slice(lanes, func(i, j int) bool { return lanes[i].Key < lanes[j].Key })
		byKey[key].Lanes = lanes
	}
	sortFleet(rows)
	a.printf("%s", renderFleet(rows, window))
	return nil
}

// Status is the per-loop detail: the whole "how is this loop doing" answer in one screen — state, backlog progress, lifetime spend, the last cycle's metric line, the paired loop, and the log tail. It prints the same report stopped or running (a stopped loop's progress and bill are exactly what you want to see), so nobody has to reconstruct it by grepping the log or jq-ing the ledger.
func (a *App) Status(c Config) error {
	pid, running, paused := probeState(a.Prober, c.Pat)
	if running && paused && a.healIfStray(c, pid) {
		paused = false
		a.printf("%s: stray freeze healed (no pause was recorded) — resumed (pid %d)\n", c.Key, pid)
	}
	prog := deriveProgress(c)
	state := deriveState(running, paused, prog, c.Log)

	label := string(state)
	if state == StatePaused {
		label = a.pausedLabel(c, pid)
	}
	if running {
		a.printf("%s %s %s  (pid %d)\n", state.dot(), c.Key, label, pid)
	} else {
		a.printf("%s %s %s\n", state.dot(), c.Key, label)
	}
	a.printReport(c, prog)
	if running {
		a.println("  procs:")
		a.printProcs(pid)
	}
	if fileExists(c.Log) {
		a.println("  log:")
		for _, line := range logTail(c.Log, 3) {
			a.printf("    %s\n", line)
		}
	}
	if !running {
		a.printf("  start: loopctl %s start\n", c.Key)
	}
	return nil
}

// pausedLabel is the state phrase Status prints for a paused loop: bare "paused" when the tree froze cleanly between cycles, or the stranded-cycle detail when a descendant died mid-work (the incident this closes — `pause` reporting "paused" with no sign 71 minutes of a cycle had been lost).
func (a *App) pausedLabel(c Config, pid int) string {
	elapsed, ok := probeFrozen(a.Prober, pid)
	if !ok {
		return string(StatePaused)
	}
	return "paused mid-cycle — " + stallText(c.Log, elapsed) + fmt.Sprintf(" (resume: loopctl %s resume)", c.Key)
}

// printReport prints the file-derived body of Status: progress, spend, last cycle. Every line comes from something the runner already writes (built.md, backlog.md, `<log>.usage.jsonl`), so the report costs one stat+read per file and nothing extra at runtime.
func (a *App) printReport(c Config, prog Progress) {
	line := "  progress: " + countLabel(prog)
	if prog.HasTot {
		line += fmt.Sprintf(" shipped · %d open", prog.Open)
	}
	// The log's cycle counter is per-process (a restart sends it back to 1), while the spend line's cycle count is lifetime — say which is which so the two never read as a contradiction.
	if cyc := lastCycleLabel(c.Log); cyc != "" {
		line += " · " + cyc + " this run"
	}
	a.println(line)
	if fileExists(c.Built) {
		a.printf("  ledger:   %s\n", c.Built)
	}
	if s := deriveSpend(c.Log); s.Has {
		a.printf("  tokens:   %s fresh · %s cache read · %d cycles · %s/cycle\n",
			tokLabel(s.Tok), tokLabel(s.Cache), s.Cycles, tokLabel(s.Tok/s.Cycles))
		a.printf("  last:     %s\n", metricLine(s.Last))
	}
	a.printLanes(c)
}

// printLanes lists the parallel lanes of this loop that are live right now, one line each. Lanes are read from the argv of the processes the loop's own pgrep pattern already matched (`--only <group>`), so there is no registry file that can outlive a dead lane. Nothing prints for a loop running serially, which is every loop unless someone passed --parallel.
func (a *App) printLanes(c Config) {
	lanes := probeLanes(a.Prober, c.Pat)
	groups := make([]string, 0, len(lanes))
	for g := range lanes {
		if g != "" {
			groups = append(groups, g)
		}
	}
	if len(groups) == 0 {
		return
	}
	sort.Strings(groups)
	for _, g := range groups {
		lane := LaneConfig(c, g)
		a.printf("  lane:     %s · %s · %d shipped · pid %s · %s\n", g, lane.Branch, countShipped(lane.Built), itoa(lanes[g][0]), lane.Log)
	}
}

// Archive refuses while the loop is running, then moves the config trio into archived/ and clears a dangling DEFAULT.
func (a *App) Archive(c Config) error {
	if pid, running, _ := probeState(a.Prober, c.Pat); running {
		a.printf("%s is running (pid %d) — stop it first: loopctl %s stop\n", c.Key, pid, c.Key)
		return errExit(1)
	}
	if err := os.MkdirAll(a.Reg.ArchiveDir, 0o755); err != nil {
		return err
	}
	moved := a.moveTrio(c.Key, a.Reg.LoopsDir, a.Reg.ArchiveDir)
	if !moved {
		a.printf("loopctl: nothing to archive for %s\n", c.Key)
		return errExit(1)
	}
	a.clearDefaultIf(c.Key)
	a.printf("archived %s (parked in loops/archived/; log + ledger kept at %s). restore: loopctl unarchive %s\n", c.Key, c.Log, c.Key)
	return nil
}

// Unarchive mirrors the bash cmd_unarchive top-level command.
func (a *App) Unarchive(name string) error {
	if name == "" {
		a.println("usage: loopctl unarchive <name>  ('loopctl archived' to list)")
		return errExit(2)
	}
	if !fileExists(filepath.Join(a.Reg.ArchiveDir, name+".loop")) {
		a.printf("loopctl: no archived loop '%s'. 'loopctl archived'.\n", name)
		return errExit(1)
	}
	if fileExists(filepath.Join(a.Reg.LoopsDir, name+".loop")) {
		a.printf("loopctl: '%s' is already active.\n", name)
		return errExit(1)
	}
	a.moveTrio(name, a.Reg.ArchiveDir, a.Reg.LoopsDir)
	a.printf("unarchived %s — back in the active list. start: loopctl %s start\n", name, name)
	return nil
}

// Delete permanently removes a loop's config trio from loops/ AND loops/archived/. Archive parks a loop; delete is the terminal remove for loops that will never come back. It refuses while the loop is running and clears a dangling DEFAULT. The TARGET repo's docs (backlog/built ledger) and log are never touched, so a deleted loop's history survives in its repo.
func (a *App) Delete(name string) error {
	if name == "" {
		a.println("usage: loopctl delete <name>  (or: loopctl <name> delete)")
		return errExit(2)
	}
	// Refuse while running: load whichever config still exists to get the pgrep pattern.
	c, err := a.Reg.Load(name, "")
	if err != nil {
		c, err = a.Reg.Load(name, a.Reg.ArchiveDir)
	}
	if err == nil {
		if pid, running, _ := probeState(a.Prober, c.Pat); running {
			a.printf("%s is running (pid %d); stop it first: loopctl %s stop\n", name, pid, name)
			return errExit(1)
		}
	}
	removed := a.removeTrio(name, a.Reg.LoopsDir)
	if a.removeTrio(name, a.Reg.ArchiveDir) {
		removed = true
	}
	if !removed {
		a.printf("loopctl: no loop '%s' to delete. 'loopctl list' / 'loopctl archived'.\n", name)
		return errExit(1)
	}
	a.clearDefaultIf(name)
	a.printf("deleted %s (config removed from loops/ and loops/archived/; TARGET repo docs + log untouched).\n", name)
	return nil
}

// removeTrio deletes <key>.{loop,prompt,persona} from dir, reporting whether anything was removed. Missing members are skipped, mirroring moveTrio.
func (a *App) removeTrio(key, dir string) bool {
	removed := false
	for _, suffix := range []string{".loop", ".prompt", ".persona"} {
		p := filepath.Join(dir, key+suffix)
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		if os.Remove(p) == nil {
			removed = true
		}
	}
	return removed
}

// moveTrio moves <key>.{loop,prompt,persona} from src to dst, reporting whether anything moved (the bash `moved=1` flag). Missing members are skipped.
func (a *App) moveTrio(key, src, dst string) bool {
	moved := false
	for _, suffix := range []string{".loop", ".prompt", ".persona"} {
		from := filepath.Join(src, key+suffix)
		if _, err := os.Lstat(from); err != nil {
			continue
		}
		if os.Rename(from, filepath.Join(dst, key+suffix)) == nil {
			moved = true
		}
	}
	return moved
}

// clearDefaultIf removes loops/DEFAULT when it names key (a dangling default after archiving would point at a parked loop).
func (a *App) clearDefaultIf(key string) {
	path := filepath.Join(a.Reg.LoopsDir, "DEFAULT")
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if strings.Map(dropSpace, string(data)) == key {
		os.Remove(path)
	}
}

// printProcs prints the `ps` detail block for the tree, matching the bash
// `ps -o pid,ppid,state,etime,command` (header dropped, indented, cut to 100).
func (a *App) printProcs(root int) {
	tree := a.treeCSV(root)
	if tree == "" {
		return
	}
	out, err := runPS(tree)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	for i, line := range lines {
		if i == 0 {
			continue // drop the ps header row (sed '1d')
		}
		a.printf("    %s\n", truncateRunes(line, 96)) // 4-space indent + cut -c1-100
	}
}

func (a *App) treeCSV(root int) string {
	_, children := snapshotTree(a.Prober, []int{root})
	pids := treePIDs(root, children)
	parts := make([]string, len(pids))
	for i, p := range pids {
		parts[i] = itoa(p)
	}
	return strings.Join(parts, ",")
}

// lastCycleLabel returns the last "cycle N" occurrence in the log, or "".
func lastCycleLabel(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	last := ""
	for _, m := range cycleRe.FindAllString(string(data), -1) {
		last = m
	}
	return last
}

// truncateRunes returns the first n runes of s (mirrors `cut -c1-n`).
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func itoa(n int) string { return fmt.Sprintf("%d", n) }
