// Package rewrite applies a LaunchDarkly AI Config variation to an
// OpenAI-compatible chat request body (Kong's llm/v1/chat format), which is
// what ai-proxy and ai-proxy-advanced accept from clients.
package rewrite

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/launchdarkly/go-ai-sdk/aiserver"
)

// Messages modes.
const (
	MessagesPrepend = "prepend" // LD messages go before the client's messages
	MessagesReplace = "replace" // client system/developer messages are dropped, LD messages prepended
	MessagesNone    = "none"    // client messages are untouched
)

// Params modes.
const (
	ParamsOverride    = "override"     // LD parameters win over the client's
	ParamsDefaultOnly = "default_only" // LD parameters only fill keys the client left out
)

// ErrNotChat is returned when the body is not a JSON object with a messages array.
var ErrNotChat = errors.New("body is not an OpenAI-style chat request")

// Options controls how a variation is applied.
type Options struct {
	MessagesMode  string
	ParamsMode    string
	OverrideModel bool
	// Variables fill {{ }} placeholders in the variation's messages.
	Variables map[string]any
}

// Result describes what was changed, for logging and response headers.
type Result struct {
	Model            string
	OriginalModel    string
	MessagesInserted int
	ParamsApplied    []string
}

// IsChatRequest reports whether body looks like an llm/v1/chat request.
func IsChatRequest(body []byte) bool {
	_, err := decode(body)
	return err == nil
}

// Apply returns body with the variation applied.
func Apply(body []byte, cfg *aiserver.AiConfig, opts Options) ([]byte, Result, error) {
	var res Result
	req, err := decode(body)
	if err != nil {
		return nil, res, err
	}
	if cfg == nil {
		return body, res, nil
	}

	res.OriginalModel, _ = req["model"].(string)
	res.Model = res.OriginalModel
	if opts.OverrideModel && cfg.Model.Name != "" {
		req["model"] = cfg.Model.Name
		res.Model = cfg.Model.Name
	}

	if opts.MessagesMode != MessagesNone {
		ldMsgs := configMessages(cfg, opts.Variables)
		if len(ldMsgs) > 0 {
			existing, _ := req["messages"].([]any)
			if opts.MessagesMode == MessagesReplace {
				existing = withoutSystem(existing)
			}
			req["messages"] = append(ldMsgs, existing...)
			res.MessagesInserted = len(ldMsgs)
		}
	}

	for k, v := range cfg.Model.Parameters {
		key := snake(k)
		if _, present := req[key]; present && opts.ParamsMode == ParamsDefaultOnly {
			continue
		}
		// Never let a parameter clobber the fields this plugin owns.
		if key == "model" || key == "messages" || key == "stream" {
			continue
		}
		req[key] = v
		res.ParamsApplied = append(res.ParamsApplied, key)
	}

	out, err := json.Marshal(req)
	if err != nil {
		return nil, res, err
	}
	return out, res, nil
}

func decode(body []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // keep client numbers byte-for-byte (e.g. large seeds)
	var req map[string]any
	if err := dec.Decode(&req); err != nil || req == nil {
		return nil, ErrNotChat
	}
	if _, ok := req["messages"].([]any); !ok {
		return nil, ErrNotChat
	}
	return req, nil
}

// configMessages turns the variation's instructions (agent mode) and messages
// (completion mode) into OpenAI chat messages, interpolating variables.
func configMessages(cfg *aiserver.AiConfig, vars map[string]any) []any {
	var out []any
	if s := strings.TrimSpace(cfg.Instructions); s != "" {
		out = append(out, map[string]any{"role": "system", "content": aiserver.ParseTemplate(s, vars)})
	}
	for _, m := range cfg.Messages {
		role := m.Role
		if role == "" {
			role = "system"
		}
		if len(m.Blocks) > 0 {
			blocks := make([]any, 0, len(m.Blocks))
			for _, b := range m.Blocks {
				if b.Type == "text" {
					blocks = append(blocks, map[string]any{"type": "text", "text": aiserver.ParseTemplate(b.Text, vars)})
				}
			}
			if len(blocks) > 0 {
				out = append(out, map[string]any{"role": role, "content": blocks})
			}
			continue
		}
		out = append(out, map[string]any{"role": role, "content": aiserver.ParseTemplate(m.Text, vars)})
	}
	return out
}

func withoutSystem(msgs []any) []any {
	out := make([]any, 0, len(msgs))
	for _, m := range msgs {
		if mm, ok := m.(map[string]any); ok {
			if r, _ := mm["role"].(string); r == "system" || r == "developer" {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

// snake converts LaunchDarkly UI-style camelCase parameter names (maxTokens,
// topP) to the OpenAI wire names (max_tokens, top_p). snake_case passes through.
func snake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
