package tracking

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/launchdarkly/go-ai-sdk/aiserver"
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"kong-plugin-launchdarkly-ai/internal/usage"
)

// TracerName identifies this plugin's spans.
const TracerName = "github.com/launchdarkly/kong-plugin-launchdarkly-ai"

// SpanSink records one LLM span. Production uses EmitSpan; tests swap it.
type SpanSink func(st Stash, u usage.Usage)

// DefaultSpanSink is EmitSpan.
var DefaultSpanSink SpanSink = EmitSpan

// EmitSpan records the gateway's LLM call as an OpenTelemetry span on the
// global tracer provider, which aiserver.InitClient points at LaunchDarkly
// observability (resource launchdarkly.project_id = the SDK key).
//
// The go-ai-sdk only creates spans around model calls it makes itself. Kong's
// ai-proxy makes this one, so the plugin writes the span with the same
// attributes the SDK uses (go-ai-sdk aiserver/telemetry.go setLDSpanAttributes
// and handlerkit.go StartChat): the gen_ai.* semantic conventions, the
// launchdarkly.* config association that the AI Config trace view filters on,
// and a feature_flag event. Prompt and completion content is never recorded.
//
// The span is timed from Kong's own clock (started_at + latencies.request) and
// is a child of the caller's trace when the request carried a traceparent.
func EmitSpan(st Stash, u usage.Usage) {
	end := time.Now()
	start := end
	if u.StartedAtMs > 0 {
		start = time.UnixMilli(int64(u.StartedAtMs))
		if u.RequestMs > 0 {
			end = start.Add(time.Duration(u.RequestMs * float64(time.Millisecond)))
		}
	}
	emitSpan(st, u, start, end, nil)
}

// ShadowSpanInput carries everything needed to record an OpenTelemetry span
// for a background shadow LLM call.
type ShadowSpanInput struct {
	TrackData            aiserver.TrackData
	Context              ldcontext.Context
	TraceParent          string
	ConversationID       string
	ConversationIDSource string
	CaptureContent       bool
	ShadowRequestID      string
	PrimaryVariationKey  string
	Start                time.Time
	End                  time.Time
	Usage                usage.Usage
	Err                  error
	Cancelled            bool
}

// EmitShadowSpan records a shadow variation's LLM call as an OpenTelemetry
// span matching go-ai-sdk's shadow conventions: launchdarkly.is_shadow=true,
// launchdarkly.shadow.request.id, launchdarkly.shadow.primary.variation.key,
// shared launchdarkly.run.id, and no feature_flag event.
func EmitShadowSpan(in ShadowSpanInput) {
	start, end := in.Start, in.End
	if start.IsZero() {
		start = time.Now()
	}
	if end.IsZero() {
		end = time.Now()
	}
	st := Stash{
		TrackData:            in.TrackData,
		Context:              in.Context,
		TraceParent:          in.TraceParent,
		ConversationID:       in.ConversationID,
		ConversationIDSource: in.ConversationIDSource,
		CaptureContent:       in.CaptureContent,
	}
	emitSpan(st, in.Usage, start, end, &in)
}

