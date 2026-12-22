package loop

import (
	"strings"
	"testing"
)

// TestParseStartArgsModel: both spellings of the flag, and the trap underneath them.
//
// The load-bearing negative control is "model value is not eaten as max": a positional integer is the cycle cap, so `--model 5` must land in Model and never in Max.
func TestParseStartArgsModel(t *testing.T) {
	t.Run("--model=opus", func(t *testing.T) {
		sa := mustParse(t, []string{"--profile", "work", "--model=opus"}, 100)
		if sa.Model != "opus" {
			t.Fatalf("Model = %q, want opus", sa.Model)
		}
		if sa.Profile != "work" || sa.Max != 100 {
			t.Fatalf("model flag disturbed other args: %+v", sa)
		}
	})

	t.Run("--model opus", func(t *testing.T) {
		sa := mustParse(t, []string{"--model", "opus", "--profile", "work"}, 100)
		if sa.Model != "opus" || sa.Profile != "work" {
			t.Fatalf("got %+v, want Model=opus Profile=work", sa)
		}
	})

	t.Run("no flag means no pin", func(t *testing.T) {
		if sa := mustParse(t, []string{"--profile", "work", "50"}, 100); sa.Model != "" || sa.Max != 50 {
			t.Fatalf("got %+v, want empty Model and Max 50", sa)
		}
	})

	t.Run("model value is not eaten as max", func(t *testing.T) {
		sa := mustParse(t, []string{"--model", "5", "20"}, 100)
		if sa.Model != "5" {
			t.Fatalf("Model = %q, want the literal value 5", sa.Model)
		}
		if sa.Max != 20 {
			t.Fatalf("Max = %d, want 20 — the model value must not be consumed as the cycle cap", sa.Max)
		}
	})

	t.Run("full model ids survive", func(t *testing.T) {
		sa := mustParse(t, []string{"--model=claude-opus-4-8"}, 100)
		if sa.Model != "claude-opus-4-8" {
			t.Fatalf("Model = %q", sa.Model)
		}
	})
}

// TestStartCommandModel: the pin reaches loop-runner, and it goes LAST so that the space-anchored pgrep prefix `loop-runner <name> <max>` that status and stop match on stays untouched.
func TestStartCommandModel(t *testing.T) {
	c := Config{Kind: "runner", Key: "crawler"}
	sa := mustParse(t, []string{"--profile", "work", "--model=opus"}, 7)

	argv, dir := startCommand(c, sa, NewRegistry("/home"))
	if dir != "/home" {
		t.Fatalf("dir = %q", dir)
	}
	got := strings.Join(argv, " ")
	if want := "/home/loop-runner crawler 7 --profile work"; !strings.HasPrefix(got, want) {
		t.Fatalf("argv = %q, want prefix %q (pgrep patterns are space-anchored on it)", got, want)
	}
	if !strings.HasSuffix(got, "--model opus") {
		t.Fatalf("argv = %q, want the pin appended last", got)
	}

	t.Run("no pin adds no flag", func(t *testing.T) {
		argv, _ := startCommand(c, mustParse(t, []string{"--profile", "work"}, 7), NewRegistry("/home"))
		if got := strings.Join(argv, " "); strings.Contains(got, "--model") {
			t.Fatalf("argv = %q, want no --model when none was asked for", got)
		}
	})

	t.Run("pin composes with a lane and still lands last", func(t *testing.T) {
		sa := mustParse(t, []string{"--profile", "work", "--parallel", "--only", "g1", "--model=fable"}, 7)
		got := strings.Join(mustArgv(t, c, sa), " ")
		if !strings.Contains(got, "--parallel --only g1") || !strings.HasSuffix(got, "--model fable") {
			t.Fatalf("argv = %q, want the lane flags then the pin last", got)
		}
	})
}

func mustArgv(t *testing.T, c Config, sa StartArgs) []string {
	t.Helper()
	argv, _ := startCommand(c, sa, NewRegistry("/home"))
	return argv
}

func mustParse(t *testing.T, args []string, defaultMax int) StartArgs {
	t.Helper()
	sa, err := ParseStartArgs(args, defaultMax)
	if err != nil {
		t.Fatalf("ParseStartArgs(%v): %v", args, err)
	}
	return sa
}
