package loop

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseAssignment(t *testing.T) {
	tests := []struct {
		name          string
		line          string
		wantKey, want string
		wantOK        bool
	}{
		{"quoted", `NAME="My-App"`, "NAME", "My-App", true},
		{"bare", `KIND=runner`, "KIND", "runner", true},
		{"quoted with inline comment", `SOURCE="/a/b"   # read-only reference`, "SOURCE", "/a/b", true},
		{"bare with inline comment", `DEFAULT_MAX=100000 # cap`, "DEFAULT_MAX", "100000", true},
		{"single quoted", `PAT='loop x'`, "PAT", "loop x", true},
		{"value with spaces quoted", `PAT="loop-runner.sh key"`, "PAT", "loop-runner.sh key", true},
		{"leading spaces", `  TARGET="/t"`, "TARGET", "/t", true},
		{"empty quoted", `SOURCE=""`, "SOURCE", "", true},
		{"comment line", `# a comment`, "", "", false},
		{"blank line", ``, "", "", false},
		{"whitespace line", `   `, "", "", false},
		{"no equals", `NAME`, "", "", false},
		{"leading equals", `=oops`, "", "", false},
		{"not a shell name", `1BAD=x`, "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, val, ok := parseAssignment(tt.line)
			if ok != tt.wantOK || key != tt.wantKey || val != tt.want {
				t.Errorf("parseAssignment(%q) = (%q, %q, %v), want (%q, %q, %v)",
					tt.line, key, val, ok, tt.wantKey, tt.want, tt.wantOK)
			}
		})
	}
}

func TestDeriveRunnerDefaults(t *testing.T) {
	fields := rawFields{
		"NAME":   "My-App",
		"KIND":   "runner",
		"TARGET": "/repo",
		"DOCS":   "docs/rewrite",
	}
	c, err := derive("my-app", fields)
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	want := Config{
		Key:          "my-app",
		Label:        "My-App",
		Kind:         "runner",
		Provider:     ProviderClaude,
		Target:       "/repo",
		Docs:         "docs/rewrite",
		Log:          "/repo/.backups/my-app.log",
		Pat:          `loop-runner my-app `,
		Built:        "/repo/docs/rewrite/built.md",
		DefaultMax:   100000,
		CycleTimeout: 1800,
		StallLimit:   3,
		MinCycleSecs: 120,
		Progress:     "/repo/docs/rewrite",
		ClaimTTLSecs: 3600,
	}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("derive runner defaults\n got %+v\nwant %+v", c, want)
	}
}

func TestDeriveRunnerNoDocs(t *testing.T) {
	// No DOCS: Progress stays empty and Built collapses to <target>/built.md.
	c, err := derive("k", rawFields{"TARGET": "/t"})
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	if c.Progress != "" {
		t.Errorf("Progress = %q, want empty", c.Progress)
	}
	if c.Built != "/t/built.md" {
		t.Errorf("Built = %q, want /t/built.md", c.Built)
	}
	if c.Label != "k" {
		t.Errorf("Label = %q, want key fallback k", c.Label)
	}
}

func TestDeriveLoopKind(t *testing.T) {
	tests := []struct {
		name      string
		fields    rawFields
		wantBuilt string
		wantMax   int
		wantErr   bool
	}{
		{
			name:      "relative BUILT joined onto target",
			fields:    rawFields{"KIND": "loop", "TARGET": "/t", "PAT": "mydriver", "DRIVER": "mydriver"},
			wantBuilt: "/t/docs/built.md",
			wantMax:   1000,
		},
		{
			name:      "explicit relative BUILT",
			fields:    rawFields{"KIND": "loop", "TARGET": "/t", "PAT": "d", "DRIVER": "d", "BUILT": "out/ship.md"},
			wantBuilt: "/t/out/ship.md",
			wantMax:   1000,
		},
		{
			name:      "absolute BUILT kept verbatim",
			fields:    rawFields{"KIND": "loop", "TARGET": "/t", "PAT": "d", "DRIVER": "d", "BUILT": "/abs/ship.md"},
			wantBuilt: "/abs/ship.md",
			wantMax:   1000,
		},
		{
			name:    "loop missing PAT errors",
			fields:  rawFields{"KIND": "loop", "TARGET": "/t", "DRIVER": "d"},
			wantErr: true,
		},
		{
			name:    "loop missing DRIVER errors",
			fields:  rawFields{"KIND": "loop", "TARGET": "/t", "PAT": "d"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := derive("k", tt.fields)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("derive: %v", err)
			}
			if c.Built != tt.wantBuilt {
				t.Errorf("Built = %q, want %q", c.Built, tt.wantBuilt)
			}
			if c.DefaultMax != tt.wantMax {
				t.Errorf("DefaultMax = %d, want %d", c.DefaultMax, tt.wantMax)
			}
			if c.Progress != "" {
				t.Errorf("Progress = %q, want empty for KIND=loop", c.Progress)
			}
		})
	}
}

