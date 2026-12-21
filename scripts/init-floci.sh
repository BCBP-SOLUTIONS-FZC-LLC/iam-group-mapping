#!/usr/bin/env bash
# Floci ready-hook — provisions the SQS queues this service consumes.
#
# Queues provisioned:
#   1. tenant-lifecycle-groupmap-q   (required)        — TenantMembershipsPurged consumer
#   2. catalog-groupmap-q            (optional)        — DepartmentCatalogChanged consumer
#   3. catalog-groupmap-roles-q      (optional, ADR-0009) — RoleCatalogChanged consumer
#
# The optional queues have no DLQ: their consumers are idempotent (cache
# invalidation) and use SQS's own redrive for the rare delivery failure.
#
# In production all three queues are populated via SNS fan-out from the
# upstream producers. For local dev/testing, send messages directly:
#
#   aws sqs send-message --queue-url <url> --message-body \
#     '{"id":"018f4c3e-a1b2-7000-9d3e-4f8c1a2b3d4e","type":"TenantMembershipsPurged",
#       "source":"iam-org-membership","specversion":"1","tenant_id":"<uuid>",
#       "time":"2026-08-14T03:15:00Z","data":{"tenant_id":"<uuid>"}}'
#
# The optional consumers are activated by setting the env vars:
#   CATALOG_SQS_QUEUE_URL=http://localhost:4568/000000000000/catalog-groupmap-q
#   CATALOG_ROLES_SQS_QUEUE_URL=http://localhost:4568/000000000000/catalog-groupmap-roles-q

set -euo pipefail

AWS_ACCOUNT=000000000000
AWS_REGION=us-east-1
MAX_RECEIVES=5

# The AWS CLI baked into the floci compat image defaults its region to
# us-east-1 independently of FLOCI_DEFAULT_REGION — pin it explicitly.
export AWS_DEFAULT_REGION="$AWS_REGION"
export AWS_REGION="$AWS_REGION"

queue_arn() { printf 'arn:aws:sqs:%s:%s:%s' "$AWS_REGION" "$AWS_ACCOUNT" "$1"; }

# ── 1. tenant-lifecycle-groupmap-q (required, with DLQ) ──────────────────────
QUEUE=tenant-lifecycle-groupmap-q
DLQ="${QUEUE}-dlq"

aws sqs create-queue --queue-name "$DLQ" >/dev/null

attrs=$(mktemp)
cat > "$attrs" <<EOF
{
  "RedrivePolicy": "{\"deadLetterTargetArn\":\"$(queue_arn "$DLQ")\",\"maxReceiveCount\":\"${MAX_RECEIVES}\"}"
}
EOF
aws sqs create-queue --queue-name "$QUEUE" --attributes "file://$attrs" >/dev/null
rm -f "$attrs"

echo "  Queue: $(aws sqs get-queue-url --queue-name "$QUEUE" --output text)"
echo "  DLQ:   $(aws sqs get-queue-url --queue-name "$DLQ" --output text)"

# ── 2. catalog-groupmap-q (optional, no DLQ — idempotent invalidation) ───────
# Activated by CATALOG_SQS_QUEUE_URL in .env / docker-compose.
aws sqs create-queue --queue-name catalog-groupmap-q >/dev/null
echo "  Queue: $(aws sqs get-queue-url --queue-name catalog-groupmap-q --output text)"

# ── 3. catalog-groupmap-roles-q (optional, no DLQ — idempotent, ADR-0009) ───
# Activated by CATALOG_ROLES_SQS_QUEUE_URL in .env / docker-compose.
aws sqs create-queue --queue-name catalog-groupmap-roles-q >/dev/null
echo "  Queue: $(aws sqs get-queue-url --queue-name catalog-groupmap-roles-q --output text)"

echo "Floci init complete."
