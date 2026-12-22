// Package router is the model-routing core extracted from loopctl: decide which Claude model a unit of work should run on (difficulty → model route tables), decode the `claude -p --output-format json` result envelope, and keep a per-cycle usage ledger (cost, tokens, turns) beside the log.
//
// It is loop-agnostic: loopctl's runner uses it for unattended build loops, and cmd/router uses it to walk a finite checklist in the foreground.
// What routing was measured to save, and where it saved nothing, is in REFERENCES.md.
package router

import (
	"fmt"
	"strconv"
	"strings"
)

// Route maps an inclusive difficulty band [Lo,Hi] to the model a cycle on a ticket in that band should run, and optionally the reasoning effort it runs at. It is one segment of a RouteTable.
type Route struct {
	Lo, Hi int
	Model  string
	Effort string // reasoning level for the band ("" = leave the caller's default); cheap models keep their price edge at low effort, so the band that picks the model should pick the effort too
}

// RouteTable is an ordered set of difficulty->model routes (waggle routing).
// The first route whose band contains the difficulty wins, so overlapping bands resolve by declaration order.
type RouteTable []Route

// Lookup returns the route whose band contains difficulty, or ok=false when none does. Callers wanting both the model and the effort of a band read them from one lookup.
func (rt RouteTable) Lookup(difficulty int) (Route, bool) {
	for _, r := range rt {
		if difficulty >= r.Lo && difficulty <= r.Hi {
			return r, true
		}
	}
	return Route{}, false
}

// ModelFor returns the model routed for a ticket difficulty, or "" when no band contains it (the caller then falls back to its configured default model).
func (rt RouteTable) ModelFor(difficulty int) string {
	r, _ := rt.Lookup(difficulty)
	return r.Model
}

// ParseRoutes parses a route spec like "1-2:haiku,3-4:sonnet,5:opus" into a RouteTable.
// Each comma-separated segment is "<lo>-<hi>:<model>[:<effort>]" or the single point "<n>:<model>[:<effort>]".
// <model> is passed verbatim to `claude --model`, so it may be a family alias (haiku/sonnet/opus) or a pinned full name (e.g. "5:claude-opus-4-8") to send a band to one specific model version.
// <effort> is optional and equally verbatim to `claude --effort` (low/medium/high/xhigh/max at the time of writing): unvalidated on purpose, so a newly shipped level works without a router release.
// Whitespace around pieces is tolerated.
// An empty (or all-whitespace) spec parses to nil with no error — routing simply off.
// A malformed segment (missing model, empty effort, extra field, bad number, hi<lo) is an error so a typo in a config file is loud rather than silently disabling routing.
func ParseRoutes(spec string) (RouteTable, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	var rt RouteTable
	for seg := range strings.SplitSeq(spec, ",") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		// Fixed field count rather than "last colon is the model": with the optional effort field, a wrong number of colons is a typo worth naming, not something to guess at.
		parts := strings.Split(seg, ":")
		if len(parts) < 2 || len(parts) > 3 {
			return nil, fmt.Errorf("router: bad route %q: want <range>:<model>[:<effort>]", seg)
		}
		model := strings.TrimSpace(parts[1])
		if model == "" {
			return nil, fmt.Errorf("router: route %q has no model", seg)
		}
		var effort string
		if len(parts) == 3 {
			if effort = strings.TrimSpace(parts[2]); effort == "" {
				return nil, fmt.Errorf("router: route %q has an empty effort (drop the trailing ':' to use the default)", seg)
			}
		}
		lo, hi, err := parseBand(strings.TrimSpace(parts[0]))
		if err != nil {
			return nil, fmt.Errorf("router: route %q: %w", seg, err)
		}
		rt = append(rt, Route{Lo: lo, Hi: hi, Model: model, Effort: effort})
	}
	return rt, nil
}

// parseBand parses "lo-hi" or a single "n" into an inclusive [lo,hi] band.
func parseBand(s string) (lo, hi int, err error) {
	if loPart, hiPart, found := strings.Cut(s, "-"); found {
		lo, err = strconv.Atoi(strings.TrimSpace(loPart))
		if err != nil {
			return 0, 0, fmt.Errorf("bad range low %q", s)
		}
		hi, err = strconv.Atoi(strings.TrimSpace(hiPart))
		if err != nil {
			return 0, 0, fmt.Errorf("bad range high %q", s)
		}
	} else {
		lo, err = strconv.Atoi(s)
		if err != nil {
			return 0, 0, fmt.Errorf("bad difficulty %q", s)
		}
		hi = lo
	}
	if hi < lo {
		return 0, 0, fmt.Errorf("range high %d < low %d", hi, lo)
	}
	return lo, hi, nil
}
