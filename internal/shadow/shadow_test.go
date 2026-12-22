package shadow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/launchdarkly/go-ai-sdk/aiserver"
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldreason"
)

func TestSelectTasksFallthroughAndRuleMatch(t *testing.T) {
	future := float64(time.Now().Add(time.Hour).UnixMilli())
	past := float64(time.Now().Add(-time.Hour).UnixMilli())

	shadowCfg := map[string]any{
		"shadows": map[string]any{
			"fallthrough": []any{
				map[string]any{
					"id": "shadow-active", "variationKey": "candidate",
					"samplingRate": 1.0, "endsAt": future,
					"ownerKind": "member", "ownerId": "m-1",
				},
				map[string]any{
					"id": "shadow-expired", "variationKey": "candidate",
					"samplingRate": 1.0, "endsAt": past,
					"ownerKind": "member", "ownerId": "m-1",
				},
				map[string]any{
					"id": "shadow-zero-rate", "variationKey": "candidate",
					"samplingRate": 0.0, "endsAt": future,
				},
				map[string]any{
					"id": "shadow-disabled-var", "variationKey": "disabled-cand",
					"samplingRate": 1.0, "endsAt": future,
				},
			},
			"rule-42": []any{
				map[string]any{
					"id": "shadow-rule", "variationKey": "candidate",
					"samplingRate": 1.0, "endsAt": future,
					"ownerKind": "team", "ownerId": "t-9",
				},
			},
		},
		"variations": map[string]any{
			"candidate": map[string]any{
				"_ldMeta":  map[string]any{"enabled": true, "variationKey": "candidate", "version": float64(7), "mode": "completion"},
				"model":    map[string]any{"name": "claude-haiku-5-5", "parameters": map[string]any{"maxTokens": float64(256)}},
				"provider": map[string]any{"name": "anthropic"},
				"messages": []any{map[string]any{"role": "system", "content": "Be brief for {{team}}."}},
				"tools": map[string]any{
					"lookup": map[string]any{"name": "lookup", "type": "function", "parameters": map[string]any{}},
				},
			},
			"disabled-cand": map[string]any{
				"_ldMeta":  map[string]any{"enabled": false, "variationKey": "disabled-cand", "version": float64(1)},
				"model":    map[string]any{"name": "x"},
				"provider": map[string]any{"name": "anthropic"},
				"messages": []any{map[string]any{"role": "system", "content": "x"}},
			},
		},
	}

	userCtx := ldcontext.NewBuilder("u-1").Build()
	body := []byte(`{"model":"any","messages":[{"role":"user","content":"first"},{"role":"assistant","content":"hi"},{"role":"user","content":"second"}]}`)

	in := SelectInput{
		ConfigKey:      "gateway-llm",
		PrimaryRunID:   "run-primary-1",
		PrimaryVarKey:  "primary-v1",
		UserContext:    userCtx,
		OriginalBody:   body,
		Variables:      map[string]any{"team": "PRM"},
		ConversationID: "conv-1",
		Timeout:        15 * time.Second,
	}

	// Fallthrough picks only the active, enabled, sampled shadow.
	tasks := SelectTasks(EvalResult{Reason: ldreason.NewEvalReasonFallthrough(), ShadowConfig: shadowCfg}, in)
	if len(tasks) != 1 {
		t.Fatalf("fallthrough tasks = %d, want 1", len(tasks))
	}
	task := tasks[0]
	if task.ShadowRequestID != "shadow-active" || task.Meta.VariationKey != "candidate" || task.Meta.Version != 7 {
		t.Errorf("unexpected task identity: %+v", task)
	}
	if len(task.Config.Tools) != 0 || task.Config.Raw["tools"] != nil {
		t.Errorf("shadow variation must strip tools, got %+v", task.Config.Tools)
	}
	if task.UserInput != "second" || len(task.History) != 2 {
		t.Errorf("conversation extraction: input=%q history=%+v", task.UserInput, task.History)
	}
	if task.TrackData["runId"] != "run-primary-1" || task.TrackData["isShadow"] != true ||
		task.TrackData["primaryVariationKey"] != "primary-v1" || task.TrackData["shadowRequestId"] != "shadow-active" ||
		task.TrackData["ownerKind"] != "member" || task.TrackData["ownerId"] != "m-1" {
		t.Errorf("unexpected shadow trackData: %+v", task.TrackData)
	}
	if task.SpanAttributes["launchdarkly.is_shadow"] != true ||
		task.SpanAttributes["launchdarkly.shadow.request.id"] != "shadow-active" ||
		task.SpanAttributes["launchdarkly.shadow.primary.variation.key"] != "primary-v1" {
		t.Errorf("unexpected shadow spanAttributes: %+v", task.SpanAttributes)
	}

	// RuleMatch picks the matching rule ID slot.
	ruleTasks := SelectTasks(EvalResult{Reason: ldreason.NewEvalReasonRuleMatch(0, "rule-42"), ShadowConfig: shadowCfg}, in)
	if len(ruleTasks) != 1 || ruleTasks[0].ShadowRequestID != "shadow-rule" || ruleTasks[0].TrackData["ownerKind"] != "team" {
		t.Fatalf("rule match tasks = %+v", ruleTasks)
	}

	// TargetMatch / Off run no shadows.
	if got := SelectTasks(EvalResult{Reason: ldreason.NewEvalReasonTargetMatch(), ShadowConfig: shadowCfg}, in); len(got) != 0 {
		t.Errorf("target match should run no shadows, got %d", len(got))
	}
}

