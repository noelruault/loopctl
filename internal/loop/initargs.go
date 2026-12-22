package loop

import (
	"fmt"
	"strings"
	"unicode"
)

// initOpts is the parsed form of `init <name> [opts]`, before path resolution and derivation. It mirrors the bash local variables NAME/TARGET/BRANCH/... one-to-one.
type initOpts struct {
	Name   string
	Target string
	Branch string
	Source string
	Label  string
	Docs   string
	Force  bool
	DryRun bool
}

// initUsageErr signals a usage error: the caller prints the usage block and exits 2 (bash `usage`). initDieErr signals a `die`: print "init: <msg>" to stderr and exit 1.
type initUsageErr struct{}

func (initUsageErr) Error() string { return "usage" }

type initDieErr struct{ msg string }

func (e initDieErr) Error() string { return "init: " + e.msg }

// parseInitArgs parses argv AFTER the "init" token (i.e. args[0] is <name>), mirroring the bash argument scan: name must be present and not start with '-'; each --flag consumes its value; an unknown flag is a die; --force/--dry-run are booleans. Missing values default to "" (bash `${2:-}`). Validation of required flags (--target/--branch) happens later so this stays pure and total.
func parseInitArgs(args []string) (initOpts, error) {
	var o initOpts
	if len(args) < 1 {
		return o, initUsageErr{}
	}
	name := args[0]
	// bash: [ -n "$NAME" ] && [ "${NAME#-}" = "$NAME" ] || usage
	if name == "" || strings.HasPrefix(name, "-") {
		return o, initUsageErr{}
	}
	o.Name = name

	rest := args[1:]
	i := 0
	next := func() string {
		// bash `${2:-}`: the value, or "" when the flag is last on the line.
		if i+1 < len(rest) {
			i++
			return rest[i]
		}
		return ""
	}
	for i = 0; i < len(rest); i++ {
		switch rest[i] {
		case "--target":
			o.Target = next()
		case "--branch":
			o.Branch = next()
		case "--source":
			o.Source = next()
		case "--label":
			o.Label = next()
		case "--docs":
			o.Docs = next()
		case "--force":
			o.Force = true
		case "--dry-run":
			o.DryRun = true
		default:
			return o, initDieErr{"unknown arg: " + rest[i] + " (see --help)"}
		}
	}
	return o, nil
}

// titleCaseName reproduces the bash LABEL default:
//
//	awk -F- '{for(i=1;i<=NF;i++)$i=toupper(substr($i,1,1)) substr($i,2)}1' OFS=''
//
// i.e. split NAME on '-', upper-case the first character of each field, and concatenate with no separator. "my-cool-feature" -> "MyCoolFeature".
func titleCaseName(name string) string {
	var b strings.Builder
	for _, field := range strings.Split(name, "-") {
		if field == "" {
			continue // awk's empty fields contribute nothing under OFS=''
		}
		r := []rune(field)
		r[0] = unicode.ToUpper(r[0])
		b.WriteString(string(r))
	}
	return b.String()
}

// derived holds every value init computes after option parsing + path resolution, so the scaffolding step is a straight-line consumer.
type derived struct {
	loopVars // the template substitution set
	force    bool
	dryRun   bool
}

// deriveInit resolves defaults from parsed opts. Path resolution (cd && pwd) and git checks are done by the caller (they touch the filesystem); this stays pure so it is unit-testable. target and source are the already-resolved absolute paths.
func deriveInit(o initOpts, resolvedTarget, resolvedSource string) derived {
	docs := o.Docs
	if docs == "" {
		docs = o.Name
	}
	label := o.Label
	if label == "" {
		label = titleCaseName(o.Name)
	}
	sourceLine := ""
	if resolvedSource != "" {
		sourceLine = fmt.Sprintf(" PORT FROM (read-only): %s.", resolvedSource)
	}
	return derived{
		loopVars: loopVars{
			Name:       o.Name,
			Label:      label,
			Target:     resolvedTarget,
			Branch:     o.Branch,
			Source:     resolvedSource,
			Docs:       docs,
			SourceLine: sourceLine,
		},
		force:  o.Force,
		dryRun: o.DryRun,
	}
}
