package runner

// Waggle routing: pick the cycle's model from the top unshipped ticket's
// difficulty. The producer annotates each backlog ticket with a difficulty
// marker ([dN]) in backlog.md; before a cycle the runner reads the first
// unchecked ticket, looks its difficulty up in Cfg.Routes, and runs that cycle
// on the routed model — cheap for easy tickets, strong for hard ones. When
// routing is off, there is no backlog, no unshipped ticket, or no [dN] marker,
// the caller falls back to Cfg.Model (current behavior).

import (
	"path/filepath"

	"github.com/noelruault/router"
)

// routeModel returns the model to run the next cycle on. With no route table it
// returns the configured fallback unchanged. Otherwise it reads the top
// unshipped ticket's difficulty from <progress>/backlog.md and returns the
// routed model for it; if nothing routes (no backlog / no marker / no matching
// band) it returns the fallback, so routing never leaves a cycle model-less.
func (r *Runner) routeModel(fallback string) string {
	if len(r.Cfg.Routes) == 0 {
		return fallback
	}
	d, ok := router.TopTicketDifficulty(backlogPath(r.Cfg.Progress), r.Cfg.Built)
	if !ok {
		return fallback
	}
	if m := r.Cfg.Routes.ModelFor(d); m != "" {
		return m
	}
	return fallback
}

// backlogPath resolves the checklist file inside the loop's progress dir ("" when the loop has no docs dir).
func backlogPath(progress string) string {
	if progress == "" {
		return ""
	}
	return filepath.Join(progress, "backlog.md")
}

// cycleModel picks the model for one cycle, and reports whether an operator pin decided it.
//
// Precedence: `--model` pin > ROUTES > MODEL. The pin short-circuits routing rather than being applied
// after it, because the flag's whole purpose is "run this launch on this model" — computing a routed
// model and then discarding it would leave the routing log line claiming a model that never ran.
// (Safe mode's diagnostic cycle still overrides both, in Run: a red ticket is decomposed cheaply
// whatever the run is pinned to, and that swap is logged where it happens.)
func (r *Runner) cycleModel() (model string, pinned bool) {
	if r.PinModel != "" {
		return r.PinModel, true
	}
	return r.routeModel(r.Cfg.Model), false
}