func TestInShadowSampleStickyAndBounded(t *testing.T) {
	c := ldcontext.NewBuilder("user-sticky-42").Build()
	first := inShadowSample("shadow-1", c, 0.5)
	for i := 0; i < 10; i++ {
		if inShadowSample("shadow-1", c, 0.5) != first {
			t.Fatal("sampling must be deterministic for the same shadowID and context")
		}
	}
	if !inShadowSample("shadow-1", c, 1.0) {
		t.Error("samplingRate 1.0 must always sample")
	}
	if inShadowSample("shadow-1", c, 0.0) {
		t.Error("samplingRate 0.0 must never sample")
	}
	if inShadowSample("shadow-1", ldcontext.Context{}, 1.0) {
		t.Error("undefined context must never sample")
	}
}

func TestSanitizeBody(t *testing.T) {
	in := []byte(`{"model":"gpt","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true},"tools":[{"type":"function"}],"tool_choice":"auto","seed":9007199254740993}`)
	out, err := SanitizeBody(in)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if m["stream"] != false {
		t.Errorf("stream = %v, want false", m["stream"])
	}
	for _, forbidden := range []string{"tools", "tool_choice", "functions", "function_call", "stream_options"} {
		if _, exists := m[forbidden]; exists {
			t.Errorf("forbidden key %q still present", forbidden)
		}
	}
}

func TestTargetURL(t *testing.T) {
	cases := []struct {
		name     string
		envURL   string
		scheme   string
		host     string
		port     int
		path     string
		wantURL  string
		wantHost string
	}{
		{"default http loopback", "", "http", "ai.internal", 8080, "/llm?v=1", "http://127.0.0.1:8080/llm?v=1", "ai.internal"},
		{"https falls back to 8000", "", "https", "ai.example.com", 8443, "/llm", "http://127.0.0.1:8000/llm", "ai.example.com"},
		{"env base url loopback", "http://127.0.0.1:9000", "https", "ai.example.com", 8443, "/llm", "http://127.0.0.1:9000/llm", "ai.example.com"},
		{"env route path loopback", "http://127.0.0.1:8000/llm-shadow", "http", "ai.example.com", 8000, "/llm", "http://127.0.0.1:8000/llm-shadow", "ai.example.com"},
		{"env provider placeholder", "http://127.0.0.1:8000/_shadow/{provider}", "http", "ai.example.com", 8000, "/llm", "http://127.0.0.1:8000/_shadow/{provider}", "ai.example.com"},
		{"env external route", "https://shadow.internal/v1/chat", "http", "ai.example.com", 8000, "/llm", "https://shadow.internal/v1/chat", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LD_SHADOW_UPSTREAM_URL", tc.envURL)
			gotURL, gotHost := TargetURL(tc.scheme, tc.host, tc.port, tc.path)
			if gotURL != tc.wantURL || gotHost != tc.wantHost {
				t.Errorf("TargetURL() = (%q, %q), want (%q, %q)", gotURL, gotHost, tc.wantURL, tc.wantHost)
			}
		})
	}
	if got := resolveProviderURL("http://127.0.0.1:8000/_shadow/{provider}", "OpenAI"); got != "http://127.0.0.1:8000/_shadow/openai" {
		t.Errorf("resolveProviderURL() = %q", got)
	}
}

func TestLoopbackToken(t *testing.T) {
	if !IsLoopbackToken(Token()) {
		t.Fatal("process token must validate")
	}
	if IsLoopbackToken("") || IsLoopbackToken("spoofed") {
		t.Fatal("invalid token must not validate")
	}
}

func TestStorePutTakeAndCapacity(t *testing.T) {
	s := NewStore()
	s.maxEntries = 2
	s.ttl = 5 * time.Millisecond

	task := []aiserver.ShadowTask{{ConfigKey: "k", ShadowRequestID: "s1"}}
	if !s.Put("r1", Job{PrimaryRunID: "r1", Tasks: task}) {
		t.Fatal("first Put failed")
	}
	if !s.Put("r2", Job{PrimaryRunID: "r2", Tasks: task}) {
		t.Fatal("second Put failed")
	}
	if s.Put("r3", Job{PrimaryRunID: "r3", Tasks: task}) {
		t.Fatal("third Put should fail when store is full and not expired")
	}
	got, ok := s.Take("r1")
	if !ok || got.PrimaryRunID != "r1" {
		t.Fatalf("Take(r1) = %+v, %v", got, ok)
	}
	if _, ok := s.Take("r1"); ok {
		t.Fatal("second Take(r1) must return false")
	}

	// Wait for r2 to expire, then ensure capacity frees up on next Put.
	time.Sleep(10 * time.Millisecond)
	if !s.Put("r3", Job{PrimaryRunID: "r3", Tasks: task}) {
		t.Fatal("Put(r3) should succeed after Take(r1)")
	}
	if !s.Put("r4", Job{PrimaryRunID: "r4", Tasks: task}) {
		t.Fatal("Put(r4) should sweep expired r2 and succeed")
	}
}
