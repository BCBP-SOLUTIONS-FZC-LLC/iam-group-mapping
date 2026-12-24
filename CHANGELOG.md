# Changelog

All notable changes to group-mapping-jit-config are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
`.github/workflows/changelog-check.yml` requires every PR touching
`cmd/`, `internal/`, `api/`, or `deploy/` to add an entry under
`## [Unreleased]`; `.github/scripts/verify-changelog-entry.sh` requires a
matching `## [X.Y.Z]` section before a version tag can be released.

## [Unreleased]

### Added (2026-12-24 — compatibility scaffolding and dependency updates)

- **Migration `0004_drop_tenant_role_enum`** (`0004_drop_tenant_role_enum.{up,down}.sql`) checked in. Drops `chk_gtrm_no_member`, `role_code`, enforces `role_id NOT NULL`, and drops the `tenant_role` enum. Apply to production after full `role_id` backfill is confirmed.
- **Local dev scripts:**
  - `scripts/seed-master.sh` — idempotent test-data loader for ADR-0009 (platform default roles, sample tenant-role mappings). Run after `make docker-up` + `make run`.
  - `scripts/mock-catalog-roles.py` — local mock for CAT-I3 (`GET /api/v1/internal/roles`); run alongside `make docker-up` to serve realistic role data without a Catalog Service instance.
- **Local postgres-init:**
  - `deploy/local/postgres-init/03-catalog-db.sql` — creates the `catalog_db` database on first volume init (required by `mock-catalog-roles.py`).
  - `deploy/local/postgres-init/04-catalog-roles.sh` — seeds platform default roles into the catalog DB.
- **`make seed`** target in `Makefile` — runs `scripts/seed-master.sh`.
- **`platform-gincommon/v2` v2.13.1**, **`platform-audit/cmd/audittypecheck` v0.1.4**, **`golangci-lint/v2` v2.16.0**, **`golang.org/x/vuln` v1.11.0** — patch/minor updates; no API or behaviour change. `ldez/usetesting` v0.5.1 pulled transitively.

### Added (2026-12-21 — ADR-0009: Dynamic tenant-level roles / Director & MD approval)

- **ADR-0009 (Option C) — Company-defined roles.** The fixed `tenant_role` Postgres enum (`tenant_owner`, `tenant_admin`, `tender_admin`, `member`) is replaced by a dynamic `role_id uuid` column in `group_tenant_role_mappings` referencing the Catalog / Admin Config service's `roles` table. All IAM services are still in development so this is a clean migration with no compatibility period.

  **What changed:**
  - `group_tenant_role_mappings.role_code` → `role_id uuid` (migration `0003_dynamic_tenant_roles.up.sql`). The column is added as nullable; `0004` will enforce NOT NULL after the backfill is confirmed.
  - GM-5 (`PUT /group-mappings/tenant-roles`) now accepts `role_id` (UUID from Catalog) instead of a fixed `role_code` string. Validation is a runtime CAT-I3 lookup (600 s `gm:roles` cache).
  - GM-6 response now returns `role_id`, `role_name`, `role_display_name` instead of `role_code`.
  - GM-I1 group-resolution response `tenant_role_mappings[].role_id` is now a UUID; `role_name` is enriched from the `gm:roles` cache.
  - New `RoleCatalogChanged` consumer on `catalog-groupmap-roles-q` invalidates `gm:roles:{tenant}` on role create/update/retire (ADR-0009). Activated by `CATALOG_ROLES_SQS_QUEUE_URL`.
  - New env vars: `CATALOG_ROLES_SQS_QUEUE_URL`, `CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT`.
  - `VerifyRuntime` startup check now rejects a binary deployed against a database that does not yet have the `role_id` column.
  - New platform default roles seeded by Catalog: `director` (`requires_mfa=true`) and `managing_director` (`requires_mfa=true`), enabling Director/MD approval limits for large tenders (business requirement: Director above 5 M / risk 40; MD above 20 M / risk 60).

  **Deploy sequence:**
  1. Apply migration `0003` (adds `role_id` nullable + index).
  2. Deploy the new binary (writes `role_id`; rejects if column is absent).
  3. Backfill `role_id` from Catalog for any rows written before the migration.
  4. Apply `0004` migration (enforces `NOT NULL`) — now in repo as `0004_drop_tenant_role_enum.{up,down}.sql`; hold for production until backfill is confirmed.

- **New Tier 3 metrics (Enterprise Platform Observability Standard):**
  - `iam_group_mapping_write_duration_seconds{mapping_type, result}` — reconcile write end-to-end latency histogram (advisory-lock wait + DB write).
  - `iam_group_mapping_resolution_duration_seconds{result}` — GM-I1 live Postgres resolution latency histogram.
  - `iam_group_mapping_roles_invalidations_total{result}` — `gm:roles` cache invalidation counter.
  - `iam_group_mapping_roles_catalog_request_seconds{outcome}` — CAT-I3 HTTP call latency histogram.
  - All existing Tier 3 metrics now carry `tier_rationale` in `metrics-inventory.yaml`. Catalog dependency histograms have `migration_candidate` tracking `platform_dependency_request_seconds` pending governance.

- **New CI gate:** `validate-dependencies.yml` — OWASP Dependency-Check on `go.mod`, blocking on CVSS ≥ 7.0. Needs secret `NVD_API_KEY`. Suppressions via `config/dependency-check-suppressions.xml`.

- **Go 1.27.5**, **golang:1.27.5-bookworm** builder image, all platform libraries updated to latest:
  - `platform-audit` v0.1.2 → v0.1.3
  - `platform-events/v2` v2.4.0 → v2.6.0
  - `platform-gincommon/v2` v2.9.0 → v2.12.0
  - `platform-pgcommon/v2` v2.2.0 → v2.2.1

### Fixed (2026-12-22 — ADR-0009 production-readiness)

- **perf(validateRoles):** GM-5 write path now issues exactly one `GetRoles` call and builds a local `roleID→name` map for enrichment. Previously a cache miss under a Valkey write failure could issue N+2 serial HTTP requests to CAT-I3 (one per desired mapping + `ValidateRoles` + `lookupOwnerRoleID`). The fix reduces GM-5 to O(1) catalog calls regardless of the desired set size.
- **fix(iam):** `deploy/iam/policy.json` now grants `sqs:ReceiveMessage`, `sqs:DeleteMessage`, and `sqs:ChangeMessageVisibility` for `catalog-groupmap-q` (`ConsumeCatalogDepartmentsQueue`) and `catalog-groupmap-roles-q` (`ConsumeCatalogRolesQueue`). Without these grants the optional consumers fail with `AccessDenied` at first poll even when the queue URL is set.
- **fix(alerts):** New `GroupMappingRolesInvalidationFailing` alert mirrors `GroupMappingCatalogInvalidationFailing` — fires when >50 % of `gm:roles` invalidations fail over 15 minutes. Without it, a Valkey outage affecting the roles consumer produces no operational signal. Runbook section added for this alert plus the previously-unlinked `GroupMappingWriteLatencyHigh` and `GroupMappingResolutionLatencyHigh` runbook anchors.
- **fix(helm):** `CATALOG_SQS_QUEUE_URL`, `CATALOG_ROLES_SQS_QUEUE_URL`, and their `_VISIBILITY_TIMEOUT` variants added to `values.yaml` (documented defaults) and `values-production.yaml` (empty placeholders with inline IRSA requirement comment).

### Changed (2026-12-22 — platform-events v2.6.0)

- **`platform-events/v2` v2.5.0 → v2.6.0** — syncs `platform_dependency_request_seconds` help text with platform-audit v0.1.3. No API, schema, or behaviour change to this service.

### Changed (2026-11-18 — platform-audit v0.1.2)

