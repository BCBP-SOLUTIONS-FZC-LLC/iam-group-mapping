#!/usr/bin/env bash
# validate_events.sh — CI enforcement that all event consumption and message
# handling passes through platform-events only.
#
# Checks applied:
#
#   1. No direct AWS SQS/SNS/EventBridge SDK imports in production Go source.
#
#   2. Consumer construction uses events.NewSQSConsumer exclusively.
#
#   3. Consumer codec is injected via events.WithConsumerCodec (not hand-rolled).
#
#   4. Handler signatures match events.Handler (events.Envelope[T] param) in
#      both consumers (offboarding + catalog).
#
#   5. No raw SQS ReceiveMessage/DeleteMessage/ChangeMessageVisibility calls
#      in production source.
#
#   6. No direct processed_events SQL in consumer layer files (dedup goes
#      through platform-events' inbox).
#
#   7. events.InitMetrics is called in cmd/group-mapping/main.go to register
#      platform-events metrics on the shared Prometheus registry.
#
#   8. GlueDecodeCodec is used in both consumer option sets (offboarding via
#      options.go, catalog via catalog_consumer.go) — no local Codec impl.
#
#   9. No outbound event publishing (no SNS publish, no events.Publisher, no platform-events event outbox — platform-audit's auditoutbox is allowed).
#
# Exit codes:
#   0 — all checks passed
#   1 — one or more violations found

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PROD_SRC="${REPO_ROOT}/internal"
CMD_SRC="${REPO_ROOT}/cmd"
MAIN_GO="${CMD_SRC}/group-mapping/main.go"
CONSUMER_DIR="${PROD_SRC}/adapter/inbound/consumer"

ERRORS=0

fail() {
  echo "FAIL: $*" >&2
  ERRORS=$((ERRORS + 1))
}

# ── Check 1: No direct AWS SDK in production code ───────────────────────────
echo "Check 1: No direct AWS SQS/SNS/EventBridge SDK imports in production source..."

AWS_PKGS=(
  "github.com/aws/aws-sdk-go-v2/service/sqs"
  "github.com/aws/aws-sdk-go-v2/service/sns"
  "github.com/aws/aws-sdk-go-v2/service/eventbridge"
  "github.com/aws/aws-sdk-go-v2/aws"
)
for pkg in "${AWS_PKGS[@]}"; do
  if grep -rE "\"${pkg}\"" "${PROD_SRC}" "${CMD_SRC}" 2>/dev/null | grep -v '_test\.go'; then
    fail "Direct ${pkg} import found in production source — must go through platform-events"
  fi
done

# ── Check 2: Consumer construction uses events.NewSQSConsumer ───────────────
echo "Check 2: Consumer construction uses events.NewSQSConsumer..."

count=$(grep -c 'events\.NewSQSConsumer' "${MAIN_GO}" 2>/dev/null || true)
if [[ "${count}" -lt 1 ]]; then
  fail "events.NewSQSConsumer not found in main.go — SQS consumers must be built via platform-events"
fi

# ── Check 3: Codec injected via events.WithConsumerCodec ────────────────────
echo "Check 3: Codec injected via events.WithConsumerCodec..."

if ! grep -rq 'events\.WithConsumerCodec' "${PROD_SRC}" 2>/dev/null; then
  fail "events.WithConsumerCodec not found in production source — Glue codec must be injected via platform-events"
fi

# ── Check 4: Handler signatures use events.Envelope ────────────────────────
echo "Check 4: Handler signatures use events.Envelope..."

CONSUMER_FILES=(
  "${CONSUMER_DIR}/offboarding_consumer.go"
  "${CONSUMER_DIR}/catalog_consumer.go"
)
for f in "${CONSUMER_FILES[@]}"; do
  if [ -f "${f}" ]; then
    if ! grep -q 'events\.Envelope\[' "${f}"; then
      fail "Handler in ${f} does not use events.Envelope — must match platform-events Handler signature"
    fi
  fi
done

