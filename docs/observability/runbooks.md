# Runbooks: group-mapping alerts

One section per alert in `deploy/helm/group-mapping/templates/prometheusrule.yaml`
(and its flat copies in `deploy/monitoring/`). Every alert's `runbook_url` is
`alerts.runbookBaseURL` + `#<alert name, lower-cased>`, the GitHub anchor of the
matching heading below, and `.github/scripts/validate-chart.sh` fails on an
alert whose anchor has no heading here. **Rename a heading only together with
its alert.** Every alert carries `domain`, `service` and `environment`; start
from those to find the owning team and the deployment.

Procedures that are not tied to an alert (deploy and rollback, startup
refusals, stale-purge overrides, backup and restore) are in
[`docs/runbooks.md`](../runbooks.md). The metrics these alerts read are
listed in [`metric-registry.md`](metric-registry.md).

## Conventions

The commands assume the release `group-mapping` in namespace `group-mapping`, and
AWS credentials for the account that owns the queues:

```sh
NS=group-mapping
DEPLOY=deploy/group-mapping   # for port-forward only: logs of a deploy/ show ONE arbitrary pod
REGION=us-east-1
Q_URL=$(aws sqs get-queue-url --region $REGION --queue-name tenant-lifecycle-groupmap-q --query QueueUrl --output text)
DLQ_URL=$(aws sqs get-queue-url --region $REGION --queue-name tenant-lifecycle-groupmap-q-dlq --query QueueUrl --output text)
# Postgres: use the migration/DBA role, not group_mapping_app — RLS hides every
# row from the app role until app.tenant_id is bound in the transaction.
export PGURL='postgres://<dba-user>@<rds-endpoint>:5432/<db>?sslmode=require'
```

The image is distroless (it has no shell), so `kubectl exec` does not work. Use
`kubectl logs` (always with the label selector below — logs of `deploy/...`
show a single, arbitrary pod), `kubectl port-forward` (`:8080` for `/readyz`, `:9090` for
`/metrics`) or `kubectl debug --profile=general --target=group-mapping`.

Useful everywhere:

```sh
kubectl -n $NS get pods -l app.kubernetes.io/name=group-mapping -o wide
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=1h | grep -E '"level":"(error|warn)"'
kubectl -n $NS port-forward $DEPLOY 8080:8080 9090:9090 &
curl -s localhost:8080/readyz | jq .         # checks.postgres / valkey / catalog
curl -s localhost:9090/metrics | grep -E '^(iam_group_mapping_|platform_)'
```

Error codes that appear in logs and responses are listed in
`.claude/operations.md` (Appendix: Error Codes).

---

## GroupMappingDown

**Meaning:** Prometheus has seen no healthy `up == 1` target for 2 minutes. Either
every pod is down or nothing is scraping them. GM-I1 sits on the login path, so
logins that resolve groups through this service are failing.

**Likely causes:** a crash loop after a bad deploy (config validation fails fast,
for example an empty `CATALOG_SERVICE_BASE_URL`/`SQS_QUEUE_URL` or a production
`DATABASE_URL` still using the dev password), pods unschedulable, a failed
migration hook blocking the release, or a broken ServiceMonitor or NetworkPolicy
so the pods are up but cannot be scraped.

**Diagnosis:**

```sh
kubectl -n $NS get pods,rs,deploy -l app.kubernetes.io/name=group-mapping
kubectl -n $NS describe pods -l app.kubernetes.io/name=group-mapping | grep -A5 -E 'Last State|Events'
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --previous --tail=50
kubectl -n $NS get jobs -l app.kubernetes.io/component=migration
helm -n $NS history group-mapping
# Pods Running but still alerting? Then scraping is the problem:
kubectl -n $NS get servicemonitor group-mapping -o yaml
kubectl -n $NS get networkpolicy
```

**Mitigation:** if a deploy caused it, run `helm -n $NS rollback group-mapping`.
If a config/secret is invalid, fix it (`existingSecret`) and bump `rotationEpoch`.
If only scraping is broken, restore the ServiceMonitor labels, or restore the
`networkPolicy.metricsIngress` selectors for the Prometheus namespace/pods.

## GroupMappingReplicasMissing

