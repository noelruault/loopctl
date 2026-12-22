package router

import "fmt"

// DifficultyBands is the [dN] rubric: what makes a ticket a 1 and what makes it a 5.
// It lives in the library because three separate things must grade by the same words or routing drifts: the triage pre-pass that assigns markers (TriagePrompt), the docs that tell a plan author how to assign them by hand (cmd/router's agentDoc), and a producer loop annotating a backlog for a consumer (loopctl).
// Adapted from kimchi's orchestration instructions (Copyright 2024-2026 CAST AI Group, Inc., Apache-2.0): the d2, d4 and d5 wording follows its "simple" and "complex" chunk definitions, changed here into five bands.
// See NOTICE and LICENSE-Apache-2.0.txt.
// Measured, with caveats, in REFERENCES.md: it corrects the expensive error (hard work under-marked into a cheap band) and mildly inflates mid-band items; the aggregate route agreement moved less than the run-to-run noise.
const DifficultyBands = `- d1 mechanical, no judgement: rename, comment or doc tweak, config value, boilerplate.
- d2 straightforward: CRUD, plain data structures, CLI wiring, simple parsing (one file whose shape is obvious from the item text).
- d3 multi-file but well understood: a small package plus its tests, a local refactor, non-trivial logic with no subtle ordering.
- d4 subtle: state machines, non-trivial algorithms, cross-cutting refactors, error and edge-case-heavy paths, where correctness depends on cases that are easy to miss.
- d5 hard: concurrency (goroutines, channels, mutexes, worker pools), graph algorithms (topological sort, cycle detection, BFS/DFS), dynamic programming, signal handling, security-critical logic, novel architecture, or correctness that depends on subtle ordering.

An item that uses any d5 primitive IS d5 however small its diff looks. Under-marking is the expensive mistake: it routes the work that most needs the strongest model to the cheapest one, which then fails the gate and costs a second cycle.`

// TriagePrompt returns the annotate-the-plan prompt for the checklist at the given path (a base name, since the cycle runs in the checklist's own directory).
// One cheap cycle reads the plan and writes the [dN] markers the walk routes on. The rubric rides along because "1 trivial .. 5 hard" alone leaves the whole classification to the triage model's taste, and every routing decision downstream inherits that taste.
// Changing this text changes routing behaviour: A/B it with `go run ./eval` before and after (eval/README.md).
func TriagePrompt(file string) string {
	return fmt.Sprintf(`Read %s. For each unchecked '- [ ]' checklist item that lacks a [dN] difficulty marker, add one right after the item's backticked id, or right after the checkbox if it has no id. Edit the file in place. Change nothing else, and stop.

Difficulty is about the reasoning the work needs, not the size of the diff:

%s`, file, DifficultyBands)
}
