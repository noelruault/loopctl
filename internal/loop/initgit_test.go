package loop

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestInitRealGit exercises the live sysGit path end-to-end against a throwaway `git init` repo. It is hermetic (a temp dir, no network, no origin, so no push is attempted) and fast. It skips when git is not on PATH.
func TestInitRealGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not on PATH")
	}

	target := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = target
		// Deterministic identity so commit works without a global git config.
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "-q", "-b", "feat")
	// One commit so HEAD exists and the worktree base ref is valid.
	if err := os.WriteFile(filepath.Join(target, "seed"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "seed")
	run("commit", "-q", "-m", "seed")

	// Point the app's home at a temp loops dir; use the real sysGit.
	home := filepath.Join(t.TempDir(), "loopctl")
	if err := os.MkdirAll(filepath.Join(home, "loops"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := &App{Reg: NewRegistry(home), Prober: stoppedProber{}, Ctl: &fakeController{}, Git: sysGit{}, Out: &strings.Builder{}}

	if err := app.Init([]string{"feat", "--target", target, "--branch", "feat"}); err != nil {
		t.Fatalf("Init(real git) err = %v", err)
	}

	// No reviewer worktree: review happens inside the loop's own cycle now.
	if _, err := os.Stat(target + "-review"); err == nil {
		t.Errorf("init created a reviewer worktree at %s-review", target)
	}
	// Builder docs were committed on feat (working tree clean for docs/feat).
	if _, err := os.Stat(filepath.Join(target, "docs", "feat", "spec.md")); err != nil {
		t.Errorf("builder spec.md missing: %v", err)
	}
	// Clean up the worktree registration so the temp repo teardown is tidy
	// (t.TempDir removal handles the files; this drops the gitdir link).
	_ = exec.Command(git, "-C", target, "worktree", "prune").Run()
}
