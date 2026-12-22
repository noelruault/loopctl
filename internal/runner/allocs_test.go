package runner

// Allocation ceilings for the parts of the seam loopctl owns. Wall-clock is machine-dependent and cannot be gated; allocation counts are deterministic and can.
// Router's own functions have ceilings in router (TestAllocationCeilings there), so a regression is caught by whoever can fix it.

import "testing"

func TestSeamAllocationCeilings(t *testing.T) {
	r := benchRunner(t, 94, 588, "1-2:haiku,3-4:sonnet,5:opus")

	// routeModel re-reads backlog.md and built.md on every cycle, so its allocations scale with the loop's whole history of shipped ids.
	if got := testing.AllocsPerRun(20, func() { r.routeModel("opus") }); got > 780 {
		t.Errorf("routeModel allocates %.0f per call, ceiling 780 — see EXPERIMENTS.md, the seam axis", got)
	}
}
