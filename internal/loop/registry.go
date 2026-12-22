package loop

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Registry resolves the loopctl directory layout and reads the loop configs inside it. It is the Go mirror of the bash $HERE / $LOOPS_DIR / $ARCHIVE_DIR /
// $LOOPS_CONF globals plus list_loops / load_loop.
type Registry struct {
	Home         string // loopctl home dir ($HERE)
	LoopsDir     string // <home>/loops
	ArchiveDir   string // <home>/loops/archived
	ProfilesPath string // <home>/profiles.conf, optional (see account.go)
	RunnerPath   string // the loop-runner binary `start` launches
}

// NewRegistry builds a Registry from an explicit home dir. Tests construct it this way so they never depend on the executable's location.
func NewRegistry(home string) *Registry {
	return &Registry{
		Home:         home,
		LoopsDir:     filepath.Join(home, "loops"),
		ArchiveDir:   filepath.Join(home, "loops", "archived"),
		ProfilesPath: filepath.Join(home, "profiles.conf"),
		RunnerPath:   filepath.Join(home, "loop-runner"),
	}
}

// DiscoverRegistry resolves the home dir and the loop-runner binary for the running executable.
func DiscoverRegistry() (*Registry, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	userHome, err := os.UserHomeDir()
	if err != nil && os.Getenv("LOOPCTL_HOME") == "" {
		return nil, err
	}
	return discover(os.Getenv("LOOPCTL_HOME"), filepath.Dir(exe), userHome)
}

// discover picks the home: LOOPCTL_HOME, else the binary's own directory when it holds loops/ (a checkout built in place), else ~/.loopctl.
// The last case is what `go install` needs, because $GOBIN is no place to keep loop configs.
// The result is absolute because it becomes the working directory of a detached runner that resolves it again.
func discover(override, binDir, userHome string) (*Registry, error) {
	home := override
	if home == "" {
		home = filepath.Join(userHome, ".loopctl")
		if info, err := os.Stat(filepath.Join(binDir, "loops")); err == nil && info.IsDir() {
			home = binDir
		}
	}
	home, err := filepath.Abs(home)
	if err != nil {
		return nil, err
	}
	reg := NewRegistry(home)
	if beside := filepath.Join(binDir, "loop-runner"); fileExists(beside) {
		reg.RunnerPath = beside
	}
	return reg, nil
}

// listStems lists the *.loop stems in dir, ordered exactly like the bash
// `ls "$dir"/*.loop`: byte-sorted on the FULL "<stem>.loop" filename (so e.g.
// "demo-review" sorts before "demo", because '-' < '.'). A missing dir yields an empty list, matching `ls ... 2>/dev/null`.
func listStems(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".loop") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names) // byte order == C-locale ls order on the .loop filenames
	stems := make([]string, len(names))
	for i, n := range names {
		stems[i] = strings.TrimSuffix(n, ".loop")
	}
	return stems, nil
}

// ListLoops returns the active loop stems (loops/*.loop; archived/ is not globbed, so parked loops never appear here).
func (r *Registry) ListLoops() ([]string, error) { return listStems(r.LoopsDir) }

// ListArchived returns the parked loop stems (loops/archived/*.loop).
func (r *Registry) ListArchived() ([]string, error) { return listStems(r.ArchiveDir) }

// DefaultLoop mirrors bash default_loop: the trimmed contents of loops/DEFAULT if readable, else the sole active loop, else "".
func (r *Registry) DefaultLoop() string {
	if data, err := os.ReadFile(filepath.Join(r.LoopsDir, "DEFAULT")); err == nil {
		return strings.Map(dropSpace, string(data))
	}
	all, _ := r.ListLoops()
	if len(all) == 1 {
		return all[0]
	}
	return ""
}

func dropSpace(r rune) rune {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return -1
	}
	return r
}

// Load reads and derives the config for key from loops/ (dir==""), or from an explicit dir override such as ArchiveDir (used to inspect parked loops).
func (r *Registry) Load(key, dir string) (Config, error) {
	if dir == "" {
		dir = r.LoopsDir
	}
	fields, err := parseLoopFile(filepath.Join(dir, key+".loop"))
	if err != nil {
		return Config{}, err
	}
	return derive(key, fields)
}
