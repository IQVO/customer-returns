#!/usr/bin/env bash
# Chart render assertions: the env cmd/api reads is the env the chart renders,
# the mandatory configuration has no silent default, no mode switch or log
# publisher is ever rendered, and the shutdown room covers the binary's bounds.
# Run: bash charts/customer-returns/tests/render_test.sh   (needs helm)
set -euo pipefail

chart_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo_dir="$(cd "$chart_dir/../.." && pwd)"
release=customer-returns
# Every non-test Go file of the cmd/api package (the composition root is split across files);
# telemetry.go is excluded: its variables have their own section.
api_go=($(ls "$repo_dir"/cmd/api/*.go | grep -v -E '_test\.go$|/telemetry\.go$'))

# Dummy values, no password: the chart refuses to render without a database
# source and Kafka brokers. The labels URL is optional (empty = label calls
# answer 422 label-unavailable). None of it is ever dialled.
groups=(orderConsumerGroup:customer-returns-order
  topologyConsumerGroup:customer-returns-topology
  sourcingConsumerGroup:customer-returns-sourcing
  vendorConsumerGroup:customer-returns-vendor)
urls=()
base=(--set database.url=postgres://u@example.invalid:5432/db
  --set kafka.brokers=kafka.example.invalid:9092)
for g in "${groups[@]}" ${urls[@]+"${urls[@]}"}; do base+=(--set "config.${g%%:*}=${g#*:}"); done
# Every optional value set, so every env var the binary can read is rendered.
everything=(--set config.outboxRelayInterval=2s --set config.shutdownDrainDelay=8s
  --set terminationGracePeriodSeconds=60
  --set config.shippingLabelsUrl=http://shipping-and-tracking.example.invalid/api)

fail() { echo "FAIL: $*" >&2; exit 1; }

configmap="$(helm template "$release" "$chart_dir" "${base[@]}" --show-only templates/configmap.yaml)"
api_deployment="$(helm template "$release" "$chart_dir" "${base[@]}" --show-only templates/deployment.yaml)"
configmap_name="$(awk '/^  name:/ {print $2; exit}' <<<"$configmap")"
[[ -n "$configmap_name" ]] || fail "could not read the ConfigMap name"

# The api Deployment mounts the chart ConfigMap with envFrom, or a value that
# is only in the ConfigMap silently does nothing.
grep -A3 'envFrom:' <<<"$api_deployment" | grep -q 'configMapRef:' \
  || fail "api Deployment does not mount the ConfigMap via envFrom"
grep -A3 'envFrom:' <<<"$api_deployment" | grep -q "name: $configmap_name" \
  || fail "api Deployment envFrom does not reference ConfigMap $configmap_name"

# A tuned config.* value reaches the ConfigMap the api mounts and the container env.
tuned="$(helm template "$release" "$chart_dir" "${base[@]}" --set config.outboxRelayInterval=7s --set config.outboxMaxAttempts=5 --show-only templates/configmap.yaml)"
grep -q 'OUTBOX_RELAY_INTERVAL: "7s"' <<<"$tuned" || fail "config.outboxRelayInterval is not rendered into the ConfigMap"
grep -q 'OUTBOX_MAX_ATTEMPTS: "5"' <<<"$tuned" || fail "config.outboxMaxAttempts is not rendered into the ConfigMap"
# The relay attempt cap defaults to 20 and 0 (unlimited) is rendered as is.
grep -q 'OUTBOX_MAX_ATTEMPTS: "20"' <<<"$configmap" || fail "OUTBOX_MAX_ATTEMPTS must default to 20"
grep -A1 'name: OUTBOX_MAX_ATTEMPTS' <<<"$api_deployment" | grep -q 'value: "20"' \
  || fail "api Deployment does not set OUTBOX_MAX_ATTEMPTS"
unlimited="$(helm template "$release" "$chart_dir" "${base[@]}" --set config.outboxMaxAttempts=0 --show-only templates/configmap.yaml)"
grep -q 'OUTBOX_MAX_ATTEMPTS: "0"' <<<"$unlimited" || fail "config.outboxMaxAttempts=0 is not rendered"

# Chart vs binary: every env var cmd/api reads must be rendered into the
# Deployment AND the ConfigMap when every optional value is set. The names come
# from the binary's own getenv("...") / env("...") literals plus the
# consumerGroups slice, so a new variable in cmd/api/main.go
# fails this test until the chart renders it.
literal_env() {
  grep -ohE '(Getenv|getenv|env)\("[A-Z][A-Z0-9_]*"' "${api_go[@]}" | sed -E 's/.*\("//; s/"$//' | sort -u
}
slice_env() { # slice_env <go slice variable>
  grep -hE "^var $1 = " "${api_go[@]}" | grep -oE '"[A-Z][A-Z0-9_]*"' | tr -d '"' | sort -u
}
# Word splitting is safe: the names are [A-Z0-9_] only (bash 3.2 has no mapfile).
# shellcheck disable=SC2207
api_vars=($( { literal_env; slice_env consumerGroups; } | sort -u))
(( ${#api_vars[@]} >= 12 )) || fail "found only ${#api_vars[@]} env names in cmd/api/main.go; the scan is looking in the wrong place"
(( $(slice_env consumerGroups | wc -l) == 4 )) || fail "expected 4 consumer groups in cmd/api/main.go, found $(slice_env consumerGroups | wc -l)"
full_deployment="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" --show-only templates/deployment.yaml)"
full_configmap="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" --show-only templates/configmap.yaml)"
secret_vars=" DATABASE_URL MIGRATIONS_DATABASE_URL "
for var in "${api_vars[@]}"; do
  grep -q "name: $var\$" <<<"$full_deployment" || fail "the api Deployment does not render $var, which cmd/api reads"
  if [[ "$secret_vars" != *" $var "* ]]; then
    grep -q "^  $var: " <<<"$full_configmap" || fail "the ConfigMap does not carry $var, which cmd/api reads"
  fi
done
# Every key the ConfigMap renders is a variable cmd/api reads (no dead keys).
api_known=" ${api_vars[*]} "
while read -r key; do
  [[ "$api_known" == *" $key "* ]] || fail "ConfigMap key $key is read by no code in cmd/api (dead key)"
done < <(awk '/^data:/ {d=1; next} d && /^  [A-Z]/ {sub(/:.*/, ""); sub(/^  /, ""); print}' <<<"$full_configmap")
# Every mandatory variable cmd/api names in a boot error is rendered.
for var in $(grep -ho 'errors.New("[A-Z_]* is required' "${api_go[@]}" | sed -E 's/errors.New\("//; s/ is required//' | sort -u); do
  grep -q "name: $var\$" <<<"$api_deployment" || fail "the api Deployment does not render $var, which cmd/api requires"
