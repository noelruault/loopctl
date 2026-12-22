package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/router"
)

// TestCycleModelPin: `start --model <name>` must win over BOTH the config's MODEL and its ROUTES table.
//
// The negative control is the middle case: routing is ON and would pick a different model for this ticket's difficulty, so a pin that merely seeded the fallback would still come back "sonnet" and the test would fail. That is the exact bug worth guarding — the flag reads as "run this on opus" and would silently have run most cycles on whatever the backlog's top difficulty routed to.
func TestCycleModelPin(t *testing.T) {
	dir := t.TempDir()
	// A d3 ticket: with the table below, routing alone resolves to sonnet, never to the pin.
	if err := os.WriteFile(filepath.Join(dir, "backlog.md"), []byte("- [ ] `T02` [d3] next\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt, err := router.ParseRoutes("1-2:haiku,3-4:sonnet,5:fable")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("no pin, routing on: routed model, not pinned", func(t *testing.T) {
		r := &Runner{Cfg: loop.Config{Progress: dir, Routes: rt, Model: "opus"}}
		got, pinned := r.cycleModel()
		if got != "sonnet" || pinned {
			t.Fatalf("cycleModel = (%q, %v), want (sonnet, false)", got, pinned)
		}
	})

	t.Run("pin beats routing", func(t *testing.T) {
		r := &Runner{Cfg: loop.Config{Progress: dir, Routes: rt, Model: "opus"}, PinModel: "fable"}
		got, pinned := r.cycleModel()
		if got != "fable" || !pinned {
			t.Fatalf("cycleModel = (%q, %v), want (fable, true) — routing must not override an operator pin", got, pinned)
		}
	})

	t.Run("pin beats MODEL when routing is off", func(t *testing.T) {
		r := &Runner{Cfg: loop.Config{Progress: dir, Model: "opus"}, PinModel: "fable"}
		got, pinned := r.cycleModel()
		if got != "fable" || !pinned {
			t.Fatalf("cycleModel = (%q, %v), want (fable, true)", got, pinned)
		}
	})

	t.Run("empty pin is not a pin", func(t *testing.T) {
		r := &Runner{Cfg: loop.Config{Progress: dir, Model: "opus"}, PinModel: ""}
		got, pinned := r.cycleModel()
		if got != "opus" || pinned {
			t.Fatalf("cycleModel = (%q, %v), want (opus, false)", got, pinned)
		}
	})
}
