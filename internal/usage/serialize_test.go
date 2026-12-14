package usage

import "testing"

// Shape of kong.log.serialize() with ai-proxy analytics (trimmed).
const proxyLog = `{
  "response": {"status": 200}, "started_at": 1797264000000,
  "latencies": {"proxy": 812, "kong": 4, "request": 820},
  "ai": {
    "proxy": {
      "usage": {"prompt_tokens": 120, "completion_tokens": 30, "total_tokens": 150, "cost": 0},
      "meta": {"request_model": "gpt-5.4", "response_model": "gpt-5.4-2026-03-17",
               "provider_name": "azure", "llm_latency": 790, "plugin_id": "x"}
    }
  }
}`

func TestParseProxy(t *testing.T) {
	u, err := Parse(proxyLog)
	if err != nil {
		t.Fatal(err)
	}
	want := Usage{Status: 200, InputTokens: 120, OutputTokens: 30, TotalTokens: 150, LatencyMs: 790,
		Provider: "azure", ResponseModel: "gpt-5.4-2026-03-17", RequestModel: "gpt-5.4", FoundAI: true, StartedAtMs: 1797264000000, RequestMs: 820}
	if u != want {
		t.Errorf("got %+v\nwant %+v", u, want)
	}
}

func TestParsePicksBlockWithTokensAndComputesTotal(t *testing.T) {
	// Another AI plugin's block without usage must not win; missing total is summed.
	u, err := Parse(`{"response":{"status":200},"latencies":{"proxy":50},
	  "ai":{"ai-prompt-guard":{"meta":{"plugin_id":"g"}},
	        "ai-proxy-advanced":{"usage":{"prompt_tokens":"7","completion_tokens":3},"meta":{"provider_name":"bedrock"}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if u.InputTokens != 7 || u.OutputTokens != 3 || u.TotalTokens != 10 || u.Provider != "bedrock" || u.LatencyMs != 50 {
		t.Errorf("got %+v", u)
	}
}

func TestParseNoAI(t *testing.T) {
	u, err := Parse(`{"response":{"status":502},"latencies":{"proxy":10}}`)
	if err != nil {
		t.Fatal(err)
	}
	if u.FoundAI || u.Status != 502 || u.LatencyMs != 10 {
		t.Errorf("got %+v", u)
	}
}