done

# --- the mandatory configuration is rendered from values ------------------------------
env_value() { # env_value <rendered> <NAME>
  grep -A1 "name: $2\$" <<<"$1" | grep -m1 'value:' | sed -E 's/.*value: "?//; s/"$//'
}
for kv in 'KAFKA_BROKERS=kafka.example.invalid:9092' 'EVENT_PUBLISHER=kafka' \
  'ORDER_CONSUMER_GROUP=customer-returns-order' 'TOPOLOGY_CONSUMER_GROUP=customer-returns-topology' \
  'SOURCING_CONSUMER_GROUP=customer-returns-sourcing' 'VENDOR_CONSUMER_GROUP=customer-returns-vendor'; do
  [[ "$(env_value "$api_deployment" "${kv%%=*}")" == "${kv#*=}" ]] || fail "the api Deployment does not render $kv"
  grep -q "^  ${kv%%=*}: \"${kv#*=}\"" <<<"$configmap" || fail "the ConfigMap does not carry $kv"
done
# Optional values are absent by default (the binary's own defaults apply) and rendered when set.
for var in SHIPPING_LABELS_URL OUTBOX_RELAY_INTERVAL SHUTDOWN_DRAIN_DELAY; do
  if grep -q "name: $var\$" <<<"$api_deployment"; then fail "$var must not be rendered by default"; fi
done
for kv in OUTBOX_RELAY_INTERVAL=2s SHUTDOWN_DRAIN_DELAY=8s; do
  [[ "$(env_value "$full_deployment" "${kv%%=*}")" == "${kv#*=}" ]] || fail "the api Deployment does not render $kv when set"
done
# DATABASE_URL comes from a Secret, never from the ConfigMap; MIGRATIONS_DATABASE_URL is optional.
grep -A4 'name: DATABASE_URL$' <<<"$api_deployment" | grep -q 'secretKeyRef:' || fail "DATABASE_URL must come from a Secret (secretKeyRef)"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$api_deployment" | grep -q 'optional: true' || fail "MIGRATIONS_DATABASE_URL must be an optional secretKeyRef"
if grep -qE '^  (MIGRATIONS_)?DATABASE_URL:' <<<"$configmap"; then fail "a DSN must never land in the ConfigMap"; fi
existing="$(helm template "$release" "$chart_dir" --set database.existingSecret=my-db "${base[@]:2}" --show-only templates/deployment.yaml)"
grep -A4 'name: DATABASE_URL$' <<<"$existing" | grep -q 'name: my-db' || fail "database.existingSecret is not used for DATABASE_URL"
existing_all="$(helm template "$release" "$chart_dir" --set database.existingSecret=my-db "${base[@]:2}")"
if grep -q 'kind: Secret' <<<"$existing_all"; then fail "no Secret may be rendered when database.existingSecret is set"; fi
# Pod hardening and probes.
for needle in 'runAsNonRoot: true' 'readOnlyRootFilesystem: true' 'allowPrivilegeEscalation: false' 'type: RuntimeDefault' '- ALL' \
  'path: /healthz' 'path: /readyz'; do
  grep -qF -- "$needle" <<<"$api_deployment" || fail "the api Deployment lacks: $needle"
done
grep -A2 'livenessProbe:' <<<"$api_deployment" | grep -q 'path: /healthz' || fail "liveness must probe /healthz"
grep -A2 'readinessProbe:' <<<"$api_deployment" | grep -q 'path: /readyz' || fail "readiness must probe /readyz"
grep -q 'terminationGracePeriodSeconds: 40' <<<"$api_deployment" || fail "terminationGracePeriodSeconds must default to 40"

