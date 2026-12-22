# Kong Gateway 3.16 data-plane image with the launchdarkly-ai-config Go plugin.
#
#   docker build -t kong-gateway-ld:3.16 .
#
# Override KONG_IMAGE to match the exact data-plane image you run in Konnect.
ARG KONG_IMAGE=kong/kong-gateway:3.16.0.0

FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" \
      -o /out/launchdarkly-ai-config ./cmd/launchdarkly-ai-config

FROM ${KONG_IMAGE}
COPY --from=build /out/launchdarkly-ai-config /usr/local/bin/launchdarkly-ai-config

# Plugin server wiring. Equivalent kong.conf keys are in deploy/kong.conf.
ENV KONG_PLUGINS=bundled,launchdarkly-ai-config \
    KONG_PLUGINSERVER_NAMES=launchdarkly-ai-config \
    KONG_PLUGINSERVER_LAUNCHDARKLY_AI_CONFIG_SOCKET=/usr/local/kong/launchdarkly-ai-config.socket \
    KONG_PLUGINSERVER_LAUNCHDARKLY_AI_CONFIG_START_CMD=/usr/local/bin/launchdarkly-ai-config \
    KONG_PLUGINSERVER_LAUNCHDARKLY_AI_CONFIG_QUERY_CMD="/usr/local/bin/launchdarkly-ai-config -dump" \
    KONG_NGINX_HTTP_CLIENT_BODY_BUFFER_SIZE=1m \
    LD_SERVICE_NAME=kong-ai-gateway \
    KONG_NGINX_MAIN_ENV="LD_SDK_KEY; env LD_BASE_URI; env LD_STREAM_URI; env LD_EVENTS_URI; env LD_INIT_TIMEOUT; env LD_DATA_FILE; env OTEL_EXPORTER_OTLP_ENDPOINT; env LD_SERVICE_NAME; env LD_ENVIRONMENT; env LD_SHADOW_UPSTREAM_URL"
# nginx strips the environment from worker processes (which start the plugin
# server) unless each variable is declared with an `env` directive; the line
# above injects `env LD_SDK_KEY; env LD_BASE_URI; ...` into nginx.conf.
# LD_SDK_KEY must be supplied at runtime (secret), never baked into the image.
