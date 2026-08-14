#!/usr/bin/env bash
# LocalStack ready-hook — provisions tenant-lifecycle-groupmap-q + its DLQ
# (maxReceiveCount=5), matching api/asyncapi.yaml. Runs automatically on
# container start via the volume mount to /etc/localstack/init/ready.d/.
#
# This service is receive-only: it never publishes anything, so unlike
# sibling IAM services there is no SNS topic to create and no SNS→SQS
# subscription to wire — in production this queue is populated by
# SendMessage calls from an upstream producer (e.g. iam-org-membership's
# TenantOffboarded). For local dev/testing, send a message directly:
#   awslocal sqs send-message --queue-url <url> --message-body '{"event_id":"...","event_type":"TenantOffboarded","tenant_id":"...","occurred_at":"..."}'

set -euo pipefail

AWS_ACCOUNT=000000000000
AWS_REGION=us-east-1
MAX_RECEIVES=5
QUEUE=tenant-lifecycle-groupmap-q
DLQ="${QUEUE}-dlq"

queue_arn() { printf 'arn:aws:sqs:%s:%s:%s' "$AWS_REGION" "$AWS_ACCOUNT" "$1"; }

awslocal sqs create-queue --queue-name "$DLQ" >/dev/null

attrs=$(mktemp)
cat > "$attrs" <<EOF
{
  "RedrivePolicy": "{\"deadLetterTargetArn\":\"$(queue_arn "$DLQ")\",\"maxReceiveCount\":\"${MAX_RECEIVES}\"}"
}
EOF
awslocal sqs create-queue --queue-name "$QUEUE" --attributes "file://$attrs" >/dev/null
rm -f "$attrs"

echo "LocalStack init complete."
echo "  Queue: $(awslocal sqs get-queue-url --queue-name "$QUEUE" --output text)"
echo "  DLQ:   $(awslocal sqs get-queue-url --queue-name "$DLQ" --output text)"
