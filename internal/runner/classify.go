package runner

import "github.com/noelruault/router"

// Failure recognition now lives in router (router/classify.go).
// The "measured, not argued" decisions — classify one cycle-output blob into the reaction it needs, and parse a limit's reset time — moved there so every executor self-heals off ONE classifier instead of each re-deriving it.
// loopctl keeps the REACTION (this package's run loop: waits, back-off, pause, respawn) and re-exports router's recognition under the names the runner already uses, so the move is a pure consumption change with no call-site churn.
// The corpus, its benchmark, and the classifier tests are the router repo's now (router/classify_test.go), under its measured discipline.

// MsgClass and its four values are router's; aliased so the run loop's switch keeps compiling unchanged.
type MsgClass = router.MsgClass

const (
	ClassNormal    = router.ClassNormal
	ClassTransient = router.ClassTransient
	ClassLimit     = router.ClassLimit
	ClassFatal     = router.ClassFatal
)

// The decision seams the run loop calls, as thin forwards to router.
var (
	classifyOutput = router.Classify
	isAccountLimit = router.IsAccountLimit
	isNetworkError = router.IsNetworkError
	resetWait      = router.ResetWait
)

// Corpus + benchmark forwards, kept so cmd/loopsim's -classify path and the loopctl-side tests keep resolving. The authoritative copies live in router.
type (
	CorpusEntry    = router.CorpusEntry
	ClassifyResult = router.ClassifyResult
)

// MessageCorpus and ClassifyBench forward to router so `loopsim -classify` scores the same classifier every executor runs.
func MessageCorpus() []router.CorpusEntry  { return router.MessageCorpus() }
func ClassifyBench() router.ClassifyResult { return router.ClassifyBench() }