- **`platform-audit` and `cmd/audittypecheck` v0.1.1 → v0.1.2.** The PATCH pins iam-audit-log v0.2.0 (one new entry type, Catalog's `config.plan.trial_profile.updated`); no API, schema or behaviour change here.

This service has never been deployed and no version has ever been tagged —
everything to date lives here under `[Unreleased]`.

### Changed (2026-11-18 — platform-audit v0.1.1)
- **`platform-audit` and `cmd/audittypecheck` v0.1.0 → v0.1.1.** The PATCH fixes uuid array parameters on PgBouncer-mode pools, so `group-mapping audit-admin`'s `-id`, `requeue`, `discard` and `resolve` work with `PG_BOUNCER_MODE=true`. The known-issue workaround (run with `PG_BOUNCER_MODE=false` and a direct DSN) is gone from the tool's help and `docs/runbooks.md`; `TestAuditAdmin_ListsAndRequeuesParkedRows` now runs the binary in PgBouncer mode, and the pinned known-issue test is now `TestAuditAdmin_IDFilterInPgBouncerMode`, a regression test.

### Fixed (2026-11-18 — platform-audit adoption review)
- **`group-mapping audit-admin` usage text** re-wrapped: the PgBouncer known-issue note had run into the operator-flags paragraph. The note now says the bug is fixed in platform-audit v0.1.1 and how to work around it until the upgrade. Help text only.
- **CI `metrics-lint`:** `platform-gincommon` v2.1.0 → v2.6.1 and `platform-events` v2.2.1 → v2.3.0. The central Platform Observability Registry knows the `platform_audit_*` families and `library="platform-audit"` only from gincommon v2.6.0 (v2.6.1 carries the corrected help texts); the other IAM adopters moved first.
- **GM-2/GM-4/GM-5 refuse a non-UUID caller with 401** (`writeActor`) before the transaction. Previously the write committed and platform-audit skipped its invalid entry, so the change was unaudited (PA-INV-3) and `PlatformAuditInvalidEntries` paged.
- **The audit runner keeps delivering through the shutdown drain:** it is started on `context.WithoutCancel(gctx)`, so SIGTERM no longer ends it; the existing `Stop` after the HTTP shutdown is the real stop. Its timeout is `AUDIT_LOG_TIMEOUT` + 5 s (10–30 s, `auditStopTimeoutFor`), still in parallel with the 35 s SQS drain, so the 84 s worst case is unchanged.
- **`AUDIT_LOG_BASE_URL` is required in production** (`loadConfig`), and the chart's `AUDIT_DRAINER_DATABASE_URL` Secret key is required (not `optional`) under `strictProduction`.
- **`audittypecheck` now checks something:** entries are built with a variable `EntryType`, which the analyzer cannot see, so `make audit-typecheck` always passed. `internal/adapter/outbound/postgres/audit_entry_types_test.go` lists each emitted type as a constant `audit.Entry` literal (what the analyzer checks), and `TestAuditEntryTypes_AreComplete` requires every `AuditEntry*` constant in `port/audit.go` to be in both that table and `port.AuditEntryTypes`.
- **`PlatformAuditRunnerAbsent`'s environment** comes from `env.ENVIRONMENT` normalized like `observability.NormalizeEnvironment` (the metrics' label), not `APP_ENV`; an unknown value fails the render.
- **The platform-audit dashboard ships with the chart** (`dashboards/platform-audit.json`, the library's v0.1.0 file verbatim, in the Grafana dashboard ConfigMap).
- **New operator tool `group-mapping audit-admin`** (`list`, `list-waiting`, `requeue`, `discard`, `resolve`) over the drainer role and platform-audit's audited operator helpers (`-operator`, `-reason` and a selector required for changes). `TestAuditAdmin_ListsAndRequeuesParkedRows` runs the real binary. Known issue in platform-audit v0.1.0: `-id`, `requeue`, `discard` and `resolve` fail in PgBouncer mode ("unable to encode []uuid.UUID"); until the library fix, run them with `PG_BOUNCER_MODE=false` and a direct DSN (pinned by `TestAuditAdmin_IDFilterInPgBouncerMode_KnownLibraryIssue`).
- **Docs:**
  - `docs/runbooks.md` describes parked rows correctly (only `failed` is parked; `skew` and `not_admitted` deliver on their own), with the `audit-admin` commands and the Alertmanager route `alertname=~"PlatformAudit.*", service="group-mapping"` (the governed alerts carry no `team` label);
  - `mapping_count` is documented as the number of distinct group names, not of mapping rows;
  - admission is worded as "present in iam-audit-log's values; verify per environment".
- **Tests:** integration, RLS and e2e `go test` timeouts 300s → 600s (container setup alone may take 5 minutes; still within CI's 20-minute job limit).

### Changed (2026-11-18 — platform-audit adoption, LLD rev 2.32)
- **Audit Log (AL-5) entries moved to `platform-audit` v0.1.0 outbox mode** (platform-audit `docs/guides/iam-adopters.md` §5.4). GM-2/GM-4/GM-5 used to POST their entry from a detached goroutine after the 200 response: best-effort, capped at 50 in flight (`auditWorkerCap`/`auditSem`, dropped on overflow), never retried, keyed `uuidv5(tenant, entry_type, time.Now())`, so any Audit Log outage lost entries for good. Now the service builds a `port.AuditRecord` (`internal/core/port/audit.go`) and attaches it to the context (`port.WithAuditRecord`); the repository's `postgres.Auditor` (`internal/adapter/outbound/postgres/audit.go`, over one `auditoutbox.Enqueuer`) enqueues it into the library-owned `pending_audit_entries` inside the same `withTenantTx` reconcile, after the diff is applied. The entry exists iff the write commits; one per committed PUT, including an empty diff, as before. `auditoutbox.Runner` delivers it later with retries; an Audit Log outage only grows the backlog and never fails or delays a write.
  - **Entries:** types `config.group_mapping.department_roles.changed` (GM-2), `.departments.changed` (GM-4), `.tenant_roles.changed` (GM-5); action `update`, `source_event_type` `GroupMappingChanged`; actor the `x-user-id` IdP subject (a write whose `x-user-id` is empty, nil or not a UUID is refused with 401 before the transaction — never attributed to the system actor, never committed unaudited); target `{type: tenant, id}`; metadata `group_names` (distinct desired names) and `mapping_count` (the number of distinct group names, as before adoption — not the number of mapping rows: a GM-4 group mapped to two departments counts once). Over `AUDIT_MAX_METADATA_BYTES` (8 KiB), `group_names` is cut to the longest prefix that fits and `group_names_truncated: true` is set; `mapping_count` keeps the untruncated number of names. Key `Enqueuer.NewKeyStrict(entry_type, tenant_id, reconcile_id)` with a reconcile UUID minted inside the transaction (a retried transaction rolled the earlier row back); `occurred_at` taken inside the transaction.
  - **Purge cascade audited, in one transaction:** `TenantMembershipsPurged` now runs as ONE transaction — new `postgres.TenantPurgeRepository` (`port.TenantMappingsPurger`) locks and deletes all three mapping tables, then enqueues `config.group_mapping.purged` (producer-restricted to `iam-group-mapping`): action `delete`, `source_event_type` `GroupMappingsPurged`, the IAM system actor (`…00a1`), target tenant, metadata `event_id` + `dept_role_deleted`/`tenant_role_deleted`/`dept_deleted`, key `NewKeyStrict("purged", event_id)`, `occurred_at` = the envelope time (processing time with a WARN when the envelope has none). A redelivery is a no-op while the entry is pending and an idempotent replay at Audit Log after delivery. Previously the cascade was three separate transactions. `port.TenantOffboardingService.HandleTenantOffboarded` now takes a `port.PurgeEvent{ID, OccurredAt}`.
  - **Schema:** `postgres.RunMigrations` runs `auditoutbox.ApplySchema` (tracked in `platform_audit_schema_migrations`) after `inbox.ApplySchema` and before the service's migrations. New `0002_audit_outbox`: ENABLE + FORCE RLS on `pending_audit_entries`, `tenant_isolation` (same `NULLIF` expression as the mapping tables), `REVOKE ALL FROM PUBLIC`, `group_mapping_app` `SELECT, INSERT`, and the new role `group_mapping_audit_drainer` (`NOLOGIN NOSUPERUSER NOBYPASSRLS`, an existing unsafe role is refused; login password provisioned out of band like `group_mapping_app`'s) with `USAGE` on `public`, `SELECT, INSERT, UPDATE, DELETE` and the `audit_drainer_all` policy. Local dev: `deploy/local/postgres-init/02-audit-drainer-role.sql`; docker-compose and `.env.example` set `AUDIT_DRAINER_DATABASE_URL`.
  - **Runtime (`cmd/group-mapping/main.go` `buildAudit`):** `auditoutbox.CheckEnqueueAccess` on the app pool (startup fails if the app role cannot `INSERT`); one Enqueuer; the Runner on a separate pgcommon pool `audit_drainer` (`MaxConns` 2) from `AUDIT_DRAINER_DATABASE_URL`, whose cross-tenant access `NewRunner` verifies. Unset URL: runner not started, WARN, entries queue (refused in production). The runner is started in the errgroup and stopped in parallel with the SQS consumer's `Stop` (`auditStopTimeout` 10s — adds nothing to the shutdown worst case). `Runner.Alive` is in `/healthz` (`503 {"status":"unhealthy","audit_runner":"stalled"}`), never `/readyz`. `audit.InitMetrics` is registered in `initMetrics` with the same identity.
  - **Config:** `cfg.Audit` comes from platform-audit's `config.FromLookup`: `AUDIT_LOG_BASE_URL` (empty = delivery disabled, entries queue), `AUDIT_LOG_TIMEOUT` (default 5s, 1s–25s), `AUDIT_SOURCE_SERVICE` (defaults to, and must equal, `iam-group-mapping`), `AUDIT_CALLER_DOMAIN` (`iam`), other `AUDIT_*` per platform-audit LLD §12. The service's own `AUDIT_LOG_BASE_URL`/`AUDIT_LOG_TIMEOUT` parsing is removed (the library reads the same names). New `AUDIT_DRAINER_DATABASE_URL`, required in production; the dev drainer password is refused there.
  - **Chart:** `serviceAccount.name` is now explicitly `iam-group-mapping` in `values.yaml` and `values-production.yaml` (was release-derived, and `group-mapping-jit-config` in production), because Audit Log admits only `cluster.local/ns/iam/sa/iam-group-mapping`; the IRSA trust subject default in `deploy/iam/policy.tf.example` follows (the IAM role name is unchanged). `env` gains `AUDIT_LOG_BASE_URL=http://iam-audit-log.iam.svc.cluster.local:8080` and `AUDIT_LOG_TIMEOUT=5s`; `envFromSecret`/`secretValues` gain `AUDIT_DRAINER_DATABASE_URL`; new `networkPolicy.egress.auditLog` (port 8080). New `templates/prometheusrule-platform-audit.yaml` renders the library's rules, vendored verbatim in `files/platform-audit.rules.yml` (`<service>` = `APP_NAME`, `<environment>` = `APP_ENV`, `<mode>` = `outbox_deliver`; runbooks are the library's); `validate-chart.sh` and `check-monitoring-drift.py` handle the second PrometheusRule.
  - **Observability:** the 17 `platform_audit_*` families (governance-approved, `canonical`) added to `deploy/monitoring/metrics-inventory.yaml` and `metrics-registry.yaml`; `docs/observability/metric-registry.md` regenerated; `docs/observability/runbooks.md` "Audit delivery (platform-audit)" replaces the `GroupMappingAuditWriteFailing` runbook.
  - **CI/Make:** new `make audit-typecheck` (`go tool audittypecheck`, warnings) in `validate-quality.yml`; `audittest.RequireKnownTypes` in the integration suite is the blocking check. `go.mod`: `platform-audit` v0.1.0 and tool `cmd/audittypecheck`.
  - **Tests:** `test/integration/audit_outbox_test.go` (enqueue-on-commit per action, rollback, RLS, oversized metadata, purge redelivery, runner delivery from the drainer role against `audittest.Server`); `test/rls/audit_outbox_rls_test.go` (cross-tenant insert denied, missing/empty GUC fails closed, no GUC leak across a pooled connection, the drainer reaches only the outbox, app and drainer roles unrelated); `test/integration/audit_roles_test.go` (`VerifyRuntime` outbox drift, membership refusals incl. the migration's, `VerifyDrainerRuntime`, the down migration keeping RLS); `test/integration/audit_fault_test.go` (an enqueue DB error rolls the write back, purge delete/lock errors, an `ApplySchema` error); unit tests for the Auditor, the service's records, the consumer's event passing and `/healthz` liveness. The test fixture provisions the drainer login.
  - **Removed:** `internal/adapter/outbound/auditlog`, `port.AuditLogClient`/`ErrAuditEntryRejected`, the handlers' `auditWorkerCap`/`auditSem` goroutine dispatch, `RecordAuditWriteFailure` and metric `iam_group_mapping_audit_write_failures_total` (Tier 3 collectors 13 → 12), alert `GroupMappingAuditWriteFailing` and its runbook.
  - **RLS and role hardening:** `port.AuditRecord.SystemActor` is explicit and set only by the purge; an empty or non-UUID `ActorUserID` is never attributed to the system actor (the library skips it and counts `platform_audit_invalid_entries_total{reason="actor"}`). `postgres.VerifyRuntime` also checks `pending_audit_entries` (RLS enabled + forced, `tenant_isolation` the only permissive policy, ownership) and refuses an app role that is a member of `group_mapping_audit_drainer` (`ErrUnsafeRuntimeRole` text updated). New `postgres.VerifyDrainerRuntime` (`ErrUnsafeDrainerRole`) runs in `buildAudit` right after the drainer pool opens, before `NewClient`/`NewRunner`: it refuses a drainer role that is SUPERUSER/BYPASSRLS, a member of `group_mapping_app` or of such a role, owns `pending_audit_entries`, or has a privilege on a mapping table or `processed_events`. `0002_audit_outbox` refuses a drainer that is or is a member of a `SUPERUSER`/`BYPASSRLS` role, and any membership between `group_mapping_audit_drainer` and `group_mapping_app` in either direction; its down migration drops policies and grants only and leaves RLS `ENABLE` + `FORCE` on. `strictProduction` requires `networkPolicy.egress.auditLog.to`.
  - **Shutdown budget:** the drainer pool's `DrainAndClose` is bounded at 2s (`auditDrainerCloseTimeout`), sequential after the runner stopped; `auditRunner.Stop` (≤10s) runs in parallel with the SQS drain. Worst case 5+20+35+12+2+10 = 84s, 6s under `terminationGracePeriodSeconds: 90`.
  - **Contracts:** `api/asyncapi.yaml` says "no event outbox" and lists the purge's in-transaction audit enqueue; `scripts/validate_events.sh` patterns exclude `auditoutbox`.
  - **Still zero events published:** `pending_audit_entries` is an audit outbox delivered to Audit Log over HTTP, not an event outbox; GM-EVT-1 is unchanged.
  - **Docs:** README, ARCHITECTURE (new "Audit Log entries" section, updated diagrams), `docs/runbooks.md`, `docs/observability/README.md`, `deploy/iam/README.md`, `.claude/*.md`, `api/asyncapi.yaml` descriptions, LLD rev 2.32.

### Known go-live dependency
- **Audit Log admission (blocks rollout):** `cluster.local/ns/iam/sa/iam-group-mapping` is in iam-audit-log's chart values as an AL-5 producer; verify it is deployed in every environment (`mesh.authorizationPolicy.internalCallerPrincipals`, `networkPolicy.internalCallers`) in every environment, and `group_mapping_audit_drainer`'s password must be provisioned (`docs/runbooks.md`). Until admission is applied and verified from a pod (`Client.Probe` → `ProbeAdmitted`), every delivery is answered 401/403 and `PlatformAuditNotAdmitted` fires; entries queue but never reach Audit Log. Parked rows need a named owner (the IAM platform team).

### Added
- **`.githooks/pre-push` + `make trivy` (2026-10-30):** local push gate mirrors the CI `trivy` job — builds the `linux/amd64` image and runs Trivy (CRITICAL/HIGH/UNKNOWN, fixed CVEs only, `.trivyignore` applied). Installed by `make setup` / `make install-hooks`; skippable with `SKIP_TRIVY=1 git push` or `--no-verify` when Docker is unavailable.
- **Claude Code automation suite (2026-10-30):**
  - `.claude/hooks/guard-invariants.sh` — PreToolUse block hook: rejects edits that CI would reject before they are written. Guards eight invariants specific to this service: `.env` edits, immutable migrations on `origin/main` (MIG-1), session-level `SET app.tenant_id` (RLS-6), `database/sql`/pgxpool direct wiring (platform-pgcommon rule), AWS SQS/SNS SDK outside `cmd/group-mapping/` (GM-EVT-1), `outbox.Enqueue` anywhere (zero-event service — see `api/asyncapi.yaml`), adapter imports in `internal/core/` (arch-lint), and `ResolveGroups` cache writes (GM-D3).
  - `.claude/hooks/gofmt.sh` — PostToolUse hook: runs `gofmt -w` on every touched `.go` file so `make fmt-check` never fails on Claude's edits.
  - `.claude/agents/metrics-contract-reviewer.md` — read-only Claude Code subagent for observability-contract review after any metric addition or rename (checks inventory, registry mirror, alert/SLO rules, Grafana dashboard, HPA, and `metrics_contract_test.go` scrape).
  - `.claude/skills/pre-pr/SKILL.md` — `/pre-pr` skill: runs all 10 local CI gates (`tidy → fmt-check → vet → lint → arch-lint → swag-check → metrics-check → schema-validate → vuln-check → build`) before pushing.
  - `.claude/settings.json`: PreToolUse → `guard-invariants.sh`, PostToolUse → `gofmt.sh` wired; `.env` added to `permissions.deny`.

### Changed
- **`make setup`, `make install-hooks` (2026-10-30):** now install both `.githooks/pre-commit` and `.githooks/pre-push` into `.git/hooks/` (previously only `pre-commit`).

### Changed
- **platform-events/v2 v2.1.0 → v2.2.1 (2026-10-22):** handler-initiated dead-letters are settled once — after a successful `SendToDLQ` (handler ctx) the consumer deletes the message whatever the handler returns; a nil return after a *failed* `SendToDLQ` now leaves the message visible for retry (`platform_messages_failed_total{reason="dead_letter_error"}`) instead of deleting it; a message forwarded to the DLQ whose `DeleteMessage` fails is retried 3× and, if still undeleted, its redelivery to the same replica is deleted (12 h memory) instead of being forwarded again. v2.2.1 is the same code released with the go1.26.10 toolchain. Reviewed `OffboardingConsumer.routeRejectsToDLQ` / `forward`: it forwards with the handler's ctx and returns the original error when the forward fails; when the original message is refused (`ErrDLQInvalidMessage`) the decoded-envelope fallback's successful send clears the failure mark, so the message is still deleted. `iam_group_mapping_dead_lettered_messages_total` is incremented only after a successful forward — no double count. No code change.
- **deploy: platform namespace names gateway / observability (2026-10-22):** Helm NetworkPolicy ingress selector `envoy-gateway-system` → `gateway` (Envoy Gateway data plane) and metrics-ingress selector `monitoring` → `observability` (Prometheus), matching the platform namespace list (AWS dev environment HLD). CI values renamed too (HTTPRoute parent namespace, gateway principal `cluster.local/ns/gateway/sa/envoy-default-gateway` — ServiceAccount name to be confirmed by the platform owner), `validate-chart.sh`'s gateway-rule check matches the `gateway` namespace exactly, and `prometheus-adapter-rule.yaml` → `observability`.
- **RFC 9457 business errorCodes (LLD rev 2.31, §5.5/§17):** every domain
  error code is registered once with `problem.MustType("iam-group-mapping", …)`
  (`internal/adapter/inbound/http/errors.go`, `domainTypes`) and rendered by
  `gincommon.AbortWithProblem` with a fixed status, an UPPER_SNAKE `errorCode`
  (the domain code uppercased) and the domain message as `detail`. The
  hand-written status→constructor switch (`respondError`/`domainProblem`) is
  gone. **Client-visible:** `errorCode` changes from the platform's generic code
  to the business code — `BAD_REQUEST`→`INVALID_REQUEST`/`INVALID_ROLE`,
  `FORBIDDEN`→`ROLE_ASSIGNMENT_FORBIDDEN` (ownership rule only),
  `CONFLICT`→`MAPPING_CONFLICT`, `BUSINESS_RULE_VIOLATION`→`DEPARTMENT_NOT_IN_CATALOG`,
  `SERVICE_UNAVAILABLE`→`CATALOG_SERVICE_UNAVAILABLE`/`DB_UNAVAILABLE`/`REQUEST_TIMEOUT`;
  `type` URIs move to `…/iam-group-mapping/{name}`; `detail` is a sentence, no
  longer the snake_case code. Statuses are unchanged.
- **Request binding through `gincommon.ShouldBindJSON`:** a malformed, empty or
  tag-invalid body is now `400 VALIDATION_FAILED` (with `validationErrors`)
  instead of `400 BAD_REQUEST`/detail `invalid_request`, and a body over the
  1 MiB cap is `413 PAYLOAD_TOO_LARGE` instead of `400`.
- **`ProblemResponse`** (Swagger) is now `type ProblemResponse = problem.Problem`
  instead of a hand-written struct; Swagger regenerated, `@Failure`
  annotations list the UPPER_SNAKE codes.
- **AL-5 client:** a permanent rejection's error now carries the Audit Log's
  `errorCode` and `detail`, decoded with `problem.FromResponse` (raw-body
  snippet only for a non-problem response).

### Fixed
- **Releases deploy with the Helm CI validates with (2026-10-23).** `release.yml` used `azure/setup-helm@v5.0.1` with no version (whatever Helm the action defaults to) and an unpinned action tag. It now pins `HELM_VERSION: v4.2.3` — the version `validate-chart.yml` uses — and the action by commit SHA, and `validate-chart.sh` again fails if the two `HELM_VERSION`s drift.
- **Org & Membership caller identity corrected (2026-10-23).** Every place that named the GM-I1 caller used a namespace, ServiceAccount and pod label that Org & Membership doesn't have (`iam-org-membership` / `org-membership` / `org-membership`). Org & Membership runs in the platform `iam` namespace as ServiceAccount `iam-org-membership`, with pod label `app.kubernetes.io/name: iam-org-membership` (its chart's defaults). Fixed in the CI values, the production-CI overrides and the `values.yaml` examples, and the three `REPLACE_ME_ORG_MEMBERSHIP_*` placeholders in `values-production.yaml` are now filled with those values (the other `REPLACE_ME` guards are unchanged). The mesh principal is `cluster.local/ns/iam/sa/iam-org-membership`.
- `api/asyncapi.yaml`: the envelope description named platform-events v2.1.0; it is v2.2.1.
- **Registry mirror: `platform_unclassified_errors_total` (2026-10-23).** platform-gincommon emits it (approved 2026-10-16, gincommon LLD OQ-25), but `deploy/monitoring/metrics-registry.yaml` didn't mirror it, so `make metrics-check` / `validate-chart.sh` failed. Added as `canonical` with label `transport` (now in the label vocabulary: `http`, `grpc`); the inventory's `registry_status` corrected from `proposed` to `canonical`; `docs/observability/metric-registry.md` regenerated.
- **`validate-chart.sh` runs clean again.** Its "Helm version pin" step compared `release.yml` against `.github/workflows/validate-chart.yml`, which #21 removed, so it could never pass; the step is removed. 
- **The Helm chart gate runs in CI again.** #21 (2026-08-05) removed `.github/workflows/validate-chart.yml` and its CI job, so nothing in CI linted or rendered the chart, checked its `fail()` guards, its monitoring drift or the metrics standard (the registry-mirror gap above went unnoticed). The workflow is restored as before (Helm v4.2.3; kubeconform and promtool pinned and checksum-verified) and called from `ci.yml` as **`Validate / Chart`**, which now also gates the image push and appears in the PR summary.
- **Helm: the route SecurityPolicy now merges with the Gateway-level policy**
  (`ingress.securityPolicy.mergeType`, default `StrategicMerge`, rendered into
  the SecurityPolicy spec only when non-empty). Without `mergeType`, Envoy
  Gateway applies only the most specific SecurityPolicy, so enabling this
  chart's HTTPRoute policy REPLACED the Gateway's on these routes — dropping
  its JWT validation and ext_authz (AuthZ Enrichment, which sets the trusted
  identity headers; IAM HLD §11.1). `mergeType` requires Envoy Gateway ≥ v1.8;
  set `""` only on an older gateway, and there leave the policy disabled.
  `values-production.yaml` enables the policy (with `jwt`): after the merge
  the route's `jwt` still wins for that feature and ext_authz is inherited
  from the Gateway policy (this chart sets no `extAuth`). The policy also
  renders whenever `ingress.gateway.jwt.providers` is set, so `mergeType`
  applies there too. `docs/runbooks.md` notes the v1.8 requirement.
