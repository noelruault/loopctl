package loop

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// gitRunner is the seam between init's scaffolding logic and real git. Every git touch init makes goes through this interface so tests inject a fake that records commands and scripts branch/remote/worktree state without shelling to git or writing to the user's repos. The live impl (sysGit) shells to `git -C <dir> ...`, matching the bash `git -C "$TARGET" ...` invocations exactly.
type gitRunner interface {
	// isWorkTree reports whether dir is inside a git work tree (bash `git -C dir rev-parse --is-inside-work-tree`).
	isWorkTree(dir string) bool
	// currentBranch returns the checked-out branch name of dir (bash `git -C dir rev-parse --abbrev-ref HEAD`). ok is false when the command fails.
	currentBranch(dir string) (name string, ok bool)
	// hasLocalBranch reports whether refs/heads/<branch> exists in dir (bash `git -C dir show-ref --verify --quiet refs/heads/<branch>`).
	hasLocalBranch(dir, branch string) bool
	// createBranch creates <branch> in dir without switching to it (bash `git -C dir branch <branch>`). A failure is non-fatal in the bash (`|| true`), so callers ignore the error.
	createBranch(dir, branch string) error
	// hasOrigin reports whether the `origin` remote has a URL (bash `git -C dir remote get-url origin`).
	hasOrigin(dir string) bool
	// addPaths stages paths in dir (bash `git -C dir add <paths...>`). Non-fatal in the bash (`|| true`).
	addPaths(dir string, paths ...string) error
	// hasStagedChanges reports whether the index has staged changes in dir (bash: the negation of `git -C dir diff --cached --quiet`, whose non-zero exit means "there are staged changes").
	hasStagedChanges(dir string) bool
	// commit records a commit in dir with message msg (bash `git -C dir commit -q -m <msg>`).
	commit(dir, msg string) error
	// pushUpstream pushes branch from dir to origin, setting upstream (bash `git -C dir push -u origin <branch>`). Non-fatal in the bash.
	pushUpstream(dir, branch string) error
	// worktreeAdd creates a worktree at path on a fresh branch, based on base (`git -C dir worktree add -b <branch> <path> <base>`). This is what gives a parallel LANE its own index, so the cycle's `git add -A` cannot stage another lane's half-finished work.
	worktreeAdd(dir, branch, path, base string) error
	// pathExists reports whether p exists on disk. Grouped with the git seam so the "is this lane's worktree already there" guard is fakeable alongside the git state.
	pathExists(p string) bool
	// commitsSince counts commits on HEAD newer than an RFC3339 instant, and isDirty reports uncommitted changes. The cockpit uses both to answer "is this cycle landing anything", which is the difference between a cycle working and a cycle stuck.
	commitsSince(dir, since string) int
	isDirty(dir string) bool
}

// sysGit is the live git runner: it shells to `git -C <dir> ...`, exactly the invocations init.sh makes.
type sysGit struct{}

func (sysGit) run(dir string, args ...string) ([]byte, error) {
	full := append([]string{"-C", dir}, args...)
	return exec.Command("git", full...).CombinedOutput()
}

func (g sysGit) quiet(dir string, args ...string) error {
	_, err := g.run(dir, args...)
	return err
}

func (g sysGit) isWorkTree(dir string) bool {
	return g.quiet(dir, "rev-parse", "--is-inside-work-tree") == nil
}

func (g sysGit) currentBranch(dir string) (string, bool) {
	out, err := g.run(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

func (g sysGit) hasLocalBranch(dir, branch string) bool {
	return g.quiet(dir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch) == nil
}

func (g sysGit) createBranch(dir, branch string) error {
	return g.quiet(dir, "branch", branch)
}

func (g sysGit) hasOrigin(dir string) bool {
	return g.quiet(dir, "remote", "get-url", "origin") == nil
}

func (g sysGit) addPaths(dir string, paths ...string) error {
	return g.quiet(dir, append([]string{"add"}, paths...)...)
}

func (g sysGit) hasStagedChanges(dir string) bool {
	// `git diff --cached --quiet` exits 0 when the index is clean, 1 when there are staged changes. So "has staged changes" == command returned an error.
	return g.quiet(dir, "diff", "--cached", "--quiet") != nil
}

func (g sysGit) commit(dir, msg string) error {
	return g.quiet(dir, "commit", "-q", "-m", msg)
}

func (g sysGit) pushUpstream(dir, branch string) error {
	return g.quiet(dir, "push", "-u", "origin", branch)
}

func (g sysGit) worktreeAdd(dir, branch, path, base string) error {
	return g.quiet(dir, "worktree", "add", "-b", branch, path, base)
}

func (g sysGit) commitsSince(dir, since string) int {
	out, err := g.run(dir, "rev-list", "--count", "--since="+since, "HEAD")
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0
	}
	return n
}

func (g sysGit) isDirty(dir string) bool {
	out, err := g.run(dir, "status", "--porcelain")
	return err == nil && strings.TrimSpace(string(out)) != ""
}

func (sysGit) pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}
