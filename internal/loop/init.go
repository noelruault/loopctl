package loop

import (
	"fmt"
	"os"
	"path/filepath"
)

// initUsageText is the usage block init prints to stderr on a usage error, verbatim.
const initUsageText = `usage: loopctl init <name> --target <repo-dir> --branch <branch> [opts]
  --source <dir>        read-only reference the builder ports from (optional)
  --label <Title>       display name in logs (default: TitleCase of <name>)
  --docs <subdir>       docs subdir under the repo (default: <name>)
  --force               overwrite an existing loop config of the same name
  --dry-run             print the plan + rendered config, change nothing
Example:
  loopctl init myfeature --target ~/code/app --branch myfeature --source ~/ref/app
  loopctl myfeature start 1`

// Init scaffolds ONE loop from the embedded templates: config, prompt, docs seeds, and the deterministic selector. args is argv AFTER the "init" token (args[0] is <name>). It returns an ExitError carrying the intended exit code (usage=2, die=1) so the CLI maps it to os.Exit, matching every other command.
//
// It scaffolds no reviewer loop on purpose: review is a step INSIDE the builder's cycle, because a second loop pays a second orientation per group and its queue of `rev-*` tickets outgrew the backlog it was auditing.
func (a *App) Init(args []string) error {
	opts, err := parseInitArgs(args)
	if err != nil {
		switch err.(type) {
		case initUsageErr:
			fmt.Fprintln(os.Stderr, initUsageText)
			return errExit(2)
		case initDieErr:
			fmt.Fprintln(os.Stderr, err.Error())
			return errExit(1)
		default:
			return err
		}
	}

	// Required flags -> usage (bash `[ -n "$TARGET" ] || usage`).
	if opts.Target == "" || opts.Branch == "" {
		fmt.Fprintln(os.Stderr, initUsageText)
		return errExit(2)
	}

	// Resolve + validate the target directory (bash `cd && pwd`, then the is-inside-work-tree check).
	target, ok := resolveDir(opts.Target)
	if !ok {
		return a.die("target not a dir: " + opts.Target)
	}
	if !a.Git.isWorkTree(target) {
		return a.die("target is not a git work tree: " + target)
	}
	// Resolve the optional source (bash `[ -z "$SOURCE" ] || SOURCE=...`).
	source := ""
	if opts.Source != "" {
		s, ok := resolveDir(opts.Source)
		if !ok {
			return a.die("source not a dir")
		}
		source = s
	}

	d := deriveInit(opts, target, source)

	// Guard: refuse to clobber an existing loop config unless --force.
	if !d.force && fileExists(filepath.Join(a.Reg.LoopsDir, d.Name+".loop")) {
		return a.die("loop '" + d.Name + "' already exists (use --force)")
	}

	// Plan echo (always, on stdout).
	a.printf("init plan:\n")
	a.printf("  name=%s  label=%s  docs=docs/%s\n", d.Name, d.Label, d.Docs)
	a.printf("  loop   : %s  @ %s\n", d.Target, d.Branch)
	if d.Source != "" {
		a.printf("  source : %s\n", d.Source)
	}

	if d.dryRun {
		return a.initDryRun(d)
	}

	// 1) loop configs.
	if err := a.writeRendered(d, "builder.loop.tmpl", filepath.Join(a.Reg.LoopsDir, d.Name+".loop")); err != nil {
		return err
	}
	if err := a.writeRendered(d, "builder.prompt.tmpl", filepath.Join(a.Reg.LoopsDir, d.Name+".prompt")); err != nil {
		return err
	}
	a.printf("wrote 2 loop configs -> %s\n", a.Reg.LoopsDir)

	// 2) ensure branch exists, seed docs, commit.
	if err := a.seedBuilder(d); err != nil {
		return err
	}

	a.printf("\nloop '%s' ready.\n", d.Name)
	a.printf("  1. Fill docs/%s/spec.md (goal + GREEN GATE commands + DoD) and backlog.md (real tickets) in %s.\n", d.Docs, d.Target)
	a.printf("  2. Run one cycle: loopctl %s start 1   (without a number it runs until the backlog is empty)\n", d.Name)
	a.printf("  Control: loopctl %s {status|log|pause|resume|stop}\n", d.Name)
	return nil
}

