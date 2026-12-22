package router

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
)

// Envelope is the per-cycle result parsed from `claude -p --output-format json`.
// When OK=false the cycle output was not the JSON envelope (older CLI, a killed run, a startup error printed to stderr) and Result carries the raw output, so every downstream check (sentinel, limits, pause) works identically either way.
type Envelope struct {
	Result         string
	CostUSD        float64
	InTok          int
	OutTok         int
	CacheTok       int
	CacheCreateTok int
	ModelUsage     map[string]ModelUsage
	Turns          int
	SessionID      string
	IsError        bool
	OK             bool
}

// ModelUsage preserves the resolved model identity because aliases such as haiku can change without changing the command line.
type ModelUsage struct {
	InTok          int `json:"in_tok"`
	OutTok         int `json:"out_tok"`
	CacheTok       int `json:"cache_read_tok"`
	CacheCreateTok int `json:"cache_creation_tok"`
}

// jsonEnvelope mirrors the claude CLI's --output-format json envelope (the fields we use; unknown fields are ignored by encoding/json).
type jsonEnvelope struct {
	Type         string  `json:"type"`
	Result       string  `json:"result"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	NumTurns     int     `json:"num_turns"`
	IsError      bool    `json:"is_error"`
	SessionID    string  `json:"session_id"`
	Usage        struct {
		InputTokens         int `json:"input_tokens"`
		OutputTokens        int `json:"output_tokens"`
		CacheReadInputTok   int `json:"cache_read_input_tokens"`
		CacheCreateInputTok int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	ModelUsage map[string]struct {
		InputTokens         int `json:"inputTokens"`
		OutputTokens        int `json:"outputTokens"`
		CacheReadInputTok   int `json:"cacheReadInputTokens"`
		CacheCreateInputTok int `json:"cacheCreationInputTokens"`
	} `json:"modelUsage"`
}

// ParseEnvelope decodes the CLI's JSON envelope from out, falling back to Result=raw output when there is none.
// A wrapper or a warning may print around the envelope, braces included, so every top-level object is considered.
func ParseEnvelope(out string) Envelope {
	je, ok := findEnvelope(out)
	if !ok {
		return Envelope{Result: out}
	}
	inTok := je.Usage.InputTokens
	outTok := je.Usage.OutputTokens
	cacheTok := je.Usage.CacheReadInputTok
	cacheCreateTok := je.Usage.CacheCreateInputTok
	var modelUsage map[string]ModelUsage
	if len(je.ModelUsage) > 0 {
		modelUsage = make(map[string]ModelUsage, len(je.ModelUsage))
		inTok = 0
		outTok = 0
		cacheTok = 0
		cacheCreateTok = 0
		for model, usage := range je.ModelUsage {
			inTok += usage.InputTokens
			outTok += usage.OutputTokens
			cacheTok += usage.CacheReadInputTok
			cacheCreateTok += usage.CacheCreateInputTok
			modelUsage[model] = ModelUsage{InTok: usage.InputTokens, OutTok: usage.OutputTokens, CacheTok: usage.CacheReadInputTok, CacheCreateTok: usage.CacheCreateInputTok}
		}
	}
	return Envelope{
		Result:         je.Result,
		CostUSD:        je.TotalCostUSD,
		InTok:          inTok,
		OutTok:         outTok,
		CacheTok:       cacheTok,
		CacheCreateTok: cacheCreateTok,
		ModelUsage:     modelUsage,
		Turns:          je.NumTurns,
		SessionID:      je.SessionID,
		IsError:        je.IsError,
		OK:             true,
	}
}

// findEnvelope returns the last object marked "type":"result", else the last one with an envelope's fields: the CLI prints its envelope at the end.
func findEnvelope(out string) (jsonEnvelope, bool) {
	// An object that starts after the last envelope key cannot be the envelope; stopping there keeps long raw output full of braces cheap.
	end := -1
	for _, key := range []string{`"result"`, `"session_id"`, `"num_turns"`, `"total_cost_usd"`} {
		end = max(end, strings.LastIndex(out, key))
	}
	var found jsonEnvelope
	ok := false
	for pos := 0; pos < end; {
		brace := strings.IndexByte(out[pos:end], '{')
		if brace < 0 {
			break
		}
		pos += brace
		var je jsonEnvelope
		dec := json.NewDecoder(strings.NewReader(out[pos:]))
		err := dec.Decode(&je)
		var mistyped *json.UnmarshalTypeError
		if err != nil && !errors.As(err, &mistyped) {
			pos++
			continue
		}
		pos += int(dec.InputOffset())
		if err != nil || (je.Result == "" && je.SessionID == "" && je.NumTurns == 0 && je.TotalCostUSD == 0) {
			continue
		}
		if je.Type == "result" || found.Type != "result" {
			found, ok = je, true
		}
	}
	return found, ok
}

// UsagePath derives the per-loop usage ledger path from the logfile path:
// ".../library.log" -> ".../library.usage.jsonl". Empty log = no ledger.
func UsagePath(logPath string) string {
	if logPath == "" {
		return ""
	}
	return strings.TrimSuffix(logPath, ".log") + ".usage.jsonl"
}

// UsageRecord is one ledger line: everything needed to audit spend and the selected route for one cycle.
type UsageRecord struct {
	TS            int64                 `json:"ts"`
	Cycle         int                   `json:"cycle"`
	Acct          string                `json:"acct,omitempty"`
	Model         string                `json:"model,omitempty"`
	Effort        string                `json:"effort,omitempty"`
	SessionID     string                `json:"session_id,omitempty"`
	CostUSD       float64               `json:"cost_usd"`
	InTok         int                   `json:"in_tok"`
	OutTok        int                   `json:"out_tok"`
	CacheTk       int                   `json:"cache_read_tok"`
	CacheCreateTk int                   `json:"cache_creation_tok,omitempty"`
	ModelUsage    map[string]ModelUsage `json:"model_usage,omitempty"`
	Turns         int                   `json:"turns"`
	ModelTurns    int                   `json:"model_turns,omitempty"`
	Steps         int                   `json:"steps,omitempty"`
	Secs          int                   `json:"secs"`
	Summary       string                `json:"summary,omitempty"` // cycle's final line (the ticket id / outcome), capped
	// Outcome is empty for a cycle that finished its work, "fail" for one that did not, and "escalated" for a failure a heavier retry followed. A failed cycle still bills, so it still belongs in the ledger; the key is what lets jq tell real spend from productive spend: `jq -s 'map(select(.outcome==null)) | map(.cost_usd) | add'`.
	Outcome string `json:"outcome,omitempty"`
}

// AppendLedger is WriteLedger for a caller that treats the ledger as observability and would not fail a cycle over it.
func AppendLedger(path string, rec UsageRecord) {
	_ = WriteLedger(path, rec)
}

// WriteLedger appends rec as one JSON line and reports a record that was not written. A caller enforcing a budget must stop on that error, since the spend is lost.
func WriteLedger(path string, rec UsageRecord) error {
	if path == "" {
		return nil
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// SumLedger is LedgerTotal without the error: what could be read, or 0.
func SumLedger(path string) float64 {
	total, _ := LedgerTotal(path)
	return total
}

// LedgerTotal adds up cost_usd across the ledger, so a restarted runner keeps enforcing a lifetime budget. A ledger that does not exist yet totals 0; any other read error is returned with the total so far.
func LedgerTotal(path string) (float64, error) {
	if path == "" {
		return 0, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var total float64
	// Not a bufio.Scanner: it stops for good at the first line over its limit.
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long := bytes.Clone(line)
			line, err = r.ReadBytes('\n')
			line = append(long, line...)
		}
		var rec UsageRecord
		if json.Unmarshal(line, &rec) == nil {
			total += rec.CostUSD
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// CapRunes returns the first n runes of s, appending "…" when truncated (keeps ledger lines bounded without splitting a multibyte rune).
func CapRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// KTok renders a token count compactly for log lines: 950 -> "950", 12345 -> "12.3k".
func KTok(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	return strconv.FormatFloat(float64(n)/1000, 'f', 1, 64) + "k"
}
