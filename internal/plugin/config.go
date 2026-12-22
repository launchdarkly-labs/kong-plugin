// Package plugin implements the launchdarkly-ai-config Kong plugin.
package plugin

import (
	"context"

	"github.com/Kong/go-pdk"

	"kong-plugin-launchdarkly-ai/internal/ldclient"
)

const (
	// Version is reported to Kong by the plugin server.
	Version = "0.1.0"
	// Priority 790 runs after authentication (key-auth 1250, openid-connect
	// 1050) so the consumer is known, and before ai-request-transformer (777),
	// ai-prompt-decorator/guard and ai-proxy / ai-proxy-advanced (770), so they
	// all see the rewritten body.
	Priority = 790

	// SharedKey is the kong.ctx.shared key that carries state from Access to Log.
	SharedKey = "launchdarkly_ai_config"
)

// Policy values for on_disabled / on_error.
const (
	PolicyPassthrough = "passthrough"
	PolicyBlock       = "block"
)

// Config is the plugin configuration. JSON tags must match
// kong/plugins/launchdarkly-ai-config/schema.lua, which supplies defaults.
type Config struct {
	AIConfigKey  string `json:"ai_config_key"`
	MessagesMode string `json:"messages_mode"`
	ParamsMode   string `json:"params_mode"`
	// PreserveClientModel keeps the client's "model" field instead of the
	// variation's. Named so the zero value is the default (Kong passes no
	// defaults for Go plugins when it uses the schema from `-dump`).
	PreserveClientModel bool   `json:"preserve_client_model"`
	OnDisabled          string `json:"on_disabled"`
	OnError             string `json:"on_error"`

	AgentContextKind        string            `json:"agent_context_kind"`
	AgentKeyHeader          string            `json:"agent_key_header"`
	UserContextKind         string            `json:"user_context_kind"`
	UserKeyHeader           string            `json:"user_key_header"`
	ContextAttributeHeaders map[string]string `json:"context_attribute_headers"`
	TemplateVariableHeaders map[string]string `json:"template_variable_headers"`

	SetUpstreamHeaders bool `json:"set_upstream_headers"`

	// ConversationIDHeader names the request header carrying the conversation
	// id recorded as gen_ai.conversation.id (default x-conversation-id).
	ConversationIDHeader string `json:"conversation_id_header"`
	// CaptureContent records prompts and completions on LLM spans. Requires
	// ai-proxy logging.log_payloads = true. Off by default: content may be PHI.
	CaptureContent bool `json:"capture_content"`
}

// New is the constructor Kong's plugin server calls for each plugin instance
// (and once at registration, including for `-dump`, so it must stay cheap).
func New() interface{} {
	return &Config{}
}

// StartLaunchDarkly starts the shared LaunchDarkly client in the background.
func StartLaunchDarkly() { ldclient.Start(slogger()) }

// Shutdown cancels in-flight shadow requests and flushes LaunchDarkly events.
func Shutdown(ctx context.Context) error {
	defaultShadowRunner.Shutdown(ctx)
	return ldclient.Shutdown(ctx)
}

// withDefaults fills empty string fields. schema.lua carries the same defaults
// for Konnect, but on-prem Kong uses the `-dump` schema, which has none.
func (c Config) withDefaults() Config {
	def := func(s *string, d string) {
		if *s == "" {
			*s = d
		}
	}
	def(&c.MessagesMode, "prepend")
	def(&c.ParamsMode, "override")
	def(&c.OnDisabled, PolicyPassthrough)
	def(&c.OnError, PolicyPassthrough)
	def(&c.AgentContextKind, "agent")
	def(&c.UserContextKind, "user")
	def(&c.ConversationIDHeader, "x-conversation-id")
	return c
}

// Access is the Kong access-phase handler.
func (c *Config) Access(kong *pdk.PDK) {
	cfg := c.withDefaults()
	cfg.access(pdkAdapter{kong}, defaultDeps())
}

// Log is the Kong log-phase handler. There is deliberately no Response
// handler: in a Go plugin it forces buffered proxying, which breaks streaming.
func (c *Config) Log(kong *pdk.PDK) {
	cfg := c.withDefaults()
	cfg.log(pdkAdapter{kong}, defaultDeps())
}
