package tracking

import (
	"testing"
	"time"

	"github.com/launchdarkly/go-ai-sdk/aiserver"
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"kong-plugin-launchdarkly-ai/internal/usage"
)

func TestEmitSpan(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))

	agent := ldcontext.NewBuilder("c-1").Kind("agent").Build()
	user := ldcontext.NewBuilder("u-1").Build()
	st := Stash{
		TrackData:      aiserver.TrackData{RunID: "run-1", ConfigKey: "gateway-llm", VariationKey: "claude-haiku-cheap", Version: 2, ModelName: "claude-haiku-5-5"},
		Context:        ldcontext.NewMulti(agent, user),
		TraceParent:    "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		ConversationID: "conv-42", ConversationIDSource: "header", CaptureContent: true,
	}
	started := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	EmitSpan(st, usage.Usage{Status: 200, InputTokens: 61, OutputTokens: 86, TotalTokens: 147, Provider: "anthropic",
		ResponseModel: "claude-haiku-5-5", StartedAtMs: float64(started.UnixMilli()), RequestMs: 1500, LatencyMs: 1450,
		RequestPayload:  `{"messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"Hi"}]}`,
		ResponsePayload: `{"id":"msg_1","choices":[{"message":{"role":"assistant","content":"Hello!"},"finish_reason":"stop"}]}`})

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("want 1 span, got %d", len(spans))
	}
	s := spans[0]
	if s.Name() != "chat claude-haiku-5-5" {
		t.Errorf("name = %q", s.Name())
	}
	if s.Parent().TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" || s.Parent().SpanID().String() != "00f067aa0ba902b7" {
		t.Errorf("span did not join caller trace: parent %v", s.Parent())
	}
	if !s.StartTime().Equal(started) || s.EndTime().Sub(s.StartTime()) != 1500*time.Millisecond {
		t.Errorf("timing: %v -> %v", s.StartTime(), s.EndTime())
	}
	got := map[attribute.Key]attribute.Value{}
	for _, a := range s.Attributes() {
		got[a.Key] = a.Value
	}
	for k, want := range map[string]any{
		"launchdarkly.operation.type": "gen_ai", "launchdarkly.config.key": "gateway-llm",
		"launchdarkly.variation.key": "claude-haiku-cheap", "launchdarkly.run.id": "run-1",
		"gen_ai.operation.name": "chat", "gen_ai.provider.name": "anthropic", "gen_ai.request.model": "claude-haiku-5-5",
		"gen_ai.usage.input_tokens": int64(61), "gen_ai.usage.output_tokens": int64(86),
		"context.contextKeys.agent": "c-1", "context.contextKeys.user": "u-1",
		"gen_ai.conversation.id": "conv-42", "gen_ai.response.id": "msg_1",
		"gen_ai.system_instructions": `[{"type":"text","content":"Be brief."}]`,
		"gen_ai.input.messages":      `[{"role":"user","parts":[{"type":"text","content":"Hi"}]}]`,
		"gen_ai.output.messages":     `[{"role":"assistant","parts":[{"type":"text","content":"Hello!"}],"finish_reason":"stop"}]`,
	} {
		if v, ok := got[attribute.Key(k)]; !ok || v.AsInterface() != want {
			t.Errorf("%s = %v (present %v), want %v", k, v.AsInterface(), ok, want)
		}
	}
	for k := range got {
		if len(k) >= 5 && k[:5] == "http." {
			t.Errorf("inference span must not carry HTTP attributes (LaunchDarkly would classify it as HTTP): %s", k)
		}
	}
	if len(s.Events()) != 1 || s.Events()[0].Name != "feature_flag" {
		t.Errorf("events = %v", s.Events())
	}
	if s.Status().Code == codes.Error {
		t.Error("successful call marked as error")
	}
}

