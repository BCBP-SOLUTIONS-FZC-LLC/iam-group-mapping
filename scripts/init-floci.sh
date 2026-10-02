#!/usr/bin/env bash
# Floci ready-hook — provisions tenant-lifecycle-groupmap-q + its DLQ
# (maxReceiveCount=5), matching api/asyncapi.yaml. Runs automatically on
# container start via the volume mount to /etc/floci/init/ready.d/.
#
# This service is receive-only: it never publishes anything, so unlike
# sibling IAM services there is no SNS topic to create and no SNS→SQS
# subscription to wire — in production this queue is populated by
# SendMessage calls from an upstream producer (iam-org-membership's own
# TenantMembershipsPurged relay). For local dev/testing, send a message
# directly using the real platform-events Envelope[T] field names (id/type/
# tenant_id/time — NOT event_id/event_type/occurred_at), matching the
# example in api/asyncapi.yaml:
#   aws sqs send-message --queue-url <url> --message-body \
#     '{"id":"018f4c3e-a1b2-7000-9d3e-4f8c1a2b3d4e","type":"TenantMembershipsPurged","source":"iam-org-membership","specversion":"1","tenant_id":"<tenant-uuid>","time":"2026-08-14T03:15:00Z","data":{"tenant_id":"<tenant-uuid>"}}'

set -euo pipefail

AWS_ACCOUNT=000000000000
AWS_REGION=us-east-1
MAX_RECEIVES=5
QUEUE=tenant-lifecycle-groupmap-q
DLQ="${QUEUE}-dlq"

# The AWS CLI baked into the floci compat image defaults its region to
# us-east-1 independently of FLOCI_DEFAULT_REGION — pin it explicitly so
# every call below lands in the same region the app's AWS_REGION uses.
export AWS_DEFAULT_REGION="$AWS_REGION"
export AWS_REGION="$AWS_REGION"

queue_arn() { printf 'arn:aws:sqs:%s:%s:%s' "$AWS_REGION" "$AWS_ACCOUNT" "$1"; }

aws sqs create-queue --queue-name "$DLQ" >/dev/null

attrs=$(mktemp)
cat > "$attrs" <<EOF
{
  "RedrivePolicy": "{\"deadLetterTargetArn\":\"$(queue_arn "$DLQ")\",\"maxReceiveCount\":\"${MAX_RECEIVES}\"}"
}
EOF
aws sqs create-queue --queue-name "$QUEUE" --attributes "file://$attrs" >/dev/null
rm -f "$attrs"

echo "Floci init complete."
echo "  Queue: $(aws sqs get-queue-url --queue-name "$QUEUE" --output text)"
echo "  DLQ:   $(aws sqs get-queue-url --queue-name "$DLQ" --output text)"
