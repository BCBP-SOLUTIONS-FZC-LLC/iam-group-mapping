# Observability: metric taxonomy

How this service applies the **Enterprise Platform Observability Standard**
to its metrics. Logs and traces are covered in `.claude/operations.md`.

| File | Role |
|---|---|
| `deploy/monitoring/metrics-inventory.yaml` | **The contract.** Lists every family `/metrics` serves, with its tier, type, labels, allowed values and status. |
| `deploy/monitoring/metrics-registry.yaml` | Local mirror of the Platform Observability Registry and the IAM Domain Metric Registry: canonical and proposed shared metrics, and the label vocabulary. Observability governance owns the real registries. |
| `.github/scripts/check-metrics-standard.py` | CI gate (`make metrics-check`, run by `validate-chart.sh`): checks the inventory against the registry, and every reference against the inventory. |
| `cmd/group-mapping/metrics_contract_test.go` | CI gate (unit tests): checks the real `/metrics` wiring against the inventory. |

## Tiers

The standard's decision tree works like this:

1. Can services in every domain emit the metric with identical semantics? Then it is `platform_*`.
2. If not, can several IAM services emit it with identical semantics? Then it is `iam_*`.
3. Otherwise it is `iam_group_mapping_*`.

### Tier 1: `platform_*`

The consumer of `tenant-lifecycle-groupmap-q` is an ordinary message
consumer, so its throughput and failure metrics are the platform's:

| Metric | Emitted by | Meaning here |
|---|---|---|
| `platform_messages_received_total{queue}` | `Pipeline` (`instrument`), `DeadLetterHandler` | Every delivery that reached the pipeline or the dead-letter handler |
| `platform_messages_processed_total{queue}` | `instrument` | The handler returned nil and the message is acknowledged. Includes inbox duplicates and ignored unknown types |
| `platform_messages_failed_total{queue}` | `instrument` | The handler returned an error. Includes permanent rejects that were then forwarded to the DLQ |
| `platform_retry_total{queue}` | `instrument`, `routeRejectsToDLQ` | Failed deliveries left for SQS to redeliver. A forwarded permanent reject is not counted, since it is acknowledged. A reject whose forward failed is counted |
| `platform_dlq_messages_total{queue,event_type,reason}` | `DeadLetterHandler`, `routeRejectsToDLQ` | A message on its way to the DLQ. `retries_exhausted` is the 5th delivery, just before SQS's redrive. `schema_violation`, `malformed_envelope`, `payload_mismatch` and `stale_purge` are permanent rejects forwarded on first delivery, also recorded in the message's `DLQReason` attribute. The labels match iam-org-membership's `platform_dlq_messages_total{event_type, reason}` |

`received = processed + failed + dlq{reason="retries_exhausted"}`. A
forwarded reject counts once in `failed` and once in `dlq` under its own
reason. `queue` is the logical queue name, never the URL. `event_type` is
producer-controlled, so it is capped at 20 values plus `other`. Every
series is pre-initialized at 0 (for the DLQ counter, under every reason for
`TenantMembershipsPurged`), because purges are rare and `increase()` would
otherwise miss the first one. `GroupMappingConsumedSchemaViolation` pages on
`reason="schema_violation"`. `GroupMappingPurgeMessageDeadLettered` pages on
every other reason.