// die prints "init: <msg>" to stderr and returns ExitError{1}, mirroring the bash `die()`.
func (a *App) die(msg string) error {
	fmt.Fprintln(os.Stderr, "init: "+msg)
	return errExit(1)
}

// initDryRun prints the rendered loop config and exits 0 (no files written, no git changes).
func (a *App) initDryRun(d derived) error {
	builder, err := d.render("builder.loop.tmpl")
	if err != nil {
		return err
	}
	a.printf("\n=== loops/%s.loop ===\n%s", d.Name, builder)
	a.printf("\n(dry-run: no files written, no git changes)\n")
	return nil
}

// writeRendered renders template tmpl with d's vars and writes it to path (0644).
func (a *App) writeRendered(d derived, tmpl, path string) error {
	body, err := d.render(tmpl)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

// seedBuilder ensures the branch exists, guard that the target is on it, seed docs/<docs>/{spec,backlog,built}.md (only if absent), render+chmod scripts/loop-next.sh, then add/commit/push.
func (a *App) seedBuilder(d derived) error {
	// Ensure the branch exists (create if missing; failure is non-fatal in bash).
	if !a.Git.hasLocalBranch(d.Target, d.Branch) {
		_ = a.Git.createBranch(d.Target, d.Branch)
	}
	// Guard: the target must already be on <branch> (we won't switch a possibly-busy worktree).
	if cur, ok := a.Git.currentBranch(d.Target); !ok || cur != d.Branch {
		return a.die("target is on '" + cur + "', not '" + d.Branch + "' — checkout " + d.Branch + " first (won't switch a possibly-busy worktree)")
	}

	docsDir := filepath.Join(d.Target, "docs", d.Docs)
	for _, dir := range []string{docsDir, filepath.Join(d.Target, ".backups"), filepath.Join(d.Target, "scripts")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	// The log and ledgers live inside the target, where the cycle's own `git add -A` would commit them and recovery would never see a clean tree.
	if ignore := filepath.Join(d.Target, ".backups", ".gitignore"); !fileExists(ignore) {
		if err := os.WriteFile(ignore, []byte("*\n"), 0o644); err != nil {
			return err
		}
	}
	for _, f := range []string{"spec", "backlog", "built"} {
		dst := filepath.Join(docsDir, f+".md")
		if fileExists(dst) {
			continue // bash: `[ -e ... ] || render ...` — never overwrite an existing seed.
		}
		if err := a.writeRendered(d, f+".md.tmpl", dst); err != nil {
			return err
		}
	}
	// Two scripts the cycle MUST run: the deterministic selector, and the read-narrowing slicer (see EFFICIENCY.md). chmod +x both.
	for tmpl, name := range map[string]string{"loop-next.sh.tmpl": "loop-next.sh", "docs-slice.sh.tmpl": "docs-slice.sh"} {
		path := filepath.Join(d.Target, "scripts", name)
		if err := a.writeRendered(d, tmpl, path); err != nil {
			return err
		}
		if err := os.Chmod(path, 0o755); err != nil {
			return err
		}
	}

	_ = a.Git.addPaths(d.Target, "docs/"+d.Docs, "scripts/loop-next.sh", "scripts/docs-slice.sh")
	if a.Git.hasStagedChanges(d.Target) {
		_ = a.Git.commit(d.Target, "docs("+d.Name+"): seed loop pipeline (loopctl init)")
	}
	if a.Git.hasOrigin(d.Target) {
		_ = a.Git.pushUpstream(d.Target, d.Branch)
	}
	return nil
}

// resolveDir resolves p to an absolute path if it is an existing directory (the bash `cd "$p" && pwd`), returning ok=false otherwise.
func resolveDir(p string) (string, bool) {
	info, err := os.Stat(p)
	if err != nil || !info.IsDir() {
		return "", false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	return abs, true
}
