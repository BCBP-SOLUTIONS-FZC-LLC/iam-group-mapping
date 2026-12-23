# Metric registry: group-mapping

<!-- Generated from deploy/monitoring/metrics-inventory.yaml, deploy/monitoring/metrics-registry.yaml and the flat rule files by `make metrics-inventory`. Do not edit. -->

Every series served on this service's `/metrics` carries the centrally injected const labels `domain`, `environment`, `service` (`domain="iam"`, `service="group-mapping"`). `version` exists only on `platform_build_info`. Service-specific metrics use the prefix `iam_group_mapping_` and recording rules `iam_group_mapping:`.

The semantic definitions of shared (`platform_*`, `iam_*`) metrics are the central registry's: platform-gincommon `docs/observability/metric-registry.md`.

## Tier 1: platform-shared metrics emitted by this service

None. Every `platform_*` family on `/metrics` is emitted by a shared library (see [Library metrics](#library-metrics)).

## Tier 2: domain-shared metrics

None adopted. The `iam` domain registry lists the metrics below; this service emits none of them.

| Metric | Type | Registry status | Labels | Meaning |
|---|---|---|---|---|
| `iam_auth_events_total` | counter | proposed | `event_type`, `outcome` | (IAM registry) authentication events (login, logout, token refresh, MFA challenge). |
| `iam_tenant_resolution_total` | counter | proposed | `strategy`, `outcome` | (IAM registry) attempts to resolve the tenant of a request or event. |
| `iam_identity_sync_total` | counter | proposed | `source`, `outcome` | (IAM registry) identity records synchronised from an external identity source. |
| `iam_realm_operations_total` | counter | proposed | `operation`, `outcome` | (IAM registry) administrative realm operations. |
| `iam_rls_violations_total` | counter | proposed | `violation_type` | (IAM registry) row-level-security violations recorded in the service's rls_violation_log. |
| `iam_auth_session_revoke_failed_total` | counter | proposed | `reason` | (IAM registry) RevokeUserSessions calls that errored or returned non-2xx. |
| `iam_lifecycle_event_skipped_total` | counter | proposed | `event_type` | (IAM registry) tenant lifecycle events skipped by the recency guard (EVT-14). |
| `iam_lifecycle_event_lag_seconds` | histogram | proposed | `event_type` | (IAM registry) envelope time to apply time of a tenant lifecycle event. |

## Tier 3: service-specific metrics

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `iam_group_mapping_writes_total` | counter | `mapping_type`, `result`<br>`mapping_type` ∈ `dept_role`, `dept`, `tenant_role`<br>`result` ∈ `success`, `rejected`, `canceled`, `error` | GM-2/GM-4/GM-5 reconcile writes by mapping type and result. result="rejected" covers 4xx outcomes (validation, role_assignment_forbidden, mapping_conflict, department_not_in_catalog) — the caller's error, excluded from the write-path error-rate SLO denominator. |
| `iam_group_mapping_write_duration_seconds` | histogram | `mapping_type`, `result`<br>`mapping_type` ∈ `dept_role`, `dept`, `tenant_role`<br>`result` ∈ `success`, `rejected`, `canceled`, `error` | GM-2/GM-4/GM-5 reconcile write end-to-end latency (write-slot queue time + advisory-lock wait inside withTenantTx + DB write), by mapping type and result. Measured from before acquireWrite to after the repository returns, so it captures slot contention under load. Buckets: .025 .05 .1 .25 .5 1 2.5 5 (seconds). Feeds p99 write-latency alerts and SLO-4. Source: `internal/core/service/group_mapping_service.go (ReplaceDeptRoleMappings, ReplaceDeptMappings, ReplaceTenantRoleMappings)`. |
| `iam_group_mapping_resolution_calls_total` | counter | `result`<br>`result` ∈ `success`, `canceled`, `error` | GM-I1 JIT group-resolution calls by result. |
| `iam_group_mapping_resolution_duration_seconds` | histogram | `result`<br>`result` ∈ `success`, `canceled`, `error` | GM-I1 live Postgres group-resolution latency (all three mapping tables in one transaction), by result. Buckets: .005 .01 .025 .05 .1 .2 .5 1 (seconds). SLO target: p99 ≤ 50 ms, p99.9 ≤ 200 ms. Source: `internal/core/service/group_mapping_service.go (ResolveGroups)`. |
| `iam_group_mapping_tenant_offboarding_cascade_total` | counter | `result`<br>`result` ∈ `success`, `error` | TenantMembershipsPurged cascades by result. Pre-initialized at 0 so GroupMappingOffboardingCascadeFailing fires on the first sustained error. |
| `iam_group_mapping_cache_requests_total` | counter | `key`, `result`<br>`key` ∈ `gm:departments`, `gm:mappings`, `gm:roles`<br>`result` ∈ `hit`, `miss` | Cache lookups by region (gm:departments for GM-4 department validation, gm:mappings for GM-1/GM-3/GM-6 admin reads, gm:roles for GM-5 role validation — ADR-0009) and result. |
| `iam_group_mapping_cache_hit_ratio` | gauge | `key`<br>`key` ∈ `gm:departments`, `gm:mappings`, `gm:roles` | Hit ratio since process start, by cache region. gm:roles added ADR-0009. |
| `iam_group_mapping_cache_invalidation_failures_total` | counter | - | Post-commit gm:mappings invalidations that failed after retry — admin reads for that tenant may be stale for up to the 120 s TTL. |
| `iam_group_mapping_unknown_event_acknowledged_total` | counter | `consumer`, `event_type`<br>`consumer` ∈ `offboarding_consumer`, `catalog_consumer`, `roles_consumer` | Events acked with no wired handler, by consumer and event_type (capped at 20 values + "other" to bound cardinality). roles_consumer added in ADR-0009. |
| `iam_group_mapping_catalog_invalidations_total` | counter | `result`<br>`result` ∈ `success`, `error` | gm:departments cache invalidations triggered by DepartmentCatalogChanged events from catalog-groupmap-q, by result. Pre-initialized at 0 so GroupMappingCatalogInvalidationFailing fires on the first sustained error. Source: `internal/adapter/inbound/consumer/catalog_consumer.go (CatalogConsumer.Handle)`. |
| `iam_group_mapping_roles_invalidations_total` | counter | `result`<br>`result` ∈ `success`, `error` | gm:roles cache invalidations triggered by RoleCatalogChanged events from catalog-groupmap-roles-q, by result. ADR-0009 (Option C — dynamic roles). Source: `internal/adapter/inbound/consumer/roles_consumer.go (RolesConsumer.Handle)`. |
| `iam_group_mapping_dead_lettered_messages_total` | counter | `queue`, `event_type`, `reason`<br>`queue` ∈ `tenant-lifecycle-groupmap-q`, `catalog-groupmap-roles-q`<br>`reason` ∈ `retries_exhausted`, `malformed_envelope`, `payload_mismatch`, `stale_purge`, `schema_violation` | Messages on their way to the DLQ, under this service's reason. retries_exhausted = 5th and last delivery (platform-events then forwards as platform_dlq_messages_total{reason=max_receive_count}). Other reasons are permanent rejects forwarded on first delivery (platform counts them as reason=explicit only). Pre-initialized at 0 for TenantMembershipsPurged. Source: `internal/adapter/inbound/consumer (DeadLetterHandler, routeRejectsToDLQ)`. |
| `iam_group_mapping_catalog_request_seconds` | histogram | `outcome`<br>`outcome` ∈ `success`, `error` | Per-call latency for CAT-I1 GET /api/v1/internal/departments, by outcome. Feeds the p99 latency alert for the Catalog Service dependency (GM-GAP-005). Source: `internal/adapter/outbound/catalogclient/client.go (fetchDepartments)`. |
| `iam_group_mapping_roles_catalog_request_seconds` | histogram | `outcome`<br>`outcome` ∈ `success`, `error` | Per-call latency for CAT-I3 GET /api/v1/internal/roles, by outcome. ADR-0009. Feeds latency alerting for the Catalog roles dependency. Source: `internal/adapter/outbound/catalogclient/roles_client.go (fetchFromCatalog)`. |
| `iam_group_mapping_db_up` | gauge | - | 1 if the last real Postgres readiness ping succeeded, else 0. |
| `iam_group_mapping_request_timeouts_total` | counter | `route` | Requests this service's handlers answered 503 request_timeout (the 15 s request deadline or a Postgres statement timeout expired), by gin route template. Pre-initialized at 0 for every /api and /internal route. Source: `internal/adapter/inbound/http (respondDomainError)`. |

## Library metrics

Emitted by the shared libraries on this service's `/metrics` under the same identity. The service cannot rename them. An alert that reads a `proposed` one carries `metric_status: proposed`.

| Metric | Owner | Type | Registry status | Labels |
|---|---|---|---|---|
| `platform_build_info` | platform-gincommon | gauge | proposed | `version` |
| `platform_http_requests_total` | platform-gincommon | counter | proposed | `method`, `route`, `status_class`, `error_class` |
| `platform_http_request_duration_seconds` | platform-gincommon | histogram | proposed | `method`, `route`, `status_class`, `error_class` |
| `platform_http_request_size_bytes` | platform-gincommon | histogram | proposed | `method`, `route`, `status_class`, `error_class` |
| `platform_http_response_size_bytes` | platform-gincommon | histogram | proposed | `method`, `route`, `status_class`, `error_class` |
| `platform_http_active_requests` | platform-gincommon | gauge | proposed | `route` |
| `platform_http_request_timeouts_total` | platform-gincommon | counter | proposed | `method`, `route` |
| `platform_http_panics_total` | platform-gincommon | counter | proposed | `method`, `route` |
| `platform_http_rate_limited_requests_total` | platform-gincommon | counter | proposed | `method`, `route` |
| `platform_unclassified_errors_total` | platform-gincommon | counter | canonical | `transport` |
| `platform_dependency_request_seconds` | platform-gincommon | histogram | proposed | `dependency`, `operation`, `outcome`<br>`outcome` ∈ `success`, `error` |
| `platform_messages_received_total` | platform-events | counter | canonical | `queue` |
| `platform_messages_processed_total` | platform-events | counter | canonical | `queue`, `event_type` |
| `platform_messages_failed_total` | platform-events | counter | canonical | `queue`, `event_type`, `reason`<br>`reason` ∈ `malformed`, `decode_error`, `handler_error`, `handler_panic`, `dead_letter_error` |
| `platform_retry_total` | platform-events | counter | canonical | `operation`, `event_type`<br>`operation` ∈ `consume`, `outbox_publish` |
| `platform_dlq_messages_total` | platform-events | counter | canonical | `operation`, `event_type`, `reason`<br>`operation` ∈ `consume`, `outbox_publish`<br>`reason` ∈ `malformed`, `decode_error`, `max_receive_count`, `explicit`, `max_attempts` |
| `platform_duplicate_messages_total` | platform-events | counter | proposed | `queue`, `event_type` |
| `platform_message_processing_duration_seconds` | platform-events | histogram | proposed | `queue`, `event_type` |
| `platform_message_timeouts_total` | platform-events | counter | proposed | `queue`, `event_type`, `operation` |
| `platform_messages_in_flight` | platform-events | gauge | proposed | `queue` |
| `platform_queue_depth` | platform-events | gauge | proposed | `queue` |
| `platform_dlq_depth` | platform-events | gauge | proposed | `queue` |
| `platform_event_propagation_seconds` | platform-events | histogram | proposed | `queue`, `event_type` |
| `platform_telemetry_label_overflow_total` | platform-events | counter | proposed | `label` |
| `platform_outbox_errors_total` | platform-events | counter | proposed | `operation` |
| `platform_outbox_dead_letter_operations_total` | platform-events | counter | proposed | `operation` |
| `platform_library_info` | platform-events | gauge | proposed | `library`, `library_version` |
| `platform_db_queries_total` | platform-pgcommon | counter | proposed | `pool`, `operation`, `outcome`<br>`outcome` ∈ `success`, `error` |
| `platform_db_query_duration_seconds` | platform-pgcommon | histogram | proposed | `pool`, `operation` |
| `platform_db_pool_acquires_total` | platform-pgcommon | counter | proposed | `pool`, `outcome`<br>`outcome` ∈ `success`, `error` |
| `platform_db_pool_acquire_duration_seconds` | platform-pgcommon | histogram | proposed | `pool` |
| `platform_db_slow_queries_total` | platform-pgcommon | counter | proposed | `pool` |
| `platform_db_transaction_retries_total` | platform-pgcommon | counter | proposed | `pool`, `reason`<br>`reason` ∈ `deadlock`, `serialization` |
| `platform_db_transaction_retries_exhausted_total` | platform-pgcommon | counter | proposed | `pool`, `reason`<br>`reason` ∈ `deadlock`, `serialization` |
| `platform_db_pool_connections` | platform-pgcommon | gauge | proposed | `pool`, `state`<br>`state` ∈ `idle`, `acquired`, `constructing` |
| `platform_db_pool_max_connections` | platform-pgcommon | gauge | proposed | `pool` |
| `platform_db_pool_empty_acquires_total` | platform-pgcommon | counter | proposed | `pool` |
| `platform_audit_deliveries_total` | platform-audit | counter | canonical | `operation`, `outcome`, `reason`<br>`operation` ∈ `outbox_deliver`, `buffer_deliver`, `sync_write`<br>`outcome` ∈ `success`, `failure`, `error`<br>`reason` ∈ `delivered`, `retry`, `skew`, `not_admitted`, `rejected`, `invalid` |
| `platform_audit_delivery_lag_seconds` | platform-audit | histogram | canonical | `operation`<br>`operation` ∈ `outbox_deliver`, `buffer_deliver` |
| `platform_audit_pending_entries` | platform-audit | gauge | canonical | - |
| `platform_audit_waiting_entries` | platform-audit | gauge | canonical | - |
| `platform_audit_failed_entries` | platform-audit | gauge | canonical | - |
| `platform_audit_disposed_entries` | platform-audit | gauge | canonical | - |
| `platform_audit_oldest_pending_age_seconds` | platform-audit | gauge | canonical | - |
| `platform_audit_oldest_failed_age_seconds` | platform-audit | gauge | canonical | - |
| `platform_audit_invalid_entries_total` | platform-audit | counter | canonical | `reason`<br>`reason` ∈ `key`, `tenant_id`, `required_field`, `occurred_at`, `actor`, `target`, `ip_address`, `metadata`, `nul_character`, `insert_rejected` |
| `platform_audit_buffer_dropped_total` | platform-audit | counter | canonical | `reason`<br>`reason` ∈ `overflow`, `attempts`, `shutdown` |
| `platform_audit_buffer_entries` | platform-audit | gauge | canonical | - |
| `platform_audit_delivery_enabled` | platform-audit | gauge | canonical | - |
| `platform_audit_errors_total` | platform-audit | counter | canonical | `operation`<br>`operation` ∈ `claim`, `backlog_query`, `mark_delivered`, `mark_retry`, `mark_failed`, `release_lease`, `lease_lost`, `purge` |
| `platform_audit_batch_fallbacks_total` | platform-audit | counter | canonical | `reason`<br>`reason` ∈ `batch_too_large`, `whole_call_rejected` |
| `platform_audit_runner_last_tick_timestamp_seconds` | platform-audit | gauge | canonical | `operation`<br>`operation` ∈ `outbox_deliver`, `buffer_deliver` |
| `platform_audit_runner_up` | platform-audit | gauge | canonical | `operation`<br>`operation` ∈ `outbox_deliver`, `buffer_deliver` |
| `platform_audit_runner_stall_threshold_seconds` | platform-audit | gauge | canonical | `operation`<br>`operation` ∈ `outbox_deliver`, `buffer_deliver` |

## Recording rules and alerts

| Rule | Kind | Group | Severity | Metric status |
|---|---|---|---|---|
| [`GroupMappingDown`](runbooks.md#groupmappingdown) | alert | `group_mapping_availability` | page | - |
| [`GroupMappingReplicasMissing`](runbooks.md#groupmappingreplicasmissing) | alert | `group_mapping_availability` | warning | - |
| [`GroupMappingNotReady`](runbooks.md#groupmappingnotready) | alert | `group_mapping_availability` | page | - |
| [`GroupMappingDatabaseDown`](runbooks.md#groupmappingdatabasedown) | alert | `group_mapping_availability` | page | - |
| [`GroupMappingHighErrorRate`](runbooks.md#groupmappinghigherrorrate) | alert | `group_mapping_errors` | warning | proposed |
| [`GroupMappingCriticalErrorRate`](runbooks.md#groupmappingcriticalerrorrate) | alert | `group_mapping_errors` | page | proposed |
| [`GroupMappingCatalogServiceUnavailable`](runbooks.md#groupmappingcatalogserviceunavailable) | alert | `group_mapping_errors` | warning | proposed |
| [`GroupMappingRequestTimeouts`](runbooks.md#groupmappingrequesttimeouts) | alert | `group_mapping_errors` | warning | proposed |
| [`GroupMappingResolutionCanceledHigh`](runbooks.md#groupmappingresolutioncanceledhigh) | alert | `group_mapping_errors` | warning | - |
| [`GroupMappingResolutionHotPathLatency`](runbooks.md#groupmappingresolutionhotpathlatency) | alert | `group_mapping_latency` | warning | proposed |
| [`GroupMappingHighLatency`](runbooks.md#groupmappinghighlatency) | alert | `group_mapping_latency` | warning | proposed |
| [`GroupMappingCriticalLatency`](runbooks.md#groupmappingcriticallatency) | alert | `group_mapping_latency` | page | proposed |
| [`GroupMappingCacheHitRatioLow`](runbooks.md#groupmappingcachehitratiolow) | alert | `group_mapping_cache` | warning | - |
| [`GroupMappingCacheInvalidationFailures`](runbooks.md#groupmappingcacheinvalidationfailures) | alert | `group_mapping_cache` | warning | - |
| [`GroupMappingCatalogInvalidationFailing`](runbooks.md#groupmappingcataloginvalidationfailing) | alert | `group_mapping_cache` | warning | - |
| [`GroupMappingRolesInvalidationFailing`](runbooks.md#groupmappingrolesinvalidationfailing) | alert | `group_mapping_cache` | warning | - |
| [`GroupMappingOffboardingCascadeFailing`](runbooks.md#groupmappingoffboardingcascadefailing) | alert | `group_mapping_offboarding` | page | - |
| [`GroupMappingSQSReceiveErrors`](runbooks.md#groupmappingsqsreceiveerrors) | alert | `group_mapping_offboarding` | warning | proposed |
| [`GroupMappingSQSDeleteErrors`](runbooks.md#groupmappingsqsdeleteerrors) | alert | `group_mapping_offboarding` | warning | proposed |
| [`GroupMappingPurgeMessageMalformed`](runbooks.md#groupmappingpurgemessagemalformed) | alert | `group_mapping_offboarding` | page | - |
| [`GroupMappingPurgeMessageDeadLettered`](runbooks.md#groupmappingpurgemessagedeadlettered) | alert | `group_mapping_offboarding` | page | - |
| [`GroupMappingDLQForwardFailing`](runbooks.md#groupmappingdlqforwardfailing) | alert | `group_mapping_offboarding` | warning | - |
| [`GroupMappingConsumedSchemaViolation`](runbooks.md#groupmappingconsumedschemaviolation) | alert | `group_mapping_offboarding` | page | - |
| [`GroupMappingOffboardingQueueStalled`](runbooks.md#groupmappingoffboardingqueuestalled) | alert | `group_mapping_offboarding` | warning | - |
| [`GroupMappingOffboardingDLQGrowing`](runbooks.md#groupmappingoffboardingdlqgrowing) | alert | `group_mapping_offboarding` | ticket | - |
| [`GroupMappingSQSCloudWatchMetricsAbsent`](runbooks.md#groupmappingsqscloudwatchmetricsabsent) | alert | `group_mapping_offboarding` | ticket | - |
| [`GroupMappingConsumerHandlerErrors`](runbooks.md#groupmappingconsumerhandlererrors) | alert | `group_mapping_offboarding` | warning | - |
| `iam_group_mapping:db_query_error_ratio:rate5m` | recording | `group_mapping_postgres` | - | - |
| `iam_group_mapping:db_query_duration_seconds:p99_5m` | recording | `group_mapping_postgres` | - | - |
| `iam_group_mapping:db_pool_acquire_error_ratio:rate5m` | recording | `group_mapping_postgres` | - | - |
| `iam_group_mapping:db_pool_utilization:ratio` | recording | `group_mapping_postgres` | - | - |
| [`GroupMappingDBPoolSaturated`](runbooks.md#groupmappingdbpoolsaturated) | alert | `group_mapping_postgres` | warning | proposed |
| [`GroupMappingDBPoolAcquireErrors`](runbooks.md#groupmappingdbpoolacquireerrors) | alert | `group_mapping_postgres` | page | proposed |
| [`GroupMappingDBQueryErrorRatioHigh`](runbooks.md#groupmappingdbqueryerrorratiohigh) | alert | `group_mapping_postgres` | warning | proposed |
| [`GroupMappingDBQueryLatencyHigh`](runbooks.md#groupmappingdbquerylatencyhigh) | alert | `group_mapping_postgres` | warning | proposed |
| [`GroupMappingDBRetriesExhausted`](runbooks.md#groupmappingdbretriesexhausted) | alert | `group_mapping_postgres` | warning | proposed |
| [`GroupMappingDBSlowQueriesSustained`](runbooks.md#groupmappingdbslowqueriessustained) | alert | `group_mapping_postgres` | ticket | proposed |
| [`GroupMappingWriteLatencyHigh`](runbooks.md#groupmappingwritelatencyhigh) | alert | `group_mapping_service_latency` | warning | - |
| [`GroupMappingResolutionLatencyHigh`](runbooks.md#groupmappingresolutionlatencyhigh) | alert | `group_mapping_service_latency` | warning | - |
| `iam_group_mapping:gm_i1_latency_sli:ratio_rate_5m` | recording | `group-mapping-jit-config.slo.records` | - | - |
| `iam_group_mapping:gm_i1_latency_sli:ratio_rate_30m` | recording | `group-mapping-jit-config.slo.records` | - | - |
| `iam_group_mapping:gm_i1_latency_sli:ratio_rate_1h` | recording | `group-mapping-jit-config.slo.records` | - | - |
| `iam_group_mapping:gm_i1_latency_sli:ratio_rate_6h` | recording | `group-mapping-jit-config.slo.records` | - | - |
| `iam_group_mapping:write_error_rate:ratio_rate_5m` | recording | `group-mapping-jit-config.slo.records` | - | - |
| `iam_group_mapping:write_error_rate:ratio_rate_30m` | recording | `group-mapping-jit-config.slo.records` | - | - |
| `iam_group_mapping:write_error_rate:ratio_rate_1h` | recording | `group-mapping-jit-config.slo.records` | - | - |
| `iam_group_mapping:write_error_rate:ratio_rate_6h` | recording | `group-mapping-jit-config.slo.records` | - | - |
| `iam_group_mapping:writes:rate_1h` | recording | `group-mapping-jit-config.slo.records` | - | - |
| `iam_group_mapping:offboarding_error_rate:ratio_rate_5m` | recording | `group-mapping-jit-config.slo.records` | - | - |
| [`GroupMappingSLO1_GMI1LatencyFastBurn`](runbooks.md#groupmappingslo1_gmi1latencyfastburn) | alert | `group-mapping-jit-config.slo.burn` | page | proposed |
| [`GroupMappingSLO1_GMI1LatencySlowBurn`](runbooks.md#groupmappingslo1_gmi1latencyslowburn) | alert | `group-mapping-jit-config.slo.burn` | ticket | proposed |
| [`GroupMappingSLO2_WriteErrorRateFastBurn`](runbooks.md#groupmappingslo2_writeerrorratefastburn) | alert | `group-mapping-jit-config.slo.burn` | page | - |
| [`GroupMappingSLO2_WriteErrorRateSlowBurn`](runbooks.md#groupmappingslo2_writeerrorrateslowburn) | alert | `group-mapping-jit-config.slo.burn` | ticket | - |
| [`GroupMappingSLO3_OffboardingErrorRateElevated`](runbooks.md#groupmappingslo3_offboardingerrorrateelevated) | alert | `group-mapping-jit-config.slo.burn` | ticket | - |

## HPA metrics

Served by prometheus-adapter (`deploy/monitoring/prometheus-adapter-rule.yaml`).

| Metric | Status | Derived from |
|---|---|---|
| `iam_group_mapping_requests_per_second` | active | `platform_http_requests_total` |

## External metrics

Read by this service's alerts but exported by other systems, not by `/metrics`.

| Prefix | Exported by |
|---|---|
| `aws_sqs_*` | yet-another-cloudwatch-exporter |
| `kube_*` | kube-state-metrics |

## Label vocabulary

Labels of the shared metrics above, from the registry mirror.

| Label | Allowed values | Cardinality | Meaning |
|---|---|---|---|
| `dependency` | any | bounded | Logical name of a downstream dependency (e.g. postgres, valkey, catalog). |
| `domain` | `iam`, `workflow`, `billing`, `tender`, `notifications`, `documents` | fixed (one value per service) | Business domain that owns the emitting service. |
| `environment` | `local`, `dev`, `test`, `staging`, `prod` | fixed | Deployment environment, normalized from ENVIRONMENT (production -> prod, development/local -> dev) and passed explicitly to every library. The central vocabulary has no aliases. |
| `error_class` | `success`, `client_error`, `server_error` | fixed | Outcome class matching status_class. |
| `event_type` | any | bounded by emitter (cap 20 + other) | CloudEvents type of the message. Producers control it, so emitters must cap it (fold overflow into "other"). |
| `label` | `event_type` | fixed | Name of a label whose values were folded to bound cardinality. |
| `library` | any | fixed | Platform library reporting its build. |
| `library_version` | any | one per deployment | Module version of the library (devel for an unreleased build). |
| `method` | `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `OPTIONS`, `CONNECT`, `TRACE`, `OTHER` | fixed | HTTP request method; non-standard methods are OTHER. |
| `operation` | any | bounded | Registry-defined operation name. |
| `outcome` | `success`, `failure`, `error` | fixed | success: completed as intended; failure: rejected for a business reason; error: system or transport fault. Each metric uses a subset. |
| `pool` | any | a handful per service | Database pool name (Config.PoolName), static per deployment. |
| `queue` | any | one per queue the service consumes | Logical queue name (e.g. tenant-lifecycle-groupmap-q). Never a queue URL or ARN, because those carry account and region. |
| `reason` | any | bounded | Failure reason. The registry defines the values; they are not mirrored here. |
| `route` | any | bounded by registered routes | Gin route template, or unknown. Never the raw URL path. |
| `service` | any | one value per service | Deployable service name (platform-gincommon Config.ServiceName, i.e. APP_NAME or the service's built-in name). It never goes into a metric name. |
| `source` | any | bounded | Domain metric source (IAM registry). |
| `state` | `idle`, `acquired`, `constructing` | fixed | Connection pool connection state. |
| `status_class` | `2xx`, `4xx`, `5xx` | fixed | Response class. |
| `strategy` | any | bounded | Domain metric strategy (IAM registry). |
| `transport` | `http`, `grpc` | fixed | Inbound transport of the request (platform_unclassified_errors_total). |
| `version` | any | one per deploy | Build version of the binary. Only on platform_build_info. |
| `violation_type` | `cross_tenant_access`, `missing_or_invalid_guc`, `missing_primary_email`, `other` | fixed | Row-level-security violation class recorded in rls_violation_log (iam_rls_violations_total only). |

## Prohibited labels

Registry: `user_id`, `email`, `tenant_id`, `request_id`, `event_id`, `session_id`. This service adds: `actor_id`, `group_name`, `group_key`, `department_id`, `trace_id`, `span_id`, `role_id`.
