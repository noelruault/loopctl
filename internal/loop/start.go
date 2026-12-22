package loop

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// StartArgs is the parsed form of `start [--profile <name>] [--model <name>] [--parallel --only <group>] [N]`.
type StartArgs struct {
	Profile  string // --profile <name>: a named claude config directory (see account.go); "" inherits the current login
	Max      int    // cycle cap; DEFAULT_MAX when no integer given
	Parallel bool   // --parallel: the gate for lane mode. Nothing runs in parallel without it.
	Only     string // --only <group-id>: pin this lane to one backlog group (requires --parallel)
	// Model is `--model <name>` / `--model=<name>`: run THIS launch on one model, overriding both the config's MODEL and its ROUTES table. A pin means pin — the point is to say "do this whole run on opus" (or fable) without editing the .loop, so per-ticket routing must not quietly undo it.
	// Accepts whatever `claude --model` accepts, alias or full id, because it is passed through verbatim.
	Model string
}

// ParseStartArgs parses `start`'s arguments; defaultMax is the loop's DEFAULT_MAX.
// Anything it does not recognize is an error, because the fall back is an unattended run nobody asked for: a mistyped cycle cap would otherwise mean the default of 100000.
func ParseStartArgs(args []string, defaultMax int) (StartArgs, error) {
	sa := StartArgs{Max: defaultMax}
	gotMax := false
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		var into *string
		switch flag {
		case "--parallel":
			sa.Parallel = true
			continue
		case "--profile":
			into = &sa.Profile
		case "--only":
			into = &sa.Only
		case "--model":
			into = &sa.Model
		default:
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 || gotMax {
				return StartArgs{}, fmt.Errorf("unexpected argument %q", args[i])
			}
			sa.Max, gotMax = n, true
			continue
		}
		if !inline && i+1 < len(args) {
			i++
			value = args[i]
		}
		if value == "" || strings.HasPrefix(value, "-") {
			return StartArgs{}, fmt.Errorf("%s needs a value", flag)
		}
		*into = value
	}
	return sa, nil
}

// startCommand builds the launch argv and working dir for a loop.
// `loop-runner <name> <max>` stays the prefix and every flag goes after it: `loopctl` finds a running loop by matching that argv, so a flag in front would make it invisible.
func startCommand(c Config, sa StartArgs, reg *Registry) (argv []string, dir string) {
	if c.Kind == "runner" {
		argv = []string{reg.RunnerPath, c.Key, strconv.Itoa(sa.Max)}
		if sa.Profile != "" {
			argv = append(argv, "--profile", sa.Profile)
		}
		if sa.Parallel {
			argv = append(argv, "--parallel", "--only", sa.Only)
		}
		if sa.Model != "" {
			argv = append(argv, "--model", sa.Model)
		}
		return argv, reg.Home
	}
	// KIND=loop: DRIVER word-splits into program + fixed args, then max. The profile reaches an external driver through CLAUDE_CONFIG_DIR.
	argv = append(splitFields(c.Driver), strconv.Itoa(sa.Max))
	return argv, c.Target
}

// splitFields splits on runs of ASCII whitespace, matching bash unquoted word-splitting on the default IFS (drops leading/trailing/duplicate blanks).
func splitFields(s string) []string {
	var out []string
	start := -1
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n':
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
		default:
			if start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

// Start refuses if the loop is already running, then launches the runner/driver detached with the profile's environment applied, and re-checks after a ~1s settle.
func (a *App) Start(c Config, args []string) error {
	sa, err := ParseStartArgs(args, c.DefaultMax)
	if err != nil {
		a.printf("loopctl: start: %v. 'loopctl -h'.\n", err)
		return errExit(2)
	}
	if err := a.checkLaneArgs(c, sa); err != nil {
		return err
	}
	acct, err := a.Reg.ResolveProfile(c, sa.Profile)
	if err != nil {
		a.println(err.Error())
		return errExit(2)
	}

	pat := c.Pat
	if sa.Parallel {
		pat = LanePat(c, sa.Only)
	}
	if sa.Parallel {
		// A lane may start while the serial runner and other lanes are up — that is the point — so only THIS lane's pattern is a conflict.
		if pid, running, _ := probeState(a.Prober, pat); running {
			a.printf("%s lane %s already running (pid %d). 'loopctl %s status'.\n", c.Key, sa.Only, pid, c.Key)
			return errExit(1)
		}
		if err := a.ensureLaneWorktree(c, sa.Only); err != nil {
			return err
		}
		c = LaneConfig(c, sa.Only)
	} else if pid, running := probeSerial(a.Prober, c.Pat); running {
		// Lanes are excluded deliberately: the loop's own pattern matches them, and reading a live lane as "the loop is already running" would block the serial runner it is supposed to run alongside.
		a.printf("%s already running (pid %d). 'loopctl %s status'.\n", c.Key, pid, c.Key)
		return errExit(1)
	}

	argv, dir := startCommand(c, sa, a.Reg)
	// The runner discovers its home again from another working directory, so a relative LOOPCTL_HOME must not reach it.
	env := append(ApplyAccountEnv(os.Environ(), acct), "LOOPCTL_HOME="+a.Reg.Home)

	if err := a.Ctl.launch(argv, dir, env, c.Log); err != nil {
		a.printf("%s failed to start: %v\n", c.Key, err)
		return errExit(1)
	}
	a.Ctl.sleep(1 * time.Second) // bash: sleep 1 before the re-check

	if pid, running, _ := probeState(a.Prober, pat); running {
		label := "profile " + DefaultProfile
		if sa.Profile != "" {
			label = "profile " + sa.Profile
		}
		if sa.Parallel {
			label += ", lane " + sa.Only + " @ " + c.Branch
		}
		a.printf("%s started (max=%d, pid %d, %s). log: %s\n", c.Key, sa.Max, pid, label, c.Log)
		return nil
	}
	a.printf("%s failed to start — check %s\n", c.Key, c.Log)
	return errExit(1)
}

// checkLaneArgs enforces the gate: `--only` without `--parallel` is refused, and `--parallel` without `--only` has nothing to assign. Both are usage errors (exit 2), not silent fallbacks to serial — a typo that quietly starts a second full runner on the same tree is how two cycles end up sharing one git index.
func (a *App) checkLaneArgs(c Config, sa StartArgs) error {
	switch {
	case sa.Only != "" && !sa.Parallel:
		a.printf("loopctl: --only %s needs --parallel (parallel group work is opt-in).\n", sa.Only)
		return errExit(2)
	case sa.Parallel && sa.Only == "":
		a.println("loopctl: --parallel needs --only <group-id> — a lane is assigned a group explicitly, there is no coordinator.")
		return errExit(2)
	case sa.Parallel && c.Kind != "runner":
		a.printf("loopctl: %s is KIND=%s; lanes are a runner-only concept.\n", c.Key, c.Kind)
		return errExit(2)
	}
	return nil
}

// ensureLaneWorktree creates the lane's worktree if it is not already there, branching `<branch>-<group>` off the loop's branch. An existing path is reused as-is (a lane restarted mid-group keeps its work).
func (a *App) ensureLaneWorktree(c Config, group string) error {
	lane := LaneConfig(c, group)
	if a.Git.pathExists(lane.Target) {
		return nil
	}
	if err := a.Git.worktreeAdd(c.Target, lane.Branch, lane.Target, c.Branch); err != nil {
		a.printf("loopctl: could not create lane worktree %s on %s: %v\n", lane.Target, lane.Branch, err)
		return errExit(1)
	}
	a.printf("created lane worktree -> %s (%s)\n", lane.Target, lane.Branch)
	return nil
}
