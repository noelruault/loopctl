package runner

// What ONE cycle pays around the `claude -p` call, for the parts loopctl owns.
// The router functions a cycle calls (SumLedger, ParseEnvelope, Classify, AppendLedger) are benchmarked in router itself, next to the code — a library's hot paths cannot be defended from a downstream gate. What stays here is routing's file reads and the whole-seam composition, because neither exists anywhere else.
//
// Fixture sizes are the largest seen in real use: ledger 588 records, built.md 107 KB, backlog.md 78 KB.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noelruault/loopctl/internal/loop"
	"github.com/noelruault/router"
)

// benchBacklog renders a backlog.md with n tickets, every ticket carrying a [dN] marker and every fourth a (needs:) dependency — the shape TopTicketDifficulty actually walks.
// The eligible ticket is LAST so the scan pays the whole file: the honest worst case for a loop that has shipped most of its backlog, which is when routing still runs every cycle.
func benchBacklog(n int) string {
	var b strings.Builder
	b.WriteString("# backlog\n\n")
	for i := range n {
		dep := ""
		if i%4 == 0 && i > 0 {
			dep = fmt.Sprintf(" (needs: `t%03d`)", i-1)
		}
		mark := "x"
		if i == n-1 {
			mark = " " // only the final ticket is unshipped
		}
		fmt.Fprintf(&b, "- [%s] `t%03d` [d%d] a ticket whose text is about as long as the ones real producers write%s\n", mark, i, i%5+1, dep)
	}
	return b.String()
}

// benchBuilt renders a built.md ledger of n shipped ids in both line shapes builtIDs accepts.
func benchBuilt(n int) string {
	var b strings.Builder
	b.WriteString("# built\n\n")
	for i := range n {
		fmt.Fprintf(&b, "- `t%03d` (abc1234) shipped: one line of what the cycle did and why it counted\n", i)
	}
	return b.String()
}

// writeLedger writes n realistic UsageRecords (~300 B/line, the measured real shape) and returns the path.
func writeLedger(tb testing.TB, n int) string {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "bench.usage.jsonl")
	var b strings.Builder
	for i := range n {
		rec := router.UsageRecord{
			TS: 1785941888 + int64(i)*1800, Cycle: i + 1, Acct: "default", Model: "claude-sonnet-5",
			CostUSD: 0.42 + float64(i%7)/10, InTok: 41000, OutTok: 9000, CacheTk: 1500000,
			Turns: 78, Secs: 1878,
			Summary: router.CapRunes(fmt.Sprintf("shipped `t%03d`: a cycle summary of the length the runner actually ledgers, capped at 120 runes", i), 120),
		}
		line, err := json.Marshal(rec)
		if err != nil {
			tb.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		tb.Fatal(err)
	}
	return path
}

// benchEnvelope builds a CLI JSON envelope whose result field is roughly size bytes.
func benchEnvelope(size int) string {
	je := map[string]any{
		"result":         strings.Repeat("shipped the ticket and recorded it. ", size/36+1),
		"total_cost_usd": 9.59, "num_turns": 78, "is_error": false,
		"session_id": "01NYK3GrSE8jx4vp7TgNSZ3c",
		"usage": map[string]int{
			"input_tokens": 41000, "output_tokens": 9000,
			"cache_read_input_tokens": 15865000, "cache_creation_input_tokens": 45000,
		},
	}
	b, err := json.Marshal(je)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// benchRunner wires a Runner with just the fields routeModel reads.
func benchRunner(tb testing.TB, tickets, built int, routes string) *Runner {
	tb.Helper()
	dir := tb.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "backlog.md"), []byte(benchBacklog(tickets)), 0o644); err != nil {
		tb.Fatal(err)
	}
	builtPath := filepath.Join(dir, "built.md")
	if err := os.WriteFile(builtPath, []byte(benchBuilt(built)), 0o644); err != nil {
		tb.Fatal(err)
	}
	rt, err := router.ParseRoutes(routes)
	if err != nil {
		tb.Fatal(err)
	}
	return &Runner{Cfg: loop.Config{Progress: dir, Built: builtPath, Routes: rt}}
}

// BenchmarkRouteModel is the pre-cycle read: backlog.md + built.md, every cycle, to pick the model.
func BenchmarkRouteModel(b *testing.B) {
	for _, c := range []struct {
		name           string
		tickets, built int
	}{
		{"tickets-12/built-12", 12, 12},
		{"tickets-94/built-588", 94, 588}, // the largest seen in real use
		{"tickets-1000/built-5000", 1000, 5000},
	} {
		b.Run(c.name, func(b *testing.B) {
			r := benchRunner(b, c.tickets, c.built, "1-2:haiku,3-4:sonnet,5:opus")
			b.ReportAllocs()
			for b.Loop() {
				r.routeModel("opus")
			}
		})
	}
}

// BenchmarkCycleSeam chains the whole per-cycle flow at the largest REAL sizes: route -> classify -> parse envelope -> budget check -> append.
// This is the number to compare a change against; router's own benchmarks say which term moved.
func BenchmarkCycleSeam(b *testing.B) {
	r := benchRunner(b, 94, 588, "1-2:haiku,3-4:sonnet,5:opus")
	ledger := writeLedger(b, 588)
	// Append to a DIFFERENT file than the one summed, or the benchmark measures a file getting longer rather than a cycle.
	appendTo := filepath.Join(b.TempDir(), "append.usage.jsonl")
	out := benchEnvelope(32 << 10)
	b.ReportAllocs()
	for b.Loop() {
		r.routeModel("opus")
		classifyOutput(out)
		ev := router.ParseEnvelope(out)
		router.SumLedger(ledger)
		router.AppendLedger(appendTo, router.UsageRecord{
			TS: 1785941888, Cycle: 1, Acct: "default", Model: "claude-sonnet-5",
			CostUSD: ev.CostUSD, InTok: ev.InTok, OutTok: ev.OutTok, CacheTk: ev.CacheTok,
			Turns: ev.Turns, Secs: 1878, Summary: router.CapRunes(ev.Result, 120),
		})
	}
}
