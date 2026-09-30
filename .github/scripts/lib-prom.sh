#!/usr/bin/env bash
# Shared helpers for release.yml's deploy-gate scripts (health-baseline.sh,
# health-gate.sh). Source it; it defines functions only.
#
# Requires: PROM_URL, NAMESPACE (release namespace).

# Release-scoped selectors. job = the scraped Service name = the release
# fullname ("group-mapping"); non-probe = every route except kubelet probes.
# shellcheck disable=SC2034  # used by the sourcing scripts
SEL="job=\"group-mapping\",namespace=\"${NAMESPACE}\""
# shellcheck disable=SC2034
NOPROBE="route!~\"/healthz|/readyz\""
# 4xx on the public port for routes the public engine does not serve: an
# unmatched route ("unknown") or anything under /internal other than the
# real GM-I1 route template (which only exists on the internal port). A spike
# here after a deploy means callers still send GM-I1 to :8080.
# shellcheck disable=SC2034
MISROUTED="status_class=\"4xx\",route=~\"unknown|/internal.*\",route!=\"/internal/tenants/:id/group-resolution\""

# prom_value <query> → prints the first sample's value, or "" when the result
# vector is empty. Returns 1 on any query failure (HTTP error, non-success).
prom_value() {
  local resp
  resp=$(curl -sf --max-time 30 "${PROM_URL}/api/v1/query" --data-urlencode "query=$1") || return 1
  [ "$(jq -r '.status // empty' <<<"$resp")" = "success" ] || return 1
  jq -r '.data.result[0].value[1] // empty' <<<"$resp"
}

# num <value> → the value, or 0 for "" / NaN / ±Inf, so every comparison
# below is on a finite number (guards 0/0 and x/0 results).
num() {
  case "${1:-}" in
    "" | NaN | nan | +Inf | -Inf | Inf) echo 0 ;;
    *) echo "$1" ;;
  esac
}

# gt <a> <b> → exit 0 when a > b (floating point).
gt() { awk -v a="$(num "$1")" -v b="$(num "$2")" 'BEGIN{exit !(a+0 > b+0)}'; }

# ge <a> <b> → exit 0 when a >= b (floating point).
ge() { awk -v a="$(num "$1")" -v b="$(num "$2")" 'BEGIN{exit !(a+0 >= b+0)}'; }

# ratio <num> <den> → num/den, or 0 when den is not > 0.
ratio() {
  awk -v n="$(num "$1")" -v d="$(num "$2")" 'BEGIN{ if (d+0 > 0) printf "%.6f", n/d; else print 0 }'
}

# mul <a> <b> → a*b.
mul() { awk -v a="$(num "$1")" -v b="$(num "$2")" 'BEGIN{printf "%.6f", a*b}'; }
