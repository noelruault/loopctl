package loop

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestResolveProfile(t *testing.T) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory to expand ~ against")
	}
	reg := NewRegistry(t.TempDir())
	claude, codex := Config{Key: "demo", Provider: ProviderClaude}, Config{Key: "demo", Provider: ProviderCodex}

	// No profiles.conf at all is the normal install.
	for _, name := range []string{"", DefaultProfile} {
		if got, err := reg.ResolveProfile(claude, name); err != nil || got != (AccountEnv{}) {
			t.Errorf("ResolveProfile(%q) = %+v, %v, want the inherited login", name, got, err)
		}
	}
	if _, err := reg.ResolveProfile(claude, "work"); err == nil {
		t.Error("an unknown profile must be an error, not the default login")
	}

	writeFile(t, reg.ProfilesPath, "# comment\n\nwork = /profiles/work\nside=\"~/claude side\"\n")
	for name, want := range map[string]string{"work": "/profiles/work", "side": filepath.Join(userHome, "claude side")} {
		if got, err := reg.ResolveProfile(claude, name); err != nil || got.ConfigDir != want {
			t.Errorf("ResolveProfile(%q) = %+v, %v, want %q", name, got, err, want)
		}
	}
	if _, err := reg.ResolveProfile(codex, "work"); err == nil {
		t.Error("a claude profile on a codex loop must be refused, because it would change nothing")
	}
}

func TestReadProfilesRejectsMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.conf")
	for _, line := range []string{"work", "=/x", "work=", "work=relative/dir", "--model=/x", "two words=/x", "default=/x"} {
		writeFile(t, path, "ok=/fine\n"+line+"\n")
		if got, err := readProfiles(path); err == nil || !strings.Contains(err.Error(), ":2:") {
			t.Errorf("readProfiles(%q) = %v, %v, want an error naming line 2", line, got, err)
		}
	}
}

func TestApplyAccountEnv(t *testing.T) {
	base := []string{
		"PATH=/bin",
		"HOME=/home/dev",
		"ANTHROPIC_API_KEY=k",
		"ANTHROPIC_AUTH_TOKEN=t",
		"CLAUDE_CODE_OAUTH_TOKEN=o",
		"CLAUDE_CONFIG_DIR=/inherited",
	}
	if got := ApplyAccountEnv(base, AccountEnv{}); !reflect.DeepEqual(got, base) {
		t.Errorf("the default profile changed the environment: %v", got)
	}
	env := ApplyAccountEnv(base, AccountEnv{ConfigDir: "/profiles/work"})
	assertEnv(t, env, map[string]string{"PATH": "/bin", "HOME": "/home/dev", "CLAUDE_CONFIG_DIR": "/profiles/work"})
	assertEnvAbsent(t, env, "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN")
}

func TestClaudeConfigDirs(t *testing.T) {
	reg := NewRegistry(t.TempDir())
	env := map[string]string{"HOME": "/home/dev"}
	getenv := func(k string) string { return env[k] }
	if got, want := reg.claudeConfigDirs(getenv), []string{"/home/dev/.claude"}; !reflect.DeepEqual(got, want) {
		t.Errorf("claudeConfigDirs = %v, want %v", got, want)
	}
	env["CLAUDE_CONFIG_DIR"] = "/custom"
	writeFile(t, reg.ProfilesPath, "work=/profiles/work\n")
	if got, want := reg.claudeConfigDirs(getenv), []string{"/custom", "/profiles/work"}; !reflect.DeepEqual(got, want) {
		t.Errorf("claudeConfigDirs = %v, want %v", got, want)
	}
}

func TestDiscoverHome(t *testing.T) {
	bin, user := t.TempDir(), t.TempDir()
	find := func(override string) *Registry {
		t.Helper()
		reg, err := discover(override, bin, user)
		if err != nil {
			t.Fatal(err)
		}
		return reg
	}

	// `go install` puts both binaries in $GOBIN with no loops/ beside them.
	writeFile(t, filepath.Join(bin, "loop-runner"), "")
	reg := find("")
	if want := filepath.Join(user, ".loopctl"); reg.Home != want {
		t.Errorf("installed home = %q, want %q", reg.Home, want)
	}
	if want := filepath.Join(bin, "loop-runner"); reg.RunnerPath != want {
		t.Errorf("runner = %q, want the one beside loopctl %q", reg.RunnerPath, want)
	}

	writeFile(t, filepath.Join(bin, "loops", "demo.loop"), "")
	if got := find("").Home; got != bin {
		t.Errorf("checkout home = %q, want %q", got, bin)
	}
	if got := find("/override").Home; got != "/override" {
		t.Errorf("LOOPCTL_HOME home = %q", got)
	}
	if got := find("relative").Home; !filepath.IsAbs(got) {
		t.Errorf("home = %q, want it absolute", got)
	}
}
