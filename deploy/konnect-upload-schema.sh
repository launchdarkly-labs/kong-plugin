#!/usr/bin/env bash
# Upload the plugin's Lua schema to a Konnect control plane so the plugin can
# be configured there and its config pushed to hybrid data planes.
#
#   KONNECT_TOKEN=kpat_... CONTROL_PLANE_ID=... [KONNECT_REGION=us] ./deploy/konnect-upload-schema.sh
#
# To update an existing schema, Konnect uses PUT on .../plugin-schemas/launchdarkly-ai-config.
set -euo pipefail

: "${KONNECT_TOKEN:?set KONNECT_TOKEN}"
: "${CONTROL_PLANE_ID:?set CONTROL_PLANE_ID}"
REGION="${KONNECT_REGION:-us}"
SCHEMA="$(dirname "$0")/../kong/plugins/launchdarkly-ai-config/schema.lua"
BASE="https://${REGION}.api.konghq.com/v2/control-planes/${CONTROL_PLANE_ID}/core-entities/plugin-schemas"

body="$(jq -n --rawfile s "$SCHEMA" '{lua_schema: $s}')"

if [[ "${1:-}" == "--update" ]]; then
  curl -fsS -X PUT "${BASE}/launchdarkly-ai-config" \
    -H "Authorization: Bearer ${KONNECT_TOKEN}" -H "Content-Type: application/json" -d "$body"
else
  curl -fsS -X POST "${BASE}" \
    -H "Authorization: Bearer ${KONNECT_TOKEN}" -H "Content-Type: application/json" -d "$body"
fi
echo
