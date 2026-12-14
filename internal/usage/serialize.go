// Package usage extracts LLM usage from Kong's serialized log entry
// (kong.log.serialize()), which ai-proxy / ai-proxy-advanced populate with an
// "ai" analytics block. Reading it in the Log phase means the plugin never has
// to buffer the response, so SSE streaming keeps working.
package usage

import (
	"encoding/json"
	"strconv"
)

// Usage is what the plugin reports to LaunchDarkly.
type Usage struct {
	Status        int
	InputTokens   float64
	OutputTokens  float64
	TotalTokens   float64
	LatencyMs     float64 // LLM latency if Kong reported it, else upstream latency
	Provider      string
	ResponseModel string
	FoundAI       bool // an ai analytics block was present
}

type logEntry struct {
	Response struct {
		Status int `json:"status"`
	} `json:"response"`
	Latencies struct {
		Proxy float64 `json:"proxy"`
	} `json:"latencies"`
	AI map[string]json.RawMessage `json:"ai"`
}

type aiBlock struct {
	Usage map[string]any `json:"usage"`
	Meta  map[string]any `json:"meta"`
}

// Parse reads a kong.log.serialize() JSON document.
//
// The "ai" object is keyed by plugin (e.g. "proxy" for ai-proxy; other AI
// plugins add their own keys). Rather than hard-code one key, every child with
// a usage or meta object is considered and the one with tokens wins.
func Parse(serialized string) (Usage, error) {
	var e logEntry
	if err := json.Unmarshal([]byte(serialized), &e); err != nil {
		return Usage{}, err
	}
	u := Usage{Status: e.Response.Status, LatencyMs: e.Latencies.Proxy}

	var best *aiBlock
	bestTokens := -1.0
	for _, raw := range e.AI {
		var b aiBlock
		if json.Unmarshal(raw, &b) != nil || (b.Usage == nil && b.Meta == nil) {
			continue
		}
		t := num(b.Usage["total_tokens"]) + num(b.Usage["prompt_tokens"]) + num(b.Usage["completion_tokens"])
		if t > bestTokens {
			bb := b
			best, bestTokens = &bb, t
		}
	}
	if best == nil {
		return u, nil
	}
	u.FoundAI = true
	u.InputTokens = num(best.Usage["prompt_tokens"])
	u.OutputTokens = num(best.Usage["completion_tokens"])
	u.TotalTokens = num(best.Usage["total_tokens"])
	if u.TotalTokens == 0 {
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if l := num(best.Meta["llm_latency"]); l > 0 {
		u.LatencyMs = l
	}
	u.Provider, _ = best.Meta["provider_name"].(string)
	u.ResponseModel, _ = best.Meta["response_model"].(string)
	return u, nil
}

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	}
	return 0
}
