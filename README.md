# launchdarkly-ai-config: a Kong AI Gateway plugin

A Kong Gateway 3.16 Go plugin. It uses the LaunchDarkly Go AI SDK
([`go-ai-sdk/aiserver`](https://launchdarkly.com/docs/sdk/ai/go)) to choose the
model, system prompt and parameters for each LLM request, per agent and per user.
It also sends token, latency and success/error metrics back to LaunchDarkly. Agents
don't change their code: they keep calling `/llm`, and model and prompt changes,
guarded rollouts and experiments are managed in LaunchDarkly.

```
agent ──► Cloudflare ──► App Gateway ──► Kong data plane (CentralUS / EastUS)
                                           │ key-auth / OIDC        (consumer = agent)
                                           │ launchdarkly-ai-config  access: evaluate AI Config, rewrite body
                                           │ ai-proxy-advanced       model_alias → Azure Sub1/Sub2, Foundry,
                                           │                         Bedrock, Vertex, OpenAI, Anthropic
                                           └ launchdarkly-ai-config  log: tokens/latency/outcome → LaunchDarkly
```

## How it works

**Access phase** (priority 790: after auth plugins, before every `ai-*` plugin and `ai-proxy`/`ai-proxy-advanced` at 770)
1. Reads the request body. The plugin only changes OpenAI-style chat bodies (`{"messages": [...]}`); everything else passes through untouched.
2. Builds a LaunchDarkly context:
   - The authenticated Kong consumer becomes an `agent` context: `key` = consumer id, `name` = username, plus `customId` and `tags`.
   - If the request has the `x-user-id` header, the plugin adds a `user` context from it, making a multi-context.
   - Attributes can come from configured headers.
3. `aiserver.InspectConfig(...)` evaluates the AI Config from the SDK's in-memory store. No network call is made per request.
4. Rewrites the body:
   - `model` becomes the variation's model.
   - The variation's messages (with `{{vars}}` filled in from headers) and agent-mode `instructions` go in as system messages.
   - Model parameters are applied, with camelCase converted to the OpenAI names (`maxTokens` → `max_tokens`).
5. Stores the variation's tracking data in `kong.ctx.shared` for the Log phase.

**Log phase** runs after the response has gone to the client.
- It reads Kong's own AI analytics (`kong.log.serialize().ai`): prompt and completion tokens, LLM latency and the status code.
- It sends `$ld:ai:duration:total`, `$ld:ai:generation:success|error` and `$ld:ai:tokens:{total,input,output}`. These are the events the AI SDK sends for its own calls, so the AI Config **Monitoring** tab, guarded rollouts and experiments work.
- The plugin has **no Response handler** on purpose. A Go Response handler makes Kong buffer the whole response, which would break SSE streaming. Streaming works as normal.

### Why `InspectConfig` + `aiserver.Track`
The new Go AI SDK records metrics automatically only for model calls it makes
itself, through `Config(...).Invoke`. In a gateway, Kong's ai-proxy makes the
call. So the plugin reads the variation with `InspectConfig` and reports
metrics with the SDK's exported `aiserver.Track`, using the same event keys and
`TrackData` payload the SDK uses internally. LaunchDarkly documents `Track` for
judge results, not for this use. All of that code is in
`internal/tracking`, so it can be swapped if a supported manual tracker ships.
The new SDK has no time-to-first-token or feedback events, so neither is sent.

### LLM observability (traces)
`aiserver.InitClient` registers an OpenTelemetry tracer provider that exports to
LaunchDarkly observability, tagged with your project (`launchdarkly.project_id`) and
`service.name` = `LD_SERVICE_NAME`. In the Log phase, the plugin records one
`chat <model>` client span per LLM call on that provider (`internal/tracking/spans.go`):

- **Attributes:** the same ones the SDK puts on its own spans:
  - `gen_ai.*`: model, provider and token usage.
  - `launchdarkly.operation.type=gen_ai`, `launchdarkly.config.key`, `launchdarkly.variation.key` and `launchdarkly.run.id`, so the trace appears on the AI Config's trace view.
  - `context.contextKeys.*` and a `feature_flag` event.
- **Timing:** from Kong's clock (`started_at` plus the request latency).
- **Trace parent:** if the client sent a W3C `traceparent` header, the span joins that trace.
- **Failures:** upstream errors mark the span as an error.
- **No HTTP attributes:** the span carries none, so LaunchDarkly classifies it as an LLM span rather than an HTTP span.

**Conversations.** LaunchDarkly groups spans into conversations on `gen_ai.conversation.id`.
- **From a header:** the plugin takes the ID from the `conversation_id_header` request header (default `x-conversation-id`). Agents should send one stable value per conversation.
- **Derived:** without the header, it derives `kong-<hash>` from the caller's LaunchDarkly context and the conversation's first user message. Chat clients resend the transcript on every turn, so the turns stay grouped. `kong.conversation.id_source` says which method was used.

**Transcripts** (`capture_content: true`, **off by default**). The span also gets:
- `gen_ai.system_instructions`: the system prompt LaunchDarkly applied.
- `gen_ai.input.messages`: the messages, including tool calls and tool results.
- `gen_ai.output.messages`: the model's reply.

These use LaunchDarkly's `parts` message format, built from the OpenAI-format payloads Kong records when ai-proxy has
`logging.log_payloads: true`. That option is required, and Kong assembles the response for streamed calls as well. Two cautions:
- **PHI:** prompts and completions are PHI-bearing data. They go to LaunchDarkly observability.
- **Other log plugins:** `log_payloads` also exposes the payloads to every other log plugin on the route (http-log to Splunk, file-log and others).

Enable capture only where that's acceptable. `dev/kong.yaml` turns it on for local testing.

## Build

```sh
go test ./...
docker build -t <registry>/kong-gateway-ld:3.16 .         # Kong 3.16 image + plugin binary + pluginserver env
docker build --build-arg KONG_IMAGE=<your DP base image> -t ... .
```

The image sets the plugin-server wiring. The same settings as `kong.conf` keys are in
[`deploy/kong.conf`](deploy/kong.conf). The image also sets
`nginx_http_client_body_buffer_size=1m`, because a Go plugin can't read a body larger than
that buffer. When a body is too large, the plugin applies `on_error`. Raise the
buffer if your prompts are larger.

### Runtime environment (data plane)

nginx removes the environment from worker processes, and a worker is what starts
the plugin server. The image therefore declares the variables below with
`KONG_NGINX_MAIN_ENV` (see the Dockerfile). If you build your own data-plane image,
keep that line, or `LD_SDK_KEY` won't reach the plugin.

| Variable | |
|---|---|
| `LD_SDK_KEY` | **Required.** Server-side SDK key. Inject it from your secret store. It's process-wide, not plugin config, so it never reaches Konnect. |
| `LD_BASE_URI`, `LD_STREAM_URI`, `LD_EVENTS_URI` | Optional, for a [Relay Proxy](https://launchdarkly.com/docs/sdk/relay-proxy). Useful behind the NAT gateways, and the relay can use your existing geo-replicated Redis as its store. |
| `LD_INIT_TIMEOUT` | Optional, default `10s`. The client starts in the background and retries with backoff. Until it's ready, requests follow `on_error`. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Optional. The AI SDK sets up an OTLP tracer provider, which defaults to LaunchDarkly's endpoint. Point it at your local OTEL collector to keep traffic in-network. |
| `LD_DATA_FILE` | **Local development only.** Runs offline from a flag file and logs metric events instead of sending them. |

## Deploy on Konnect (hybrid)

1. Upload the Lua schema to each control plane (us-east-1 / us-east-2 CP):
   ```sh
   KONNECT_TOKEN=... CONTROL_PLANE_ID=... ./deploy/konnect-upload-schema.sh            # --update to replace
   ```
2. Roll the new data-plane image to CentralUS and EastUS with `LD_SDK_KEY` set.
3. Configure the plugin on the `/llm` route (decK example below).

> **Caveat.** Kong documents Go plugin servers as an on-prem feature. Konnect needs
> only `schema.lua` on the control plane, and the data plane runs the Go binary through
> the plugin-server settings above. Test this on a non-production
> control plane before rollout. If it doesn't work, serve `/llm` from
> self-managed data planes.

## Kong configuration

Production: **ai-proxy-advanced** with `model_alias`. Kong returns a 400 when a request's
`model` doesn't match the plugin's configured model or alias. So each model name a
LaunchDarkly variation can choose needs a matching `model_alias` on one or more
targets. Targets that share an alias are load-balanced, for example gpt-5.4 across
Azure Sub1/Sub2 in eastus and eastus2. Check the field names against the 3.16
ai-proxy-advanced reference.

```yaml
plugins:
  - name: launchdarkly-ai-config
    route: llm
    config:
      ai_config_key: gateway-llm
      user_key_header: x-user-id
      context_attribute_headers: { x-agent-team: team, x-agent-env: environment }
      template_variable_headers: { x-agent-team: team }
      on_disabled: passthrough
      on_error: passthrough
  - name: ai-proxy-advanced
    route: llm
    config:
      balancer: { algorithm: lowest-usage }
      targets:
        - model_alias: gpt-5.4
          route_type: llm/v1/chat
          model: { provider: azure, name: gpt-5.4, options: { azure_instance: sub1-eastus, azure_deployment_id: gpt-5.4_2026-03-17 } }
          auth: { header_name: api-key, header_value: "{vault://azure/sub1-key}" }
          logging: { log_statistics: true }
        - model_alias: gpt-5.4
          route_type: llm/v1/chat
          model: { provider: azure, name: gpt-5.4, options: { azure_instance: sub2-eastus2, azure_deployment_id: gpt-5.4_2026-03-17 } }
          auth: { header_name: api-key, header_value: "{vault://azure/sub2-key}" }
          logging: { log_statistics: true }
        - model_alias: claude-sonnet
          route_type: llm/v1/chat
          model: { provider: bedrock, name: <bedrock model id>, options: { bedrock: { aws_region: us-east-1 } } }
          logging: { log_statistics: true }
```

**`logging.log_statistics: true` is required.** Without it, Kong doesn't record token
usage, and the plugin reports only duration and success/error.

With OSS `ai-proxy`, which `dev/kong.yaml` uses, set `config.model.name:
$(headers.x-ld-model)`. The plugin always sets `x-ld-model` to the chosen model.

### Plugin configuration

| Field | Default | |
|---|---|---|
| `ai_config_key` | (required) | Key of the LaunchDarkly AI Config. |
| `messages_mode` | `prepend` | `prepend`: variation messages go before the client's. `replace`: the client's `system`/`developer` messages are dropped, then the variation's are prepended. `none`: messages are left alone. |
| `params_mode` | `override` | `override`: variation parameters win. `default_only`: they fill only the keys the client left out. |
| `preserve_client_model` | `false` | Keep the client's `model` field instead of the variation's. |
| `on_disabled` | `passthrough` | The variation is disabled (or the AI Config is off) for this context. `block` returns 403. |
| `on_error` | `passthrough` | The client isn't ready, the config isn't found, or the body can't be read. `block` returns 503. |
| `agent_context_kind` / `user_context_kind` | `agent` / `user` | Context kinds to use. |
| `agent_key_header` | — | Agent key to use when no consumer is authenticated. With no consumer and no header, an anonymous agent context is used. |
| `user_key_header` | `x-user-id` | Adds a `user` context, making a multi-context. |
| `context_attribute_headers` | `{}` | Map of request header to agent attribute name, for targeting rules. |
| `template_variable_headers` | `{}` | Map of request header to `{{variable}}` name in the variation's messages. Placeholders with no value are left as written. |
| `conversation_id_header` | `x-conversation-id` | Request header whose value becomes `gen_ai.conversation.id`. Without it, an ID is derived. |
| `capture_content` | `false` | Record the system prompt, input and output messages on LLM spans. Requires ai-proxy `logging.log_payloads: true`. |
| `set_upstream_headers` | `false` | Also send `x-ld-ai-config`, `x-ld-ai-variation` and `x-ld-ai-version` upstream, e.g. for the OTEL collector or Arize. |

## LaunchDarkly setup

1. Create a **completion-mode** AI Config, e.g. `gateway-llm`. Name each variation's model
   exactly like a Kong `model_alias` (e.g. `gpt-5.4`). Put the governing system prompt in its messages.
2. Add targeting on the `agent` context kind: by `key` (consumer id), `customId`, `tags`,
   or header-derived attributes such as `team`. Use the `user` kind for per-user rules.
3. Watch the **Monitoring** tab for tokens, duration and generation success/error. Then
   use a **guarded rollout** to move traffic from one model to another, with automatic
   rollback on error rate or latency.

## Local end-to-end test (real LaunchDarkly + Anthropic)

`dev/` runs Kong 3.16 with this plugin and OSS `ai-proxy` pointed at Anthropic (Kong translates the
OpenAI-style chat body to the Messages API). Secrets live in
`dev/.env`, which is gitignored:

```sh
LD_SDK_KEY=sdk-...      # server-side key of the environment holding the gateway-llm AI Config
LD_DATA_FILE=           # or /dev-config/flags.json to run LaunchDarkly offline
ANTHROPIC_API_KEY=sk-ant-...   # an ANTHROPIC_API_KEY exported in your shell also works
```

```sh
docker compose -f dev/docker-compose.yml up --build -d
# PRM agent: the targeting rule on agent.customId serves claude-haiku-5-5
curl -s localhost:8000/llm -H 'apikey: prm-agent-key' -H 'x-user-id: u-1' -H 'x-agent-team: PRM' \
  -H 'content-type: application/json' \
  -d '{"model":"any","messages":[{"role":"user","content":"What is prior authorization?"}]}' | jq '{model, answer: .choices[0].message.content, usage}'
# Other agent: the default variation serves claude-sonnet-5-5 (streaming)
curl -sN localhost:8000/llm -H 'apikey: uais-agent-key' -H 'content-type: application/json' \
  -d '{"model":"any","stream":true,"messages":[{"role":"user","content":"hi"}]}'
```
The client's `model` value doesn't matter: the plugin replaces it with the variation's model.
Metrics appear on the AI Config's **Monitoring** tab in LaunchDarkly after about a minute.
`LD_SDK_KEY` is read only from `dev/.env` (`env_file`), so a key exported in your shell for
another project can't override it.

## Layout

```
cmd/launchdarkly-ai-config   plugin server entrypoint (go-pdk StartServer)
internal/plugin              Access / Log handlers, config, PDK adapter
internal/ldclient            process-wide AI client: background init + retry, Relay, offline dev mode
internal/ldctx               consumer + headers → LaunchDarkly (multi-)context
internal/rewrite             apply a variation to an OpenAI chat body
internal/usage               parse Kong's AI analytics from the serialized log
internal/tracking            $ld:ai:* events via aiserver.Track (isolated adapter)
kong/plugins/.../schema.lua  Lua schema for Konnect
deploy/                      kong.conf snippet, Konnect schema upload
dev/                         docker-compose, decK config, offline flag file, .env (secrets)
```

## Known limitations
- Only OpenAI-format chat bodies (`llm/v1/chat`) are changed. `/mcp`, `/a2a`, embeddings and
  native-format requests pass through unchanged.
- No time-to-first-token or feedback metrics. The Go AI SDK v1 has no events for them.
- If the 3.16 analytics put usage under a different key, `internal/usage` will find it as
  long as it's a child of `ai` with a `usage` object. Check this with a real data-plane log entry.
