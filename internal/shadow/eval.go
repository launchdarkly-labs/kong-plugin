// Package shadow implements LaunchDarkly AI Config shadow testing for the
// Kong gateway plugin.
//
// It evaluates AI Config flags with JSONVariationDetail so the matched rule or
// fallthrough's shadowConfiguration is preserved, applies LaunchDarkly's sticky
// per-context sampling, and runs sampled shadow variations in the background
// through Kong via aiserver.RunShadow so $ld:ai-shadow:* metrics, shadow OTel
// spans, and shadow judge evaluations match go-ai-sdk.
package shadow

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // LaunchDarkly shadow sampling bucket, not a security hash
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/launchdarkly/go-ai-sdk/aiserver"
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldreason"
	"github.com/launchdarkly/go-sdk-common/v3/ldvalue"
)

const (
	fallthroughSlot = "fallthrough"
	bucketScale     = float64(0xFFFFFFFFFFFFFFF)
)

// EvalResult holds the evaluated primary AI Config along with the evaluation
// reason and raw shadowConfiguration needed to select shadow tests.
type EvalResult struct {
	Inspect      aiserver.InspectResult
	Reason       ldreason.EvaluationReason
	ShadowConfig map[string]any
}

type detailClient interface {
	JSONVariationDetail(key string, c ldcontext.Context, def ldvalue.Value) (ldvalue.Value, ldreason.EvaluationDetail, error)
}

// Evaluate reads an AI Config variation from the initialized LaunchDarkly
// client using JSONVariationDetail so shadowConfiguration and the matched rule
// or fallthrough are preserved.
func Evaluate(_ context.Context, key string, userCtx ldcontext.Context) (EvalResult, error) {
	c, err := aiserver.GetClient()
	if err != nil {
		return EvalResult{}, err
	}
	def := ldvalue.ObjectBuild().SetBool("enabled", false).Build()

	var v ldvalue.Value
	var reason ldreason.EvaluationReason
	var evalErr error
	if detailed, ok := c.(detailClient); ok {
		var detail ldreason.EvaluationDetail
		v, detail, evalErr = detailed.JSONVariationDetail(key, userCtx, def)
		reason = detail.Reason
	} else {
		v, evalErr = c.JSONVariation(key, userCtx, def)
	}

	raw, _ := variationToAny(v).(map[string]any)
	var shadowCfg map[string]any
	if raw != nil {
		if sc, ok := raw["shadowConfiguration"].(map[string]any); ok {
			shadowCfg = sc
		}
		delete(raw, "shadowConfiguration")
	}

	var meta *aiserver.VariationMeta
	if m, ok := raw["_ldMeta"].(map[string]any); ok {
		meta = parseMeta(m)
	}
	if meta == nil {
		if evalErr != nil {
			return EvalResult{}, fmt.Errorf("%w: variation %s returned null: %w", aiserver.ErrConfigNotFound, key, evalErr)
		}
		return EvalResult{}, fmt.Errorf("%w: variation %s returned null: the flag does not exist or is not an AI Config", aiserver.ErrConfigNotFound, key)
	}

	res := aiserver.InspectResult{Enabled: meta.Enabled, Meta: meta}
	if !meta.Enabled {
		return EvalResult{Inspect: res, Reason: reason}, nil
	}

	cfg, err := parseAiConfig(raw)
	if err != nil {
		return EvalResult{}, fmt.Errorf("invalid AI config for %q: %w", key, err)
	}
	res.Config = &cfg
	return EvalResult{
		Inspect:      res,
		Reason:       reason,
		ShadowConfig: shadowCfg,
	}, nil
}

// SelectInput holds the served request context needed to build ShadowTasks.
type SelectInput struct {
	ConfigKey      string
	PrimaryRunID   string
	PrimaryVarKey  string
	UserContext    ldcontext.Context
	OriginalBody   []byte
	Variables      map[string]any
	ConversationID string
	Timeout        time.Duration
	Now            time.Time // zero means time.Now()
}