func TestEmitSpanErrorWithoutParent(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	EmitSpan(Stash{TrackData: aiserver.TrackData{ConfigKey: "k", ModelName: "m"}}, usage.Usage{Status: 529})
	s := rec.Ended()[0]
	if s.Parent().IsValid() || s.Status().Code != codes.Error {
		t.Errorf("parent=%v status=%v", s.Parent(), s.Status())
	}
}

func TestEmitSpanWithoutCaptureHasNoContent(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	EmitSpan(Stash{TrackData: aiserver.TrackData{ConfigKey: "k", ModelName: "m"}, ConversationID: "c"},
		usage.Usage{Status: 200, RequestPayload: `{"messages":[{"role":"user","content":"secret PHI"}]}`,
			ResponsePayload: `{"choices":[{"message":{"content":"x"},"finish_reason":"stop"}]}`})
	for _, a := range rec.Ended()[0].Attributes() {
		switch a.Key {
		case "gen_ai.input.messages", "gen_ai.output.messages", "gen_ai.system_instructions":
			t.Errorf("content recorded with capture off: %s", a.Key)
		}
	}
}

func TestEmitShadowSpan(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))

	agent := ldcontext.NewBuilder("c-1").Kind("agent").Build()
	start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	EmitShadowSpan(ShadowSpanInput{
		TrackData: aiserver.TrackData{
			RunID: "run-primary-1", ConfigKey: "gateway-llm", VariationKey: "claude-haiku-shadow",
			Version: 4, ModelName: "claude-haiku-5-5", ProviderName: "anthropic",
		},
		Context:              agent,
		TraceParent:          "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		ConversationID:       "conv-42",
		ConversationIDSource: "header",
		CaptureContent:       false,
		ShadowRequestID:      "shadow-1",
		PrimaryVariationKey:  "claude-sonnet-default",
		Start:                start,
		End:                  start.Add(400 * time.Millisecond),
		Usage: usage.Usage{
			Status: 200, InputTokens: 20, OutputTokens: 10, TotalTokens: 30,
			LatencyMs: 400, Provider: "anthropic", ResponseModel: "claude-haiku-5-5",
			RequestPayload:  `{"messages":[{"role":"user","content":"secret"}]}`,
			ResponsePayload: `{"id":"msg_s1","choices":[{"message":{"role":"assistant","content":"reply"},"finish_reason":"stop"}]}`,
		},
	})

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("want 1 shadow span, got %d", len(spans))
	}
	s := spans[0]
	if len(s.Events()) != 0 {
		t.Errorf("shadow root span must not emit feature_flag event, got %v", s.Events())
	}
	got := map[attribute.Key]attribute.Value{}
	for _, a := range s.Attributes() {
		got[a.Key] = a.Value
	}
	for k, want := range map[string]any{
		"launchdarkly.operation.type":               "gen_ai",
		"launchdarkly.config.key":                   "gateway-llm",
		"launchdarkly.variation.key":                "claude-haiku-shadow",
		"launchdarkly.run.id":                       "run-primary-1",
		"launchdarkly.is_shadow":                    true,
		"launchdarkly.shadow.request.id":            "shadow-1",
		"launchdarkly.shadow.primary.variation.key": "claude-sonnet-default",
		"gen_ai.usage.input_tokens":                 int64(20),
		"gen_ai.usage.output_tokens":                int64(10),
		"gen_ai.conversation.id":                    "conv-42",
		"context.contextKeys.agent":                 "c-1",
	} {
		if v, ok := got[attribute.Key(k)]; !ok || v.AsInterface() != want {
			t.Errorf("%s = %v (present %v), want %v", k, v.AsInterface(), ok, want)
		}
	}
	for k := range got {
		if len(k) >= 5 && k[:5] == "http." {
			t.Errorf("shadow span must not carry HTTP attributes: %s", k)
		}
		if k == "gen_ai.input.messages" || k == "gen_ai.output.messages" {
			t.Errorf("shadow span must not capture content when off: %s", k)
		}
	}
}
