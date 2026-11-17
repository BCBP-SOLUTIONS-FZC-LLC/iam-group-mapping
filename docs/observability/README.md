# Enterprise Platform Observability Standard: group-mapping implementation

How this service applies the **Enterprise Platform Observability Standard**
to its metrics. The standard itself, the central Platform Observability
Registry and the shared constructors live in platform-gincommon
(`docs/observability/` there). Logs and traces are covered in
`.claude/operations.md`.

| Piece | Location |
|---|---|
| **The contract**: every family `/metrics` serves, with tier, type, labels, allowed values and status | [`deploy/monitoring/metrics-inventory.yaml`](../../deploy/monitoring/metrics-inventory.yaml), rendered as [`metric-registry.md`](metric-registry.md) |
| Local mirror of the Platform Observability Registry and the IAM Domain Metric Registry (status, label vocabulary, prohibited labels) | [`deploy/monitoring/metrics-registry.yaml`](../../deploy/monitoring/metrics-registry.yaml), synced with platform-gincommon v1.5.0's `internal/obsregistry/registry.json` |
| Central label injection (`domain`, `service`, `environment`) | `cmd/group-mapping/telemetry.go`: `gincommon.Config`, and the same identity passed to `events.InitMetrics`, `pgmetrics.InitWithIdentity` and `audit.InitMetrics` |
| Service-specific (Tier 3) collectors | `internal/observability/metrics.go`, built with `gincommon.NewCounterVec` / `NewGaugeVec` |
| Compliance checks | `make metrics-lint` (gincommon `metricslint`), `make metrics-check` (`.github/scripts/check-metrics-standard.py`, `render-metric-registry.py --check`), `cmd/group-mapping/metrics_contract_test.go` |
| Recording rules, SLO burn-rate alerts, alerts | `deploy/helm/group-mapping/templates/prometheusrule.yaml`, flat copies in `deploy/monitoring/{slo-rules,app-alerts}.yml` |
| platform-audit's reference rules (outbox backlog, delivery, runner `PlatformAudit*` alerts) | `deploy/helm/group-mapping/templates/prometheusrule-platform-audit.yaml`, rendering `files/platform-audit.rules.yml` (vendored verbatim from the library; `<service>` = `APP_NAME`, `<environment>` = `APP_ENV`, `<mode>` = `outbox_deliver`). Their runbooks are the library's (`docs/observability/runbook.md` in platform-audit); service notes in [`runbooks.md`](runbooks.md#audit-delivery-platform-audit) |
| Removed pre-standard names and their replacements | [`migration.md`](migration.md) |
| Alert runbooks | [`runbooks.md`](runbooks.md) |

## Signal routing — all three signals through platform-gincommon

Every log line, every metric, and every trace span in this service goes through
`platform-gincommon`. Nothing writes directly to `log`, `log/slog`, Zap, the
Prometheus client, or the OTel SDK. `golangci-lint`'s `depguard` rule
`observability-through-gincommon` (`.golangci.yml`) fails CI on any such import
in production code (test files are exempt for isolated registries and span
recorders).

### Logs

| What | How |
|---|---|
| **Logger built once** | `gincommonlogger.NewLogger(observability.NormalizeEnvironment(cfg.Environment))` in `main.go`; returns `*ZapLogger` (satisfies `port.Logger` exactly — zero adapters) |
| **Injected everywhere** | Passed as `port.Logger` to all HTTP handlers, both SQS consumers, both services, `catalogclient`, pgcommon, platform-events |
| **Slog-style call sites** | `observability.SlogStyleLogger` — wraps `port.Logger` for alternating key-value args; `*Context` variants attach `trace_id` from the active OTel span |
| **Fallback (pre-logger paths)** | `observability.FallbackLogger()` — same gincommon logger built once via `sync.Once`; falls to `nopLogger` only if gincommon itself fails |
| **Fatal exit** | `observability.ReportFatal()` — routes through `FallbackLogger`, falls to `fmt.Fprintf(os.Stderr)` only as a last resort |
| **Enforcement** | `depguard` denies `log$`, `log/slog`, `go.uber.org/zap` in production code |

### Metrics

| What | How |
|---|---|
| **Registry** | `gincommon.MetricsRegisterer()` — single `prometheus.Registry` the process registers all collectors on |
| **Identity** | `gincommon.Config{Domain, ServiceName, Environment, BuildVersion}` in `setupTelemetry` (once); `ObservabilityMiddlewares` applies it as const labels on all gincommon and service-specific collectors |
| **Service metrics** | `gincommon.NewCounterVec` / `gincommon.NewGaugeVec` (never raw `prometheus.NewCounter*`) in `internal/observability/metrics.go` |
| **HTTP metrics** | `platform_http_*` — `gincommon.ObservabilityMiddlewares` on both HTTP engines (public + internal) |
| **Message metrics** | `platform_messages_*`, `platform_dlq_*`, etc. — `events.InitMetrics(events.MetricsIdentity{...}, gincommon.MetricsRegisterer(), events.WithEventTypes(...))` |
| **DB metrics** | `platform_db_*` — `pgmetrics.InitWithIdentity(pgmetrics.Identity{...}, gincommon.MetricsRegisterer())` |
| **Audit metrics** | `platform_audit_*` — `audit.InitMetrics(audit.MetricsIdentity{Domain, Service, Environment}, reg)` in `initMetrics`; its `RegistrationWarning`s are logged at WARN |
| **Served** | `gincommon.MetricsHandler()` → `observability.MetricsHandler()` on `METRICS_PORT` |
| **Enforcement** | `depguard` denies `github.com/prometheus` in production code |

### Traces

| What | How |
|---|---|
| **Provider installed** | `gincommon.InitTracingWithConfig(tracingConfig(cfg, logger))` in `setupTelemetry` — OTLP exporter + W3C propagator, same identity as metrics |
| **Service tracer** | `observability.NewTracer(scope)` → `gincommon.NewTracer` — all handlers and consumers |
| **HTTP server spans** | `gincommon.ObservabilityMiddlewares` — extracts incoming `traceparent`, starts server span, writes correlation response headers |
| **DB query spans** | `observability.NewPgTracer(scope)` → `gincommon.NewSpanTracer` set on `pgcommon.Config.Tracer` |
| **Outbound HTTP propagation** | `observability.InjectTraceContext(ctx, header)` → `gincommon.InjectTraceContext` — in `catalogclient`. (AL-5 delivery is platform-audit's `auditoutbox.Runner`, which builds its own requests; there is no service-owned Audit Log client any more) |
| **Error recording** | `observability.RecordSpanError(ctx, err, status)` → `gincommon.RecordSpanError` |
| **trace_id in logs** | `observability.TraceID(ctx)` → `gincommon.SpanTraceID` — attached by `SlogStyleLogger.*Context` methods |
| **Consumer spans** | `c.tracer.Start(ctx, "OffboardingConsumer.Handle")` and `c.tracer.Start(ctx, "CatalogConsumer.Handle")` |
| **Enforcement** | `depguard` denies `go.opentelemetry.io` in production code |

## Platform libraries

The libraries own the instrumentation; the central registry owns the names,
labels, values and buckets. This service emits no `platform_*` name itself.

| Library | Version | Emits here | Identity |
|---|---|---|---|
| platform-gincommon | v2.1.0 | `platform_http_*`, `platform_build_info`, `platform_unclassified_errors_total` | `gincommon.Config{ServiceName, Domain, Environment, BuildVersion}` |
| platform-events | v2.2.1 | `platform_messages_*`, `platform_retry_total`, `platform_dlq_messages_total`, `platform_duplicate_messages_total`, `platform_message_*`, `platform_event_propagation_seconds`, `platform_dependency_request_seconds`, `platform_telemetry_label_overflow_total`, `platform_outbox_*` (registered, never incremented: no outbox), `platform_library_info` | `events.MetricsIdentity`, via `events.InitMetrics(..., events.WithEventTypes(consumeradapter.ConsumedEventTypes...))` |
| platform-pgcommon | v2.0.2 | `platform_db_*`, labelled `pool` (`audit_drainer` for the audit runner's pool) | `pgmetrics.Identity`, via `pgmetrics.InitWithIdentity` |
| platform-audit | v0.1.0 | the 17 `platform_audit_*` families (outbox backlog gauges, `platform_audit_deliveries_total`, `platform_audit_invalid_entries_total`, runner heartbeat/up/stall-threshold, …), all governance-approved (`canonical`). Counters are pre-created at 0; the runner gauges appear once the runner starts (`AUDIT_DRAINER_DATABASE_URL` set) | `audit.MetricsIdentity`, via `audit.InitMetrics` |

All four register on `gincommon.MetricsRegisterer()`, so one `/metrics`
scrape on `METRICS_PORT` serves HTTP, business, event, database and audit metrics.

## Tiers

| Tier | Namespace | Here |
|---|---|---|
| 1 — platform-shared | `platform_*` | Library-emitted only |
| 2 — domain-shared | `iam_*` | None adopted |
| 3 — service-specific | `iam_group_mapping_*` | Twelve metrics, owned by this service (`iam_group_mapping_audit_write_failures_total` was removed with the platform-audit adoption) |

**Namespace selection rules (decision tree):**

1. Can the metric be emitted by services across multiple domains (IAM, Workflow, Billing, Tender, etc.) with identical semantics? → `platform_*`
2. If not, can it be emitted by multiple IAM services with identical semantics? → `iam_*`
3. Otherwise → `iam_group_mapping_<metric>`

None of this service's own metrics qualify for Tier 1 or Tier 2: group-mapping writes, GM-I1 resolution, offboarding cascade, cache invalidations and department-catalog event processing are all semantically unique to this service.

Decision tree: can services in **every domain** emit it with identical
meaning → `platform_*`. Otherwise, can **several IAM services** → `iam_*`.
Otherwise → `iam_group_mapping_<metric>`. The Tier 3 prefix comes from
`Config.Domain` (`iam`) and the service name (`group-mapping`).

## Identity and required labels

Every series carries `domain`, `environment` and `service`. `version` is
only on `platform_build_info`. They are injected once, so instrumentation
code cannot omit or misspell them (rule 8):

| Label | Value | Injected by |
|---|---|---|
| `domain` | `iam` (`observability.Domain`) | `gincommon.Config.Domain` for gincommon and business collectors; the same value in `events.MetricsIdentity` and `pgmetrics.Identity` (`initMetrics`, `cmd/group-mapping/telemetry.go`) |
| `environment` | `dev` \| `test` \| `staging` \| `prod`, normalized from `ENVIRONMENT` by `observability.MetricsEnvironment` (`development`/`local` → `dev`, `production` → `prod`) | same |
| `service` | `APP_NAME`, else `group-mapping` | same |

The identity is fixed for the process. gincommon panics at startup when a
second `ObservabilityMiddlewares` call (the internal listener's engine) names
a different identity, so `NewRouter` receives the same build version as
`setupTelemetry` (`identity_test.go`).

The ServiceMonitor sets `honorLabels: true`. Without it,
prometheus-operator's own `service` target label (the Kubernetes Service
name) overrides the app's and renames it `exported_service`, which breaks
cross-service aggregation on `service`.

Prohibited everywhere: the registry's `user_id`, `email`, `tenant_id`,
`request_id`, `event_id`, `session_id`, and this service's additions
`actor_id`, `group_name`, `group_key`, `department_id`, `trace_id`,
`span_id`. Producer-controlled `event_type` values are capped (see below).

## Tier 1: `platform_*`

None emitted by the service itself. The consumer of
`tenant-lifecycle-groupmap-q` is an ordinary message consumer, so its
throughput and failure metrics are the platform's, and platform-events' SQS
consumer records them around the handler `Pipeline` builds. The service adds
no counting layer of its own:

| Metric | Meaning here |
|---|---|
| `platform_messages_received_total{queue}` | Every delivery received |
| `platform_messages_processed_total{queue,event_type}` | The handler returned nil and the message is acknowledged. Includes inbox duplicates and ignored unknown types. A permanent reject `Pipeline` forwarded to the DLQ is **not** counted here: platform-events attributes that forward as `explicit` and counts it only in `platform_dlq_messages_total` |
| `platform_messages_failed_total{queue,event_type,reason}` | `malformed` (body is not an envelope), `decode_error` (Glue payload failed to decode), `handler_error`, `handler_panic`, `dead_letter_error` |
| `platform_retry_total{operation,event_type}` | Failed deliveries left for SQS to redeliver (`operation="consume"`) |
| `platform_dlq_messages_total{operation,event_type,reason}` | Messages platform-events forwarded to the DLQ: `malformed`, `decode_error`, `max_receive_count` (the 5th delivery, after `DeadLetterHandler`), and `explicit` (this service's permanent rejects, forwarded by `Pipeline` through `DLQPublisher.SendToDLQ`) |
| `platform_duplicate_messages_total{queue,event_type}` | Inbox duplicates skipped (platform-events `inbox.Handler`) |

These counters do not partition `received`, so do not alert on
`received = processed + failed + dead-lettered`:

- A malformed or undecodable message counts as `failed`
  (`malformed`/`decode_error`) **and**, once forwarded, as dead-lettered
  under the same reason.
- A permanent reject `Pipeline` forwards counts only as dead-lettered
  (`reason="explicit"`).
- The 5th delivery counts only as dead-lettered
  (`reason="max_receive_count"`), unless the dead-letter handler or the
  forward fails. That counts as `failed{reason="dead_letter_error"}` instead
  and leaves the message on the queue for SQS's own redrive
  (`GroupMappingDLQForwardFailing`).

`queue` is the logical queue name, never the URL. `event_type` is
producer-controlled: platform-events folds unexpected types into
`__other__`, and `TenantMembershipsPurged` is pre-registered with
`events.WithEventTypes`.

## Tier 2: `iam_*`

None adopted. The IAM domain registry's eight metrics (all still
`proposed`; listed in [`metric-registry.md`](metric-registry.md#tier-2-domain-shared-metrics))
measure authentication, tenant resolution, identity sync, realm operations,
RLS violations, session revocation and lifecycle-event recency — none of
which this service does. GM-I1 resolves *groups to mappings*, not tenants,
and the offboarding consumer has no recency guard. The standard forbids a
service inventing a domain metric (rule 11), so a candidate goes to
governance first (see [Proposals](#proposals-for-governance)).

## Tier 3: `iam_group_mapping_*`

Every metric only this service can emit. [`metric-registry.md`](metric-registry.md#tier-3-service-specific-metrics)
gives labels and allowed values; `.claude/operations.md` explains each one.

| Metric | Type |
|---|---|
| `iam_group_mapping_writes_total{mapping_type,result}` | counter |
| `iam_group_mapping_resolution_calls_total{result}` | counter |
| `iam_group_mapping_tenant_offboarding_cascade_total{result}` | counter |
| `iam_group_mapping_cache_requests_total{key,result}` | counter |
| `iam_group_mapping_cache_hit_ratio{key}` | gauge |
| `iam_group_mapping_cache_invalidation_failures_total` | counter |
| `iam_group_mapping_catalog_invalidations_total{result}` | counter |
| `iam_group_mapping_unknown_event_acknowledged_total{consumer,event_type}` | counter |
| `iam_group_mapping_db_up` | gauge |
| `iam_group_mapping_dead_lettered_messages_total{queue,event_type,reason}` | counter |
| `iam_group_mapping_request_timeouts_total{route}` | counter |

- **`iam_group_mapping_dead_lettered_messages_total`** carries the service's
  own DLQ reasons, which platform-events cannot know: `retries_exhausted`
  (the 5th delivery, counted by `DeadLetterHandler`) and the permanent
  rejects `schema_violation`, `malformed_envelope`, `payload_mismatch` and
  `stale_purge`. The rejects are forwarded on first delivery as the original
  SQS message, with the reason in its `DLQReason` attribute. platform-events
  counts those forwards only as `reason="explicit"`, so the alerts read this
  metric. It is pre-initialized at 0 under every reason for
  `TenantMembershipsPurged`, because purges are rare and `increase()` would
  otherwise miss the first one.
- **`iam_group_mapping_request_timeouts_total`** counts requests this
  service's handlers answered `503 request_timeout` (a request deadline or
  statement timeout expired). It is recorded in `respondDomainError` and
  pre-initialized at 0 for every `/api/*` and `/internal/*` route template.
  It exists because gincommon's `platform_http_request_timeouts_total` counts
  only a timeout no handler answered, and these handlers always answer.
  `GroupMappingRequestTimeouts` fires on either.
- **`iam_group_mapping_catalog_invalidations_total{result}`**: counts every
  `gm:departments` cache invalidation the catalog consumer triggers on
  `DepartmentCatalogChanged` (result `success` or `error`). Pre-initialized
  at 0 for both values. A sustained `error` rate means the catalog consumer
  is receiving events but cannot reach Valkey — the 600s TTL self-heals, but
  `GroupMappingCatalogInvalidationFailing` warns so the Valkey issue is not
  silently masked. Consumers: `offboarding_consumer`, `catalog_consumer`.
- **`iam_group_mapping_unknown_event_acknowledged_total`**: `event_type` is
  producer-controlled, so it is capped at 20 values plus `other`.

Alert wiring for the consumer: `GroupMappingConsumedSchemaViolation` pages on
`reason="schema_violation"`; `GroupMappingPurgeMessageDeadLettered` on every
other reason and on `platform_messages_failed_total{reason="decode_error"}`;
`GroupMappingPurgeMessageMalformed` on
`platform_messages_failed_total{reason="malformed"}` (the body is forwarded
to the DLQ, but the purge did not apply).

Recording rules are `iam_group_mapping:<metric>:<operation>`.

## Library metrics

Shared libraries emit these families on this service's `/metrics`, and the
service cannot rename them. They are `tier: library` in the inventory: they
are exempt from the Tier 3 namespace rule, but must match the registry
mirror's type, labels and status, and prohibited labels are still checked.
Most are `registry_status: proposed`; every alert reading one carries
`metric_status: proposed` (CI enforces it). The full list is in
[`metric-registry.md`](metric-registry.md#library-metrics).

| Owner | Non-compliance to raise upstream |
|---|---|
| platform-gincommon | `platform_http_request_size_bytes`/`platform_http_response_size_bytes` histograms are not `_seconds` (the registry's `unit: bytes` exception awaits ratification) |
| platform-events | `platform_library_info` sits in the `platform_` namespace while still `proposed` |
| platform-pgcommon | `platform_db_transaction_retries_total` overlaps `platform_retry_total` |

## CI enforcement

| Check | Where | What it enforces |
|---|---|---|
| `check-metrics-standard.py` | `make metrics-check`, `validate-chart.sh` | Inventory vs registry mirror: tiers, `_total`/`_seconds` suffixes, required labels injected centrally, label vocabulary and values, prohibited labels, library entries' registry status. Every metric referenced by rules, promtool tests, both dashboards, the prometheus-adapter rule, the HPA and the CI health scripts is in the inventory with allowed labels. An alert reading a proposed metric carries `metric_status: proposed`. A removed pre-standard library name is an error anywhere, comments included |
| `render-metric-registry.py --check` | `make metrics-check`, `validate-chart.sh` | [`metric-registry.md`](metric-registry.md) matches the inventory, registry mirror and rules (`make metrics-inventory` regenerates it) |
| platform-gincommon `metricslint check` + `refs` | `make metrics-lint` (`.github/scripts/metricslint.sh`), `validate-quality.yml` | The central registry's own linter: the scrape `TestMetricsContract_ScrapeMatchesInventory` writes (`METRICS_SCRAPE_OUT`) passes `check` (proposed library entries warn), and `refs deploy docs` finds no legacy or unregistered name |
| `metrics_contract_test.go` | `make test-unit` | The real `/metrics` wiring matches the inventory: type, labels, required labels, prohibited labels |
| promtool `check rules` + `test rules` | `validate-chart.sh` | Rules are valid; alerts and burn-rate SLOs fire as intended (`deploy/monitoring/tests/`) |
| Monitoring drift | `validate-chart.sh` | The flat `deploy/monitoring/*.yml` equal the chart's rendered service `PrometheusRule` (the `-platform-audit` one has no flat copy: `validate-chart.sh` instead checks it renders with every `<service>`/`<environment>`/`<mode>` placeholder filled and passes `promtool check rules`) |
| Runbook anchors | `validate-chart.sh` | Every alert's `runbook_url` resolves to a heading in [`runbooks.md`](runbooks.md) |

## Changing a metric

Rules 10 to 12 of the standard apply: services do not invent shared metrics.

1. Classify it with the decision tree. A shared name must already be in the
   central registry (and `canonical` before the service emits it); never add
   it to `metrics-registry.yaml` yourself — sync the mirror from the
   gincommon release that carries it.
2. Add or change it in `internal/observability/metrics.go` and in
   `metrics-inventory.yaml`, including labels and fixed values.
3. Counters end in `_total` and histograms in `_seconds`. Never add
   `domain`, `environment` or `service` per call site.
4. Run `make metrics-inventory`, `make metrics-check` and
   `go test ./cmd/group-mapping/ -run TestMetricsContract`.
5. Renaming or removing a metric is a breaking change under `VERSIONING.md`.

### Proposals for governance

Not adopted. Each needs registry ratification before any service emits it:

| Proposed metric | Would replace here | Status |
|---|---|---|
| `platform_queue_depth{queue}` / `platform_dlq_depth{queue}` | CloudWatch `aws_sqs_approximate_*` behind `GroupMappingOffboardingQueueStalled` / `GroupMappingOffboardingDLQGrowing` (and `GroupMappingSQSCloudWatchMetricsAbsent`) | Registry-proposed. **Emitted** since `SQS_QUEUE_DEPTH_INTERVAL` (platform-events `WithQueueDepthMetrics`) and graphed on the dashboards; the alerts move to them once governance ratifies the metrics |
| `platform_dependency_request_seconds{dependency,operation}` for HTTP clients | Catalog Service calls (no metric today) | Registry-proposed |
| An IAM domain metric for group-to-role resolution (for example `iam_group_resolution_total{outcome}`) | `iam_group_mapping_resolution_calls_total` | New; only if another IAM service resolves groups with identical semantics |

## SLOs

Recording rules and burn-rate alerts in `slo-rules.yml` (chart group
`group-mapping-jit-config.slo.*`):

| SLO | SLI (recording rule) | Target | Alerts |
|---|---|---|---|
| SLO-1 GM-I1 latency | `iam_group_mapping:gm_i1_latency_sli:ratio_rate_{5m,30m,1h,6h}`: share of GM-I1 requests within 100 ms (`platform_http_request_duration_seconds`, `le="0.1"`) | 99% | `GroupMappingSLO1_GMI1LatencyFastBurn` (14.4×, 5m+1h, page), `GroupMappingSLO1_GMI1LatencySlowBurn` (6×, 6h+30m, ticket) |
| SLO-2 write errors | `iam_group_mapping:write_error_rate:ratio_rate_{5m,30m,1h,6h}` over `iam_group_mapping_writes_total`, gated on `iam_group_mapping:writes:rate_1h > 0.01` | 99.9% | `GroupMappingSLO2_WriteErrorRateFastBurn` (page), `GroupMappingSLO2_WriteErrorRateSlowBurn` (ticket) |
| SLO-3 offboarding | `iam_group_mapping:offboarding_error_rate:ratio_rate_5m` over `iam_group_mapping_tenant_offboarding_cascade_total` | no errors | `GroupMappingSLO3_OffboardingErrorRateElevated` (ticket) |

## HPA

The HPA scales on CPU and, when `autoscaling.targetRPSPerReplica > 0`, on the
custom metric `iam_group_mapping_requests_per_second`, which
prometheus-adapter derives from `platform_http_requests_total`
(`deploy/monitoring/prometheus-adapter-rule.yaml`). Apply the adapter rule
before the HPA needs it; `kubectl describe hpa` showing `<unknown>` for the
RPS metric means it is missing, and the HPA scales on CPU in the meantime.