// SelectTasks selects all sampled, active shadow requests for the matched rule
// or fallthrough, returning aiserver.ShadowTask values ready for RunShadow.
func SelectTasks(eval EvalResult, in SelectInput) []aiserver.ShadowTask {
	if eval.ShadowConfig == nil {
		return nil
	}
	slot, ok := slotFor(eval.Reason)
	if !ok {
		return nil
	}
	shadowsMap, _ := eval.ShadowConfig["shadows"].(map[string]any)
	variationsMap, _ := eval.ShadowConfig["variations"].(map[string]any)
	entries, _ := shadowsMap[slot].([]any)
	if len(entries) == 0 || len(variationsMap) == 0 {
		return nil
	}

	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowMs := float64(now.UnixMilli())

	userInput, history := extractConversation(in.OriginalBody)

	var tasks []aiserver.ShadowTask
	for _, rawEntry := range entries {
		entry, ok := parseShadowEntry(rawEntry)
		if !ok || entry.endsAt <= nowMs || !inShadowSample(entry.id, in.UserContext, entry.samplingRate) {
			continue
		}
		cfg, meta, ok := parseShadowVariation(variationsMap[entry.variationKey])
		if !ok {
			continue
		}
		vars, err := cloneVariables(in.Variables)
		if err != nil {
			continue
		}
		configRaw, _ := deepCopy(cfg.Raw).(map[string]any)
		tasks = append(tasks, aiserver.ShadowTask{
			ConfigKey:       in.ConfigKey,
			ShadowRequestID: entry.id,
			Config:          cfg,
			Meta:            meta,
			UserInput:       userInput,
			History:         history,
			Variables:       vars,
			UserContext:     in.UserContext,
			Timeout:         in.Timeout,
			TrackData: map[string]any{
				"runId":               in.PrimaryRunID,
				"isShadow":            true,
				"primaryVariationKey": in.PrimaryVarKey,
				"shadowRequestId":     entry.id,
				"ownerKind":           entry.ownerKind,
				"ownerId":             entry.ownerID,
			},
			SpanAttributes: map[string]any{
				"launchdarkly.is_shadow":                    true,
				"launchdarkly.shadow.request.id":            entry.id,
				"launchdarkly.shadow.primary.variation.key": in.PrimaryVarKey,
			},
			ConversationID: in.ConversationID,
			ConfigRaw:      configRaw,
		})
	}
	return tasks
}

func slotFor(reason ldreason.EvaluationReason) (string, bool) {
	switch reason.GetKind() {
	case ldreason.EvalReasonFallthrough:
		return fallthroughSlot, true
	case ldreason.EvalReasonRuleMatch:
		return reason.GetRuleID(), reason.GetRuleID() != ""
	}
	return "", false
}

type shadowEntry struct {
	id, variationKey, ownerKind, ownerID string
	samplingRate, endsAt                 float64
}

func parseShadowEntry(raw any) (shadowEntry, bool) {
	m, _ := raw.(map[string]any)
	e := shadowEntry{}
	e.id, _ = m["id"].(string)
	e.variationKey, _ = m["variationKey"].(string)
	e.ownerKind, _ = m["ownerKind"].(string)
	e.ownerID, _ = m["ownerId"].(string)
	rate, rateOK := m["samplingRate"].(float64)
	endsAt, endsOK := m["endsAt"].(float64)
	e.samplingRate, e.endsAt = rate, endsAt
	return e, e.id != "" && e.variationKey != "" && rateOK && endsOK
}

// inShadowSample matches go-ai-sdk's sticky per-context bucketing:
// sha1("<id>.<canonical key>")[:15] / 0xFFFFFFFFFFFFFFF < samplingRate.
func inShadowSample(shadowID string, c ldcontext.Context, samplingRate float64) bool {
	if !c.IsDefined() || c.Err() != nil {
		return false
	}
	canonical := c.FullyQualifiedKey()
	if canonical == "" {
		return false
	}
	if samplingRate <= 0 {
		return false
	}
	if samplingRate >= 1 {
		return true
	}
	sum := sha1.Sum([]byte(shadowID + "." + canonical)) //nolint:gosec // LaunchDarkly shadow sampling bucket
	n, _ := strconv.ParseUint(hex.EncodeToString(sum[:])[:15], 16, 64)
	return float64(n)/bucketScale < samplingRate
}

