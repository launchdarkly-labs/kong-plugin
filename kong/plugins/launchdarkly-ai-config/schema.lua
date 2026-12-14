-- Schema for the launchdarkly-ai-config Go plugin.
--
-- Konnect needs a Lua schema to validate plugin config on the control plane,
-- even though the plugin itself runs as a Go plugin server on each data plane.
-- Upload it with deploy/konnect-upload-schema.sh. Field names and types must
-- match internal/plugin/config.go. No require() is allowed here.

local typedefs_no_consumer = { type = "foreign", reference = "consumers", eq = ngx.null }

local policy = {
  type = "string",
  default = "passthrough",
  one_of = { "passthrough", "block" },
}

return {
  name = "launchdarkly-ai-config",
  fields = {
    -- The plugin evaluates per authenticated consumer itself; scoping the
    -- plugin to a consumer is not supported.
    { consumer = typedefs_no_consumer },
    { protocols = {
        type = "set",
        default = { "http", "https" },
        elements = { type = "string", one_of = { "http", "https", "grpc", "grpcs" } },
    } },
    { config = {
        type = "record",
        fields = {
          { ai_config_key = { type = "string", required = true,
              description = "Key of the LaunchDarkly AI Config to evaluate." } },
          { messages_mode = { type = "string", default = "prepend",
              one_of = { "prepend", "replace", "none" },
              description = "prepend: LD messages before the client's. replace: drop client system/developer messages, then prepend. none: leave messages alone." } },
          { params_mode = { type = "string", default = "override",
              one_of = { "override", "default_only" },
              description = "override: LD model parameters win. default_only: only fill parameters the client did not send." } },
          { preserve_client_model = { type = "boolean", default = false,
              description = "Keep the client's model field instead of the variation's model." } },
          { on_disabled = policy },
          { on_error = policy },
          { agent_context_kind = { type = "string", default = "agent" } },
          { agent_key_header = { type = "string",
              description = "Header used as the agent context key when no consumer is authenticated." } },
          { user_context_kind = { type = "string", default = "user" } },
          { user_key_header = { type = "string", default = "x-user-id",
              description = "Header whose value becomes a user context, combined with the agent context." } },
          { context_attribute_headers = { type = "map", default = {},
              keys = { type = "string" }, values = { type = "string" },
              description = "Request header name -> agent context attribute name." } },
          { template_variable_headers = { type = "map", default = {},
              keys = { type = "string" }, values = { type = "string" },
              description = "Request header name -> {{variable}} name used in AI Config messages." } },
          { set_upstream_headers = { type = "boolean", default = false,
              description = "Send x-ld-ai-config, x-ld-ai-variation and x-ld-ai-version to the upstream." } },
          { conversation_id_header = { type = "string", default = "x-conversation-id",
              description = "Request header whose value becomes gen_ai.conversation.id on LLM spans. Without it, an id is derived from the caller's context and first user message." } },
          { capture_content = { type = "boolean", default = false,
              description = "Record prompts and completions on LLM spans (gen_ai.input.messages / gen_ai.output.messages). Requires ai-proxy logging.log_payloads. Content may contain PHI." } },
        },
    } },
  },
}