**Meaning:** fewer than `autoscaling.minReplicas` pods (3 in production; the flat
`deploy/monitoring/app-alerts.yml` copy uses production's value) have been
healthy for 5 minutes. The service still
works, but another disruption such as a node drain or eviction takes it down, and
the PDB will then block drains.

**Likely causes:** a pod crash-looping or failing readiness (Postgres is the only
hard readiness check), pods stuck `Pending` (capacity, or taints that do not match
`tolerations`), or a rollout stuck with its surge pod not Ready.

**Diagnosis:**

```sh
kubectl -n $NS get pods -l app.kubernetes.io/name=group-mapping -o wide
kubectl -n $NS get hpa group-mapping
kubectl -n $NS describe pod <not-ready-pod> | tail -30
kubectl -n $NS rollout status $DEPLOY
kubectl get events -n $NS --sort-by=.lastTimestamp | tail -20
```

**Mitigation:** fix the cause shown in the pod events or logs. For capacity, scale
the node group. For a stuck rollout, run `helm rollback`. Do not lower
`autoscaling.minReplicas` to clear the alert.

## GroupMappingNotReady

**Meaning:** the Deployment has had **zero available (Ready) replicas** for 2
minutes (`kube_deployment_status_replicas_available`, from kube-state-metrics).
The Service has no endpoints, so every GM-I1 login-time resolution and every
admin request is failing. This is different from
[GroupMappingDown](#groupmappingdown): the pods may be running and scraped, but
none passes `/readyz`.

It also fires when the app is being scraped but kube-state-metrics exports
**no** `kube_deployment_spec_replicas` series for the Deployment. That arm
covers the case where the alert would otherwise be blind. The chart's rule
selects on the Deployment's `namespace` label, so kube-state-metrics must be
scraped with **`honorLabels: true`** (kube-prometheus-stack's default).
Without it, Prometheus renames ksm's `namespace` label to
`exported_namespace`, and the selector matches nothing. If
`kube_deployment_status_replicas_available` is empty for the Deployment,
check this first:

```sh
# Empty => ksm is down or not scraped, or scraped without honorLabels:
#   kube_deployment_spec_replicas{deployment="group-mapping", namespace="$NS"}
# Non-empty => ksm relabels namespace; fix its ServiceMonitor (honorLabels: true):
#   kube_deployment_spec_replicas{deployment="group-mapping", exported_namespace="$NS"}
kubectl get servicemonitor -A -l app.kubernetes.io/name=kube-state-metrics -o yaml | grep -n honorLabels
```

**Likely causes:** Postgres unreachable or rejecting the app role (readiness gates
on Postgres only — see [GroupMappingDatabaseDown](#groupmappingdatabasedown)), the
`group_mapping_app` role never given `LOGIN PASSWORD` after a fresh migration
(`password authentication failed` / `role is not permitted to log in` in the
logs), a crash loop from a startup config error (an invalid `ENVIRONMENT`, a
non-boolean `VALKEY_TLS`/`DOCS_ENABLED`/`RUN_MIGRATIONS`, a malformed
`STALE_PURGE_OVERRIDE_EVENT_IDS`), the app refusing to start against an unsafe
role or an out-of-date schema (see
[Startup refused: unsafe role or schema out of date](../runbooks.md#startup-refused-unsafe-role-or-schema-out-of-date)),
or a rollout where every new pod fails readiness.

**Diagnosis:**

```sh
kubectl -n $NS get deploy group-mapping -o wide
kubectl -n $NS get pods -l app.kubernetes.io/name=group-mapping -o wide
kubectl -n $NS describe pods -l app.kubernetes.io/name=group-mapping | grep -A8 -E 'Readiness|Last State|Events'
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=15m | grep -E '"level":"error"|load config|password|postgres'
kubectl -n $NS port-forward $DEPLOY 8080:8080 &
curl -s localhost:8080/readyz | jq .     # checks.postgres: "error" => see GroupMappingDatabaseDown
helm -n $NS history group-mapping
```

**Mitigation:** if a release caused it, run `helm -n $NS rollback group-mapping`.
If the role cannot log in, run the `ALTER ROLE group_mapping_app LOGIN PASSWORD`
step from [Deploy and rollback](../runbooks.md#deploy-and-rollback), making sure the password
matches `DATABASE_URL` in the app `existingSecret`, then
`kubectl -n $NS rollout restart deploy/group-mapping`. For a Postgres outage,
follow [GroupMappingDatabaseDown](#groupmappingdatabasedown).

## GroupMappingDatabaseDown

**Meaning:** no pod has passed its `/readyz` Postgres ping for 3 minutes:
`max(iam_group_mapping_db_up) == 0` while at least one pod is being scraped
healthy (`up == 1`). Readiness gates on Postgres, so pods leave the Service and
GM-I1 fails on every login. Writes return `503 db_unavailable`.

`iam_group_mapping_db_up` is updated by every `/readyz` Postgres check except
one shortcut (pgcommon's `Pool.Health`): a saturated pool whose server answered
a query in the last 10 seconds (`Saturated && Healthy`) is reported ready
without a ping and leaves it untouched. Every other result is a real ping — a
saturated pool whose server stopped answering is pinged and sets it to 0 — so
a 0 here means a failed round trip, not load. There is no `absent()` arm: a fleet that is simply down
or not scraped pages as [GroupMappingDown](#groupmappingdown), not here.

**Likely causes:** the RDS instance, RDS Proxy or PgBouncer is down or failing
over; the app role's password was rotated in the database but not in the app
Secret (or the other way round); `networkPolicy.egress.postgres.to` no longer
covers the database subnets; connection exhaustion (`too many connections`,
SQLSTATE class 53) on PgBouncer or RDS.

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=15m | grep -iE 'postgres|pgx|db_unavailable|password|connect'
curl -s localhost:9090/metrics | grep -E '^iam_group_mapping_db_up|^platform_db_pool'   # via port-forward
aws rds describe-db-instances --region $REGION --query 'DBInstances[].[DBInstanceIdentifier,DBInstanceStatus]'
aws rds describe-events --region $REGION --source-type db-instance --duration 60
psql "$PGURL" -c "select count(*), state from pg_stat_activity where usename = 'group_mapping_app' group by state;"
psql "$PGURL" -c "select rolname, rolcanlogin, rolbypassrls from pg_roles where rolname = 'group_mapping_app';"  # canlogin t, bypassrls f
kubectl -n $NS get networkpolicy group-mapping -o yaml | grep -A6 5432
```

**Mitigation:** during an RDS failover, wait; pods return to Ready on their own
once the endpoint answers. For a password mismatch, fix the value in the secret
store that feeds the app `existingSecret` (ESO) and bump `rotationEpoch`, or
re-run `ALTER ROLE group_mapping_app LOGIN PASSWORD '<secret>'` with the stored
password. For connection exhaustion, check PgBouncer `default_pool_size` and RDS
`max_connections` against `autoscaling.maxReplicas x PG_MAX_CONNS`. Never point
`DATABASE_URL` at a superuser or the migration role to get back up — that
silently disables RLS.

## GroupMappingHighErrorRate

**Meaning:** more than 5% of HTTP requests (all routes) have returned 5xx for 5
minutes.

**Likely causes:** Postgres is unavailable (`503 db_unavailable`: SQLSTATE class
08/53/57/58, a closed pool, or `55P03 lock_not_available` outside the reconcile
lock), the Catalog Service is down while the cache is cold
(`503 catalog_service_unavailable`, GM-4 only), `500 internal_server_error` from
a bad deploy, or handler timeouts (see
[GroupMappingRequestTimeouts](#groupmappingrequesttimeouts)).

**Diagnosis:**

```promql
sum by (route, method) (rate(platform_http_requests_total{job="group-mapping", status_class="5xx"}[5m]))
```

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=15m | grep -oE '"code":"[a-z_]+"' | sort | uniq -c | sort -rn
curl -s localhost:8080/readyz | jq .
psql "$PGURL" -c "select state, wait_event_type, count(*) from pg_stat_activity where usename='group_mapping_app' group by 1,2;"
```

**Mitigation:** if `db_unavailable` dominates, check RDS/PgBouncer health, the
connection limits (`PG_MAX_CONNS` × replicas against PgBouncer `default_pool_size`),
and `networkPolicy.egress.postgres`. If `catalog_service_unavailable` dominates,
see [GroupMappingCatalogServiceUnavailable](#groupmappingcatalogserviceunavailable).
If the errors began with a deploy, roll back.

## GroupMappingCriticalErrorRate

**Meaning:** more than 20% of requests have returned 5xx for 2 minutes. The
service is severely degraded, and logins that depend on GM-I1 are failing at
scale.

**Likely causes:** the same causes as
[GroupMappingHighErrorRate](#groupmappinghigherrorrate), usually a full Postgres
outage or a bad release.

**Diagnosis:** the same as GroupMappingHighErrorRate. First check
`helm -n $NS history group-mapping` and the RDS event log
(`aws rds describe-events --source-type db-instance --duration 60`).

**Mitigation:** escalate. Roll back any release from the last hour
(`helm -n $NS rollback group-mapping`). If RDS is failing over, wait for it:
connections re-establish on their own because pgx redials. If it is exhausted,
restart PgBouncer or kill idle-in-transaction backends
(`select pg_terminate_backend(pid) from pg_stat_activity where state='idle in transaction' and state_change < now() - interval '5 min';`).

## GroupMappingCatalogServiceUnavailable

**Meaning:** GM-4 (`PUT /api/v1/tenants/:id/group-mappings/departments`) has
returned 5xx for 5 minutes. This is almost always `catalog_service_unavailable`:
the Catalog Service is unreachable **and** the `gm:departments` Valkey cache
(600s TTL) is cold. Writes fail closed. GM-I1 and the other routes are not
affected. The alert is suppressed while any other (Postgres-backed, non-probe)
route is also returning 5xx, because then the cause is Postgres
(`db_unavailable`) or a timeout, not the catalog — see
[GroupMappingHighErrorRate](#groupmappinghigherrorrate) instead.

**Likely causes:** the Catalog Service is down or its address changed
(`CATALOG_SERVICE_BASE_URL`), `networkPolicy.egress.catalog` blocks it, or
Valkey is also down, so there is no cached copy.

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=15m | grep -E 'catalog'
kubectl -n $NS get deploy -A | grep -i catalog
kubectl -n $NS get networkpolicy group-mapping -o yaml | grep -A8 catalog
curl -s localhost:8080/readyz | jq .checks    # catalog: "degraded"?
```

**Mitigation:** restore the Catalog Service or the egress path. There is nothing
to replay: tenant admins retry the PUT, which is a full-replacement reconcile and
safe to repeat.

## GroupMappingRequestTimeouts

**Meaning:** for 5 minutes, requests have been answered `503 request_timeout`:
the 15s request deadline (gincommon `Config.RequestTimeout`) or a Postgres
statement timeout expired. The handlers answer these themselves, counted in
`iam_group_mapping_request_timeouts_total{route}`. gincommon's
`platform_http_request_timeouts_total` counts only a timeout no handler
answered, and is the backstop for a handler that ignores its context.

**Likely causes:** a request blocked on Postgres (lock waits, pool exhaustion with
goroutines queued in `pgxpool.Acquire`, RDS I/O saturation), a slow Catalog
Service on GM-4, or Valkey dial hangs (for example `VALKEY_TLS` does not match
the server: a plaintext client against an ElastiCache TLS-only endpoint hangs
until its dial timeout).

**Diagnosis:**

```promql
sum by (route) (rate(iam_group_mapping_request_timeouts_total{job="group-mapping"}[5m]))
sum by (route) (rate(platform_http_request_timeouts_total{job="group-mapping"}[5m]))
```

```sh
psql "$PGURL" -c "select pid, now()-query_start as age, wait_event, left(query,80) from pg_stat_activity where usename='group_mapping_app' and state<>'idle' order by age desc limit 20;"
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=15m | grep -iE 'valkey|redis|timeout'
```

**Mitigation:** clear the blocking dependency. If the pool is exhausted and
PgBouncer has headroom, raise `PG_MAX_CONNS`. If Valkey TLS does not match,
correct `VALKEY_TLS`/`VALKEY_USERNAME` and roll the pods.

## GroupMappingResolutionCanceledHigh

**Meaning:** for 10 minutes, callers abandoned more than 5% of GM-I1
group-resolution calls before they completed
(`iam_group_mapping_resolution_calls_total{result="canceled"}`), with at least 0.1
calls/s of GM-I1 traffic. A cancellation is not a 5xx, so the error-rate and
SLO alerts do not count it. Each one is still a login or token issuance whose
group resolution the caller gave up on.

**Likely causes:** GM-I1 latency has grown past the caller's own timeout. The
usual reasons are slow Postgres, pool waits, or a large tenant. The caller
may also have shortened its timeout budget, or the network or mesh between
the caller and the internal port (8081) may be resetting connections.

**Diagnosis:**

```promql
sum by (result) (rate(iam_group_mapping_resolution_calls_total{job="group-mapping"}[5m]))
histogram_quantile(0.95, sum by (le) (rate(platform_http_request_duration_seconds_bucket{job="group-mapping", route="/internal/tenants/:id/group-resolution"}[5m])))
```

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=15m | grep -iE 'canceled|group-resolution'
```

**Mitigation:** if p95 latency has risen, follow
[GroupMappingResolutionHotPathLatency](#groupmappingresolutionhotpathlatency).
If latency is normal, the caller's timeout is too tight or its connections
are being cut. Check the caller's configuration, and its sidecar or
`istio_requests_total` response flags.

## GroupMappingResolutionHotPathLatency

**Meaning:** GM-I1 (`POST /internal/tenants/:id/group-resolution`) p95 has been
above 100ms for 5 minutes. GM-I1 always reads Postgres (it is never cached, by
design GM-D3) with three concurrent queries, so this latency is added directly
to every login.

**Likely causes:** slow Postgres (CPU, I/O, or plan regressions on the
`(tenant_id, lower(keycloak_group_name))` indexes), pool contention
(3 connections per call, see `PG_MAX_CONNS`), PgBouncer queueing, or CPU
throttling of the pods.

**Diagnosis:**

```sh
psql "$PGURL" -c "select relname, seq_scan, idx_scan, n_live_tup from pg_stat_user_tables where relname like 'group_%';"
psql "$PGURL" -c "select calls, mean_exec_time, left(query,80) from pg_stat_statements where query ilike '%group_%mappings%' order by mean_exec_time desc limit 10;"
kubectl -n $NS top pods -l app.kubernetes.io/name=group-mapping
```

Also check the pgcommon pool metrics on `:9090/metrics` (`platform_db_pool_acquire_duration_seconds`) and the
`db.query` spans in tracing.

**Mitigation:** `ANALYZE` the three mapping tables if their stats are stale,
scale out (`autoscaling.minReplicas`), raise the CPU limits if the pods are
throttled, or raise `PG_MAX_CONNS` when acquire waits dominate and PgBouncer is
idle.

## GroupMappingHighLatency

**Meaning:** p99 across all routes has been above 2s for 10 minutes.

**Likely causes:** the same as the two latency alerts above. GM-2/GM-4/GM-5
reconciles also wait on `SELECT ... FOR UPDATE` behind a concurrent PUT to the
same tenant+table (for up to `PG_LOCK_TIMEOUT`=3s, then `409 mapping_conflict`).

**Diagnosis:**

```promql
histogram_quantile(0.99, sum by (le, route) (rate(platform_http_request_duration_seconds_bucket{job="group-mapping"}[5m])))
```

Then follow [GroupMappingRequestTimeouts](#groupmappingrequesttimeouts) for the
slow route's dependency.

**Mitigation:** fix the slow dependency. Lock waits on the write routes
self-limit through `PG_LOCK_TIMEOUT`, so a sustained p99 here means a
dependency problem, not contention.

## GroupMappingCriticalLatency

**Meaning:** p99 has been above 10s for 5 minutes. A large share of callers are
close to the 15s handler timeout.

**Likely causes and diagnosis:** see
[GroupMappingHighLatency](#groupmappinghighlatency) and
[GroupMappingRequestTimeouts](#groupmappingrequesttimeouts). This is usually a
Postgres brownout or pool exhaustion.

**Mitigation:** escalate. Roll back a recent release. Terminate runaway
backends (`pg_terminate_backend`) if one query is holding locks, and scale out
once the database has headroom.

## GroupMappingCacheHitRatioLow

**Meaning:** the windowed hit ratio of a cache key (`gm:departments` or
`gm:mappings`) has been below 30% for 30 minutes, with real traffic.

**Likely causes:** Valkey is unreachable (every lookup falls through as a miss;
`/readyz` reports `valkey: "degraded"`), an auth or TLS mismatch
(`VALKEY_PASSWORD`/`VALKEY_USERNAME`/`VALKEY_TLS`), Valkey evicting keys under
memory pressure, or write churn invalidating `gm:mappings` faster than reads
warm it again.

**Diagnosis:**

```sh
curl -s localhost:8080/readyz | jq .checks.valkey
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=30m | grep -iE 'valkey|redis|NOAUTH|WRONGPASS|tls'
# ElastiCache:
aws elasticache describe-cache-clusters --region $REGION --show-cache-node-info | jq '.CacheClusters[] | {id:.CacheClusterId, status:.CacheClusterStatus}'
```

**Mitigation:** restore Valkey connectivity or credentials. The cache is
advisory, so correctness is not affected, but GM-4 loses its fallback if the
Catalog Service goes down too.

## GroupMappingCacheInvalidationFailures

**Meaning:** in the last 15 minutes, at least one post-commit `gm:mappings`
invalidation failed, even after its retry
(`iam_group_mapping_cache_invalidation_failures_total`). The write itself **is
committed**. For up to the 120s `gm:mappings` TTL, admin GETs (GM-1/3/5) for
the affected tenant may return the pre-write state. GM-I1 is never cached, so
login-time resolution is unaffected.

**Likely causes:** Valkey unreachable, timing out, failing over, or rejecting
auth. It is usually the same root cause as
[GroupMappingCacheHitRatioLow](#groupmappingcachehitratiolow).

**Diagnosis:**

```sh
curl -s localhost:8080/readyz | jq .checks.valkey
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=30m | grep -iE 'invalidat|valkey|redis'
```

**Mitigation:** restore Valkey. No data repair is needed: stale entries expire
by TTL within 120s. If an admin reports a stale read inside that window, delete
the key by hand: `valkey-cli DEL gm:mappings:<tenant>:local`.

## Audit delivery (platform-audit)

GM-2/GM-4/GM-5 and the `TenantMembershipsPurged` cascade write their Audit
Log (AL-5) entries into `pending_audit_entries` in the same transaction as the
change, so an entry exists if and only if the change committed. The
platform-audit outbox runner, on the `group_mapping_audit_drainer` pool
(`AUDIT_DRAINER_DATABASE_URL`), delivers them to iam-audit-log with retries;
an Audit Log outage only grows the backlog and never fails a write.

The `PlatformAudit*` alerts (chart `templates/prometheusrule-platform-audit.yaml`,
vendored from the library) link to platform-audit's own runbook
(`docs/observability/runbook.md` in platform-audit). Service-specific notes:

- **Every delivery waits as `not_admitted` (401/403):** the pod's
  ServiceAccount is not `iam-group-mapping`, or Audit Log's
  `internalCallerPrincipals` / `networkPolicy.internalCallers` do not admit it.
  Check `serviceAccount.name` in the release values.
- **`config.group_mapping.purged` waits as `skew`:** the type is
  producer-restricted to `iam-group-mapping`; `AUDIT_SOURCE_SERVICE` must not
  be overridden (the service refuses any other value at startup).
- **Runner absent:** `AUDIT_DRAINER_DATABASE_URL` is unset (refused in
  production) or the drainer role cannot log in; the startup log says which.
  Entries keep queueing and are delivered once the runner runs.
- **`platform_audit_invalid_entries_total{reason="actor"}`:** should stay 0:
  GM-2/4/5 refuse a write whose `x-user-id` is empty or not a UUID (401)
  before the transaction, so such a write never commits unaudited. A
  non-zero value means an entry was built some other way; find it from the
  WARN log line.
- **Parked rows** (`PlatformAuditEntriesParked`): owned by the IAM platform
  team, who requeue, discard or resolve them with `group-mapping audit-admin`
  (see [../runbooks.md](../runbooks.md)). Parked rows keep the full entry
  (group names, actor) until then.

## GroupMappingCatalogInvalidationFailing

**Meaning:** more than 50% of `gm:departments` cache invalidations triggered by
`DepartmentCatalogChanged` events from `catalog-groupmap-q` failed in the last 15
minutes (`iam_group_mapping_catalog_invalidations_total{result="error"}`). The
catalog consumer returns `nil` on Valkey errors (best-effort — the 600s TTL
self-heals), so this alert is the only signal. While failures persist, GM-4
department-mapping writes may validate against a stale department list for up to
600 seconds after a department was retired or renamed in iam-catalog-admin.

**Likely causes:** Valkey unreachable, timing out, failing over, or rejecting
auth. Same root cause as
[GroupMappingCacheHitRatioLow](#groupmappingcachehitratiolow) and
[GroupMappingCacheInvalidationFailures](#groupmappingcacheinvalidationfailures).

**Diagnosis:**

```sh
# Check Valkey health via the readiness probe
curl -s localhost:8080/readyz | jq .checks.valkey

# Check catalog consumer logs for invalidation errors
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=30m \
  | grep -iE 'catalog consumer|gm:departments|invalidat|valkey|redis'

# Check the metric directly
kubectl port-forward -n $NS svc/group-mapping 9090 &
curl -s localhost:9090/metrics | grep iam_group_mapping_catalog_invalidations_total
```

**Mitigation:** restore Valkey connectivity. No data repair needed: once Valkey
recovers the next `DepartmentCatalogChanged` event will invalidate `gm:departments`,
or the 600s TTL will expire naturally. If a department was just retired and a GM-4
write accepted it in the stale window, the write remains committed — the Catalog
Service will reject subsequent GM-4 writes once the cache refreshes.

## GroupMappingOffboardingCascadeFailing

**Meaning:** at least one `TenantMembershipsPurged` cascade delete failed in the
last 30 minutes. The message is not acknowledged and SQS redelivers it. After 5
receives the dead-letter handler fires and platform-events forwards it to
`tenant-lifecycle-groupmap-q-dlq` (SQS's redrive is the backstop). **This is the GDPR deletion path**: until the
cascade succeeds, the tenant's mappings still exist.

**Likely causes:** Postgres errors (connectivity, `lock_not_available`, a
statement timeout on a very large tenant). A Valkey failure does not fail the
cascade: invalidation is logged and counted
([GroupMappingCacheInvalidationFailures](#groupmappingcacheinvalidationfailures)). Events rejected in the consumer before the cascade runs never
reach this metric: invalid `id`/`tenant_id` UUIDs, a payload `tenant_id` that
differs from the envelope, or a stale purge. Those surface only as
[GroupMappingPurgeMessageDeadLettered](#groupmappingpurgemessagedeadlettered).

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=1h | grep -E 'offboarding|TenantMembershipsPurged|cascade'
aws sqs get-queue-attributes --region $REGION --queue-url "$Q_URL" \
  --attribute-names ApproximateNumberOfMessages ApproximateNumberOfMessagesNotVisible
# ApproximateAgeOfOldestMessage is a CloudWatch metric, NOT a queue attribute
# (get-queue-attributes rejects it). Max over the last hour, 5-minute buckets:
aws cloudwatch get-metric-statistics --region $REGION --namespace AWS/SQS \
  --metric-name ApproximateAgeOfOldestMessage --statistics Maximum --period 300 \
  --dimensions Name=QueueName,Value=tenant-lifecycle-groupmap-q \
  --start-time "$(date -u -d '-1 hour' +%FT%TZ 2>/dev/null || date -u -v-1H +%FT%TZ)" \
  --end-time "$(date -u +%FT%TZ)" \
  | jq -r '.Datapoints | sort_by(.Timestamp)[] | "\(.Timestamp) \(.Maximum)s"'
```

**Mitigation:** fix the dependency. Redelivery then completes the cascade on its
own, because each DELETE is idempotent. For a handler rejection (a bad event),
fix the producer, then apply the purge by hand (see
[GroupMappingPurgeMessageMalformed](#groupmappingpurgemessagemalformed)).

## GroupMappingSQSReceiveErrors

**Meaning:** `ReceiveMessage` against the queue has been failing for 10 minutes.
The consumer is not polling at all, so no purge is processed.

**Likely causes:** the IRSA role is missing or wrong (the `serviceAccount`
`eks.amazonaws.com/role-arn` annotation, or a trust-policy mismatch), the IAM
policy lacks `sqs:ReceiveMessage` (see `deploy/iam/policy.json`), `SQS_QUEUE_URL`
is wrong or in the wrong region, or `networkPolicy.egress.aws` blocks
SQS/STS on :443.

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=15m | grep -iE 'sqs|AccessDenied|NonExistentQueue|credential'
kubectl -n $NS get sa group-mapping -o jsonpath='{.metadata.annotations}'
kubectl -n $NS get deploy group-mapping -o jsonpath='{.spec.template.spec.containers[0].env}' | jq '.[] | select(.name|test("SQS|AWS"))'
aws iam simulate-principal-policy --policy-source-arn <role-arn> \
  --action-names sqs:ReceiveMessage sqs:DeleteMessage --resource-arns <queue-arn>
```

**Mitigation:** fix IAM, the URL, or the egress path. Messages wait safely on the
queue (they are retained for its retention period). Watch
[GroupMappingOffboardingQueueStalled](#groupmappingoffboardingqueuestalled).

## GroupMappingSQSDeleteErrors

**Meaning:** `DeleteMessage` has been failing for 10 minutes
(`platform_dependency_request_seconds_count{dependency="sqs",operation="delete_message",outcome="error"}`, platform-events). The purge was applied, but
the message was not removed, so it becomes visible again and is redelivered.
Each redelivery is a no-op (`processed_events` dedups it), but the message keeps
consuming receives until platform-events forwards its 5th delivery to the DLQ.

**Likely causes:** `sqs:DeleteMessage` missing from the IRSA policy, a receipt
handle that expired because the handler outlived the visibility timeout, or
flaky egress to the SQS VPC endpoint.

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=30m | grep -iE 'delete|receipt|AccessDenied'
aws iam simulate-principal-policy --policy-source-arn <role-arn> \
  --action-names sqs:DeleteMessage --resource-arns <queue-arn>
```

**Mitigation:** fix IAM or egress. Messages that reach the DLQ this way were
already applied; redriving them is harmless.

## GroupMappingPurgeMessageMalformed

**Meaning:** platform-events received a message on the queue whose body is not
a valid event envelope (`platform_messages_failed_total{reason="malformed"}`).
It was **forwarded to `tenant-lifecycle-groupmap-q-dlq` verbatim**
(`WithDLQForwarding`; message attribute `DLQReason` = `malformed message body:
...`) and only then deleted from the source queue. It is not retried. If it was
a `TenantMembershipsPurged`, that tenant's group mappings were **not** erased.
This pages because a purge on the GDPR deletion path did not apply. If the
forward itself failed, the message stays on the source queue and SQS's
redrive moves it to the same DLQ after 5 deliveries.

**Likely causes:** a producer bug or schema change (a non-JSON body, or a raw SNS
envelope because `RawMessageDelivery` was switched off on the subscription),
someone sending test messages to the queue by hand, or a new producer publishing
to the wrong topic.

**Diagnosis:** the body is in the DLQ. The platform-events log line records
only its size and SHA-256 (`sqs: message body is not a valid event envelope`,
fields `body_bytes` / `body_sha256`), never the body itself:

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=2h | grep 'message body is not a valid event envelope'
aws sqs receive-message --region $REGION --queue-url "$DLQ_URL" --max-number-of-messages 10 \
  --visibility-timeout 0 --message-attribute-names All \
  --query 'Messages[?starts_with(MessageAttributes.DLQReason.StringValue, `malformed`)]'
aws sns list-subscriptions-by-topic --topic-arn <tenant-lifecycle-topic-arn> \
  | jq '.Subscriptions[] | select(.Endpoint|test("groupmap"))'
aws sns get-subscription-attributes --subscription-arn <sub-arn> | jq .Attributes.RawMessageDelivery
```

**Mitigation:**

1. From the DLQ body (or the producer's own logs or outbox), identify the
   tenant(s) whose purge was lost.
2. Apply the cascade by hand. It is the same three idempotent DELETEs the
   service runs:

   ```sql
   BEGIN;
   SELECT set_config('app.tenant_id', '<tenant-uuid>', true);
   DELETE FROM group_dept_role_mappings   WHERE tenant_id = '<tenant-uuid>';
   DELETE FROM group_tenant_role_mappings WHERE tenant_id = '<tenant-uuid>';
   DELETE FROM group_dept_mappings        WHERE tenant_id = '<tenant-uuid>';
   COMMIT;
   ```

   Alternatively, ask the producer to republish a well-formed event.
3. Fix the producer or subscription, record the incident for the GDPR
   deletion log, then delete the message from the DLQ. Do not redrive it: the
   body is still malformed and would be forwarded straight back.

## GroupMappingPurgeMessageDeadLettered

**Meaning:** in the last 15 minutes, a `TenantMembershipsPurged` went to
the DLQ. Either it was a permanent reject forwarded on its first delivery
(`iam_group_mapping_dead_lettered_messages_total{reason}`, and the DLQ
message's `DLQReason` attribute: `malformed_envelope`, `payload_mismatch` or
`stale_purge`; platform-events records these forwards only as
`platform_dlq_messages_total{reason="explicit"}`), it exhausted its retries
(the dead-letter handler fired: `reason="retries_exhausted"`, and
platform-events forwarded the 5th delivery,
`platform_dlq_messages_total{reason="max_receive_count"}`), or it failed Glue
decode (`platform_messages_failed_total{reason="decode_error"}`: left visible,
so it burns receives until platform-events forwards it past the receive
limit, `platform_dlq_messages_total{reason="decode_error"}`). Either way, the message ends up on
`tenant-lifecycle-groupmap-q-dlq` **un-applied**. This fires minutes before
[GroupMappingOffboardingDLQGrowing](#groupmappingoffboardingdlqgrowing) and does
not need the CloudWatch exporter.

**Likely causes:** a persistent cascade failure (see
[GroupMappingOffboardingCascadeFailing](#groupmappingoffboardingcascadefailing)),
the producer changing its Glue wire format or schema so that the in-repo
`GlueDecodeCodec` rejects it, or a purge **older than 8 days** that the consumer
refused on purpose (see
[Stale TenantMembershipsPurged refused](../runbooks.md#stale-tenantmembershipspurged-refused)).
A plain redrive does not fix the last one.

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=1h | grep -E 'dead-letter|codec decode failed'
aws sqs receive-message --region $REGION --queue-url "$DLQ_URL" \
  --max-number-of-messages 10 --visibility-timeout 0 --attribute-names All --message-attribute-names All
```

**Mitigation:** fix the cause (dependency, or decoder/producer format), deploy
the fix, then redrive:

```sh
aws sqs start-message-move-task --region $REGION \
  --source-arn <dlq-arn> --destination-arn <source-queue-arn>
aws sqs list-message-move-tasks --region $REGION --source-arn <dlq-arn>
```

Redriven messages are applied idempotently (the `processed_events` dedup skips
any that already succeeded). A redrive keeps each message's original
timestamp. Any message older than 8 days is refused again and returns to the
DLQ, unless its id is in `STALE_PURGE_OVERRIDE_EVENT_IDS` (see
[Stale TenantMembershipsPurged refused](../runbooks.md#stale-tenantmembershipspurged-refused)).

## GroupMappingConsumedSchemaViolation

**Meaning:** in the last 15 minutes, a consumed message's `data` failed the
schema this service embeds for its type
(`internal/adapter/inbound/consumer/schemas/`, extracted from
`api/asyncapi.yaml`). The consumer forwarded it straight to
`tenant-lifecycle-groupmap-q-dlq` on its first delivery, with message
attributes `DLQReason=schema_violation` and `EventType`. The purge was
**not** applied: the tenant's mappings are still present.

**Likely causes:** the producer (iam-org-membership) changed
`TenantMembershipsPurgedPayload` incompatibly, or sent a malformed message.
Less likely, our `api/asyncapi.yaml` is stricter than the producer's own
schema.

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=1h | grep 'violates its embedded schema'
aws sqs receive-message --region $REGION --queue-url "$DLQ_URL" --max-number-of-messages 10 \
  --visibility-timeout 0 --message-attribute-names All \
  --query 'Messages[?MessageAttributes.DLQReason.StringValue==`schema_violation`]'
```

The log line carries the validation error, which names the failing field.
Compare the producer's schema
(`iam-org-membership/internal/adapter/outbound/eventbus/schemas/tenant_memberships_purged.json`)
with ours (`internal/adapter/inbound/consumer/schemas/tenant_memberships_purged.json`).

**Mitigation:**
- **Our schema is wrong or stale:** fix `api/asyncapi.yaml` (never the
  extracted JSON), run `make schema-validate`, deploy, then redrive the DLQ.
- **The producer is wrong:** escalate to its team. Redrive after their fix.
  A redrive of an unchanged payload is rejected again.
- **The tenant must be purged now:** run the cascade by hand (LLD Appendix
  C.1) against the `tenant_id` in the DLQ'd envelope.

The other permanent rejects (`DLQReason` `malformed_envelope`,
`payload_mismatch`, `stale_purge`) are forwarded the same way and page
[GroupMappingPurgeMessageDeadLettered](#groupmappingpurgemessagedeadlettered).

## GroupMappingDLQForwardFailing

**Meaning:** in the last 15 minutes, platform-events could not forward a
message to `tenant-lifecycle-groupmap-q-dlq`
(`platform_messages_failed_total{reason="dead_letter_error"}`). That covers
the 5th and last delivery of a message that kept failing, and a malformed
body. The message stays on the source queue, and SQS's own redrive moves it
to the same DLQ, so nothing is lost. But the cause usually also blocks the
first-delivery forwarding of permanent rejects, which then burn their full
retry budget.

**Likely causes:** the pod role lost `sqs:SendMessage` / `sqs:GetQueueUrl`
on the DLQ, or `kms:GenerateDataKey` on a CMK-encrypted DLQ; the DLQ was
deleted or renamed; SQS throttling.

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=1h | grep -iE 'dlq|dead.letter|AccessDenied'
aws iam simulate-principal-policy --policy-source-arn <role-arn> \
  --action-names sqs:GetQueueUrl sqs:SendMessage --resource-arns <dlq-arn>
aws sqs get-queue-attributes --region $REGION --queue-url "$Q_URL" --attribute-names RedrivePolicy
```

**Mitigation:** restore the grants (`deploy/iam/policy.json`,
`policy-kms.json`) or the DLQ. No redrive is needed for messages SQS already
moved; check the DLQ depth afterwards.

## GroupMappingOffboardingQueueStalled

**Meaning:** the oldest message on `tenant-lifecycle-groupmap-q` has been older
than `alerts.consumer.oldestMessageAgeSeconds` (900s) for 10 minutes, according
to the CloudWatch exporter. The consumer is down, failing every delivery, or
cannot keep up.

**Likely causes:** all pods down, SQS receive errors, every cascade failing, or
a backlog after a mass offboarding with `CONSUMER_CONCURRENCY` too low.

**Diagnosis:**

```sh
aws sqs get-queue-attributes --region $REGION --queue-url "$Q_URL" --attribute-names All \
  | jq '.Attributes | {ApproximateNumberOfMessages, ApproximateNumberOfMessagesNotVisible}'
# ApproximateAgeOfOldestMessage is a CloudWatch metric, NOT a queue attribute
# (get-queue-attributes rejects it). Max over the last hour, 5-minute buckets:
aws cloudwatch get-metric-statistics --region $REGION --namespace AWS/SQS \
  --metric-name ApproximateAgeOfOldestMessage --statistics Maximum --period 300 \
  --dimensions Name=QueueName,Value=tenant-lifecycle-groupmap-q \
  --start-time "$(date -u -d '-1 hour' +%FT%TZ 2>/dev/null || date -u -v-1H +%FT%TZ)" \
  --end-time "$(date -u +%FT%TZ)" \
  | jq -r '.Datapoints | sort_by(.Timestamp)[] | "\(.Timestamp) \(.Maximum)s"'
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=30m | grep -iE 'sqs|offboarding'
```

The service's own scrape has the backlog too, sampled by platform-events every
`SQS_QUEUE_DEPTH_INTERVAL` (dashboard panel "Queue backlog"; registry-proposed,
so it is a cross-check, not the alert source):
`max by (queue) (platform_queue_depth{job="group-mapping"})`. A flat, non-zero
value here while the pods are up means the consumer is not draining.

Cross-check [GroupMappingSQSReceiveErrors](#groupmappingsqsreceiveerrors) and
[GroupMappingOffboardingCascadeFailing](#groupmappingoffboardingcascadefailing).

**Mitigation:** fix the underlying failure. For a real backlog, raise
`CONSUMER_CONCURRENCY` (1..64; each worker holds a pool connection, so check
`PG_MAX_CONNS`) or scale out the replicas.

## GroupMappingOffboardingDLQGrowing

**Meaning:** `tenant-lifecycle-groupmap-q-dlq` has had visible messages for 5
minutes (from the CloudWatch exporter). Each message is a purge that has **not**
been applied. The same backlog is on the service's own scrape as
`max by (queue) (platform_dlq_depth{job="group-mapping"})`, where `queue` is the
source queue's name (registry-proposed: a cross-check, not the alert source).

**Likely causes:** see
[GroupMappingPurgeMessageDeadLettered](#groupmappingpurgemessagedeadlettered),
which normally pages first.

**Diagnosis and mitigation:** inspect the payloads, fix the cause, and redrive
with `aws sqs start-message-move-task`. The commands are in
[GroupMappingPurgeMessageDeadLettered](#groupmappingpurgemessagedeadlettered).
Do not purge the DLQ: each message is a pending GDPR deletion.

## GroupMappingSQSCloudWatchMetricsAbsent

**Meaning:** for 30 minutes Prometheus has had no
`aws_sqs_approximate_age_of_oldest_message_maximum` series for the source queue,
or no `aws_sqs_approximate_number_of_messages_visible_maximum` series for the DLQ.
[GroupMappingOffboardingQueueStalled](#groupmappingoffboardingqueuestalled) and
[GroupMappingOffboardingDLQGrowing](#groupmappingoffboardingdlqgrowing) cannot
fire while these series are missing. This is a ticket.

**Likely causes:** the CloudWatch exporter is down, or its IAM role lost
`cloudwatch:GetMetricData`/`ListMetrics`. Other causes: the queue was renamed
(`alerts.consumer.sourceQueueName`/`dlqName`), the exporter uses a different
naming scheme or label (YACE: adjust `alerts.consumer.queueLabel` and the
metric names), or the exporter's config dropped the queue.

**Diagnosis:**

```promql
count by (__name__, queue_name) ({__name__=~"aws_sqs_.*", queue_name=~"tenant-lifecycle-groupmap-q.*"})
up{job=~".*cloudwatch.*"}
```

**Mitigation:** fix the exporter. If there is no CloudWatch exporter, set
`alerts.consumer.cloudwatchExporter=false`, which drops the two queue alerts and
this meta-alert. Until it is fixed, check depth by hand with the `aws` commands
in [GroupMappingOffboardingQueueStalled](#groupmappingoffboardingqueuestalled).

## GroupMappingConsumerHandlerErrors

**Meaning:** for 10 minutes, deliveries of a consumed event have failed in
the handler (`platform_messages_failed_total{reason="handler_error"}`) or
panicked (`reason="handler_panic"`). platform-events retries each one, and
forwards it to the DLQ after the 5th delivery. Permanent rejects (schema
violation, malformed envelope, tenant mismatch, stale purge) are not counted
here: they are forwarded to the DLQ and acknowledged on the first delivery.

**Likely causes:** a failing cascade (see
[GroupMappingOffboardingCascadeFailing](#groupmappingoffboardingcascadefailing)),
an inbox ledger failure (`processed_events` unreachable or the app role
lacking its grants), or a panic in the handler (a code defect).

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=1h | grep -E 'handler (error|panic)|processed_events|cascade'
```

**Mitigation:** fix the dependency or roll back the defect. Messages that
exhaust their deliveries in the meantime are in the DLQ; redrive them once
the cause is fixed (see
[GroupMappingPurgeMessageDeadLettered](#groupmappingpurgemessagedeadlettered)).

## GroupMappingDBPoolSaturated

**Meaning:** on the worst replica, more than 90% of the Postgres pool's
connections (`PG_MAX_CONNS`, Helm 20) have been checked out for 10 minutes.
`/readyz` stays green while the server still answers (pgcommon's
`Pool.Health` saturated shortcut), so this is the early warning that GM-I1
logins and the consumer are about to queue for connections.

**Diagnosis:** compare with GM-I1 traffic and latency on the dashboard, and
check for long-running statements:

```sh
psql "$PGURL" -c "SELECT pid, now() - query_start AS age, state, left(query, 80) FROM pg_stat_activity WHERE datname = current_database() ORDER BY age DESC LIMIT 20;"
```

**Mitigation:** a real load increase → scale out (the HPA does so on CPU or
RPS) and check PgBouncer's `default_pool_size` before raising
`PG_MAX_CONNS`. Stuck statements → find the blocking query
(`pg_blocking_pids`) and terminate it.

## GroupMappingDBPoolAcquireErrors

**Meaning:** on the worst replica, more than 5% of connection acquires have
failed for 5 minutes (acquire timeout, closed pool, or the database or
PgBouncer is unreachable). Requests on that pod fail with `503
db_unavailable`. Pages.

**Diagnosis:** check [GroupMappingDatabaseDown](#groupmappingdatabasedown)
and PgBouncer health, then the pod's logs for `db_unavailable`.

**Mitigation:** restore connectivity (database, PgBouncer, NetworkPolicy
egress). If only one pod is affected, delete it so it reconnects.

## GroupMappingDBQueryErrorRatioHigh

**Meaning:** more than 5% of this service's own SQL statements have failed
for 10 minutes. Library-internal statements (GUC binding, BEGIN/COMMIT) are
counted only when they fail.

**Diagnosis:** the slow-query and error logs carry the SQLSTATE:

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=1h | grep -E 'SQLSTATE|db_unavailable|mapping_conflict'
```

**Mitigation:** depends on the SQLSTATE: `55P03`/`40P01`/`40001` mean
contention (see [GroupMappingDBRetriesExhausted](#groupmappingdbretriesexhausted)),
class `08`/`53`/`57` mean connectivity or resources, `42501` means a missing
grant (a migration not applied — see [Startup refused](../runbooks.md#startup-refused-unsafe-role-or-schema-out-of-date)).

## GroupMappingDBQueryLatencyHigh

**Meaning:** the p99 statement latency has been above 1s for 10 minutes.
The statement timeout is 5s, so requests are close to `503 request_timeout`.

**Diagnosis:** `pg_stat_statements` for the slowest statements, and lock
waits in `pg_stat_activity` (`wait_event_type = 'Lock'`).

**Mitigation:** a lock queue → find and end the blocker. A plan regression
→ `ANALYZE` the mapping tables. Database saturation → scale the database or
shed load.

## GroupMappingDBRetriesExhausted

**Meaning:** transactions kept failing with a deadlock (`40P01`) or a
serialization failure (`40001`) through every retry pgcommon made. The
caller of that reconcile PUT got `409 mapping_conflict`.

**Diagnosis:** concurrent PUTs for the same tenant normally serialize on the
per-tenant advisory lock, so repeated exhaustion points at an unexpected
lock order or a long transaction holding row locks. Check `pg_stat_activity`
and the `mapping_conflict` log lines.

**Mitigation:** usually self-limiting (the caller retries). If sustained,
find the conflicting writer.

## GroupMappingDBSlowQueriesSustained

**Meaning:** more than one statement every 10 seconds has exceeded the
slow-query threshold (`PG_SLOW_QUERY_THRESHOLD`, 200ms) for 15 minutes.
Ticket, not page.

**Diagnosis:** the slow-query WARN lines name the statement and duration:

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=1h | grep -i 'slow query'
```

**Mitigation:** tune the statement or index, or raise the threshold if the
latency is expected.

## GroupMappingSLO1_GMI1LatencyFastBurn

**Meaning:** SLO-1 (99% of GM-I1 requests under 100ms) is burning error budget
at 14.4× or more over both 5m and 1h. At that rate the 30-day budget is gone in
about 2 days. This pages.

**Likely causes, diagnosis and mitigation:** see
[GroupMappingResolutionHotPathLatency](#groupmappingresolutionhotpathlatency).
Also check whether login traffic spiked, with HPA at `maxReplicas`
(`kubectl -n $NS get hpa`).

## GroupMappingSLO1_GMI1LatencySlowBurn

**Meaning:** SLO-1 has burned budget at 6× or more over both 6h and 30m, for 15
minutes. This is a slower degradation and is raised as a ticket. The 30m window
lets it resolve soon after recovery.

**Action:** investigate during working hours, following
[GroupMappingResolutionHotPathLatency](#groupmappingresolutionhotpathlatency).
Common slow-burn causes are table growth without `ANALYZE`, a plan regression
after a Postgres minor upgrade, and a creeping CPU limit.

## GroupMappingSLO2_WriteErrorRateFastBurn

**Meaning:** more than 1.44% of GM-2/GM-4/GM-5 reconcile writes are failing with
a 5xx (`iam_group_mapping_writes_total{result="error"}`) over both 1h and 5m — 14.4×
the 0.1% budget — with at least 0.01 writes/s over the last hour. 4xx outcomes
(`result="rejected"`: validation, 403 `role_assignment_forbidden`, 409
`mapping_conflict`, 422 `department_not_in_catalog`) are excluded from both
sides of the ratio, so these are genuine server-side failures.

**Likely causes:** Postgres unavailable or a statement timeout (both 503
`db_unavailable`), a request-context deadline (`request_timeout`), the Catalog
Service unreachable on GM-4, or a migration/schema mismatch after a deploy.

**Diagnosis:**

```promql
sum by (mapping_type, result) (rate(iam_group_mapping_writes_total{job="group-mapping"}[5m]))
```

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=15m | grep -E 'ReplaceMappings|mapping_conflict|db_unavailable'
psql "$PGURL" -c "select * from pgcommon_migrations order by 1 desc limit 5;"
```

**Mitigation:** restore Postgres, or roll back a release that changed the write
path ([Deploy and rollback](../runbooks.md#deploy-and-rollback)). Tenant admins can safely
retry PUTs, because they are full-replacement reconciles.

## GroupMappingSLO2_WriteErrorRateSlowBurn

**Meaning:** SLO-2 is burning budget at 6× or more over both 6h and 30m (more
than 0.6% of writes failing with 5xx), with at least 0.01 writes/s over the last
hour. At that rate the 30-day budget lasts about 5 days. Raised as a ticket.

**Action:** same diagnosis as
[GroupMappingSLO2_WriteErrorRateFastBurn](#groupmappingslo2_writeerrorratefastburn).
Typical slow-burn causes are intermittent statement timeouts on a growing
tenant, PgBouncer pool saturation at peak (`platform_db_pool_acquire_duration_seconds`),
and short Catalog Service blips on GM-4.

## GroupMappingSLO3_OffboardingErrorRateElevated

**Meaning:** the offboarding cascade error rate has stayed above zero for 20
minutes or more. The design expects transient failures to self-heal on
redelivery, so a sustained rate means a persistent failure. This is a ticket
companion to the page
[GroupMappingOffboardingCascadeFailing](#groupmappingoffboardingcascadefailing).

**Action:** follow
[GroupMappingOffboardingCascadeFailing](#groupmappingoffboardingcascadefailing),
and check `tenant-lifecycle-groupmap-q-dlq` depth
([GroupMappingOffboardingDLQGrowing](#groupmappingoffboardingdlqgrowing)).

## GroupMappingWriteLatencyHigh

**Meaning:** the p99 reconcile write latency (GM-2/GM-4/GM-5) exceeded 2 s
over the last 10 minutes for at least one `mapping_type`. The histogram measures
end-to-end latency including write-slot queue time + PostgreSQL advisory-lock wait
+ DB diff + audit entry commit (`iam_group_mapping_write_duration_seconds`).

**Diagnosis:**

1. Check `iam_group_mapping_write_duration_seconds` p99 by `mapping_type` and
   `result` to narrow down which write type is slow.
2. Check `platform_db_pool_acquire_duration_seconds` — pool saturation is the
   most common cause (all write slots busy, writes queuing behind each other).
3. Check `platform_db_query_duration_seconds{pool="group-mapping"}` p99 — a slow
   statement timeout or a heavy reconcile diff could cause it.
4. For `tenant_role` mapping type: check whether `CATALOG_ROLES_SQS_QUEUE_URL`
   is set and the gm:roles cache is warm. If the catalog is unreachable,
   `validateRoles` will fail fast with 503; latency spikes from an empty cache
   indicate Valkey or Catalog connectivity issues.
5. Check `platform_db_transaction_retries_total` — repeated deadlock/serialization
   failures on the same tenant inflate latency because each retry adds backoff.

**Mitigation:** if caused by pool saturation, reduce `WRITE_CONCURRENCY` or add
replicas. For advisor-lock contention on a single hot tenant, check if that
tenant's admin is running many concurrent PUTs (reconcile design limits this).

## GroupMappingResolutionLatencyHigh

**Meaning:** the p99 GM-I1 Postgres resolution latency exceeded 100 ms over the
last 5 minutes (`iam_group_mapping_resolution_duration_seconds`). GM-I1 is on the
federated login hot path; sustained high latency will breach SLO-1 and delay every
SSO login for affected tenants.

**Diagnosis:**

1. The histogram measures only the inner Postgres round-trip (three queries,
   one transaction). Rule out network/transport issues by checking
   `platform_http_request_duration_seconds{route="/internal/tenants/:id/group-resolution"}`.
2. Check `platform_db_pool_acquire_duration_seconds` — a saturated pool is
   the most common cause. GM-I1 competes with tenant-admin writes for pool
   connections; if `WRITE_CONCURRENCY` is too high or a large PUT is running,
   resolution is delayed.
3. Check `platform_db_query_duration_seconds` for slow query times. A missing
   index (e.g. if `idx_gtrm_tenant_role_id` was dropped) would cause full
   table scans on `group_tenant_role_mappings`.
4. Verify the `role_id IS NOT NULL` filter is not causing unexpected scans.
   After migration 0004 enforces NOT NULL, the filter is a no-op; until then,
   ensure the index on `(tenant_id, role_id)` is used by the planner.

**Mitigation:** reduce write concurrency to free pool connections for GM-I1.
SLO-1 (p99 ≤ 100 ms on the HTTP round-trip) uses `platform_http_request_duration_seconds`;
this alarm fires earlier, on the DB layer alone, to give warning before the SLO is breached.

## GroupMappingRolesInvalidationFailing

**Meaning:** more than 50% of `gm:roles` cache invalidations triggered by
`RoleCatalogChanged` events on `catalog-groupmap-roles-q` have failed over the
last 15 minutes (`iam_group_mapping_roles_invalidations_total{result="error"}`).
Dynamic tenant-level roles (ADR-0009) may remain stale in the gm:roles cache
for up to 600 s, causing GM-5 to validate role IDs against outdated data.

**Diagnosis:**

1. The roles consumer returns `nil` on cache errors (best-effort/idempotent),
   so the SQS message is acknowledged and no retry occurs. The only signal is
   this alert.
2. Check Valkey connectivity: `iam_group_mapping_cache_requests_total{key="gm:roles"}`.
   If Valkey is unreachable, `InvalidateRoles` returns an error on every event.
3. Check whether `CATALOG_ROLES_SQS_QUEUE_URL` is set and the consumer is
   running (`platform_messages_received_total{queue="catalog-groupmap-roles-q"}`).
4. If the consumer is not receiving messages, check the SQS queue depth in
   CloudWatch (`aws_sqs_approximatenumberofmessagesvisible{queue_name="catalog-groupmap-roles-q"}`).

**Mitigation:** restore Valkey connectivity. The 600s TTL self-heals once
Valkey is reachable — no manual cache flush is needed. If the queue has
accumulated messages during the outage, the consumer will process them in
order on restart, converging to the latest role state.