# --- observability (ADR 0008, fleet standard item 7) ---------------------------------
# The api renders the fleet pipeline's env: the Collector endpoint, the service
# name, the version (image tag, appVersion when empty) and the environment.
otel_endpoint="otel-collector.observability.svc.cluster.local:4317"
[[ "$(env_value "$api_deployment" OTEL_EXPORTER_OTLP_ENDPOINT)" == "$otel_endpoint" ]] \
  || fail "the api Deployment does not render OTEL_EXPORTER_OTLP_ENDPOINT from otel.endpoint"
[[ "$(env_value "$api_deployment" OTEL_SERVICE_NAME)" == "customer-returns" ]] \
  || fail "the api Deployment does not render OTEL_SERVICE_NAME=customer-returns from otel.serviceName"
[[ "$(env_value "$api_deployment" SERVICE_VERSION)" == "0.1.0" ]] || fail "SERVICE_VERSION must default to the chart appVersion"
[[ "$(env_value "$api_deployment" ENVIRONMENT)" == "production" ]] || fail "ENVIRONMENT must come from environment"
tagged="$(helm template "$release" "$chart_dir" "${base[@]}" --set image.tag=v9.9.9 --set otel.serviceName=inbound --set otel.endpoint=http://collector:4317 \
  --set environment=staging --show-only templates/deployment.yaml)"
[[ "$(env_value "$tagged" SERVICE_VERSION)" == "v9.9.9" ]] || fail "SERVICE_VERSION must follow image.tag"
[[ "$(env_value "$tagged" OTEL_SERVICE_NAME)" == "inbound" ]] || fail "OTEL_SERVICE_NAME must follow otel.serviceName"
[[ "$(env_value "$tagged" OTEL_EXPORTER_OTLP_ENDPOINT)" == "http://collector:4317" ]] || fail "OTEL_EXPORTER_OTLP_ENDPOINT must follow otel.endpoint"
[[ "$(env_value "$tagged" ENVIRONMENT)" == "staging" ]] || fail "ENVIRONMENT must follow environment"
# mcp and a2a follow the top-level environment unless they set their own.
for component in mcp a2a; do
  inherited="$(helm template "$release" "$chart_dir" "${base[@]}" --set "$component.enabled=true" --set environment=staging \
    --show-only "templates/$component-deployment.yaml")"
  [[ "$(env_value "$inherited" ENVIRONMENT)" == "staging" ]] || fail "$component ENVIRONMENT must follow environment"
  overridden="$(helm template "$release" "$chart_dir" "${base[@]}" --set "$component.enabled=true" --set "$component.environment=qa" \
    --show-only "templates/$component-deployment.yaml")"
  [[ "$(env_value "$overridden" ENVIRONMENT)" == "qa" ]] || fail "$component.environment must override environment"
done
# otel.enabled=false renders no OTEL_* env (SERVICE_VERSION stays: it also labels the logs' build).
otel_off="$(helm template "$release" "$chart_dir" "${base[@]}" --set otel.enabled=false --set mcp.enabled=true --set a2a.enabled=true \
  --set analytics.enabled=true --set analytics.database.projectorUrl=postgres://projector@example.invalid:5432/analytics)"
if grep -q 'name: OTEL_' <<<"$otel_off"; then fail "otel.enabled=false must render no OTEL_* env in any component"; fi
grep -q 'name: SERVICE_VERSION$' <<<"$otel_off" || fail "SERVICE_VERSION must still render with otel.enabled=false"
# The values are chart-owned: extraEnv may not set them a second time.
for owned in OTEL_SERVICE_NAME OTEL_EXPORTER_OTLP_ENDPOINT SERVICE_VERSION ENVIRONMENT; do
  err="$(helm template "$release" "$chart_dir" "${base[@]}" --set "extraEnv[0].name=$owned" --set 'extraEnv[0].value=x' 2>&1)" \
    && fail "extraEnv must not be able to set $owned"
  grep -qF "extraEnv sets $owned" <<<"$err" || fail "the refusal for extraEnv $owned does not name it: $err"
done

# No mode, log publisher or in-memory wording is ever rendered.
render_all="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" --set autoscaling.api.enabled=true --set ingress.enabled=true --set gatewayApi.enabled=true)"
if grep -qE '[A-Z]_MODE' <<<"$render_all"; then fail "the render carries a *_MODE variable"; fi
if grep -qiE 'value: "?(permissive|log|off)"?$' <<<"$render_all"; then fail "the render carries permissive/log/off"; fi
if grep -qiE 'in-memory|silently runs|permissive' <<<"$render_all"$'\n'"$(cat "$chart_dir/templates/NOTES.txt")"; then
  fail "the render or NOTES.txt mentions an in-memory / permissive mode"
fi
# Only the api component exists.
if grep -E 'app.kubernetes.io/component: ' <<<"$render_all" | grep -qvE 'component: api$'; then
  fail "a component other than api rendered"
fi

