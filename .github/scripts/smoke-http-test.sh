#!/usr/bin/env bash
# smoke-http-test.sh — Real HTTP smoke test for the group-mapping-ci-test image.
#
# Boots the CI-built image (group-mapping-ci-test) against real Postgres,
# Valkey, and Floci (SQS emulator) containers — the same docker-compose.yml
# local development uses — and issues real HTTP requests against it.
#
# This complements smoke-tests.sh (which verifies the binary exits non-zero on
# missing env vars) by proving the shipped image actually boots and serves
# traffic end-to-end, not just that config validation fires.
#
# Invoked by ci.yml's smoke job after group-mapping-ci-test is loaded into
# the local Docker daemon.
#
# Uses --network host so the app container reaches docker-compose's
# host-mapped ports (5535/6379/4568) the same way a locally `go run`
# binary does per .env.example.
set -euo pipefail

CONTAINER_NAME=group-mapping-smoke
HTTP_PORT=18080        # non-default port to avoid conflicts on the runner
INTERNAL_PORT=18081
METRICS_PORT=19090
COMPOSE_SERVICES=(postgres valkey floci)

cleanup() {
  echo "::group::Container logs (last 100 lines)"
  docker logs "$CONTAINER_NAME" 2>&1 | tail -100 || true
  echo "::endgroup::"
  docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
  docker compose down -v --remove-orphans >/dev/null 2>&1 || true
}
trap cleanup EXIT

# ── 1. Start infrastructure ──────────────────────────────────────────────────
echo "::group::Start dependencies (postgres, valkey, floci)"
docker compose up -d "${COMPOSE_SERVICES[@]}"

for svc in "${COMPOSE_SERVICES[@]}"; do
  cid=$(docker compose ps -q "$svc")
  echo "Waiting for $svc to report healthy..."
  for _ in $(seq 1 30); do
    status=$(docker inspect --format='{{.State.Health.Status}}' "$cid" 2>/dev/null || echo "unknown")
    [ "$status" = "healthy" ] && break
    sleep 2
  done
  status=$(docker inspect --format='{{.State.Health.Status}}' "$cid" 2>/dev/null || echo "unknown")
  if [ "$status" != "healthy" ]; then
    echo "::error::$svc did not become healthy in time (status: $status)"
    docker compose logs "$svc" | tail -50
    exit 1
  fi
  echo "$svc is healthy."
done
echo "::endgroup::"

# ── 2. Boot the service ──────────────────────────────────────────────────────
echo "::group::Boot group-mapping-ci-test against real dependencies"
docker run -d \
  --name "$CONTAINER_NAME" \
  --network host \
  -e DATABASE_URL="postgres://group_mapping_app:group_mapping_app_dev_password@localhost:5535/group_mapping?sslmode=disable" \
  -e MIGRATION_DATABASE_URL="postgres://group_mapping:group_mapping@localhost:5535/group_mapping?sslmode=disable" \
  -e VALKEY_ADDR="localhost:6379" \
  -e VALKEY_ALLOW_NO_AUTH="true" \
  -e SQS_QUEUE_URL="http://localhost:4568/000000000000/tenant-lifecycle-groupmap-q" \
  -e AWS_REGION="us-east-1" \
  -e AWS_ENDPOINT_URL="http://localhost:4568" \
  -e AWS_ACCESS_KEY_ID="test" \
  -e AWS_SECRET_ACCESS_KEY="test" \
  -e HTTP_PORT="${HTTP_PORT}" \
  -e INTERNAL_HTTP_PORT="${INTERNAL_PORT}" \
  -e METRICS_PORT="${METRICS_PORT}" \
  -e ENVIRONMENT="development" \
  -e CATALOG_SERVICE_BASE_URL="http://localhost:18084" \
  -e LOG_LEVEL="info" \
  group-mapping-ci-test

# Wait for the service to report ready.
echo "Waiting for /healthz to respond..."
for i in $(seq 1 30); do
  if curl -sf "http://localhost:${HTTP_PORT}/healthz" >/dev/null 2>&1; then
    echo "Service is up (attempt ${i})."
    break
  fi
  sleep 2
