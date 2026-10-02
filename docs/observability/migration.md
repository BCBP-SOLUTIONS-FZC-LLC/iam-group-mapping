# Removed pre-standard metric names

Before the Enterprise Platform Observability Standard, this service's
metrics were `group_mapping_*`, its recording rules `group_mapping:*`, its
HPA metric `group_mapping_requests_per_second`, and the shared libraries
emitted unprefixed or pre-standard families (`http_*`, `events_*`, `sqs_*`,
`pgcommon_*`). Those names broke the standard: no domain in the service
namespace, no `domain`/`environment` labels, and library families outside
`platform_*`.

The standard's backward-compatibility process is emit both, migrate,
deprecate, remove. It protects dashboards and alerts that already query the
old names:

- **Metric names:** removed outright. Nothing had been deployed, gincommon
  refuses a service metric without the `iam_group_mapping_` prefix, and the
  libraries dropped their pre-standard names the same way (platform-gincommon
  `docs/observability/migration.md`).
- **Recording rules and the HPA metric:** these may be read from outside
  this repo, so they keep a **compatibility period**. The inventory's
  `compatibility` block sets `deprecated_since` 2026-09-30 and `sunset`
  **2026-12-31**. The sunset is proposed and needs governance confirmation.
  Until then the `group_mapping:*` aliases and
  `group_mapping_requests_per_second` are still served. See
  [At the sunset](#at-the-sunset).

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

Added with the standard (no predecessor): `iam_group_mapping_dead_lettered_messages_total`.

## Recording rules and HPA metric

Each old name below is still served as a deprecated alias until the sunset:
the recording rules in group `group-mapping-jit-config.slo.deprecated-aliases`
(each `group_mapping:X` records the same value as `iam_group_mapping:X`), and
the HPA metric from a second prometheus-adapter rule.

| Deprecated alias | Replacement |
|---|---|
| `group_mapping:gm_i1_latency_sli:ratio_rate_{5m,30m,1h,6h}` | `iam_group_mapping:gm_i1_latency_sli:ratio_rate_{5m,30m,1h,6h}` |
| `group_mapping:write_error_rate:ratio_rate_{5m,30m,1h,6h}` | `iam_group_mapping:write_error_rate:ratio_rate_{5m,30m,1h,6h}` |
| `group_mapping:writes:rate_1h` | `iam_group_mapping:writes:rate_1h` |
| `group_mapping:offboarding_error_rate:ratio_rate_5m` | `iam_group_mapping:offboarding_error_rate:ratio_rate_5m` |
| `group_mapping_requests_per_second` (prometheus-adapter, from `http_requests_total`) | `iam_group_mapping_requests_per_second` (from `platform_http_requests_total`) |

Alert names did not change. Every alert, SLO, dashboard and the HPA itself read only the new names; CI rejects a deprecated name anywhere but the alias group.

## Library metrics this service used to query

| Removed name | Owner | Replacement |
|---|---|---|
| `http_requests_total` | platform-gincommon | `platform_http_requests_total` (`version` dropped; non-standard `method` values become `OTHER`) |
| `http_request_duration_seconds` | platform-gincommon | `platform_http_request_duration_seconds` (identical buckets, so the SLO-1 `le="0.1"` boundary is unchanged) |
| `http_request_timeout_total` | platform-gincommon | `platform_http_request_timeouts_total` |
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
adapter rule, HPA and CI health scripts — comments included. A
`group_mapping_*` metric reference fails as "not in
deploy/monitoring/metrics-inventory.yaml", and a `group_mapping:*` recording
rule may live only in the `*.deprecated-aliases` group. platform-gincommon's `metricslint refs` gives
the same result for the removed library names:

```bash
go run github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/cmd/metricslint@v1.5.0 refs deploy/ .github/
```

Renaming or removing a metric is a breaking change under `VERSIONING.md` and
goes through the standard's compatibility process.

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

## Deploying the release that introduced the standard

1. Apply `deploy/monitoring/prometheus-adapter-rule.yaml` **first** (merge it
   into the adapter's ConfigMap and restart prometheus-adapter). It serves
   both `iam_group_mapping_requests_per_second` (the new HPA) and
   `group_mapping_requests_per_second` (the old one).
2. Upgrade the chart as usual, and reload the flat `deploy/monitoring/*.yml`
   rule files in a non-operator Prometheus.
3. During the rollout, old pods emit only legacy names, so for a few minutes
   alerts and SLO ratios see only the new pods.

Check the adapter:

```sh
kubectl get --raw /apis/custom.metrics.k8s.io/v1beta1 | jq -r '.resources[].name' | grep requests_per_second
```

`kubectl describe hpa` showing `<unknown>` for the RPS metric means the
adapter rule is missing. The HPA still scales on CPU in the meantime.

**Dashboards or alerts outside this repo** that read a legacy name keep
working until the sunset. Move them to the `iam_group_mapping_*` name: same
labels and values, plus `domain` and `environment`.

## At the sunset

CI (`check-metrics-standard.py`) fails once `compatibility.sunset` has
passed. One change then does all of the following:

- delete the `compatibility` block from `deploy/monitoring/metrics-inventory.yaml`
- delete the `group-mapping-jit-config.slo.deprecated-aliases` rule group
  from `deploy/helm/group-mapping/templates/prometheusrule.yaml` and
  `deploy/monitoring/slo-rules.yml`
- delete the `group_mapping_requests_per_second` rule from
  `deploy/monitoring/prometheus-adapter-rule.yaml` and its `hpa_metrics`
  entry
- delete the `compat-fallback` half of `.github/scripts/health-baseline.sh`
- run `make metrics-inventory`

Removing the aliases is a breaking change under `VERSIONING.md`.
