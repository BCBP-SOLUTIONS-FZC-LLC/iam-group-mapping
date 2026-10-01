#!/usr/bin/env bash
# release.yml deploy-gate — post-deploy health gate (2-minute window after
# the rollout). Any failed check rolls the release back
# (release-rollback.sh) and fails the job.
#
# Metric: platform-gincommon's platform_http_requests_total{route,status_class}
# (metric_status: proposed — awaiting registry ratification)
# (status bucketed 2xx/4xx/5xx; route = gin FullPath, "unknown" when
# unmatched). job="group-mapping" = the scraped Service = the release
# fullname. Checks, in order:
#   1. ALL requests incl. probes — kubelet probes guarantee a non-zero count,
#      so an empty result means scraping/selector is broken → roll back.
#   2. Traffic drop — the pre-deploy baseline (health-baseline.sh, 10m before
#      the upgrade) predicted >= MIN_EXPECTED non-probe requests (or GM-I1
#      calls) in the window, but none arrived → callers can no longer reach
#      the new pods → roll back. A baseline too small to predict that many is
#      not evidence; it falls through to the quiet-deploy warning below.
#   3. Istio — only when istio_requests_total exists for the workload: > 1%
#      sidecar-originated 403 (istio 403 − app 4xx) / flagged 503 at the destination sidecar (AuthorizationPolicy / mTLS
#      mismatch rejecting callers before the app sees them) → roll back.
#      Evaluated before the no-traffic exit, since a sidecar that denies
#      everything is exactly what leaves the app with no traffic.
#   4. No non-probe traffic (and none expected) → pass with a ::warning::
#      (first install / quiet deploy): the ratios below would be 0/0.
#   5. 5xx ratio over non-probe traffic > 1% → roll back.
#   6. Misrouted 4xx — unmatched or /internal* routes on the public port
#      (callers still sending GM-I1 to :8080): >= MIN_EXPECTED requests, > 1%
#      of traffic, and more than twice the pre-deploy rate → roll back.
# Every division is guarded (lib-prom.sh ratio/num); any failed Prometheus
# query rolls back.
#
# Env: PROM_URL, NAMESPACE, SKIP_GATE, ALLOW_NO_PROM, PRE_BASELINE_OK, PRE_TRAFFIC_RATE,
# PRE_RESOLUTION_RATE, PRE_MISROUTED_RATE.
set -euo pipefail
here=$(dirname "$0")
# shellcheck source-path=SCRIPTDIR source=lib-prom.sh
. "$here/lib-prom.sh"

WINDOW_S=120
MIN_EXPECTED=5

# An explicit skip wins whether or not PROMETHEUS_URL is set: the documented
# use is "Prometheus unreachable from CI", where the URL IS set and the first
# query would otherwise fail and roll production back.
if [ "${SKIP_GATE:-false}" = "true" ]; then
  echo "::warning title=HEALTH GATE SKIPPED::The post-deploy health gate was explicitly skipped (skip_health_gate input) — this release was deployed WITHOUT any post-deploy error-rate verification."
  exit 0
fi
if [ -z "${PROM_URL:-}" ]; then
  if [ "${ALLOW_NO_PROM:-false}" = "true" ]; then
    echo "::warning title=HEALTH GATE SKIPPED::PROMETHEUS_URL is not set and ALLOW_SKIP_HEALTH_GATE=true — this release was deployed WITHOUT any post-deploy error-rate verification."
    exit 0
  fi
  echo "::error::PROMETHEUS_URL repo variable is not set — the post-deploy health gate cannot run. Set it, or explicitly skip (skip_health_gate input / ALLOW_SKIP_HEALTH_GATE=true var)."
  exit 1
fi

# fail <message> — runs in the main shell only (never inside $(...), where
# its output would be captured and its exit would not stop the script).
fail() {
  echo "::error::$1 — rolling back"
  bash "$here/release-rollback.sh"
  exit 1
}
QFAIL="Prometheus query failed — cannot verify the release"

# Sleep AFTER confirming Prometheus is configured so the window only runs
# when there is actually something to measure.
# GATE_SLEEP_S overrides the wait only (local testing); the queries still
# use the 2m window.
sleep "${GATE_SLEEP_S:-$WINDOW_S}"

W="[2m]"
ALL=$(prom_value "sum(increase(platform_http_requests_total{${SEL}}${W}))") || fail "$QFAIL"
if ! gt "$ALL" 0; then
  fail "Prometheus has no platform_http_requests_total data for ${SEL} (not even probes) — scraping is broken or the selector is wrong"
fi

TRAFFIC=$(prom_value "sum(increase(platform_http_requests_total{${SEL},${NOPROBE}}${W}))") || fail "$QFAIL"
TRAFFIC=$(num "$TRAFFIC")
RESOLUTION=$(prom_value "sum(increase(iam_group_mapping_resolution_calls_total{${SEL}}${W}))") || fail "$QFAIL"
RESOLUTION=$(num "$RESOLUTION")

# 2. Traffic drop against the pre-deploy baseline.
if [ "${PRE_BASELINE_OK:-false}" = "true" ]; then
  exp_traffic=$(mul "${PRE_TRAFFIC_RATE:-0}" "$WINDOW_S")
  exp_res=$(mul "${PRE_RESOLUTION_RATE:-0}" "$WINDOW_S")
  echo "expected from baseline: non-probe≈${exp_traffic}, gm-i1≈${exp_res}; observed: non-probe=${TRAFFIC}, gm-i1=${RESOLUTION}"
  if ! ge "$exp_traffic" "$MIN_EXPECTED" && ! ge "$exp_res" "$MIN_EXPECTED"; then
    echo "Baseline too small to predict traffic in a 2-minute window — no traffic-drop check."
  fi
  if ge "$exp_traffic" "$MIN_EXPECTED" && ! gt "$TRAFFIC" 0; then
    fail "Traffic stopped: ~${exp_traffic} non-probe requests expected in the window from the pre-deploy rate (${PRE_TRAFFIC_RATE}/s), none arrived — callers cannot reach the new pods"
  fi
  if ge "$exp_res" "$MIN_EXPECTED" && ! gt "$RESOLUTION" 0; then
    fail "GM-I1 stopped: ~${exp_res} group-resolution calls expected from the pre-deploy rate (${PRE_RESOLUTION_RATE}/s), none arrived — GM-I1 callers cannot reach the internal port"
  fi
