package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/router"
)

// TestRouteModel: the runner's per-cycle decision. Routing off returns the
// fallback; routing on maps the top ticket's difficulty; no match falls back.
func TestRouteModel(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "backlog.md"), []byte("- [x] `T01` [d1] done\n- [ ] `T02` [d3] next\n"), 0o644)

	rt, err := router.ParseRoutes("1-2:haiku,3-4:sonnet,5:opus")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("routing off returns fallback unchanged", func(t *testing.T) {
		r := &Runner{Cfg: loop.Config{Progress: dir, Model: "opus"}}
		if got := r.routeModel("opus"); got != "opus" {
			t.Fatalf("routeModel = %q, want opus", got)
		}
	})

	t.Run("routes top ticket (d3 -> sonnet)", func(t *testing.T) {
		r := &Runner{Cfg: loop.Config{Progress: dir, Routes: rt, Model: "opus"}}
		if got := r.routeModel("opus"); got != "sonnet" {
			t.Fatalf("routeModel = %q, want sonnet", got)
		}
	})

	t.Run("no backlog -> fallback", func(t *testing.T) {
		r := &Runner{Cfg: loop.Config{Progress: t.TempDir(), Routes: rt, Model: "opus"}}
		if got := r.routeModel("opus"); got != "opus" {
			t.Fatalf("routeModel = %q, want opus fallback", got)
		}
	})

	t.Run("difficulty outside all bands -> fallback", func(t *testing.T) {
		d9 := t.TempDir()
		os.WriteFile(filepath.Join(d9, "backlog.md"), []byte("- [ ] `T` [d9] huge\n"), 0o644)
		r := &Runner{Cfg: loop.Config{Progress: d9, Routes: rt, Model: "opus"}}
		if got := r.routeModel("opus"); got != "opus" {
			t.Fatalf("routeModel = %q, want opus fallback", got)
		}
	})
}
