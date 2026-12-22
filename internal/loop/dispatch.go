package loop

// loopVerbs are the per-loop subcommands. They dispatch in EITHER order —
// `loopctl <loop> <verb>` (canonical) or `loopctl <verb> <loop>` (natural, e.g.
// `loopctl pause X`) — so muscle memory works both ways.
var loopVerbs = map[string]bool{
	"status": true, "start": true, "pause": true, "resume": true,
	"stop": true, "log": true, "archive": true, "delete": true, "watch": true,
	"observations": true, "postmortem": true,
}

// Dispatch parses argv (without the program name) and runs the matching command. It returns an ExitError carrying the intended process exit code (or nil for success); the CLI maps that to os.Exit.
func (a *App) Dispatch(args []string) error {
	first := ""
	if len(args) > 0 {
		first = args[0]
	}

	// Top-level commands, resolved before any loop selection.
	switch first {
	case "-h", "--help", "help":
		a.usage()
		return nil
	case "list":
		return a.List()
	case "archived":
		return a.Archived()
	case "observations":
		// Bare `loopctl observations` folds every loop's notes together: an improvement pass wants the estate's worst signal, not one loop's.
		if len(args) < 2 || !a.isLoop(args[1]) {
			return a.Observations(a.allConfigs())
		}
	case "postmortem":
		if len(args) < 2 || !a.isLoop(args[1]) {
			return a.Postmortem(a.allConfigs())
		}
	case "unarchive":
		return a.Unarchive(argAt(args, 1))
	case "init":
		return a.Init(args[1:])
	}

	// Resolve (key, sub, subArgs) accepting both argument orders.
	key := ""
	explicit := false
	sub := ""
	var subArgs []string
	switch {
	case first != "" && a.isLoop(first):
		// loopctl <loop> [verb] [args]
		key, explicit = first, true
		sub, subArgs = argAt(args, 1), tailFrom(args, 2)
	case loopVerbs[first] && len(args) > 1 && a.isLoop(args[1]):
		// loopctl <verb> <loop> [args]
		key, explicit = args[1], true
		sub, subArgs = first, tailFrom(args, 2)
	case loopVerbs[first] && len(args) > 1:
		// verb aimed at a name that isn't a loop -> say so, don't fall through to the misleading "no loop given" message.
		a.printf("loopctl: no loop '%s'. 'loopctl list'.\n", args[1])
		return errExit(2)
	case first == "delete" && len(args) > 1:
		return a.Delete(args[1]) // top-level `delete <name>` (may be archived)
	default:
		key = a.Reg.DefaultLoop()
		sub, subArgs = first, tailFrom(args, 1)
	}
	if helpRequested(sub, subArgs) {
		a.usage()
		return nil
	}

	// Bare `loopctl` / `loopctl status` (no explicit loop) -> overview of all.
	if !explicit && (sub == "" || sub == "status") {
		return a.StatusAll()
	}
	if key == "" {
		if first != "" {
			a.printf("loopctl: unknown loop or command %q. 'loopctl list' or 'loopctl -h'.\n", first)
		} else {
			a.println("loopctl: no loop given and no default. 'loopctl list'.")
		}
		return errExit(2)
	}

	c, err := a.Reg.Load(key, "")
	if err != nil {
		a.println(err.Error())
		return errExit(2)
	}

	if sub == "" {
		sub = "status"
	}
	switch sub {
	case "status":
		return a.Status(c)
	case "watch":
		return a.Watch(c, subArgs)
	case "observations":
		return a.Observations([]Config{c})
	case "postmortem":
		return a.Postmortem([]Config{c})
	case "archive":
		return a.Archive(c)
	case "delete":
		return a.Delete(c.Key)
	case "start":
		return a.Start(c, subArgs)
	case "pause":
		return a.Pause(c)
	case "resume":
		return a.Resume(c, subArgs)
	case "stop":
		return a.Stop(c)
	case "log":
		return a.Log(c)
	default:
		a.printf("loopctl: unknown command %q for loop %q.\n", sub, key)
		a.usage()
		return errExit(2)
	}
}

// usage prints the command reference (shown for -h/help and on a bad subcommand).
func (a *App) usage() {
	a.println("loopctl — autonomous build-loop supervisor")
	a.println("")
	a.println("  loopctl                              overview of every loop")
	a.println("  loopctl <loop> status                one loop's detail")
	a.println("  loopctl <loop> start [N] [--model <name>] [--profile <name>]   launch for at most N cycles (--model pins one model over MODEL+ROUTES, --profile picks a login from profiles.conf)")
	a.println("  loopctl <loop> start --parallel --only <group-id>   extra LANE for one group, own worktree (costs about twice as much, saves wall-clock)")
	a.println("  loopctl <loop> watch [--once]        live cockpit: what this cycle is doing, and whether that is normal")
	a.println("  loopctl <loop> pause | resume | stop | log")
	a.println("  loopctl <loop> archive | delete")
	a.println("  loopctl [<loop>] observations       what the loops noticed about their own waste, ranked")
	a.println("  loopctl [<loop>] postmortem         every run: when, on what, what it shipped, how it ended")
	a.println("  loopctl list | archived")
	a.println("  loopctl unarchive <name>")
	a.println("  loopctl init <name> --target <repo> --branch <b> [--source <ref>]   scaffold a loop")
	a.println("")
	a.println("verb-first works too: `loopctl pause <loop>`, `loopctl stop <loop>`, …")
}

// isLoop reports whether name has a readable loops/<name>.loop config.
func (a *App) isLoop(name string) bool {
	return name != "" && fileExists(a.Reg.LoopsDir+"/"+name+".loop")
}

// argAt returns args[i] or "" when out of range.
func argAt(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}

// tailFrom returns args[i:] or nil when out of range.
func tailFrom(args []string, i int) []string {
	if i < len(args) {
		return args[i:]
	}
	return nil
}

func helpRequested(sub string, args []string) bool {
	for _, arg := range append([]string{sub}, args...) {
		switch arg {
		case "help", "-h", "--help":
			return true
		}
	}
	return false
}