done
if ! curl -sf "http://localhost:${HTTP_PORT}/healthz" >/dev/null 2>&1; then
  echo "::error::Service did not become healthy in 60s"
  exit 1
fi
echo "::endgroup::"

# ── 3. Functional checks ─────────────────────────────────────────────────────
echo "::group::HTTP smoke checks"
ERRORS=0

check() {
  local desc="$1"
  local expected_status="$2"
  shift 2
  local actual_status
  actual_status=$(curl -s -o /dev/null -w "%{http_code}" "$@")
  if [ "${actual_status}" = "${expected_status}" ]; then
    echo "  PASS [${actual_status}]: ${desc}"
  else
    echo "  FAIL [${actual_status} != ${expected_status}]: ${desc}" >&2
    ERRORS=$((ERRORS + 1))
  fi
}

BASE="http://localhost:${HTTP_PORT}"
INTERNAL="http://localhost:${INTERNAL_PORT}"
METRICS="http://localhost:${METRICS_PORT}"
TENANT="00000000-0000-0000-0000-000000000001"

# Liveness / readiness
check "/healthz returns 200"                200 "${BASE}/healthz"
readyz_code=$(curl -s -o /dev/null -w "%{http_code}" "${BASE}/readyz")
if [ "${readyz_code}" = "200" ] || [ "${readyz_code}" = "503" ]; then
  echo "  PASS [${readyz_code}]: /readyz returns 200 or 503"
else
  echo "  FAIL [${readyz_code} not in {200,503}]: /readyz returns 200 or 503" >&2
  ERRORS=$((ERRORS + 1))
fi

# Metrics endpoint
check "/metrics returns 200"               200 "${METRICS}/metrics"

# Public API — unauthenticated → 401
check "GM-1 GET dept-roles → 401 (no auth)"  401 \
  "${BASE}/api/v1/tenants/${TENANT}/group-mappings/department-roles"

check "GM-3 GET departments → 401 (no auth)" 401 \
  "${BASE}/api/v1/tenants/${TENANT}/group-mappings/departments"

check "GM-6 GET tenant-roles → 401 (no auth)" 401 \
  "${BASE}/api/v1/tenants/${TENANT}/group-mappings/tenant-roles"

# Wrong method → 405
check "DELETE on GM-1 → 405"               405 \
  -X DELETE "${BASE}/api/v1/tenants/${TENANT}/group-mappings/department-roles" \
  -H "X-Tenant-Id: ${TENANT}" -H "X-User-Id: ${TENANT}" -H "X-Tenant-Roles: tenant_admin"

# Internal GM-I1 — Content-Type required
gmi1_code=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "${INTERNAL}/internal/tenants/${TENANT}/group-resolution" \
  -H "Content-Type: application/json")
if [ "${gmi1_code}" = "400" ] || [ "${gmi1_code}" = "401" ]; then
  echo "  PASS [${gmi1_code}]: GM-I1 POST without body → 400/401"
else
  echo "  FAIL [${gmi1_code} not in {400,401}]: GM-I1 POST without body → 400/401" >&2
  ERRORS=$((ERRORS + 1))
fi

# Internal port must not serve the public API
check "Public API on internal port → 404"  404 \
  "${INTERNAL}/api/v1/tenants/${TENANT}/group-mappings/department-roles"

# HTTP port must not serve internal routes
check "Internal route on public port → 404" 404 \
  "${BASE}/internal/tenants/${TENANT}/group-resolution"

# Docs surface (enabled in development)
check "/docs returns 200"                  200 "${BASE}/docs"
check "/asyncapi.yaml returns 200"         200 "${BASE}/asyncapi.yaml"

echo "::endgroup::"

if [[ "${ERRORS}" -gt 0 ]]; then
  echo "::error::${ERRORS} smoke check(s) failed"
  exit 1
fi
echo "All smoke HTTP checks passed."
