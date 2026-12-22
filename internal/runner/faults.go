package runner

// Fault injection — the RELIABILITY half of the benchmark harness.
//
// StandardScenario() can only fail one way: a model too weak for its ticket.
// Real loops fail the other way far more often, because the provider is having a bad minute and the cycle comes back as prose instead of an envelope.
// This layers a frozen schedule of provider failures onto that same scenario so the runner's fault handling gets a number instead of an opinion.
//
// Windows are keyed on SIM TIME, not on cycle index, and that is deliberate.
// A fix that stops burning cycles changes how many cycles run, so an index-keyed schedule would silently hand the fixed build a different workload and make the before/after incomparable.
// Wall-clock windows are also what the real thing looks like: the API does not know which cycle you are on.

import "time"

// Fault is one provider-failure window.
// Msg is returned verbatim as the cycle's whole output, with no JSON envelope, because a failed call does not produce the success envelope.
type Fault struct {
	From  time.Duration // sim time since run start, inclusive
	Until time.Duration // exclusive
	Msg   string
	Src   string // provenance, same rules as the corpus
}

// faultCycleSecs is how long a failed call takes.
// Provider errors come back fast; that speed is exactly what makes an unrecognised one dangerous, because the loop can retry it hundreds of times per hour.
const faultCycleSecs = 15

// FaultSchedule is THE frozen fault workload, and like StandardScenario() an experiment that edits it is void.
//
// It is built to be un-riggable. It contains one account limit today's classifier DOES catch (`Session limit reached`) and one it does NOT (`Weekly limit reached`), plus a connectivity error today's classifier already handles correctly.
// Those are controls: a change that scores well by breaking the paths that already work cannot pass, because the controls would move.
func FaultSchedule() []Fault {
	m := time.Minute
	return []Fault{
		// A brief overload blip: the provider is degraded, the account is fine.
		{From: 8 * m, Until: 9 * m, Msg: "Repeated 529 Overloaded errors", Src: "cli:PYr"},
		// The trap. Contains the literal substring "usage limit" while saying it is not one.
		{From: 20 * m, Until: 21 * m, Msg: "Server is temporarily limiting requests (not your usage limit)", Src: "cli:le_"},
		// CONTROL: a real 15-minute account limit today's limitRe already matches.
		{From: 35 * m, Until: 50 * m, Msg: "Session limit reached", Src: "cli:BPt.five_hour"},
		// A real 45-minute account limit today's limitRe does not match at all.
		{From: 95 * m, Until: 140 * m, Msg: "Weekly limit reached", Src: "cli:BPt.seven_day"},
		// CONTROL: connectivity, which the runner already rolls back correctly.
		{From: 150 * m, Until: 151 * m, Msg: "Unable to connect to API. Check your internet connection", Src: "cli: connect handler"},
	}
}

// faultExec wraps the scenario executor and returns a provider failure instead of doing work whenever sim time sits inside a fault window.
type faultExec struct {
	inner  executor
	clock  *simClock
	start  time.Time
	faults []Fault
	st     *simState
}

func (e *faultExec) runCycle(env []string, spec cycleSpec) (string, error) {
	elapsed := e.clock.now().Sub(e.start)
	for _, f := range e.faults {
		if elapsed >= f.From && elapsed < f.Until {
			e.clock.advance(faultCycleSecs * time.Second)
			e.st.mu.Lock()
			e.st.faults++
			e.st.calls++
			e.st.mu.Unlock()
			return f.Msg, nil
		}
	}
	e.st.mu.Lock()
	e.st.calls++
	e.st.mu.Unlock()
	return e.inner.runCycle(env, spec)
}