# ── Check 5: No raw SQS polling/deletion/visibility calls ───────────────────
echo "Check 5: No raw SQS ReceiveMessage/DeleteMessage/ChangeMessageVisibility calls..."

FORBIDDEN_SQS_CALLS=(
  "ReceiveMessage"
  "DeleteMessage"
  "ChangeMessageVisibility"
  "sqs\.New\b"
)
for pattern in "${FORBIDDEN_SQS_CALLS[@]}"; do
  hits=$(grep -rn "${pattern}" "${PROD_SRC}" "${CMD_SRC}" 2>/dev/null \
    | grep -v '_test\.go' | grep -v '// ' || true)
  if [ -n "${hits}" ]; then
    fail "Raw SQS call '${pattern}' found in production source:"
    echo "${hits}" >&2
  fi
done

# ── Check 6: No direct processed_events SQL in consumer layer files ──────────
echo "Check 6: No direct processed_events SQL in consumer layer files..."

if grep -rn 'processed_events' "${CONSUMER_DIR}" 2>/dev/null \
    | grep -v '_test\.go' \
    | grep -vE '//[[:space:]]' \
    | grep -vE '"processed_events' ; then
  fail "Direct processed_events SQL found in consumer layer — dedup must go through platform-events inbox"
fi

# ── Check 7: events.InitMetrics called somewhere in cmd/ ────────────────────
# This service calls it from telemetry.go (not main.go directly), but it
# must be called exactly once in the composition root package.
echo "Check 7: events.InitMetrics called in cmd/group-mapping/..."

if ! grep -rq 'events\.InitMetrics' "${CMD_SRC}"; then
  fail "events.InitMetrics not found in cmd/ — platform-events metrics must be registered on the shared registry"
fi

# ── Check 8: Glue decoding uses platform-events' own codec ──────────────────
echo "Check 8: GlueDecodeCodec used in consumer option sets (no local Codec impl)..."

# Both options.go (offboarding) and catalog_consumer.go must use events.GlueDecodeCodec{}.
for f in "${CONSUMER_DIR}/options.go" "${CONSUMER_DIR}/catalog_consumer.go"; do
  if [ -f "${f}" ]; then
    if ! grep -q 'events\.GlueDecodeCodec{}' "${f}"; then
      fail "${f} must use events.WithConsumerCodec(events.GlueDecodeCodec{}) — no local codec"
    fi
  fi
done
if grep -rqE 'var _ events\.Codec = ' "${PROD_SRC}" 2>/dev/null; then
  fail "Local events.Codec implementation found — use platform-events' GlueDecodeCodec:"
  grep -rnE 'var _ events\.Codec = ' "${PROD_SRC}" >&2
fi

# ── Check 9: No outbound SNS/event publishing ───────────────────────────────
echo "Check 9: No outbound event publishing (this service publishes zero events — GM-EVT-1)..."

FORBIDDEN_PUBLISH_PATTERNS=(
  "events\.NewSNSPublisher"
  "events\.NewRoutingPublisher"
  # platform-events' event outbox (package outbox). platform-audit's
  # auditoutbox.* is an Audit Log (AL-5, HTTP) outbox, not an event
  # producer, so the patterns must not match it.
  "(^|[^a-z])outbox\.NewRunner"
  "(^|[^a-z])outbox\.ApplySchema"
  "platform-events/v2/pkg/outbox"
)
for pattern in "${FORBIDDEN_PUBLISH_PATTERNS[@]}"; do
  if grep -rnE "${pattern}" "${PROD_SRC}" "${CMD_SRC}" 2>/dev/null \
      | grep -v '_test\.go' | grep -v '// '; then
    fail "Outbound event publish pattern '${pattern}' found — this service publishes zero events (GM-EVT-1)"
  fi
done

# ── Result ───────────────────────────────────────────────────────────────────
if [[ "${ERRORS}" -gt 0 ]]; then
  echo "" >&2
  echo "validate_events.sh: ${ERRORS} violation(s) found. See above." >&2
  exit 1
fi

echo "validate_events.sh: all checks passed."
