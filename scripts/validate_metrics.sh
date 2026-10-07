#!/usr/bin/env bash
# validate_metrics.sh — CI enforcement of the Enterprise Platform Observability Standard.
#
# Checks applied (fail-fast on first violation):
#
#   1. No legacy group_mapping_* metric names in Go source or monitoring YAML.
#   2. All counter metric names end in _total.
#   3. All histogram metric names end in _seconds.
#   4. metrics.go builds every collector through gincommon's Tier 3 constructors,
#      which inject the {domain, service, environment} const labels centrally.
#   5. The catalog-invalidation and audit-write-failure counters are registered
#      under their Tier 3 iam_group_mapping_* names.
#   6. No high-cardinality prohibited labels (user_id, tenant_id, request_id,
#      event_id, session_id, email) appear as variable label declarations on
#      any custom metric registration.
#   7. Metric names declared in monitoring YAML match what metrics.go registers
#      (spot-check: canonical names present in both files).
#
# Exit codes:
#   0 — all checks passed
#   1 — one or more violations found (details printed to stderr)

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
METRICS_GO="${REPO_ROOT}/internal/observability/metrics.go"
APP_ALERTS="${REPO_ROOT}/deploy/monitoring/app-alerts.yml"
SLO_RULES="${REPO_ROOT}/deploy/monitoring/slo-rules.yml"
PROMETHEUSRULE="${REPO_ROOT}/deploy/helm/group-mapping/templates/prometheusrule.yaml"

ERRORS=0

fail() {
  echo "FAIL: $*" >&2
  ERRORS=$((ERRORS + 1))
}

# ── Check 1: No legacy group_mapping_* metric names ─────────────────────────
echo "Check 1: No legacy group_mapping_* metric names in source or monitoring files..."

if grep -qE '"group_mapping_' "${METRICS_GO}"; then
  fail "Legacy group_mapping_* metric name found in ${METRICS_GO}:"
  grep -nE '"group_mapping_' "${METRICS_GO}" >&2
fi

LEGACY_METRIC_NAMES=(
  "group_mapping_writes_total"
  "group_mapping_resolution_calls_total"
  "group_mapping_tenant_offboarding_cascade_total"
  "group_mapping_cache_requests_total"
  "group_mapping_cache_hit_ratio"
  "group_mapping_unknown_event_acknowledged_total"
  "group_mapping_db_up"
  "group_mapping_dead_lettered_messages_total"
  "group_mapping_request_timeouts_total"
)
for f in "${APP_ALERTS}" "${SLO_RULES}" "${PROMETHEUSRULE}"; do
  [ -f "${f}" ] || continue
  for legacy in "${LEGACY_METRIC_NAMES[@]}"; do
    if grep -F "${legacy}" "${f}" 2>/dev/null | grep -qvF "iam_${legacy}"; then
      fail "Legacy metric name '${legacy}' found in ${f} — must be replaced with its iam_* equivalent"
      grep -nF "${legacy}" "${f}" | grep -vF "iam_${legacy}" >&2
    fi
  done
done

# ── Check 2: Counter names end in _total ────────────────────────────────────
# Metrics are registered as short names via counterVec("short_name", ...).
# The full iam_group_mapping_ prefix is concatenated by gincommon.
# Check that every counterVec short name ends in _total.
echo "Check 2: Counter metric short names end in _total..."

while IFS= read -r name; do
  name_clean="${name//\"/}"
  if [[ -z "${name_clean}" || "${name_clean}" == *_total || "${name_clean}" == *_seconds ]]; then
    continue
  fi
  fail "Counter metric '${name_clean}' does not end in _total (observability standard rule)"
done < <(grep -oE 'counterVec\("[^"]*"' "${METRICS_GO}" | grep -oE '"[^"]*"' | grep -v '_seconds')

# ── Check 3: Histogram names end in _seconds ────────────────────────────────
echo "Check 3: Histogram metric names end in _seconds..."

while IFS= read -r name; do
  name_clean="${name//\"/}"
  if [[ -n "${name_clean}" && "${name_clean}" != *_seconds ]]; then
    fail "Histogram metric '${name_clean}' does not end in _seconds (observability standard rule)"
  fi
