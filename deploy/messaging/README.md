# Messaging Infrastructure — `iam-group-mapping`

This directory contains the AWS messaging infrastructure definitions
(SNS subscriptions, SQS queue policies) required by `iam-group-mapping`.

The application does **not** create these resources itself — they are managed
by platform Terraform. Apply `sns_subscriptions.tf.example` in the platform
Terraform module after adapting the ARN references.

---

## Queue: `tenant-lifecycle-groupmap-q`

This queue must be subscribed to one upstream SNS topic:

| Source Topic | Event Type | Status |
|---|---|---|
| `iam.membership.events` | `TenantMembershipsPurged` | ❌ **Gap 14 — MISSING, must be provisioned** |

`iam.membership.events` is owned by `iam-org-membership`. When a tenant is
offboarded, org-membership emits `TenantMembershipsPurged` on this topic.
The Group Mapping consumer (`OffboardingConsumer`) receives it and deletes all
three mapping tables' rows for that tenant — a full cascade delete.

Until this subscription is provisioned, the cascade-delete **never fires**.
Offboarded tenants' mapping rows accumulate indefinitely.

The consumer code is fully written, tested, and ready in the binary.
See `api/asyncapi.yaml §tenant-lifecycle-groupmap-q` and
`internal/adapter/inbound/consumer/offboarding_consumer.go`.

See `sns_subscriptions.tf.example` for the exact Terraform resources needed.