- **Runtime CA bundle (DSA-6572-1):** distroless static-debian13 (pinned digest
  already the latest upstream) ships ca-certificates 20250419; 20250419+deb13u1
  removes the distrusted Comodo "AAA Certificate Services" and "emSign ECC Root
  CA - G3" roots. The runtime image now copies the bookworm builder's
  20250419~deb12u2 bundle (148 certs, both roots absent) over distroless's
  `/etc/ssl/certs/ca-certificates.crt`. New `.trivyignore` with
  `DSA-6572-1 exp:2026-11-21` (Trivy still reads distroless's dpkg metadata),
  and CI's Trivy steps now pass it explicitly; remove both once distroless
  ships deb13u1. Same fix as `iam-delegation` `ed2f405`.
- **Go 1.26.9 → 1.26.10 (GO-2026-6809, `crypto/x509`):** `go.mod` `go` directive
  and the digest-pinned builder image
  (`golang:1.26.10-bookworm@sha256:fe3da92a…dd51`) bumped; govulncheck flagged
  the stdlib vulnerability (fixed in go1.26.10) and failed CI's vulnerability
  check, and Trivy flagged the same CVE in the built binary. `make vuln-check`:
  0 reachable vulnerabilities. No module dependency changes.
- **AL-5 audit contract (CRITICAL — GM-AL-GAP-001):** `auditlog.Client.auditRequest`
  was missing the `action` and `source_event_type` JSON fields required by
  `iam-audit-log`'s `BuildDirectWriteEntry`. Every AL-5 call from this service
  previously returned 400 `ErrInvalidRequest`, silently losing all mapping audit
  entries for GM-2/GM-4/GM-5. Fixed: `Action: "update"` and
  `SourceEventType: "GroupMappingChanged"` are now populated in
  `WriteGroupMappingEntry`; `client_test.go` asserts both fields are present in
  the HTTP body.

### Added
- **`platform_unclassified_errors_total{transport}` metric:** New Tier 1 metric introduced by platform-gincommon v2.0.0, tracking unclassified errors by transport. Added to `deploy/monitoring/metrics-inventory.yaml` and regenerated `docs/observability/metric-registry.md`.
- **`ProblemResponse` swagger type:** `dto.go` declares `ProblemResponse` (now an alias of `problem.Problem`) so swaggo can resolve the RFC 9457 response shape for all `@Failure` annotations. Swagger artifacts regenerated.
- **CAT-I1 response contract test (GM-GAP-004):**
  `internal/adapter/outbound/catalogclient/client_contract_test.go`
  (`TestCATI1ResponseContract`) uses `reflect.TypeFor` to pin all six JSON tags
  on `internalDepartmentsResponse` (`departments`, `as_of`) and `departmentDTO`
  (`id`, `code`, `name`, `is_active`). A rename that diverges from the Catalog
  Service LLD §7.1 shape now fails at test time, not at runtime.
- **CAT-I1 latency metric (GM-GAP-005):** `iam_group_mapping_catalog_request_seconds{outcome}`
  (histogram, buckets 10ms–1s) records per-call latency for `fetchDepartments`.
  `port.MetricsRecorder` gained `RecordCatalogRequest(durationSecs float64, success bool)`;
  `observability.Metrics` implements it via `gincommon.NewHistogramVec`; a
  named-return defer in `fetchDepartments` records `outcome=success|error` on
  every code path. `metrics-inventory.yaml` updated. Contract test drives it.
- **`WithRetryBackoff` ready (GM-OM-GAP-001 / GM-AL-GAP-002):** platform-events/v2
  upgraded to v2.1.0, which adds `WithRetryBackoff(base, max)` for exponential
  back-off on SQS redelivery. The option is not yet wired (off-by-default and
  functionally equivalent for now), but upgrading keeps the service aligned with
  `iam-org-membership` and `iam-audit-log`.

### Changed
- **platform-gincommon/v2 v2.0.0 → v2.1.0:** additive minor release (RFC 9457
  extension members); no new dependencies, no API change consumed, and the new
  extension API is not adopted. `go.sum` updated.
- **RFC 9457 Problem Details adoption:** All HTTP error responses now use `Content-Type: application/problem+json` with the RFC 9457 shape (`type`, `title`, `status`, `detail`, `traceId`, `errorCode`, `tenantId`, `timestamp`). The legacy `gincommon.ErrorResponse` struct (`{"error","status","trace_id","request_id"}`) is removed. Error responses are now owned and serialized entirely by `platform-gincommon/v2`. Domain error codes are preserved in the `detail` field; 500 internal errors correctly hide their cause. `asyncapi_catalog.go` and the docs auth handler migrated to `gincommon.AbortWithProblem`.
- **platform-gincommon upgraded to v2.0.0:** Module path changed from `github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon` to `github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2`. Import paths updated across all 10 production and test files that imported `pkg/gincommon` or `pkg/logger`.
- **platform-pgcommon/v2 upgraded v2.0.1 → v2.0.2:** Patch update; no API changes required.
- **platform-events/v2 v2.0.0 → v2.1.0** (GM-OM-GAP-001 / GM-AL-GAP-002 /
  GM-GAP-003): adds `WithRetryBackoff`; `platform_dependency_request_seconds`
  is now emitted for SQS `change_message_visibility` calls too. `go.sum` updated.
- **platform-pgcommon/v2 v2.0.0 → v2.0.1** (GM-AL-GAP-003): patch release;
  no API changes. `go.sum` updated.
- **prometheus/client_golang v1.24.1 → v1.25.0** (patch): upstream bug-fix
  release; no API changes consumed by this service.
- **go.opentelemetry.io/otel/trace v1.46.0 → v1.47.0** (minor): co-upgraded
  `otel` and `otel/metric` to v1.47.0; no API changes consumed by this service.
- **golang.org/x/sync v0.23.0 → v0.24.0** and **golang.org/x/text v0.42.0 →
  v0.43.0** (patch): transitive security / correctness fixes; no API changes.

### Security
- **govulncheck (GO-2026-5932):** `golang.org/x/crypto/openpgp` is unmaintained
  and unsafe. This package is required by an indirect dependency but is never
  called by any production code path in this service — govulncheck reports
  0 code-level vulnerabilities. `Fixed in: N/A`; no action needed today.

### Added
- **Catalog consumer** (`DepartmentCatalogChanged`, `catalog-groupmap-q`):
  optional second SQS consumer (started only when `CATALOG_SQS_QUEUE_URL` is
  set) that invalidates `gm:departments` on every department create/rename/retire,
  so GM-4 validates against fresh Catalog Service data instead of a stale ≤600s
  entry (GM-OMA-12 fix). `CatalogOptions(visibilityTimeout, logger, metrics)`:
  `WithMaxReceiveCount(4)`, `WithDeadLetterHandler(catalogDeadLetterHandler)`,
  `WithVisibilityTimeout`, `GlueDecodeCodec`, `HandlerTimeout(10s)`,
  `DrainTimeout(12s)`. `NewCatalogConsumer` opens an OTel span per message.
  New env vars: `CATALOG_SQS_QUEUE_URL` (optional), `CATALOG_SQS_VISIBILITY_TIMEOUT`
  (defaults to `SQS_VISIBILITY_TIMEOUT`).
- **AL-5 audit integration**: GM-2, GM-4, and GM-5 PUT handlers fire a
  best-effort audit entry to the Audit Log service after the HTTP 200 is sent.
  `port.AuditLogClient.WriteGroupMappingEntry` (new port), implemented by
  `internal/adapter/outbound/auditlog.Client` (POST `/api/v1/internal/audit-entries`,
  UUIDv5 Idempotency-Key, mTLS, body drain, UnixNano key). Guards: cap-50
  goroutine semaphore (`auditWorkerCap`), UUID guard on `actorID`, synchronous
  `propHeaders` capture (W3C `traceparent` + `x-request-id`) before span.End().
  New env vars: `AUDIT_LOG_BASE_URL` (optional), `AUDIT_LOG_TIMEOUT` (default 5s).
- `cache.InvalidateDepartments` (new `port.Cache` method + `valkey.Cache` impl):
  deletes `gm:departments` key; called by `CatalogConsumer` on
  `DepartmentCatalogChanged`. Idempotent.
- `AllDeptRoles() []DeptRole` and `AllTenantRoles() []TenantRole` in domain:
  authoritative slices that `Valid()`'s switch and the exhaustive enum tests
  both key on — adding a new constant without updating the slice fails the test
  (GM-Q5 in-repo drift guard).
- Two new Tier 3 metrics: `iam_group_mapping_catalog_invalidations_total{result}`
  (pre-initialized at 0 for `success`/`error`) and
  `iam_group_mapping_audit_write_failures_total{entry_type}` (pre-initialized at
  0 for each of the three registered AL-5 entry types).
- Two new alerts (warning-only): `GroupMappingAuditWriteFailing` (sustained AL-5
  write failures for 5 min) and `GroupMappingCatalogInvalidationFailing` (>50%
  Valkey error rate for 15 min). Runbooks in `docs/observability/runbooks.md`.
- URL prefix validation (`https://` or `http://`) for `CATALOG_SERVICE_BASE_URL`,
  `CATALOG_SQS_QUEUE_URL`, and `AUDIT_LOG_BASE_URL` at startup.
- `make schema-validate` wired into `validate-chart.yml` CI with `packages: read`
  and `docker/login-action` — resolves GM-Q7: AsyncAPI schema drift now caught
  in CI, not just locally.
- Integration tests for `cache.InvalidateDepartments` (connection error,
  round-trip, idempotent on missing key).
- Config rejection tests for `CATALOG_SQS_VISIBILITY_TIMEOUT` (malformed,
  below 1s, above 12h) and URL prefix validations.
- Compliance tests (`internal/adapter/inbound/consumer/compliance_test.go`):
  `TestEventsRoutingCompliance`, `TestConsumedEventTypesRegistered`,
  `TestInboxDedupOnlyInOffboardingConsumer`, `TestGlueDecodeCodecOnBothConsumers`.

### Changed
- `terminationGracePeriodSeconds` raised **80 → 90** in the Helm chart, giving
  an 8s margin above the 82s worst-case shutdown sequence (5s preStop + 20s
  HTTP + 35s SQS drain + 12s catalog drain + 10s pool DrainAndClose).
- `GroupMappingDLQForwardFailing` alert scoped to `queue="tenant-lifecycle-groupmap-q"`
  only — the catalog consumer's `catalogDeadLetterHandler` intentionally returns
  an error (SQS-redrive backstop), which must not fire this alert.
- `AsyncAPI producer-lifecycle-status` for `TenantMembershipsPurged` corrected
  from `unknown` → `active` (COMPAT-024, cross-verified against
  `iam-org-membership/api/asyncapi.yaml`).
- `TestDeptRole_ExhaustiveSet` and `TestTenantRole_ExhaustiveSet` now iterate
  `AllDeptRoles()`/`AllTenantRoles()` instead of a hardcoded map count —
  genuinely exhaustive: adding a constant to the slice without updating the test
  map fails the count check.
- `CatalogSQSVisibilityTimeout` defaults to `SQS_VISIBILITY_TIMEOUT` but falls
  back to `defaultSQSVisibilityTimeout` (60s) if the offboarding timeout failed
  validation, avoiding a spurious second error for an unset variable.

### Added
- Queue backlog metrics from platform-events (`events.WithQueueDepthMetrics`,
  `SQS_QUEUE_DEPTH_INTERVAL`, default 60s; `0s` disables):
  `platform_queue_depth{queue}` and `platform_dlq_depth{queue}`. They are on
  a new "Queue backlog" dashboard panel and in the backlog runbooks.
  - They are registry-proposed, so they are not alerted on: the backlog
    alerts stay on CloudWatch until ratification.
  - IAM: the new `SampleTenantLifecycleDLQDepth` statement grants
    `sqs:GetQueueAttributes` on the DLQ.
- `internal/adapter/inbound/http` tests clear `APP_NAME` in `TestMain`, so a
  stale value in a developer's `.env` (which the Makefile exports) no longer
  breaks `make test-ci`.
- `make metrics-lint` (`.github/scripts/metricslint.sh`, run by
  `validate-quality.yml`) runs platform-gincommon's `metricslint`, as
  iam-org-membership does. `check` validates the production `/metrics`
  scrape, which `TestMetricsContract_ScrapeMatchesInventory` writes to
  `METRICS_SCRAPE_OUT`. `refs deploy docs` looks for legacy or unregistered
  metric names.
- `iam_group_mapping_request_timeouts_total{route}` (Tier 3): requests this
  service's handlers answered `503 request_timeout`, recorded in
  `respondDomainError` and pre-initialized at 0 for every `/api/*` and
  `/internal/*` route. `httpadapter.NewRouter` takes a
  `*observability.Metrics` after `tracer`.
- Alert `GroupMappingDLQForwardFailing` (warning) on
  `platform_messages_failed_total{reason="dead_letter_error"}`: a dead-letter
  handler or a platform-events DLQ forward that failed (usually the pod
  role's DLQ grants or a deleted DLQ). SQS redrive is the backstop.
- promtool tests for every `group_mapping_postgres` alert, the zero-errors
  padded query-error ratio, `GroupMappingDLQForwardFailing` and
  `GroupMappingRequestTimeouts`.
- **platform-events `WithDLQForwarding`** (`consumer.Options` with
  `Settings.DLQ`): a body that is not a valid envelope, and the 5th/last
  delivery of a message that kept failing (after `DeadLetterHandler`), are
  forwarded with their raw body and attributes to the RedrivePolicy DLQ and
  deleted only once the forward succeeds. Malformed bodies were previously
  deleted and lost; they are now read from the DLQ (the library logs only
  `body_bytes`/`body_sha256`). SQS's own redrive stays the backstop.
- `SQS_VISIBILITY_TIMEOUT` (default 60s, the queue's own; 1s..12h, extended
  while a message is processed), `SQS_HANDLER_TIMEOUT` (30s) and
  `SQS_DRAIN_TIMEOUT` (35s); `AWS_REGION` falls back to
  `AWS_DEFAULT_REGION`, then `us-east-1`.
- Alert group `group_mapping_postgres` (recording rules
  `iam_group_mapping:db_*`; `GroupMappingDBPoolSaturated`,
  `GroupMappingDBPoolAcquireErrors` (page), `GroupMappingDBQueryErrorRatioHigh`,
  `GroupMappingDBQueryLatencyHigh`, `GroupMappingDBRetriesExhausted`,
  `GroupMappingDBSlowQueriesSustained`, all `metric_status: proposed`, adapted
  from pgcommon's reference rules) and `GroupMappingConsumerHandlerErrors`
  (`platform_messages_failed_total{reason=~"handler_error|handler_panic"}`).
- Dashboards: `domain`/`service`/`environment` variables applied to every
  query, `platform_db_*` panels aggregated by `pool`, and a "Pool utilisation
  per replica" panel.
- `x-request-id` is forwarded to the Catalog Service with `traceparent`
  (`observability.WithRequestID`).
- golangci `depguard` rule `platform-libraries-current-major` bans the
  pre-`/v2` platform-events and platform-pgcommon import paths.
- Event pipeline hardening, matching iam-org-membership (platform-events v2.0.0):
  - **Permanent rejects go straight to the DLQ.** A schema violation, malformed envelope, `data.tenant_id` mismatch or stale purge is forwarded on its first delivery, instead of after four retries. It goes through platform-events' `DLQPublisher`, to the queue's own `RedrivePolicy` DLQ, resolved at startup. The forwarded message is the original SQS message (raw body, Glue framing included, and its attributes such as `traceparent`) with a `DLQReason` attribute; only when the original is unavailable or the DLQ refuses it as invalid is the decoded envelope sent instead, with `dataschema` cleared. If the forward fails, the reject falls back to SQS retry and redrive. New IAM grants: `sqs:GetQueueAttributes` on the queue, and `sqs:GetQueueUrl` + `sqs:SendMessage` on the DLQ, plus `kms:GenerateDataKey` for a CMK-encrypted DLQ.
  - **Consumed payloads are validated** against the embedded JSON Schema, which `make extract-schemas` (platform-schemagov 0.4) derives from `api/asyncapi.yaml`. `make schema-validate` gates extract drift. There are no Glue calls on the receive path, and a type with no schema passes through. A violation pages the new `GroupMappingConsumedSchemaViolation` alert.
  - **`iam_group_mapping_dead_lettered_messages_total{queue,event_type,reason}`** carries this service's reasons: `retries_exhausted`, `schema_violation`, `malformed_envelope`, `payload_mismatch` and `stale_purge`. platform-events counts the same forwards as `platform_dlq_messages_total{reason="explicit"}`. `GroupMappingPurgeMessageDeadLettered` reads the Tier 3 metric and excludes `schema_violation`.
  - **The consumer is now built by `OffboardingConsumer.Pipeline`**, which replaces `Instrument`. There is also a floci test proving a Glue-framed message never reaches the handler without `GlueDecodeCodec`.
- Metrics follow the Enterprise Platform Observability Standard
  (`docs/observability.md`):
  - Tier 1: `platform_http_*` (platform-gincommon v1.4.0),
    `platform_messages_{received,processed,failed}_total`,
    `platform_retry_total`, `platform_dlq_messages_total`,
    `platform_duplicate_messages_total` (platform-events v2.0.0) and
    `platform_db_*` (platform-pgcommon v2.0.0), all recorded by the
    libraries themselves.
  - Tier 3: every business metric is renamed `iam_group_mapping_*`.
  - Every series carries the required `domain`/`service`/`environment`
    const labels from one identity: `gincommon.Config{Domain, ServiceName,
    Environment}`, passed on to `events.InitMetrics` and
    `pgmetrics.InitWithIdentity` on `gincommon.MetricsRegisterer()`.
    `version` appears only on `platform_build_info`.
  - The contract is `deploy/monitoring/metrics-inventory.yaml`, checked
    against the registry mirror `deploy/monitoring/metrics-registry.yaml`
    by the new `make metrics-check` gate (`check-metrics-standard.py`, run
    by `validate-chart.sh`) and by `cmd/group-mapping/metrics_contract_test.go`.
  - The Grafana dashboard gains a Tier 1 platform messages panel, and
    `GroupMappingPurgeMessageDeadLettered` reads `platform_dlq_messages_total`.
- Deploy-gate cluster credentials via GitHub OIDC (`AWS_DEPLOY_ROLE_ARN`,
  `EKS_CLUSTER_NAME`, `AWS_REGION`, `aws eks update-kubeconfig`) or a
  self-contained `KUBECONFIG_B64`; `DEPLOY_RUNNER` selects a self-hosted
  runner for private endpoints / in-cluster Prometheus; the job fails fast
  when the API server is unreachable.
- README "GM-I1 caller contract" (endpoint, request/response JSON, errors,
  mesh/NetworkPolicy obligations); runbook first-release steps for the
  database + migration role, the committed filled overlay, Keycloak client
  mappers (audience, single-string `tenant_roles`), Gateway `allowedRoutes`,
  the forged-header go-live test, and accepted residual risks.
- `values-production.yaml`: separate placeholders for the Gateway resource's
  namespace and the Envoy proxy namespace, and a `metricsIngress`
  placeholder (a wrong scrape peer made the first install uninstall itself).
- `strictProduction` requires a tenant-admin API route owner:
  `ingress.enabled` with JWT providers (chart-rendered HTTPRoute + SecurityPolicy,
  every provider mapping all three identity headers) or
  `ingress.externallyManaged.owner`; also non-empty
  `serviceMonitor.additionalLabels` (or `allowNoSelectorLabels`), and
  `allowUnauthenticated: false`. `values-production.yaml` ships the chart-owned
  route with `REPLACE_ME` placeholders.
- CI always runs and reports one required check, `CI OK`; a `changes` job
  skips the expensive jobs on docs-only commits (runbooks excepted), so
  docs-only PRs no longer wait forever on required checks.
- Startup precondition check (`postgres.VerifyRuntime`): the service refuses
  to start if its role — or any role it is a member of — is SUPERUSER or
  BYPASSRLS, or if the mapping tables lack `group_key` (a database migrated
  by the pre-amendment `0001_init`; recreate dev volumes with
  `make compose-down`).
- `STALE_PURGE_OVERRIDE_EVENT_IDS`: operator override letting confirmed
  `TenantMembershipsPurged` events older than 8 days through the stale-purge
  guard (docs/runbooks.md).
- Domain-level `CheckDistinctKeys` in every `Replace*`: desired rows that fold
  to the same key are rejected in the service, not only in the HTTP DTOs.
- `deploy/helm/group-mapping/values-production.yaml`: production overlay with
  `REPLACE_ME_*` placeholders and `strictProduction` guards (fails on any
  leftover placeholder, empty egress peers, an inline migration DSN, or a
  missing image digest); `release.yml` deploys with it
  (`PRODUCTION_VALUES_FILE` override).
- `request_timeout` (HTTP 503) error code for statement timeouts and expired
  request deadlines.
- k6 load test (`test/load/`) with SLO-1 thresholds and a recorded baseline.
- Grafana dashboard (`deploy/monitoring/grafana-dashboard.json`, optional
  ConfigMap via `grafanaDashboard.enabled`); alerts for SQS delete errors
  and absent CloudWatch-exporter metrics; promtool unit tests for the
  burn-rate rules; runbook sections for deploy/rollback and backup/restore.
- Optional `kms:Decrypt` IAM statement for CMK-encrypted queues
  (`deploy/iam/policy-kms.json`).
- Write audit log: every GM-2/GM-4/GM-5 logs actor, tenant, mapping type,
  and inserted/updated/deleted counts (repositories return a
  `domain.ReconcileSummary`).
- `role_assignment_forbidden` (HTTP 403) error code.
- `VALKEY_TLS` and `VALKEY_USERNAME` (ElastiCache transit encryption and
  RBAC users); explicit Valkey dial/read/write timeouts.
- Page alerts `GroupMappingPurgeMessageMalformed` and
  `GroupMappingPurgeMessageDeadLettered` for lost `TenantMembershipsPurged`
  messages (the GDPR deletion path).
- `docs/runbooks.md` with a section per alert; every alert's `runbook_url`
  points at it.
- CI chart gate `validate-chart.yml` (`.github/scripts/validate-chart.sh`):
  Helm lint/render, kubeconform, promtool, monitoring drift, runbook-anchor
  and `fail()`-guard checks; required by `ci.yml` and `release.yml`.
- Helm pre-install/pre-upgrade migration Job (`templates/migration-job.yaml`,
  `migration.*` values) running the binary with the new `MIGRATE_ONLY=true`
  mode; app pods get `RUN_MIGRATIONS=false` and no longer carry
  `MIGRATION_DATABASE_URL`. Releases name a pre-provisioned migration Secret
  (`MIGRATION_EXISTING_SECRET` var or `migration.existingSecret`).
- `mapping_conflict` (HTTP 409) error code for concurrent writes to the same
  tenant (`23505 unique_violation`, the reconcile lock's own
  `55P03 lock_not_available`, retry-exhausted `40P01`/`40001`).
- `PG_LOCK_TIMEOUT` (default 3s), `RUN_MIGRATIONS`, `MIGRATE_ONLY` settings.
- `0001_init` uniqueness is case-insensitive: a `group_key text NOT NULL`
  column on all three mapping tables (computed in Go by `domain.GroupKey`)
  backs unique indexes `uq_*_group_key*` on
  `(tenant_id, group_key[, department_id])`, replacing the case-sensitive
  `UNIQUE` constraints and the separate `idx_*_tenant` indexes (folded into
  the single pre-deploy migration — the service has never been deployed).
- `INTERNAL_HTTP_PORT` (default 8081): GM-I1 on its own listener
  (`Router.InternalHandler()`); chart NetworkPolicy splits the two ports.
- `port.GroupResolver` / `postgres.GroupResolutionRepository`: GM-I1's three
  table lookups in one `withTenantTx` on one connection;
  `NewGroupMappingService` takes a `resolver` parameter.
- Metrics `group_mapping_cache_invalidation_failures_total` and
  `group_mapping_db_up`; alerts `GroupMappingNotReady` and
  `GroupMappingDatabaseDown`.
- Nightly `.github/workflows/scheduled-security.yml` (govulncheck + Trivy of
  the released and `main` images).
- Tests: `test/rls/repository_path_test.go` (real `withTenantTx` path, DELETE
  policy), `test/integration/readiness_fixes_test.go`,
  `cmd/group-mapping/readiness_test.go`, more `config_test.go` cases.
- `group_mapping_cache_requests_total{key,result}` counter.
- Optional Istio `AuthorizationPolicy`/`PeerAuthentication` (`mesh.*`),
  Envoy Gateway JWT providers (`ingress.gateway.jwt.providers`),
  `networkPolicy.internalCallers` allowlist, per-dependency egress peers,
  zone/hostname topology spread, `image.digest`.
- Consumer alerts: SQS receive errors and oldest-message age.
- Initial implementation: system of record for `group_dept_role_mappings`,
  `group_tenant_role_mappings`, and `group_dept_mappings`, with GM-1..GM-6
  tenant-admin configuration APIs (full-replacement reconcile) and the
  internal JIT group-resolution API (GM-I1), cache-aside via Valkey.
- Catalog Service integration for GM-4 department validation.
- Tenant-offboarding consumer with idempotent, retry-safe cascade delete.
- PostgreSQL Row-Level Security on all three mapping tables, fail-closed
  under a missing tenant GUC and safe under PgBouncer-style pooling.
- OpenTelemetry tracing/metrics, structured logging, `/healthz`/`/readyz`.
- Helm chart, IAM policy reference, Prometheus alerting/SLO rules.
- `engine.HandleMethodNotAllowed`, `maxBodySize` (1 MiB cap), and
  `requireJSONContentType` middleware.
- Interactive API docs: landing page, Swagger UI, AsyncAPI catalog/spec.
- `preStop` lifecycle hook in the Helm `deployment.yaml`.

### Changed
- Docs aligned with the queue-depth change: README, ARCHITECTURE (including
  the observability diagram and its `.mmd` source), the LLD (rev 2.26) and
  `.claude/*`. They cover the two gauges, the DLQ `GetQueueAttributes` grant,
  the floci and fault-injection integration tests, and a troubleshooting
  entry for a stale `APP_NAME` in a local `.env`.
- Coverage gate raised from 95% to 98%. Merged coverage is now 99.8%, up
  from 95.3%.
  - New unit tests cover the service, HTTP guards, consumer, observability,
    domain, Valkey and `stripMigrateParams` edge cases.
  - Docker fault-injection tests (`test/integration/db_fault_test.go`) cover
    the repository, `tenanttx`, `VerifyRuntime` and `RunMigrations` error
    branches. Each fault runs in a throwaway database: altered column types,
    revoked grants, triggers, and a held advisory lock.
- Docs aligned with the current code: `.claude/*`, README, ARCHITECTURE and
  the LLD (revision 2.23). The changes cover library versions, the
  `docs/observability/` layout, the identity labels, the nine Tier 3
  metrics, the consumer pipeline and inbox,
  and `pgcommon.Is*` error classification.
  - The `docs/architecture/mermaid/*.mmd` sources match ARCHITECTURE.md again.
  - The reconcile writes are now labelled GM-2/GM-4/GM-5 everywhere,
    including the alert descriptions and promtool tests. GM-6 is the
    tenant-role GET.
  - Chart: the dead `OTEL_SERVICE_NAME` value was removed (gincommon sets
    the trace `service.name` itself). Stale `PG_LOCK_TIMEOUT` and
    `PG_MAX_CONNS` comments were fixed: the reconcile lock is an advisory
    lock, and GM-I1 uses one transaction.
- Observability docs now follow platform-gincommon's `docs/observability/`
  layout. `docs/observability.md` is replaced by `docs/observability/README.md`.
  New files:
  - `metric-registry.md`, generated from the inventory, the registry mirror
    and the flat rules by `make metrics-inventory`.
    `.github/scripts/render-metric-registry.py --check`, run by
    `make metrics-check` and `validate-chart.sh`, fails when it is stale.
  - `migration.md`, which maps every removed pre-standard name to its
    replacement.
  - `runbooks.md`, which now holds the alert runbooks.

  Every alert's `runbook_url` (`alerts.runbookBaseURL`) now points at
  `docs/observability/runbooks.md`, and the anchor check follows it.
  `docs/runbooks.md` keeps only the operational procedures.
- `/readyz` (`dbReadiness`, pgcommon `Pool.Health`) leaves
  `iam_group_mapping_db_up` untouched only on the saturated-and-recently-alive
  shortcut (`Saturated && Healthy`, no ping). Every other result is a real
  ping, so a saturated pool whose server stopped answering sets it to 0 and
  `GroupMappingDatabaseDown` can fire.
- `observability.FallbackLogger` (unwired paths, `ReportFatal`) builds
  gincommon's `NewLogger` from `ENVIRONMENT` (default `production`),
  normalized like the main logger, instead of `logger.Default()`, which read
  `APP_ENV`/`ENVIRONMENT` raw. `DeadLetterHandler` logs through the
  context-aware logger (with `trace_id`); the consumer's reject,
  schema-violation and unknown-type lines carry `tenant_id`. The
  `group-mapping started` line reports `ginCfg.BuildVersion` (`BUILD_VERSION`,
  else the ldflags value), the same version as the metrics.
- `setupTelemetry` passes no OTLP endpoint override: gincommon reads
  `OTEL_EXPORTER_OTLP_ENDPOINT` itself (default `localhost:4317`). Its
  plaintext and sample-ratio defaults follow `APP_ENV`, so the chart sets
  `OTEL_EXPORTER_OTLP_INSECURE` and `OTEL_TRACES_SAMPLER_RATIO` explicitly.
- With `migration.enabled=false`, a `MIGRATION_DATABASE_URL` from
  `envFromSecret` is rendered required (no `optional: true`): a missing key
  stops the pod at container creation (`CreateContainerConfigError`) instead
  of crash-looping.
- `.github/scripts/health-baseline.sh` no longer falls back to the legacy
  `group_mapping_resolution_calls_total`.
- Libraries: platform-gincommon v1.5.0, platform-pgcommon/v2 v2.0.0 and
  platform-events/v2 v2.0.0, with no `replace` directives. gincommon v1.5.0
  changes only its central registry (four new proposed `iam_*` metrics), no
  API.
- `deploy/monitoring/metrics-registry.yaml`: the IAM Tier 2 mirror now
  matches gincommon v1.5.0's registry. All eight `iam_*` entries are
  `proposed` with the central labels, and the `violation_type` label was added.
  The mirror had listed four of them as `canonical` with extra labels.
- A missing or malformed queue RedrivePolicy (`ErrDLQNotConfigured` /
  `ErrDLQInvalidRedrivePolicy`) now fails startup ("build consumer
  pipeline"); a transient lookup failure is logged and resolved again on the
  first forward. `DeadLetterHandler` returns nil when forwarding is on, so
  the library forwards the last delivery.
- `MIGRATION_DATABASE_URL` is required whenever `MIGRATE_ONLY` or
  `RUN_MIGRATIONS` is true, with no fallback to `DATABASE_URL` (the migration
  runner's session advisory lock does not survive PgBouncer); the chart
  refuses to render `migration.enabled=false` without
  `migration.existingSecret` or `MIGRATION_DATABASE_URL` in `envFromSecret`.
- `PG_MIN_CONNS` defaults to 0 (PgBouncer manages the server pool); the chart
  no longer sets it.
- `/readyz`'s Postgres check is pgcommon's `Pool.Health`: a saturated pool
  whose server answered within 10s is ready without a ping; every other
  result is a real ping and sets `iam_group_mapping_db_up`.
- Tracing starts with `gincommon.InitTracingWithConfig`, with the same
  identity as metrics; the request timeout is gincommon's
  `Config.RequestTimeout` (15s) inside `ObservabilityMiddlewares`, so metrics,
  the access log and the span record the same 503.
- The logger gets `observability.NormalizeEnvironment(ENVIRONMENT)`:
  `development` now gets the dev console like `dev`/`local`.
- `ProtectedMiddlewares` gets the logger, so every 401/400 rejection is
  audit-logged.
- Helm: `OTEL_SERVICE_NAME` removed (ignored);
  `OTEL_TRACES_IGNORE_REMOTE_PARENT_SAMPLED="false"`, `LOG_LEVEL="info"` and
  `LOG_SAMPLING="false"` set explicitly.
- Metric rename with no compatibility period, because nothing had been
  deployed: `group_mapping_*` became `iam_group_mapping_*`, recording rules
  `group_mapping:*` became `iam_group_mapping:*`, and the HPA custom metric
  is `iam_group_mapping_requests_per_second`. The pre-standard names, the
  deprecated recording-rule aliases and the legacy prometheus-adapter rule
  were removed, not kept in parallel. The libraries' pre-standard families
  (`http_*`, `events_*`, `sqs_*`, `outbox_*`, `pgcommon_*`) are gone too.
- The ServiceMonitor sets `honorLabels: true`
  (`serviceMonitor.honorLabels`). Without it, the app's `service` label
  loses to prometheus-operator's target label.
- Events, dedup and (future) outbox go through platform-events only
  (platform-events v2.0.0): processed-message dedup is
  platform-events' inbox — `inbox.ApplySchema` owns `processed_events`
  (applied before `0001_init`, which now only grants on it),
  `OffboardingConsumer.WithDedup(inbox.Store)` wraps the handler, and
  `inbox.Store.Prune` runs the retention sweep; Glue decoding is
  `events.GlueDecodeCodec`. Removed the service's own
  `ProcessedEventsRepository`, `port.IdempotencyStore`, `dedup.go` and
  `GlueDecoder`; the duplicate metric is now
  `platform_duplicate_messages_total{queue,event_type}` (was
  `group_mapping_processed_events_duplicates_total`; Grafana panels
  updated). golangci `depguard` bans the AWS SQS/SNS/EventBridge SDKs.
- Every database connection, configuration and operation goes through
  platform-pgcommon (platform-pgcommon v2.0.0): repositories use
  `pgcommon.Tx`/`Rows`/`TxOptions`; errors are classified with pgcommon's
  `Is*` helpers (incl. new `IsQueryCanceled`, `IsLockNotAvailable`,
  `IsOperatorIntervention`, `IsSystemError`, `IsPoolClosed`); statement/lock
  timeouts are pgcommon's per-transaction `Config.StatementTimeout` /
  `LockTimeout` (the service's own `SetTxTimeouts`/`applyTxTimeouts` removed);
  DSNs come from `pgcommon.ConfigFromEnv` / `MigrationDSNFromEnv`
  (`postgres/dsn.go` removed); the migration preflight opens a pgcommon pool
  instead of a raw pgx connection. golangci `depguard` bans
  `github.com/jackc/*` in all production code.
- Logs, metrics and traces go through platform-gincommon only (requires
  platform-gincommon v1.4.0): business metrics are built with gincommon's
  constructors and served by `gincommon.MetricsHandler()`; tracers, span
  errors, trace IDs, outbound propagation and the pgcommon `db.query` hook
  are gincommon's (`NewTracer`, `RecordSpanError`, `SpanTraceID`,
  `InjectTraceContext`, `NewSpanTracer`); unwired/fatal-exit logging uses
  gincommon's `logger.Default()`. golangci `depguard` bans OpenTelemetry /
  Prometheus / `log/slog` / Zap / `log` in all production code
  (`internal/observability` included — it only forwards to gincommon).
  `SlogStyleLogger` moved from `port` to `observability`;
  `postgres/otel_tracer.go` removed.
- `group_mapping_writes_total{result}` distinguishes `rejected` (4xx) from
  `error` (5xx); the write SLO counts server-side errors only, with
  multi-window burn rates (1h/5m, 6h/30m) and a minimum-traffic floor.
- A case-only rename of a group now updates the stored spelling.
- Repository errors identify rows by index, never by group name; 503 and
  409 logs include the underlying cause (`domain.Error.Cause`).
- The Glue decoder rejects compressed payloads explicitly.
- Release: fixed `deploy-production` concurrency group, Helm pinned to the
  CI version with `--rollback-on-failure`, cosign verification of the digest
  before deploy, `K8S_NAMESPACE` required, first-install failures uninstall.
- Helm: istiod egress when the mesh is enabled, `GOMEMLIMIT`,
  `priorityClassName`, chart-managed migration Secret also deleted on hook
  failure; `GetQueueAttributes` dropped from the IAM policy (never called).
- Group names are stored NFC-normalized; `domain.GroupKey` (NFC + Unicode
  case folding, `golang.org/x/text/cases`) is the single case-folding
  authority for DTO duplicate checks, reconcile keys, uniqueness, and
  lookups (`group_key = ANY($2)`) — Postgres `lower()`, which depends on the
  database's `LC_CTYPE`, is no longer used. GM-I1 drops names longer than
  255 bytes.
- `404` and `405` now return the standard JSON error envelope.
- Every response carries `nosniff`, `X-Frame-Options: DENY`, a deny-all CSP
  (docs routes keep their own), and `Cache-Control: no-store`.
- Catalog refetch-on-rejection is limited to one per 30s; a canceled caller
  stops waiting on a shared fetch.
- Cache invalidation fence lengthened from 5s to 15s.
- `group_mapping_unknown_event_acknowledged_total{event_type}` is capped at
  20 distinct values plus `other`.
- Helm: `PG_MAX_CONNS` 20, `Chart.yaml` `kubeVersion: ">=1.30.0-0"`.
- `/readyz` gates on Postgres only; Valkey and the Catalog Service are
  reported `"degraded"` (still 200), soft checks cached 30s, all checks run
  concurrently within 2s.
- GM-I1 resolves via SQL-filtered lookups (normalized names; no DB call for
  an empty list) instead of loading each tenant's full configuration — all
  three in one transaction on one pooled connection (`port.GroupResolver`),
  not three concurrent transactions/connections per login.
- GM-I1 moved off `HTTP_PORT` onto `INTERNAL_HTTP_PORT`; `HTTP_PORT` no
  longer serves `/internal/*`, and `/healthz`, `/readyz` and docs are served
  on `HTTP_PORT` only.
- Reconcile inserts and updates go out as one statement each over
  `unnest()`ed arrays (was one statement per row) under the advisory lock.
- Post-commit cache invalidation runs on `context.WithoutCancel` with a 1s
  timeout per attempt and one retry.
- A client-canceled request counts as `result="canceled"` on
  `group_mapping_writes_total` / `group_mapping_resolution_calls_total` and
  answers `499 client_closed_request` (debug log), not a 500.
- `/readyz`: a saturated pool (every connection acquired) reports ready
  without pinging; the Catalog check reuses the refresh path (a successful
  fetch within 10 minutes answers without I/O) and treats any non-200,
  including 401/403, as unhealthy.
- Graceful shutdown stops the HTTP and internal servers concurrently with a
  20s timeout (> the 15s request timeout). The first `processed_events`
  sweep runs at startup after up to 1 minute of jitter, then hourly.
- `TenantMembershipsPurged` older than 8 days (the `processed_events`
  retention) is refused (error → DLQ) instead of replayed; a zero timestamp
  is accepted.
- `CheckOwnerMappingsUnchanged` compares `tenant_owner` group names exactly:
  a non-owner cannot change even the casing of an owner mapping.
- Catalog failures keep their cause (`domain.WithCause`).
- Migrations no longer inherit `PG_STATEMENT_TIMEOUT`:
  `MigrationDSNFromEnv` returns `MIGRATION_DATABASE_URL` verbatim (now
  required whenever migrations run, see below).
- Release: validate jobs get `secrets: inherit`; the health gate passes with
  a warning when there is no non-probe traffic; version/`latest` tags are
  applied only after deploy-gate (`promote` job) and existing version tags
  are never overwritten; `ci.yml` pushes the exact scanned digest; the smoke
  test asserts exit code and messages.
- Helm: HPA memory metric opt-in (default off); `GroupMappingReplicasMissing`
  threshold templated from `autoscaling.minReplicas`.
- `PG_STATEMENT_TIMEOUT` / `PG_LOCK_TIMEOUT` are applied per transaction
  (`set_config(..., true)`), so they hold with `DATABASE_URL` and behind
  PgBouncer.
- Catalog client: singleflight on fetches, 8 MiB response cap, one refetch
  when a cached department list rejects an ID.
- Helm: preferred anti-affinity, PDB `maxUnavailable: 1`, rollout
  `maxSurge 1 / maxUnavailable 0`, `OTEL_TRACES_SAMPLER_RATIO` default `0.1`,
  only `DATABASE_URL` required in `secret.yaml`, `resource-policy: keep` off
  by default, rate limiting moved to a `BackendTrafficPolicy`.
- Local dev AWS emulator is now floci (`floci/floci:2.1.0-compat`, host
  4568) plus the floci-ui console (http://localhost:4501), provisioned by
  `scripts/init-floci.sh`.
- `govulncheck` is a `go.mod` tool (`go tool govulncheck`); every workflow
  action is pinned to a commit SHA.
- `release.yml`: image pushed by digest, Trivy-scanned, then tagged; the
  temporary release values file carries only the image digest and Secret
  names; cosign verification matches the exact workflow ref.
- Bumped direct dependencies to latest: `jackc/pgx/v5` v5.10.0 → v5.11.0,
  `prometheus/client_model` v0.6.2 → v0.6.3, `go.opentelemetry.io/otel`(`/trace`)
  v1.45.0 → v1.46.0, `golang.org/x/sync` v0.22.0 → v0.23.0, and the
  `golangci-lint/v2` tool dependency v2.12.2 → v2.13.2. No behavior change;
  `go build`/`go vet`/`golangci-lint`/`govulncheck`/full test suite all clean.
- Retired the duplicate AsyncAPI spec copy — embedded once via `api/embed.go`.
- Expanded `api/asyncapi.yaml` with delivery/retry/replay semantics, a
  `consumed` tag, and an IAM-role security scheme.
- Routed observability through `platform-gincommon.ObservabilityMiddlewares`;
  switched tracing bootstrap to `platform-gincommon.InitTracing` and moved
  `OTEL_EXPORTER_OTLP_ENDPOINT` from HTTP/4318 to gRPC/4317.
- Migrated to `platform-pgcommon` v1.1.2 → v1.2.1 → v1.3.0: self-migration
  via `pkg/migrate.Runner` (embedded, in-process at startup, replacing the
  external `golang-migrate` CLI step), `pgcommon.ConfigFromEnv()` for
  connection config, `IsConnectionException`/`IsInsufficientResources`/
  `RunInTxWithRetryOpts` for SQLSTATE classification and write retries,
  `db_unavailable` (503) mapping for connectivity/resource failures.
- Migrated to `platform-gincommon` v1.2.1 → v1.3.0: logs, metrics, and
  traces now all pass through it end to end (`MetricsRegisterer`,
  `events.Init`/`pgmetrics.Init` sharing the same registerer, the shared
  Zap-backed logger replacing a hand-rolled `slog` logger).
- Migrated consume-side events, processed-message dedup, and SQS wiring to
  `platform-events` v1.4.0 conventions, matching sibling IAM services.
- Squashed the seven incremental migrations into a single `0001_init` —
  never deployed, so no partial history to preserve.
- Aligned GM-1..GM-6 DTOs, schema field names, `record_version`,
  `PG_BOUNCER_MODE`, `processed_events`' composite PK, and SQS consumer
  options with sibling-service precedent and the approved LLD.
- Synced `deploy/helm/group-mapping/templates/prometheusrule.yaml` with
  `deploy/monitoring/app-alerts.yml`.

### Fixed
- **CAT-GAP-008**: `CatalogClient` no longer sends `uuid.Nil` as `x-tenant-id`
  on CAT-I1 calls. A new `callerTenantIDToContext` middleware (alongside the
  existing `requestIDToContext`) copies the gateway-verified caller tenant ID
  from the gin `RequestContext` into the Go `context.Context`;
  `setInternalHeaders` reads it via `observability.CallerTenantIDFromContext`
  and falls back to `uuid.Nil` only when no request context is present (readyz
  Ping, unit tests). Removes the fragile dependency on `platform-gincommon`
  accepting `uuid.Nil` indefinitely. Same fix as DLG-CAT-GAP-002 in
  `iam-delegation`.
- Traces now carry the service's observability identity. `setupTelemetry`
  calls `gincommon.InitTracingWithConfig` with the metrics' service,
  version, domain and normalized environment, plus the service logger.
  Before, gincommon read the domain and environment from
  `OBSERVABILITY_DOMAIN`/`APP_ENV` and wrote tracing errors to stderr.
- Logs: `NewLogger` and `FallbackLogger` get the normalized `ENVIRONMENT`,
  so `ENVIRONMENT=development` now gives dev console logs. gincommon only
  treats `dev`/`local` as development.
- The chart, compose and `.env.example` set
  `OTEL_TRACES_IGNORE_REMOTE_PARENT_SAMPLED=false`, `LOG_LEVEL` and
  `LOG_SAMPLING=false` explicitly. `events.InitMetrics` pre-registers
  `TenantMembershipsPurged` (`events.WithEventTypes`).
- `GroupMappingRequestTimeouts` could never fire: it read only gincommon's
  `platform_http_request_timeouts_total`, which counts a timeout no handler
  answered, and this service's handlers always answer `503 request_timeout`
  themselves. It now fires on `iam_group_mapping_request_timeouts_total` or
  the gincommon counter.
- A saturated pool on an unresponsive database never set
  `iam_group_mapping_db_up` to 0 (see Changed), masking
  `GroupMappingDatabaseDown`.
- A malformed `PG_MAX_CONNS` or `PG_MIN_CONNS` now fails startup; pgcommon
  silently fell back to its default (for `PG_MIN_CONNS`, 2 idle connections
  per pod). `SQS_DRAIN_TIMEOUT` shorter than `SQS_HANDLER_TIMEOUT` fails
  startup. pgcommon config warnings are logged before `finalizePgConfig`, so a
  refused startup still reports every warning.
- `api/asyncapi.yaml`'s retry and DLQ text: the 5th delivery is forwarded by
  platform-events after `DeadLetterHandler` returns nil (it is no longer
  "observability-only"), and a forwarded reject is the original SQS message.
- Docs: `docs/observability/README.md` no longer counts forwarded permanent rejects
  in `platform_messages_processed_total` (platform-events counts them only as
  `platform_dlq_messages_total{reason="explicit"}`); the rollback runbook
  explains why a `helm upgrade` downgrade across a schema change fails in the
  migration hook while `helm rollback` does not; the LLD body (revision 2.25)
  matches the library wiring.
- A deadline that expired during a write-retry backoff was `409
  mapping_conflict`; `wrapConnErr` checks the deadline/`query_canceled`
  first, so it is `503 request_timeout`.
- `api/asyncapi.yaml`'s `TenantMembershipsPurgedPayload` described the envelope (it required `id`/`type`/`time`) instead of `data`. Extracted as-is, it would have rejected every real purge. It now matches the producer's schema exactly, and the envelope is documented as `PlatformEventsEnvelope`. The stale claims that this consumer "never parses `data`" and "validates no schema" are gone.
- Health gate: the Istio check matched `response_flags="RBAC"`, which Envoy
  never emits (a policy denial has `response_flags="-"`), so it could not
  fire; it now counts `istio 403 − app 4xx` (a lower bound on sidecar
  denials) plus flagged 503s. The 5xx check requires a minimum count, so one
  legitimate 503 in a quiet window no longer rolls production back.
- Rollback: `release-rollback.sh` treated any `helm status` error as "release
  gone" and rolled back to "the previous revision". It now retries transient
  errors (failing loudly with the manual command), only treats `release: not
  found` as gone, and rolls back to the exact pre-deploy revision recorded
  before the upgrade. It also runs on cancellation; deploy-gate has a 45m
  timeout.
- Release: a tag older than the version running in production is refused
  (`allow_downgrade` dispatch input overrides). Promote runs under its own
  concurrency group.
- `VerifyRuntime` requires `tenant_isolation` to be the only permissive
  policy applying to the runtime role, with the exact migrated USING/WITH
  CHECK expressions — an extra `USING (true)` policy or a loosened
  `tenant_isolation` fails startup. Restrictive policies remain allowed.
- `group_mapping_tenant_offboarding_cascade_total{result}` is pre-initialized,
  so the first cascade error on a pod is visible to `increase()`.
- Readiness compares against an acquire-count sample at least one window
  old, so an extra `/readyz` caller cannot shrink the kubelet's window.
- Migration preflight: 30s timeout; golang-migrate `x-*` DSN options are not
  sent to the server.
- Duplicate-key repair keeps the row whose stored spelling the request names;
  the GM-5 owner guard fails closed when rows folding to one key include an
  owner.
- Alerts: one pageable severity (`page`; `critical` retired);
  `GroupMappingNotReady` no longer pages alongside `GroupMappingDatabaseDown`
  or `GroupMappingDown`. Example Alertmanager routing + inhibit rules in
  `deploy/monitoring/alertmanager/routing.example.yaml`.
- Runbook: first-release checklist covers pooler auth, the SQS/DLQ/redrive
  setup, the Catalog Service's ingress, the API route owner and Prometheus
  selector labels; startup-refusal messages and grep match the code; a
  missing role password is a CrashLoopBackOff, not a readiness failure.
- `VerifyRuntime` resolved tables via `current_schema()`, so a schema named
  after the role could fail a correct database with advice to recreate it;
  tables now resolve via `to_regclass` (as the runtime's queries do), and the
  check also refuses a runtime role that owns a mapping table, RLS disabled or
  not forced, or a missing `tenant_isolation` policy. No error text suggests
  recreating a database.
- The migration's unsafe-role refusal happened after golang-migrate marked
  the version dirty, blocking every later run; `RunMigrations` now checks
  `group_mapping_app` (and its memberships) in Go first.
- `Reconcile` deletes extra current rows sharing a key (possible after a
  Unicode-table change) instead of shadowing them — the next PUT repairs the
  collision rather than returning 409 forever.
- `/readyz`'s progress baseline advances at most once per 10s, so extra
  callers cannot consume the kubelet probe's progress window.
- Offboarding's cache invalidation now has the write path's detached context,
  retry and failure metric.
- A statement timeout (certainly rolled back) is no longer audited as
  "outcome unknown".
- Removed the dead closed-pool branch (`wrapTxErr`); a closed pool surfaces
  as `puddle.ErrClosedPool` and was already `503 db_unavailable`.
- Release: `skip_health_gate` now skips even when `PROMETHEUS_URL` is set
  (it rolled production back); `ALLOW_SKIP_HEALTH_GATE` only permits running
  without Prometheus. The Istio check counts only Envoy-originated 403
  (`response_flags="RBAC"`) and flagged 503s, not the app's own 403s. Any
  post-deploy failure now rolls back via an idempotent final step. CI runs on
  `docs/runbooks.md`-only changes.
- `/readyz`'s saturated-pool shortcut now requires progress (new connection
  acquires since the last probe) and never sets `group_mapping_db_up`, so a
  hung database or leaked connections fail readiness and page.
- A write that fails with a cancellation or timeout (possibly after COMMIT)
  still fences the mappings cache and logs an `outcome_unknown` audit record.
- Stale-purge guard runs after the dedup probe, so a late duplicate of an
  applied purge is acked instead of dead-lettered.
- The reconcile rewrites a retained row whose stored `group_key` no longer
  matches `domain.GroupKey` (e.g. after a Unicode-table change).
- Catalog readiness stops vouching for the Catalog Service as soon as any
  department fetch fails, instead of up to 10 minutes later.
- Canceled requests (499) are logged at INFO rather than DEBUG.
- The release could not render the chart (no production values), so it
  could not deploy at all.
- Statement timeouts and expired request deadlines returned 500 and logged
  group names at error level.
- The write-error SLO paged on 403/409 client outcomes at low write volume.
- Unclassified 500s were never logged or recorded on the trace; the cause
  is now logged (with `trace_id`) and set on the span.
- Every `55P03 lock_not_available` became `409 mapping_conflict`, including
  reads stuck behind a migration's DDL lock; only the reconcile lock's
  timeout is a 409 now, other lock timeouts are `503 db_unavailable`.
- The `preStop` hook ran `sleep`, which the distroless image lacks, so the
  endpoint-propagation delay never happened; it now uses the native
  `lifecycle.preStop.sleep` action.
- Docs: `OTEL_SERVICE_NAME` (overridden by `APP_NAME`) removed from
  `.env.example`/compose; `InitTracing`, docs routes, and `APP_ENV` vs
  `ENVIRONMENT` corrected; four processing attempts (not five) before the
  DLQ; roles are `tenant_admin`/`tenant_owner` (not `owner`).
- A PUT with a missing, misspelled, or `null` `mappings` key deleted every
  mapping; `mappings` is now required (explicit `[]` still clears) and capped
  at 500 entries. GM-I1 `groups` is required and capped at 1000.
- Case-variant group names (`Admins`/`admins`) could be stored twice, giving
  one group two roles and leaving a row no later PUT could delete. Duplicate
  checks are case-insensitive and names are trimmed on write.
- Concurrent PUTs for the same tenant could merge desired states or fail
  with a 500: `SELECT ... FOR UPDATE` locked nothing on an empty tenant.
  Reconciles now take a transaction-scoped advisory lock per tenant+table.
- A Catalog or Valkey outage made every pod unready, taking GM-I1 (login)
  down with it.
- Stale admin reads for up to 120s after a write: invalidation now writes a
  short fence and cache population uses `SET NX`.
- False `422 department_not_in_catalog` for departments created within the
  cache's 600s TTL.
- SLO rules, the release 5xx gate, and the HPA adapter rule queried metrics
  that don't exist, so they never fired or always passed; they now use
  gincommon's `http_requests_total` / `http_request_duration_seconds`.
- The cache-hit-ratio alert fired on idle pods.
- Malformed `CONSUMER_CONCURRENCY` / timeout values silently fell back to
  defaults; they now fail startup.
- **Glue-encoded `TenantMembershipsPurged` could not be decoded** (LLD rev
  2.19). The consumer had no `events.WithConsumerCodec`, and iam-org-membership
  publishes this event through its Glue codec whenever its registry is
  configured; platform-events decodes `data` before `Handle` whenever
  `dataschema` is set, so every such message would have failed decode and
  ended in the DLQ with the tenant's mappings never purged. New registry-free
  `consumer.GlueDecoder`; `api/asyncapi.yaml`'s "plain JSON, no Glue header"
  claims corrected (trait renamed `platformEventsEnvelope`).
- **The dead-letter handler never fired.** `WithMaxReceiveCount(5)` made
  platform-events call it only on a 6th delivery, which SQS never makes (it
  redrives after the 5th). Now `WithMaxReceiveCount(4)`: `Handle` sees
  deliveries 1–4, `DeadLetterHandler` logs the 5th, then SQS moves the
  message. The consumer's options and dead-letter handler moved from
  `cmd/group-mapping/main.go` to `internal/adapter/inbound/consumer/options.go`
  (`Options`, `DeadLetterHandler`). Both fixes are proven against floci SQS
  by `test/integration/consumer_floci_test.go`, which fails without either.
- Bumped `google.golang.org/grpc` v1.83.1 → v1.83.2, fixing CVE-2026-84445
  (gRPC-Go xDS server DoS via a missing nil check) flagged by CI's Trivy
  scan; this service runs no gRPC server of its own, only an OTLP/gRPC
  trace-export client, but the fix applies regardless.
- Fixed a startup-ordering bug: migrations must run before
  `pgcommon.NewPool` opens the app pool, since the migration itself creates
  the `group_mapping_app` role the pool authenticates as.
- Fixed `ApplyStatementTimeout` appending a malformed `&options=...` suffix
  to a DSN with no existing query string.
- Fixed SQLSTATE classification to use the structured `*pgconn.PgError.Code`
  instead of substring-matching error text, excluding `query_canceled`.
- Fixed `ObservabilityMiddlewares`'s `ServiceName` resolution disagreeing
  between `router.go` and `telemetry.go` when `APP_NAME` was customized.
- Replaced `os.Setenv`-based environment mutation in `setupTelemetry` with
  a direct `gincommon.InitTracing` call.
- Fixed `ProcessedEventsRepository.CleanupExpired`/`Prune` flooring
  retention to whole-day granularity instead of the exact duration.
- Fixed a stale `TenantOffboarded` → `TenantMembershipsPurged` rename that
  hadn't fully propagated across code comments, docs, and configs.
- Fixed `catalogclient` sending wrong-case identity headers to the Catalog
  Service, breaking every department-validation call.
- Fixed the `/asyncapi` catalog page missing "Published"/"Consumed
  Messages" section headers.
- Fixed inaccuracies in the `TenantMembershipsPurged` payload schema.
- Fixed GM-2/GM-5 silently dropping a `role_code` change on an existing
  group name (reconcile only keyed on group name).
- Fixed a cross-tenant authorization gap in GM-1..GM-6 — a `tenant_admin`
  could act on another tenant's mappings via the path parameter — with a
  `requireOwnTenant` middleware.
- Added missing tracing/timeout instrumentation (`pgcommon.Config.Tracer`,
  `gincommon.TimeoutMiddleware`, W3C traceparent injection in
  `catalogclient`).
- Removed the dead `SQS_DLQ_URL` config value and `LOG_LEVEL` env var.
- Simplified `newMetrics`'s collector registration to a loop over a slice.
- Boolean env vars (`MIGRATE_ONLY`, `RUN_MIGRATIONS`, `VALKEY_TLS`,
  `DOCS_ENABLED`, `PG_BOUNCER_MODE`) treated anything but `"true"` as false
  (`MIGRATE_ONLY=1` started a full server in the migration Job); they are
  parsed with `strconv.ParseBool` and an invalid value fails startup.
- `PG_LOCK_TIMEOUT` of 0 or ≥ `PG_STATEMENT_TIMEOUT` turned every contended
  PUT into a timeout; startup now rejects it. Equal `HTTP_PORT` /
  `INTERNAL_HTTP_PORT` / `METRICS_PORT` are rejected too.
- GM-I1 held three pooled connections per login and could exhaust the pool
  at a handful of concurrent logins; it now holds one.
- `/readyz` pinged through a saturated pool and timed out on every pod at
  once under login load, turning a spike into a full outage.
- Case folding via Postgres `lower()` folded only ASCII on a C/POSIX-ctype
  database; `domain.GroupKey` now folds in Go.
- A deadlock or
  serialization failure that exhausted the write retries was a 500; it is
  now `409 mapping_conflict`.
- A migration inherited the 5s request-path `PG_STATEMENT_TIMEOUT` and could
  fail mid-way on a populated table, leaving the schema dirty.
- A write whose client disconnected after commit skipped cache
  invalidation, leaving stale admin reads for the 120s TTL; failures now
  increment `group_mapping_cache_invalidation_failures_total`.
- Pods that never lived a full hour never swept `processed_events`.
- HTTP shutdown's timeout was shorter than the 15s request timeout, so a
  slow in-flight request could reach Postgres after the pool was closed.


### Security
- Runtime base image moved to `gcr.io/distroless/static-debian13:nonroot`
  (digest-pinned). Even the newest `static-debian12` image ships tzdata
  2026b, which failed the CI Trivy gate on the fixed advisory DLA-4792-1;
  the built image now scans clean (debian 13.7, 0 findings). The binary is
  static (`CGO_ENABLED=0`), so nothing else changes; this matches
  platform-events.
- Bump `github.com/moby/go-archive` 0.2.0 → 0.3.0 (tar path traversal;
  indirect, test-only via testcontainers-go — not in the service binary).
- The queue policy's blanket `SendMessage` Deny also blocked the break-glass
  roles, so the documented DLQ redrive (`start-message-move-task`) would have
  failed; the Deny now exempts `aws:PrincipalArn` in the break-glass list.
  `policy.tf.example` now carries the queue, DLQ (14-day retention),
  `maxReceiveCount=5` redrive, `RedriveAllowPolicy` and the raw-delivery SNS
  subscription as code (deliberately no MessageBody filter: the Glue-encoded
  body is not plain JSON).
- JWT providers must set `audiences` (a token minted for another client of
  the realm is rejected).
- Tenant-admin writes are capped per process (`WRITE_CONCURRENCY`, default
  4); waiters hold no DB connection, so one tenant admin can no longer
  exhaust the pool and starve GM-I1 logins for every tenant.
- Gateway rate limit is per tenant (`x-tenant-id` distinct) instead of one
  shared bucket, and required under `strictProduction`
  (`acknowledgeDisabled` to opt out).
- Production requires Valkey auth + TLS (`VALKEY_ALLOW_NO_AUTH` to opt out).
  The chart's base values (plaintext in-cluster Valkey, `ENVIRONMENT=production`)
  opt out explicitly so a default install doesn't crash-loop;
  `values-production.yaml` sets `"false"` and `strictProduction` rejects `"true"`.
- Releases: the signing identity is pinned to
  `release.yml@refs/tags/<RELEASE_TAG>`, runs not started from the tag are
  refused, and the tagged commit must be on `main`. Only `push` events write
  the shared registry build cache.
- `deploy/iam/queue-policy.json` + `aws_sqs_queue_policy` in
  `policy.tf.example`: only Core's SNS topic may `SendMessage` to
  `tenant-lifecycle-groupmap-q` (explicit Deny for every other principal), and
  only this service's role (plus listed break-glass roles) may
  receive/delete/purge. Previously nothing restricted senders, so any
  principal in the account with `sqs:SendMessage` on `*` could forge a
  `TenantMembershipsPurged` and wipe any tenant's mappings. First-release
  checklist step added, with a verification command.
- A `tenant_admin` could map a group it belongs to onto `tenant_owner` and
  become owner at its next login, or strip an owner by omitting the mapping.
  Only a `tenant_owner` may now grant, change, or remove `tenant_owner`
  group mappings; a `tenant_admin` may manage `tenant_admin`/`tender_admin`
  only (`403 role_assignment_forbidden`, checked under the reconcile lock).
- An envelope with an empty `type` was treated as `TenantMembershipsPurged`
  and purged the tenant; it is now an error. A payload `tenant_id` that
  differs from the envelope's is rejected.
- The production dev-password guard also checks `PG_PASSWORD`.
- Gateway-trusted identity headers could be forged by any pod in the
  namespace: the NetworkPolicy no longer admits all same-namespace pods, and
  the chart refuses to render with an empty `internalCallers` list unless
  `allowNoInternalCallers` is set.
- Enabling ingress without a JWT provider now fails the render (unless
  `ingress.gateway.allowUnauthenticated`), so clients cannot supply their own
  `x-tenant-*` headers.
- Production startup refuses `DOCS_ENABLED=true` without `DOCS_AUTH_TOKEN`,
  and a `DATABASE_URL` using the checked-in dev app-role password. The docs
  token is compared in constant time.
- `http.Server.ReadTimeout` (10s) bounds slow-body clients.
- Removed unused CloudWatch Logs actions from the reference IAM policy.
- GM-I1 shared `HTTP_PORT` with the tenant-admin API, which trusts gateway
  identity headers, so any internal caller could also reach `/api/v1` and
  forge `x-tenant-roles`. GM-I1 now listens only on `INTERNAL_HTTP_PORT`;
  the NetworkPolicy grants each port separately, `strictProduction` requires
  a mesh `AuthorizationPolicy` + `PeerAuthentication` (or
  `mesh.acknowledgeNoMesh`), and ingress paths must start with `/api/`.
- Migration `0001_init` creates `group_mapping_app` `NOLOGIN` with no
  password (the login password is provisioned out of band; docker-compose
  via `deploy/local/postgres-init/01-app-role.sql`), refuses an existing
  role that is `SUPERUSER` or `BYPASSRLS`, and revokes `CREATE` on schema
  `public` from `PUBLIC`. The down migration no longer drops the role.
- `ENVIRONMENT` must be one of `dev`, `development`, `local`, `test`,
  `staging`, `production`: a typo such as `prod` silently disabled every
  production-only guard.
- `PG_BOUNCER_MODE=false` is rejected at startup (it would bind
  `app.tenant_id` session-wide on pooled connections).
- Release: app credentials must come from a pre-provisioned `existingSecret`
  under `strictProduction` (`vars.APP_EXISTING_SECRET`); the
  `RELEASE_DATABASE_URL` / `RELEASE_VALKEY_PASSWORD` /
  `RELEASE_MIGRATION_DATABASE_URL` paths are removed.
### Documentation
- Added `ARCHITECTURE.md`, `CONTRIBUTING.md`; rewrote `README.md`.
- Aligned the LLD, `ARCHITECTURE.md`, and `README.md` with the current code.

### Testing
- Statement coverage raised from ~56% to ~95.2% (gate ≥ 95%).
