# group-mapping-jit-config runbooks

Operational procedures for this service. **Alert runbooks** (one section per
alert, the target of every alert's `runbook_url`) are in
[`docs/observability/runbooks.md`](observability/runbooks.md).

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

## Stale TenantMembershipsPurged refused

**Meaning:** the consumer refuses to apply a `TenantMembershipsPurged` whose
envelope timestamp is **more than 8 days old**. Eight days is the
`processed_events` dedup retention, which equals the source queue's message
retention (8 days; the DLQ keeps messages 14 days). Past that age the dedup record may already be gone. A late redelivery or a DLQ
redrive would then re-run the cascade, possibly against a tenant that has
since been **re-onboarded under the same id**, wiping its live mappings.

The handler returns a permanent reject, so the consumer forwards the original
message to `tenant-lifecycle-groupmap-q-dlq` on its first delivery
(`DLQReason=stale_purge`) instead of retrying it. This pages
[GroupMappingPurgeMessageDeadLettered](observability/runbooks.md#groupmappingpurgemessagedeadlettered).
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
   [GroupMappingPurgeMessageDeadLettered](observability/runbooks.md#groupmappingpurgemessagedeadlettered)).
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
- **Give the audit drainer role a login password.** `0002_audit_outbox`
  creates `group_mapping_audit_drainer` (platform-audit's outbox runner role)
  `NOLOGIN` with no password, and **fails** if the drainer is, or is a member
  of, a `SUPERUSER`/`BYPASSRLS` role, or if `group_mapping_audit_drainer` and
  `group_mapping_app` are members of each other in either direction (never
  grant one to the other). Provision its password the same way and at the same time as
  `group_mapping_app`'s, with a different secret, and put its DSN in the app
  Secret as `AUDIT_DRAINER_DATABASE_URL` (required in production; the dev
  `group_mapping_audit_drainer_dev_password` is refused there):
  ```sh
  psql "$PGURL" -c "CREATE ROLE group_mapping_audit_drainer LOGIN PASSWORD '<secret>' NOSUPERUSER NOBYPASSRLS;"   # fresh database
  psql "$PGURL" -c "ALTER ROLE group_mapping_audit_drainer LOGIN PASSWORD '<secret>';"                           # exists, or rotation
  psql "$PGURL" -c "select rolcanlogin, rolbypassrls, rolsuper from pg_roles where rolname = 'group_mapping_audit_drainer';"  # t, f, f
  ```
  If the role cannot log in, startup fails with `connect audit drainer pool
  (AUDIT_DRAINER_DATABASE_URL, role group_mapping_audit_drainer)`. Register
  it with the pooler like `group_mapping_app` if its DSN goes through one, and
  keep it out of other databases the same way.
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
  driver, with key `DATABASE_URL` for `group_mapping_app` via PgBouncer, and
  key `AUDIT_DRAINER_DATABASE_URL` for `group_mapping_audit_drainer`.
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
- The IRSA role must trust `system:serviceaccount:<K8S_NAMESPACE>:iam-group-mapping`
  (the chart's `serviceAccount.name`, set explicitly in `values.yaml` and
  `values-production.yaml`; the IAM role name is unchanged).
- **The SQS side** (see `deploy/iam/README.md`, `deploy/iam/policy.tf.example`):
  - `tenant-lifecycle-groupmap-q` and its DLQ `tenant-lifecycle-groupmap-q-dlq`.
  - A redrive policy with **`maxReceiveCount=5`**. The consumer's
    `WithMaxReceiveCount(4)` fires the dead-letter handler on the 5th
    delivery, after which platform-events forwards it to the DLQ (SQS's own
    redrive is the backstop). Any other value breaks
    `GroupMappingPurgeMessageDeadLettered`. A missing or malformed
    RedrivePolicy fails startup (`build consumer pipeline`).
  - Source-queue retention of 8 days (691200 s), matching the dedup window
    and the stale-purge guard, and DLQ retention of 14 days.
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
  AuthorizationPolicy must allow this workload's ServiceAccount,
  `iam-group-mapping`. GM-4 writes
  otherwise return 503 `catalog_service_unavailable`.
- **Audit Log must admit this workload (blocks go-live).** platform-audit's
  outbox runner delivers AL-5 entries to iam-audit-log as the principal
  `cluster.local/ns/iam/sa/iam-group-mapping`. It is present in iam-audit-log's
  chart values (`mesh.authorizationPolicy.internalCallerPrincipals` and
  `networkPolicy.internalCallers`); verify it is deployed in every
  environment, and that this chart's
  `networkPolicy.egress.auditLog` (port 8080) must allow the Audit Log pods.
  Until then every delivery is answered 401/403 and waits as `not_admitted`
  (`PlatformAuditNotAdmitted`); writes are unaffected, entries queue. Verify
  from a pod in each environment that platform-audit's `Client.Probe` returns
  `ProbeAdmitted` (not `ProbeAdmittedUnverified`).
- **A named owner for parked audit rows.** Entries the runner gives up on are
  parked as `failed` (Audit Log rejected them, or their attempt budget ran
  out) and stay in `pending_audit_entries` with the full entry (group names,
  actor) until an operator requeues, discards or resolves them. Rows waiting
  on `skew` or `not_admitted` are not parked: they deliver on their own once
  Audit Log knows the type or admits this service. The IAM platform team owns
  parked rows and uses the binary's operator tool, run from a pod with the
  drainer DSN (every change writes its own audit entry):

  ```
  group-mapping audit-admin list
  group-mapping audit-admin list-waiting
  group-mapping audit-admin requeue -id <row-id> -operator <your-user-uuid> -reason "<why, no personal data>"
  group-mapping audit-admin discard|resolve … (same flags)
  ```

  Known issue (platform-audit v0.1.0): `-id`, `requeue`, `discard` and
  `resolve` fail with `PG_BOUNCER_MODE=true` ("unable to encode
  []uuid.UUID"). Until the library fix, run them with `PG_BOUNCER_MODE=false`
  and a DSN that reaches Postgres directly. `PlatformAuditEntriesParked` and
  the oldest-failed alert must route to the owner: Alertmanager matches
  `alertname=~"PlatformAudit.*", service="group-mapping"` (the governed
  alerts carry no `team` label). See
  [observability/runbooks.md](observability/runbooks.md#audit-delivery-platform-audit).
- **The tenant-admin API route** (`/api/v1`). `strictProduction` requires one
  of two options:
  - `ingress.enabled` with `ingress.gateway.jwt.providers`: the chart renders
    the HTTPRoute plus an Envoy Gateway JWT SecurityPolicy, and every provider
    maps `x-user-id`, `x-tenant-id` and `x-tenant-roles` from the token. The
    policy sets `mergeType: StrategicMerge`, so it merges with the
    Gateway-level SecurityPolicy (the gateway's ext_authz stays on the route)
    instead of replacing it — this needs Envoy Gateway v1.8 or later.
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
schema. An older binary that runs migrations at startup
(`RUN_MIGRATIONS=true`) refuses to start against a schema with a newer
version (`ErrVersionNotInSource`, since pgcommon v1.4.1). The same applies to
the migration hook: a downgrade with `allow_downgrade=true` is still a
`helm upgrade`, so with `migration.enabled=true` (the default) the
pre-upgrade migration Job runs the **older** binary with `MIGRATE_ONLY=true`.
Across a schema change, pgcommon's `migrate.Runner` returns
`ErrVersionNotInSource`, the Job fails and the release stops before any pod
rolls. To go back across a schema change, use `helm rollback` (below), which
runs no migration hook.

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

- `helm rollback` does **not** run the pre-upgrade migration hook (there is no
  pre-rollback hook), so unlike a `helm upgrade` to an older image it is not
  stopped by `ErrVersionNotInSource` in the migration Job. Migrations are
  forward-only (`pgcommon_migrations`). Rolling back the binary
  is safe only if the older binary tolerates the newer schema, and it must
  not run migrations at startup: with `RUN_MIGRATIONS=true` an older binary
  refuses to start against a newer schema version (`ErrVersionNotInSource`,
  since pgcommon v1.4.1). The chart sets `RUN_MIGRATIONS=false` whenever
  `migration.enabled` is true. Check `CHANGELOG.md` for the release you are
  leaving.
- Use `helm rollback`, not `kubectl rollout undo`. The kubectl command leaves Helm's
  release history pointing at the wrong baseline.
- If a migration hook failed, its Job and pod are kept for diagnosis until the
  next upgrade replaces them:
  `kubectl -n $NS logs job/group-mapping-migrate`. A chart-managed DSN Secret
  (dev/CI only) is deleted even on failure.

## Startup refused: unsafe role or schema out of date

**Meaning:** after the migrations run and before it serves anything, the app
runs its startup checks against Postgres (VerifyRuntime on the app role and, with AUDIT_DRAINER_DATABASE_URL set, VerifyDrainerRuntime on the audit drainer role). If any fails, the app exits.
The pods go into CrashLoopBackOff and
[GroupMappingNotReady](observability/runbooks.md#groupmappingnotready) fires.

- **Unsafe runtime role.** The connected role, or any role it is a member of,
  is `SUPERUSER` or `BYPASSRLS`. The log reads
  `runtime role is SUPERUSER/BYPASSRLS, owns a table it is subject to RLS on, or is a member of such a role or of group_mapping_audit_drainer`.
  RLS would not apply to such a role, so tenant isolation would be void.
- **Member of the drainer role.** The runtime role is a member of
  `group_mapping_audit_drainer`, so it would inherit the drainer's
  cross-tenant `audit_drainer_all` policy on `pending_audit_entries`. The log
  says the same as the unsafe-role case. Fix:
  `REVOKE group_mapping_audit_drainer FROM group_mapping_app;`.
- **Table owned by the runtime role.** The role owns a mapping table or
  `pending_audit_entries`, or is a member of the owner. It could switch RLS off. The log says the same as the
  unsafe-role case. Fix: `ALTER TABLE ... OWNER TO <migration role>`.
- **RLS not enforced.** The log reads `row-level security is not enforced as
  migrated on every mapping table`, followed by the table names. RLS was
  disabled or `NO FORCE`d, the `tenant_isolation` policy is gone or altered,
  or an extra permissive policy was added — on a mapping table or on
  `pending_audit_entries` (where `tenant_isolation` must be the only
  permissive policy for the app role). This is drift, not a code bug. Restore
  it (`ALTER TABLE <t> ENABLE ROW LEVEL SECURITY; ALTER TABLE <t> FORCE ROW
  LEVEL SECURITY;`, and recreate the policy from `0001_init.up.sql`, or for
  `pending_audit_entries` from `0002_audit_outbox.up.sql`), then investigate
  who changed it.
- **Unsafe audit drainer role.** Only when `AUDIT_DRAINER_DATABASE_URL` is
  set. The log reads `AUDIT_DRAINER_DATABASE_URL role is SUPERUSER/BYPASSRLS,
  a member of group_mapping_app or of such a role, owns pending_audit_entries,
  or has a privilege on a mapping table or processed_events`
  (`postgres.VerifyDrainerRuntime`, before the runner is built). Fix: make the
  DSN use `group_mapping_audit_drainer`; as a DBA run `ALTER ROLE
  group_mapping_audit_drainer NOSUPERUSER NOBYPASSRLS`, revoke any membership
  in `group_mapping_app` or a `SUPERUSER`/`BYPASSRLS` role, and revoke every
  grant it holds on the mapping tables and `processed_events`.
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
kubectl logs -n $NS -l app.kubernetes.io/name=group-mapping --prefix --previous | grep -E 'SUPERUSER/BYPASSRLS|row-level security is not enforced|schema out of date|NOSUPERUSER NOBYPASSRLS|audit drainer'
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
  identity (`cluster.local/ns/<ns>/sa/iam-group-mapping`), not those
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
plus `processed_events`, the consumer dedup table with 8-day retention, and
`pending_audit_entries`, platform-audit's outbox of Audit Log entries not yet
delivered. Losing
the mapping tables breaks login-time group resolution (GM-I1 returns empty
mappings). It does not lose any group memberships, which this service does not own.

**Backups** are provided by the shared RDS instance, through automated snapshots
and point-in-time recovery (PITR) within the backup retention window. This
service takes no backups of its own.

**Restore a bad write or a corrupted table (PITR to a new instance):**

1. Pick a restore time just before the incident, using the release time or the
   `"group mappings replaced"` audit log line (tenant, user, diff summary) in
   the app logs, or the `config.group_mapping.*` entry in Audit Log.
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
(GM-2/GM-4/GM-5) against an empty database, whose schema the migration
hook Job recreates. Offboarding needs no replay. A tenant that was offboarded during the
gap simply has no rows to restore. After a PITR, however, re-apply any
`TenantMembershipsPurged` received after the restore point (see
[GroupMappingPurgeMessageMalformed](observability/runbooks.md#groupmappingpurgemessagemalformed) for the
manual cascade). Otherwise the restore resurrects deleted tenants' mappings.
