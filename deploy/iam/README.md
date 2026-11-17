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

The ServiceAccount is named **`iam-group-mapping`** — `serviceAccount.name` is
set explicitly in both `values.yaml` and `values-production.yaml`, because
Audit Log admits AL-5 calls (platform-audit's outbox runner) only from the
principal `cluster.local/ns/iam/sa/iam-group-mapping`. The IRSA trust subject
in `policy.tf.example` follows it: `group_mapping_service_account` defaults to
`iam-group-mapping`, giving
`system:serviceaccount:<namespace>:iam-group-mapping`. The IAM role's own name
(`group-mapping-jit-config`) is unchanged. Change the ServiceAccount name and
the trust subject together, or STS denies `AssumeRoleWithWebIdentity` and the
SQS consumer fails every receive.

## What group-mapping-jit-config needs (and does NOT need)

This service is the system of record for three group-mapping tables and a
receive-only consumer of `TenantMembershipsPurged`. It does **not** publish any
event (there is no event outbox, no SNS producer, and no Glue schema
registration anywhere in this codebase; its audit entries go to Audit Log over
in-cluster HTTP, which needs no AWS permission), does **not** store binary blobs,
does **not** encrypt anything with a service-owned KMS key (RDS handles
at-rest encryption transparently), and does **not** touch S3. If you find
yourself adding `sns:Publish`, `s3:*`, `glue:*`, SQS actions on any queue but
`tenant-lifecycle-groupmap-q` and its DLQ, or any `kms:*` beyond the optional
queue-CMK `kms:Decrypt` / `kms:GenerateDataKey` below, stop — none of those
belong to this service.

## Grants breakdown

| Sid | AWS service | Actions | Purpose |
|---|---|---|---|
| `ConsumeTenantLifecycleQueue` | SQS | `ReceiveMessage`, `DeleteMessage`, `ChangeMessageVisibility` | The single SQS consumer (`tenant-lifecycle-groupmap-q`) that drives the tenant offboarding cascade. These are exactly the three calls platform-events' consumer makes: receive, delete on success, and visibility extension for long handlers. |
| `ResolveTenantLifecycleDLQ` | SQS | `GetQueueAttributes` (source queue only) | platform-events' `DLQPublisher.ResolveDLQ` reads the source queue's `RedrivePolicy` at startup to find its DLQ, and the queue-depth sampler reads its backlog. An AccessDenied here is treated as transient: the pod logs `DLQ not resolved at startup` and retries the lookup on the first forward, which then fails the same way, so forwards fall back to SQS's redrive after `maxReceiveCount=5` (alert `GroupMappingDLQForwardFailing`). A queue with no usable `RedrivePolicy` fails startup instead. |
| `SampleTenantLifecycleDLQDepth` | SQS | `GetQueueAttributes` (DLQ only) | platform-events' queue-depth sampler (`WithQueueDepthMetrics`, every `SQS_QUEUE_DEPTH_INTERVAL`, default 60s) reads `ApproximateNumberOfMessages` of the source queue (covered by `ResolveTenantLifecycleDLQ`) and of the DLQ into `platform_queue_depth` / `platform_dlq_depth`. Without this grant the DLQ gauge stays empty and the pod logs one warning per failure; nothing else is affected. Set `SQS_QUEUE_DEPTH_INTERVAL=0s` to turn the sampler off. |
| `ForwardPermanentRejectsToDLQ` | SQS | `GetQueueUrl`, `SendMessage` (DLQ only) | The pod forwards three kinds of message to `tenant-lifecycle-groupmap-q-dlq`, then acknowledges the source message: a permanent reject on its first delivery (a schema violation, malformed envelope, payload mismatch or stale purge), a body that is not a valid envelope, and the 5th and last delivery of a message that kept failing. The forwarded message is the original body with the attributes `DLQReason`, `EventType`, `OriginalQueue`, `FailedAt` and `ConsumerName` added. If a forward fails, the message stays on the source queue and SQS's own redrive moves it. The pod can only send to the DLQ; it can never receive, delete or redrive from it. |
| `UseTenantLifecycleQueueCMK` (optional, `policy-kms.json`) | KMS | `Decrypt`, `GenerateDataKey`, only `kms:ViaService = sqs.<region>.amazonaws.com` | **Only if the queues use SSE-KMS with a customer-managed key.** Receiving from an SSE-KMS queue requires `kms:Decrypt`, and sending to the SSE-KMS DLQ requires `kms:GenerateDataKey`. The condition limits both to calls SQS makes on the pod's behalf. Not needed for SSE-SQS (SQS-managed keys) or an unencrypted queue. |

## Queue encryption (SNS → SQS)

`TenantMembershipsPurged` arrives through an SNS subscription, and the queue's
encryption choice determines whether that subscription works at all:

- **SSE-SQS (SQS-managed keys, `SqsManagedSseEnabled`)** — works with SNS, and
  needs no KMS permission anywhere. This is the simplest choice.
- **SSE-KMS with the AWS-managed key `alias/aws/sqs`** — **does not work**. SNS
  must call `kms:GenerateDataKey*`/`kms:Decrypt` on the queue's key, and the
  key policy of an AWS-managed key cannot be edited to allow
  `sns.amazonaws.com`. Messages are silently dropped at SNS delivery.
- **SSE-KMS with a customer-managed key (CMK)** — works if the CMK's key policy
  grants the `sns.amazonaws.com` service principal `kms:GenerateDataKey*` and
  `kms:Decrypt`, ideally conditioned on `aws:SourceArn` = the topic ARN. This
  pod's role then also needs `policy-kms.json` (`kms:Decrypt` + `kms:GenerateDataKey`, via SQS only).
  Use the same CMK, or one with an equivalent policy, for the DLQ. SQS's
  redrive re-encrypts messages under the DLQ's key.

## Queue policy (who may send and consume)

The queue is this service's authentication boundary for purges. The consumer
trusts a well-formed `TenantMembershipsPurged` and deletes that tenant's
mappings. An SQS queue policy's `Allow` only **adds** access, so without
explicit Denies, any principal in the account whose identity policy grants
`sqs:SendMessage` on `*` could forge a purge. Examples are a CI role, a
developer, or a compromised workload. Such a principal could also receive,
delete or `PurgeQueue` pending deletions away.

`queue-policy.json` (wired up in `policy.tf.example` as
`aws_sqs_queue_policy`) closes both:

- **`SendMessage`**: allowed only for `sns.amazonaws.com` delivering from
  Core's topic (`aws:SourceArn`). Everyone else gets an explicit Deny. IAM
  principals never carry that `SourceArn`, so the Deny covers all of them.
- **`ReceiveMessage` / `DeleteMessage` / `ChangeMessageVisibility` /
  `PurgeQueue`**: denied to everyone except this service's IRSA role and any
  break-glass roles you list. List role ARNs, not session ARNs: IRSA sessions
  are matched by `aws:PrincipalArn`, which is the role's ARN.

The DLQ is not consumed automatically. Set its `RedriveAllowPolicy` to
`byQueue` with only the source queue. A message redriven back from it still
passes the consumer's validation and its 8-day stale-purge guard.

Verify it after applying:

```sh
aws sqs get-queue-attributes --queue-url "$Q_URL" --attribute-names Policy \
  --query Attributes.Policy --output text | jq '.Statement[] | {Sid, Effect}'
# as a principal that is NOT the service role, this must fail with AccessDenied:
aws sqs send-message --queue-url "$Q_URL" --message-body '{}'
```

## DLQ retention

Set the DLQ's `MessageRetentionPeriod` **≥ the source queue's** (8 days here;
ideally the 14-day maximum). For standard queues, a message moved by redrive
keeps its **original enqueue timestamp**, so its retention clock on the DLQ
has already been running since it was first sent to the source queue. A DLQ
retention shorter than the source's can expire a dead-lettered purge, which is
a pending GDPR deletion, before anyone inspects it.

## Explicitly out of scope

- **No SNS.** This service publishes zero events. It consumes
  `TenantMembershipsPurged` and nothing else.
- **No Glue Schema Registry.** There is no schema governance step here —
  `api/asyncapi.yaml` documents the one consumed event by hand. A
  Glue-encoded inbound message needs no `glue:*` permission either: the
  consumer's `GlueDecodeCodec` strips the self-describing wire-format header
  locally, with no registry lookup.
- **No S3.** Never read, written, or listed.
- **No CloudWatch Logs.** The application never calls the CloudWatch Logs
  API (no `cloudwatchlogs` client anywhere in the Go code) — it logs JSON to
  stdout, and shipping container logs is the node/cluster log agent's job
  (Fluent Bit / CloudWatch agent on the node role), not this pod's.
- **No other KMS use.** RDS-at-rest encryption uses an AWS-managed key; the
  pod does not participate. No client-side envelope encryption is performed.
  The only KMS grant is the optional queue-CMK `kms:Decrypt` /
  `kms:GenerateDataKey` above.
- **No STS AssumeRole beyond IRSA.** The pod does not chain-assume any
  cross-account roles.
- **DLQ: send only.** The pod role can only `GetQueueUrl` / `SendMessage` on
  `tenant-lifecycle-groupmap-q-dlq`, to forward permanent rejects. Manual
  redrive and inspection are an operator action performed with a separate,
  more privileged role. A compromised pod could therefore put a forged
  message on the DLQ, so an operator must inspect a DLQ message before
  redriving it (docs/observability/runbooks.md, GroupMappingPurgeMessageDeadLettered). The same pod already has direct database
  write access to the mappings, so this adds no new capability.

## Rolling out

Order of operations for production:

1. Apply the new policy in Terraform / IAM console.
2. Verify the grants:
   ```bash
   aws iam simulate-principal-policy --policy-source-arn <role-arn> \
     --action-names sqs:ReceiveMessage sqs:DeleteMessage sqs:ChangeMessageVisibility sqs:GetQueueAttributes \
     --resource-arns <tenant_lifecycle_groupmap_queue_arn>          # expect "allowed" x4
   aws iam simulate-principal-policy --policy-source-arn <role-arn> \
     --action-names sqs:GetQueueUrl sqs:SendMessage \
     --resource-arns <tenant_lifecycle_groupmap_dlq_arn>            # expect "allowed" x2
   ```
   Apply this **before** deploying a release with DLQ forwarding. Otherwise
   the pod logs `DLQ not resolved at startup` (resolution denied) and
   `DLQ forward failed` (send denied), `GroupMappingDLQForwardFailing`
   warns, and every forward falls back to SQS's redrive.
3. Deploy the new image + Helm chart.
4. Watch `iam_group_mapping_tenant_offboarding_cascade_total{result="error"}` —
   a rising rate immediately after rollout means the policy did not apply
   (SQS access denied). Roll back if so.
