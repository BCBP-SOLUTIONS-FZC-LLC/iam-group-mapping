# group-mapping-jit-config runbooks

One section per alert in `deploy/helm/group-mapping/templates/prometheusrule.yaml`
(and its flat copies in `deploy/monitoring/`). Every alert's `runbook_url` is
`alerts.runbookBaseURL` + `#<alert name, lower-cased>`, the GitHub anchor of the
matching heading below. **Rename a heading only together with its alert.**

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
curl -s localhost:9090/metrics | grep -E '^(iam_group_mapping_|platform_|events_|sqs_)'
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
[Startup refused: unsafe role or schema out of date](#startup-refused-unsafe-role-or-schema-out-of-date)),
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
step from [Deploy and rollback](#deploy-and-rollback), making sure the password
matches `DATABASE_URL` in the app `existingSecret`, then
`kubectl -n $NS rollout restart deploy/group-mapping`. For a Postgres outage,
follow [GroupMappingDatabaseDown](#groupmappingdatabasedown).

## GroupMappingDatabaseDown

**Meaning:** no pod has passed its `/readyz` Postgres ping for 3 minutes:
`max(iam_group_mapping_db_up) == 0` while at least one pod is being scraped
healthy (`up == 1`). Readiness gates on Postgres, so pods leave the Service and
GM-I1 fails on every login. Writes return `503 db_unavailable`.

`iam_group_mapping_db_up` is updated **only** by a real Postgres ping. A saturated
pool (every connection busy) no longer sets it, so a 0 here means a failed
round trip, not load. There is no `absent()` arm: a fleet that is simply down
or not scraped pages as [GroupMappingDown](#groupmappingdown), not here.

**Likely causes:** the RDS instance, RDS Proxy or PgBouncer is down or failing
over; the app role's password was rotated in the database but not in the app
Secret (or the other way round); `networkPolicy.egress.postgres.to` no longer
covers the database subnets; connection exhaustion (`too many connections`,
SQLSTATE class 53) on PgBouncer or RDS.

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=15m | grep -iE 'postgres|pgx|db_unavailable|password|connect'
curl -s localhost:9090/metrics | grep -E '^iam_group_mapping_db_up|^pg'   # via port-forward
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

**Meaning:** the gincommon `TimeoutMiddleware` (15s) has been cancelling
requests before the handler responded, continuously for 5 minutes.

**Likely causes:** a request blocked on Postgres (lock waits, pool exhaustion with
goroutines queued in `pgxpool.Acquire`, RDS I/O saturation), a slow Catalog
Service on GM-4, or Valkey dial hangs (for example `VALKEY_TLS` does not match
the server: a plaintext client against an ElastiCache TLS-only endpoint hangs
until its dial timeout).

**Diagnosis:**

```promql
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

Also check the pgcommon pool metrics on `:9090/metrics` (acquire wait) and the
`db.query` spans in tracing.

**Mitigation:** `ANALYZE` the three mapping tables if their stats are stale,
scale out (`autoscaling.minReplicas`), raise the CPU limits if the pods are
throttled, or raise `PG_MAX_CONNS` when acquire waits dominate and PgBouncer is
idle.

## GroupMappingHighLatency

**Meaning:** p99 across all routes has been above 2s for 10 minutes.

**Likely causes:** the same as the two latency alerts above. GM-2/GM-4/GM-6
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

## GroupMappingOffboardingCascadeFailing

**Meaning:** at least one `TenantMembershipsPurged` cascade delete failed in the
last 30 minutes. The message is not acknowledged and SQS redelivers it. After 5
receives the dead-letter handler fires and SQS redrives it to
`tenant-lifecycle-groupmap-q-dlq`. **This is the GDPR deletion path**: until the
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
consuming receives until SQS redrives it to the DLQ.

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

**Meaning:** platform-events counted a message on the queue whose body is not a
valid event envelope (`platform_messages_failed_total{reason="malformed"}`), and then
**deleted it**. It is not retried and never reaches the DLQ. If it was a
`TenantMembershipsPurged`, that tenant's group mappings were **not** erased. This
pages because it is silent data retention on the GDPR deletion path.

**Likely causes:** a producer bug or schema change (a non-JSON body, or a raw SNS
envelope because `RawMessageDelivery` was switched off on the subscription),
someone sending test messages to the queue by hand, or a new producer publishing
to the wrong topic.

**Diagnosis:** the platform-events log line carries the (truncated) body:

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=2h | grep 'failed to unmarshal message body'
aws sns list-subscriptions-by-topic --topic-arn <tenant-lifecycle-topic-arn> \
  | jq '.Subscriptions[] | select(.Endpoint|test("groupmap"))'
aws sns get-subscription-attributes --subscription-arn <sub-arn> | jq .Attributes.RawMessageDelivery
```

**Mitigation:**

1. From the logged body (or the producer's own logs or outbox), identify the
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
3. Fix the producer or subscription, and record the incident for the GDPR
   deletion log.

## GroupMappingPurgeMessageDeadLettered

**Meaning:** in the last 15 minutes, a `TenantMembershipsPurged` went to
the DLQ. Either it was a permanent reject forwarded on its first delivery
(`platform_dlq_messages_total{reason}`, and the DLQ message's `DLQReason`
attribute: `malformed_envelope`, `payload_mismatch` or `stale_purge`), it
exhausted its retries (the dead-letter handler fired:
`reason="retries_exhausted"`), or it failed Glue decode
(`platform_messages_failed_total{reason="decode_error"}`: left visible, so it burns
receives until SQS redrives it). Either way, the message ends up on
`tenant-lifecycle-groupmap-q-dlq` **un-applied**. This fires minutes before
[GroupMappingOffboardingDLQGrowing](#groupmappingoffboardingdlqgrowing) and does
not need the CloudWatch exporter.

**Likely causes:** a persistent cascade failure (see
[GroupMappingOffboardingCascadeFailing](#groupmappingoffboardingcascadefailing)),
the producer changing its Glue wire format or schema so that the in-repo
`GlueDecodeCodec` rejects it, or a purge **older than 8 days** that the consumer
refused on purpose (see
[Stale TenantMembershipsPurged refused](#stale-tenantmembershipspurged-refused)).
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
[Stale TenantMembershipsPurged refused](#stale-tenantmembershipspurged-refused)).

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

## Stale TenantMembershipsPurged refused

**Meaning:** the consumer refuses to apply a `TenantMembershipsPurged` whose
envelope timestamp is **more than 8 days old**. Eight days is the
`processed_events` dedup retention, which equals the DLQ's message retention.
Past that age the dedup record may already be gone. A late redelivery or a DLQ
redrive would then re-run the cascade, possibly against a tenant that has
since been **re-onboarded under the same id**, wiping its live mappings.

The handler returns an error, so the message is retried until
`maxReceiveCount`, and SQS then moves it to `tenant-lifecycle-groupmap-q-dlq`.
This pages
[GroupMappingPurgeMessageDeadLettered](#groupmappingpurgemessagedeadlettered).
A purge that was already applied, and is still in `processed_events`, is acked
quietly as a duplicate and never reaches this check. An envelope with no
timestamp is accepted.

**Diagnosis:** the log line reads
`envelope <event-id> for tenant <tenant-id> is from <timestamp>, older than the 192h0m0s dedup window — refusing to replay a stale purge`.

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --max-log-requests=20 --since=2h | grep 'refusing to replay a stale purge'
aws sqs receive-message --region $REGION --queue-url "$DLQ_URL" \
  --max-number-of-messages 10 --visibility-timeout 0 --attribute-names All --message-attribute-names All
```

**Procedure (operator override):** apply a stale purge only once you have
confirmed that it still applies.

1. **Confirm the tenant has not been re-onboarded.** Check with the tenant-lifecycle
   owner (Core) that `<tenant-id>` is still offboarded and has no active
   memberships. Also check that it has no mappings written after the event's
   timestamp. Any row whose `created_at`/`updated_at` is later than the event
   means the tenant is live again: **do not apply** the purge. Delete the
   message from the DLQ instead.
   ```sh
   psql "$PGURL" -c "select 'dept_role', max(updated_at) from group_dept_role_mappings where tenant_id = '<tenant-id>'
     union all select 'tenant_role', max(updated_at) from group_tenant_role_mappings where tenant_id = '<tenant-id>'
     union all select 'dept', max(updated_at) from group_dept_mappings where tenant_id = '<tenant-id>';"
   ```
2. **Allow exactly those event ids.** Set `STALE_PURGE_OVERRIDE_EVENT_IDS`
   through the chart's `env` values, from a checkout of the deployed release
   tag. The value is a comma-separated list of envelope **event** UUIDs, not
   tenant ids. Setting it rolls the pods. A malformed UUID is a config error
   that stops every pod from starting, so copy the ids carefully.
   ```sh
   helm -n $NS upgrade group-mapping ./deploy/helm/group-mapping --reuse-values \
     --set-string 'env.STALE_PURGE_OVERRIDE_EVENT_IDS=<event-id-1>\,<event-id-2>' \
     --wait --timeout 10m
   kubectl -n $NS get deploy group-mapping -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="STALE_PURGE_OVERRIDE_EVENT_IDS")].value}'
   ```
3. **Redrive** the DLQ (see
   [GroupMappingPurgeMessageDeadLettered](#groupmappingpurgemessagedeadlettered)).
   Each allowed event logs `applying stale TenantMembershipsPurged allowed by
   operator override` and is then recorded in `processed_events`. Any other
   stale event is refused again and returns to the DLQ.
4. **Remove the override** once the redrive has drained, so a future stale
   purge is refused again:
   ```sh
   helm -n $NS upgrade group-mapping ./deploy/helm/group-mapping --reuse-values \
     --set-string env.STALE_PURGE_OVERRIDE_EVENT_IDS= --wait --timeout 10m
   ```
   If you put the override in `values-production.yaml` or
   `PRODUCTION_VALUES_FILE` instead, delete it there too. Otherwise the next
   release carries it forward.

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

Cross-check [GroupMappingSQSReceiveErrors](#groupmappingsqsreceiveerrors) and
[GroupMappingOffboardingCascadeFailing](#groupmappingoffboardingcascadefailing).

**Mitigation:** fix the underlying failure. For a real backlog, raise
`CONSUMER_CONCURRENCY` (1..64; each worker holds a pool connection, so check
`PG_MAX_CONNS`) or scale out the replicas.

## GroupMappingOffboardingDLQGrowing

**Meaning:** `tenant-lifecycle-groupmap-q-dlq` has had visible messages for 5
minutes (from the CloudWatch exporter). Each message is a purge that has **not**
been applied.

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

**Meaning:** more than 1.44% of GM-2/GM-4/GM-6 reconcile writes are failing with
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
path ([Deploy and rollback](#deploy-and-rollback)). Tenant admins can safely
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

---

# Operational procedures

These sections are not tied to an alert.

## Deploy and rollback

**How a release deploys:** pushing a `vX.Y.Z` tag runs `.github/workflows/release.yml`.
Its `deploy-gate` job runs in the `production` environment. At most one runs at a
time (concurrency group `deploy-production`, never cancelled mid-flight). The job:

1. Verifies the cosign signature of the pushed image digest, using the same
   keyless identity that signed it.
2. Runs `helm upgrade --install --rollback-on-failure` (Helm 4) with, in order:
   - the chart's `values.yaml`
   - `deploy/helm/group-mapping/values-production.yaml`, or the file named by the
     `PRODUCTION_VALUES_FILE` repo variable
   - a temporary values file with the image tag and digest and, if the repo
     variables are set, the `existingSecret` / `migration.existingSecret`
     names. No credential ever passes through the pipeline or Helm values.

   The chart refuses to render if the production file still contains any
   `REPLACE_ME` placeholder. Because `strictProduction` is set, it also refuses
   when an egress peer is empty, when `migration.existingSecret` is missing or
   `migration.databaseURL` is used instead, when `existingSecret` is missing or
   any `secretValues` entry is set, when the Istio mesh policies are not both
   enabled with `internalCallerPrincipals` (unless `mesh.acknowledgeNoMesh=true`),
   or when `image.digest` is missing.
3. Runs migrations as the pre-upgrade hook Job. If a migration fails, the release
   fails before any pod rolls.
4. Checks that the deployed digest is the signed one and waits for the rollout.
   The `helm --timeout` is 10m, which covers the migration hook plus a
   25%-surge rollout of up to `maxReplicas`. Before the upgrade, the job also
   records the non-probe request rate and the GM-I1 call rate
   (`iam_group_mapping_resolution_calls_total`) over the previous 10 minutes.

   When the mesh is enabled, the job checks that every Running app pod has an
   `istio-proxy` container (a regular sidecar, or a native sidecar init
   container). If any pod lacks one, it rolls back.

   It then applies the 2-minute health gate over non-probe traffic. The gate
   rolls back (`helm rollback` to the previous revision, or `helm uninstall`
   on a first install) when any of these holds:
   - the 5xx ratio is above 1%;
   - a Prometheus query fails;
   - Prometheus has no `platform_http_requests_total` for the release at all
     (scraping is broken);
   - there **was** non-probe or GM-I1 traffic before the upgrade but **none**
     after it (callers can no longer reach the new pods);
   - more than 1% of requests, and at least 5 of them, are 4xx on unmatched or
     `/internal*` routes of the public port (callers still sending GM-I1 to
     8080 instead of the internal port 8081);
   - Istio metrics exist and more than 1% of
     `istio_requests_total{destination_workload="group-mapping"}` are `403` or
     `503` (the sidecar is rejecting requests before they reach the app,
     through an AuthorizationPolicy or mTLS mismatch).

   If there was no non-probe traffic before or after the upgrade (a quiet
   deploy, or a first install), the gate passes with a warning: it cannot
   measure anything, but nothing failed.
5. Only after the gate passes, the `promote` job points the release tags
   (`X.Y.Z`, `X.Y`, `X`, and `latest` for non-pre-releases) at the deployed
   digest with `docker buildx imagetools create`. Until then the image exists
   only as its digest plus a unique, never-reused
   `candidate-<tag>-<run_id>-<run_attempt>` tag. That tag is applied after the
   CVE scan passes, so registry cleanup cannot reap the digest before
   promotion, and no consumer can pull a release tag that failed its gate. An
   existing `X.Y.Z` tag that points at a different digest is never
   overwritten; the job fails instead.

   The exact `X.Y.Z` tag is always created. The floating `X.Y`, `X` and
   `latest` tags move only when the new version is semver-greater than the
   version they currently point at, read from the image's
   `org.opencontainers.image.version` label. A patch release on an older line
   (for example `1.2.5` after `1.3.0`) therefore leaves `1` and `latest`
   alone. If the current version cannot be determined, the job leaves that
   tag where it is and emits a `::warning::`.

Required before the first release:

| Kind | Name | Purpose |
|---|---|---|
| Variable | `AWS_DEPLOY_ROLE_ARN`, `EKS_CLUSTER_NAME`, `AWS_REGION` | **Preferred cluster credentials.** The deploy job assumes this role through GitHub OIDC (`id-token: write`) and builds its kubeconfig with `aws eks update-kubeconfig`. The role's trust policy must allow `token.actions.githubusercontent.com` for this repo's `environment:production`. It must also be mapped to a deploy identity in the cluster (EKS access entry) with RBAC for every kind the chart renders: core, apps, policy, autoscaling, networking, Istio `security.istio.io`, Gateway API / `gateway.envoyproxy.io`, `monitoring.coreos.com`, plus Secrets (Helm release storage) and pods list/get (sidecar assertion) |
| Secret | `KUBECONFIG_B64` | Alternative to the above: a **self-contained** kubeconfig (e.g. a ServiceAccount token with the same RBAC). An `exec: aws eks get-token` kubeconfig does not work without the OIDC role |
| Variable (optional) | `DEPLOY_RUNNER` | Runner label for deploy-gate. A GitHub-hosted runner can reach only a **public** EKS endpoint and an internet-reachable `PROMETHEUS_URL`. For a private endpoint or an in-cluster Prometheus, use a self-hosted runner in the VPC. The runner needs `aws` (CLI v2), `kubectl`, `jq`, `curl` and `bash`, the tools GitHub-hosted runners ship with; Helm and Cosign are installed by the job |
| Secret | `GO_PRIVATE_TOKEN` | Read access to the private `BCBP-SOLUTIONS-FZC-LLC` Go modules for the image build |
| Variable | `K8S_NAMESPACE` | Target namespace — no default, the job fails if unset. Must equal the IRSA trust's namespace (`deploy/iam/policy.tf.example`) |
| Variable | `PROMETHEUS_URL` | Post-deploy health gate. It must be reachable **from the deploy runner** (see `DEPLOY_RUNNER`), or the baseline step refuses to deploy |
| Variable | `MIGRATION_EXISTING_SECRET` | Pre-created Secret holding `MIGRATION_DATABASE_URL` (or set `migration.existingSecret` in the overlay) — required under `strictProduction` |
| Variable | `APP_EXISTING_SECRET` | Pre-created Secret holding the app's `DATABASE_URL` (+ optional `VALKEY_PASSWORD`/`VALKEY_USERNAME`), or set `existingSecret` in the overlay — required under `strictProduction`, which rejects `secretValues`. The old `RELEASE_DATABASE_URL`/`RELEASE_VALKEY_PASSWORD`/`RELEASE_MIGRATION_DATABASE_URL` secrets are no longer read — delete them |
| Variable (optional) | `PRODUCTION_VALUES_FILE` | Path, **inside this repo at the release tag**, of the filled production overlay. The job checks out the tag and reads the file from there, so commit the filled copy (e.g. `deploy/helm/group-mapping/values-production-<env>.yaml`) **before** pushing the tag. The default `values-production.yaml` still has `REPLACE_ME` placeholders and refuses to render |

**Releases run only from the tag.** Either push `vX.Y.Z`, or dispatch with
`gh workflow run release.yml --ref vX.Y.Z -f tag=vX.Y.Z`. A dispatch from a
branch is refused. The tagged commit must be on `main`, and the image
signature is verified against `release.yml@refs/tags/vX.Y.Z` exactly. Also
configure these in GitHub, where the repo can't check them:
- a tag ruleset protecting `v*` (who may create or move release tags);
- `production` environment protection (required reviewers, and deployment
  limited to `v*` tags).

**The database, before anything else:**

1. Create the database (e.g. `group_mapping`) and a **migration role that
   owns it**. `0001_init` creates tables in `public`, which needs CREATE there
   (PG15+). It revokes `CREATE ON SCHEMA public FROM PUBLIC`, which needs
   ownership of `public`, so run `ALTER SCHEMA public OWNER TO <migration role>`
   on PG ≤14 or where the bootstrap user owns it. The role also needs
   `CREATEROLE` if `group_mapping_app` isn't pre-created.
   `rds_superuser` membership covers all of this on RDS.
2. Put the migration role's DSN (**direct to RDS, not via PgBouncer**; the
   runner's advisory lock is session-scoped) in the migration Secret as
   `MIGRATION_DATABASE_URL`.

In the cluster, before the first release:

- **Give the runtime role a login password.** Migrations create
  `group_mapping_app` as `NOLOGIN` with no password. On every run they **fail**
  (`RAISE EXCEPTION`) if an existing `group_mapping_app` is `SUPERUSER` or
  `BYPASSRLS`. They never alter the role's attributes themselves, so a DBA must
  fix such a role by hand (`ALTER ROLE group_mapping_app NOSUPERUSER
  NOBYPASSRLS`). Infra must set the password out of band, as a DBA
  role, before any app pod starts: once per environment and again on every
  rotation. Use the same password as `DATABASE_URL` in the app Secret:
  ```sh
  # Fresh database, BEFORE the first release (preferred: the migration's
  # IF NOT EXISTS then skips creation and only checks the attributes):
  psql "$PGURL" -c "CREATE ROLE group_mapping_app LOGIN PASSWORD '<secret>' NOSUPERUSER NOBYPASSRLS;"
  # Role already exists (created NOLOGIN by a migration), or on rotation:
  psql "$PGURL" -c "ALTER ROLE group_mapping_app LOGIN PASSWORD '<secret>';"
  psql "$PGURL" -c "select rolcanlogin, rolbypassrls, rolsuper from pg_roles where rolname = 'group_mapping_app';"  # t, f, f
  ```
  Until this is done, every pod exits at startup (CrashLoopBackOff): the
  pool pings Postgres before serving, and the log reads `connect to postgres
  (if the role cannot log in, provision it ...): ... password authentication
  failed for user "group_mapping_app"`. The release's `--wait` then times
  out and rolls back.
- **Pooler auth for the role.** `DATABASE_URL` goes through PgBouncer or RDS
  Proxy, so a Postgres password is not enough on its own:
  - PgBouncer with `auth_file`/`userlist.txt`: add `group_mapping_app` (or
    configure `auth_query`).
  - RDS Proxy: register a Secrets Manager secret for `group_mapping_app` on
    the proxy.

  Without it, pods crash-loop exactly as above, but the error comes from the
  pooler.
- **Keep the role out of other databases.** Roles are cluster-wide, and
  every database grants `CONNECT` to `PUBLIC` by default. If environments or
  services share a Postgres cluster, a single `group_mapping_app` password
  would reach every database on it. Prefer a dedicated cluster (or at least a
  dedicated database) per environment. On a shared cluster, as a DBA, run
  `REVOKE CONNECT ON DATABASE <db> FROM PUBLIC;` on every database, and grant
  `CONNECT` explicitly: `GRANT CONNECT ON DATABASE group_mapping TO group_mapping_app;`.
  The migration's `REVOKE CREATE ON SCHEMA public FROM PUBLIC` also assumes a
  database dedicated to this service.
- The app Secret (`existingSecret` / `APP_EXISTING_SECRET`) must exist in the
  namespace, managed by External Secrets Operator or the Secrets Manager CSI
  driver, with key `DATABASE_URL` for `group_mapping_app` via PgBouncer.
- Istio in the cluster, plus the SPIFFE principals of the GM-I1 callers in the
  overlay (`mesh.authorizationPolicy.internalCallerPrincipals`). The chart labels
  the pods for injection itself: `sidecar.istio.io/inject: "true"`, or
  `istio.io/rev: <mesh.revision>` for a revisioned control plane. GM-I1 has no
  in-process authorization. The internal port is always STRICT mTLS, and the
  AuthorizationPolicy restricts it to those principals.

  Envoy Gateway is usually **not** mesh-injected, so `gatewayPrincipals` is
  empty by default. `/api/*` is then allowed from any source on the http port
  (`mesh.peerAuthentication.httpPortMode: PERMISSIVE`), protected by the
  gateway's JWT validation and the NetworkPolicy. Set `gatewayPrincipals` and
  `httpPortMode: STRICT` only if the gateway is injected. Without Istio,
  `mesh.acknowledgeNoMesh: true` is the explicit, risk-accepted escape hatch.
- GM-I1 callers (for example iam-org-membership) must call the internal port
  **8081** (`http://group-mapping.<ns>.svc:8081/internal/tenants/<id>/group-resolution`).
  Port 8080 no longer serves `/internal/*`.
- The namespace must already exist: the deploy runs without `--create-namespace`.
- The migration Secret named above, and a `kubernetes.io/dockerconfigjson`
  pull Secret for private GHCR (`imagePullSecrets` in the overlay), must
  exist in that namespace — the migration hook Job pulls the image first.
- The IRSA role must trust `system:serviceaccount:<K8S_NAMESPACE>:group-mapping-jit-config`.
- **The SQS side** (see `deploy/iam/README.md`, `deploy/iam/policy.tf.example`):
  - `tenant-lifecycle-groupmap-q` and its DLQ `tenant-lifecycle-groupmap-q-dlq`.
  - A redrive policy with **`maxReceiveCount=5`**. The consumer's
    `WithMaxReceiveCount(4)` fires the dead-letter handler on the 5th
    delivery, just before SQS redrives. Any other value breaks
    `GroupMappingPurgeMessageDeadLettered`.
  - DLQ retention of **at least 8 days**, matching the dedup window and the
    stale-purge guard.
  - The SNS subscription from Core's tenant-lifecycle topic with
    `RawMessageDelivery=true`.
  - **The queue resource policy** (`deploy/iam/queue-policy.json`, see
    `deploy/iam/README.md` "Queue policy"):
    - `SendMessage` is allowed only from Core's topic, and every other sender
      is explicitly denied.
    - Receive, delete and purge are allowed only for this service's role and
      the break-glass roles.

    Without the Denies, anyone in the account with `sqs:SendMessage` on `*`
    can forge a purge and wipe a tenant's mappings. Verify with a
    `send-message` from a non-service principal: it must fail with
    `AccessDenied`.
  - The KMS key policy (`deploy/iam/policy-kms.json`) for a CMK-encrypted
    queue.
- **The Catalog Service must admit this workload**: its own NetworkPolicy /
  AuthorizationPolicy must allow `group-mapping-jit-config`. GM-4 writes
  otherwise return 503 `catalog_service_unavailable`.
- **The tenant-admin API route** (`/api/v1`). `strictProduction` requires one
  of two options:
  - `ingress.enabled` with `ingress.gateway.jwt.providers`: the chart renders
    the HTTPRoute plus an Envoy Gateway JWT SecurityPolicy, and every provider
    maps `x-user-id`, `x-tenant-id` and `x-tenant-roles` from the token.
  - `ingress.externallyManaged.owner`, naming the team or file that owns an
    external route. That route must honor the same contract: the three headers
    are stripped from client requests and set only from the verified token.
    Otherwise any client can send `x-tenant-roles: tenant_owner`.

  `networkPolicy.ingressControllerNamespaceSelector` must name the gateway's
  namespace.
- **Prometheus must select the chart's ServiceMonitor and PrometheusRule.**
  `strictProduction` requires `serviceMonitor.additionalLabels`, e.g.
  `release: kube-prometheus-stack`. Unscraped, the first release's health
  gate finds no `platform_http_requests_total` and uninstalls the release.
  A CloudWatch exporter must export the SQS metrics, or set
  `alerts.consumer.cloudwatchExporter=false`.
- **Keycloak client mappers**, matching `ingress.gateway.jwt.providers` in
  the overlay:
  - an audience mapper adding `group-mapping` to `aud`. The chart requires
    `audiences`, so a token minted for another client in the realm is
    rejected.
  - a `tenant_id` claim: a single-valued string (UUID).
  - `tenant_roles` as **one comma-separated string**, e.g.
    `tenant_admin,tender_admin`. Keycloak's role and attribute mappers
    default to multivalued JSON arrays, which the app doesn't parse. The
    caller then has no role and gets 403 on everything, and the health gate
    passes a quiet first install, so nothing flags it.

  Every provider's claim mappers must be admin-controlled: an issuer where
  users can set their own attributes could mint `tenant_roles`.
- **The Gateway admits the route**: the Gateway listener's
  `allowedRoutes.namespaces` must include this release's namespace, or the
  HTTPRoute is never attached (`kubectl get httproute -n $NS` shows it not
  `Accepted`). Envoy Gateway's global rate-limit service must be enabled
  for the per-tenant rate limit (`ingress.securityPolicy.rateLimit`).
- **Go-live check — forged identity headers are stripped.** Send a request
  through the gateway with a **valid** token that lacks `tenant_roles`, plus a
  forged `x-tenant-roles: tenant_owner` header. It must get 403. If it gets
  200, the gateway is passing client headers through: add an Envoy Gateway
  `ClientTrafficPolicy` on the Gateway (owned by the gateway team) with
  `headers.earlyRequestHeaders.remove: [x-user-id, x-tenant-id, x-tenant-roles]`.
  That runs before `jwt_authn`, so the verified claim headers survive.
- **Valkey auth + TLS**: production refuses to start without `VALKEY_PASSWORD`
  (in the app Secret) and `VALKEY_TLS=true`. Anything that can write to the
  cache could otherwise poison GM-4 department validation and admin reads.
  `VALKEY_ALLOW_NO_AUTH=true` is the explicit opt-out.
- **Alertmanager routing**: route `severity="page"`, the only pageable
  severity, to the pager, and add the inhibit rules. See
  `deploy/monitoring/alertmanager/routing.example.yaml`.

**Downgrade refused:** the deploy refuses a tag older than the version
running in production, for example a backport `v1.2.5` after `v1.3.0`. The job
stops before `helm upgrade` with `Downgrade refused`. To deploy an older
version on purpose, re-run the workflow with `allow_downgrade=true`.
Migrations are forward-only, so the older code must tolerate the current
schema.

**Automatic rollback:** any failure or cancellation after a successful
`helm upgrade` rolls back to the exact pre-deploy revision (`PRE_REV`). A
first install is uninstalled instead. If the cluster API stays unreachable,
the job fails with `Rollback could not run` and prints the command to run by
hand.

**Queued releases:** production deploys serialize on the `deploy-production`
concurrency group. GitHub keeps only one *pending* run per group, so if a third
release is queued behind a running deploy, the second one's deploy-gate is
cancelled and shows as cancelled, not failed. Nothing was deployed for it.
Re-run it once the queue is clear.

**Manual rollback:**

```sh
helm -n $NS history group-mapping
helm -n $NS rollback group-mapping <REVISION> --wait --timeout 10m
kubectl -n $NS rollout status deploy/group-mapping
kubectl -n $NS get deploy group-mapping -o jsonpath='{.spec.template.spec.containers[0].image}'
```

- `helm rollback` does **not** run the pre-upgrade migration hook backwards.
  Migrations are forward-only (`pgcommon_migrations`). Rolling back the binary
  is safe only if the older binary tolerates the newer schema. Check
  `CHANGELOG.md` for the release you are leaving.
- Use `helm rollback`, not `kubectl rollout undo`. The kubectl command leaves Helm's
  release history pointing at the wrong baseline.
- If a migration hook failed, its Job and pod are kept for diagnosis until the
  next upgrade replaces them:
  `kubectl -n $NS logs job/group-mapping-migrate`. A chart-managed DSN Secret
  (dev/CI only) is deleted even on failure.

## Metric names: observability-standard migration

Metrics follow the Enterprise Platform Observability Standard
(`docs/observability.md`). The release that introduced it renamed
`group_mapping_*` to `iam_group_mapping_*` and `group_mapping:*` recording
rules to `iam_group_mapping:*`, and added the Tier 1 `platform_messages_*`,
`platform_retry_total` and `platform_dlq_messages_total`. The old names are
still emitted until the sunset in `deploy/monitoring/metrics-inventory.yaml`.

**Deploying that release:**

1. Apply `deploy/monitoring/prometheus-adapter-rule.yaml` first (merge it
   into the adapter's ConfigMap and restart prometheus-adapter). It serves
   both `iam_group_mapping_requests_per_second` (the new HPA) and
   `group_mapping_requests_per_second` (the old one). Check:
   `kubectl get --raw /apis/custom.metrics.k8s.io/v1beta1 | jq -r '.resources[].name' | grep requests_per_second`.
2. Upgrade the chart as usual. The flat `deploy/monitoring/*.yml` rule files
   change too, so reload them in a non-operator Prometheus.
3. For the few minutes of the rollout, old pods emit only legacy names, so
   alerts and SLO ratios see only the new pods. `kubectl describe hpa`
   showing `<unknown>` for the RPS metric means step 1 was skipped. The HPA
   still scales on CPU in the meantime.

**Dashboards or alerts outside this repo** that read a legacy name keep
working until the sunset. Move them to the `iam_group_mapping_*` name. It
has the same labels and values, plus `domain` and `environment`.

**At the sunset**, follow the removal checklist in `docs/observability.md`.
CI fails once the date has passed.

## Startup refused: unsafe role or schema out of date

**Meaning:** after the migrations run and before it serves anything, the app
checks two preconditions against Postgres. If either fails, the app exits.
The pods go into CrashLoopBackOff and
[GroupMappingNotReady](#groupmappingnotready) fires.

- **Unsafe runtime role.** The connected role, or any role it is a member of,
  is `SUPERUSER` or `BYPASSRLS`. The log reads
  `runtime role is SUPERUSER/BYPASSRLS, owns a mapping table, or is a member of such a role`.
  RLS would not apply to such a role, so tenant isolation would be void.
- **Table owned by the runtime role.** The role owns a mapping table, or is a
  member of the owner. It could switch RLS off. The log says the same as the
  unsafe-role case. Fix: `ALTER TABLE ... OWNER TO <migration role>`.
- **RLS not enforced.** The log reads `row-level security is not enforced on
  every mapping table`. RLS was disabled or `NO FORCE`d, or the
  `tenant_isolation` policy is gone. This is drift, not a code bug. Restore
  it (`ALTER TABLE <t> ENABLE ROW LEVEL SECURITY; ALTER TABLE <t> FORCE ROW
  LEVEL SECURITY;`, and recreate the policy from `0001_init.up.sql`), then
  investigate who changed it.
- **Table not found.** The log reads `schema out of date: table(s) ... not
  found on the search_path`. `DATABASE_URL` points at the wrong database, or
  migrations never ran there. Do **not** recreate anything; fix the DSN or
  run the migration job.
- **Schema out of date.** The mapping tables have no `group_key` column. The
  log reads `schema out of date: table(s) ... have no group_key column`.
  The database was migrated by an earlier, pre-release version of
  `0001_init`, which was later amended in place. The migration runner does not
  checksum files, so it reports "no change".

**Diagnosis:**

```sh
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --previous | grep -E 'SUPERUSER/BYPASSRLS|row-level security is not enforced|schema out of date|NOSUPERUSER NOBYPASSRLS'
psql "$PGURL" -c "select r.rolname, r.rolsuper, r.rolbypassrls from pg_roles r where pg_has_role('group_mapping_app', r.oid, 'MEMBER');"
psql "$PGURL" -c "select table_name from information_schema.columns where column_name = 'group_key';"
```

**Mitigation:**

- Unsafe role: make sure `DATABASE_URL` in the app Secret uses
  `group_mapping_app`, never the migration role or a superuser. As a DBA, run
  `ALTER ROLE group_mapping_app NOSUPERUSER NOBYPASSRLS` and revoke any
  membership in a `SUPERUSER`/`BYPASSRLS` role. Then run
  `kubectl -n $NS rollout restart deploy/group-mapping`.
- Schema out of date: this happens only on **local/dev databases** created
  before the amendment. Drop the dev volume and recreate it with
  `make compose-down` (or `docker compose down -v`), then `make docker-up`. It
  never happens on a fresh production database, which only ever sees the
  current `0001_init`. If it appears in a shared environment, that database
  predates the first release: recreate it rather than adding the columns by
  hand.

### Migration refused an unsafe role

The migration job now checks `group_mapping_app` (and its role memberships)
in Go before golang-migrate starts, and fails with `group_mapping_app must be
NOSUPERUSER NOBYPASSRLS`. It leaves nothing dirty. Fix the role (step 1
below) and re-run the release.

**Older binaries only (dirty state):** on a database where infra pre-created
`group_mapping_app` with `SUPERUSER` or `BYPASSRLS`, `0001_init` raises
`group_mapping_app must be NOSUPERUSER NOBYPASSRLS` and rolls back. The
migration runner (golang-migrate, tracking table `pgcommon_migrations`)
records version 1 as **dirty** before running the file. Every later run,
including the Helm migration Job, then fails with `ErrMigrationDirty`, even
after the role is fixed.

**Mitigation:**

1. Fix the role as a DBA:
   `ALTER ROLE group_mapping_app NOSUPERUSER NOBYPASSRLS;` Also revoke any
   membership in a `SUPERUSER`/`BYPASSRLS` role.
2. Confirm nothing from `0001_init` was applied. The file runs as one
   transaction, so a refusal applies nothing. Check:
   `psql "$MIGRATION_DATABASE_URL" -c "select to_regclass('group_dept_role_mappings');"`
   It should show `NULL`.
3. Clear the dirty marker. Only do this when step 2 confirmed an empty schema:
   `psql "$MIGRATION_DATABASE_URL" -c "delete from pgcommon_migrations where version = 1 and dirty;"`
4. Re-run the release, or the migration Job. The runtime check described
   [above](#startup-refused-unsafe-role-or-schema-out-of-date) also refuses such
   a role at every app start, so a `BYPASSRLS` grant made after the migration
   ran is caught too.

## Accepted residual risks

Documented rather than fixed in this service:

- **Catalog trust**: the Catalog client sends fixed identity headers
  (`x-user-id: iam-system`). The Catalog Service must authorize on mesh
  identity (`cluster.local/ns/<ns>/sa/group-mapping-jit-config`), not those
  headers.
- **GM-I1 per-caller rate**: bounded per call (1000 groups, 5s statement
  timeout). Write concurrency is capped (`WRITE_CONCURRENCY`) so writes can't
  starve it, but a compromised allowed caller could still loop GM-I1 against
  the pool.
- **Realm-wide group names**: a tenant admin can map any IdP group name to
  roles *within their own tenant*. The effect is tenant-scoped.
- **GitHub settings**: tag rulesets and `production` environment rules live
  in GitHub, not the repo (see "Releases run only from the tag").
- **PUT after purge**: a PUT with a still-valid token after
  `TenantMembershipsPurged` can recreate that tenant's rows. There is no
  tombstone yet; that is a product decision on re-onboarding.

## Backup and restore

**What is at stake:** three small, tenant-scoped config tables
(`group_dept_role_mappings`, `group_tenant_role_mappings`, `group_dept_mappings`)
plus `processed_events`, the consumer dedup table with 8-day retention. Losing
the mapping tables breaks login-time group resolution (GM-I1 returns empty
mappings). It does not lose any group memberships, which this service does not own.

**Backups** are provided by the shared RDS instance, through automated snapshots
and point-in-time recovery (PITR) within the backup retention window. This
service takes no backups of its own.

**Restore a bad write or a corrupted table (PITR to a new instance):**

1. Pick a restore time just before the incident, using the release time or the
   `"group mappings replaced"` audit log line (tenant, user, diff summary) in
   the app logs.
2. Restore to a **new** instance. Never restore in place:
   ```sh
   aws rds restore-db-instance-to-point-in-time --region $REGION \
     --source-db-instance-identifier <prod-instance> \
     --target-db-instance-identifier group-mapping-restore-$(date +%Y%m%d%H%M) \
     --restore-time <UTC ISO-8601> --db-subnet-group-name <subnet-group> \
     --vpc-security-group-ids <sg> --no-publicly-accessible
   aws rds wait db-instance-available --db-instance-identifier <new-instance>
   ```
3. Verify the restored database before any traffic reaches it:
   ```sh
   psql "$RESTORED_DBA_URL" -c "select * from pgcommon_migrations order by 1 desc limit 3;"
   psql "$RESTORED_DBA_URL" -c "select rolname, rolbypassrls from pg_roles where rolname = 'group_mapping_app';"   # must be false
   psql "$RESTORED_DBA_URL" -c "select relname, relrowsecurity, relforcerowsecurity from pg_class where relname like 'group_%_mappings';"  # all true
   psql "$RESTORED_DBA_URL" -c "select count(*) from group_dept_role_mappings;"
   # RLS smoke test as the app role: with no GUC bound, the app role must see 0 rows.
   psql "$RESTORED_APP_URL" -c "select count(*) from group_dept_role_mappings;"      # expect 0
   ```
4. Choose one of:
   - **Copy the affected tenant's rows back** into production. This is the usual
     choice when one tenant is affected. As the DBA role, export each table from
     the restored instance:
     `\copy (select * from <table> where tenant_id = '<tenant>') to '<table>.csv' csv`.
     Then, in one production transaction, run
     `delete from <table> where tenant_id = '<tenant>'` followed by
     `\copy <table> from '<table>.csv' csv`. Finally, invalidate that tenant's
     cache: `valkey-cli DEL gm:mappings:<tenant>:local`.
   - **Switch the service to the restored instance**, if the whole database is
     lost. Point PgBouncer/RDS Proxy at the new endpoint. Otherwise update
     `DATABASE_URL` in the app Secret (ESO / `existingSecret`) and the migration
     Secret. Then roll the pods with `helm upgrade ... --set rotationEpoch=$(date +%s)`,
     or `kubectl -n $NS rollout restart deploy/group-mapping`, and flush
     `gm:mappings:*` in Valkey.
5. Check that `/readyz` is green and that GM-I1 returns mappings for a known tenant.

**Fallback if there is no usable backup:** the data is small, declarative config.
Every `PUT` is a full-replacement reconcile, so tenant admins (or the admin
UI/BFF, from its own export) can re-PUT each tenant's desired state
(GM-2/GM-4/GM-6) against an empty database, whose schema the migration
hook Job recreates. Offboarding needs no replay. A tenant that was offboarded during the
gap simply has no rows to restore. After a PITR, however, re-apply any
`TenantMembershipsPurged` received after the restore point (see
[GroupMappingPurgeMessageMalformed](#groupmappingpurgemessagemalformed) for the
manual cascade). Otherwise the restore resurrects deleted tenants' mappings.
