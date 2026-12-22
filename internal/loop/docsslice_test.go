package loop

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Tests for the shipped scripts/docs-slice.sh, run as real bash against a fixture, the same way the selector tests run scripts/loop-next.sh.
//
// sliceFixture is one line per element so the assertions can talk about line NUMBERS, which are part of the contract: a citation of the form `findings.md:223` must still resolve against a slice.
var sliceFixture = []string{
	/*  1 */ "# Loop findings",
	/*  2 */ "",
	/*  3 */ "Preamble every cycle needs — before any heading, so always kept.",
	/*  4 */ "",
	/*  5 */ "## APPARATUS — the shared harness",
	/*  6 */ "",
	/*  7 */ "Shared framing: no id in this heading, and none in its parent either.",
	/*  8 */ "",
	/*  9 */ "### The rebuild, proven byte-exact",
	/* 10 */ "",
	/* 11 */ "Still shared — inherits APPARATUS, which belongs to nobody in particular.",
	/* 12 */ "",
	/* 13 */ "## res-03-operating-point — the region sweep",
	/* 14 */ "",
	/* 15 */ "res-03 body.",
	/* 16 */ "",
	/* 17 */ "### The numbers",
	/* 18 */ "",
	/* 19 */ "An id-less subsection: this belongs to res-03, NOT to every id.",
	/* 20 */ "",
	/* 21 */ "```",
	/* 22 */ "# AssertionError: want 200, got 500",
	/* 23 */ "```",
	/* 24 */ "",
	/* 25 */ "Still res-03: the line inside the fence is a traceback, not a heading.",
	/* 26 */ "",
	/* 27 */ "## res-08-cache-variants — frozen variants",
	/* 28 */ "",
	/* 29 */ "res-08 body.",
	/* 30 */ "",
	/* 31 */ "### fix-46 + fix-47 + fix-48 — one fixing pass, three ids",
	/* 32 */ "",
	/* 33 */ "A heading naming several ids at once.",
	/* 34 */ "",
	/* 35 */ "## res-12 — object map",
	/* 36 */ "",
	/* 37 */ "Heading abbreviates; the backlog spells it res-12-object-map.",
}

// sliceLines runs the rendered docs-slice.sh over the fixture and returns the ORIGINAL line numbers it printed, plus the raw output for content assertions.
func sliceLines(t *testing.T, target string, args ...string) (map[int]bool, string) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(target, "scripts", "docs-slice.sh")}, args...)...)
	cmd.Dir = target
	cmd.Env = append(os.Environ(), "DOCS_ROOT="+target, "DOCS=feat")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docs-slice.sh %v: %v", args, err)
	}
	got := map[int]bool{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l == "" {
			continue
		}
		num, _, ok := strings.Cut(l, ":")
		if !ok {
			t.Fatalf("output line %q has no line-number prefix — a citation could not resolve against this slice", l)
		}
		n, cerr := strconv.Atoi(num)
		if cerr != nil {
			t.Fatalf("line-number prefix %q is not a number", num)
		}
		got[n] = true
	}
	return got, string(out)
}

// scaffoldSliceFixture scaffolds a loop (which installs scripts/docs-slice.sh) and writes the fixture as docs/feat/findings.md.
func scaffoldSliceFixture(t *testing.T) string {
	t.Helper()
	target, _ := scaffoldLoop(t)
	body := strings.Join(sliceFixture, "\n") + "\n"
	writeFile(t, filepath.Join(target, "docs", "feat", "findings.md"), body)
	return target
}

// TestDocsSliceKeepsOnlyWhatTheIdOwns is the whole point of the script, plus the defect that made the first version nearly useless: an id-less subsection must inherit its PARENT, not be treated as shared framing.
func TestDocsSliceKeepsOnlyWhatTheIdOwns(t *testing.T) {
	target := scaffoldSliceFixture(t)
	got, out := sliceLines(t, target, "findings", "res-03")

	// Preamble + shared framing: always present, because the per-ticket sections rest on it.
	for _, n := range []int{1, 3, 5, 7, 9, 11} {
		if !got[n] {
			t.Errorf("line %d (%q) missing — preamble and id-less framing are shared", n, sliceFixture[n-1])
		}
	}
	// res-03's own section, including its id-less subsection.
	for _, n := range []int{13, 15, 17, 19, 25} {
		if !got[n] {
			t.Errorf("line %d (%q) missing from res-03's slice", n, sliceFixture[n-1])
		}
	}
	// Another id's section must NOT come along.
	for _, n := range []int{27, 29, 31, 33, 35, 37} {
		if got[n] {
			t.Errorf("line %d (%q) leaked into res-03's slice", n, sliceFixture[n-1])
		}
	}
	// The line-number prefix must be the ORIGINAL number, or citations stop resolving.
	if !strings.Contains(out, "13:## res-03-operating-point") {
		t.Errorf("line 13 not emitted with its original number:\n%s", out)
	}
}

// TestDocsSliceDoesNotLeakAnotherIdsSubsection is the same defect from the other side: `### The numbers` under `## res-03 ...` must be invisible to res-08.
// If id-less headings were shared, every subsection of every ticket would land in every slice.
func TestDocsSliceDoesNotLeakAnotherIdsSubsection(t *testing.T) {
	target := scaffoldSliceFixture(t)
	got, _ := sliceLines(t, target, "findings", "res-08-cache-variants")

	for _, n := range []int{27, 29} {
		if !got[n] {
			t.Errorf("line %d missing from res-08's own slice", n)
		}
	}
	for _, n := range []int{17, 19, 25} {
		if got[n] {
			t.Errorf("line %d (%q) leaked — it belongs to res-03 via its parent heading", n, sliceFixture[n-1])
		}
	}
}

