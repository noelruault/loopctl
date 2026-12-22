package loop

import (
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// procTable is a snapshot of the process tree: pid -> parent pid, and pid -> ps "state" letter (e.g. "S", "R", "T" for stopped). It is the pure input to the pid-tree logic so that logic is testable without real processes.
type procTable struct {
	ppid  map[int]int
	state map[int]string
}

// driverPID mirrors bash driver_pid over a fixed set of matched pids: the driver is the matched pid whose parent is NOT itself matched (the top of the tree);
// if every match has a matched parent, fall back to the lowest pid. Returns ok=false when no pids matched (the bash `return 1`).
//
// matched is the set of pids that pgrep -f <PAT> returned. tbl.ppid supplies the parent of each pid. This is deliberately pure: no process access.
func driverPID(matched []int, tbl procTable) (pid int, ok bool) {
	if len(matched) == 0 {
		return 0, false
	}
	set := make(map[int]bool, len(matched))
	for _, p := range matched {
		set[p] = true
	}
	sorted := append([]int(nil), matched...)
	sort.Ints(sorted) // bash pipes pgrep through `sort -un`
	for _, p := range sorted {
		if !set[tbl.ppid[p]] {
			return p, true
		}
	}
	return sorted[0], true
}

// treePIDs mirrors bash tree_pids: the pid plus every descendant, found by walking the parent links. children is pid -> its direct children. The order matches the bash pre-order recursion (self, then each child's subtree), with children visited in ascending pid order (pgrep -P output sorted).
func treePIDs(root int, children map[int][]int) []int {
	out := []int{root}
	kids := append([]int(nil), children[root]...)
	sort.Ints(kids)
	for _, c := range kids {
		out = append(out, treePIDs(c, children)...)
	}
	return out
}

// isPaused mirrors bash is_paused: any pid in root's tree has a ps state beginning with "T" (stopped by SIGSTOP).
func isPaused(root int, children map[int][]int, tbl procTable) bool {
	for _, p := range treePIDs(root, children) {
		if strings.HasPrefix(tbl.state[p], "T") {
			return true
		}
	}
	return false
}

// childrenOf inverts a ppid map into pid -> direct children.
func childrenOf(ppid map[int]int) map[int][]int {
	children := map[int][]int{}
	for pid, parent := range ppid {
		children[parent] = append(children[parent], pid)
	}
	return children
}

// parsePgrepOutput parses newline-separated pids (pgrep output) into ints, dropping blanks and non-numeric lines. It is pure so the parsing is testable.
func parsePgrepOutput(out string) []int {
	var pids []int
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if n, err := strconv.Atoi(line); err == nil {
			pids = append(pids, n)
		}
	}
	return pids
}

// --- live process probing (shells out to pgrep/ps, matching the bash) --------

// prober is the seam between the pure logic above and the real OS. Production uses sysProber; tests inject a fake.
type prober interface {
	matchPIDs(pat string) []int            // pgrep -f <pat>
	ppidOf(pid int) (int, bool)            // ps -o ppid= -p <pid>
	stateOf(pid int) string                // ps -o state= -p <pid>
	childPIDs(pid int) []int               // pgrep -P <pid>
	cmdOf(pid int) string                  // ps -o command= -p <pid>
	etimeOf(pid int) (time.Duration, bool) // ps -o etime= -p <pid>; ok=false when the pid is gone or unparsable
}

type sysProber struct{}

func (sysProber) matchPIDs(pat string) []int {
	out, _ := exec.Command("pgrep", "-f", pat).Output()
	return parsePgrepOutput(string(out))
}

func (sysProber) ppidOf(pid int) (int, bool) {
	out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, false
	}
	return n, true
}

func (sysProber) stateOf(pid int) string {
	out, err := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// cmdOf returns a pid's full argv line. It exists so a parallel LANE can be told from the serial runner: both carry "loop-runner <name>" so one pgrep pattern matches both, and the only thing that distinguishes them is the `--only <group>` in argv. Reading argv keeps that fact in the one place it cannot go stale — no registry file to leak a dead lane.
func (sysProber) cmdOf(pid int) string {
	out, err := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (sysProber) childPIDs(pid int) []int {
	out, _ := exec.Command("pgrep", "-P", strconv.Itoa(pid)).Output()
	return parsePgrepOutput(string(out))
}

func (sysProber) etimeOf(pid int) (time.Duration, bool) {
	out, err := exec.Command("ps", "-o", "etime=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, false
	}
	return parseEtime(string(out))
}

// parseEtime parses macOS `ps -o etime=` output, "[[dd-]hh:]mm:ss". ok=false on anything it cannot parse, so a garbled or truncated read degrades to "elapsed unknown" rather than a wrong number.
func parseEtime(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	days := 0
	if i := strings.IndexByte(s, '-'); i >= 0 {
		d, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, false
		}
		days = d
		s = s[i+1:]
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	nums := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0, false
		}
		nums[i] = n
	}
	hours := 0
	if len(nums) == 3 {
		hours = nums[0]
	}
	mins, secs := nums[len(nums)-2], nums[len(nums)-1]
	d := time.Duration(days)*24*time.Hour + time.Duration(hours)*time.Hour + time.Duration(mins)*time.Minute + time.Duration(secs)*time.Second
	return d, true
}

