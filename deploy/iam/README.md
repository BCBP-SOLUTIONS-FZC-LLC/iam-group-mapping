# AWS IAM policy for group-mapping-jit-config

This directory holds the reference IAM policy that must be attached to the
service's IRSA role. The application does not create the role itself — that
is managed by platform Terraform. Copy the JSON in `policy.json` into the
Terraform module or apply it directly via `aws iam create-policy` /
`aws iam put-role-policy`.

The role is assumed by the service's Kubernetes ServiceAccount via IRSA. Wire
the ARN into Helm via `serviceAccount.annotations`:

```yaml
serviceAccount:
  create: true
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::ACCOUNT_ID:role/group-mapping-jit-config
```

## What group-mapping-jit-config needs (and does NOT need)

This service is the system of record for three group-mapping tables and a
receive-only consumer of `TenantMembershipsPurged`. It does **not** publish any
event (there is no outbox, no SNS producer, and no Glue schema
registration anywhere in this codebase), does **not** store binary blobs,
does **not** encrypt anything with a service-owned KMS key (RDS handles
at-rest encryption transparently), and does **not** touch S3. If you find
yourself adding `sns:Publish`, `s3:*`, `glue:*`, or `kms:*` to this policy,
stop — none of those belong to this service.

## Grants breakdown

| Sid | AWS service | Actions | Purpose |
|---|---|---|---|
| `ConsumeTenantLifecycleQueue` | SQS | `ReceiveMessage`, `DeleteMessage`, `GetQueueAttributes`, `ChangeMessageVisibility` | The single SQS consumer (`tenant-lifecycle-groupmap-q`) that drives the tenant offboarding cascade. No `SendMessage` — the pod never publishes anywhere, including to its own DLQ; redrive to `tenant-lifecycle-groupmap-q-dlq` after `maxReceiveCount=5` is handled entirely by the queue's own redrive policy. |
| `CloudWatchLogs` | Logs | `CreateLogStream`, `PutLogEvents` | Container stdout when the OTel collector is not in the log pipeline. |

## Explicitly out of scope

- **No SNS.** This service publishes zero events. It consumes
  `TenantMembershipsPurged` and nothing else.
- **No Glue Schema Registry.** There is no schema governance step here —
  `api/asyncapi.yaml` documents the one consumed event by hand. A
  Glue-encoded inbound message needs no `glue:*` permission either: the
  consumer's `GlueDecoder` strips the self-describing wire-format header
  locally, with no registry lookup.
- **No S3.** Never read, written, or listed.
- **No KMS.** RDS-at-rest encryption uses an AWS-managed key; the pod does
  not participate. No client-side envelope encryption is performed.
- **No STS AssumeRole beyond IRSA.** The pod does not chain-assume any
  cross-account roles.
- **No DLQ access.** The pod role has no SQS permissions on
  `tenant-lifecycle-groupmap-q-dlq`. Manual redrive/inspection is an
  operator action performed with a separate, more privileged role.

## Rolling out

Order of operations for production:

1. Apply the new policy in Terraform / IAM console.
2. Verify the grant from within a debug pod that shares the ServiceAccount:
   ```bash
   aws sqs get-queue-attributes --queue-url <tenant_lifecycle_groupmap_queue_url>  # expect Attributes
   ```
3. Deploy the new image + Helm chart.
4. Watch `group_mapping_tenant_offboarding_cascade_total{result="error"}` —
   a rising rate immediately after rollout means the policy did not apply
   (SQS access denied). Roll back if so.
