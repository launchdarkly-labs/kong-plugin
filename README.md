# launchdarkly-ai-config: a Kong AI Gateway plugin

A Kong Gateway 3.16 Go plugin. LaunchDarkly AI Configs choose the model, system prompt and
parameters for each `/llm` chat request, and token, latency and success/error metrics go back to LaunchDarkly.

## 1. Build the data-plane image

```sh
docker build -t <registry>/kong-gateway-ld:3.16 .
# to build on your own Kong image: --build-arg KONG_IMAGE=<image>
```

The image adds the plugin binary and Kong's plugin-server settings. If you build your own image instead,
copy the `ENV` block from the [`Dockerfile`](Dockerfile), including `KONG_NGINX_MAIN_ENV`. Without it, nginx
strips `LD_SDK_KEY` before the plugin can read it.

## 2. Run it with your SDK key

```sh
docker run -e LD_SDK_KEY=sdk-... <registry>/kong-gateway-ld:3.16 ...
```

`LD_SDK_KEY` is the server-side SDK key of the LaunchDarkly environment. It's the only required variable.

**Konnect hybrid only:** first upload the plugin's schema to each control plane, then roll the image out
to the data planes:

```sh
KONNECT_TOKEN=... CONTROL_PLANE_ID=... ./deploy/konnect-upload-schema.sh
```

## 3. Configure the route

```yaml
plugins:
  - name: launchdarkly-ai-config        # runs before ai-proxy
    route: llm
    config:
      ai_config_key: gateway-llm
  - name: ai-proxy
    route: llm
    config:
      route_type: llm/v1/chat
      logging:
        log_statistics: true            # required for token metrics
      model:
        provider: anthropic             # or azure, openai, bedrock, ...
        name: $(headers.x-ld-model)     # the model LaunchDarkly chose
```

With `ai-proxy-advanced`, set each target's `model_alias` to a model name a variation can choose, instead
of using `$(headers.x-ld-model)`.

## 4. Create the AI Config in LaunchDarkly

1. Create a **completion-mode** AI Config with the key from step 3, `gateway-llm` here.
2. Add variations. Each variation's model must be a model your ai-proxy can serve.
3. Target on the `agent` context, whose key is the Kong consumer ID. Send an `x-user-id` header to add a `user` context too.

Test it with a request through Kong:

```sh
curl localhost:8000/llm -H 'apikey: <consumer key>' -H 'content-type: application/json' \
  -d '{"model":"any","messages":[{"role":"user","content":"Hello"}]}'
```

Metrics appear on the AI Config's **Monitoring** tab, and traces under **Observability → LLM**.

## Shadow testing

Shadow testing works automatically with no plugin configuration changes. Attach a shadow test to a
targeting rule or fallthrough in LaunchDarkly: after each successful primary response, sampled
shadow variations (and any attached judges) run in the background via a non-streaming loopback
request through Kong (with tools stripped), reporting `$ld:ai-shadow:*` metrics and shadow spans
(`launchdarkly.is_shadow = true`) linked to the primary `runId`.

For cross-provider shadow tests (or when `key-auth` has `hide_credentials: true`), use
`ai-proxy-advanced` with a target `model_alias` for each variation's model, or set
`LD_SHADOW_UPSTREAM_URL` (optionally with a `{provider}` placeholder, e.g.
`http://127.0.0.1:8000/_shadow/{provider}` as in `dev/`) to route shadows to loopback provider
routes.

See [SHADOW_EVALS.md](SHADOW_EVALS.md) for a screenshot walkthrough of configuring shadow tests
and monitoring in the LaunchDarkly console.

## Options

All plugin fields and their defaults are in
[`schema.lua`](kong/plugins/launchdarkly-ai-config/schema.lua). The ones you're most likely to change:

| Field | Default | |
|---|---|---|
| `on_disabled` / `on_error` | `passthrough` | `block` returns 403 / 503 instead of forwarding the request unchanged. |
| `user_key_header` | `x-user-id` | Header that adds a `user` context. |
| `context_attribute_headers` | `{}` | Map of request header to agent attribute, for targeting. |
| `conversation_id_header` | `x-conversation-id` | Groups LLM traces into conversations. |
| `capture_content` | `false` | Puts prompts and replies on traces. Requires ai-proxy `logging.log_payloads: true`. These can contain PHI. |

## Local development

`dev/` runs Kong with the plugin and Anthropic. Put `LD_SDK_KEY` and `ANTHROPIC_API_KEY` in `dev/.env`, then:

```sh
docker compose -f dev/docker-compose.yml up --build -d
curl localhost:8000/llm -H 'apikey: prm-agent-key' -H 'content-type: application/json' \
  -d '{"model":"any","messages":[{"role":"user","content":"Hello"}]}'
```

Only OpenAI-format chat requests are changed. Other traffic, such as `/mcp` and `/a2a`, passes through untouched.
