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

---

## Queue: `catalog-groupmap-q`

This queue is subscribed to `iam-catalog-events` (SNS) with filter policy
`{ "EventType": ["DepartmentCatalogChanged"] }`:

| Source Topic | Event Type | Status |
|---|---|---|
| `iam-catalog-events` | `DepartmentCatalogChanged` | ❌ **Gap B — Infra must apply `iam-catalog-admin/deploy/messaging/sns_infrastructure.tf.example`** |

`iam-catalog-events` is owned by `iam-catalog-admin`. When an operator creates,
renames, or retires a department via the catalog admin API (CAT-1/CAT-2),
catalog-admin publishes `DepartmentCatalogChanged` to this topic.

The Group Mapping consumer (`CatalogConsumer`) receives it and immediately
evicts `gm:departments` and `gm:departments:stale` from Valkey, so GM-4
department-mapping validation reflects the change in <1 second rather than
waiting for the primary cache TTL (~11 min).

The queue is already provisioned. The IRSA policy (`deploy/iam/policy.json`)
must grant `sqs:ReceiveMessage`, `sqs:DeleteMessage`, `sqs:GetQueueAttributes`,
and `sqs:ChangeMessageVisibility` on `${catalog_groupmap_queue_arn}` — see the
`ConsumeCatalogGroupmapQueue` statement added in Gap 6.

The consumer code is fully written and ready in the binary.
See `api/asyncapi.yaml §catalog-groupmap-q` and
`internal/adapter/inbound/consumer/catalog_consumer.go`.
