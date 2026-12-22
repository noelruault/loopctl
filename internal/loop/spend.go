package loop

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/noelruault/router"
)

// Spend is the usage-ledger picture of a loop: what it has cost over its whole life (across restarts), how many cycles are ledgered, and the last cycle's record. The source is `<log>.usage.jsonl`, which the runner appends to after every cycle — so "how is this loop doing, and what has it cost" is answerable from two small files instead of a log crawl.
type Spend struct {
	Cycles int                // ledgered cycles (a forgiven cycle never reaches the ledger)
	Total  float64            // lifetime cost_usd, summed like router.SumLedger. Kept for the LOOP_BUDGET_USD guard, which is denominated in dollars; nothing displays it as a headline number any more.
	Tok    int                // lifetime fresh tokens (in+out). THE reported number: it is the one figure both providers report honestly, where cost is claude-only and $0 for a plan login.
	Cache  int                // lifetime cache-read tokens
	Last   router.UsageRecord // most recent record; only meaningful when Has
	Has    bool               // whether any record parsed
	// Recent is each ledgered cycle's duration in seconds, oldest first. The fleet view draws the tail of it as a bar so "is this cycle unusual for this loop" is answerable at a glance instead of by remembering the last number.
	Recent []int
	// Caches is each ledgered cycle's cache-read tokens. The cockpit compares the live cycle against the MEDIAN of these, because share cannot discriminate: measured over 859 ledgered cycles, 100% are >=50% cache read and the median cycle is 98.3%, so "99% of this cycle's tokens is re-read context" is true of essentially every cycle. The multiple against this loop's own habit is the part that means something.
	Caches []int
	// Rates is each ledgered cycle's fresh TOKENS per minute. The cockpit takes the MEDIAN of these to estimate what the cycle in flight has burned so far: a mean would be dragged by the one 5-hour cycle every loop eventually has.
	Rates []float64
}

// deriveSpend reads the ledger beside logPath. A missing/unreadable/empty ledger is not an error: the loop simply has no spend to report yet.
func deriveSpend(logPath string) Spend {
	path := router.UsagePath(logPath)
	if path == "" {
		return Spend{}
	}
	f, err := os.Open(path)
	if err != nil {
		return Spend{}
	}
	defer f.Close()

	var s Spend
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024) // a capped summary still pushes a record past bufio's 64k default line limit
	for sc.Scan() {
		var rec router.UsageRecord
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue // a torn last line (killed mid-append) must not hide the rest
		}
		s.Cycles++
		s.Total += rec.CostUSD
		s.Tok += rec.InTok + rec.OutTok
		s.Cache += rec.CacheTk
		s.Recent = append(s.Recent, rec.Secs)
		if rec.CacheTk > 0 {
			s.Caches = append(s.Caches, rec.CacheTk)
		}
		if rec.Secs > 0 {
			s.Rates = append(s.Rates, float64(rec.InTok+rec.OutTok)/(float64(rec.Secs)/60))
		}
		s.Last, s.Has = rec, true
	}
	return s
}

// metricLine renders one ledger record: "Yk tok (cache Zk) · N turns · MmSSs · <ticket>".
// Tokens lead instead of dollars because dollars are claude-only — a codex loop on a plan login ledgers $0 for real work, so a cost-first line reports nothing about half the fleet.
func metricLine(r router.UsageRecord) string {
	return fmt.Sprintf("%s tok (cache %s) · %d turns · %s · %s",
		tokLabel(r.InTok+r.OutTok), tokLabel(r.CacheTk), r.Turns, durLabel(r.Secs), firstLine(r.Summary, 64))
}

// tokLabel renders a token count at a glance: 950, 266.3k, 10.4M. Cache reads run to tens of millions, where the ledger's old "%dk" turned 10,405,392 into an unreadable "10405k".
func tokLabel(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 1_000_000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
}

// durLabel formats a cycle duration as MmSSs (minutes keep growing past an hour rather than adding an h field — cycles are measured in minutes).
func durLabel(secs int) string {
	return fmt.Sprintf("%dm%02ds", secs/60, secs%60)
}

// firstLine returns the first line of s, truncated to n runes — a cycle summary is free-form agent text and must not smear the report over several lines.
func firstLine(s string, n int) string {
	s, _, _ = strings.Cut(s, "\n")
	return truncateRunes(strings.TrimSpace(s), n)
}

// countLabel renders backlog progress as "28/33" when a backlog is present, else just the ship count.
func countLabel(p Progress) string {
	if p.Tot > 0 {
		return fmt.Sprintf("%d/%d", p.Shipped, p.Tot)
	}
	return fmt.Sprintf("%d shipped", p.Shipped)
}