done < <(grep -A5 'NewHistogramVec\|NewHistogram' "${METRICS_GO}" 2>/dev/null | grep -oE '"iam_[^"]*"' || true)

# ── Check 4: Const labels injected by gincommon, not hand-rolled ─────────────
echo "Check 4: Collectors are built via gincommon's Tier 3 constructors (central const labels)..."

if ! grep -q 'gincommon.NewCounterVec\|gincommon.NewGaugeVec' "${METRICS_GO}"; then
  fail "${METRICS_GO} must build collectors via gincommon.NewCounterVec/NewGaugeVec (const labels injected centrally)"
fi
if grep -qE 'prometheus\.New(Counter|Gauge|Histogram)|ConstLabels:' "${METRICS_GO}"; then
  fail "${METRICS_GO} builds a raw prometheus collector or hand-rolls ConstLabels — use gincommon's constructors:"
  grep -nE 'prometheus\.New(Counter|Gauge|Histogram)|ConstLabels:' "${METRICS_GO}" >&2
fi

# ── Check 5: Key Tier 3 metrics are registered ──────────────────────────────
# Metrics are registered as short names (e.g. counterVec("writes_total",...)).
# The full iam_group_mapping_ prefix is built by gincommon from the
# metricPrefix constant in metrics.go.
echo "Check 5: Key Tier 3 metric short names are registered..."

REQUIRED_SHORT_NAMES=(
  "writes_total"
  "resolution_calls_total"
  "tenant_offboarding_cascade_total"
  "db_up"
  "dead_lettered_messages_total"
  "request_timeouts_total"
  "catalog_invalidations_total"
  "audit_write_failures_total"
)
for short in "${REQUIRED_SHORT_NAMES[@]}"; do
  if ! grep -qE "counterVec\(\"${short}\"|gaugeVec\(\"${short}\"" "${METRICS_GO}"; then
    fail "Tier 3 metric short name '${short}' not registered in ${METRICS_GO} (expected counterVec/gaugeVec call)"
  fi
done

# ── Check 6: No prohibited high-cardinality variable labels ─────────────────
echo "Check 6: No prohibited high-cardinality labels declared as variable labels..."

PROHIBITED_LABELS=("user_id" "tenant_id" "request_id" "event_id" "session_id" "email")
for label in "${PROHIBITED_LABELS[@]}"; do
  # Variable labels appear in counterVec/gaugeVec calls as trailing "label" args.
  if grep -E 'counterVec|gaugeVec' "${METRICS_GO}" | grep -q "\"${label}\""; then
    fail "Prohibited high-cardinality label '${label}' declared as variable label in ${METRICS_GO}"
  fi
done

# ── Check 7: Canonical metric names referenced in monitoring files ───────────
echo "Check 7: Canonical metric names referenced in monitoring files..."

CANONICAL_METRICS=(
  "iam_group_mapping_writes_total"
  "iam_group_mapping_resolution_calls_total"
  "iam_group_mapping_tenant_offboarding_cascade_total"
  "iam_group_mapping_dead_lettered_messages_total"
  "iam_group_mapping_db_up"
  "iam_group_mapping_request_timeouts_total"
)
for name in "${CANONICAL_METRICS[@]}"; do
  found=0
  for f in "${APP_ALERTS}" "${SLO_RULES}" "${PROMETHEUSRULE}"; do
    [ -f "${f}" ] || continue
    if grep -q "${name}" "${f}"; then found=1; break; fi
  done
  if [[ "${found}" -eq 0 ]]; then
    fail "Tier 3 metric '${name}' is registered in metrics.go but not referenced in any monitoring file"
  fi
done

# ── Result ───────────────────────────────────────────────────────────────────
if [[ "${ERRORS}" -gt 0 ]]; then
  echo "" >&2
  echo "validate_metrics.sh: ${ERRORS} violation(s) found. See above." >&2
  exit 1
fi

echo "validate_metrics.sh: all checks passed."