func TestDeriveMissingTargetErrors(t *testing.T) {
	if _, err := derive("k", rawFields{"KIND": "runner"}); err == nil {
		t.Fatal("expected error for missing TARGET, got nil")
	}
}

func TestDeriveProvider(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ProviderClaude},
		{"codex", ProviderCodex},
		{"Codex", ProviderCodex},
		{" claude ", ProviderClaude},
	} {
		got, err := derive("k", rawFields{"TARGET": "/repo", "PROVIDER": c.in})
		if err != nil {
			t.Fatalf("PROVIDER=%q: %v", c.in, err)
		}
		if got.Provider != c.want {
			t.Errorf("PROVIDER=%q -> %q, want %q", c.in, got.Provider, c.want)
		}
	}
	// A typo must not fall back to claude: it would run a codex loop's model name through the wrong CLI and fail every cycle in a way that reads like a model problem.
	if _, err := derive("k", rawFields{"TARGET": "/repo", "PROVIDER": "codeks"}); err == nil {
		t.Fatal("expected an error for an unknown PROVIDER, got nil")
	}
}

func TestParseLoopFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.loop")
	body := "# header comment\n" +
		"NAME=\"Sample\"\n" +
		"KIND=runner\n" +
		"TARGET=\"/repo\"   # inline\n" +
		"DOCS=\"docs/x\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	fields, err := parseLoopFile(path)
	if err != nil {
		t.Fatalf("parseLoopFile: %v", err)
	}
	if fields["NAME"] != "Sample" || fields["TARGET"] != "/repo" || fields["DOCS"] != "docs/x" {
		t.Errorf("unexpected fields: %+v", fields)
	}
}

func TestAtoiDefault(t *testing.T) {
	tests := []struct {
		in   string
		def  int
		want int
	}{
		{"100000", 5, 100000},
		{"", 5, 5},
		{"  ", 5, 5},
		{"abc", 5, 5},
		{"12x", 5, 5},
		{"0", 5, 0},
	}
	for _, tt := range tests {
		if got := atoiDefault(tt.in, tt.def); got != tt.want {
			t.Errorf("atoiDefault(%q, %d) = %d, want %d", tt.in, tt.def, got, tt.want)
		}
	}
}

func TestAtobDefault(t *testing.T) {
	tests := []struct {
		in   string
		def  bool
		want bool
	}{
		{"1", false, true},
		{"true", false, true},
		{"YES", false, true},
		{"on", false, true},
		{"0", true, false},
		{"false", true, false},
		{"off", true, false},
		{"", true, true},
		{"", false, false},
		{"garbage", true, true},
	}
	for _, tt := range tests {
		if got := atobDefault(tt.in, tt.def); got != tt.want {
			t.Errorf("atobDefault(%q, %v) = %v, want %v", tt.in, tt.def, got, tt.want)
		}
	}
}

// TestDeriveSafeMode: SAFE_MODE / SAFE_MODEL parse into the Config, and default off (current behavior) when unset.
func TestDeriveSafeMode(t *testing.T) {
	on, err := derive("demo", rawFields{"TARGET": "/tmp", "SAFE_MODE": "1", "SAFE_MODEL": "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	if !on.SafeMode || on.SafeModel != "haiku" {
		t.Errorf("SAFE_MODE/SAFE_MODEL not derived: SafeMode=%v SafeModel=%q", on.SafeMode, on.SafeModel)
	}
	off, err := derive("demo", rawFields{"TARGET": "/tmp"})
	if err != nil {
		t.Fatal(err)
	}
	if off.SafeMode {
		t.Errorf("SafeMode should default off, got true")
	}
}