// TestDocsSliceIgnoresHeadingsInsideFences pins the second defect.
// findings.md carries a Python traceback whose `# AssertionError...` line reads as a level-1 heading if fences are not tracked, which resets ownership to the top level and hands the whole rest of the file to every id.
func TestDocsSliceIgnoresHeadingsInsideFences(t *testing.T) {
	target := scaffoldSliceFixture(t)
	got, _ := sliceLines(t, target, "findings", "res-12-object-map")

	// The fenced `#` sits inside res-03's section.
	// If it were parsed as a heading, everything after it (lines 25+) would be top-level and therefore shared with res-12.
	if got[25] {
		t.Error("line 25 leaked into res-12's slice: the `#` inside the fence was parsed as a heading")
	}
	if !got[35] || !got[37] {
		t.Error("res-12's own section is missing")
	}
}

// TestDocsSliceMatchesIdsBothWays covers the abbreviation problem: headings shorten what the backlog spells out, so matching must work from either end.
// A heading `### fix-46` has to answer a request for `fix-46-rounding-in-totals`, and a heading `## res-12` has to answer `res-12-object-map`.
func TestDocsSliceMatchesIdsBothWays(t *testing.T) {
	target := scaffoldSliceFixture(t)

	// Short heading, long request.
	got, _ := sliceLines(t, target, "findings", "res-12-object-map")
	if !got[35] {
		t.Error("heading `## res-12` did not match the fully-spelled request")
	}
	// Long heading, short request.
	got, _ = sliceLines(t, target, "findings", "res-03")
	if !got[13] {
		t.Error("heading `## res-03-operating-point` did not match the abbreviated request")
	}
}

// TestDocsSliceMatchesEveryIdInAMultiIdHeading: sections titled `### fix-46 + fix-47 + fix-48` were missed for every id but the first when only the heading's first token was read.
func TestDocsSliceMatchesEveryIdInAMultiIdHeading(t *testing.T) {
	target := scaffoldSliceFixture(t)
	for _, id := range []string{"fix-46", "fix-47", "fix-48"} {
		got, _ := sliceLines(t, target, "findings", id)
		if !got[31] || !got[33] {
			t.Errorf("%s did not retrieve the section whose heading names it alongside others", id)
		}
	}
}

// TestDocsSliceCoversEveryLine is the safety property, and the one that makes narrowing the read defensible at all: for the ids the file's own headings name, the union of the slices must be the whole file.
// Anything uncovered is content no cycle can ever reach.
func TestDocsSliceCoversEveryLine(t *testing.T) {
	target := scaffoldSliceFixture(t)
	union := map[int]bool{}
	for _, id := range []string{"res-03", "res-08", "res-12", "fix-46", "fix-47", "fix-48"} {
		got, _ := sliceLines(t, target, "findings", id)
		for n := range got {
			union[n] = true
		}
	}
	var missing []int
	for n := range sliceFixture {
		if line := sliceFixture[n]; strings.TrimSpace(line) == "" {
			continue // a blank line carries nothing; only content must be reachable
		}
		if !union[n+1] {
			missing = append(missing, n+1)
		}
	}
	if len(missing) > 0 {
		t.Errorf("lines unreachable by every id named in the file: %v — that content can never be read by any cycle", missing)
	}
}

// TestDocsSliceIndexListsHeadingsWithLines: the index is what a cycle reads FIRST to decide which ids to slice, so it must carry the line numbers and nothing but headings.
func TestDocsSliceIndexListsHeadingsWithLines(t *testing.T) {
	target := scaffoldSliceFixture(t)
	_, out := sliceLines(t, target, "index", "findings")

	for _, want := range []string{"1:# Loop findings", "5:## APPARATUS", "13:## res-03-operating-point", "31:### fix-46 + fix-47 + fix-48"} {
		if !strings.Contains(out, want) {
			t.Errorf("index missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "res-03 body") {
		t.Error("index emitted body text; it must be headings only")
	}
	// The fenced traceback is not a heading and must not appear in the index either.
	if strings.Contains(out, "AssertionError") {
		t.Error("index listed a `#` line from inside a fenced block")
	}
}

// TestDocsSliceRejectsBadUsage: a cycle that mistypes the invocation must get a non-zero exit and a usage line, not an empty slice that silently reads as "this ticket has no findings".
func TestDocsSliceRejectsBadUsage(t *testing.T) {
	target := scaffoldSliceFixture(t)
	for _, args := range [][]string{{}, {"findings"}, {"index"}} {
		cmd := exec.Command("bash", append([]string{filepath.Join(target, "scripts", "docs-slice.sh")}, args...)...)
		cmd.Dir = target
		cmd.Env = append(os.Environ(), "DOCS_ROOT="+target, "DOCS=feat")
		if err := cmd.Run(); err == nil {
			t.Errorf("docs-slice.sh %v exited 0; an empty slice reads as 'no findings for this ticket'", args)
		}
	}
	// An unreadable file is an error too, not silence.
	cmd := exec.Command("bash", filepath.Join(target, "scripts", "docs-slice.sh"), "nosuchfile", "res-03")
	cmd.Dir = target
	cmd.Env = append(os.Environ(), "DOCS_ROOT="+target, "DOCS=feat")
	if err := cmd.Run(); err == nil {
		t.Error("slicing a missing file exited 0")
	}
}
