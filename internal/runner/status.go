package runner

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/noelruault/loopctl/internal/loop"
)

// gitBrancher resolves the current git branch of a directory (bash
// `git rev-parse --abbrev-ref HEAD`). Injected so status is testable offline.
type gitBrancher interface {
	branch(dir string) string
	// head is the current commit sha of dir, and changedSince lists the paths dir's commits have touched since a sha. Together they answer "what did this cycle actually commit", which is how a LANE's forbidden writes are caught (see lane.go) rather than merely forbidden in a prompt.
	head(dir string) string
	changedSince(dir, sha string) []string
}

// sysGit is the live brancher.
type sysGit struct{}

// SysGit returns the live git brancher, for the CLI (the runner package's own callers use fakes).
func SysGit() gitBrancher { return sysGit{} }

func (sysGit) branch(dir string) string {
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (sysGit) head(dir string) string {
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (sysGit) changedSince(dir, sha string) []string {
	if sha == "" {
		return nil
	}
	cmd := exec.Command("git", "diff", "--name-only", sha+"..HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var files []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	return files
}

// Status is the ported bash `status` subcommand: cd TARGET (report + fail if missing), print the one-line summary, then "--- last log ---" and the last 6 log lines. open counts backlog.md "- [ ] " lines; shipped counts built.md "- " lines. Writes to w so tests capture output; git is injected. It returns an error only for the missing-TARGET case (mapping to the bash exit 1); the caller decides the process exit.
func Status(cfg loop.Config, docsDir string, w io.Writer, git gitBrancher) error {
	if info, err := os.Stat(cfg.Target); err != nil || !info.IsDir() {
		fmt.Fprintf(w, "loopctl[%s]: TARGET %s missing\n", cfg.Label, cfg.Target)
		return fmt.Errorf("target missing")
	}
	open, shipped := 0, 0
	if docsDir != "" {
		open = countLinesPrefixed(filepath.Join(docsDir, "backlog.md"), "- [ ] ")
		shipped = countLinesPrefixed(filepath.Join(docsDir, "built.md"), "- ")
	}
	fmt.Fprintf(w, "%s  branch=%s  open=%d  shipped=%d  log=%s\n",
		cfg.Label, git.branch(cfg.Target), open, shipped, cfg.Log)
	fmt.Fprintln(w, "--- last log ---")
	for _, line := range tailLines(cfg.Log, 6) {
		fmt.Fprintln(w, line)
	}
	return nil
}

// countLinesPrefixed counts lines of the file that start with prefix (bash `grep -cE '^<prefix>'`). Missing file -> 0.
func countLinesPrefixed(path, prefix string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

// tailLines returns the last n lines of a file (bash `tail -n <n>`), trailing newline dropped, none if unreadable/empty.
func tailLines(path string, n int) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	s := strings.TrimSuffix(string(data), "\n")
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}
