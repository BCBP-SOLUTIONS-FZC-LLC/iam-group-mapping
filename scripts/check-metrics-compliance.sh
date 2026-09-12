#!/usr/bin/env bash
# check-metrics-compliance.sh — validates custom Prometheus metric names in
# internal/observability/metrics.go against the Enterprise Platform
# Observability Standard.
#
# Rules enforced:
#   1. Canonical metric names must use the Tier-3 prefix iam_group_mapping_*.
#   2. Legacy (deprecated) metrics use group_mapping_* and are permitted only
#      during the backward-compat dual-emit period — each must have "DEPRECATED"
#      in its Help string.
#   3. Counter metrics must end with _total.
#   4. Histogram metrics must end with _seconds (none in this service today,
#      but validated defensively).
#   5. Variable metric labels must not include high-cardinality identifiers
#      (tenant_id, user_id, email, request_id, event_id, session_id).
#
# Exit 0 = all checks pass; exit 1 = one or more violations found.
# Compatible with bash 3.2+ (macOS default).

set -euo pipefail

METRICS_FILE="${METRICS_FILE:-internal/observability/metrics.go}"
ERRORS=0

fail() { printf 'FAIL  %s\n' "$*" >&2; ERRORS=$((ERRORS + 1)); }
ok()   { printf 'ok    %s\n' "$*"; }

echo "Enterprise Platform Observability Standard: metric compliance check"
echo "File: $METRICS_FILE"
echo ""

if [ ! -f "$METRICS_FILE" ]; then
    fail "$METRICS_FILE not found — run from the repo root"
    exit 1
fi

# ---------------------------------------------------------------------------
# Extract all metric Name: "..." values from the file.
# ---------------------------------------------------------------------------
ALL_NAMES=$(grep -oE 'Name:[[:space:]]+"[a-z_]+"' "$METRICS_FILE" \
    | grep -oE '"[a-z_]+"' \
    | tr -d '"')

if [ -z "$ALL_NAMES" ]; then
    fail "no metric Name: fields found in $METRICS_FILE — file may have changed structure"
    exit 1
fi

COUNT=$(echo "$ALL_NAMES" | wc -l | tr -d ' ')
echo "Discovered $COUNT metric name(s):"
echo "$ALL_NAMES" | sed 's/^/  /'
echo ""

# ---------------------------------------------------------------------------
# Rule 1: Namespace classification.
# ---------------------------------------------------------------------------
echo "[Rule 1] Namespace classification (Tier-3 canonical: iam_group_mapping_*):"
while IFS= read -r name; do
    [ -z "$name" ] && continue
    if echo "$name" | grep -qE '^iam_group_mapping_'; then
        ok "$name — Tier-3 canonical"
    elif echo "$name" | grep -qE '^group_mapping_'; then
        # Legacy metrics must carry "DEPRECATED" in their Help string.
        if grep -A3 "\"$name\"" "$METRICS_FILE" | grep -q 'DEPRECATED'; then
            ok "$name — legacy deprecated (dual-emit, scheduled for removal)"
        else
            fail "$name — legacy group_mapping_* metric missing DEPRECATED in Help string"
        fi
    else
        fail "$name — unknown namespace (expected iam_group_mapping_* canonical or group_mapping_* legacy)"
    fi
done <<EOF
$ALL_NAMES
EOF

# ---------------------------------------------------------------------------
# Rule 2: Counter suffix (_total).
# ---------------------------------------------------------------------------
echo ""
echo "[Rule 2] Counter suffix (_total):"
COUNTER_NAMES=$(awk '/NewCounterVec/{found=1} found && /Name:/{print; found=0}' "$METRICS_FILE" \
    | grep -oE '"[a-z_]+"' | tr -d '"')

if [ -z "$COUNTER_NAMES" ]; then
    ok "no CounterVec metrics found (unexpected — verify file structure)"
else
    while IFS= read -r name; do
        [ -z "$name" ] && continue
        if echo "$name" | grep -qE '_total$'; then
            ok "$name ends in _total"
        else
            fail "$name — counter metric must end in _total"
        fi
    done <<EOF
$COUNTER_NAMES
EOF
fi

# ---------------------------------------------------------------------------
# Rule 3: Histogram suffix (_seconds).
# ---------------------------------------------------------------------------
echo ""
echo "[Rule 3] Histogram suffix (_seconds):"
HISTO_NAMES=$(awk '/NewHistogramVec|NewSummaryVec/{found=1} found && /Name:/{print; found=0}' "$METRICS_FILE" \
    | grep -oE '"[a-z_]+"' | tr -d '"' || true)

if [ -z "$HISTO_NAMES" ]; then
    ok "no histogram/summary metrics registered (HTTP histograms are platform-gincommon's)"
else
    while IFS= read -r name; do
        [ -z "$name" ] && continue
        if echo "$name" | grep -qE '_seconds$'; then
            ok "$name ends in _seconds"
        else
            fail "$name — histogram/summary metric must end in _seconds"
        fi
    done <<EOF
$HISTO_NAMES
EOF
fi

# ---------------------------------------------------------------------------
# Rule 4: No high-cardinality variable labels.
# ---------------------------------------------------------------------------
echo ""
echo "[Rule 4] High-cardinality label prohibition:"
HC_FOUND=$(grep -nE '"(tenant_id|user_id|email|request_id|event_id|session_id)"' "$METRICS_FILE" \
    | grep -vE '^\s*//' \
    | grep -vE 'LogField[A-Z]' \
    | grep -vE '(CacheKey|const )' \
    || true)

if [ -n "$HC_FOUND" ]; then
    fail "high-cardinality label(s) found in metric label lists:"
    echo "$HC_FOUND" | sed 's/^/    /'
else
    ok "no high-cardinality labels in metric label lists"
fi

# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------
echo ""
if [ "$ERRORS" -gt 0 ]; then
    echo "FAIL: $ERRORS compliance violation(s). Fix before merging." >&2
    exit 1
fi
echo "PASS: all metrics comply with the Enterprise Platform Observability Standard."