# --- refusals: the mandatory values name themselves -----------------------------------
expect_refusal() { # expect_refusal <why> <needle> <helm args...>
  local why="$1" needle="$2" err; shift 2
  if err="$(helm template "$release" "$chart_dir" "$@" 2>&1)"; then
    fail "the chart must refuse to render: $why"
  fi
  grep -qF -- "$needle" <<<"$err" || fail "the refusal for '$why' does not name '$needle':
$err"
}
mandatory_except() { # mandatory_except <database|kafka|<config key>>
  local skip="$1" out=()
  [[ "$skip" == database ]] || out+=(--set database.url=postgres://u@h/db)
  [[ "$skip" == kafka ]] || out+=(--set kafka.brokers=k:9092)
  for g in "${groups[@]}" ${urls[@]+"${urls[@]}"}; do
    [[ "${g%%:*}" == "$skip" ]] || out+=(--set "config.${g%%:*}=${g#*:}")
  done
  printf '%s\n' "${out[@]}"
}
refusal_without() { # refusal_without <value to leave out> <needle>
  local args=()
  while IFS= read -r line; do args+=("$line"); done < <(mandatory_except "$1")
  expect_refusal "no $1" "$2" "${args[@]}"
}
refusal_without database "database.url or database.existingSecret"
refusal_without kafka "kafka.brokers"
for g in "${groups[@]}" ${urls[@]+"${urls[@]}"}; do refusal_without "${g%%:*}" "config.${g%%:*}"; done
# An explicitly blank value refuses too.
for g in "${groups[@]}" ${urls[@]+"${urls[@]}"}; do
  expect_refusal "blank ${g%%:*}" "config.${g%%:*}" "${base[@]}" --set "config.${g%%:*}="
done
expect_refusal "the log publisher" "config.eventPublisher" "${base[@]}" --set config.eventPublisher=log
expect_refusal "an unknown publisher" "config.eventPublisher" "${base[@]}" --set config.eventPublisher=nats
expect_refusal "the log publisher through extraEnv" "EVENT_PUBLISHER" "${base[@]}" --set 'extraEnv[0].name=EVENT_PUBLISHER' --set 'extraEnv[0].value=log'
expect_refusal "a *_MODE through extraEnv" "_MODE" "${base[@]}" --set 'extraEnv[0].name=NODE_MODE' --set 'extraEnv[0].value=permissive'
# Shutdown room: 5 + 10 + 10 + 10 = 35s, so under 40 is refused.
expect_refusal "a grace period under 40s" "terminationGracePeriodSeconds" "${base[@]}" --set terminationGracePeriodSeconds=35
expect_refusal "a grace period of 39s" "terminationGracePeriodSeconds" "${base[@]}" --set terminationGracePeriodSeconds=39
expect_refusal "no grace period" "terminationGracePeriodSeconds" "${base[@]}" --set terminationGracePeriodSeconds=0
expect_refusal "a drain delay that eats the grace period" "terminationGracePeriodSeconds" "${base[@]}" --set config.shutdownDrainDelay=30s --set terminationGracePeriodSeconds=40
expect_refusal "a drain delay the chart cannot add up" "config.shutdownDrainDelay" "${base[@]}" --set config.shutdownDrainDelay=1m
helm template "$release" "$chart_dir" "${base[@]}" --set terminationGracePeriodSeconds=40 >/dev/null \
  || fail "a 40s grace period must still render"
helm template "$release" "$chart_dir" "${base[@]}" --set config.shutdownDrainDelay=30s --set terminationGracePeriodSeconds=61 >/dev/null \
  || fail "a 30s drain delay with a 61s grace period must render"

# --- optional component: the read-only MCP server (ADR 0006) -------------------
# The mcp component is OFF by default: a default render is the api alone.
default_render="$(helm template "$release" "$chart_dir" "${base[@]}")"
if grep -q 'app.kubernetes.io/component: mcp$' <<<"$default_render"; then
  fail "the mcp component must not render while mcp.enabled is false"
fi
if grep -q 'app.kubernetes.io/component: frontend$' <<<"$default_render"; then
  fail "the frontend component must not render while frontend.enabled is false"
fi
if grep -q 'customer-returns-frontend' <<<"$default_render"; then
  fail "the frontend Service/Deployment must not render by default"
fi
for c in analytics-projector analytics-reports; do
  if grep -q "app.kubernetes.io/component: $c\$" <<<"$default_render"; then
    fail "the $c component must not render while analytics.enabled is false"
  fi
done
if grep -qE 'customer-returns-(projector|reports|analytics)' <<<"$default_render"; then
  fail "nothing of the analytics read side may render by default"
fi
grep -q 'app.kubernetes.io/component: api' <<<"$default_render" || fail "the api component is missing from the default render"

# binary_env_of <go files...>: the env literals one binary reads (os.Getenv
# and the telemetry.go env(...) lookups included; comment prose does not match).
binary_env_of() {
  local f
  for f in "$@"; do
    grep -hoE '(Getenv|getenv|env)\("[A-Z][A-Z0-9_]*"' "$f" || true
  done | sed -E 's/.*"([A-Z0-9_]+)".*/\1/' | sort -u
}
# mcp: its OWN env (exactly what cmd/mcp reads), never the api ConfigMap,
# never Kafka, relay, consumer or SSCC env (ADR 0006).
mcp_dep="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --show-only templates/mcp-deployment.yaml)"
grep -q 'app.kubernetes.io/component: mcp' <<<"$mcp_dep" || fail "the mcp Deployment was not rendered with mcp.enabled=true"
grep -q 'command: \["/app/mcp"\]' <<<"$mcp_dep" || fail "the mcp Deployment must run /app/mcp"
if grep -q 'configMapRef:' <<<"$mcp_dep"; then fail "mcp-deployment.yaml must not mount the api ConfigMap"; fi
if grep -Eq 'name: (KAFKA_BROKERS|EVENT_PUBLISHER|OUTBOX_[A-Z_]+|SSCC_[A-Z_]+|[A-Z]+_CONSUMER_GROUP)$' <<<"$mcp_dep"; then
  fail "the mcp Deployment must not get Kafka/relay/consumer/SSCC env (read-only, never dials Kafka)"
fi
# shellcheck disable=SC2207
mcp_vars=($(binary_env_of "$repo_dir/cmd/mcp/main.go" "$repo_dir/cmd/mcp/telemetry.go"))
(( ${#mcp_vars[@]} >= 6 )) || fail "found only ${#mcp_vars[@]} env literals in cmd/mcp/main.go; the scan is looking in the wrong place"
mcp_known=" ${mcp_vars[*]} "
for var in "${mcp_vars[@]}" DATABASE_URL MIGRATIONS_DATABASE_URL; do
  grep -q "name: $var\$" <<<"$mcp_dep" || fail "the mcp Deployment does not render $var, which cmd/mcp reads"
done
# No dead keys: every env name the mcp Deployment renders is one cmd/mcp reads.
while read -r name; do
  [[ "$mcp_known" == *" $name "* ]] || fail "the mcp Deployment renders $name, which cmd/mcp does not read"
done < <(grep -oE '^ +- name: [A-Z][A-Z0-9_]+$' <<<"$mcp_dep" | awk '{print $3}' | sort -u)
mcp_versioned="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --set mcp.serviceVersion=dev --show-only templates/mcp-deployment.yaml)"
[[ "$(env_value "$mcp_versioned" SERVICE_VERSION)" == "dev" ]] || fail "SERVICE_VERSION must come from mcp.serviceVersion when set"
[[ "$(env_value "$mcp_dep" SERVICE_VERSION)" == "0.1.0" ]] || fail "the mcp SERVICE_VERSION must default to the image tag / appVersion, like the api"
[[ "$(env_value "$mcp_dep" OTEL_SERVICE_NAME)" == "customer-returns-mcp" ]] || fail "the mcp component must export as <otel.serviceName>-mcp"
[[ "$(env_value "$mcp_dep" OTEL_EXPORTER_OTLP_ENDPOINT)" == "$otel_endpoint" ]] || fail "the mcp component must export to otel.endpoint"
mcp_named="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --set otel.serviceName=inbound --show-only templates/mcp-deployment.yaml)"
[[ "$(env_value "$mcp_named" OTEL_SERVICE_NAME)" == "inbound-mcp" ]] || fail "the mcp service name must follow otel.serviceName"
# The mcp Service is ClusterIP and selects the mcp component only.
mcp_svc="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --show-only templates/mcp-service.yaml)"
grep -q 'type: ClusterIP' <<<"$mcp_svc" || fail "the mcp Service must stay ClusterIP"
grep -q 'app.kubernetes.io/component: mcp' <<<"$mcp_svc" || fail "the mcp Service must select component=mcp"
# The optional host route is off by default and rewrites the prefix to /mcp.
if grep -q 'customer-returns-mcp' <<<"$default_render"; then fail "the mcp Service/Route must not render by default"; fi
mcp_route="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --set mcp.route.enabled=true --show-only templates/mcp-route.yaml)"
grep -q 'value: /api/mcp/customer-returns' <<<"$mcp_route" || fail "the mcp HTTPRoute must match the /api/mcp/customer-returns prefix"
grep -q 'replacePrefixMatch: /mcp' <<<"$mcp_route" || fail "the mcp HTTPRoute must rewrite the prefix to /mcp"

# --- optional component: the read-only A2A agent (ADR 0009) --------------------
# The a2a component is OFF by default, runs /app/a2a with its OWN env (exactly
# what cmd/a2a reads), never mounts the api ConfigMap and never gets Kafka env.
if grep -q 'app.kubernetes.io/component: a2a$' <<<"$default_render"; then
  fail "the a2a component must not render while a2a.enabled is false"
fi
if grep -q 'customer-returns-a2a' <<<"$default_render"; then fail "the a2a Service/Route must not render by default"; fi
a2a_dep="$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true --show-only templates/a2a-deployment.yaml)"
grep -q 'app.kubernetes.io/component: a2a' <<<"$a2a_dep" || fail "the a2a Deployment was not rendered with a2a.enabled=true"
grep -q 'command: \["/app/a2a"\]' <<<"$a2a_dep" || fail "the a2a Deployment must run /app/a2a"
if grep -q 'configMapRef:' <<<"$a2a_dep"; then fail "a2a-deployment.yaml must not mount the api ConfigMap"; fi
if grep -Eq 'name: (KAFKA_BROKERS|EVENT_PUBLISHER|OUTBOX_[A-Z_]+|SSCC_[A-Z_]+|[A-Z]+_CONSUMER_GROUP)$' <<<"$a2a_dep"; then
  fail "the a2a Deployment must not get Kafka/relay/consumer/SSCC env (read-only, never dials Kafka)"
fi
# Chart vs binary, both ways: every env literal cmd/a2a reads is rendered, and
# nothing else is (no dead keys).
# shellcheck disable=SC2207
a2a_vars=($(binary_env_of "$repo_dir/cmd/a2a/main.go" "$repo_dir/cmd/a2a/telemetry.go"))
(( ${#a2a_vars[@]} >= 7 )) || fail "found only ${#a2a_vars[@]} env literals in cmd/a2a; the scan is looking in the wrong place"
a2a_known=" ${a2a_vars[*]} "
for var in "${a2a_vars[@]}" DATABASE_URL MIGRATIONS_DATABASE_URL; do
  grep -q "name: $var\$" <<<"$a2a_dep" || fail "the a2a Deployment does not render $var, which cmd/a2a reads"
done
while read -r name; do
  [[ "$a2a_known" == *" $name "* ]] || fail "the a2a Deployment renders $name, which cmd/a2a does not read"
done < <(grep -oE '^ +- name: [A-Z][A-Z0-9_]+$' <<<"$a2a_dep" | awk '{print $3}' | sort -u)
# Every mandatory variable cmd/a2a names in a boot error is rendered (the
# regex allows digits: A2A_AGENT_URL must not be read as A_AGENT_URL).
# shellcheck disable=SC2207
a2a_required=($(grep -hoE 'errors\.New\("[A-Z][A-Z0-9_]+ is required' "$repo_dir/cmd/a2a/main.go" | sed -E 's/errors\.New\("//; s/ is required//' | sort -u || true))
(( ${#a2a_required[@]} >= 2 )) || fail "found only ${#a2a_required[@]} mandatory variables in cmd/a2a; the scan is looking in the wrong place"
for var in "${a2a_required[@]}"; do
  grep -q "name: $var\$" <<<"$a2a_dep" || fail "the a2a Deployment does not render $var, which cmd/a2a requires"
done
[[ " ${a2a_required[*]} " == *" A2A_AGENT_URL "* ]] || fail "A2A_AGENT_URL must be a mandatory variable of cmd/a2a (got: ${a2a_required[*]})"
# A2A_AGENT_URL: the in-cluster Service DNS name by default (the namespace is
# the release's), a2a.agentUrl overrides it, the Service port is in the URL.
agent_url="$(env_value "$a2a_dep" A2A_AGENT_URL || true)"
[[ "$agent_url" =~ ^http://customer-returns-a2a\.[a-z0-9-]+\.svc\.cluster\.local:8093/$ ]] \
  || fail "A2A_AGENT_URL must default to the in-cluster Service URL, got: $agent_url"
a2a_ns="$(helm template "$release" "$chart_dir" "${base[@]}" --namespace warehouse-systems --set a2a.enabled=true --show-only templates/a2a-deployment.yaml)"
[[ "$(env_value "$a2a_ns" A2A_AGENT_URL)" == "http://customer-returns-a2a.warehouse-systems.svc.cluster.local:8093/" ]] \
  || fail "A2A_AGENT_URL must carry the release namespace"
a2a_port="$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true --set a2a.service.port=9100 --show-only templates/a2a-deployment.yaml)"
[[ "$(env_value "$a2a_port" A2A_AGENT_URL)" == *":9100/" ]] || fail "A2A_AGENT_URL must carry a2a.service.port"
a2a_override="$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true --set a2a.agentUrl=https://agents.example.invalid/si/ --show-only templates/a2a-deployment.yaml)"
[[ "$(env_value "$a2a_override" A2A_AGENT_URL)" == "https://agents.example.invalid/si/" ]] || fail "a2a.agentUrl must override A2A_AGENT_URL"
[[ "$(env_value "$a2a_dep" A2A_ADDR)" == ":8093" ]] || fail "A2A_ADDR must default to :8093"
[[ "$(env_value "$a2a_dep" SERVICE_VERSION)" == "0.1.0" ]] || fail "the a2a SERVICE_VERSION must default to the image tag / appVersion, like the api"
[[ "$(env_value "$a2a_dep" OTEL_SERVICE_NAME)" == "customer-returns-a2a" ]] || fail "the a2a component must export as <otel.serviceName>-a2a"
[[ "$(env_value "$a2a_dep" OTEL_EXPORTER_OTLP_ENDPOINT)" == "$otel_endpoint" ]] || fail "the a2a component must export to otel.endpoint"
# The a2a Service is ClusterIP, selects the a2a component only and serves 8093.
a2a_svc="$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true --show-only templates/a2a-service.yaml)"
grep -q 'type: ClusterIP' <<<"$a2a_svc" || fail "the a2a Service must stay ClusterIP"
grep -q 'app.kubernetes.io/component: a2a' <<<"$a2a_svc" || fail "the a2a Service must select component=a2a"
grep -q 'port: 8093' <<<"$a2a_svc" || fail "the a2a Service must serve port 8093"
# The optional host route is off by default and rewrites the prefix to /.
a2a_route="$(helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true --set a2a.route.enabled=true --show-only templates/a2a-route.yaml)"
grep -q 'value: /api/a2a/customer-returns' <<<"$a2a_route" || fail "the a2a HTTPRoute must match the /api/a2a/customer-returns prefix"
grep -qE '^ +replacePrefixMatch: /$' <<<"$a2a_route" || fail "the a2a HTTPRoute must rewrite the prefix to /"
if helm template "$release" "$chart_dir" "${base[@]}" --set a2a.route.enabled=true | grep -q 'customer-returns-a2a'; then
  fail "a2a.route.enabled without a2a.enabled must render nothing"
fi


# --- analytics read side (ADR 0012): cmd/projector + cmd/reports -----------------
# Default OFF; every assertion below renders it explicitly.
assert_env_rendered() { # assert_env_rendered <rendered> <what> <NAME...>
  local rendered="$1" what="$2" var; shift 2
  for var in "$@"; do
    grep -q "name: $var\$" <<<"$rendered" || fail "$what does not render $var, which its binary reads"
  done
}
an=(--set analytics.enabled=true --set analytics.database.projectorUrl=postgres://projector@example.invalid:5432/analytics)
projector_dep="$(helm template "$release" "$chart_dir" "${base[@]}" "${an[@]}" --show-only templates/analytics-projector-deployment.yaml)"
reports_dep="$(helm template "$release" "$chart_dir" "${base[@]}" "${an[@]}" --show-only templates/analytics-reports-deployment.yaml)"
grep -q 'app.kubernetes.io/component: analytics-projector' <<<"$projector_dep" || fail "the projector Deployment was not rendered with analytics.enabled=true"
grep -q 'command: \["/app/projector"\]' <<<"$projector_dep" || fail "the projector Deployment must run /app/projector"
grep -q 'app.kubernetes.io/component: analytics-reports' <<<"$reports_dep" || fail "the reports Deployment was not rendered with analytics.enabled=true"
grep -q 'command: \["/app/reports"\]' <<<"$reports_dep" || fail "the reports Deployment must run /app/reports"
for dep in "$projector_dep" "$reports_dep"; do
  if grep -q 'configMapRef:' <<<"$dep"; then fail "the analytics Deployments must not mount the api ConfigMap"; fi
  if grep -Eq 'name: (DATABASE_URL|MIGRATIONS_DATABASE_URL|SHIPPING_LABELS_URL|EVENT_PUBLISHER|OUTBOX_[A-Z_]+|(ORDER|TOPOLOGY|SOURCING|VENDOR)_CONSUMER_GROUP)$' <<<"$dep"; then
    fail "the analytics Deployments must never get the OLTP DSN, the label route, the relay or the OLTP consumer env"
  fi
done
# Every env literal cmd/projector reads is rendered, and every variable it requires.
# shellcheck disable=SC2207
projector_vars=($(binary_env_of "$repo_dir/cmd/projector/main.go" "$repo_dir/cmd/projector/telemetry.go"))
(( ${#projector_vars[@]} >= 8 )) || fail "found only ${#projector_vars[@]} env literals in cmd/projector; the scan is looking in the wrong place"
assert_env_rendered "$projector_dep" "the projector Deployment" "${projector_vars[@]}" OTEL_SERVICE_NAME OTEL_EXPORTER_OTLP_ENDPOINT SERVICE_VERSION ENVIRONMENT
# shellcheck disable=SC2207
projector_required=($(grep -ohE '"[A-Z][A-Z0-9_]+ is required' "$repo_dir"/cmd/projector/main.go | sed -E 's/^"//; s/ is required//' | sort -u || true))
(( ${#projector_required[@]} >= 2 )) || fail "found only ${#projector_required[@]} required variables in cmd/projector/main.go"
assert_env_rendered "$projector_dep" "the projector Deployment (required)" "${projector_required[@]}"
# cmd/reports: every literal but ANALYTICS_DATABASE_URL, its single-role local fallback, which
# the chart deliberately does NOT render (the reports pod gets the reader DSN only).
# shellcheck disable=SC2207
reports_vars=($(binary_env_of "$repo_dir/cmd/reports/main.go" "$repo_dir/cmd/reports/telemetry.go" | grep -vx 'ANALYTICS_DATABASE_URL'))
(( ${#reports_vars[@]} >= 6 )) || fail "found only ${#reports_vars[@]} env literals in cmd/reports; the scan is looking in the wrong place"
binary_env_of "$repo_dir/cmd/reports/main.go" | grep -qx 'ANALYTICS_DATABASE_URL' || fail "cmd/reports no longer reads the ANALYTICS_DATABASE_URL fallback; drop this exception"
assert_env_rendered "$reports_dep" "the reports Deployment" "${reports_vars[@]}" OTEL_SERVICE_NAME OTEL_EXPORTER_OTLP_ENDPOINT SERVICE_VERSION ENVIRONMENT
if grep -Eq 'name: (KAFKA_BROKERS|ANALYTICS_DATABASE_URL|ANALYTICS_CONSUMER_GROUP)$' <<<"$reports_dep"; then
  fail "the reports Deployment gets neither Kafka nor any DSN but the reader's"
fi
[[ "$(env_value "$projector_dep" ADMIN_ADDR)" == ":8091" ]] || fail "ADMIN_ADDR must default to :8091"
[[ "$(env_value "$projector_dep" ANALYTICS_CONSUMER_GROUP)" == "customer-returns-analytics" ]] || fail "the projector group must default to customer-returns-analytics"
[[ "$(env_value "$projector_dep" KAFKA_BROKERS)" == "kafka.example.invalid:9092" ]] || fail "the projector KAFKA_BROKERS must come from kafka.brokers"
[[ "$(env_value "$reports_dep" HTTP_ADDR)" == ":8092" ]] || fail "the reports HTTP_ADDR must default to :8092"
[[ "$(env_value "$projector_dep" OTEL_SERVICE_NAME)" == "customer-returns-projector" ]] || fail "the projector must export as <otel.serviceName>-projector"
[[ "$(env_value "$reports_dep" OTEL_SERVICE_NAME)" == "customer-returns-reports" ]] || fail "the reports must export as <otel.serviceName>-reports"
[[ "$(env_value "$reports_dep" SERVICE_VERSION)" == "0.1.0" ]] || fail "the analytics SERVICE_VERSION must default to the image tag / appVersion"
grep -A4 'name: ANALYTICS_DATABASE_URL$' <<<"$projector_dep" | grep -q 'secretKeyRef:' || fail "ANALYTICS_DATABASE_URL must come from a Secret"
grep -A4 'name: ANALYTICS_READER_DATABASE_URL$' <<<"$reports_dep" | grep -q 'secretKeyRef:' || fail "ANALYTICS_READER_DATABASE_URL must come from a Secret"
# The reports Service (component analytics-reports, :80 -> http); the projector has none.
[[ "$(grep -c '^kind: Service' <<<"$reports_dep")" == 1 ]] || fail "the reports Service was not rendered"
grep -q 'port: 80$' <<<"$reports_dep" || fail "the reports Service must listen on :80"
analytics_all="$(helm template "$release" "$chart_dir" "${base[@]}" "${an[@]}")"
if grep -B2 -A8 '^kind: Service' <<<"$analytics_all" | grep -q 'component: analytics-projector'; then fail "the projector must have no Service"; fi
# The analytics Secret: both keys, the reader falling back to the projector DSN; an existing Secret replaces it.
analytics_secret="$(helm template "$release" "$chart_dir" "${base[@]}" "${an[@]}" --show-only templates/analytics-secret.yaml)"
[[ "$(grep -c 'postgres://projector@example.invalid:5432/analytics' <<<"$analytics_secret")" == 2 ]] \
  || fail "the analytics Secret must carry ANALYTICS_DATABASE_URL and the ANALYTICS_READER_DATABASE_URL fallback"
reader_secret="$(helm template "$release" "$chart_dir" "${base[@]}" "${an[@]}" --set analytics.database.reportsUrl=postgres://reports@example.invalid/a --show-only templates/analytics-secret.yaml)"
grep -q 'ANALYTICS_READER_DATABASE_URL: "postgres://reports@example.invalid/a"' <<<"$reader_secret" || fail "analytics.database.reportsUrl must be the reader DSN"
existing_an="$(helm template "$release" "$chart_dir" "${base[@]}" --set analytics.enabled=true --set analytics.database.existingSecret=an-sec)"
grep -q 'name: an-sec' <<<"$existing_an" || fail "analytics.database.existingSecret is not referenced"
if grep -q 'name: customer-returns-analytics$' <<<"$existing_an"; then fail "no analytics Secret may be created with analytics.database.existingSecret"; fi
# The Kong route is opt-in, rewrites to /reports and outranks the API route's prefix.
if grep -q 'kind: HTTPRoute' <<<"$analytics_all"; then fail "the reports HTTPRoute must not render while analytics.reports.route.enabled is false"; fi
reports_route="$(helm template "$release" "$chart_dir" "${base[@]}" "${an[@]}" --set analytics.reports.route.enabled=true --show-only templates/analytics-reports-route.yaml)"
grep -q 'replacePrefixMatch: /reports' <<<"$reports_route" || fail "the reports HTTPRoute must rewrite its prefix to /reports"
grep -q 'value: /api/customer-returns/reports' <<<"$reports_route" || fail "the reports HTTPRoute must listen on /api/customer-returns/reports"
grep -q 'konghq.com/regex-priority: "10"' <<<"$reports_route" || fail "the reports HTTPRoute must carry konghq.com/regex-priority: \"10\" (it sits inside the API route's prefix)"
an_off="$(helm template "$release" "$chart_dir" "${base[@]}" --set analytics.reports.route.enabled=true --set analytics.database.projectorUrl=postgres://p@h/a)"
if grep -q 'component: analytics' <<<"$an_off"; then fail "nothing of analytics may render while analytics.enabled is false"; fi
# Refusals: a DSN source, the brokers and a consumer group.
expect_refusal "analytics without a DSN" "analytics.database.projectorUrl" "${base[@]}" --set analytics.enabled=true
expect_refusal "analytics without a consumer group" "analytics.projector.consumerGroup" "${base[@]}" "${an[@]}" --set analytics.projector.consumerGroup=
expect_refusal "analytics without brokers" "kafka.brokers" "${base[@]}" "${an[@]}" --set kafka.brokers=

# ALL components render TOGETHER (the ci/all-components-values.yaml file).
together="$(helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true --set a2a.enabled=true "${an[@]}")"
for component in api mcp a2a analytics-projector analytics-reports; do
  grep -q "app.kubernetes.io/component: $component\$" <<<"$together" || fail "the full render lacks the $component component"
done

echo "PASS: customer-returns chart render assertions"