else
  echo "::warning::No pre-deploy baseline — the traffic-drop check is skipped."
fi

# 3. Istio sidecar rejections (only if Istio telemetry exists for us).
ISTIO_SEL="destination_workload=\"group-mapping\",destination_workload_namespace=\"${NAMESPACE}\",reporter=\"destination\""
ISTIO_TOTAL=$(prom_value "sum(increase(istio_requests_total{${ISTIO_SEL}}${W}))") || fail "$QFAIL"
if [ -z "$ISTIO_TOTAL" ]; then
  echo "No istio_requests_total for the workload — sidecar rejection check skipped."
else
  # Only responses Envoy itself produced. At reporter="destination",
  # response_code is otherwise the app's own status, and the app returns 403
  # by design (RBAC, tenant mismatch, GM-5 owner guard), so a raw 403 count
  # rolled back healthy releases under admin traffic.
  #  - 403: an AuthorizationPolicy denial is a local reply with
  #    response_flags="-" (Envoy has no RBAC response flag; the only marker,
  #    response_code_details, is not a metric label). A denied request never
  #    reaches the app, so sidecar 403s >= istio 403s − the app's own 4xx:
  #    that lower bound (clamped at 0) is what is counted.
  #  - 503: only with a response flag (UF/UH/NR/URX… — upstream, mTLS or
  #    route failure), which the app's own 503s never carry.
  ISTIO_BAD=$(prom_value "clamp_min((sum(increase(istio_requests_total{${ISTIO_SEL},response_code=\"403\"}${W})) or vector(0)) - (sum(increase(platform_http_requests_total{${SEL},status_class=\"4xx\"}${W})) or vector(0)), 0) + (sum(increase(istio_requests_total{${ISTIO_SEL},response_code=\"503\",response_flags!=\"-\"}${W})) or vector(0))") || fail "$QFAIL"
  ISTIO_BAD=$(num "$ISTIO_BAD")
  ISTIO_RATIO=$(ratio "$ISTIO_BAD" "$ISTIO_TOTAL")
  echo "istio (destination): requests=${ISTIO_TOTAL}, sidecar-originated 403 (lower bound) + flagged 503=${ISTIO_BAD} (${ISTIO_RATIO})"
  if ge "$ISTIO_BAD" "$MIN_EXPECTED" && gt "$ISTIO_RATIO" 0.01; then
    fail "Istio sidecar itself returned 403 (policy denial) / flagged 503 for ${ISTIO_RATIO} of requests (${ISTIO_BAD}/${ISTIO_TOTAL}) — AuthorizationPolicy/mTLS is rejecting callers"
  fi
fi

# 4. Quiet deploy.
if ! gt "$TRAFFIC" 0; then
  echo "::warning title=Health gate: no traffic::No non-probe requests reached ${SEL} in the 2-minute window (scraping works: ${ALL} probe/other requests seen), and the pre-deploy baseline did not predict any — the error ratios are undefined, so the gate passes without measuring. Watch the GroupMapping* alerts."
  exit 0
fi

# 5. 5xx ratio.
ERR5=$(prom_value "sum(increase(platform_http_requests_total{${SEL},status_class=\"5xx\",${NOPROBE}}${W})) or vector(0)") || fail "$QFAIL"
ERR5=$(num "$ERR5")
RATE5=$(ratio "$ERR5" "$TRAFFIC")
echo "non-probe requests: ${TRAFFIC}; 5xx: ${ERR5} (${RATE5})"
# A minimum count, like every other check: in a quiet window a single
# legitimate dependency 503 (catalog_service_unavailable, db_unavailable)
# would otherwise be a 33% rate over 3 requests and roll production back.
if ge "$ERR5" "$MIN_EXPECTED" && gt "$RATE5" 0.01; then
  fail "5xx rate ${RATE5} (${ERR5} errors) exceeds the 1% threshold"
fi

# 6. Misrouted 4xx spike.
MIS=$(prom_value "sum(increase(platform_http_requests_total{${SEL},${MISROUTED}}${W})) or vector(0)") || fail "$QFAIL"
MIS=$(num "$MIS")
MIS_RATIO=$(ratio "$MIS" "$TRAFFIC")
MIS_RATE=$(ratio "$MIS" "$WINDOW_S")
PRE_MIS=$(num "${PRE_MISROUTED_RATE:-0}")
echo "misrouted 4xx (unknown|/internal* on the public port): ${MIS} (${MIS_RATIO} of traffic; ${MIS_RATE}/s vs ${PRE_MIS}/s before)"
if ge "$MIS" "$MIN_EXPECTED" && gt "$MIS_RATIO" 0.01 && gt "$MIS_RATE" "$(mul "$PRE_MIS" 2)"; then
  fail "4xx on unmatched//internal* routes spiked to ${MIS} (${MIS_RATIO} of traffic, >2x the pre-deploy rate) — callers are still sending GM-I1 to the public port (:8080) instead of the internal port"
fi

echo "Health gate passed — 5xx rate ${RATE5} below 1% over ${TRAFFIC} requests"
