#!/usr/bin/env bash
# release.yml deploy-gate — capture the PRE-deploy traffic baseline, before
# `helm upgrade`, so health-gate.sh can tell "no traffic because the service
# is quiet" apart from "no traffic because callers can no longer reach the
# new pods".
#
# Writes to $GITHUB_ENV (per-second rates over the 10 minutes before the
# upgrade; 0 on a first install / no series):
#   PRE_TRAFFIC_RATE     non-probe platform_http_requests_total
#   PRE_RESOLUTION_RATE  iam_group_mapping_resolution_calls_total (GM-I1)
#   PRE_MISROUTED_RATE   4xx on unmatched / /internal* public-port routes
#   PRE_BASELINE_OK      true once captured
#
# Env: PROM_URL (empty → nothing to capture; health-gate.sh decides whether
# that is allowed), SKIP_GATE, NAMESPACE, GITHUB_ENV.
set -euo pipefail
here=$(dirname "$0")
# shellcheck source-path=SCRIPTDIR source=lib-prom.sh
. "$here/lib-prom.sh"

if [ -z "${PROM_URL:-}" ]; then
  echo "PROMETHEUS_URL not set — no pre-deploy baseline captured."
  echo "PRE_BASELINE_OK=false" >> "$GITHUB_ENV"
  exit 0
fi

# A failed query here fails the job BEFORE anything is deployed — nothing to
# roll back, and the post-deploy gate could not run against this Prometheus
# anyway.
qfail() {
  if [ "${SKIP_GATE:-false}" = "true" ]; then
    echo "::warning::Prometheus query failed while capturing the pre-deploy baseline (${PROM_URL}); the health gate is explicitly skipped, so deploying without a baseline."
    echo "PRE_BASELINE_OK=false" >> "$GITHUB_ENV"
    exit 0
  fi
  echo "::error::Prometheus query failed while capturing the pre-deploy baseline (${PROM_URL}) — refusing to deploy a release the health gate could not verify (or explicitly skip the gate)."
  exit 1
}

traffic=$(prom_value "sum(rate(platform_http_requests_total{${SEL},${NOPROBE}}[10m]))") || qfail
# The release being replaced may predate the observability-standard rename
# and emit only the legacy (un-prefixed) name, so fall back to that.
resolution=$(prom_value "sum(rate(iam_group_mapping_resolution_calls_total{${SEL}}[10m])) or sum(rate(group_mapping_resolution_calls_total{${SEL}}[10m]))") || qfail # compat-fallback: drop the legacy half at the sunset
# shellcheck disable=SC2153  # MISROUTED comes from lib-prom.sh
misrouted=$(prom_value "sum(rate(platform_http_requests_total{${SEL},${MISROUTED}}[10m]))") || qfail
traffic=$(num "$traffic"); resolution=$(num "$resolution"); misrouted=$(num "$misrouted")

{
  echo "PRE_TRAFFIC_RATE=${traffic}"
  echo "PRE_RESOLUTION_RATE=${resolution}"
  echo "PRE_MISROUTED_RATE=${misrouted}"
  echo "PRE_BASELINE_OK=true"
} >> "$GITHUB_ENV"
echo "pre-deploy baseline (req/s over 10m): non-probe=${traffic} gm-i1=${resolution} misrouted-4xx=${misrouted}"
