# Removed pre-standard metric names

Before the Enterprise Platform Observability Standard, this service's
metrics were `group_mapping_*`, its recording rules `group_mapping:*`, its
HPA metric `group_mapping_requests_per_second`, and the shared libraries
emitted unprefixed or pre-standard families (`http_*`, `events_*`, `sqs_*`,
`pgcommon_*`). Those names broke the standard: no domain in the service
namespace, no `domain`/`environment` labels, and library families outside
`platform_*`.

The standard's backward-compatibility process (emit both, migrate,
deprecate, remove) protects dashboards and alerts that already query the old
names. Neither this service nor any platform library had been deployed, so
there were no such series. The old names were **removed outright, with no
compatibility period**: nothing emits them, there are no recording-rule
aliases, and prometheus-adapter serves only the new HPA metric. The libraries
did the same (platform-gincommon `docs/observability/migration.md`).

## Service metrics

The Tier 3 rename adds the domain: `group_mapping_` → `iam_group_mapping_`.
Labels, label values and semantics are unchanged.

| Removed name | Replacement |
|---|---|
| `group_mapping_writes_total` | `iam_group_mapping_writes_total` |
| `group_mapping_resolution_calls_total` | `iam_group_mapping_resolution_calls_total` |
| `group_mapping_tenant_offboarding_cascade_total` | `iam_group_mapping_tenant_offboarding_cascade_total` |
| `group_mapping_cache_requests_total` | `iam_group_mapping_cache_requests_total` |
| `group_mapping_cache_hit_ratio` | `iam_group_mapping_cache_hit_ratio` |
| `group_mapping_cache_invalidation_failures_total` | `iam_group_mapping_cache_invalidation_failures_total` |
| `group_mapping_unknown_event_acknowledged_total` | `iam_group_mapping_unknown_event_acknowledged_total` |
| `group_mapping_db_up` | `iam_group_mapping_db_up` |

Added with the standard (no predecessor): `iam_group_mapping_dead_lettered_messages_total`
and `iam_group_mapping_request_timeouts_total`.

## Recording rules and HPA metric

| Removed name | Replacement |
|---|---|
| `group_mapping:gm_i1_latency_sli:ratio_rate_{5m,30m,1h,6h}` | `iam_group_mapping:gm_i1_latency_sli:ratio_rate_{5m,30m,1h,6h}` |
| `group_mapping:write_error_rate:ratio_rate_{5m,30m,1h,6h}` | `iam_group_mapping:write_error_rate:ratio_rate_{5m,30m,1h,6h}` |
| `group_mapping:writes:rate_1h` | `iam_group_mapping:writes:rate_1h` |
| `group_mapping:offboarding_error_rate:ratio_rate_5m` | `iam_group_mapping:offboarding_error_rate:ratio_rate_5m` |
| `group_mapping_requests_per_second` (prometheus-adapter, from `http_requests_total`) | `iam_group_mapping_requests_per_second` (from `platform_http_requests_total`) |

Alert names did not change; their expressions read the new names.

## Library metrics this service used to query

| Removed name | Owner | Replacement |
|---|---|---|
| `http_requests_total` | platform-gincommon | `platform_http_requests_total` (`version` dropped; non-standard `method` values become `OTHER`) |
| `http_request_duration_seconds` | platform-gincommon | `platform_http_request_duration_seconds` (identical buckets, so the SLO-1 `le="0.1"` boundary is unchanged) |
| `http_request_timeout_total` | platform-gincommon | `platform_http_request_timeouts_total`, plus this service's `iam_group_mapping_request_timeouts_total` |
| `events_consumed_total` | platform-events | `platform_messages_processed_total`, `platform_messages_failed_total`, `platform_dlq_messages_total` |
| `events_consume_duration_seconds` | platform-events | `platform_message_processing_duration_seconds` |
| `events_codec_decode_total` | platform-events | `platform_dependency_request_seconds{dependency="codec",operation="decode"}`; a decode failure is also `platform_messages_failed_total{reason="decode_error"}` |
| `events_inbox_duplicates_total` | platform-events | `platform_duplicate_messages_total` |
| `sqs_receive_errors_total` | platform-events | `platform_dependency_request_seconds_count{dependency="sqs",operation="receive_message",outcome="error"}` |
| `sqs_delete_errors_total` | platform-events | `platform_dependency_request_seconds_count{dependency="sqs",operation="delete_message",outcome="error"}` |
| `sqs_visibility_extension_errors_total` | platform-events | `platform_dependency_request_seconds_count{dependency="sqs",operation="change_message_visibility",outcome="error"}` |
| `pgcommon_query_total` | platform-pgcommon | `platform_db_queries_total` |
| `pgcommon_query_duration_seconds` | platform-pgcommon | `platform_db_query_duration_seconds` |
| `pgcommon_pool_acquire_total` | platform-pgcommon | `platform_db_pool_acquires_total` |
| `pgcommon_pool_acquire_duration_seconds` | platform-pgcommon | `platform_db_pool_acquire_duration_seconds` |
| `pgcommon_pool_total_conns`, `pgcommon_pool_idle_conns`, `pgcommon_pool_acquired_conns` | platform-pgcommon | `platform_db_pool_connections{state}` (total = sum over `state`) |
| `pgcommon_retry_total` | platform-pgcommon | `platform_db_transaction_retries_total` |
| `pgcommon_slow_query_total` | platform-pgcommon | `platform_db_slow_queries_total` |

Every `platform_db_*` series carries `pool`. CloudWatch's
`aws_sqs_approximate_*` series (via the exporter) are not library metrics and
did not change.

## Lock-in

`check-metrics-standard.py` (`make metrics-check`) treats every removed
library name as an error anywhere in the rules, promtool tests, dashboards,
adapter rule, HPA and CI health scripts — comments included — and the
inventory has no `tier: legacy` entries, so a `group_mapping_*` reference
fails as "not in deploy/monitoring/metrics-inventory.yaml". platform-gincommon's `metricslint refs` gives
the same result for the removed library names:

```bash
go run github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/cmd/metricslint@v1.5.0 refs deploy/ .github/
```

From now on, renaming or removing a metric is a breaking change under
`VERSIONING.md` and goes through the standard's compatibility process.

## PromQL examples

```promql
# before
sum by (route) (rate(http_requests_total{job="group-mapping",status_class="5xx"}[5m]))
# after
sum by (domain, service, environment, route) (rate(platform_http_requests_total{job="group-mapping",status_class="5xx"}[5m]))

# before
sum(rate(group_mapping_writes_total{result="error"}[5m])) / sum(rate(group_mapping_writes_total[5m]))
# after
sum(rate(iam_group_mapping_writes_total{result="error"}[5m])) / sum(rate(iam_group_mapping_writes_total[5m]))
```

## Deploying the renamed HPA metric

Apply `deploy/monitoring/prometheus-adapter-rule.yaml` (merge it into the
adapter's ConfigMap and restart prometheus-adapter) before the HPA needs it,
and reload the flat `deploy/monitoring/*.yml` rule files in a non-operator
Prometheus. Check:

```sh
kubectl get --raw /apis/custom.metrics.k8s.io/v1beta1 | jq -r '.resources[].name' | grep requests_per_second
```

`kubectl describe hpa` showing `<unknown>` for the RPS metric means the
adapter rule is missing. The HPA still scales on CPU in the meantime.