func emitSpan(st Stash, u usage.Usage, start, end time.Time, shadow *ShadowSpanInput) {
	td := st.TrackData
	model := firstNonEmpty(td.ModelName, u.RequestModel)
	provider := providerName(firstNonEmpty(u.Provider, td.ProviderName))

	ctx := context.Background()
	if st.TraceParent != "" {
		ctx = propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(http.Header{"Traceparent": {st.TraceParent}}))
	}

	_, span := otel.Tracer(TracerName).Start(ctx, "chat "+model,
		trace.WithSpanKind(trace.SpanKindClient), trace.WithTimestamp(start))

	attrs := []attribute.KeyValue{
		// gen_ai semantic conventions
		attribute.String("gen_ai.operation.name", "chat"),
		attribute.String("gen_ai.system", provider),
		attribute.String("gen_ai.provider.name", provider),
		attribute.String("gen_ai.request.model", model),
		attribute.String("gen_ai.response.model", firstNonEmpty(u.ResponseModel, model)),
		attribute.Int64("gen_ai.usage.input_tokens", int64(u.InputTokens)),
		attribute.Int64("gen_ai.usage.output_tokens", int64(u.OutputTokens)),
		attribute.Int64("gen_ai.usage.total_tokens", int64(u.TotalTokens)),
		// LaunchDarkly AI Config association (what the AI Config trace view reads)
		attribute.String("launchdarkly.operation.type", "gen_ai"),
		attribute.String("launchdarkly.config.key", td.ConfigKey),
		attribute.String("launchdarkly.variation.key", td.VariationKey),
		attribute.String("launchdarkly.run.id", td.RunID),
		attribute.Int("launchdarkly.config.version", td.Version),
		// gateway details. Deliberately no http.* attributes: LaunchDarkly
		// classifies a span carrying them as HTTP, which drops it out of the
		// LLM dashboard and LLM span filter.
		attribute.Int("kong.upstream.status", u.Status),
		attribute.Float64("kong.llm.latency_ms", u.LatencyMs),
	}
	if shadow != nil {
		attrs = append(attrs,
			attribute.Bool("launchdarkly.is_shadow", true),
			attribute.String("launchdarkly.shadow.request.id", shadow.ShadowRequestID),
			attribute.String("launchdarkly.shadow.primary.variation.key", shadow.PrimaryVariationKey),
		)
	}
	if u.TimeToFirstTokenMs > 0 {
		attrs = append(attrs, attribute.Float64("kong.llm.time_to_first_token_ms", u.TimeToFirstTokenMs))
	}
	// Conversation grouping: LaunchDarkly groups spans into conversations on
	// gen_ai.conversation.id alone.
	if st.ConversationID != "" {
		attrs = append(attrs,
			attribute.String("gen_ai.conversation.id", st.ConversationID),
			attribute.String("kong.conversation.id_source", st.ConversationIDSource))
	}
	attrs = append(attrs, contentAttributes(st, u)...)

	var eventAttrs []attribute.KeyValue
	if shadow == nil {
		eventAttrs = []attribute.KeyValue{
			attribute.String("feature_flag.key", td.ConfigKey),
			attribute.String("feature_flag.provider.name", "LaunchDarkly"),
			attribute.String("feature_flag.result.variant", td.VariationKey),
			attribute.String("feature_flag.result.value", strconv.Quote(td.VariationKey)),
		}
	}
	if st.Context.IsDefined() {
		perKind := map[string]string{}
		for _, c := range st.Context.GetAllIndividualContexts(nil) {
			perKind[string(c.Kind())] = c.Key()
			attrs = append(attrs, attribute.String("context.contextKeys."+string(c.Kind()), c.Key()))
		}
		if shadow == nil {
			keys, _ := json.Marshal(perKind) // map keys marshal sorted, matching the SDK
			eventAttrs = append(eventAttrs,
				attribute.String("feature_flag.context.id", st.Context.FullyQualifiedKey()),
				attribute.String("feature_flag.contextKeys", string(keys)))
		}
	}
	span.SetAttributes(attrs...)
	if shadow == nil {
		span.AddEvent("feature_flag", trace.WithAttributes(eventAttrs...), trace.WithTimestamp(start))
	}
	switch {
	case shadow != nil && shadow.Cancelled:
		span.SetAttributes(
			attribute.String("error.type", "cancelled"),
			attribute.Bool("launchdarkly.run.cancelled", true),
		)
		msg := "cancelled"
		if shadow.Err != nil {
			span.RecordError(shadow.Err)
			msg = shadow.Err.Error()
		}
		span.SetStatus(codes.Error, msg)
	case shadow != nil && shadow.Err != nil:
		errType := "error"
		if u.Status >= 400 {
			errType = strconv.Itoa(u.Status)
		}
		span.SetAttributes(attribute.String("error.type", errType))
		span.RecordError(shadow.Err)
		span.SetStatus(codes.Error, shadow.Err.Error())
	case u.Status >= 400 || u.Status == 0:
		span.SetAttributes(attribute.String("error.type", strconv.Itoa(u.Status)))
		span.SetStatus(codes.Error, "upstream status "+strconv.Itoa(u.Status))
	}
	span.End(trace.WithTimestamp(end))
}

// contentAttributes returns the response id and finish reasons, plus the
// transcript (gen_ai.system_instructions, gen_ai.input.messages,
// gen_ai.output.messages) when content capture is on.
func contentAttributes(st Stash, u usage.Usage) []attribute.KeyValue {
	if u.RequestPayload == "" && u.ResponsePayload == "" {
		return nil
	}
	c := ParseContent(u.RequestPayload, u.ResponsePayload)
	var attrs []attribute.KeyValue
	if c.ResponseID != "" {
		attrs = append(attrs, attribute.String("gen_ai.response.id", c.ResponseID))
	}
	if len(c.FinishReasons) > 0 {
		attrs = append(attrs, attribute.StringSlice("gen_ai.response.finish_reasons", c.FinishReasons))
	}
	if !st.CaptureContent {
		return attrs
	}
	add := func(key string, v any) {
		if b, err := json.Marshal(v); err == nil {
			attrs = append(attrs, attribute.String(key, string(b)))
		}
	}
	if len(c.SystemInstructions) > 0 {
		add("gen_ai.system_instructions", c.SystemInstructions)
	}
	if len(c.Input) > 0 {
		add("gen_ai.input.messages", c.Input)
	}
	if len(c.Output) > 0 {
		add("gen_ai.output.messages", c.Output)
	}
	return attrs
}

// providerName matches the SDK's gen_ai.provider.name spelling.
func providerName(p string) string {
	if p = strings.ToLower(p); p == "bedrock" {
		return "aws.bedrock"
	}
	return p
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
