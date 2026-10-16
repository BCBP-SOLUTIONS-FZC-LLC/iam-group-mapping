#!/usr/bin/env bash
# Runs platform-gincommon's metricslint (the Enterprise Platform Observability
# Standard's own linter, version pinned by go.mod) against this service.
#
#   1. check: a real /metrics scrape from the production wiring
#      (TestMetricsContract_ScrapeMatchesInventory, cmd/group-mapping: the
#      gincommon config, initMetrics, and one sample on every business
#      collector, so every label set is validated).
#   2. refs:  alert rules, recording rules, dashboards and the HPA under
#      deploy/ and docs/ — legacy or unregistered metric names.
#
# Complements .github/scripts/check-metrics-standard.py (make metrics-check),
# which checks the same files against this service's own inventory.
#
set -euo pipefail

# Proposed library entries warn instead of failing (metricslint's default,
# non-strict mode); this list is what -strict would exempt.
ALLOW_PROPOSED_OWNERS="platform-gincommon,platform-events,platform-pgcommon"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

go build -o "$work/metricslint" github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/cmd/metricslint

METRICS_SCRAPE_OUT="$work/scrape.txt" \
  go test ./cmd/group-mapping/ -count=1 -run '^TestMetricsContract_ScrapeMatchesInventory$' >/dev/null

set +e
"$work/metricslint" check -allow-proposed-owner "$ALLOW_PROPOSED_OWNERS" "$work/scrape.txt" >"$work/check.txt" 2>&1
check_rc=$?
set -e
cat "$work/check.txt"
if [ "$check_rc" -gt 1 ]; then
  echo "metricslint check: usage or I/O error (exit $check_rc)" >&2
  exit "$check_rc"
fi

if [ "$check_rc" -ne 0 ]; then
  echo "::error::metricslint check found violations of the observability standard (see above)."
  exit 1
fi
echo "metricslint check passed."

"$work/metricslint" refs deploy docs
echo "metricslint refs passed."
