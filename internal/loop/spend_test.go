package loop

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/noelruault/router"
)

// TestDeriveSpend: the ledger totals across restarts, keeps the last record, and survives a torn final line (a runner killed mid-append).
func TestDeriveSpend(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "x.log")
	writeFile(t, filepath.Join(dir, "x.usage.jsonl"),
		`{"ts":1,"cycle":1,"cost_usd":1.5,"turns":10,"in_tok":100,"out_tok":900,"cache_read_tok":2000,"secs":75,"summary":"a-1"}`+"\n"+
			`{"ts":2,"cycle":2,"cost_usd":2.25,"turns":20,"in_tok":0,"out_tok":3000,"cache_read_tok":5000,"secs":600,"summary":"b-2\nsecond line"}`+"\n"+
			`{"ts":3,"cycle":3,"cost_u`+"\n")

	s := deriveSpend(log)
	if !s.Has || s.Cycles != 2 {
		t.Fatalf("Has=%v Cycles=%d, want true/2", s.Has, s.Cycles)
	}
	if s.Total != 3.75 {
		t.Errorf("Total = %v, want 3.75", s.Total)
	}
	if s.Last.Cycle != 2 {
		t.Errorf("Last.Cycle = %d, want 2", s.Last.Cycle)
	}
	// Multi-line summaries must collapse to one line: the report is one line per cycle.
	if got := metricLine(s.Last); got != "3.0k tok (cache 5.0k) · 20 turns · 10m00s · b-2" {
		t.Errorf("metricLine = %q", got)
	}
	if got := metricLine(router.UsageRecord{CostUSD: 1.5, Turns: 10, InTok: 100, OutTok: 900, CacheTk: 2000, Secs: 75, Summary: "a-1"}); got != "1.0k tok (cache 2.0k) · 10 turns · 1m15s · a-1" {
		t.Errorf("metricLine = %q", got)
	}
	// Cache reads run to tens of millions, where a flat "%dk" printed an unreadable 10405k.
	if got := tokLabel(10_405_392); got != "10.4M" {
		t.Errorf("tokLabel(10405392) = %q, want 10.4M", got)
	}
	// No ledger at all is a quiet zero, not a failure.
	if s := deriveSpend(filepath.Join(dir, "none.log")); s.Has || s.Total != 0 {
		t.Errorf("missing ledger = %+v, want zero", s)
	}
}

// TestStatusReportsProgressAndSpend: one `loopctl <loop> status` answers "how is it doing" for a stopped loop — progress, spend, last cycle — so nobody has to crawl the log or jq the ledger.
func TestStatusReportsProgressAndSpend(t *testing.T) {
	app, buf, home := newTestApp(t, stoppedProber{})
	target := filepath.Join(t.TempDir(), "repo")
	writeFile(t, filepath.Join(target, "docs", "d", "built.md"), "- t1 shipped\n- t2 shipped\n")
	writeFile(t, filepath.Join(target, "docs", "d", "backlog.md"), "- [ ] `t1` done\n- [ ] `t3` open\n")
	writeFile(t, filepath.Join(target, ".backups", "mine.log"), "2026-08-03 [Mine] cycle 7/100 — building next ticket\n")
	writeFile(t, filepath.Join(target, ".backups", "mine.usage.jsonl"),
		`{"ts":1,"cycle":6,"cost_usd":4.0,"turns":5,"out_tok":1000,"cache_read_tok":1000,"secs":61,"summary":"t1"}`+"\n"+
			`{"ts":2,"cycle":7,"cost_usd":6.0,"turns":9,"out_tok":2000,"cache_read_tok":3000,"secs":120,"summary":"t2"}`+"\n")

	seedLoop(t, home, "mine", "KIND=runner\nTARGET=\""+target+"\"\nDOCS=\"docs/d\"\n")

	c, err := app.Reg.Load("mine", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Status(c); err != nil {
		t.Fatalf("Status: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"progress: 2/3 shipped · 1 open · cycle 7 this run",
		"tokens:   3.0k fresh · 4.0k cache read · 2 cycles · 1.5k/cycle",
		"last:     2.0k tok (cache 3.0k) · 9 turns · 2m00s · t2",
		"start: loopctl mine start",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q\ngot:\n%s", want, out)
		}
	}
}
