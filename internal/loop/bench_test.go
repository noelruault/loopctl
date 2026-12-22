package loop

// Benchmarks for the reporting half of the flow: what `loopctl`, `loopctl <name> status` and `loopctl <name> watch` pay to answer "how is this loop doing".
// These reads are the reason the tool exists (the docs' rule is to ask loopctl instead of crawling logs), so their cost is the price of the cheap answer — and two of the three grow for the life of a loop.
//
// Fixture sizes are taken from real use:
// biggest ledger 588 records / 172 KB, biggest built.md 107 KB / backlog.md 78 KB, biggest cycle transcript 26.5 MB with ~9.8 KB per row (5.7 MB / 605 rows on a typical one).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noelruault/router"
)

// benchLedger writes n realistic ledger records and returns the LOG path deriveSpend expects (it derives the .usage.jsonl path itself, which is part of what is being measured).
func benchLedger(tb testing.TB, n int) string {
	tb.Helper()
	logPath := filepath.Join(tb.TempDir(), "bench.log")
	var b strings.Builder
	for i := range n {
		rec := router.UsageRecord{
			TS: 1785941888 + int64(i)*1800, Cycle: i + 1, Acct: "default", Model: "claude-sonnet-5",
			CostUSD: 0.42 + float64(i%7)/10, InTok: 41000, OutTok: 9000, CacheTk: 1500000,
			Turns: 78, Secs: 1878,
			Summary: router.CapRunes(fmt.Sprintf("shipped `t%03d`: a cycle summary of the length the runner actually ledgers, capped at 120 runes before it reaches this file", i), 120),
		}
		line, err := json.Marshal(rec)
		if err != nil {
			tb.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(router.UsagePath(logPath), []byte(b.String()), 0o644); err != nil {
		tb.Fatal(err)
	}
	return logPath
}

// BenchmarkDeriveSpend is the per-loop ledger read behind every report. The fleet board runs it once per loop, so its cost is multiplied by the number of loops on the board.
func BenchmarkDeriveSpend(b *testing.B) {
	for _, n := range []int{100, 588, 10000} {
		logPath := benchLedger(b, n)
		info, err := os.Stat(router.UsagePath(logPath))
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("records-%d", n), func(b *testing.B) {
			b.SetBytes(info.Size())
			b.ReportAllocs()
			for b.Loop() {
				deriveSpend(logPath)
			}
		})
	}
}

// BenchmarkDeriveProgress is the backlog.md + built.md scan behind the "43/43" counter.
func BenchmarkDeriveProgress(b *testing.B) {
	for _, c := range []struct {
		name             string
		tickets, shipped int
	}{
		{"tickets-94/built-588", 94, 588},
		{"tickets-1000/built-5000", 1000, 5000},
	} {
		b.Run(c.name, func(b *testing.B) {
			dir := b.TempDir()
			var bl, bt strings.Builder
			for i := range c.tickets {
				fmt.Fprintf(&bl, "- [ ] `t%03d` [d%d] a ticket whose text is about as long as the ones real producers write\n", i, i%5+1)
			}
			for i := range c.shipped {
				fmt.Fprintf(&bt, "- `t%03d` (abc1234) shipped: one line of what the cycle did and why it counted\n", i)
			}
			backlog := filepath.Join(dir, "backlog.md")
			built := filepath.Join(dir, "built.md")
			if err := os.WriteFile(backlog, []byte(bl.String()), 0o644); err != nil {
				b.Fatal(err)
			}
			if err := os.WriteFile(built, []byte(bt.String()), 0o644); err != nil {
				b.Fatal(err)
			}
			cfg := Config{Progress: dir, Built: built}
			b.ReportAllocs()
			for b.Loop() {
				deriveProgress(cfg)
			}
		})
	}
}

// benchTranscript builds a claude transcript of rows rows in the shape parseTranscript reads, at the ~9.8 KB per row measured on a real one (a tool result's content is what makes rows big).
func benchTranscript(rows int) []byte {
	blob := strings.Repeat("a line of tool output that the cycle read and now re-pays on every later turn\n", 120)
	ts := time.Date(2026, 8, 5, 22, 0, 0, 0, time.UTC)
	var b bytes.Buffer
	for i := range rows {
		at := ts.Add(time.Duration(i) * 20 * time.Second).Format(time.RFC3339Nano)
		// One assistant row carrying usage + a tool_use, then the matching tool_result row.
		fmt.Fprintf(&b, `{"type":"assistant","timestamp":%q,"message":{"model":"claude-sonnet-5","usage":{"input_tokens":12,"output_tokens":340,"cache_read_input_tokens":%d,"cache_creation_input_tokens":0},"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/home/dev/go/src/github.com/noelruault/loopctl/internal/runner/runner.go"}}]}}`+"\n",
			at, 45000+i*900)
		fmt.Fprintf(&b, `{"type":"user","timestamp":%q,"message":{"content":[{"type":"tool_result","is_error":false,"input":%q}]}}`+"\n", at, blob)
	}
	return b.Bytes()
}

// BenchmarkParseTranscript is the cockpit read: `loopctl <name> watch` re-parses the whole cycle transcript on every redraw (once a second), and the end-of-cycle observation pass parses it again.
// The code's own note sizes a transcript at "a few hundred KB"; the largest seen is 26.5 MB, so the sweep runs to that.
func BenchmarkParseTranscript(b *testing.B) {
	for _, rows := range []int{60, 605, 2700} {
		data := benchTranscript(rows)
		b.Run(fmt.Sprintf("rows-%d/%dMB", rows, len(data)>>20), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				parseTranscript(bytes.NewReader(data), "/home/dev/go/src/github.com/noelruault/loopctl")
			}
		})
	}
}
