// Package tracking reports gateway-observed LLM calls to LaunchDarkly.
//
// The go-ai-sdk records metrics automatically only for calls it makes itself.
// In the gateway, Kong's ai-proxy makes the call, so this package sends the same
// $ld:ai:* events through the SDK's exported aiserver.Track. Everything that
// depends on that choice lives here, so it can be swapped for a supported
// manual tracker if LaunchDarkly publishes one.
package tracking

import (
	"encoding/json"

	"github.com/google/uuid"
	"github.com/launchdarkly/go-ai-sdk/aiserver"
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"

	"kong-plugin-launchdarkly-ai/internal/usage"
)

// Event keys, identical to the ones go-ai-sdk sends for its own calls, so the
// AI Config monitoring tab, guarded rollouts and experiments pick them up.
const (
	EventDuration     = "$ld:ai:duration:total"
	EventSuccess      = "$ld:ai:generation:success"
	EventError        = "$ld:ai:generation:error"
	EventTokensTotal  = "$ld:ai:tokens:total"
	EventTokensInput  = "$ld:ai:tokens:input"
	EventTokensOutput = "$ld:ai:tokens:output"
)

// Sink sends one event. Production uses aiserver.Track; tests record calls.
type Sink func(event string, ctx ldcontext.Context, td aiserver.TrackData, metric float64)

// DefaultSink is aiserver.Track.
var DefaultSink Sink = aiserver.Track

// Stash is what the Access phase leaves in kong.ctx.shared for the Log phase.
type Stash struct {
	TrackData aiserver.TrackData `json:"td"`
	Context   ldcontext.Context  `json:"ctx"`
	// TraceParent is the client's W3C traceparent header, if any, so the LLM
	// span joins the caller's trace.
	TraceParent string `json:"tp,omitempty"`
	// ConversationID is gen_ai.conversation.id: from the configured request
	// header, else derived (ConversationIDSource "header" or "derived").
	ConversationID       string `json:"cid,omitempty"`
	ConversationIDSource string `json:"cids,omitempty"`
	// CaptureContent records prompts and completions on the span.
	CaptureContent bool `json:"cc,omitempty"`
}

// NewTrackData builds the event payload for one evaluated variation.
func NewTrackData(configKey string, res aiserver.InspectResult) aiserver.TrackData {
	td := aiserver.TrackData{RunID: uuid.NewString(), ConfigKey: configKey, Version: 1}
	if res.Meta != nil {
		td.VariationKey = res.Meta.VariationKey
		if res.Meta.Version > 0 {
			td.Version = res.Meta.Version
		}
		td.ModelKey = res.Meta.ModelKey
		td.ModelVersion = res.Meta.ModelVersion
	}
	if res.Config != nil {
		td.ModelName = res.Config.Model.Name
		td.ProviderName = res.Config.Provider.Name
	}
	return td
}

// Encode serializes a stash for kong.ctx.shared (strings cross the pluginserver
// boundary reliably; nested tables do not round-trip into Go types).
func Encode(s Stash) (string, error) {
	b, err := json.Marshal(s)
	return string(b), err
}

// Decode reverses Encode.
func Decode(s string) (Stash, error) {
	var st Stash
	err := json.Unmarshal([]byte(s), &st)
	return st, err
}

// Report sends outcome, duration and token events for one request.
func Report(sink Sink, st Stash, u usage.Usage) {
	td := st.TrackData
	if u.LatencyMs > 0 {
		sink(EventDuration, st.Context, td, u.LatencyMs)
	}
	if u.Status >= 400 || u.Status == 0 {
		sink(EventError, st.Context, td, 1)
		return
	}
	sink(EventSuccess, st.Context, td, 1)
	if u.TotalTokens > 0 {
		sink(EventTokensTotal, st.Context, td, u.TotalTokens)
	}
	if u.InputTokens > 0 {
		sink(EventTokensInput, st.Context, td, u.InputTokens)
	}
	if u.OutputTokens > 0 {
		sink(EventTokensOutput, st.Context, td, u.OutputTokens)
	}
}
