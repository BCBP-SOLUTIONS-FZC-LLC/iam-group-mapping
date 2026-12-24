#!/usr/bin/env bash
# Floci ready-hook — provisions the SQS queues this service consumes.
#
# Queues provisioned:
#   1. tenant-lifecycle-groupmap-q   (required)           — TenantMembershipsPurged consumer
#      └─ tenant-lifecycle-groupmap-q-dlq
#   2. catalog-groupmap-q            (optional)           — DepartmentCatalogChanged consumer
#      └─ catalog-groupmap-q-dlq
#   3. catalog-groupmap-roles-q      (optional, ADR-0009) — RoleCatalogChanged consumer
#      └─ catalog-groupmap-roles-q-dlq
#
# All three queues have DLQs (LLD §7.1): code does NOT forward to them
# explicitly for catalog queues (idempotent invalidation), but SQS's own
# native redrive routes poison messages after maxReceiveCount=5 deliveries.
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

# ── 2. catalog-groupmap-q (optional, with DLQ — LLD §7.1) ───────────────────
# Activated by CATALOG_SQS_QUEUE_URL in .env / docker-compose.
# Code does NOT forward explicitly; SQS native redrive handles maxReceiveCount=5.
QUEUE=catalog-groupmap-q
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

# ── 3. catalog-groupmap-roles-q (optional, with DLQ — LLD §7.1, ADR-0009) ───
# Activated by CATALOG_ROLES_SQS_QUEUE_URL in .env / docker-compose.
# Code does NOT forward explicitly; SQS native redrive handles maxReceiveCount=5.
QUEUE=catalog-groupmap-roles-q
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

echo "Floci init complete."
