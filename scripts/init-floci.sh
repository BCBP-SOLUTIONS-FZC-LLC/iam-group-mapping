#!/usr/bin/env bash
# Floci ready-hook — provisions both SQS queues this service consumes:
#   1. tenant-lifecycle-groupmap-q  (TenantMembershipsPurged from iam-org-membership)
#   2. catalog-groupmap-q           (DepartmentCatalogChanged from iam-catalog-admin)
# Each queue gets a DLQ with maxReceiveCount=5, matching api/asyncapi.yaml.
# Runs automatically on container start via the volume mount to
# /etc/floci/init/ready.d/.
#
# This service is receive-only (publishes nothing), so no SNS topic or Glue
# registry is created here. In production both queues receive messages via SNS
# subscriptions provisioned by platform Terraform (deploy/messaging/
# sns_subscriptions.tf.example for tenant-lifecycle-groupmap-q;
# iam-catalog-admin/deploy/messaging/sns_infrastructure.tf.example for
# catalog-groupmap-q).
#
# For local dev, send test messages directly:
#
# TenantMembershipsPurged (platform-events Envelope[T], plain JSON — no Glue header):
#   docker compose exec floci aws --region ap-south-1 sqs send-message \
#     --queue-url http://localhost:4566/000000000000/tenant-lifecycle-groupmap-q \
#     --message-body '{"id":"018f4c3e-a1b2-7000-9d3e-4f8c1a2b3d4e","type":"TenantMembershipsPurged","source":"iam-org-membership","specversion":"1","tenant_id":"<tenant-uuid>","time":"2026-08-14T03:15:00Z","data":{"tenant_id":"<tenant-uuid>"}}'
#
# DepartmentCatalogChanged (plain CloudEvents 1.0 JSON — no Glue header, no SNS envelope):
#   docker compose exec floci aws --region ap-south-1 sqs send-message \
#     --queue-url http://localhost:4566/000000000000/catalog-groupmap-q \
#     --message-body '{"id":"018f4c3e-b2c3-7000-8e4f-5a9d2b3c4e5f","type":"DepartmentCatalogChanged","source":"iam-catalog-admin","specversion":"1.0","subject":"departments","time":"2026-09-19T10:00:00Z","data":{"department_id":"<dept-uuid>","code":"ENGINEERING","change_type":"retired"}}'

set -euo pipefail

AWS_REGION=ap-south-1
AWS_ACCOUNT=000000000000
MAX_RECEIVES=5

# The AWS CLI baked into the floci compat image defaults AWS_DEFAULT_REGION
# to us-east-1 regardless of the emulator's own FLOCI_DEFAULT_REGION — pin
# both region env vars so every `aws` call below lands in ap-south-1,
# matching FLOCI_DEFAULT_REGION/FLOCI_DEFAULT_ACCOUNT_ID on the container.
export AWS_DEFAULT_REGION="$AWS_REGION"
export AWS_REGION="$AWS_REGION"

queue_arn() { printf 'arn:aws:sqs:%s:%s:%s' "$AWS_REGION" "$AWS_ACCOUNT" "$1"; }

# create_queue_with_dlq <base-queue-name>
# Creates <base>-dlq then <base> with RedrivePolicy → <base>-dlq (max 5).
# Uses a tempfile for --attributes because the shorthand parser chokes on
# inline JSON values.
create_queue_with_dlq() {
  local queue="$1"
  local dlq="${queue}-dlq"

  aws sqs create-queue --queue-name "$dlq" >/dev/null

  local attrs
  attrs=$(mktemp)
  cat > "$attrs" <<EOF
{
  "RedrivePolicy": "{\"deadLetterTargetArn\":\"$(queue_arn "$dlq")\",\"maxReceiveCount\":\"${MAX_RECEIVES}\"}"
}
EOF
  aws sqs create-queue --queue-name "$queue" --attributes "file://$attrs" >/dev/null
  rm -f "$attrs"
}

echo "Floci init: creating queues..."
create_queue_with_dlq "tenant-lifecycle-groupmap-q"
create_queue_with_dlq "catalog-groupmap-q"

queue_count=$(aws sqs list-queues --query 'length(QueueUrls)' --output text)
echo "Floci init complete."
echo "  SQS queues+DLQs: ${queue_count} (expected 4 = 2 pairs)"
