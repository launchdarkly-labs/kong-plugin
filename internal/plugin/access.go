package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/launchdarkly/go-ai-sdk/aiserver"

	"kong-plugin-launchdarkly-ai/internal/ldctx"
	"kong-plugin-launchdarkly-ai/internal/rewrite"
	"kong-plugin-launchdarkly-ai/internal/tracking"
)

// Evaluation is in memory once the client is ready; the timeout only guards
// against an unexpected stall inside the SDK.
const inspectTimeout = 250 * time.Millisecond

func (c *Config) access(k kongAPI, d deps) {
	body, err := k.RawBody()
	if err != nil {
		// Usually a body larger than client_body_buffer_size.
		c.fail(k, "could not read request body", err)
		return
	}
	if c.AIConfigKey == "" {
		c.fail(k, "ai_config_key is not configured", nil)
		return
	}
	if !rewrite.IsChatRequest(body) {
		return // not an llm/v1/chat request; nothing to do
	}
	if !d.ready() {
		c.fail(k, "LaunchDarkly client not ready", nil)
		return
	}

	userCtx := ldctx.Build(k.Consumer(), ldctx.Options{
		AgentKind:        c.AgentContextKind,
		UserKind:         c.UserContextKind,
		UserKey:          headerIf(k, c.UserKeyHeader),
		AgentKeyFallback: headerIf(k, c.AgentKeyHeader),
		AgentAttributes:  headerValues(k, c.ContextAttributeHeaders),
	})

	ctx, cancel := context.WithTimeout(context.Background(), inspectTimeout)
	defer cancel()
	res, err := d.inspect(ctx, c.AIConfigKey, userCtx)
	switch {
	case errors.Is(err, aiserver.ErrConfigDisabled), err == nil && !res.Enabled:
		c.disabled(k)
		return
	case err != nil:
		c.fail(k, "AI Config evaluation failed", err)
		return
	case res.Config == nil:
		c.disabled(k)
		return
	}

	vars := map[string]any{}
	for name, v := range headerValues(k, c.TemplateVariableHeaders) {
		vars[name] = v
	}
	newBody, rr, err := rewrite.Apply(body, res.Config, rewrite.Options{
		MessagesMode:  c.MessagesMode,
		ParamsMode:    c.ParamsMode,
		OverrideModel: !c.PreserveClientModel,
		Variables:     vars,
	})
	if err != nil {
		c.fail(k, "could not apply AI Config to request", err)
		return
	}
	if err := k.SetUpstreamBody(newBody); err != nil {
		c.fail(k, "could not set upstream body", err)
		return
	}

	td := tracking.NewTrackData(c.AIConfigKey, res)
	if td.ModelName == "" {
		td.ModelName = rr.Model
	}
	if c.SetUpstreamHeaders {
		_ = k.SetUpstreamHeader("x-ld-ai-config", c.AIConfigKey)
		_ = k.SetUpstreamHeader("x-ld-ai-variation", td.VariationKey)
		_ = k.SetUpstreamHeader("x-ld-ai-version", strconv.Itoa(td.Version))
	}
	// ai-proxy (non-advanced) can route on this via config.model.name =
	// "$(headers.x-ld-model)". Always set so that template keeps working.
	if rr.Model != "" {
		_ = k.SetUpstreamHeader("x-ld-model", rr.Model)
	}

	cid, cidSource := k.Header(c.ConversationIDHeader), "header"
	if cid == "" {
		cid, cidSource = tracking.DeriveConversationID(userCtx.FullyQualifiedKey(), body), "derived"
	}
	stash, err := tracking.Encode(tracking.Stash{
		TrackData: td, Context: userCtx, TraceParent: k.Header("traceparent"),
		ConversationID: cid, ConversationIDSource: cidSource, CaptureContent: c.CaptureContent,
	})
	if err == nil {
		err = k.SetShared(SharedKey, stash)
	}
	if err != nil {
		k.Warn("launchdarkly-ai-config: metrics disabled for this request: ", err.Error())
	}
}

// disabled applies on_disabled: the variation is off for this context.
func (c *Config) disabled(k kongAPI) {
	if c.OnDisabled == PolicyBlock {
		exitJSON(k, 403, "AI Config is disabled for this caller")
	}
}

// fail applies on_error.
func (c *Config) fail(k kongAPI, msg string, err error) {
	detail := msg
	if err != nil {
		detail += ": " + err.Error()
	}
	if c.OnError == PolicyBlock {
		k.Err("launchdarkly-ai-config: ", detail)
		exitJSON(k, 503, msg)
		return
	}
	k.Warn("launchdarkly-ai-config: passing request through unchanged: ", detail)
}

func exitJSON(k kongAPI, status int, msg string) {
	b, _ := json.Marshal(map[string]string{"message": msg})
	k.Exit(status, b)
}

func headerIf(k kongAPI, name string) string {
	if name == "" {
		return ""
	}
	return k.Header(name)
}

// headerValues maps configured header names to the target names, dropping
// headers the request does not have.
func headerValues(k kongAPI, m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for header, target := range m {
		if v := k.Header(header); v != "" {
			out[target] = v
		}
	}
	return out
}