These counters only see deliveries that platform-events decoded into an
envelope. A body that is not an envelope (`platform_messages_failed_total{reason="malformed"}`)
or a Glue payload that fails to decode (`platform_messages_failed_total{reason="decode_error"}`)
never reaches the service, so those stay on the library metrics, and
`GroupMappingPurgeMessageMalformed` and `GroupMappingPurgeMessageDeadLettered`
still read them. The long-term fix is for platform-events to emit the
`platform_messages_*` family itself (see [Library metrics](#library-metrics)).
When it does, delete `instrument` and the `DeadLetterHandler` counters here,
or every delivery is counted twice. platform-events v1.5.0 already counts
its own DLQ forwards as `platform_dlq_messages_total{queue,event_type,status}`
(library tier).

### Tier 2: `iam_*`

None adopted. The IAM domain registry's metrics (`iam_auth_events_total`,
`iam_tenant_resolution_total`, `iam_identity_sync_total`,
`iam_realm_operations_total`) measure things this service does not do. GM-I1
resolves *groups to mappings*, not tenants. The standard forbids a service
inventing a domain metric (rule 11), so a candidate goes to governance first
(see [Proposals](#proposals-for-governance)).

### Tier 3: `iam_group_mapping_*`

Every metric only this service can emit. The inventory gives labels and
allowed values. `.claude/operations.md` explains each one.

| Metric | Type |
|---|---|
| `iam_group_mapping_writes_total{mapping_type,result}` | counter |
| `iam_group_mapping_resolution_calls_total{result}` | counter |
| `iam_group_mapping_tenant_offboarding_cascade_total{result}` | counter |
| `iam_group_mapping_cache_requests_total{key,result}` | counter |
| `iam_group_mapping_cache_hit_ratio{key}` | gauge |
| `iam_group_mapping_cache_invalidation_failures_total` | counter |
| `iam_group_mapping_unknown_event_acknowledged_total{consumer,event_type}` | counter |
| `iam_group_mapping_db_up` | gauge |

Recording rules are `iam_group_mapping:<metric>:<operation>`. The HPA's
custom metric is `iam_group_mapping_requests_per_second`, which
prometheus-adapter derives from `platform_http_requests_total`.

## Required labels

Every series carries `domain`, `environment` and `service`, plus gincommon's
`version`. They are injected once, so instrumentation code cannot omit or
misspell them (rule 8):

| Label | Value | Injected by |
|---|---|---|
| `domain` | `iam` | `observability.StandardConstLabels` via `gincommon.Config.MetricsConstLabels` (gincommon and business collectors) and `observability.LibraryRegisterer` (platform-events, platform-pgcommon) |
| `environment` | `dev` \| `test` \| `staging` \| `prod`, normalized from `ENVIRONMENT` by `observability.NormalizeEnvironment` | same |
| `service` | `APP_NAME`, else `group-mapping-jit-config` | platform-gincommon's `Config.ServiceName` and the libraries' own const label |

The ServiceMonitor sets `honorLabels: true`. Without it,
prometheus-operator's own `service` target label (the Kubernetes Service
name) overrides the app's and renames it `exported_service`, which breaks
cross-service aggregation on `service`.

Labels that are prohibited everywhere are `user_id`, `email`, `tenant_id`,
`request_id`, `event_id` and `session_id`, which come from the registry. The
inventory adds `actor_id`, `group_name`, `group_key`, `department_id`,
`trace_id` and `span_id`. `event_type` on
`iam_group_mapping_unknown_event_acknowledged_total` is producer-controlled,
so it is capped at 20 values plus `other`.

## Library metrics

Shared libraries emit these families on this service's `/metrics`, and the
service cannot rename them. They are `tier: library` in the inventory. They
are exempt from namespace and suffix rules, but still carry the required
labels, and prohibited labels are still checked.

| Owner | Families | Non-compliance to raise upstream |
|---|---|---|
| platform-gincommon | `http_*`, `platform_http_rate_limited_requests_total`, `platform_build_info` | Unprefixed; `platform_http_request_size_bytes`/`platform_http_response_size_bytes` histograms are not `_seconds` |
| platform-events | `events_*`, `sqs_*`, `platform_library_info` | The library emits the `platform_messages_*` family itself (processed, failed, DLQ). `platform_library_info` squats the `platform_` namespace without being a registry metric |
| platform-pgcommon | `pgcommon_*` | `platform_db_transaction_retries_total` overlaps `platform_retry_total{dependency="postgres"}` |

## Compatibility period

Before the standard, this service's metrics were `group_mapping_*` and its
recording rules `group_mapping:*`. Following the standard's migration process:

1. **Parallel emission**: done. Each Tier 3 metric and its legacy twin are
   updated together (`dualCounterVec` / `dualGaugeVec`, pinned by
   `TestLegacyNamesMirrorTier3`). Legacy help text starts with `DEPRECATED`.
2. **Dashboards to 6. HPA**: done in the same release. Both dashboards,
   every alert, the recording rules, the SLOs, the promtool tests, the
   health gate and the HPA read only the new names, and CI rejects a
   deprecated name in any of them. There are two deliberate exceptions:
   - the `group_mapping:*` recording rules survive as aliases of their
     replacements (group `group-mapping-jit-config.slo.deprecated-aliases`)
     for consumers outside this repo.
   - the release health gate's pre-deploy baseline falls back to the legacy
     name, because it runs against the release being replaced, which may
     predate the rename (marked `compat-fallback`).
3. **Deprecate**: `compatibility.deprecated_since` 2026-09-30.
4. **Remove after the sunset**: `compatibility.sunset` in the inventory is
   **2026-12-31, proposed**. Governance must confirm the sunset period. CI
   fails once it has passed, which forces the removal.

**Deploy order for this release.** Apply
`deploy/monitoring/prometheus-adapter-rule.yaml` (which serves both HPA
names) *before* upgrading the chart. Otherwise the new HPA's
`iam_group_mapping_requests_per_second` is absent, and the HPA scales on CPU
only until the rule is applied. During the rollout, old pods emit only
legacy names, so for a few minutes alerts and SLOs see only the new pods.

**At the sunset**, one change does all of the following:
- delete every `tier: legacy` entry and the `compatibility` block from the
  inventory
- delete the legacy emission: the `legacy` half of `dualCounterVec` and
  `dualGaugeVec` in `internal/observability/metrics.go`, then collapse them
  into single collectors
- delete the `deprecated-aliases` rule group from the chart and
  `slo-rules.yml`
- delete the legacy adapter rule and the `group_mapping_requests_per_second`
  `hpa_metrics` entry
- delete the `compat-fallback` half of `health-baseline.sh`

Removing a metric name is a breaking change under `VERSIONING.md`.

## Proposals for governance

These are not adopted. Each needs registry ratification before any service
emits it (the standard's registry ratification requirement):

| Proposed metric | Would replace here | Status |
|---|---|---|
| `platform_duplicate_messages_total{queue}` | `platform_duplicate_messages_total{consumer}` | Registry-proposed |
| `platform_queue_depth{queue}` / `platform_dlq_depth{queue}` | CloudWatch `aws_sqs_approximate_number_of_messages_visible_*` (`GroupMappingOffboardingDLQGrowing`) | Registry-proposed |
| `platform_dependency_request_seconds{dependency,operation}` | Catalog Service calls (none today), `platform_db_query_duration_seconds` | Registry-proposed |
| An IAM domain metric for group-to-role resolution (for example `iam_group_resolution_total{outcome}`) | `iam_group_mapping_resolution_calls_total` | New; only if another IAM service resolves groups with identical semantics |

## Changing a metric

1. Classify it with the decision tree. A shared name must already be
   `canonical` in the registry; never add it to `metrics-registry.yaml`
   yourself.
2. Add or change it in `internal/observability/metrics.go` and in
   `metrics-inventory.yaml`, including labels and fixed values.
3. Counters end in `_total` and histograms in `_seconds`. Never add
   `domain`, `environment` or `service` per call site.
4. Run `make metrics-check` and `go test ./cmd/group-mapping/ -run TestMetricsContract`.
5. Renaming or removing a metric goes through a compatibility period as
   described above.
