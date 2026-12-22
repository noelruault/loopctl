package loop

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultProfile labels a loop that runs on whatever login `claude` already uses in this environment.
const DefaultProfile = "default"

// AccountEnv is the pure result of selecting a profile, kept a value rather than a mutation of os.Environ so resolution stays testable without touching the real environment.
// The zero value means "inherit": the child gets the environment unchanged, so CLAUDE_CONFIG_DIR is honored when set and claude uses its standard directory when it is not.
type AccountEnv struct {
	// ConfigDir is exported as CLAUDE_CONFIG_DIR, and claude keeps one login per config directory.
	// It stays empty for the default profile instead of being filled with ~/.claude: exporting the variable, even with the standard path, can make claude look for a different stored login than the one the user has.
	ConfigDir string
}

// ResolveProfile turns a profile name into the environment its cycles run under.
// An unknown name is an error, never a fall back to the default login: a typo must not spend a different account than the one the user named.
func (r *Registry) ResolveProfile(c Config, name string) (AccountEnv, error) {
	if name == "" || name == DefaultProfile {
		return AccountEnv{}, nil
	}
	if c.Provider == ProviderCodex {
		return AccountEnv{}, fmt.Errorf("loopctl: --profile selects a claude config directory, and %s runs on codex; export CODEX_HOME before start instead", c.Key)
	}
	profiles, err := readProfiles(r.ProfilesPath)
	if err != nil {
		return AccountEnv{}, err
	}
	dir, ok := profiles[name]
	if !ok {
		return AccountEnv{}, fmt.Errorf("loopctl: no profile %q in %s (add a line: %s=/path/to/claude-config-dir)", name, r.ProfilesPath, name)
	}
	return AccountEnv{ConfigDir: dir}, nil
}

// readProfiles parses `name=/abs/config/dir` lines. Blank lines and # comments are skipped, and a missing file means no profiles.
func readProfiles(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	profiles := map[string]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, dir, ok := strings.Cut(line, "=")
		name, dir = strings.TrimSpace(name), unquoteValue(dir)
		if rest, tilde := strings.CutPrefix(dir, "~/"); tilde {
			home, herr := os.UserHomeDir()
			if herr != nil {
				return nil, herr
			}
			dir = filepath.Join(home, rest)
		}
		switch {
		case !ok || name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, " \t"):
			return nil, fmt.Errorf("loopctl: %s:%d: want name=/path/to/claude-config-dir", path, n)
		case name == DefaultProfile:
			return nil, fmt.Errorf("loopctl: %s:%d: %q is reserved for the login claude already uses", path, n, DefaultProfile)
		case !filepath.IsAbs(dir):
			return nil, fmt.Errorf("loopctl: %s:%d: profile %q needs an absolute path, got %q", path, n, name, dir)
		}
		profiles[name] = dir
	}
	return profiles, sc.Err()
}

// ApplyAccountEnv applies a resolved profile onto a base os.Environ()-shaped slice and returns the environment for a launched child.
// A named profile also drops the API and OAuth token variables, because a stray one would outrank that profile's stored login.
// HOME is deliberately left untouched: repointing it hides the login keychain and the git and gh configuration from the cycle.
func ApplyAccountEnv(base []string, e AccountEnv) []string {
	if e.ConfigDir == "" {
		return base
	}
	drop := map[string]bool{
		"CLAUDE_CONFIG_DIR":       true,
		"ANTHROPIC_API_KEY":       true,
		"ANTHROPIC_AUTH_TOKEN":    true,
		"CLAUDE_CODE_OAUTH_TOKEN": true,
	}
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if k, _, _ := strings.Cut(kv, "="); !drop[k] {
			out = append(out, kv)
		}
	}
	return append(out, "CLAUDE_CONFIG_DIR="+e.ConfigDir)
}

// claudeDir is the config directory a cycle running under e writes its transcript to.
func (e AccountEnv) claudeDir(getenv func(string) string) string {
	if e.ConfigDir != "" {
		return e.ConfigDir
	}
	if dir := getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(getenv("HOME"), ".claude")
}

// claudeConfigDirs lists every directory a claude cycle may have written its transcript under: the inherited one plus each configured profile.
// A profiles.conf that does not parse only narrows the search here; start is where it is reported.
func (r *Registry) claudeConfigDirs(getenv func(string) string) []string {
	dirs := []string{AccountEnv{}.claudeDir(getenv)}
	profiles, _ := readProfiles(r.ProfilesPath)
	for _, dir := range profiles {
		dirs = append(dirs, dir)
	}
	return dirs
}