// parseShadowVariation parses an enabled shadow variation without its tools or
// nested shadowConfiguration. Judges remain attached so RunShadow scores it.
func parseShadowVariation(raw any) (aiserver.AiConfig, aiserver.VariationMeta, bool) {
	value, ok := deepCopy(raw).(map[string]any)
	if !ok || value == nil {
		return aiserver.AiConfig{}, aiserver.VariationMeta{}, false
	}
	metaRaw, ok := value["_ldMeta"].(map[string]any)
	if !ok || metaRaw["enabled"] != true {
		return aiserver.AiConfig{}, aiserver.VariationMeta{}, false
	}
	meta := parseMeta(metaRaw)
	for _, k := range []string{"_ldMeta", "tools", "shadowConfiguration"} {
		delete(value, k)
	}
	cfg, err := parseAiConfig(value)
	return cfg, *meta, err == nil
}

func variationToAny(v ldvalue.Value) any {
	var out any
	_ = json.Unmarshal([]byte(v.JSONString()), &out)
	return out
}

func parseMeta(m map[string]any) *aiserver.VariationMeta {
	meta := &aiserver.VariationMeta{}
	meta.Enabled, _ = m["enabled"].(bool)
	meta.VariationKey, _ = m["variationKey"].(string)
	meta.Mode, _ = m["mode"].(string)
	meta.ModelKey, _ = m["modelKey"].(string)
	if v, ok := m["version"].(float64); ok && v == math.Trunc(v) {
		meta.Version = int(v)
	}
	if v, ok := m["modelVersion"].(float64); ok && v == math.Trunc(v) {
		n := int(v)
		meta.ModelVersion = &n
	}
	return meta
}

func parseAiConfig(obj map[string]any) (aiserver.AiConfig, error) {
	if obj == nil {
		return aiserver.AiConfig{}, fmt.Errorf("config must be an object")
	}
	model, ok := obj["model"].(map[string]any)
	if _, isStr := model["name"].(string); !ok || !isStr {
		return aiserver.AiConfig{}, fmt.Errorf("model.name is required and must be a string")
	}
	provider, ok := obj["provider"].(map[string]any)
	if _, isStr := provider["name"].(string); !ok || !isStr {
		return aiserver.AiConfig{}, fmt.Errorf("provider.name is required and must be a string")
	}
	_, hasInstructions := obj["instructions"].(string)
	msgs, _ := obj["messages"].([]any)
	if !hasInstructions && len(msgs) == 0 {
		return aiserver.AiConfig{}, fmt.Errorf("AiConfig must have either instructions or a non-empty messages array")
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return aiserver.AiConfig{}, fmt.Errorf("config is not JSON-encodable: %w", err)
	}
	var cfg aiserver.AiConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return aiserver.AiConfig{}, fmt.Errorf("config has a wrongly typed field: %w", err)
	}
	cfg.Raw = obj
	return cfg, nil
}

// extractConversation pulls the last user message as userInput and prior
// user/assistant messages as history from an OpenAI chat body, so shadow
// judges receive accurate {{input}} and {{message_history}}.
func extractConversation(body []byte) (string, []aiserver.Message) {
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if len(body) == 0 || json.Unmarshal(body, &req) != nil {
		return "", nil
	}
	var turns []aiserver.Message
	for _, m := range req.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		turns = append(turns, aiserver.Message{Role: m.Role, Text: messageText(m.Content)})
	}
	if len(turns) == 0 {
		return "", nil
	}
	if turns[len(turns)-1].Role == "user" {
		userInput := turns[len(turns)-1].Text
		if len(turns) == 1 {
			return userInput, nil
		}
		return userInput, turns[:len(turns)-1]
	}
	return "", turns
}

func messageText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func cloneVariables(m map[string]any) (aiserver.ShadowVariables, error) {
	if len(m) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var out aiserver.ShadowVariables
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func deepCopy(v any) any {
	switch t := v.(type) {
	case map[string]any:
		if t == nil {
			return t
		}
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = deepCopy(val)
		}
		return out
	case []any:
		if t == nil {
			return t
		}
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = deepCopy(val)
		}
		return out
	}
	return v
}

// SanitizeBody prepares a client's OpenAI chat request body for a shadow call:
// forces stream=false so Kong returns a complete JSON response, and strips
// tool definitions so shadow runs never invoke tools.
func SanitizeBody(body []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var req map[string]any
	if err := dec.Decode(&req); err != nil || req == nil {
		return nil, fmt.Errorf("invalid shadow request body")
	}
	req["stream"] = false
	delete(req, "stream_options")
	delete(req, "tools")
	delete(req, "tool_choice")
	delete(req, "functions")
	delete(req, "function_call")
	return json.Marshal(req)
}