// snapshotTree probes the real tree rooted at the matched pids into a procTable
// + children map, so the pure logic can run against a live snapshot.
func snapshotTree(pr prober, matched []int) (procTable, map[int][]int) {
	tbl := procTable{ppid: map[int]int{}, state: map[int]string{}}
	children := map[int][]int{}
	// Parents of matched pids (driverPID only needs these).
	for _, p := range matched {
		if pp, ok := pr.ppidOf(p); ok {
			tbl.ppid[p] = pp
		}
	}
	// Walk descendants for tree/state (paused detection).
	seen := map[int]bool{}
	var walk func(p int)
	walk = func(p int) {
		if seen[p] {
			return
		}
		seen[p] = true
		tbl.state[p] = pr.stateOf(p)
		for _, c := range pr.childPIDs(p) {
			children[p] = append(children[p], c)
			walk(c)
		}
	}
	for _, p := range matched {
		walk(p)
	}
	return tbl, children
}

// probeState is the live equivalent of the bash driver_pid + is_paused pair for a loop's $PAT. running=false means "no process matched" (bash `driver_pid` returned non-zero). When running, paused reports whether the tree is SIGSTOPped.
func probeState(pr prober, pat string) (pid int, running, paused bool) {
	matched := pr.matchPIDs(pat)
	tbl, children := snapshotTree(pr, matched)
	pid, running = driverPID(matched, tbl)
	if !running {
		return 0, false, false
	}
	return pid, true, isPaused(pid, children, tbl)
}

// frozenChild reports whether any DESCENDANT of root (never root itself) is OS-stopped, and for how long. Root is excluded: a loop-runner can live for days, but a descendant spawned for the current cycle's work started near when the freeze began, so its age is the useful proxy.
func frozenChild(root int, children map[int][]int, tbl procTable, etime map[int]time.Duration) (elapsed time.Duration, ok bool) {
	for _, p := range treePIDs(root, children) {
		if p == root || !strings.HasPrefix(tbl.state[p], "T") {
			continue
		}
		d, have := etime[p]
		if !have {
			continue
		}
		if !ok || d < elapsed {
			elapsed, ok = d, true
		}
	}
	return elapsed, ok
}

// isKeepAwake reports whether a descendant is the runner's `caffeinate -i -w <pid>` sleep blocker rather than cycle work.
// It breaks frozenChild's premise — that a stopped descendant was spawned for the CURRENT cycle, so its age dates the freeze. caffeinate is spawned once and lives as long as the runner, so a clean pause between cycles reported the runner's whole uptime as a stranded cycle (observed: a cycle that had finished and ledgered one second earlier shown as "stranded 1h15m").
func isKeepAwake(cmd string) bool { return strings.Contains(cmd, "caffeinate ") }

// probeFrozen is frozenChild's live half, given a driver pid a prior probeState call already found running+paused. It re-snapshots that pid's tree and fetches etime only for the descendants already known stopped, so a healthy tree never pays for it.
func probeFrozen(pr prober, root int) (time.Duration, bool) {
	tbl, children := snapshotTree(pr, []int{root})
	etime := map[int]time.Duration{}
	for _, p := range treePIDs(root, children) {
		if p == root || !strings.HasPrefix(tbl.state[p], "T") || isKeepAwake(pr.cmdOf(p)) {
			continue
		}
		if d, ok := pr.etimeOf(p); ok {
			etime[p] = d
		}
	}
	return frozenChild(root, children, tbl, etime)
}

// laneGroup extracts the group id a parallel lane is pinned to from its argv, or "" for the serial runner (and for anything that is not a loop-runner at all). argv is always `loop-runner <name> <max> [flags]`, so the token after `--only` is the id.
func laneGroup(cmd string) string {
	f := strings.Fields(cmd)
	for i, tok := range f {
		if tok == "--only" && i+1 < len(f) {
			return f[i+1]
		}
	}
	return ""
}

// probeLanes groups the pids matching pat by the lane they are pinned to: key "" is the serial runner, any other key is a parallel lane's group id. One pgrep, then one argv read per match — the same cost as the state walk already pays.
func probeLanes(pr prober, pat string) map[string][]int {
	lanes := map[string][]int{}
	for _, pid := range pr.matchPIDs(pat) {
		g := laneGroup(pr.cmdOf(pid))
		lanes[g] = append(lanes[g], pid)
	}
	return lanes
}

// probeSerial answers "is the SERIAL runner up", ignoring parallel lanes. The loop's pgrep pattern matches every lane too (they all carry `loop-runner <name> `), so a plain probeState would report the loop running when only a lane is, and would refuse to start the serial runner alongside its own lanes.
func probeSerial(pr prober, pat string) (pid int, running bool) {
	pids := probeLanes(pr, pat)[""]
	if len(pids) == 0 {
		return 0, false
	}
	tbl, _ := snapshotTree(pr, pids)
	return driverPID(pids, tbl)
}
