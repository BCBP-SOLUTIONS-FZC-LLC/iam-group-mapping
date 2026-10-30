#!/usr/bin/env bash
# PreToolUse guard (Edit|Write|MultiEdit): blocks edits that CI would reject
# later. Exit 2 = block; stderr is fed back to Claude as the reason.
#   1. .env — local secrets/config; edit .env.example instead.
#   2. MIG-1 — a migration already on origin/main is never edited; schema
#      changes go in a new, additive NNNNNN_<name>.{up,down}.sql.
#   3. RLS-6 — a non-LOCAL `SET app.tenant_id` (validate-quality.yml gate).
#   4. check-database-access — database/sql, pgxpool.New*/Connect,
#      pgx.Connect in production Go (all DB access goes through platform-pgcommon).
#   5. check-no-sqs-sdk — the AWS SNS/SQS SDK imported outside
#      cmd/group-mapping/ (consumer wiring only belongs in the composition root).
#   6. check-no-outbox — outbox.Enqueue anywhere in production code
#      (this service publishes zero events — there is no outbox and no publisher).
#   7. arch-lint — internal/core/* importing an adapter (service imports
#      internal/observability, domain, port only — no adapter packages).
#   8. GM-D3 — caching the JIT resolve result (ResolveGroups must never be cached).
# Only the text being written is checked (Write content, Edit new_string).
# Fails closed: any unexpected error (missing jq, bad JSON) blocks the edit.
# Best-effort only — file changes made via Bash are not seen; CI is the gate.
set -euo pipefail
trap 'echo "guard-invariants.sh failed unexpectedly (line $LINENO); edit blocked. Install jq or fix the hook." >&2; exit 2' ERR

command -v jq >/dev/null || { echo "guard-invariants.sh needs jq (brew install jq); edit blocked." >&2; exit 2; }

input=$(cat)
file=$(jq -r '.tool_input.file_path // empty' <<<"$input")
[ -z "$file" ] && exit 0

case "$file" in /*) ;; *) file="${CLAUDE_PROJECT_DIR:-$PWD}/$file" ;; esac
dir=$(dirname "$file")
while [ ! -d "$dir" ]; do dir=$(dirname "$dir"); done
file="$(cd "$dir" && pwd -P)${file#"$dir"}"
path="/${file#/}"
base=$(basename "$path")

content=$(jq -r '[.tool_input.content, .tool_input.new_string, (.tool_input.edits // [] | .[].new_string)] | map(select(. != null)) | join("\n")' <<<"$input")

block() { echo "Blocked ($1): $2" >&2; exit 2; }

# 1. .env
[[ "$base" == ".env" ]] && block ".env" ".env holds local config/secrets and is not edited by Claude. Edit .env.example instead, or ask the user to change .env."

# 2. MIG-1: a migration that exists on origin/main is immutable.
if [[ "$path" == */internal/adapter/outbound/postgres/migrations/*.sql ]]; then
  if top=$(git -C "$dir" rev-parse --show-toplevel 2>/dev/null); then
    top=$(cd "$top" && pwd -P)
    rel="${file#"$top"/}"
    if git -C "$top" cat-file -e "origin/main:$rel" 2>/dev/null; then
      block "MIG-1" "$base is already on main; migrations are additive only. Add a new NNNNNN_<name>.{up,down}.sql (next number after the highest in the directory) instead of changing it."
    fi
  fi
fi

is_prod_go=false
if [[ "$path" == *.go && "$path" != *_test.go && ( "$path" == */cmd/* || "$path" == */internal/* ) && "$path" != */test/* ]]; then
  is_prod_go=true
fi

# 3. RLS-6: non-LOCAL SET app.tenant_id (same regex as validate-quality.yml).
if [[ ( "$path" == *.go || "$path" == *.sql ) && ( "$path" == */cmd/* || "$path" == */internal/* ) ]] \
  && grep -E '\bSET[[:space:]]+("?app\.tenant_id"?)[[:space:]]*=' <<<"$content" | grep -v 'SET LOCAL' | grep -qv 'set_config'; then
  block "RLS-6" "a session-level SET app.tenant_id leaks the tenant across PgBouncer backends. Use withTenantTx (tenanttx.go) which binds the GUC with pgcommon.WithGUCSet inside SET LOCAL."
fi

if $is_prod_go; then
  # 4. check-database-access
  if grep -q '"database/sql"' <<<"$content"; then
    block "check-database-access" "database/sql bypasses the pgcommon pool, GUC binding and tracing. Use pgx through platform-pgcommon (internal/adapter/outbound/postgres)."
  fi
  if grep -Eq '\bpgxpool\.(New|NewWithConfig|Connect)[[:space:]]*\(|\bpgx\.Connect(Config)?[[:space:]]*\(' <<<"$content"; then
    block "check-database-access" "construct pools only via pgcommon.NewPool (internal/adapter/outbound/postgres). Direct pgxpool/pgx wiring bypasses RLS GUC injection."
  fi

  # 5. check-no-sqs-sdk: AWS SNS/SQS SDK only in the composition root.
  if [[ "$path" != */cmd/group-mapping/* ]] \
    && grep -Eq '"github\.com/aws/aws-sdk-go-v2/service/(sns|sqs)(/[a-z0-9]+)*"' <<<"$content"; then
    block "check-no-sqs-sdk" "only cmd/group-mapping/ may import the SNS/SQS SDK (to hand a client to platform-events). Consume events via the registered platform-events handler — not raw SDK calls."
  fi

  # 6. check-no-outbox: this service publishes zero events; there is no outbox.
  if grep -Eq '\boutbox\.(Enqueue|EnqueueOrdered)[[:space:]]*\(' <<<"$content"; then
    block "check-no-outbox" "this service publishes no events — there is no outbox table and no SNS/EventBridge producer (see api/asyncapi.yaml). Do not add outbox.Enqueue. If publishing is intentional, update api/asyncapi.yaml and the CLAUDE.md 'Publishes zero events' note first."
  fi

  # 7. Arch-lint: core never imports an adapter.
  if [[ "$path" == */internal/core/* ]]; then
    hits=$(grep -Eo '"github\.com/bcbp/group-mapping-jit-config/internal/adapter/[^"]*"' <<<"$content" || true)
    if [ -n "$hits" ]; then
      block "arch-lint" "internal/core must not import adapters ($(tr '\n' ' ' <<<"$hits")). Add a port interface in internal/core/port and implement it in the adapter."
    fi
  fi

  # 8. GM-D3: ResolveGroups must never be cached.
  if [[ "$path" == */internal/core/service/* || "$path" == */internal/adapter/inbound/http/* ]]; then
    if grep -Eq '\b(cache|valkey|redis)\.(Set|Put|HSet|SetEx)[[:space:]]*\(' <<<"$content" \
      && grep -Eq '\bResolveGroups\b' <<<"$content"; then
      block "GM-D3" "ResolveGroups (the JIT resolution endpoint) must never cache its result — it is always live to guarantee freshness at login time. Remove the cache write from this path."
    fi
  fi
fi

exit 0
