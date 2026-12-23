# Group Mapping / JIT Config Service — Low-Level Design

## Tender Management SaaS Platform — IAM Subsystem

| Field | Value |
|---|---|
| Document Type | Low-Level Design (LLD) |
| Service | Group Mapping / JIT Config Service (`group-mapping-jit-config`) |
| Parent decision | ADR-0007 (Option B), extracted from `org_membership_lld_5.md` |
| Subsystem | Identity & Access Management |
| Wave | 2 of 3 (parallel with Wave 1; no cross-wave dependency) |
| Version | 2.33 |
| Date | 2026-08-13 (revision 2.4: 2026-08-21; revision 2.5: 2026-08-21; revision 2.6: 2026-08-21; revision 2.7: 2026-08-21; revision 2.8: 2026-08-25; revision 2.9: 2026-08-25; revision 2.10: 2026-08-26; revision 2.11: 2026-08-26; revision 2.12: 2026-08-26; revision 2.13: 2026-08-26; revision 2.14: 2026-08-26; revision 2.15: 2026-09-09; revision 2.16: 2026-09-09; revision 2.17: 2026-09-09; revision 2.18: 2026-09-09; revision 2.19: 2026-09-23; revision 2.20: 2026-09-29; revision 2.21: 2026-09-29; revision 2.22: 2026-09-29; revision 2.23: 2026-10-03; revision 2.24: 2026-10-03; revision 2.25: 2026-10-03; revision 2.26: 2026-10-03; revision 2.27: 2026-10-06; revision 2.28: 2026-10-06; revision 2.29: 2026-10-15; revision 2.30: 2026-10-16; revision 2.31: 2026-10-21; revision 2.32: 2026-11-18; revision 2.33: 2026-12-22) |
| Status | Approved for implementation |
| Audience | Core Org & Membership engineering (I-10 caller, §8), Catalog / Admin Config Service team (department-validity provider, §6), SRE |
| Owner database | RDS PostgreSQL `group_mapping` |

### Revision history

| Version | Date | Notes |
|---|---|---|
| 1.0 | 2026-08-13 | Initial extraction draft against `org_membership_lld_5.md`'s `group_dept_role_mappings`/`group_tenant_role_mappings`/`group_dept_mappings` sections and ADR-0007 (Document 1, `01-hld-delta-decomposition.md`). Approved for implementation. |
| 1.1 | 2026-08-13 | Structural parity pass against this decomposition's sibling `catalog-admin-config-service-lld.md` (Document 2): added a revision history, TOC, enriched header, and new Observability/Configuration/Deployment/Testing/GDPR/Open-Questions/Appendix sections, without renumbering the existing 16 sections. |
| 2.0 | 2026-08-13 | **Full renumbering to the canonical section structure used by `iam-lld-user-profile v1.md` and `org_membership_lld_5.md`** (1. Document Overview → 17. Appendix — Error Taxonomy), per explicit review request. Added the sections that structure requires and this document previously lacked: **§3.1–3.3** (Shared library dependencies, Dependency rules enforced in CI, Shared library integration scope — new content, grounded in the equivalent subsections of both reference LLDs) and **§4** Data Model, restructured around a scoped ER diagram plus **4.1–4.5** (Extensions and enums, Tables, Row-Level Security, Migrations, Triggers) — the last of which is new: the three tables' `updated_at`/`record_version` columns were declared in v1.x but never had an enforcing trigger written down. §6 Caching Design, §7 Event Architecture (now explicitly split into Inbound/Outbound/AsyncAPI/Glue Schema Registry subsections), §9 Concurrency-Consistency-Failure-Handling, and §10 Security are reorganized from the v1.x content (old §10–§13) into the canonical subsection layout; no factual claim changed, only placement. Decomposition-specific material that has no slot in the 17-section canonical template — the cutover mechanics, the running decision register, a glossary, and operational runbooks — is retained as supplementary **§18–§21**, following the same "extend past the template rather than drop content" approach `catalog-admin-config-service-lld.md` used for its own Appendices B/C. **Breaking change to cross-document references:** because every section number ≤17 moved, Document 1's (`01-hld-delta-decomposition.md`) references to "Document 3 §7" and "Document 3 §11" and Document 4's (`04-tender-acl-service-lld.md`) references to "Document 3 §5.1", "§9.3", "§12.1", "§12.4", "§14" no longer resolve to the sections they originally pointed at; these two documents were **not** updated as part of this pass (out of scope — see the chat response accompanying this revision) and should be corrected in a follow-up. Stable decision/invariant IDs (`GM-D1`–`GM-D7`, `GM-EVT-1`–`GM-EVT-5`, `GM-FAIL-1`–`GM-FAIL-4`) are unaffected by the renumbering and remain valid anchors for any reference that used them instead of a section number. |
| 2.1 | 2026-08-18 | **Security amendment (GM-D9): close a cross-tenant write/read gap in GM-1..GM-6 that the 2.0 authorization model left open.** §5.2 and §10.4 specified only a role check (`rc.Roles` must contain `tenant_admin`/`owner`) with no requirement that the authenticated caller's *own* tenant match the `:id` path parameter being acted on — meaning any tenant's `tenant_admin` could read or overwrite any *other* tenant's group mappings by supplying a different tenant UUID in the URL, since RLS (§4.3) faithfully scopes to whatever `app.tenant_id` GUC it is bound to and cannot itself detect that the bound value came from an untrusted path segment rather than the caller's verified identity. Found during a post-implementation production-readiness audit, not by design review. §5.2, §10.1, and §10.4 are amended below to require `rc.TenantID` (the gateway-verified `x-tenant-id`) to equal the `:id` path parameter, enforced by a new `requireOwnTenant` middleware layered after the existing role check; a mismatch returns `403 forbidden`, identical to the existing role-mismatch response, so a caller cannot distinguish "wrong role" from "wrong tenant" by response shape. Implemented and covered by tests (`TestGetDeptRoleMappings_RejectsCrossTenantAccess`, `TestPutDeptRoleMappings_RejectsCrossTenantWrite`, `TestGetDeptRoleMappings_RejectsMalformedTenantIdentity`) in the same change that added this revision. GM-I1 is explicitly out of scope for this amendment — see GM-D9's own text for why. |
| 2.2 | 2026-08-18 | **Observability amendment (GM-D10): adopt `gincommon.ObservabilityMiddlewares`, resolving a since-2.0 conformance gap §3.3.1 itself already claimed was closed.** §3.3.1 has said since 2.0 that this service's `platform-gincommon` usage is "identical to every sibling service," including `DefaultMiddlewares` and `InitTracingFromEnv` — but the actual implementation had, since its first cut, kept its own hand-rolled `otelgin` + request-id + panic-recovery + structured-logging + metrics middleware instead, specifically because adopting the bundle changes the emitted Prometheus metric names from `group_mapping_requests_total`/`group_mapping_request_duration_seconds` to gincommon's own `platform_http_requests_total`/`platform_http_request_duration_seconds`, which the deployed `PrometheusRule` alerts depended on verbatim. This amendment closes that gap: `router.go` now calls `gincommon.ObservabilityMiddlewares` directly (not the combined `DefaultMiddlewares`, since `ProtectedMiddlewares` must apply only to GM-1..GM-6, never GM-I1), and `cmd/group-mapping/telemetry.go`'s tracing bootstrap now calls `gincommon.InitTracingWithConfig` with this service's own explicit service/version/endpoint values rather than `InitTracingFromEnv`'s env-var-name convention, switching the OTLP transport from HTTP (port 4318) to gRPC (port 4317) to match gincommon's own exporter. Every `PrometheusRule`/`app-alerts.yml` alert expression is rewritten to gincommon's metric names and its `status_class`/`route` label scheme (§11.2 is updated accordingly). One precision loss: gincommon's `platform_http_requests_total` carries only `status_class` ("2xx"/"4xx"/"5xx"), never the raw status code, so the `GroupMappingCatalogServiceUnavailable` alert — previously keyed on the literal 503 — is now scoped to method+route (`PUT /api/v1/tenants/:id/group-mappings/departments`) plus `status_class="5xx"` instead, which in practice is almost always this exact dependency failure on this route but can no longer distinguish it from a hypothetical unrelated 5xx on the same route. A new alert, `GroupMappingRequestTimeouts`, is added for free from gincommon's `platform_http_request_timeouts_total` (fires when `TimeoutMiddleware`'s 15s deadline is hit). This service's business-level metrics (`group_mapping_writes_total`, `_resolution_calls_total`, `_tenant_offboarding_cascade_total`, `_cache_hit_ratio`) are untouched — gincommon has no OTel `Meter` API and never will replace them. |
| 2.3 | 2026-08-20 | **Event Architecture refresh (§7) plus one factual correction (§14.3), catching this document up to code and the sibling repos it cross-references.** §7.1's inbound table gained the `Triggered when` / `Payload (key fields)` / `Producer — mechanics detailed in` columns `iam-lld-user-profile.md` §7.1 uses for its own inbound table, instead of this document's previous two-column `Event` / `State change driven in this service` shape (that narrative sentence is retained just below the table, not dropped). §7.2 gained a companion — deliberately empty — "Published events" table with the same four-column shape as `iam-lld-user-profile.md` §7.4, for the same explicit-absence-over-silent-gap reason `api/asyncapi.yaml`'s unused `components/tags/published` entry exists (GM-EVT-1). §7.3 gained two paragraphs the code had already moved past this document: `api/embed.go` (single-embed, mirroring `iam-tender-acl`'s own pattern — the service had since retired its earlier hand-synced duplicate spec copy under `internal/adapter/inbound/http/`, and §3's package tree is corrected to match) and the `components.tags` `published`/`consumed` convention the `GET /asyncapi` catalog viewer now renders as separate "Published Messages"/"Consumed Messages" sections. **Correction:** §14.3 previously asserted this service's `receive` declaration "validated in CI against Core's corresponding `send` declaration" — false; no `.github/workflows/*.yml` step invokes `schema-gov` for it (GM-Q7, §16, already tracked as an open question but not reflected in §14.3's own claim until now). No invariant (`GM-EVT-1`–`GM-EVT-5`) changed. `ARCHITECTURE.md` (layer-model diagram gains an `api/` node; the "Schema dependency on the producer" section's stale `event_id`/`event_type`/`occurred_at` field names corrected to the real `id`/`type`/`tenant_id`/`time`; a new "Single source of truth, embedded once" subsection) and `README.md` (`/asyncapi` row) were updated in the same pass for consistency. |
| 2.4 | 2026-08-21 | **Structural- and completeness-parity pass against the current `iam-lld-user-profile.md`** (explicitly re-diffed section-by-section against that document's present state, not the "v1" snapshot §2.0's own revision note names — the reference has itself grown substantially since this document was first aligned to it). This revision closes five genuine content gaps found during that diff, none of which change any invariant (`GM-D#`/`GM-EVT#`/`GM-FAIL#`) or any as-built behavior — every addition below documents something the running service already does that this document previously omitted: (1) **§5.3** gained a `Cached` column on the endpoint catalogue (matching `iam-lld-user-profile.md`'s own catalogue shape) and a new **"Infrastructure and documentation routes"** table for `/healthz`, `/readyz`, `/metrics`, `/`, `/docs`, `/swagger/*any`, `/asyncapi`, `/asyncapi.yaml` — all eight are real, currently-served routes this document never listed anywhere. (2) **§8** gained a per-flow sequence-diagram catalogue (§8.5.1–8.5.5: the GM-1/GM-3/GM-6 cache-aside read, the GM-2/GM-5 full-replacement reconcile, GM-4's reconcile-plus-catalog-validation variant, GM-I1's resolution call in isolation, and the `TenantOffboarded` cascade-delete consumer) — mirroring `iam-lld-user-profile.md` §8.8's exhaustive per-endpoint diagram convention, which this document previously only partially followed (only §8.2's SAML/OIDC flow had a diagram; §8.1/§8.3/§8.4 were prose-only). (3) **§11** gained an explicit **Health** subsection (new §11.4, describing exactly what `/healthz`/`/readyz` check and their timeout/503 semantics) — the reference LLD's canonical Observability shape has always included a Health subsection; this document had the *behavior* referenced in passing (§9.3) but no dedicated subsection. Existing §11.4 Dashboards and §11.5 Alerts are renumbered to §11.5/§11.6 accordingly; the three existing cross-references to the old numbers (§16 GM-Q3, §21.C.1, §21.C.4) are updated in the same pass. (4) **§12** gained a proper `Var | Default | Notes` configuration table (matching the reference's own table shape) enumerating every environment variable this service actually reads — including `DOCS_ENABLED` and `DOCS_AUTH_TOKEN`, which gate the docs surface added to §5.3 above and which this section previously omitted entirely. (5) **§13** gained **§13.5 CI/CD** (the five-workflow pipeline: `ci.yml`, `validate-test.yml`, `validate-quality.yml`, `changelog-check.yml`, `release.yml`; the 95% coverage gate; the Dockerfile's digest-pinned distroless build) and **§13.6 DR and backup posture**, mirroring the reference's own Deployment-section bullet topics, neither of which this document covered before. Two smaller additions in the same pass, both explicit-absence-over-silent-gap statements matching this document's own established convention rather than new capability: **§2.2** is reformatted from a bullet list into a `Concern | Owner | Why not here` table (matching `iam-lld-user-profile.md` §2.2's exact shape; no content removed) and **§10.5 Rate limiting** is added to state plainly that none of this service's endpoints enforce one, unlike `POST /users/:id/signature`'s presign limiter in the reference service. **§3.3** gained a `mermaid flowchart LR` integration touch-point diagram and a `Symbol | Where | Use in Group Mapping Service` table under each of §3.3.1–3.3.3, matching the reference's own per-library table convention; §4.4 gained a migration-by-migration table (`0001_enums` through `0007_app_role`) naming the actual seven migration files, where this section previously only described the migration set in the abstract. §1.1 gained a short `Reference | What it specifies | Where this document refines it` table alongside its existing prose, mirroring §1.1's counterpart in the reference LLD. |
| 2.5 | 2026-08-21 | **§7.3 gained a direct link to `api/asyncapi.yaml`, matching `iam-lld-user-profile.md` §7.3's own "canonical spec is referenced here, not reproduced" convention.** Previously §7.3 described the spec's contents in prose without ever pointing a reader at the file itself. Added the same blockquote-link device the reference document uses — `📄 [api/asyncapi.yaml](../../api/asyncapi.yaml)`, with the path spelled out both relative to this file and from the repository root — plus a lead-in sentence stating the anti-duplication rationale explicitly (consult the file for the exact `TenantOffboarded` message shape, the `receiveTenantOffboarded` operation, and the `plainJsonEnvelope` trait, rather than trusting a paraphrase that could drift from it). No factual claim changed. |
| 2.6 | 2026-08-21 | **§3's directory tree re-verified against the actual repository (`find` over every tracked directory) and corrected — it had drifted in several places, some since this document's first draft.** Additions: `api/`, `docs/` (`docs/lld/`, `docs/swagger/`, `docs/architecture/{README.md,mermaid/}` — none previously shown anywhere in the tree), `scripts/` (`init-floci.sh`, `merge_coverage.py`, `patch-swagger-extensions.py` — entirely absent before), `deploy/monitoring/` and `deploy/iam/` (the tree previously showed only `deploy/helm/`, even though §11.5/§11.6 and §13.6 already reference the alert-rule and IAM-policy files those two directories hold), and the two `internal/adapter/inbound/http/` files backing the Swagger UI (`swagger_theme.go`, `swagger_initializer.go`) plus a named breakout of `internal/adapter/outbound/postgres/`'s five files (previously collapsed to "repository impls + tenanttx.go") and `internal/adapter/outbound/valkey/`'s two. **Correction:** `test/{postgres,rls,integration,e2e,fixtures}/` named two directories — `test/postgres/` and `test/fixtures/` — that do not exist in this repository; the actual layout is `test/{e2e,integration,rls,testutil}/`, where `testutil/` (not `fixtures/`) holds the shared testcontainers helpers, and RLS-specific Postgres fixtures live under `test/rls/` and `test/testutil/postgres.go`, not a separate `test/postgres/`. Also added the previously-unlisted top-level files (`go.sum`, `.go-arch-lint.yml`, `.env.example`, `.dockerignore`, `.docker-digests`, `README.md`, `CHANGELOG.md`, `CONTRIBUTING.md`) alongside the ones already shown. No package/adapter boundary, dependency rule, or invariant changed — this is a tree-accuracy correction only. |
| 2.7 | 2026-08-21 | **Comprehensive gap check against the running code, line-by-line — not a structural diff against another LLD this time.** Read in full: every migration (`0001`–`0007`), `internal/core/domain/{mappings,errors,dept_role,tenant_role}.go`, `internal/observability/metrics.go`, `internal/adapter/inbound/http/{router,dto}.go`, `internal/core/service/{group_mapping_service,offboarding_service}.go`, `internal/adapter/outbound/postgres/group_dept_role_repository.go`, `internal/adapter/outbound/catalogclient/client.go`, `internal/adapter/outbound/valkey/cache.go`, `internal/adapter/inbound/consumer/offboarding_consumer.go`, and `cmd/group-mapping/{main,config,telemetry}.go`. **Result: no material discrepancy found** — every SQL constraint/index/trigger name in §4, every domain error code in §17, every metric name in §11.2, every DTO field and route path in §5, the exact reconcile/retained-role-code-update logic in §8.5.2, the exact Catalog-Service response shape and fail-closed branching in §8.5.3, and the exact cascade-delete order and idempotency ordering in §8.5.5 all match the as-built code verbatim (unsurprising in retrospect: several migration files' own SQL comments cite this LLD's section numbers directly, e.g. "GDRM-1 (LLD §4.2.1)" in `0003_group_dept_role_mappings.up.sql`). Two small, genuinely-missing operational facts were added rather than left as silent gaps: **§7.1** gained a `Polling` bullet (`events.SQSConfig{MaxMessages:10, WaitSeconds:20}`, `CONSUMER_CONCURRENCY`, the unset `WithVisibilityTimeout`) that `main.go`'s actual consumer wiring specifies but no prior revision mentioned; **§13.7 Graceful shutdown** (new) documents the HTTP/metrics server timeout constants (`ReadHeaderTimeout:5s`, `WriteTimeout:30s`, `IdleTimeout:120s`) and the full shutdown sequence (`httpServer.Shutdown` → `metricsServer.Shutdown` → `eventsConsumer.Stop()`, then deferred `pgPool.DrainAndClose` → `valkeyClient.Close()` → `tel.Shutdown`) — none of which appeared anywhere in this document before this revision, despite `iam-lld-user-profile.md`'s own LLD carrying an equivalent write-up. No invariant, error code, or endpoint behavior changed. |
| 2.8 | 2026-08-25 | **Migration history squashed.** This service has never been deployed to any real environment, so the seven incremental migrations (`0001_enums` .. `0007_app_role`) were squashed into a single `0001_init` (up/down), with no environment left holding partial history to preserve. §3's tree and §4.4's migration table are updated to describe the one resulting migration; nothing else in §4 changed — the schema, RLS policies, indexes, triggers, and grants are byte-for-byte identical to what the seven migrations produced together. Once this service has a real deployed environment, migrations become additive only. |
| 2.9 | 2026-08-25 | **§3's tree re-verified file-by-file against the actual working tree.** Every path in the tree was checked against the real filesystem; only one drift found: `.docker-digests` was listed as a top-level checked-in file alongside `.env.example`/`.dockerignore`, but `.gitignore` actually excludes it (it's regenerated locally by `make pin-base-images`) — despite the Makefile's own comment describing it as "a checked-in provenance record." Corrected to state it is not tracked. No other path, comment, or dependency-rule statement in §3 needed a change. |
| 2.10 | 2026-08-26 | **Logging now goes through the same Zap-backed, gincommon-provided logger as every sibling service, closing a real conformance gap.** This service had built its own `slog.NewJSONHandler` logger and two bespoke slog-to-vendor-interface adapters (`gincommonLogger` for `platform-gincommon`, `slogEventsLogger` for `platform-events`) — functionally equivalent output, but not the shared Zap sink `iam-user-profile` and `iam-org-membership` both use via `platform-gincommon/pkg/logger.NewLogger`. Traces and gincommon-scraped HTTP metrics were already correctly routed through `platform-gincommon` (§11.2/§11.3 as previously written); only the logging path had diverged. Fixed by building the shared Logger once in `main.go` and threading it through every layer (HTTP middleware, the SQS consumer, the core services, `catalogclient`) — `internal/core/port.Logger` now matches `platform-gincommon`'s and `platform-events`' own Logger shape exactly, so the same value satisfies all three with zero adapter code, and a new `port.SlogStyleLogger` wrapper preserves every existing slog-style call site's syntax while adding OTel `trace_id` correlation those calls previously lacked. §11.3 and §12's `LOG_LEVEL` var (dead once the logger stopped taking a level — gincommon's Zap config is fixed per dev/production preset) are updated accordingly; `LOG_LEVEL` is removed from `values.yaml`'s excerpt and the variable table, matching its removal from `config.go`, `.env.example`, and `docker-compose.yml`. No invariant, metric name, or trace-span shape changed. |
| 2.11 | 2026-08-26 | **Database connection, configuration, and migration execution now pass through `platform-pgcommon` the same way `iam-user-profile` and `iam-org-membership` do, closing the last remaining sibling-conformance gap §3.3.2 had documented as deliberate.** Upgraded `platform-pgcommon` v1.1.2 → v1.2.1, which retyped `Config.Logger`/`migrate.Runner.Logger` against a public `pkg/domain.Logger` (previously an internal, externally-unimplementable interface). Three changes follow: (1) **Connection/configuration** — `cmd/group-mapping/main.go` now builds `pgcommon.Config` via `pgcommon.ConfigFromEnv()` (`DATABASE_URL`/`PG_*`) instead of hand-parsing `DATABASE_URL` into this service's own `config.go` (that field, and `PGBouncerMode`, are removed from `config` — pool sizing/DSN assembly is pgcommon's job now, matching both siblings; `PG_BOUNCER_MODE`'s safe-default-`true` override is applied in `main.go` instead). (2) **Operation/logging** — a new `LoggerAdapter` (`internal/adapter/outbound/postgres/logger_adapter.go`) wraps this service's `port.Logger` to satisfy `Config.Logger`, activating pgcommon's `SlowQueryTracer` (WARN-logs queries over `PG_SLOW_QUERY_THRESHOLD`) through the same Zap-backed sink as everything else — previously documented as impossible under v1.1.2. (3) **Migration execution** — this service now self-migrates: `internal/adapter/outbound/postgres/migrations/` (moved from repo-root `migrations/`) is embedded into the binary and applied in-process at startup via `platform-pgcommon/pkg/migrate.Runner` (`RunMigrations`, §4.4), replacing the external `golang-migrate` CLI step (the `docker-compose.yml` `migrate` service and the `Makefile`'s `migrate-up`/`migrate-down`/`migrate-create` targets are removed). `MIGRATION_DATABASE_URL` (§12) is the new env var for this, mirroring both siblings' identical name and fallback behavior. `test/testutil/postgres.go` now calls the same `RunMigrations` function production uses, instead of driving `golang-migrate/migrate/v4` directly — tests and production share one migration-application code path. §3.3.2's inaccurate claim that `IsUniqueViolation`/`IsCheckViolation`/`IsForeignKeyViolation` map to HTTP codes in §17 (never true — no code path called them, and §17 has no such code) is also corrected in this pass, found during the same gap-check. Verified end-to-end: the real binary, run against a fresh Postgres container, logs `migrations: applied up to version 1` and creates the full schema; a second run logs `migrations: no changes to apply`. No invariant, RLS behavior, or DB schema changed — only how the connection is configured and how the schema gets there. |
| 2.12 | 2026-08-26 | **Audited events/outbox/dedup against `iam-user-profile`/`iam-org-membership`; found and closed one real gap, confirmed the rest already conform.** `events.Init(serviceName, buildVersion)` was never called, so `platform-events`' own consume-side Prometheus collectors (`platform_messages_processed_total`/`platform_messages_failed_total`/`platform_dlq_messages_total`, `platform_message_processing_duration_seconds`, `platform_dependency_request_seconds_count{dependency="sqs",operation="receive_message",outcome="error"}`, `platform_dependency_request_seconds_count{dependency="sqs",operation="delete_message",outcome="error"}`, `platform_dependency_request_seconds_count{dependency="sqs",operation="change_message_visibility",outcome="error"}`, `platform_dependency_request_seconds{dependency="codec"}`, `platform_library_info`) stayed unregistered despite the consumer being fully wired — the identical class of gap `pgmetrics.Init` closed for `platform-pgcommon` in revision 2.11. Added the call in `main.go` alongside `pgmetrics.Init`; §3.3.3 and §11.2 updated. Confirmed already conforming, no change needed: this service's `port.IdempotencyStore` (`IsProcessed`/`MarkProcessed`, decoupled check-then-mark-last) already matches `iam-user-profile`'s canonical shape one-for-one (§3.3.3 now says so explicitly); the outbox pattern genuinely does not apply here (GM-EVT-1, unchanged) since this service publishes zero events; and `WithVisibilityTimeout`/`WithMaxReceiveCount`/`WithDeadLetterHandler` usage was re-checked against both siblings' actual consumer wiring — `iam-org-membership` sets neither of the latter two (relying solely on the queue's own redrive policy), so this service's extra dead-letter-handler observability (borrowed from `iam-tender-acl`, documented in the CHANGELOG) is a superset, not a gap, and was deliberately left in place rather than stripped to match. Also documented a previously-unwritten mechanism found during this audit: `events.NewSQSConsumer`'s dispatch loop binds the tenant GUC onto `ctx` from the envelope automatically, before `Handler` runs — the repository layer's own `withTenantTx` binding (§4.3) remains the sanctioned path and is unaffected, this is purely a documentation addition. Verified via a real binary run: `platform_library_info` appears on `/metrics` immediately after this change; the counters/histograms populate on first message, as `client_golang`'s `*Vec` metrics normally do. |
| 2.13 | 2026-08-26 | **Closed a `TenantOffboarded` → `TenantMembershipsPurged` rename that never fully propagated, found while auditing platform-events usage for revision 2.12.** This document, `api/asyncapi.yaml`, and the production code were already correct (the rename landed there in an earlier session), but a wide set of *surrounding* docs still named the old event: `README.md`, `ARCHITECTURE.md` (two sequence-diagram message/call-signature errors that predated even the rename — `event_id`/`occurred_at` instead of the real `id`/`type`/`tenant_id`/`time` envelope fields, and a `MarkProcessed` call shown with three extra arguments the method has never taken — plus its `.mmd` mirrors), `CONTRIBUTING.md`, doc comments in `cmd/group-mapping/{main.go,swagger_info.go}` (regenerated `docs/swagger/` from the corrected annotation), `internal/core/port/idempotency.go`, `internal/adapter/inbound/http/{asyncapi_catalog.go,handler_docs.go}` (including the live `/docs` landing-page HTML), `deploy/iam/README.md`, `deploy/monitoring/{app-alerts.yml,slo-rules.yml}`, `deploy/helm/group-mapping/{values.yaml,templates/prometheusrule.yaml}`, and every `.github/` issue/PR template plus `SECURITY.md`. Left untouched, correctly: this document's own revision-history rows 2.4/2.5 (historical record of what those revisions said at the time, per this document's established convention), `api/asyncapi.yaml`'s reference to Realm Provisioner's own, differently-scoped `TenantOffboarded` event (a real, distinct event this service does not consume), the `HandleTenantOffboarded`/`OffboardingService`/`OffboardingConsumer` Go symbol names (never part of the wire contract), and `asyncapi_catalog_internal_test.go`'s use of the string as arbitrary fixture data for testing the catalog renderer's generic table-building logic. No behavior changed — documentation accuracy only. |
| 2.14 | 2026-08-26 | **Fixed a genuine startup-ordering bug in the self-migration wiring revision 2.11 introduced, found only when the service was run against a truly fresh database instead of one seeded by earlier test runs.** `main.go` had opened the app-role `pgcommon.Pool` (`DATABASE_URL`, `group_mapping_app`) *before* calling `postgres.RunMigrations` — but the migration itself is what creates the `group_mapping_app` role (`CREATE ROLE ... IF NOT EXISTS`, §4.4/§4.5), and `pgcommon.NewPool` eagerly `Ping()`s the pool it opens before returning (confirmed by reading `platform-pgcommon@v1.2.1`'s `pool.go`). On a genuinely fresh database this failed every single time with `password authentication failed for user "group_mapping_app"` — since this service has never been deployed (revision 2.8), every real first deploy would have hit it. Revision 2.11's own end-to-end verification had used the same superuser role for both `DATABASE_URL` and `MIGRATION_DATABASE_URL`, which masked the ordering dependency entirely. **Fixed** by moving the `postgres.RunMigrations(baseCtx, postgres.MigrationDSNFromEnv(), logger)` call in `main.go` to run before `pgcommon.NewPool(baseCtx, pgCfg)`; §4.4 is corrected accordingly (it previously said the opposite — migrations "immediately after" the pool). **Verified** against a wiped Postgres volume: the real binary now logs `migrations: applied up to version 1` before `pgcommon.NewPool` ever runs, immediately followed by `group-mapping started`, `metrics server listening`, and `http server listening` — and the full check suite (`go build`, `gofmt`, `go vet` default + tagged, both `golangci-lint` passes, `make test` unit/integration/rls, `make test-e2e`) passes with no regressions from the reordering. No invariant, RLS behavior, DB schema, or shutdown sequence (§13.7, unaffected — this is a startup-only change) changed. |
| 2.15 | 2026-09-09 | **Structural-parity pass against the current `iam-lld-org-membership-service.md`** (that document's Wave-2 companion has itself grown three sections — Integration Details, Operational Considerations, Performance Considerations — since this document was first aligned to its predecessor `org_membership_lld_5.md` at revision 2.0). Rather than drop this document's own decomposition-specific §18–§21 (Migration Strategy, Decision Register, Appendix B Glossary, Appendix C Operational Runbooks) to make room, this revision follows the same "extend past the template rather than drop content" approach 2.0 itself used: the three missing sections are inserted at the position the reference document uses them (immediately after Appendix — Error Taxonomy, and again after Migration Strategy), and the four existing supplementary sections shift down to accommodate them. **New §18 Integration Details** consolidates this service's three real integration edges — Core (`iam-org-membership`) as GM-I1's sole caller, the Catalog Service as GM-4's sole outbound dependency, and Core as the sole producer of the one event this service consumes — into the reference document's `Direction | Mechanism | Description` table shape plus a closing cross-service dependency table (mirroring `iam-lld-org-membership-service.md` §18.10), assembled entirely from facts already stated elsewhere in this document (§6, §7.1, §8.1–8.5, §9.5) with no new claim introduced. **New §20 Operational Considerations** and **§21 Performance Considerations** likewise restate, in the reference document's dedicated sections, operational and performance material this document already carried scattered across §6, §7.1, §9.5, §11, and Appendix C — again no new behavior, only a new home for existing statements, with the appendix runbooks left in place and cross-referenced rather than duplicated. **Renumbering:** old §18 Migration Strategy → **§19**; old §19 Decision Register → **§22**; old §20 Appendix B Glossary → **§23**; old §21 Appendix C Operational Runbooks → **§24**. Every in-document cross-reference to a renumbered section (the header's Related Documents row, §4.3's GM-D8 reference, §4.4's migration-history note, §5.2's GM-D9 reference, §6.1's GM-D4 reference, §6.3's Appendix-C cross-reference, §14.3's migration-testing note, §16's decision-register cross-references, and §19's own internal step references) is updated to its new number in this same pass. Stable decision/invariant IDs (`GM-D1`–`GM-D10`, `GM-EVT-1`–`GM-EVT-5`, `GM-FAIL-1`–`GM-FAIL-4`, `GM-Q1`–`GM-Q7`) are unaffected by the renumbering, exactly as 2.0 preserved them the first time this document's sections moved. No invariant, RLS behavior, DB schema, endpoint contract, or as-built code behavior changed — this is a structural and cross-reference pass only. |
| 2.16 | 2026-09-09 | **Catches this document up to a `platform-pgcommon`/`platform-gincommon` v1.3.0 migration that had already landed in code but was never reflected here.** §3.1's version table corrected v1.2.1 → v1.3.0 for both libraries. Three real behavior changes documented for the first time: (1) **SQLSTATE classification + a new error code.** `tenanttx.go`'s `wrapConnErr` now remaps Postgres connectivity/resource failures (class 08/53 via pgcommon's new `IsConnectionException`/`IsInsufficientResources`, class 57/58 via a local check) and a closed pool to a new domain error code, **`db_unavailable` (503)** — added to §17's taxonomy — so no handler ever inspects a raw `*pgconn.PgError`; contended writes additionally retry via the new `pgcommon.RunInTxWithRetryOpts` (deadlock/serialization-failure SQLSTATEs, exponential backoff + jitter) before `wrapConnErr` ever sees them. (2) **Shared Prometheus registerer.** `events.InitWithRegisterer`/`pgmetrics.InitWithIdentity` replace the previous default-registry `Init` calls, registering onto the same `gincommon.MetricsRegisterer()` `ObservabilityMiddlewares` already initialized, so one `/metrics` scrape serves HTTP + business + events + pg collectors together — §11.2 is updated accordingly. Restated explicitly for the first time: every `group_mapping_*` instrument is a plain `prometheus.CounterVec`/`GaugeVec` collector on that shared registerer, never an OTel `Meter` instrument — gincommon has no OTel `Meter` API to begin with (already true per revision 2.2's own §9 note, just not spelled out at the metrics-registration level until now). (3) **Unknown-event handling gained its own module and two new metrics.** `internal/adapter/inbound/consumer/dedup.go` extracts `skipDuplicate` (the processed-events probe, now incrementing a new `group_mapping_processed_events_duplicates_total` counter on a hit) and `ackUnknown` (an SQS delivery with no wired type handler is now `MarkProcessed`d, not just logged — closing a gap where a redelivered unknown type could storm the consumer indefinitely — and increments a new `group_mapping_unknown_event_acknowledged_total{consumer,event_type}` counter) out of `offboarding_consumer.go`'s `Handle`, matching `iam-realm-provisioner`'s forward-compat pattern. §7.1, §8.5.5, §11.2, and §17 are updated to describe all three changes; `postgres.NewOTelTracer` (`otel_tracer.go`) — the `pgcommon.Config.Tracer` implementation §3.3.2 already described in the abstract — is named explicitly for the first time. No RLS behavior, endpoint contract, or invariant changed; this is a documentation catch-up for code that was already running. |
| 2.17 | 2026-09-09 | **Post-implementation production-readiness review: five real bugs found and fixed, none changing any invariant, endpoint contract, or DB schema.** (1) `internal/adapter/outbound/postgres/dsn.go`'s `ApplyStatementTimeout` unconditionally appended `&options=...` to a DSN, assuming one already had a `?`-prefixed query string — every DSN this service ships in `.env.example`/Helm values does, masking the bug, but a `MIGRATION_DATABASE_URL` supplied as a bare `postgres://user:pass@host:5432/db` (a normal way to hand a DSN via a secrets manager) would have produced a malformed DSN with no preceding `?`, breaking the in-process migration step this service's own startup depends on (§4.4) on a genuinely fresh deploy. Fixed to pick `?` vs `&` based on whether the DSN already carries a query string. (2) `isOperatorOrSystemErrorSQLState` (revision 2.16's SQLSTATE classification) substring-matched the *formatted* error text for `"SQLSTATE 57"`/`"SQLSTATE 58"` rather than inspecting the structured `*pgconn.PgError.Code` — conflating `query_canceled` (57014, what a `PG_STATEMENT_TIMEOUT` cancellation on an ordinary slow query actually produces) with a genuine outage, and theoretically misclassifying an unrelated `PgError` whose server-supplied `Message` happened to mention the same substring. Fixed to classify via `errors.As` + `.Code`, with `query_canceled` explicitly excluded. (3) `cmd/group-mapping/telemetry.go`'s composition-root call resolved `ObservabilityMiddlewares`' `ServiceName` from `APP_NAME`; `router.go`'s own call hardcoded the package constant directly — the two could silently disagree whenever `APP_NAME` was customized (e.g. a per-cell deployment), splitting metrics/traces/logs across two different `service` labels for the same process. Fixed by giving `router.go` its own `resolveServiceName()` resolving `APP_NAME` the same way. (4) `setupTelemetry` called `os.Setenv` on `APP_ENV`/`APP_NAME`/`OTEL_SERVICE_NAME`/`BUILD_VERSION` purely to feed `gincommon.InitTracingFromEnv`'s env-reading, even though every value was already known in Go at that point and every real deployment already sets them explicitly — replaced with a direct `gincommon.InitTracingWithConfig(service, version, endpoint)` call; §11.3 is updated to describe this. (5) `ProcessedEventsRepository.CleanupExpired`/`Prune` converted the caller's `retention time.Duration` to `int(retention.Hours()/24)` before building the `make_interval(days => $1)` cutoff, silently flooring any sub-day retention to a full day; `Prune` now takes `retention time.Duration` straight through to `make_interval(secs => $1)`. Each fix is covered by a new unit or integration test (`TestApplyStatementTimeout_BareDSNWithNoQueryString`, `TestWrapConnErr_QueryCanceledPassesThrough`, `TestWrapConnErr_ClassifiesByStructuredCodeNotMessageText`, `TestProcessedEventsRepository_CleanupExpired_HonorsSubDayPrecision`); the full unit/integration/RLS/e2e suite, both `golangci-lint` passes, and `go-arch-lint` all pass with no regressions. |
| 2.18 | 2026-09-09 | **Dependency and build hygiene pass, plus a CHANGELOG correction — no runtime behavior changed.** Bumped this service's direct dependencies to latest: `jackc/pgx/v5` v5.10.0 → v5.11.0, `prometheus/client_model` v0.6.2 → v0.6.3, `go.opentelemetry.io/otel`(`/trace`) v1.45.0 → v1.46.0, `golang.org/x/sync` v0.22.0 → v0.23.0, and the `golangci-lint/v2` tool dependency v2.12.2 → v2.13.2 — `jackc/pgerrcode` has no tagged releases and stays on its pseudo-version; the three private `platform-*` libraries were already at their latest published versions. `Dockerfile` hardened for parity with `iam-org-membership`'s: `COPY --link` on the source-tree copy (decouples that layer from the `go.mod`/`go.sum` download layer's cache), a default `ARG SOURCE_DATE_EPOCH=0`, `ARG`/`ENV BUILD_VERSION` added to the runtime stage (previously builder-stage only), and an `org.opencontainers.image.revision="${BUILD_VERSION}"` OCI label. **`CHANGELOG.md` correction:** removed a `## [1.0.0] - 2026-08-14` section that implied a real release had shipped — no `v1.0.0` (or any) Git tag has ever been pushed for this repository, so that section recorded a development checkpoint, not a published release, per this document's own repeated "never been deployed" statements (revision 2.8 and others); its entries were folded into `[Unreleased]` and the section's sprawling multi-paragraph entries condensed to one line each. `VERSIONING.md`'s references to the now-removed section were updated to match. |
| 2.19 | 2026-09-23 | **Consumer event-pipeline fixes, aligned with `iam-org-membership` rev 2.12 — two real gaps, no schema, table, route, or event-name change.** (1) **Glue-encoded `TenantMembershipsPurged` could not be decoded.** The consumer had no `events.WithConsumerCodec`, and Core publishes this event through its Glue codec whenever its registry is configured (`dataschema` set, `data` = base64 `[0x03][0x00][16-byte version UUID]` + JSON). platform-events decodes `data` *before* `Handle` even though this consumer reads only envelope fields, so every such message would have failed decode and ended in the DLQ with the tenant's mappings never purged. New `internal/adapter/inbound/consumer/glue_decoder.go` (`GlueDecoder`, decode-only, no Glue client/registry/permission — §7.4's "no Glue integration" still holds). The previous "plain UTF-8 JSON, no Glue header" statements in `api/asyncapi.yaml` (trait renamed `plainJsonEnvelope` → `platformEventsEnvelope`) were wrong about the producer and are corrected. (2) **The dead-letter handler never fired.** `WithMaxReceiveCount(5)` made platform-events call it only when `ApproximateReceiveCount > 5`, but SQS redrives after the 5th delivery and never makes a 6th. Now `WithMaxReceiveCount(4)`: `Handle` sees deliveries 1–4, `DeadLetterHandler` observes the 5th, then SQS moves the message. (3) The consumer's options and dead-letter handler moved from `cmd/group-mapping/main.go` into `internal/adapter/inbound/consumer/options.go` (`Options`, `DeadLetterHandler`) so tests exercise the exact options `main.go` uses. New `test/integration/consumer_floci_test.go` (floci SQS, production redrive policy) proves both fixes and fails without either. Consumed-payload schema validation was **not** added: this consumer never parses `data`, so validating it would check nothing it relies on; the envelope fields it does use are already validated in `Handle`. |
| 2.20 | 2026-09-29 | **Production-readiness pass — correctness, isolation, and operability fixes; no route, event, or table added.** (1) **Writes:** PUT bodies require `mappings` (`binding:"required,max=500,dive"`) — a missing/misspelled/`null` key previously reconciled to "delete everything"; GM-I1 `groups` required, max 1000; group names trimmed on write; duplicate checks case-insensitive. (2) **Schema:** `0001_init`'s uniqueness is now case-insensitive — unique `(tenant_id, lower(keycloak_group_name)[, department_id])` indexes replace the case-sensitive `UNIQUE` constraints, folded into the single migration since the service has never been deployed (§4.2, §4.4) — closing a gap where `Admins`/`admins` could both be stored and one row became undeletable. (3) **Concurrency (§9.1):** reconciles take a transaction-scoped advisory lock per tenant+table instead of `SELECT ... FOR UPDATE`, which locked nothing on an empty tenant; new `mapping_conflict` (409) for `23505`/`55P03` (§17). (4) **Timeouts:** `statement_timeout`/`lock_timeout` applied per transaction (`PG_STATEMENT_TIMEOUT`/`PG_LOCK_TIMEOUT`, §12), honored with `DATABASE_URL` and behind PgBouncer; `http.Server.ReadTimeout: 10s` (§13.7). (5) **Readiness (§11.4):** gates on Postgres only; Valkey/Catalog reported `degraded`. (6) **GM-I1** filters in SQL via the repositories' `ResolveGroups` (still never cached, GM-D3 unchanged). (7) **Cache:** invalidation writes a 5s fence and population uses `SET NX`, removing a stale write-back race (§6.2). (8) **Catalog client:** singleflight, 8 MiB response cap, one refetch when a cached list rejects an ID. (9) **Deployment (§13):** migrations run in a Helm pre-install/pre-upgrade Job (`MIGRATE_ONLY=true`; app pods `RUN_MIGRATIONS=false`, no migrator DSN); NetworkPolicy `internalCallers` allowlist (render fails when empty) and per-dependency egress; optional mesh `AuthorizationPolicy`/`PeerAuthentication`; gateway JWT required when ingress is enabled; PDB `maxUnavailable: 1`; zone spread. (10) **Monitoring (§11.6):** SLO rules and the release gate now use gincommon's real `http_*` metrics; consumer receive-error and oldest-message-age alerts. Production startup rejects `DOCS_ENABLED` without `DOCS_AUTH_TOKEN` and the checked-in dev app-role password. |
| 2.21 | 2026-09-29 | **Second production-readiness pass — one privilege-escalation fix plus correctness and operability gaps; no route, event, or table added.** (1) **Ownership rule (§5.2, §17):** GM-5 let a `tenant_admin` map a group it belongs to onto `tenant_owner` and become owner at its next login, or strip an owner by omission. Group mappings now follow the direct-assignment rule — only a `tenant_owner` may grant, change, or remove `tenant_owner`; a `tenant_admin` may manage `tenant_admin`/`tender_admin` only. Enforced by `domain.CheckOwnerMappingsUnchanged` inside the reconcile transaction under the advisory lock; violation → `403 role_assignment_forbidden`. Every `Replace*` now receives the gateway-verified `domain.Actor`. (2) **Audit log (§7.5):** each write logs actor, tenant, mapping type, and inserted/updated/deleted counts (`ReconcileSummary`). (3) **Errors (§17):** unclassified 500s are logged with their cause and recorded on the span; `404`/`405` now use the standard envelope (the documented 405 exception is gone); a `55P03` lock timeout is `mapping_conflict` only on the reconcile lock, `db_unavailable` elsewhere. (4) **Consumer (§7.1):** an empty event `type` is an error (never a purge) and a payload `tenant_id` differing from the envelope's is rejected. (5) **Names:** stored and looked up NFC-normalized; case folded by Postgres `lower()` on both sides (not Go) so non-ASCII names follow the DB collation; GM-I1 drops names over 255 bytes. (6) **Catalog client:** refetch-on-rejection limited to one per 30 s; canceled callers stop waiting on a shared fetch. (7) **Cache:** invalidation fence lengthened to 15 s (outlasts the slowest reader). (8) **Security headers** (`nosniff`, `X-Frame-Options`, deny-all CSP, `no-store`) on every response; `unknown_event_acknowledged_total{event_type}` capped at 20 values + `other`; Valkey TLS/ACL user (`VALKEY_TLS`, `VALKEY_USERNAME`) and explicit timeouts; the production dev-password guard also checks `PG_PASSWORD`. (9) **Deployment (§11.6, §13):** `preStop` uses the native `sleep` action (the distroless image has no `sleep`; Kubernetes ≥ 1.30); `PG_MAX_CONNS` 20; page alerts for malformed/dead-lettered purge messages; a CI chart gate (`validate-chart.yml`: lint, render, kubeconform, promtool, monitoring drift, runbook anchors, `fail()` guards); runbooks for every alert in `docs/runbooks.md`. |
| 2.22 | 2026-09-29 | **Third production-readiness pass — deployability and operability; no route, event, or table added.** (1) **Errors (§17):** new `request_timeout` (503) for a `statement_timeout` cancellation or an expired request deadline (previously a 500); `domain.Error` carries its underlying `Cause` for logs; repository errors identify rows by index, never by group name. (2) **Metrics (§11.2):** `group_mapping_writes_total{result}` adds `rejected` (4xx) beside `error` (5xx); the write SLO counts server-side errors only, with multi-window burn rates and a traffic floor (§11.6). (3) **Reconcile (§8.5.2):** a case-only rename updates the stored spelling (all three tables). (4) **Consumer (§7.1):** the Glue decoder rejects compressed frames explicitly. (5) **Deployment (§13):** a committed production overlay (`values-production.yaml`, `strictProduction` guards) is now what `release.yml` deploys; fixed deploy concurrency group; Helm pinned; cosign verify before deploy; istiod egress under the mesh; `GOMEMLIMIT`; `priorityClassName`; production requires `migration.existingSecret`. (6) **Capacity:** a k6 load test (`test/load/`) — one pod at `PG_MAX_CONNS=20` holds SLO-1 at 200 GM-I1/s (p99 6 ms) and saturates near 800/s (p99 158 ms, no errors); size for ≤ ~400/s per pod pending a run against the target environment. (7) **Ops:** Grafana dashboard, SQS delete-error and exporter-absent alerts, deploy/rollback and backup/restore runbooks, optional `kms:Decrypt` for CMK-encrypted queues. |
| 2.23 | 2026-10-03 | **Alignment with the current code after the observability-standard and shared-library migration — documentation only; no route, event, table, or invariant changed.** (1) **Libraries (§3.1, §3.3):** `platform-gincommon` v1.5.0, `platform-events/v2` v2.0.0, `platform-pgcommon/v2` v2.0.0, no replace directives; production code reaches logs, metrics, and traces only through gincommon, the database only through pgcommon, and SQS only through platform-events (golangci `depguard`). §3.3.1 drops the business-metrics `MeterProvider` (there is none — Tier 3 collectors are built by `gincommon.NewCounterVec`/`NewGaugeVec`); §3.3.2 records that `wrapConnErr` now classifies every SQLSTATE through pgcommon's `Is*` helpers (the 2.11 "no code calls them" correction is superseded) and that `pgmetrics.InitWithIdentity` takes a `pgmetrics.Identity`; §3.3.3 replaces the in-repo idempotency store with platform-events' inbox (`inbox.ApplySchema`/`NewStore`/`Handler`/`Prune`), `GlueDecoder` with `events.GlueDecodeCodec`, and documents `Pipeline` and `DLQPublisher` forwarding. (2) **Package tree (§3, §3.2):** removed `port/idempotency.go`, `processed_events_repository.go`, `dsn.go`, `glue_decoder.go`, `dedup.go`; added `readiness.go`, `domain/authorization.go`, `observability/{logging,tracing}.go`, `consumer/{pipeline,dlq,schema_validator}.go` and `schemas/`, `group_resolution_repository.go`, `startup_check.go`, `docs/observability/`, `docs/runbooks.md`, and the current chart/monitoring/IAM/test files; dependency rules match `.go-arch-lint.yml`. (3) **Migrations (§4.4):** `pgcommon.MigrationDSNFromEnv`; `processed_events` comes from `inbox.ApplySchema` before `0001_init`. (4) **API (§5.3, §5.5, §10.2, §17):** GM-I1 on its own `INTERNAL_HTTP_PORT` listener; status table gains 404/409/499 and the `db_unavailable`/`request_timeout` 503s, and drops the plain-text-405 exception. (5) **Consumer (§7.1, §7.3, §7.4, §8.5.5):** inbox dedup, schema validation, stale-purge refusal and override, first-delivery DLQ forwarding with `iam_group_mapping_dead_lettered_messages_total{reason}`; `platformEventsEnvelope` trait; `make extract-schemas`/`schema-validate` exist but are not in CI (GM-Q7 stays open). (6) **GM-I1 (§8.5.4, §21.3):** one `withTenantTx` on one connection via `GroupResolutionRepository`, not three concurrent transactions. (7) **Observability (§11):** §11.1 records the implemented SLO-1/2/3; §11.2 is rewritten to the Enterprise Platform Observability Standard — identity labels `domain`/`service`/`environment` on every series, `version` only on `platform_build_info`, runtime families exempt, nine Tier 3 `iam_group_mapping_*` metrics, no Tier 1 of its own, no Tier 2 adopted, library `platform_http_*`/`platform_messages_*`/`platform_db_*` families, `metrics-inventory.yaml` as the contract (`make metrics-check`, `make metrics-inventory`, `metrics_contract_test.go`), the generated `docs/observability/metric-registry.md`, and the compatibility period (legacy metric twins gone; `group_mapping:*` aliases and the HPA alias until the 2026-12-31 proposed sunset); §11.4 adds `dbReadiness`'s saturated-pool rule and `iam_group_mapping_db_up`; §11.5 names the shipped dashboard; §11.6 lists the real alerts and severities, with runbooks in `docs/observability/runbooks.md` and procedures in `docs/runbooks.md`. (8) **Configuration (§12):** adds `INTERNAL_HTTP_PORT`, `WRITE_CONCURRENCY`, `VALKEY_ALLOW_NO_AUTH`, `AWS_ENDPOINT_URL`, `STALE_PURGE_OVERRIDE_EVENT_IDS`, `APP_NAME`, `BUILD_VERSION`; corrects the OTLP endpoint default, the chart excerpt, the secrets list, and the compiled-constant list. (9) **Deployment (§13.3, §13.5, §13.7):** HPA custom metric; seven workflows including `validate-chart.yml` (metrics standard, runbook anchors) and `scheduled-security.yml`; shutdown with the internal listener, the 20 s `httpShutdownTimeout`, and no `MeterProvider`. (10) **Runbooks (§20, §24):** alert names and `iam_group_mapping_*` metrics; Appendix C points to `docs/observability/runbooks.md` and `docs/runbooks.md`. |
| 2.24 | 2026-10-03 | **Observability identity passed to platform-gincommon in code for traces and logs, not only metrics; no route, event, or table added.** (1) **Traces (§3.3.1, §11.3):** `setupTelemetry` calls `gincommon.InitTracingWithConfig(tracingConfig(cfg, logger))` instead of `InitTracing(service, version, endpoint)`. The trace resource now carries the metrics' own domain (`iam`) and normalized environment. Before, gincommon took both from `OBSERVABILITY_DOMAIN`/`APP_ENV` (raw `production` if `APP_ENV` was unset). Tracing warnings and OTel SDK errors now reach the service logger instead of stderr (`TestTracingConfig_RepeatsMetricsIdentity`). (2) **Logs (§11.3):** `NewLogger` and `observability.FallbackLogger` get the normalized `ENVIRONMENT`. gincommon treats only `dev`/`local` as development, so `ENVIRONMENT=development` had produced production JSON logs locally. (3) **Config (§12):** the chart, compose and `.env.example` set `OTEL_TRACES_IGNORE_REMOTE_PARENT_SAMPLED=false`, `LOG_LEVEL` and `LOG_SAMPLING=false` explicitly. (4) **Metrics:** `events.InitMetrics(..., events.WithEventTypes(TenantMembershipsPurged))` pre-registers the consumed type, so it never competes with unexpected types for `event_type` label slots. |
| 2.25 | 2026-10-03 | **Library-integration catch-up: the body brought in line with platform-gincommon v1.5.0, platform-events/v2 v2.0.0 and platform-pgcommon/v2 v2.0.0 as wired; no route, event, or table added.** (1) **Readiness (§11.4):** `/readyz`'s Postgres check is pgcommon's `Pool.Health`; only the saturated-and-recently-alive shortcut skips the ping, every other result sets `iam_group_mapping_db_up`, so a saturated pool on a dead server drives `GroupMappingDatabaseDown`. (2) **Timeouts (§3.3.1, §11.2, §11.6):** the 15s deadline is `Config.RequestTimeout`; new `iam_group_mapping_request_timeouts_total{route}`, since gincommon's `platform_http_request_timeouts_total` counts only a timeout no handler answered and this service's handlers always answer `503 request_timeout`; `GroupMappingRequestTimeouts` fires on either. New warning `GroupMappingDLQForwardFailing` on `platform_messages_failed_total{reason="dead_letter_error"}`. (3) **Consumer (§3.3.3, §7.1):** `DeadLetterHandler` returns nil with `WithDLQForwarding` so platform-events forwards the 5th delivery (and a malformed body or undecodable payload, rather than deleting it); `Pipeline` forwards permanent rejects as the original SQS message, falling back to the decoded envelope; `events.GlueDecodeCodec`, the inbox (`inbox.Handler`) and `Pipeline` replace the retired `glue_decoder.go`/`dedup.go`/`IdempotencyStore`; `WithVisibilityTimeout`/`WithHandlerTimeout`/`WithDrainTimeout` are set; the platform-events tenant-GUC binding is now cited by its v2 source (`HandlerContext`). (4) **Config (§3.3.2, §4.4, §12):** `MIGRATION_DATABASE_URL` is required whenever migrations run (no fallback; `postgres/dsn.go` is gone); `MinConns` defaults to 0 behind PgBouncer and the chart sets only `PG_MAX_CONNS=20`; `AWS_REGION` falls back to `AWS_DEFAULT_REGION`; a malformed `PG_MAX_CONNS`/`PG_MIN_CONNS` and `SQS_DRAIN_TIMEOUT` < `SQS_HANDLER_TIMEOUT` fail startup; `pgmetrics.InitWithIdentity` takes an `Identity` and the registerer. (5) **Telemetry (§3.3.1, §11.3):** `gincommon.InitTracingWithConfig` with no endpoint override (gincommon reads `OTEL_EXPORTER_OTLP_ENDPOINT`); no business `MeterProvider`; `FallbackLogger` builds `NewLogger` from normalized `ENVIRONMENT`. (6) **Metrics (§11.2):** every business metric listed under its `iam_group_mapping_*` name, and the platform-events counters' non-partitioning semantics documented; ten Tier 3 metrics with `iam_group_mapping_request_timeouts_total`. (7) **No compatibility period (§11.2):** the `group_mapping:*` recording-rule aliases and the HPA alias `group_mapping_requests_per_second` are removed outright, since nothing had been deployed — this supersedes 2.23's compatibility-period and 2026-12-31 sunset note; no legacy name is emitted or aliased. (8) **Alerts (§11.6):** four `iam_group_mapping:db_*` recording rules over `platform_db_*` and six `GroupMappingDB*` alerts (`metric_status: proposed`), plus `GroupMappingConsumerHandlerErrors` — 36 alerts in total (31 application, 5 SLO). (9) **HTTP (§3.3.1):** the request ID is propagated to the Catalog Service (`observability/requestid.go`), and `ProtectedMiddlewares` gets the service logger so gincommon's audit entries for rejected requests are logged. |
| 2.26 | 2026-10-03 | **Queue-depth sampling from platform-events; no route, event, or table added.** (1) **Consumer (§3.3.3, §7.1):** `consumeradapter.Settings.QueueDepthInterval` → `events.WithQueueDepthMetrics`, from `SQS_QUEUE_DEPTH_INTERVAL` (default 60s, `0s` disables, below 10s fails startup instead of being silently raised to 10s). platform-events samples the source queue's and its RedrivePolicy DLQ's `ApproximateNumberOfMessages` into `platform_queue_depth{queue}` / `platform_dlq_depth{queue}`. (2) **Monitoring (§11.2, §11.5):** both gauges are inventoried library metrics (registry-proposed) and graphed in a "Queue backlog" dashboard panel. Per the library's guidance they are not alerted on before ratification: `GroupMappingOffboardingQueueStalled` / `GroupMappingOffboardingDLQGrowing` keep reading CloudWatch. (3) **IAM (§13):** new statement `SampleTenantLifecycleDLQDepth`, `sqs:GetQueueAttributes` on the DLQ. (4) **Docs:** the §3 tree's IAM line, the §11.2 platform-events list, the §11.5 dashboard description and the §14 integration-test description now cover the gauges, the DLQ grant and `consumer_queue_depth_floci_test.go`. |
| 2.29 | 2026-10-15 | **Compatibility gap fixes, library updates, and observability addition; no route, table, or schema changed.** (1) **AL-5 contract fix — CRITICAL (GM-AL-GAP-001, §7.5):** `auditlog.Client.auditRequest` struct was missing the `action` and `source_event_type` JSON fields required by `iam-audit-log`'s `BuildDirectWriteEntry`. Every AL-5 call previously returned HTTP 400 `ErrInvalidRequest`, silently losing all mapping audit entries for GM-2/GM-4/GM-5. Fixed: `Action: "update"` and `SourceEventType: "GroupMappingChanged"` are now populated in `WriteGroupMappingEntry`; `auditlog/client_test.go` asserts both fields in the HTTP body. (2) **CAT-I1 response contract test (GM-GAP-004, §3.3.2):** `internal/adapter/outbound/catalogclient/client_contract_test.go` (`TestCATI1ResponseContract`) uses `reflect.TypeFor` to pin the six JSON tags on `internalDepartmentsResponse` and `departmentDTO`; a silent rename now fails at test time. (3) **CAT-I1 latency metric (GM-GAP-005, §11.2):** `iam_group_mapping_catalog_request_seconds{outcome}` histogram (buckets 10ms–1s) added to record per-call CAT-I1 `fetchDepartments` latency. `port.MetricsRecorder` gained `RecordCatalogRequest`; `observability.Metrics` implements it via `gincommon.NewHistogramVec`; a named-return defer in `fetchDepartments` records the outcome on every code path. Tier 3 total is now 13 (twelve counters/gauges + one histogram). `metrics-inventory.yaml` and metrics contract test updated. (4) **Library bumps (GM-OM-GAP-001, GM-AL-GAP-002, GM-AL-GAP-003, §3.3):** `platform-events/v2` v2.0.0 → v2.1.0 (adds `WithRetryBackoff` for SQS exponential back-off; aligns with `iam-org-membership` and `iam-audit-log`); `platform-pgcommon/v2` v2.0.0 → v2.0.1 (patch; no API change); `prometheus/client_golang` v1.24.1 → v1.25.0; `otel/trace` v1.46.0 → v1.47.0; `golang.org/x/sync` v0.23.0 → v0.24.0; `golang.org/x/text` v0.42.0 → v0.43.0. (5) **govulncheck:** GO-2026-5932 (`x/crypto/openpgp`) is a module-level finding only — this service's production code never calls the affected functions (0 code-level vulnerabilities). `Fixed in: N/A`. |
| 2.28 | 2026-10-06 | **Production hardening — catalog consumer, audit client, enum safety, alert precision; no route, table, or schema changed.** (1) **Catalog consumer (§3.3.3, §7.1, §12):** `CatalogOptions` now takes `(visibilityTimeout, logger, metrics)` so the catalog queue's VisibilityTimeout is set independently (`CATALOG_SQS_VISIBILITY_TIMEOUT`, defaults to `SQS_VISIBILITY_TIMEOUT`); `catalogDLQObserveReceiveCount` raised 3→4 to eliminate double-count on delivery 5; `catalogDrainTimeout` lowered 15s→12s to restore the shutdown margin; `catalogDeadLetterHandler` added — logs + counts `dead_lettered_messages_total{reason="retries_exhausted"}` on the 5th delivery, returns an error for SQS redrive; `NewCatalogConsumer` takes a `tracer` arg and opens a span per message. (2) **AL-5 audit hardening (§7.5, §18):** `auditGroupMappingWrite` adds a cap-50 goroutine semaphore (`auditWorkerCap`), a UUID guard on `actorID` (non-UUID identities rejected before AL-5 call), and synchronous W3C traceparent/x-request-id header capture (`propHeaders http.Header`) so the AL-5 span joins the caller's trace even after the handler span ends. `WriteGroupMappingEntry` gains `propHeaders http.Header` as a new parameter; the response defer drains the body before close; 204 treated as success; Idempotency-Key uses `UnixNano` (not millis). (3) **Enum safety (§4.1, §14):** `AllDeptRoles()` and `AllTenantRoles()` added to domain — the authoritative slice `Valid()` and the exhaustive-set tests are both keyed on. `TestDeptRole_ExhaustiveSet` and `TestTenantRole_ExhaustiveSet` now iterate `AllDeptRoles()`/`AllTenantRoles()` rather than a hardcoded map count, so adding a new constant without updating the function fails the test. (4) **Config hardening (§12):** new `CATALOG_SQS_VISIBILITY_TIMEOUT` (defaults to `SQS_VISIBILITY_TIMEOUT`; validated ≥1s/≤12h); URL prefix validation on `CATALOG_SERVICE_BASE_URL`, `CATALOG_SQS_QUEUE_URL`, `AUDIT_LOG_BASE_URL` (must start with `https://` or `http://`); double-error fix when `SQS_VISIBILITY_TIMEOUT` is malformed. (5) **Deployment/alerting (§11.6, §13):** `terminationGracePeriodSeconds` raised 80→90 (8s margin above 82s worst-case); `GroupMappingDLQForwardFailing` scoped to `queue="tenant-lifecycle-groupmap-q"` only — the catalog consumer's intentional error return must not fire this alert; two new alerts `GroupMappingAuditWriteFailing` (warning, sustained audit write failures) and `GroupMappingCatalogInvalidationFailing` (warning, >50% invalidation error rate). (6) **CI (§13.5):** `validate-chart.yml` gains `packages: read` + `docker/login-action` + `make schema-validate` step — **GM-Q7 is now resolved** (schema drift is caught in CI, not just locally). |
| 2.27 | 2026-10-06 | **Compatibility and audit-log integration (COMPAT-024 + GM-OMA-12 fix); no route, table, or schema changed.** (1) **AsyncAPI (§7.3):** `producer-lifecycle-status` for `TenantMembershipsPurged` corrected from `unknown` to `active` after cross-verification against `iam-org-membership/api/asyncapi.yaml` (COMPAT-024). (2) **Catalog consumer (§7.1, §6.3):** `CatalogConsumer` (`internal/adapter/inbound/consumer/catalog_consumer.go`) added — an optional second SQS consumer that receives `DepartmentCatalogChanged` from `catalog-groupmap-q` (iam-catalog-admin, SNS fan-out) and calls `cache.InvalidateDepartments` to drop the `gm:departments` key, so GM-4 validates against fresh catalog data instead of a stale up-to-600s entry (GM-OMA-12). No inbox dedup, no DLQ routing — invalidation is idempotent. Started only when `CATALOG_SQS_QUEUE_URL` is set. `port/cache.go` gained `InvalidateDepartments(ctx) error`, implemented by `valkey.Cache`. Two new Tier 3 metrics: `iam_group_mapping_catalog_invalidations_total{result}` (pre-initialized at 0) and `iam_group_mapping_audit_write_failures_total{entry_type}` (pre-initialized at 0 for each of the three entry types), bringing the Tier 3 total to 12. (3) **AL-5 audit integration (§7.5, §18):** new `port.AuditLogClient` interface (`WriteGroupMappingEntry`) and `internal/adapter/outbound/auditlog/Client` — a best-effort, mTLS HTTP adapter calling AL-5 (`POST /api/v1/internal/audit-entries`). GM-2, GM-4, and GM-5 PUT handlers fire a detached goroutine (cap-50 semaphore; drops and logs on overflow) after the HTTP 200 is sent, with a 5s timeout, UUIDv5 Idempotency-Key, W3C traceparent/x-request-id propagation captured synchronously before the span ends, and a UUID-guard on `actorID`. Optional: `auditClient` is nil when `AUDIT_LOG_BASE_URL` is unset. Three entry types registered in the audit-log taxonomy (`config.group_mapping.{department_roles,departments,tenant_roles}.changed`). |
| 2.30 | 2026-10-16 | **Library upgrades and RFC 9457 error-response adoption; no route, event, table, or invariant changed.** (1) **Library bumps (§3.1, §3.3.1, §11.2):** `platform-gincommon` v1.6.0 → v2.0.0 (major — adds RFC 9457 Problem Details error serialization and `platform_unclassified_errors_total{transport}` metric); `platform-pgcommon/v2` v2.0.1 → v2.0.2 (patch; no API change). (2) **RFC 9457 error responses (§5.1, §5.5, §17):** all HTTP error responses now use `Content-Type: application/problem+json` with shape `{type, title, status, detail, traceId, errorCode, tenantId, timestamp}`. The old `gincommon.ErrorResponse` structure (`error`, `status`, `trace_id`, `request_id`) is removed platform-wide. Services use `gincommon.AbortWithProblem` with typed `problem.*Error` exceptions; error serialization is owned entirely by `platform-gincommon/v2`. §17's example envelope is updated to the RFC 9457 shape; `errors.go` annotation and §5.1/§5.5 convention references updated accordingly. (3) **New metric (§11.2):** `platform_unclassified_errors_total{transport}` added to the platform-gincommon library-owned metric list — counts errors that fall outside all classified categories, by transport layer (HTTP in this service). |
| 2.31 | 2026-10-21 | **RFC 9457 adoption finished — business errorCodes; no route, event, table, or invariant changed.** (1) **Errors (§5.5, §17):** each domain code is registered once with `problem.MustType("iam-group-mapping", …)` (`errors.go` `domainTypes`): fixed status, `errorCode` = the domain code in UPPER_SNAKE (`MAPPING_CONFLICT`, `INVALID_ROLE`, …), type URI `…/iam-group-mapping/{name}`, and the domain message as `detail`. Previously a hand-written status switch sent the platform's generic code (`CONFLICT`, `BAD_REQUEST`, …) with the domain code as `detail`. Cross-cutting errors keep the platform types (`UNAUTHORIZED`, `FORBIDDEN`, `NOT_FOUND`, `METHOD_NOT_ALLOWED`, `UNSUPPORTED_MEDIA_TYPE`, `INTERNAL_ERROR`). (2) **Request binding (§5.5, §10.3):** every body binds through `gincommon.ShouldBindJSON`: a malformed/empty body or a failed `binding:` tag is `400 VALIDATION_FAILED` (with `validationErrors`), and a body over the 1 MiB cap is `413 PAYLOAD_TOO_LARGE` (previously `400 invalid_request`). (3) **Swagger:** `ProblemResponse` is now an alias of `problem.Problem`. (4) **AL-5 client (§18.3):** a permanent rejection is described from the callee's problem body via `problem.FromResponse` (`errorCode` + `detail`). |
| 2.33 | 2026-12-22 | **ADR-0009 (dynamic tenant-level roles) — `group_tenant_role_mappings.role_code tenant_role` replaced by `role_id uuid`; `chk_gtrm_no_member` CHECK removed; new `idx_gtrm_tenant_role_id (tenant_id, role_id)` index; migration 0003 documented (§4.2.2, §4.4). GM-5 request now carries `role_id` UUID (from Catalog); GM-5/GM-6 responses now carry `role_id` + `role_name` + `role_display_name` instead of `role_code` (§5.4, §5.5). GM-I1 `tenant_role_mappings[]` items now carry `role_id` UUID + `role_name` instead of `role_code` (§5.4). New `port.RolesCatalogClient` outbound port (`GetRoles`, `ValidateRoles`, `RoleNameByID`; §3.3.5). New `RolesConsumer` on `catalog-groupmap-roles-q` (`CATALOG_ROLES_SQS_QUEUE_URL`; §7.1). New cache region `gm:roles:{tenant_id}` (600s TTL, invalidated by `RoleCatalogChanged`; §6, §6.5). New env vars `CATALOG_ROLES_SQS_QUEUE_URL` and `CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT` (§12). Security: `lookupOwnerRoleID` resolves the owner role UUID before the reconcile lock; `CheckOwnerMappingsUnchanged` now compares by `RoleID` (UUID), not `role_code` string, so it works correctly against rows fetched from the DB (§5.2). New platform default roles: `director` and `managing_director` (both `requires_mfa=true`; §4.1). `tenant_role` ENUM and `chk_gtrm_no_member` CHECK are retained for the down-migration path; the `selectTenantRoleMappingsBase` query adds `AND role_id IS NOT NULL` to skip ghost rows written by the old binary during the deployment window (§4.2.2). No invariant added or removed — GM-EVT-2 updated to list `RoleCatalogChanged` as the third consumed event type. |
| 2.32 | 2026-11-18 | **platform-audit v0.1.0 adopted in outbox mode for Audit Log (AL-5) entries; one new audited action (the purge cascade); the purge cascade becomes one transaction; still zero events published.** (1) **Audit (§3.3.4, §7.5):** GM-2/GM-4/GM-5 no longer POST to AL-5 from a detached goroutine after the 200 (best-effort, cap-50 semaphore, dropped on overflow, never retried, key `uuidv5(tenant, entry_type, time.Now())`). The service attaches a `port.AuditRecord` to the context (`port.WithAuditRecord`) and the repository's `postgres.Auditor` (over one `auditoutbox.Enqueuer`) enqueues it into the library-owned `pending_audit_entries` inside the same `withTenantTx` reconcile, after the diff is applied, so the entry exists iff the write commits (one per committed PUT, including an empty diff). Key `NewKeyStrict(entry_type, tenant, reconcile_id)` with `reconcile_id` minted in the transaction; `occurred_at` taken in the transaction; actor the `x-user-id` subject (an empty or non-UUID actor is skipped and counted in `platform_audit_invalid_entries_total{reason="actor"}`; the write commits); target `{tenant, id}`; metadata `group_names` + `mapping_count`, `group_names` truncated to fit `AUDIT_MAX_METADATA_BYTES` with `group_names_truncated`; action `update`, `source_event_type` `GroupMappingChanged`. Delivered by `auditoutbox.Runner`. Removed: `internal/adapter/outbound/auditlog`, `port.AuditLogClient`, `auditWorkerCap`/`auditSem`. (2) **Purge cascade (§8.4, §8.5.5, §9):** `TenantMembershipsPurged` now runs in ONE transaction (`postgres.TenantPurgeRepository`, `port.TenantMappingsPurger`: lock and delete all three tables, then enqueue `config.group_mapping.purged` — action `delete`, `source_event_type` `GroupMappingsPurged`, system actor `…00a1`, metadata `event_id` + per-table deleted counts, key `NewKeyStrict("purged", event_id)`, `occurred_at` = envelope time, or processing time with a WARN). Previously three separate transactions. `HandleTenantOffboarded` takes a `port.PurgeEvent{ID, OccurredAt}`. The type is producer-restricted, so `AUDIT_SOURCE_SERVICE` must stay `iam-group-mapping`. (3) **Schema and roles (§4.2.4, §4.3, §4.4):** `RunMigrations` applies `auditoutbox.ApplySchema` (tracked in `platform_audit_schema_migrations`) after the inbox schema and before `0001_init`; new `0002_audit_outbox`: ENABLE + FORCE RLS on `pending_audit_entries`, `tenant_isolation` (same `NULLIF` expression), `REVOKE ALL FROM PUBLIC`, `group_mapping_app` `SELECT, INSERT`, new role `group_mapping_audit_drainer` (`NOLOGIN NOSUPERUSER NOBYPASSRLS`, unsafe existing role refused, password provisioned out of band) with `SELECT, INSERT, UPDATE, DELETE`, schema `USAGE` and the `audit_drainer_all` policy. (4) **Runtime (§11.4, §13.7):** `CheckEnqueueAccess` at startup; the runner on its own `audit_drainer` pool (2 connections) from `AUDIT_DRAINER_DATABASE_URL` (unset: not started, WARN, entries queue — refused in production); started in the errgroup, stopped in parallel with the SQS consumer (`auditStopTimeout` 10 s, no change to the worst case); `Runner.Alive` in `/healthz` (`503 {"status":"unhealthy","audit_runner":"stalled"}`), never `/readyz`. (5) **Config (§12):** platform-audit's `config.FromLookup` reads `AUDIT_*` (`AUDIT_LOG_BASE_URL` empty = delivery disabled, `AUDIT_LOG_TIMEOUT` 5 s in 1–25 s, `AUDIT_SOURCE_SERVICE` defaulting to and required to be `iam-group-mapping`, `AUDIT_CALLER_DOMAIN` `iam`); the service's own parsing of the first two is gone; new `AUDIT_DRAINER_DATABASE_URL` (required in production, dev password refused). (6) **Chart and IAM (§10.2, §18.3):** `serviceAccount.name: iam-group-mapping` in `values.yaml` and `values-production.yaml` (was release-derived / `group-mapping-jit-config`) — Audit Log admits only `cluster.local/ns/iam/sa/iam-group-mapping`; IRSA trust subject default follows (role name unchanged); `AUDIT_LOG_BASE_URL`/`AUDIT_LOG_TIMEOUT` env, `AUDIT_DRAINER_DATABASE_URL` secret, `networkPolicy.egress.auditLog` (8080; its `to` is required under `strictProduction`). (7) **Observability (§11.2, §11.6):** 17 `platform_audit_*` families (canonical) via `audit.InitMetrics`; the library's rules vendored as a second PrometheusRule (`templates/prometheusrule-platform-audit.yaml`); `iam_group_mapping_audit_write_failures_total` and `GroupMappingAuditWriteFailing` removed (Tier 3: thirteen → twelve collectors). (8) **CI/tests (§13.5, §14.2):** `make audit-typecheck` in `validate-quality.yml` (warnings); `audittest.RequireKnownTypes` (blocking) and `test/integration/audit_outbox_test.go`. (9) **Late hardening (same revision):** `port.AuditRecord.SystemActor` is explicit and set only by the purge — an empty or non-UUID `ActorUserID` is never attributed to the system actor; the library skips it and counts `platform_audit_invalid_entries_total{reason="actor"}`. `VerifyRuntime` also checks `pending_audit_entries` (RLS enabled + forced, `tenant_isolation` the only permissive policy, ownership) and refuses an app role that is a member of `group_mapping_audit_drainer` (`ErrUnsafeRuntimeRole` text updated); new `postgres.VerifyDrainerRuntime` (`ErrUnsafeDrainerRole`) in `buildAudit` right after the drainer pool opens. `0002_audit_outbox` refuses a drainer that is or is a member of a `SUPERUSER`/`BYPASSRLS` role and any app/drainer membership in either direction; its down migration leaves RLS `ENABLE` + `FORCE` on. New tests `test/rls/audit_outbox_rls_test.go`, `test/integration/audit_roles_test.go`, `test/integration/audit_fault_test.go` (§14.2, §14.5). `scripts/validate_events.sh` patterns exclude `auditoutbox`; `api/asyncapi.yaml` says "no event outbox" and lists the purge's audit enqueue. Shutdown: the drainer pool's `DrainAndClose` is bounded at 2 s (`auditDrainerCloseTimeout`), sequential after the runner stopped — worst case 84 s, 6 s under the 90 s grace period (§13.7). GM-EVT-1 unchanged: the outbox is audit-only, not an event outbox. Go-live per environment: Audit Log admits the ServiceAccount, `Client.Probe` returns `ProbeAdmitted`, parked rows have a named owner (`docs/runbooks.md`). |

---

## Table of Contents

1. [Document Overview](#1-document-overview)
2. [Service Responsibilities and Boundaries](#2-service-responsibilities-and-boundaries)
3. [Architecture and Package Layout](#3-architecture-and-package-layout)
4. [Data Model](#4-data-model)
5. [API Contract](#5-api-contract)
6. [Caching Design](#6-caching-design)
7. [Event Architecture](#7-event-architecture)
8. [Key Request Flows](#8-key-request-flows)
9. [Concurrency, Consistency, and Failure Handling](#9-concurrency-consistency-and-failure-handling)
10. [Security](#10-security)
11. [Observability](#11-observability)
12. [Configuration](#12-configuration)
13. [Deployment and Scaling](#13-deployment-and-scaling)
14. [Testing Strategy](#14-testing-strategy)
15. [GDPR, Data Lifecycle, and Compliance](#15-gdpr-data-lifecycle-and-compliance)
16. [Open Questions and Sign-off Register](#16-open-questions-and-sign-off-register)
17. [Appendix — Error Taxonomy](#17-appendix--error-taxonomy)
18. [Integration Details](#18-integration-details)
19. [Migration Strategy](#19-migration-strategy)
20. [Operational Considerations](#20-operational-considerations)
21. [Performance Considerations](#21-performance-considerations)
22. [Decision Register](#22-decision-register)
23. [Appendix B — Glossary](#23-appendix-b--glossary)
24. [Appendix C — Operational Runbooks](#24-appendix-c--operational-runbooks)

---

## 1. Document Overview

The Group Mapping / JIT Config Service is the authoritative system of record for the three tenant-scoped tables that drive **federated (SAML/OIDC) just-in-time provisioning**: which Keycloak group names resolve to which department, which department-role level, and which tenant-level role. It exists solely to serve one consumer relationship — Core Org & Membership's SAML JIT handler (**I-10**, unchanged owner) — plus the admin-facing read/write endpoints tenant admins use to configure the mappings themselves.

It is pure configuration: no membership state, no authorization decisions, no events of its own. It is tenant-scoped and RLS-protected (unlike Document 2's Catalog Service), so it is the one wave of this decomposition that has to stand up a genuinely new piece of infrastructure — its own `app.tenant_id` GUC bridge — rather than reusing an existing global-catalog pattern.

### 1.1 Relationship to the HLD / ADR-0007

This document is one of three sibling extraction LLDs produced by ADR-0007 Option B, which splits three self-contained slices out of `org_membership_lld_5.md` (Document 3's own predecessor content) into standalone services: Document 2 (Catalog / Admin Config, Wave 1), **this document** (Group Mapping / JIT Config, Wave 2), and Document 4 (Tender ACL, Wave 3). Document 1 (`01-hld-delta-decomposition.md`) records the cross-service rationale, migration sequencing, and risk register for all three waves; this document restates, at the single-service level, exactly the tables, endpoints, and consumer relationship ADR-0007 assigns to Wave 2, and adds the operational detail (data model, caching, event architecture, failure handling, observability, testing, compliance) a standalone service LLD requires but a decomposition-rationale document does not. Where this document and Document 1 could conflict, Document 1's cross-service sequencing (§14, §19) is authoritative; where this document and the original `org_membership_lld_5.md` sections it extracts from could conflict, this document is authoritative for Wave 2's scope as of its approval.

| Reference | What it specifies | Where this document refines it |
|---|---|---|
| ADR-0007 Option B (Document 1, `01-hld-delta-decomposition.md`) | Cross-service extraction rationale, wave sequencing, cross-wave risk register | §19 Migration Strategy states this wave's own four-step cutover; §22 Decision Register captures the wave-2-specific decisions ADR-0007 doesn't itself resolve |
| `org_membership_lld_5.md` (Document 3's predecessor) | The original DDL, endpoint shapes, and invariants (P-14/15/16/17/29, GDRM/GTRM/GDM) for the three tables before extraction | §4 (Data Model) and §5 (API Contract) carry these forward byte-identically except where a revision-history entry states a deliberate change (e.g. GM-D9, GM-D10) |
| `catalog-admin-config-service-lld.md` (Document 2) | The sibling Wave-1 service's own structural conventions (cache posture, RLS-absence rationale, event-architecture write-up shape) | §3–§17's canonical section layout and this document's "explicit absence over silent gap" convention (§6.3, §7.2, §7.4, §10.5) both follow Document 2's precedent |
| `04-tender-acl-service-lld.md` (Document 4) | The sibling Wave-3 service's own zero-events-published posture and `api/embed.go` single-embed pattern | §7.2–§7.3 (Event Architecture) and §3's package tree adopt the same pattern for this service, since both services publish nothing |

---

## 2. Service Responsibilities and Boundaries

### 2.1 In scope

- System of record for `group_dept_role_mappings` (Keycloak group → department-role level, e.g. `preparator`/`reviewer`/`approver`).
- System of record for `group_tenant_role_mappings` (Keycloak group → tenant-level role, e.g. `tenant_admin`/`tender_admin`).
- System of record for `group_dept_mappings` (Keycloak group → one or more departments).
- Serving Core's SAML/OIDC JIT resolution (I-10) with a single consolidated resolution call, replacing three local Postgres `SELECT`s.
- Serving the tenant-admin-facing read/write endpoints for all three mapping types (moved from Core unchanged, plus one new read endpoint closing a documented gap — ADR-0007 Action Item 2).
- Validating group→department mappings against the (now-external) global department catalog, via its own cached copy sourced from the Catalog Service.

### 2.2 Out of scope (owned elsewhere)

| Concern | Owner | Why not here |
|---|---|---|
| Membership state — `dept_memberships`, `tenant_memberships`, `tenant_roles` rows | Core Org & Membership (I-10) | This service holds only the *rules* Core's I-10 handler applies. Applying a mapping — writing the resulting membership row, emitting `DepartmentMembershipGranted`/`TenantRoleGranted` — stays in Core, unchanged. |
| Authorization decisions ("is this user allowed to do X") | Core / AuthZ Enrichment | This service never answers that question — it only answers "what does group G resolve to for tenant T," a pure, side-effect-free lookup. |
| The I-8 hot path (`GET /internal/users/:id/memberships`) | AuthZ Enrichment | No table here is joined by I-8, directly or transitively, and no consumer of this service other than I-10 exists. |
| Retroactive re-evaluation of existing memberships when a mapping changes | Core, via a subsequent JIT login | GDRM-4/GTRM-4/GDM-3: a mapping change affects **future** JIT provisioning only. This service never walks back and re-evaluates existing `dept_memberships`/`tenant_roles` rows. |
| The department catalog itself | Catalog Service (Document 2) | `group_dept_mappings.department_id` points at the global catalog Document 2 owns; this service is a *consumer* of it (via `gm:departments`, §6), never a second copy of that authority. |

### 2.3 The pure-configuration vs. authorization-decision split (design note)

Every boundary in §2.2 reduces to one distinction, worth stating once rather than re-deriving at each bullet: this service stores *rules*, Core applies them and owns the *consequences*. A `group_dept_role_mappings` row is inert on its own — it becomes a `dept_memberships` row, an audit entry, and an event only when Core's I-10 handler reads it and acts (§8). This is why the service can be pure configuration with no RLS-adjacent authorization surface of its own (§10), why it publishes no events (§7.2), and why every one of its "future JIT provisioning only" invariants (GDRM-4/GTRM-4/GDM-3) exists: a rule change here is a change to *how the next lookup resolves*, never a retroactive edit to a decision Core already made and recorded.

---

## 3. Architecture and Package Layout

The service follows the platform Clean Architecture / Ports-and-Adapters layout (HLD §15.3), identically to every sibling IAM service: dependencies point inward, `core/domain` imports nothing external, and `cmd/group-mapping/main.go` is the only composition root. **Stack:** Go · Gin · pgx/v5, the same baseline every sibling service runs.

```
group-mapping-jit-config/
├── api/
│   ├── asyncapi.yaml                      # one receive-only operation (§7.3) — no send operations;
│   │                                         no hand-maintained OpenAPI spec — Swagger UI generated
│   │                                         from handler annotations is the sole REST doc surface
│   └── embed.go                           # go:embed asyncapi.yaml — the one place this binary embeds it
│                                             (mirrors iam-tender-acl's api/embed.go; no second, hand-synced
│                                             copy under internal/adapter/inbound/http/, §7.3)
├── cmd/
│   └── group-mapping/
│       ├── main.go                        # composition root (wiring, RLS/GUC bridge init, graceful shutdown)
│       ├── config.go                      # env-var config loading, fails fast on a missing required var (§12)
│       ├── telemetry.go                   # setupTelemetry (gincommon.InitTracingWithConfig) + initMetrics — business collectors,
│       │                                     events.InitMetrics, pgmetrics.InitWithIdentity on gincommon's registerer (§11.2)
│       ├── readiness.go                   # dbReadiness — /readyz's Postgres check over pgcommon's Pool.Health; sets iam_group_mapping_db_up (§11.4)
│       └── swagger_info.go                # swag-generated @title/@description annotations; no executable code
├── internal/
│   ├── core/
│   │   ├── domain/
│   │   │   ├── mappings.go                # Base, GroupDeptRoleMapping, GroupTenantRoleMapping, GroupDeptMapping,
│   │   │   │                                 DepartmentValidity, GroupResolution (+NewGroupResolution — never-nil arrays),
│   │   │   │                                 NormalizeGroupName, GroupKey (the single case-folding authority)
│   │   │   ├── authorization.go           # Actor, CheckOwnerMappingsUnchanged (GM-5 ownership rule, §5.2), ReconcileSummary
│   │   │   ├── dept_role.go               # DeptRole enum (preparator/reviewer/approver) + Valid()/Parse
│   │   │   ├── tenant_role.go             # TenantRole enum (retained for migration down-path only; ADR-0009 removed
│   │   │   │                                ValidateAssignableTenantRole/ParseTenantRole/AllTenantRoles — superseded by
│   │   │   │                                CatalogRole.IsAssignable in catalog_role.go)
│   │   │   ├── catalog_role.go            # CatalogRole (ADR-0009): runtime role from Catalog; IsPlatformDefault/IsAssignable;
│   │   │   │                                TenantOwnerRoleName/TenantAdminRoleName/DirectorRoleName/ManagingDirectorRoleName consts
│   │   │   ├── reconcile.go               # Reconcile[T any] — the generic full-replacement diff algorithm (§8.5)
│   │   │   └── errors.go                  # Error{Code,Message}; ErrInvalidRole, ErrInvalidRequest,
│   │   │                                     ErrDepartmentNotInCatalog, ErrCatalogUnavailable
│   │   ├── port/
│   │   │   ├── repository.go              # GroupDeptRoleRepository / GroupTenantRoleRepository / GroupDeptRepository;
│   │   │   │                                 GroupResolver (GM-I1, all three tables in one tenant transaction);
│   │   │   │                                 TenantMappingsPurger + PurgeCounts (purge cascade, one transaction, §8.4)
│   │   │   ├── cache.go                   # Cache — Get/SetDepartments, Get/Set/InvalidateDepartments;
│   │   │   │                                Get/SetRoles/InvalidateRoles (ADR-0009, gm:roles:{tenant}); Get/Set/InvalidateMappings; Ping
│   │   │   ├── audit.go                   # AL-5 entry/source-event-type consts, AuditEntryTypes; AuditRecord +
│   │   │   │                                 WithAuditRecord/AuditRecordFromContext; PurgeEvent (§7.5)
│   │   │   ├── catalog.go                 # CatalogClient — ValidateDepartments, Ping (gm:departments / GM-4)
│   │   │   ├── catalog_roles.go           # RolesCatalogClient (ADR-0009) — GetRoles, ValidateRoles, RoleNameByID (gm:roles / GM-5; §3.3.5)
│   │   │   ├── metrics.go                 # MetricsRecorder — RecordCacheHit; CacheKeyDepartments/CacheKeyMappings
│   │   │   ├── service.go                 # inbound ports: GroupMappingService, TenantOffboardingService
│   │   │   └── logger.go                  # Logger interface only (matches gincommon's/platform-events' own shape, §11.3)
│   │   └── service/
│   │       ├── group_mapping_service.go   # GM-1..GM-6 + GM-I1's consolidated resolution read
│   │       └── offboarding_service.go     # tenant-offboarding cascade delete (§8.5.5)
│   ├── observability/                     # forwards to platform-gincommon only — no OTel/Prometheus/Zap import (§11)
│   │   ├── metrics.go                     # Tier 3 iam_group_mapping_* collectors (gincommon.NewCounterVec/NewGaugeVec),
│   │   │                                     Domain/ServiceName identity, MetricsEnvironment (§11.2)
│   │   ├── logging.go                     # SlogStyleLogger wrapper, FallbackLogger, ReportFatal (§11.3)
│   │   ├── tracing.go                     # NewTracer, NewPgTracer, RecordSpanError, InjectTraceContext
│   │   └── requestid.go                   # x-request-id propagation to the Catalog Service
│   └── adapter/
│       ├── inbound/
│       │   ├── http/
│       │   │   ├── router.go              # NewRouter → two engines: Handler() (HTTP_PORT: GM-1..GM-6, health, docs) and
│       │   │   │                             InternalHandler() (INTERNAL_HTTP_PORT: GM-I1 only); RBAC, requireOwnTenant
│       │   │   │                             (GM-D9), docs-surface gating
│       │   │   ├── handlers.go            # shared handlers struct, parseTenantID helper
│       │   │   ├── errors.go              # domainTypes (problem.MustType) + respondDomainError — gincommon.AbortWithProblem (RFC 9457, §17)
│       │   │   ├── dto.go                 # wire DTOs (DeptRoleMappingDTO, DeptMappingDTO, ...)
│       │   │   ├── handler_dept_roles.go      # GM-1/GM-2
│       │   │   ├── handler_dept_mappings.go   # GM-3/GM-4
│       │   │   ├── handler_tenant_roles.go    # GM-5/GM-6
│       │   │   ├── handler_resolution.go      # GM-I1
│       │   │   ├── handler_health.go      # Pinger interface; /healthz (+ audit runner liveness), /readyz (§11.4)
│       │   │   ├── handler_docs.go        # docs landing page (/, /docs), raw AsyncAPI spec (/asyncapi.yaml)
│       │   │   ├── asyncapi_catalog.go    # renders /asyncapi — Published/Consumed sections (§7.3)
│       │   │   ├── swagger_theme.go       # BCBP dark-theme CSS for Swagger UI
│       │   │   └── swagger_initializer.go # custom swagger-initializer.js
│       │   └── consumer/
│       │       ├── catalog_consumer.go         # optional SQS: catalog-groupmap-q — DepartmentCatalogChanged → cache.InvalidateDepartments (GM-OMA-12); CatalogOptions(visibilityTimeout, logger, metrics) with catalogDLQObserveReceiveCount=4, catalogDrainTimeout=12s, catalogDeadLetterHandler; NewCatalogConsumer takes tracer arg, Handle opens a span
│       │       ├── roles_consumer.go           # optional SQS: catalog-groupmap-roles-q — RoleCatalogChanged → cache.InvalidateRoles (ADR-0009); RolesOptions(visibilityTimeout, logger, metrics) with rolesDLQObserveReceiveCount=4, rolesHandlerTimeout=10s, rolesDrainTimeout=12s, rolesDeadLetterHandler; Handle opens a span; no inbox dedup, no DLQ forwarding
│       │       ├── offboarding_consumer.go     # SQS: tenant-lifecycle-groupmap-q — Handle, WithDedup (§7.1, §8.5.5)
│       │       ├── pipeline.go                 # Pipeline — DLQ routing → rejectMalformed → schema validation → inbox → Handle
│       │       ├── dlq.go                      # dlqReason + routeRejectsToDLQ — permanent rejects to the DLQ as the original message (§7.1)
│       │       ├── schema_validator.go         # validates consumed payloads against the embedded schemas/
│       │       ├── schemas/                    # generated by `make extract-schemas` from api/asyncapi.yaml — never hand-edited
│       │       └── options.go                  # Options(Settings, …) — the consumer's platform-events option set + DeadLetterHandler (§3.3.3)
│       └── outbound/
│           ├── postgres/
│           │   ├── tenanttx.go                     # withTenantTx — the ONLY sanctioned tenant-scoped query path (§4.3)
│           │   ├── group_dept_role_repository.go   # backs group_dept_role_mappings (GM-1/GM-2)
│           │   ├── group_tenant_role_repository.go # backs group_tenant_role_mappings (GM-5/GM-6)
│           │   ├── group_dept_repository.go        # backs group_dept_mappings (GM-3/GM-4)
│           │   ├── group_resolution_repository.go  # port.GroupResolver — GM-I1's three lookups in ONE withTenantTx (§8.5.4)
│           │   ├── tenant_purge_repository.go      # port.TenantMappingsPurger — purge cascade + its audit entry in ONE withTenantTx (§8.4)
│           │   ├── audit.go               # Auditor — enqueues the ctx's AuditRecord into pending_audit_entries on the write's tx (§7.5)
│           │   ├── startup_check.go       # VerifyRuntime — refuses to start on a BYPASSRLS/superuser role, a member of
│           │   │                             group_mapping_audit_drainer, RLS drift (incl. pending_audit_entries) or a stale
│           │   │                             schema; VerifyDrainerRuntime — refuses an unsafe drainer role (2.32)
│           │   ├── logger_adapter.go      # LoggerAdapter — port.Logger → pgcommon's pkg/domain.Logger (§3.3.2)
│           │   ├── migrate.go             # //go:embed migrations/*.sql + RunMigrations — inbox.ApplySchema (processed_events),
│           │   │                             auditoutbox.ApplySchema (pending_audit_entries), then the service's
│           │   │                             migrations via pgcommon's migrate.Runner (§4.4)
│           │   └── migrations/            # embedded SQL — 0001_init (squashed pre-deploy), 0002_audit_outbox (up/down),
│           │                                 0003_dynamic_tenant_roles (up/down, ADR-0009: adds role_id column + idx_gtrm_tenant_role_id to group_tenant_role_mappings)
│           ├── valkey/
│           │   ├── client.go              # NewClient(ClientConfig) — go-redis/v9
│           │   └── cache.go               # Cache impl — gm:departments (600s), gm:mappings:{tenant}:local (120s), §6
│           └── catalogclient/
│               └── client.go              # CatalogClient impl — HTTP to the Catalog Service, cache-aside on gm:departments
├── docs/
│   ├── lld/
│   │   └── iam-lld-group-mapping-jit-config-service.md   # this document
│   ├── swagger/                           # generated by `make swag` — docs.go, swagger.json, swagger.yaml
│   ├── observability/                     # README.md (how the observability standard is applied), metric-registry.md
│   │                                         (GENERATED by `make metrics-inventory`), migration.md (removed pre-standard
│   │                                         names and their replacements, no compatibility period), runbooks.md (every alert's runbook, §11.6)
│   ├── runbooks.md                        # operational procedures not tied to an alert (deploy/rollback, startup refused,
│   │                                         stale purge refused, accepted risks, backup/restore)
│   └── architecture/
│       ├── README.md                      # index of the mermaid diagrams below
│       └── mermaid/                       # layer-model, package-dependencies, request-flow, reconcile-write-flow,
│                                             event-consumer-flow, cache-strategy, rls-guc-flow, observability-stack (.mmd)
├── scripts/                               # local dev + build tooling — no governance logic (§7.4)
│   ├── init-floci.sh                      # floci ready-hook — provisions the SQS queue + DLQ for local dev
│   ├── merge_coverage.py                  # merges unit/integration/rls coverage profiles for the CI gate (§13.5)
│   └── patch-swagger-extensions.py        # post-processes generated swagger.json/yaml during `make swag`
├── deploy/
│   ├── helm/group-mapping/                # Chart.yaml, values.yaml, values-production.yaml, dashboards/, ci/, templates/
│   │                                         (deployment, grafana-dashboard, hpa, httproute, ingress, mesh, migration-job,
│   │                                         networkpolicy, pdb, prometheusrule, secret, securitypolicy, service,
│   │                                         serviceaccount, servicemonitor, NOTES.txt, _helpers.tpl) — no CronJob
│   │                                         template; stateless HTTP API + in-process SQS consumer, one pod (§13.1)
│   ├── local/postgres-init/               # 01-app-role.sql — docker-compose initdb: group_mapping_app LOGIN, dev password
│   ├── monitoring/                        # app-alerts.yml, slo-rules.yml, prometheus-adapter-rule.yaml, grafana-dashboard.json,
│   │                                         tests/ (promtool), alertmanager/, metrics-inventory.yaml (the metrics contract)
│   │                                         and metrics-registry.yaml (registry mirror) (§11.2, §11.5/§11.6)
│   └── iam/                               # README.md, policy.json, policy-kms.json, policy.tf.example, queue-policy.json —
│                                             reference IRSA policy: consume + GetQueueAttributes on tenant-lifecycle-groupmap-q,
│                                             GetQueueAttributes + GetQueueUrl + SendMessage on its DLQ (+ optional CMK
│                                             kms:Decrypt/GenerateDataKey), no SNS/S3/Glue
├── test/
│   ├── e2e/                               # e2e_test.go, main_test.go — full HTTP-stack request flows
│   ├── integration/                       # cache, consumer_floci, consumer_dlq_floci, hardening, readiness_fixes,
│   │                                         reconcile_batch, repository, service, sso_behavioral, trigger (_test.go) —
│   │                                         Postgres+Valkey (+ floci SQS) via testcontainers
│   ├── rls/                               # main_test.go, rls_test.go, repository_path_test.go — RLS enforcement (§14.5)
│   ├── load/                              # k6-group-mapping.js, README.md — k6 capacity test
│   └── testutil/                          # postgres.go, valkey.go — shared testcontainers helpers (dual admin/app DSN)
├── Dockerfile  docker-compose.yml  Makefile  go.mod  go.sum
├── .go-arch-lint.yml  .golangci.yml       # Clean Architecture import rules (§3.2); lint config
├── .env.example  .dockerignore
│                                             (.docker-digests is `.gitignore`d — `make pin-base-images`
│                                              regenerates it locally; despite the Makefile's own comment
│                                              calling it "a checked-in provenance record," it is not
│                                              actually tracked in this repository)
└── README.md  ARCHITECTURE.md  CHANGELOG.md  CONTRIBUTING.md  VERSIONING.md
```

**Dependency rule:** this service makes exactly one outbound synchronous call in its runtime graph — to the Catalog Service, for department validity (§6, §8.1). It has no other outbound dependency and is never itself in AuthZ Enrichment's or I-8's call graph.

### 3.1 Shared library dependencies (HLD §15.4)

```
require (
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon    v2.1.0
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2        v2.2.1
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2      v2.0.2
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit            v0.1.0   // (2.32) Audit Log entries, outbox mode; + tool cmd/audittypecheck
)
```

`iam-keycloakclient` is **not** a dependency — this service never touches the Keycloak Admin API; it only stores the group *names* Keycloak asserts at login, resolved by Core (§8). The AWS Glue SDK is likewise **not** a dependency — see §7.4 for why a service with no event schema of its own has no Glue client to wire. Gin middleware, logging, and tracing come from `platform-gincommon`; the pgx pool, the new RLS/GUC bridge (§4.3), migrations, and pg-error helpers from `platform-pgcommon`; the SQS consumer, its DLQ forwarding (`events.DLQPublisher`) and its idempotency ledger (`pkg/inbox`) from `platform-events`; the Audit Log outbox (`auditoutbox`: schema, `Enqueuer`, `Runner`), the `AUDIT_*` configuration and the `platform_audit_*` metrics from `platform-audit` (2.32, §7.5); every log, metric, and span goes through `platform-gincommon` (§11). No replace directive is in `go.mod` — all four are the published module versions above. `platform-schemagov` is not a Go module (it is the same Python CLI image every sibling service's CI calls, per `org_membership_lld_5.md` §3.1) and does not appear here either.

### 3.2 Dependency rules (enforced in CI)

- `core/domain` imports nothing outside itself.
- `core/port` imports only `core/domain`.
- `core/service` imports only `core/domain`, `core/port`, and `internal/observability`.
- `internal/observability` (the forwarding layer over platform-gincommon) imports only `core/port` (the `Logger` interface its slog-style wrapper adapts).
- `adapter/inbound/*` may import `core/service`, `core/port`, `core/domain`, `internal/observability`, `docs/swagger`, and `api`; `adapter/outbound/*` implements `core/port`, uses `core/domain` types, and may import `internal/observability`; nothing in `core/` imports `adapter/`.
- Enforced by `go-arch-lint` (`.go-arch-lint.yml`) in `validate-test.yml`, identically to every sibling service. Library routing is enforced separately by golangci `depguard` (`observability-through-gincommon`, `database-through-pgcommon`, `events-through-platform-events`).

### 3.3 Shared library integration scope

This service's library footprint is the second-simplest in the IAM stack (after Document 2's Catalog Service, which has no tenant context and no event subscription at all) — it is a **pure event consumer with no publisher**, and it is the one service in this decomposition that stands up `platform-pgcommon`'s RLS/GUC machinery against a brand-new database rather than reusing an already-proven one.

```mermaid
flowchart LR
    Router["inbound/http router.go"] -->|"ObservabilityMiddlewares,<br/>ProtectedMiddlewares (GM-1..GM-6 only)"| GinCommon["platform-gincommon"]
    Consumer["inbound/consumer<br/>offboarding_consumer.go · pipeline.go · dlq.go · options.go"] -->|"NewSQSConsumer,<br/>WithMaxReceiveCount(4),<br/>WithConsumerCodec(GlueDecodeCodec),<br/>WithDLQForwarding, DLQPublisher, inbox"| Events["platform-events"]
    CatConsumer["inbound/consumer<br/>catalog_consumer.go"] -->|"NewSQSConsumer (optional)"| Events
    RolesConsumer["inbound/consumer<br/>roles_consumer.go (ADR-0009)"] -->|"NewSQSConsumer (optional)"| Events
    Router --> Svc["core/service"]
    Consumer --> Svc
    CatConsumer -->|"cache.InvalidateDepartments"| Cache["outbound/valkey"]
    RolesConsumer -->|"cache.InvalidateRoles"| Cache
    Svc --> Repo["outbound/postgres"]
    Svc --> Cache
    Svc --> CatClient["outbound/catalogclient"]
    Svc --> RolesCatClient["outbound/rolescatalogclient<br/>(ADR-0009, §3.3.5)"]
    Repo -->|"WithGUCSet,<br/>RunInTx"| PgCommon["platform-pgcommon"]
    Repo -->|"Enqueuer.Enqueue in the write tx<br/>(2.32, §7.5)"| Audit["platform-audit<br/>auditoutbox"]
    Audit -->|"Runner: AL-5 delivery<br/>(audit_drainer pool)"| AuditSvc[("Audit Log service")]
    CatClient -->|"GET /internal/departments<br/>(cache-aside, gm:departments)"| CatSvc[("Catalog Service")]
    RolesCatClient -->|"GET /internal/roles<br/>(cache-aside, gm:roles:{tenant})"| CatSvc
    Cache --> ValkeyDB[("Valkey")]
    PgCommon --> PG[("Postgres — group_mapping")]
    Events --> SQS[("SQS — tenant-lifecycle-groupmap-q<br/>+ catalog-groupmap-q<br/>+ catalog-groupmap-roles-q")]
```

#### 3.3.1 `platform-gincommon`

*(2.2, GM-D10)* `router.go` calls `gincommon.ObservabilityMiddlewares(gincommon.Config{Logger, ServiceName, BuildVersion, Domain: "iam", Environment, RequestTimeout})` on each engine (`newEngine`) — `ServiceName` is `APP_NAME`, else `"group-mapping"` (`resolveServiceName`, identical in `router.go` and `telemetry.go`), and `Environment` is `ENVIRONMENT` normalized by `observability.MetricsEnvironment` (§11.2); this is the same identity `cmd/group-mapping/telemetry.go` initialized metrics with, and gincommon rejects a different one — not the combined `DefaultMiddlewares`, since its bundled `ProtectedMiddlewares` half must apply only to the public GM-1..GM-6 group, never to GM-I1's mesh-only route. `ProtectedMiddlewares` is therefore called separately, scoped to that one route group, yielding `RequestContext` (`{TenantID, UserID, Roles, TraceID, ClientIP}` per request); it is given the service logger, so gincommon's warn-level audit entry for every rejected request (401 missing/invalid identity, 400 ambiguous headers or invalid roles) is logged rather than dropped. The 15s per-request deadline is `Config.RequestTimeout` (gincommon's preferred form of `TimeoutMiddleware`, installed innermost by the bundle, so metrics, the access log and the server span record the same 503 the client receives). `/healthz`/`/readyz` and `ErrorResponse` (§17) are this service's own handlers over gincommon's envelope. Tracing SDK bootstrap is `gincommon.InitTracingWithConfig(tracingConfig(cfg, logger))` — a `TracingConfig{ServiceName, BuildVersion, Domain, Environment, Logger}` carrying the metrics' own identity — over OTLP/gRPC, with no endpoint override: gincommon reads `OTEL_EXPORTER_OTLP_ENDPOINT` itself (default `localhost:4317`), and its plaintext and sample-ratio defaults come from `APP_ENV`, which is why the chart sets `OTEL_EXPORTER_OTLP_INSECURE` and `OTEL_TRACES_SAMPLER_RATIO` explicitly. `setupTelemetry` then calls `ObservabilityMiddlewares(cfg)` once at the composition root so gincommon's registerer and identity exist before any other collector registers. There is no OTel `MeterProvider`: every business collector is built by gincommon's own constructors on `gincommon.MetricsRegisterer()` (§11.2), and `Shutdown` flushes only the TracerProvider and the logger (`gincommon.Shutdown`). No production package imports OpenTelemetry, Prometheus, `log/slog`, Zap, or `log` directly — golangci `depguard` rule `observability-through-gincommon` enforces it; `internal/observability` only forwards to gincommon. This service is **Gin HTTP only** — no gRPC server, matching every sibling IAM service except AuthZ Enrichment. `RequirePermission`/RBAC helpers are not used; GM-1 through GM-6's `tenant_admin`/`tenant_owner` gate and GM-I1's mesh-only gate (§5.2, §10.4) are simple role/route checks against `rc.Roles`, not the optional RBAC layer.

| Symbol | Where | Use in Group Mapping Service |
|---|---|---|
| `gincommon.ObservabilityMiddlewares` | `router.go`, each engine; `telemetry.go`, once at startup (metrics init) | Panic recovery, request-id, OTel HTTP span, correlation headers, Prometheus `platform_http_*` metrics and `platform_build_info`, structured logging, the 15s `Config.RequestTimeout` (GM-D10) |
| `gincommon.ProtectedMiddlewares` | `router.go`, scoped to the GM-1..GM-6 route group only | Resolves `RequestContext{TenantID, UserID, Roles}` from gateway-verified headers; never applied to GM-I1 |
| `gincommon.Config.RequestTimeout` (15s) | `router.go`, global | Per-request deadline. `platform_http_request_timeouts_total` counts only a timeout no handler answered; this service's handlers answer `503 request_timeout` themselves, counted in `iam_group_mapping_request_timeouts_total{route}` (§11.2) |
| `gincommon.AbortWithProblem` / `problem.*Error` | `errors.go` | RFC 9457 Problem Details (`application/problem+json`) for every non-2xx response (§17); error serialization is owned by platform-gincommon/v2 |
| `gincommon.InitTracingWithConfig` | `cmd/group-mapping/telemetry.go` (`tracingConfig`) | OTLP/gRPC tracing bootstrap with the metrics' own identity (service, version, domain `iam`, normalized environment) and the service logger; gincommon reads `OTEL_EXPORTER_OTLP_ENDPOINT`/`_INSECURE`, `OTEL_TRACES_SAMPLER_RATIO` and `OTEL_TRACES_IGNORE_REMOTE_PARENT_SAMPLED` itself |
| `gincommon.NewCounterVec` / `NewGaugeVec` / `MetricsRegisterer` / `MetricsHandler` | `internal/observability/metrics.go` | Builds every Tier 3 `iam_group_mapping_*` collector with the central `{domain, service, environment}` labels; `/metrics` on `METRICS_PORT` (§11.2) |
| `gincommon.NewTracer` / `NewSpanTracer` / `RecordSpanError` / `SpanTraceID` / `InjectTraceContext` | `internal/observability/tracing.go` | Service spans, pgcommon's `db.query` tracer (`NewPgTracer`), outbound trace propagation to the Catalog Service |
| `pkg/logger.NewLogger` | `main.go` and `observability.FallbackLogger`/`ReportFatal`, both on the normalized `ENVIRONMENT` | The one Zap-backed logger, and the fallback for unwired paths and `main()`'s fatal exit (§11.3) |

#### 3.3.2 `platform-pgcommon` — the new RLS/GUC bridge

This is the one place this service's library integration is **not** "identical to every sibling service" — it is the first genuinely new wiring of `platform-pgcommon`'s tenant-context machinery against a database that has never run it before (Document 2's Catalog Service has no tenant context to bind at all, so it does not exercise this path). `pgcommon.ConfigFromEnv()` (DATABASE_URL/PG_*) builds the base `Config` — one DSN/pool-sizing implementation shared with `iam-user-profile`/`iam-org-membership`, rather than a second one hand-rolled here — then `main.go` sets `GUCProvider: pgcommon.GUCSetFromContext`, `Logger` (see below), `Tracer` (`observability.NewPgTracer`, gincommon's `SpanTracer`), and `finalizePgConfig` forces `PGBouncerMode = true` (the library's own default is `false`; `loadConfig` refuses an explicit `PG_BOUNCER_MODE=false`) and applies this service's `5s`/`3s` statement/lock-timeout defaults; the GUC-bridge middleware calls `pgcommon.WithGUCSet(ctx, GUCSet{UserID, TenantID, TenantRoles})` from the typed `RequestContext`, binding `app.tenant_id` **transaction-locally** (`SET LOCAL` / `set_config(..., is_local => true)`) on every checkout — reads included, so it can never persist on a pooled backend under PgBouncer transaction pooling (mirroring RLS-6 verbatim, §4.3). `RunInTxWithRetryOpts` (retries a deadlock/serialization-failure SQLSTATE with exponential backoff + jitter before giving up) wraps every GM-2/GM-4/GM-5 full-replacement reconcile write; `wrapConnErr` (`tenanttx.go`) then classifies whatever error comes out of it entirely through pgcommon's helpers — `IsUniqueViolation`, or `IsDeadlock`/`IsSerializationFailure` after the retries are exhausted, becomes `mapping_conflict` (409); `IsQueryCanceled` or an expired deadline becomes `request_timeout` (503); `IsConnectionException`/`IsInsufficientResources`/`IsOperatorIntervention`/`IsSystemError`/`IsLockNotAvailable` (outside the reconcile lock)/`IsPoolClosed` become `domain.ErrDBUnavailable` (`503 db_unavailable`, §17); anything else, including a plain business error, passes through unchanged. This service imports no `jackc/*` package in production code (golangci `depguard` rule `database-through-pgcommon`). `pgmetrics.InitWithIdentity(pgmetrics.Identity{Domain, Service, Environment}, gincommon.MetricsRegisterer())` is called by `initMetrics` (`cmd/group-mapping/telemetry.go`) before `pgcommon.NewPool` — the pool registers its connection gauges only if pgmetrics is already initialized — to register pgcommon's own `platform_db_*` collectors (queries, query duration, pool acquires and acquire duration, slow queries, transaction retries, pool connections, each with a `pool` label, §11.2) onto the same registerer `gincommon.ObservabilityMiddlewares` already initialized, under the same identity labels.

Two pieces of pgcommon's pool wiring documented as inactive in earlier revisions of this LLD are active, since pgcommon (from v1.2.0) retyped `Config.Logger`/`migrate.Runner.Logger` against a public `pkg/domain.Logger` (previously an internal, externally-unimplementable interface): `internal/adapter/outbound/postgres/logger_adapter.go`'s `LoggerAdapter` wraps this service's own `port.Logger` to satisfy it, so `Config.Logger` is non-nil, `SlowQueryTracer` activates (WARN-logging queries slower than `PG_SLOW_QUERY_THRESHOLD`, default 200ms), and `pkg/migrate.Runner` runs this service's embedded migration in-process at startup (§4.4) — matching every sibling service's own wiring exactly, closing the one remaining gap this section previously called out. `SetLogTenantID`/`AllowFullStatements` remain at their safe defaults (`false`) — neither sibling service overrides them either.

GM-I1, being a pure read with no write, is the one route where `RunInTx` is used for a `SELECT`-only transaction rather than a mutation — still GUC-bound, since the read must be tenant-scoped exactly like a write (§10.1).

**Correction (revision 2.11, superseded):** revision 2.11 removed a claim that pgcommon's error-classification helpers map SQLSTATEs to §17's codes, because at the time no code called them. Since revisions 2.16–2.22 `wrapConnErr` does call them (above) — `23505` maps to `mapping_conflict`, `57014` to `request_timeout`, connectivity/resource classes to `db_unavailable`. `IsCheckViolation`/`IsForeignKeyViolation` are still not used: the service layer rejects `role_id` resolving to `member` before any DB check can fire (ADR-0009: `chk_gtrm_no_member` was removed in migration 0003; §4.2.2), and there are no local foreign keys (§4).

| Symbol | Where | Use in Group Mapping Service |
|---|---|---|
| `pgcommon.ConfigFromEnv` | `cmd/group-mapping/main.go` | Base `Config` from `DATABASE_URL`/`PG_*`; `MaxConns`/`MinConns`/`SlowQueryThreshold` default to `10`/`0` (behind PgBouncer — `finalizePgConfig` resets `MinConns` to 0 when `PG_MIN_CONNS` is unset)/`200ms` unless overridden by `PG_MAX_CONNS`/`PG_MIN_CONNS`/`PG_SLOW_QUERY_THRESHOLD`. A malformed `PG_MAX_CONNS`/`PG_MIN_CONNS` (a `ConfigFromEnv` warning) fails startup instead of falling back to the library default |
| `pgcommon.MigrationDSNFromEnv` | `cmd/group-mapping/main.go` | Migration DSN — `MIGRATION_DATABASE_URL`, which `loadConfig` requires whenever migrations run (`MIGRATE_ONLY` or `RUN_MIGRATIONS`), so the library's fallback to the app DSN is never taken (§4.4) |
| `pgcommon.NewPool` | `cmd/group-mapping/main.go` | `GUCProvider: pgcommon.GUCSetFromContext`, `Logger: postgres.NewLoggerAdapter(logger)`, `Tracer: observability.NewPgTracer(...)`, `PGBouncerMode` forced `true` |
| `pgcommon.WithGUCSet` | `internal/adapter/outbound/postgres/tenanttx.go`'s `withTenantTx` | Binds `app.tenant_id` transaction-locally on every tenant-scoped call — the only sanctioned path (§4.3) |
| `pgcommon.RunInTxWithRetryOpts` | `tenanttx.go` | Wraps every GM-2/GM-4/GM-5 reconcile write (retries deadlock/serialization-failure SQLSTATEs) and GM-I1's `SELECT`-only read |
| `pgcommon.IsUniqueViolation` / `IsDeadlock` / `IsSerializationFailure` / `IsQueryCanceled` / `IsLockNotAvailable` / `IsConnectionException` / `IsInsufficientResources` / `IsOperatorIntervention` / `IsSystemError` / `IsPoolClosed` | `tenanttx.go`'s `wrapConnErr`, `lockTenantTable` | SQLSTATE classification → `mapping_conflict` (409), `request_timeout` / `db_unavailable` (503, §17) |
| `pgmetrics.InitWithIdentity` | `cmd/group-mapping/telemetry.go`'s `initMetrics` | Registers pgcommon's `platform_db_*` collectors onto `gincommon.MetricsRegisterer()` under the service identity (§11.2) |
| `pkg/domain.Logger` (via `LoggerAdapter`) | `internal/adapter/outbound/postgres/logger_adapter.go` | `Config.Logger`/`migrate.Runner.Logger` — slow-query and migration-step logging through this service's own Zap-backed sink |
| `pkg/migrate.Runner` | `internal/adapter/outbound/postgres/migrate.go`'s `RunMigrations` | Applies the embedded migration in-process at startup (§4.4) — no external CLI |

#### 3.3.3 `platform-events` — SQS consumer only, no outbox, no publisher

Unlike every other service documented in this stack, this service's `platform-events` usage is **strictly inbound**. It has exactly one active subscription — `tenant-lifecycle-groupmap-q` (§7.1) — using `events.NewSQSConsumer` with `OffboardingConsumer.Pipeline(ctx, PipelineConfig{Ledger, Validator, DLQ, QueueURL})` as its handler (§7.1) and `consumeradapter.Options(Settings{Concurrency, VisibilityTimeout, HandlerTimeout, DrainTimeout, DLQ}, logger, metrics)` (`internal/adapter/inbound/consumer/options.go`) — `WithConcurrency`, `WithMaxReceiveCount(4)`, `WithDeadLetterHandler(DeadLetterHandler)`, `WithConsumerCodec(events.GlueDecodeCodec{})`, `WithDLQForwarding(dlqPublisher)`, and `WithVisibilityTimeout`/`WithHandlerTimeout`/`WithDrainTimeout` from `SQS_VISIBILITY_TIMEOUT` (60s, which must equal the queue's own `VisibilityTimeout`; platform-events extends visibility while a message is still processing), `SQS_HANDLER_TIMEOUT` (30s) and `SQS_DRAIN_TIMEOUT` (35s, at least the handler timeout). Idempotency is platform-events' **inbox** (`pkg/inbox`): `inbox.ApplySchema` owns the `processed_events` table (composite PK `(event_id, consumer)`, applied by `postgres.RunMigrations` before `0001_init`, which only grants on it, §4.4), `inbox.NewStore(pool, "offboarding_consumer")` is the ledger, `OffboardingConsumer.WithDedup` wraps `Handle` in `inbox.Handler` (a duplicate is skipped and counted in `platform_duplicate_messages_total`; an ID is recorded only after `Handle` returns nil), and `inbox.Store.Prune` runs the 8-day retention sweep; there is no `port.IdempotencyStore` in this codebase. Permanent rejects are forwarded to the queue's `RedrivePolicy` DLQ on first delivery through `events.NewSQSDLQPublisher` (`ResolveDLQ` at startup, `SendToDLQ` per reject). The AWS SQS/SNS/EventBridge SDKs are banned in all code, tests included (golangci `depguard` rule `events-through-platform-events`). **`outbox.ApplySchema`, `outbox.NewRunner`, and `events.NewSNSPublisher`/`NewRoutingPublisher` are never called** — there is no `outbox_events` table, no publisher wiring, and no `eventbus/` outbound adapter package (§3's package tree has none), because this service produces no event of its own (§7.2, GM-EVT-1). This is the direct structural consequence of §2.3's design note: a service that only stores rules for another service to apply has nothing of its own to announce to the bus.

`events.InitMetrics(events.MetricsIdentity{Domain, Service, Environment}, gincommon.MetricsRegisterer(), events.WithEventTypes(TenantMembershipsPurged))` is called by `initMetrics` (`cmd/group-mapping/telemetry.go`, alongside `pgmetrics.InitWithIdentity`) with the same identity `gincommon.Config` carries, registering `platform-events`' own consume-side Tier 1 collectors onto the shared registerer `gincommon.ObservabilityMiddlewares` already initialized — `platform_messages_received_total`/`platform_messages_processed_total`/`platform_messages_failed_total{reason}`, `platform_retry_total`, `platform_dlq_messages_total{reason}`, `platform_duplicate_messages_total`, `platform_message_processing_duration_seconds`, `platform_dependency_request_seconds{dependency, operation, outcome}` (SQS receive/delete/change-visibility and codec), and `platform_library_info{library, library_version}`. `WithEventTypes` pre-registers the consumed type, so it never competes with unexpected types for `event_type` label slots. Without the call these stay unregistered on `/metrics` even though the consumer is fully wired — the identical class of gap `pgmetrics.InitWithIdentity` closes for `platform-pgcommon` (§3.3.2). The `platform_outbox_*` collectors registered by the same call stay at zero, since nothing here ever enqueues to an outbox. A registration warning (one library metric disabled) is logged; an invalid identity fails startup. The consumer's two service-specific collectors — `iam_group_mapping_unknown_event_acknowledged_total` (the unknown-type branch of `OffboardingConsumer.Handle`, §7.1) and `iam_group_mapping_dead_lettered_messages_total{reason}` (the DLQ paths) — are registered by `observability.NewMetrics`, not by this call.

platform-events binds the tenant before calling the handler: its consumer builds every handler context with `HandlerContext` (`internal/adapter/outbound/sqs/consumer.go`), which applies `pgcommon.WithGUCSet(ctx, GUCSet{TenantID: env.TenantID})` from the envelope — the same GUC-bridge mechanism §3.3.2/§4.3 describes for the HTTP path. The repositories' `withTenantTx` (§4.3) binds the identical GUC again when each cascade-delete transaction opens: redundant with what the consumer already set, but harmless (the same value), and `withTenantTx` remains the sanctioned path, since every tenant-scoped statement in this codebase goes through it regardless of caller.

| Symbol | Where | Use in Group Mapping Service |
|---|---|---|
| `events.NewSQSConsumer` | `main.go` | (1) Wires `OffboardingConsumer.Pipeline` (DLQ routing, schema validation, inbox, then `Handle`) to `tenant-lifecycle-groupmap-q` (§7.1); (2) wires `CatalogConsumer.Handle` to `catalog-groupmap-q` when `CATALOG_SQS_QUEUE_URL` is set (§7.1, GM-OMA-12) with `CatalogOptions(cfg.CatalogSQSVisibilityTimeout, logger, metrics)` — `WithConcurrency(1)`, `WithMaxReceiveCount(4)`, `WithDeadLetterHandler(catalogDeadLetterHandler)`, `GlueDecodeCodec`, `WithVisibilityTimeout`, no DLQ forwarding, no inbox dedup; `catalogDrainTimeout=12s`; (3) *(ADR-0009, 2.33)* wires `RolesConsumer.Handle` to `catalog-groupmap-roles-q` when `CATALOG_ROLES_SQS_QUEUE_URL` is set (§7.1) with `RolesOptions(cfg.CatalogRolesSQSVisibilityTimeout, logger, metrics)` — `WithConcurrency(1)`, `WithMaxReceiveCount(4)`, `WithDeadLetterHandler(rolesDeadLetterHandler)`, `GlueDecodeCodec`, `WithVisibilityTimeout`, `rolesHandlerTimeout=10s`, `rolesDrainTimeout=12s`, no DLQ forwarding, no inbox dedup |
| `events.InitMetrics` | `cmd/group-mapping/telemetry.go`'s `initMetrics` | Registers `platform-events`' consume-side Prometheus collectors under the service identity, pre-registering `TenantMembershipsPurged` via `events.WithEventTypes` (§11.2) |
| `events.NewSQSDLQPublisher` (`ResolveDLQ`, `SendToDLQ`) | `main.go`; `consumer/pipeline.go`, `consumer/dlq.go` | Forwards permanent rejects (`schema_violation`, `malformed_envelope`, `payload_mismatch`, `stale_purge`) to the queue's `RedrivePolicy` DLQ on first delivery as the **original** SQS message (raw body and attributes; `DLQReason` attribute; the decoded envelope with `dataschema` cleared only as a fallback). A missing or malformed `RedrivePolicy` fails startup; a transient `ResolveDLQ` failure is logged and the DLQ is resolved again on the first forward |
| `events.WithDLQForwarding` | `consumer/options.go` | platform-events forwards a body that is not a valid envelope (`reason="malformed"`), an undecodable payload (`decode_error`) and the 5th delivery (`max_receive_count`) — raw body and attributes — to the same DLQ, deleting the source only once the forward succeeds |
| `inbox.NewStore` / `inbox.Handler` / `inbox.Store.Prune` / `inbox.ApplySchema` | `main.go`; `consumer/offboarding_consumer.go`; `postgres/migrate.go` | The `processed_events` dedup ledger, its wrapper around `Handle`, the hourly 8-day retention sweep, and its schema |
| `events.WithMaxReceiveCount(4)` | `consumer/options.go` | Dead-letter **observe** threshold, one short of the queue's `RedrivePolicy` `maxReceiveCount=5`: platform-events calls the dead-letter handler only when the receive count *exceeds* it, so it takes the 5th and last delivery. (Rev 2.19: it was `5`, which never fired — SQS never makes a 6th delivery.) With `WithDLQForwarding`, platform-events forwards that delivery to the DLQ itself; SQS's redrive is the backstop |
| `events.WithDeadLetterHandler` | `consumer/options.go` | `DeadLetterHandler` — logs the tenant whose purge did not apply (with `trace_id`), counts `iam_group_mapping_dead_lettered_messages_total{reason="retries_exhausted"}`, and returns nil when DLQ forwarding is configured, so platform-events forwards the 5th delivery to the DLQ and deletes it once the forward succeeds. Only without forwarding (tests) does it return an error, leaving the move to SQS's own redrive. A failed handler or forward counts as `platform_messages_failed_total{reason="dead_letter_error"}` (`GroupMappingDLQForwardFailing`) |
| `events.WithQueueDepthMetrics` | `consumer/options.go` | `SQS_QUEUE_DEPTH_INTERVAL` (60s; `0s` disables, else ≥ 10s): `platform_queue_depth` / `platform_dlq_depth`, registry-proposed, so graphed only (the library says not to alert on them before ratification); needs `sqs:GetQueueAttributes` on the DLQ (rev 2.26) |
| `events.WithVisibilityTimeout` / `WithHandlerTimeout` / `WithDrainTimeout` | `consumer/options.go` | `SQS_VISIBILITY_TIMEOUT` (60s, the queue's own value), `SQS_HANDLER_TIMEOUT` (30s), `SQS_DRAIN_TIMEOUT` (35s, ≥ the handler timeout) (§12) |
| `events.WithConcurrency` | `consumer/options.go` | `CONSUMER_CONCURRENCY` env var (default 4, §12) |
| `events.WithConsumerCodec(events.GlueDecodeCodec{})` | `consumer/options.go` | Strips the Glue header Core adds when its registry is configured (rev 2.19; the codec now ships in platform-events, replacing the in-repo `GlueDecoder`) — platform-events decodes `data` before `Handle` whenever `dataschema` is set, so without a consumer codec every such message fails decode into the DLQ. Needs no Glue client or permission |
| `outbox.ApplySchema` / `events.NewSNSPublisher` / `events.NewRoutingPublisher` | — | **Not used.** (platform-audit's `pending_audit_entries`, §3.3.4, is an audit outbox, not this.) No `outbox_events` table, no publisher wiring, no `eventbus/` outbound adapter package — this service publishes zero events (§7.2, GM-EVT-1) |

---

#### 3.3.4 `platform-audit` — Audit Log entries, outbox mode *(2.32)*

Every Audit Log (AL-5) entry this service writes goes through `platform-audit` v0.1.0 in **outbox mode** (platform-audit `docs/guides/iam-adopters.md` §5.4; library LLD §18.4). The entry is enqueued into the library-owned `pending_audit_entries` table inside the change's own `withTenantTx`, and delivered afterwards by an in-process runner. This is an **audit** outbox, not an event outbox: nothing reaches the event bus, and GM-EVT-1 (§7.5) still holds.

| Symbol | Where | Use in Group Mapping Service |
|---|---|---|
| `auditoutbox.ApplySchema` | `postgres/migrate.go`'s `RunMigrations` | Creates/versions `pending_audit_entries` (tracked in `platform_audit_schema_migrations`) after `inbox.ApplySchema` and before this service's migrations; `0002_audit_outbox` then adds RLS, grants and the drainer role (§4.3, §4.4) |
| `auditoutbox.CheckEnqueueAccess` | `main.go`'s `buildAudit` | Startup fails if `group_mapping_app` cannot `INSERT` into `pending_audit_entries` — `Enqueue` swallows that permission error so the write commits, so without the check every entry would be lost |
| `auditoutbox.NewEnqueuer` / `Enqueuer.Enqueue` / `NewKeyStrict` | `main.go`; `postgres/audit.go` (`Auditor`) | One Enqueuer; `postgres.Auditor` enqueues the context's `port.AuditRecord` on the repository's transaction (§7.5) |
| `auditoutbox.NewRunner` / `Runner.Start` / `Stop` / `Alive` | `main.go` | Delivers to Audit Log from a separate pgcommon pool (`audit_drainer`, `MaxConns` 2, no tenant GUC) as `group_mapping_audit_drainer` (`AUDIT_DRAINER_DATABASE_URL`); `postgres.VerifyDrainerRuntime` (`startup_check.go`) runs right after the drainer pool opens, before `NewClient`/`NewRunner`, and refuses to start (`ErrUnsafeDrainerRole`) if the role is SUPERUSER/BYPASSRLS, a member of `group_mapping_app` or of such a role, owns `pending_audit_entries`, or has a privilege on a mapping table or `processed_events`; `NewRunner` then verifies cross-tenant access. Started in the errgroup, stopped in parallel with the SQS consumer (§13.7), `Alive` in `/healthz` only (§11.4). Not started (WARN, entries queue) when the URL is unset — refused in production |
| `config.FromLookup` (`pkg/config`) | `config.go`'s `loadAuditConfig` | Reads every `AUDIT_*` variable (§12); `AUDIT_SOURCE_SERVICE` defaults to, and must equal, `iam-group-mapping` |
| `audit.InitMetrics` | `telemetry.go`'s `initMetrics` | Registers the 17 `platform_audit_*` collectors under the service identity (§11.2) |
| `audittest` (`RequireKnownTypes`, `Server`) / `cmd/audittypecheck` | `test/integration/audit_outbox_test.go`; `make audit-typecheck` | Entry types checked against Audit Log's taxonomy (blocking in the integration suite; warnings in `validate-quality.yml`); delivery tested end to end |

#### 3.3.5 `port.RolesCatalogClient` — tenant-roles catalog port *(ADR-0009, 2.33)*

`port.RolesCatalogClient` is the outbound port for GM-5 role validation. It wraps the `gm:roles:{tenant_id}` cache-aside layer (§6.5) and the Catalog Service's CAT-I3 endpoint (`GET /api/v1/internal/roles?tenant_id={tenant}`). Its implementation lives in `internal/adapter/outbound/rolescatalogclient/` (or alongside `catalogclient/` — the exact adapter package name follows the codebase convention). The dependency rule is unchanged: `core/service` depends on the port interface only; `adapter/outbound` implements it.

| Method | Purpose | Fail-closed behaviour |
|---|---|---|
| `GetRoles(ctx, tenantID)` | Returns the full list of assignable `[]domain.CatalogRole` for the tenant (platform defaults + tenant custom). Populates `gm:roles:{tenant_id}` on a cache miss. | Returns `domain.ErrCatalogUnavailable` when neither cache nor Catalog Service is reachable. |
| `ValidateRoles(ctx, tenantID, roleIDs)` | Checks each `role_id` in the GM-5 request body. Returns `invalid` (unknown or inactive UUIDs) and `nonAssignable` (exist but `IsAssignable()` is false, e.g. the `member` role UUID). | Returns an error when validation cannot be performed (Catalog unreachable and cache cold). |
| `RoleNameByID(ctx, tenantID, roleID)` | Resolves a `role_id` UUID to its `name` string from the cache. Used to enrich `GroupTenantRoleMapping.RoleName` for the owner-guard check (`lookupOwnerRoleID`) and the GM-I1 response. | Returns `""` and an error when the cache is cold and the Catalog is unreachable; callers degrade gracefully (the owner guard falls back to `uuid.Nil` no-op when the catalog client is nil — test mode). |

`domain.CatalogRole.IsAssignable()` returns `true` when `IsActive && Name != domain.MemberRoleName`. This is the sole `member`-rejection gate in the ADR-0009 code path, replacing the removed `ValidateAssignableTenantRole`/`ParseTenantRole` helpers and the dropped `chk_gtrm_no_member` CHECK constraint. `domain.CatalogRole.IsPlatformDefault()` returns `true` when `TenantID == nil`.

---

## 4. Data Model

Database: `group_mapping` on the platform's shared RDS PostgreSQL Multi-AZ instance (mirroring HLD §7.1's placement convention for every IAM service database), fronted by PgBouncer in transaction-pooling mode, identically to Core's own `org_membership` database. All three tables move with their DDL, RLS policy, indexes, and invariants **unchanged** from `org_membership_lld_5.md` — this is a physical relocation, not a redesign.

**Entity-relationship overview.** Unlike `org_membership_lld_5.md`'s single combined ER diagram, this service's three tables have **no local foreign key to `tenants`** and **no local foreign key from `group_dept_mappings` to a `departments` table** — both of those root entities now live in other services' databases (Core's `tenants`, the Catalog Service's `departments`). What the ER diagram below shows is therefore deliberately sparse: three independent, tenant-scoped configuration tables with no relationships to each other (a group can appear in all three, but no table references another), and two dashed, non-enforced logical relationships to entities this service does not own, annotated with how each is actually enforced (§4.3, §9).

```mermaid
erDiagram
    GROUP_DEPT_ROLE_MAPPINGS {
        uuid id PK
        uuid tenant_id "NOT NULL; logical ref to Core's tenants(id) — no local FK (cross-database, §4.3)"
        text keycloak_group_name "NOT NULL; UNIQUE(tenant_id,keycloak_group_name) (uq_group_dept_role_mapping, GDRM-1)"
        dept_role role_code "ENUM: preparator|reviewer|approver"
        bigint record_version
        timestamptz created_at
        timestamptz updated_at
    }

    GROUP_TENANT_ROLE_MAPPINGS {
        uuid id PK
        uuid tenant_id "NOT NULL; logical ref to Core's tenants(id) — no local FK"
        text keycloak_group_name "NOT NULL; UNIQUE(tenant_id,keycloak_group_name) (uq_group_tenant_role_mapping, GTRM-1)"
        uuid role_id "ADR-0009: UUID from Catalog roles table (§6.5); replaces role_code tenant_role enum; chk_gtrm_no_member removed"
        bigint record_version
        timestamptz created_at
        timestamptz updated_at
    }

    GROUP_DEPT_MAPPINGS {
        uuid id PK
        uuid tenant_id "NOT NULL; logical ref to Core's tenants(id) — no local FK"
        text keycloak_group_name "NOT NULL; part of UNIQUE(tenant_id,keycloak_group_name,department_id) (uq_group_dept_mapping, GDM-1)"
        uuid department_id "logical ref to the Catalog Service's departments(id) — cross-*service*, validated at write time via gm:departments (§6, GM-D3)"
        bigint record_version
        timestamptz created_at
        timestamptz updated_at
    }

    PROCESSED_EVENTS {
        uuid event_id PK "consumer-idempotency ledger for tenant-lifecycle-groupmap-q; not tenant-scoped, no FK (§7.1). uuid, not text — a deliberate, documented departure from the text-shaped convention other IAM consumers use, since this service's event ids are always validated UUIDs before reaching this store"
        text consumer PK
        timestamptz processed_at "8-day retention"
    }
```

**Uniqueness constraints in the ERD**, following `org_membership_lld_5.md`'s own annotation convention (§4 there): each table's domain uniqueness key is noted in its leading unique column's comment above, naming the backing index and invariant. All three tables carry **no `deleted_at`** — they are tenant configuration, not audit-retained membership data (P15-3/P29-3), so their unique constraints are ordinary full `UNIQUE`s, not the partial (`WHERE deleted_at IS NULL`) pattern Core's own soft-deletable tables require.

### 4.1 Extensions and enums

```sql
CREATE EXTENSION IF NOT EXISTS pgcrypto;   -- gen_random_uuid()

-- dept_role and tenant_role are LOCAL copies of Core's own ENUMs (org_membership_lld_5.md §4.1),
-- not shared types across a database boundary — Postgres ENUMs cannot be referenced cross-database.
-- Keeping the value sets byte-identical to Core's is a documentation obligation this LLD carries
-- (§9.4), not something the database itself can enforce across the two schemas.
CREATE TYPE dept_role   AS ENUM ('preparator', 'reviewer', 'approver');
CREATE TYPE tenant_role AS ENUM ('tenant_owner', 'tenant_admin', 'tender_admin', 'member');
  -- *(ADR-0009)* The tenant_role ENUM is **no longer the authority for which tenant-level roles
  -- exist**. group_tenant_role_mappings now stores role_id uuid (migration 0003, §4.2.2), pointing at
  -- the Catalog / Admin Config service's roles table. The ENUM is retained in the schema solely to
  -- keep the down migration of 0003 executable (the column still exists; the ENUM is still valid for
  -- the old role_code column while that column remains). In the running binary, the assignable role
  -- set comes from domain.CatalogRole values fetched via port.RolesCatalogClient and cached under
  -- gm:roles:{tenant} (§6.5, §3.3.5). Platform default roles include tenant_owner, tenant_admin,
  -- tender_admin, director, and managing_director (all with requires_mfa=true for the last two).
  -- 'member' is never assignable via a mapping — domain.CatalogRole.IsAssignable() returns false
  -- for any role whose Name == MemberRoleName (§3.3.5, §5.4); the member UUID is rejected with
  -- 400 INVALID_ROLE the same way the old enum check did.
```

**Cross-database ENUM drift is a real, unenforced risk, stated explicitly rather than left implicit.** If Core ever adds a fourth elevated `tenant_role` value (or `dept_role` gains a fourth rung) without a corresponding migration here, `group_tenant_role_mappings`/`group_dept_role_mappings` would simply be unable to represent a mapping to the new value — a silent capability gap, not a runtime error, until someone tries to `PUT` a mapping using it and gets a Postgres `invalid input value for enum` error. This is tracked as **GM-Q5** (§16) rather than solved with a shared-schema mechanism Postgres does not offer across databases.

**In-repo guard (revision 2.28):** `domain.AllDeptRoles()` returns the authoritative slice for the `dept_role` enum; `domain.DeptRole.Valid()` enumerates the same set in its `switch` statement. `TestDeptRole_ExhaustiveSet` (`internal/core/domain/roles_test.go`) iterates `AllDeptRoles()` and cross-checks against a map of expected string values. Cross-repo detection (Core adding a `dept_role` value this service doesn't know about) still requires manual coordination (GM-Q5).

*(ADR-0009, revision 2.33)* `domain.AllTenantRoles()` and `domain.TenantRole.Valid()` **are removed** — the assignable tenant-role set is no longer a fixed Go slice but a live query against `gm:roles:{tenant}` via `port.RolesCatalogClient`. The drift-detection responsibility for tenant-level roles shifts to the `gm:roles` cache validation path: an unknown or inactive `role_id` from a GM-5 request is rejected with `400 INVALID_ROLE` (§5.4); new platform defaults (`director`, `managing_director`) are seeded by Catalog / Admin Config at startup and require no code change here. `domain.CatalogRole.IsAssignable()` replaces the old `ValidateAssignableTenantRole`/`ParseTenantRole` helpers — it returns `true` for any active role whose `Name != MemberRoleName`.

### 4.2 Tables

#### 4.2.1 `group_dept_role_mappings`

```sql
CREATE TABLE group_dept_role_mappings (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id           uuid NOT NULL,
  keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> ''),
  role_code           dept_role NOT NULL,   -- 'preparator' | 'reviewer' | 'approver'
  record_version      bigint NOT NULL DEFAULT 1,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_group_dept_role_mapping UNIQUE (tenant_id, keycloak_group_name),
  CONSTRAINT group_dept_role_mappings_record_version_positive CHECK (record_version > 0)
);
CREATE INDEX idx_gdrm_tenant ON group_dept_role_mappings (tenant_id);
-- Case-insensitive lookup backing GM-I1's resolution and GM-2's reconcile diff.
CREATE INDEX idx_gdrm_tenant_group_lower
  ON group_dept_role_mappings (tenant_id, lower(keycloak_group_name));
```

`fk_gdrm_tenant` (the FK to `tenants(id)` on `ON DELETE CASCADE`) **cannot** be carried over as a DB FK — `tenants` is Core's table, in Core's database. This is the one genuinely new FK-loss this service introduces (not called out explicitly in ADR-0007, since the ADR's FK-loss discussion focuses on `departments`/`plans`/`tender_acl_entries`'s cross-table references, but it applies identically here and to every tenant-scoped table in this service). Mitigation: tenant-deletion cascade becomes an **explicit event-driven cleanup** — this service subscribes to the same tenant-lifecycle relay Core already emits internally (see §7.1) and hard-deletes its own rows for an offboarded tenant on that signal, rather than relying on a cross-database `ON DELETE CASCADE`.

#### 4.2.2 `group_tenant_role_mappings`

*(ADR-0009, migration 0003 — revision 2.33)* The `role_code tenant_role` column is replaced by `role_id uuid`, removing the dependency on the fixed `tenant_role` ENUM for new writes. The DB-level `chk_gtrm_no_member` CHECK is removed — `member`-UUID rejection is now enforced by `domain.CatalogRole.IsAssignable()` in the service layer. A new `idx_gtrm_tenant_role_id` index covers GM-I1 role-scoped reads. See migration 0003 (§4.4) for the deployment sequence; the `tenant_role` ENUM is retained until the companion cleanup migration (`0004_drop_tenant_role_enum`) is applied.

```sql
-- As of migration 0003 (ADR-0009):
CREATE TABLE group_tenant_role_mappings (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id           uuid NOT NULL,
  keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> ''),
  role_id             uuid NOT NULL,   -- ADR-0009: UUID from Catalog roles table (§6.5)
                                       -- nullable during deployment window (migration 0003 step 1);
                                       -- NOT NULL enforced after backfill (step 3)
  record_version      bigint NOT NULL DEFAULT 1,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_group_tenant_role_mapping UNIQUE (tenant_id, keycloak_group_name),
  -- chk_gtrm_no_member removed (ADR-0009): member-UUID rejection is in domain.CatalogRole.IsAssignable()
  CONSTRAINT group_tenant_role_mappings_record_version_positive CHECK (record_version > 0)
);
CREATE INDEX idx_gtrm_tenant ON group_tenant_role_mappings (tenant_id);
-- Case-insensitive lookup backing GM-I1's resolution and GM-5's reconcile diff.
CREATE INDEX idx_gtrm_tenant_group_lower
  ON group_tenant_role_mappings (tenant_id, lower(keycloak_group_name));
-- ADR-0009 (migration 0003): role-scoped reads for GM-I1 "all groups mapped to role X for tenant T"
-- and GM-6 role-filtered admin queries.
CREATE INDEX idx_gtrm_tenant_role_id
  ON group_tenant_role_mappings (tenant_id, role_id);
```

Same cross-database FK loss as §4.2.1, same mitigation. The `selectTenantRoleMappingsBase` query appends `AND role_id IS NOT NULL` to skip **ghost rows** — rows written by the old binary (pre-migration 0003) during the deployment window that still carry only `role_code` and have a NULL `role_id`. Ghost rows are physically deleted at the start of each `ReplaceMappings` call under the advisory lock, before the reconcile diff is computed, so they do not accumulate beyond the first PUT after deployment.

#### 4.2.3 `group_dept_mappings`

```sql
CREATE TABLE group_dept_mappings (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  tenant_id           uuid NOT NULL,
  keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> ''),
  department_id       uuid NOT NULL,    -- now a cross-*service* reference, not a cross-table FK
  record_version      bigint NOT NULL DEFAULT 1,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_group_dept_mapping UNIQUE (tenant_id, keycloak_group_name, department_id),
  CONSTRAINT group_dept_mappings_record_version_positive CHECK (record_version > 0)
);
CREATE INDEX idx_gdm_tenant ON group_dept_mappings (tenant_id);
-- Case-insensitive lookup backing GM-I1's resolution and GM-4's reconcile diff.
CREATE INDEX idx_gdm_tenant_group_lower
  ON group_dept_mappings (tenant_id, lower(keycloak_group_name));
```

`fk_gdm_department` (the FK to the now-externally-owned `departments(id)`) is the FK ADR-0007 explicitly discusses: **"a genuine new cross-service dependency between the two new services"** (Catalog and Group Mapping). It is replaced by an application-level check against this service's own `gm:departments` cache (§6), sourced from the Catalog Service's `GET /internal/departments` (Document 2 §7.1) — exactly mirroring how Core replaces its own lost `fk_td_department`.

#### 4.2.4 Data ownership summary

| Table | System of record | Read path | Write path | Backward-compat plan |
|---|---|---|---|---|
| `group_dept_role_mappings` | **Group Mapping Service** (was Core) | GM-1 (public), GM-I1 resolution call (internal, for I-10) | GM-2 (`tenant_admin`/`tenant_owner`) | GM-1/GM-2 request/response shapes byte-identical to old P-14/P-15 |
| `group_tenant_role_mappings` | **Group Mapping Service** (was Core) | GM-6 (public GET), GM-I1 | GM-5 (`tenant_admin`/`tenant_owner`) | *(ADR-0009, 2.33)* GM-5 request now carries `role_id` UUID instead of `role_code` string; GM-5/GM-6 responses carry `role_id` + `role_name` + `role_display_name` instead of `role_code`; GM-I1 items carry `role_id` + `role_name`. Backward-compat: callers that matched on `role_code` must switch to `role_name`. |
| `group_dept_mappings` | **Group Mapping Service** (was Core) | GM-3 (public), GM-I1 | GM-4 (`tenant_admin`/`tenant_owner`) | GM-3/GM-4 shapes byte-identical to old P-16/P-17 |
| `pending_audit_entries` *(2.32)* | **platform-audit** (schema owned and versioned by the library; this service adds RLS, grants and roles) | `auditoutbox.Runner` only, as `group_mapping_audit_drainer` | `postgres.Auditor` inside the GM-2/GM-4/GM-5 reconcile and purge-cascade transactions (`group_mapping_app`, `INSERT`); the runner marks/deletes delivered rows | New, no legacy counterpart — replaces the pre-2.32 best-effort AL-5 HTTP call (§7.5) |

### 4.3 Row-Level Security

Ported verbatim from the O&M LLD's §4.3, since this is the one extraction wave where the source data was already RLS-protected and stays that way:

- All three tables run under `ENABLE ROW LEVEL SECURITY` + `FORCE ROW LEVEL SECURITY`, default-deny (`REVOKE ALL FROM PUBLIC`), and a `tenant_isolation` policy keyed on `app.tenant_id` — identical mechanism, new database.

```sql
ALTER TABLE group_dept_role_mappings   ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_tenant_role_mappings ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_dept_mappings        ENABLE ROW LEVEL SECURITY;

ALTER TABLE group_dept_role_mappings   FORCE ROW LEVEL SECURITY;
ALTER TABLE group_tenant_role_mappings FORCE ROW LEVEL SECURITY;
ALTER TABLE group_dept_mappings        FORCE ROW LEVEL SECURITY;

REVOKE ALL ON group_dept_role_mappings   FROM PUBLIC;
REVOKE ALL ON group_tenant_role_mappings FROM PUBLIC;
REVOKE ALL ON group_dept_mappings        FROM PUBLIC;

CREATE POLICY tenant_isolation ON group_dept_role_mappings
  FOR ALL
  USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
-- identical FOR ALL ... USING ... WITH CHECK policy on group_tenant_role_mappings and group_dept_mappings.

-- processed_events is NOT tenant-scoped (operational table) → no RLS,
-- accessed only by the tenant-lifecycle consumer using the service role.

-- (2.32) pending_audit_entries — platform-audit's outbox, created by
-- auditoutbox.ApplySchema; RLS added by 0002_audit_outbox:
ALTER TABLE pending_audit_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE pending_audit_entries FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON pending_audit_entries FOR ALL
  USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
REVOKE ALL ON pending_audit_entries FROM PUBLIC;
GRANT SELECT, INSERT ON pending_audit_entries TO group_mapping_app;
-- the outbox runner's role: NOBYPASSRLS, cross-tenant only through its own policy
GRANT USAGE ON SCHEMA public TO group_mapping_audit_drainer;
GRANT SELECT, INSERT, UPDATE, DELETE ON pending_audit_entries TO group_mapping_audit_drainer;
CREATE POLICY audit_drainer_all ON pending_audit_entries
  FOR ALL TO group_mapping_audit_drainer USING (true) WITH CHECK (true);
```

The `missing_ok = true` flag on `current_setting('app.tenant_id', true)` is the same fail-closed mechanism `iam-lld-user-profile v1.md` §4.3 documents: an unset GUC evaluates to `NULL` on a session's *first* reference to `app.tenant_id`, and `tenant_id = NULL::uuid` is always false, so the policy denies all rows rather than exposing every tenant's rows. **The `NULLIF(..., '')` wrapper is required beyond that base mechanism**, not merely defensive: Postgres registers a session-level placeholder for an unrecognized custom GUC on its first use, defaulting to `''` (empty string) — not `NULL` — for every *later* transaction on that same pooled connection that also forgets to bind it, which is exactly the connection-reuse pattern PgBouncer's transaction pooling mode produces. Without `NULLIF`, that `''` value fails the `::uuid` cast outright (`invalid input syntax for type uuid`, an error, not a fail-closed empty result) rather than comparing as `NULL`. `NULLIF(current_setting(...), '')` normalizes both the never-set and reverted-to-empty cases to `NULL` before the cast, so a missing GUC always fails closed instead of erroring — proven necessary by `TestRLS_NoGUCLeakageAcrossPooledConnection`. This service does not additionally implement a `rls_violation_log`/`rls_check_tenant()` SECURITY DEFINER wrapper the way User Profile does — three small, low-write-volume configuration tables do not carry the same forensic-logging case a user-identity table does, and this is tracked as a deliberate scope reduction (**GM-D8**, §22), not an oversight.

- The `app.tenant_id` GUC is bound **transaction-locally** (`SET LOCAL` semantics) on every checkout, under PgBouncer transaction pooling, exactly mirroring RLS-6's pooled-reuse safety argument — this service reuses `platform-pgcommon`'s `GUCSetFromContext`, not a reimplementation (§3.3.2).
- A missing or malformed GUC yields zero rows on read and permits no writes (RLS-2's fail-closed posture, unchanged).
- Cross-tenant administrative access (if ever needed for support tooling) goes through a `group_mapping_migrator`-equivalent role with `BYPASSRLS`, never the application role.
- *(2.32)* The only runtime cross-tenant reader is platform-audit's outbox runner, as `group_mapping_audit_drainer`: `NOSUPERUSER NOBYPASSRLS` (0002 creates it `NOLOGIN` if absent and refuses a drainer that is, or is a member of, a `SUPERUSER`/`BYPASSRLS` role, and any membership between `group_mapping_audit_drainer` and `group_mapping_app` in either direction; its login password is provisioned out of band like `group_mapping_app`'s), granted only `pending_audit_entries` (`SELECT, INSERT, UPDATE, DELETE` — `INSERT` for the runner's own purge audit entries) and seeing every tenant's rows only through the explicit `audit_drainer_all` policy (platform-audit LLD §4.3 rule 3). No mapping-table grant. No `BYPASSRLS` credential runs in the pods. `postgres.VerifyDrainerRuntime` (`startup_check.go`) runs right after the drainer pool opens, before `NewClient`/`NewRunner`, and refuses to start (`ErrUnsafeDrainerRole`) if the role is SUPERUSER/BYPASSRLS, a member of `group_mapping_app` or of such a role, owns `pending_audit_entries`, or has a privilege on a mapping table or `processed_events`; `auditoutbox.NewRunner` verifies the cross-tenant access. Conversely `VerifyRuntime` refuses an app role that is a member of `group_mapping_audit_drainer` and checks `pending_audit_entries` like the mapping tables (RLS enabled + forced, `tenant_isolation` the only permissive policy, ownership).
- Internal routes (`GM-I1`) are mesh-only, mTLS-authenticated, no external ingress — the same `/internal/*` boundary as every other IAM internal route, and GM-I1 additionally runs under the **target tenant's** `x-tenant-id` GUC (mirroring IAPI-3's "internal routes are trusted for authentication, never exempt from tenant isolation" rule) — Core's I-10 call carries the tenant it is resolving for, and this service's RLS policy still applies to that call exactly as it would to a tenant-facing request.

**Invariant: `tenant_id` is never `NULL` on any of the three tables.** All three declare `tenant_id uuid NOT NULL`, mirroring `iam-lld-user-profile v1.md` §4.3's identical invariant and for the identical reason: a nullable `tenant_id` would make `tenant_id = app_tenant` evaluate to `NULL` rather than `false` on a mismatched row, which Postgres still treats as "does not satisfy `USING`" (so RLS stays fail-closed) but which would mask a data-integrity bug — an INSERT that somehow produced a `NULL` tenant should be rejected at the column level, not silently hidden by RLS.

### 4.4 Migrations

Migrations live in `internal/adapter/outbound/postgres/migrations/` and are embedded into the binary (`//go:embed migrations/*.sql`), applied **in-process at startup** via `platform-pgcommon`'s `pkg/migrate.Runner` (`postgres.RunMigrations`, called from `cmd/group-mapping/main.go` **before** `pgcommon.NewPool` opens the runtime app pool) — matching `iam-user-profile`'s and `iam-org-membership`'s own wiring exactly (revision 2.11; §3.3.2 previously documented this as a deliberate gap, reversed here). This ordering is load-bearing, not incidental (revision 2.14): the migration itself creates the runtime `group_mapping_app` role from scratch (`CREATE ROLE ... IF NOT EXISTS`), and `pgcommon.NewPool` eagerly `Ping()`s the pool it opens before returning — opening the app pool first would fail every time on a genuinely fresh database, since the role it authenticates as wouldn't exist yet. **Revision 2.20:** in the Helm deployment, migrations run in a `pre-install,pre-upgrade` hook Job (`templates/migration-job.yaml`) that runs this same binary with `MIGRATE_ONLY=true` (apply, then exit) and is the only workload holding `MIGRATION_DATABASE_URL`; the app pods set `RUN_MIGRATIONS=false` and skip the startup step. Local dev and tests keep the in-process path (`RUN_MIGRATIONS` defaults to `true`). There is no external `golang-migrate/migrate` CLI step, no `docker-compose.yml` `migrate` service, and no `Makefile` `migrate-up`/`migrate-down` targets. `pgcommon.MigrationDSNFromEnv()` resolves `MIGRATION_DATABASE_URL`, which `loadConfig` requires whenever `MIGRATE_ONLY` or `RUN_MIGRATIONS` is true — there is no fallback to `DATABASE_URL`/`PG_*` (revision 2.25 corrects the earlier `dsn.go` description; that file no longer exists). It must bypass PgBouncer (the runner's advisory lock is session-scoped) and point at a role with DDL privileges, never the runtime `group_mapping_app` role. The runner's tracking table is `pgcommon_migrations`, an isolated table of its own — never `schema_migrations` — and it sets a 30s `lock_timeout` on the advisory lock so two pods starting simultaneously during a rolling deploy serialize rather than double-apply. The full base schema — enums, the `touch_row()` trigger function, all three mapping tables with their RLS policies and indexes, and the `group_mapping_app` role grants (including on `processed_events`, which platform-events' `inbox.ApplySchema` creates and owns, applied by `RunMigrations` before `0001_init` under its own `inbox_migrations` tracking table) — ships in `0001_init` (revision 2.8: squashed from seven incremental steps, since this service has never been deployed and there is no environment holding partial history to preserve); *(2.32)* `RunMigrations` applies platform-audit's `auditoutbox.ApplySchema` (`pending_audit_entries`, tracked in `platform_audit_schema_migrations`, never vendored) after the inbox schema and before this service's migrations, and `0002_audit_outbox` adds what the library leaves to the adopter; *(2.33, ADR-0009)* `0003_dynamic_tenant_roles` adds the `role_id uuid` column and `idx_gtrm_tenant_role_id` index to `group_tenant_role_mappings` — it must be applied **before** deploying the new binary (see migration 0003 table row for the full deployment sequence; `VerifyRuntime` enforces this at startup). There is no legacy-schema baggage to migrate away from, since these tables' DDL is a byte-for-byte carry-over from `org_membership_lld_5.md` (§4.2), not a redesign.

| # | Name | Purpose |
|---|---|---|
| 0001 | `init` | `dept_role`/`tenant_role` enums (§4.1); the `touch_row()` trigger function (§4.5); `group_dept_role_mappings`, `group_tenant_role_mappings`, `group_dept_mappings` — each with its indexes, touch trigger, `ENABLE`/`FORCE ROW LEVEL SECURITY`, `REVOKE ALL FROM PUBLIC`, and the fail-closed `tenant_isolation` policy using `NULLIF(...,'')::uuid` (§4.3); grants on `processed_events`, the offboarding consumer's idempotency ledger (created by platform-events' `inbox.ApplySchema` before this migration; explicitly **not** RLS-protected, composite PK `(event_id, consumer)`, §7.1); and the runtime role `group_mapping_app` (`NOBYPASSRLS`), granted `SELECT, INSERT, UPDATE, DELETE` on all four tables — never `BYPASSRLS` (§4.3's standing invariant) |
| 0002 | `audit_outbox` *(2.32)* | RLS for platform-audit's `pending_audit_entries` (fails with `RAISE EXCEPTION` if `auditoutbox.ApplySchema` has not created it): `ENABLE`/`FORCE ROW LEVEL SECURITY`, `tenant_isolation` (same `NULLIF` expression; plain tenant `WITH CHECK` — this service writes no platform-wide entries), `REVOKE ALL FROM PUBLIC`; `group_mapping_app` `SELECT, INSERT`; role `group_mapping_audit_drainer` (`NOLOGIN NOSUPERUSER NOBYPASSRLS`, created if absent; the migration refuses a drainer that is, or is a member of, a `SUPERUSER`/`BYPASSRLS` role, and any membership between `group_mapping_audit_drainer` and `group_mapping_app` in either direction) with `USAGE` on `public`, `SELECT, INSERT, UPDATE, DELETE` and the `audit_drainer_all` policy (§4.3). The down migration drops the policies and grants only — RLS stays `ENABLE` + `FORCE`d, so the table fails closed — and drops neither the table (the library's) nor the role |
| 0003 | `dynamic_tenant_roles` *(2.33, ADR-0009)* | **Non-blocking, requires a deployment sequence (see migration header comments).** Step 1: `ALTER TABLE group_tenant_role_mappings ADD COLUMN IF NOT EXISTS role_id uuid` (nullable — existing rows keep `role_code`, get `role_id` populated by backfill before NOT NULL is enforced). Step 2: `CREATE INDEX IF NOT EXISTS idx_gtrm_tenant_role_id ON group_tenant_role_mappings (tenant_id, role_id)`. Step 3 (run after backfill, as a manual statement or follow-on migration): `ALTER TABLE group_tenant_role_mappings ALTER COLUMN role_id SET NOT NULL`. The companion cleanup migration `0004_drop_tenant_role_enum` (not yet applied — pending full backfill confirmation) will drop the `role_code` column and the `tenant_role` ENUM. No new GRANT is needed — the existing `group_mapping_app` `SELECT, INSERT, UPDATE, DELETE` grant on `group_tenant_role_mappings` already covers `role_id`. `VerifyRuntime` (`startup_check.go`) rejects a binary that starts against a database where `group_tenant_role_mappings` has no `role_id` column — running this migration before deploy is a hard gate. RLS policies are unchanged (`role_id` is a plain data column; the `USING`/`WITH CHECK` expression still depends only on `tenant_id = app.tenant_id`). The down migration reverses step 1 and step 2 (`DROP INDEX`, `ALTER TABLE ... DROP COLUMN role_id`) but does not recreate `chk_gtrm_no_member`. |

**RLS safety during migrations**, mirroring `iam-lld-user-profile v1.md` §4.4: `FORCE ROW LEVEL SECURITY` overrides ownership bypass, so the migrator role would otherwise be blocked by its own policies on any migration step that needs to read across tenants (e.g. the one-time export/replication load described in §19 step 1). The migrator role is therefore granted `BYPASSRLS` explicitly and narrowly:

```sql
-- Granted only to the migrator role, never to the application role.
ALTER ROLE group_mapping_migrator BYPASSRLS;
```

**CI verification** (mirroring MIG-4/MIG-5 and `iam-lld-user-profile v1.md` §4.4's post-migration check verbatim): every migration to this service's schema is checked for `rowsecurity = true AND forcerls = true` on all three tables, and the application DB role is checked for the *absence* of `BYPASSRLS`:

```sql
-- CI verification: fails if the app role has BYPASSRLS or if RLS is disabled on any table.
SELECT rolname, rolbypassrls FROM pg_roles
WHERE rolname = 'group_mapping_app' AND rolbypassrls = true;
-- must return 0 rows

SELECT tablename, rowsecurity, forcerls FROM pg_tables
WHERE schemaname = 'public'
  AND tablename IN ('group_dept_role_mappings','group_tenant_role_mappings','group_dept_mappings')
  AND (rowsecurity = false OR forcerls = false);
-- must return 0 rows
```

If either query returns rows the migration pipeline fails and the deploy is blocked. The canonical RLS integration-test suite these checks feed is given in full in §14.5.

### 4.5 Triggers — `updated_at` and optimistic-lock version

`updated_at` and `record_version` are maintained by the database, not by application code, so every write path — including a rare direct/operator `UPDATE` — keeps them correct, mirroring `iam-lld-user-profile v1.md` §4.5's `touch_row()` pattern exactly. This is new content as of this revision: the three tables' DDL (§4.2) has declared these columns since v1.0, but no trigger enforcing them had been written down until now.

```sql
CREATE OR REPLACE FUNCTION touch_row() RETURNS trigger AS $$
BEGIN
  NEW.updated_at := now();
  NEW.record_version := OLD.record_version + 1;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- WHEN guard: skip no-op UPDATEs entirely (no updated_at move, no version bump) —
-- relevant here because GM-2/GM-4/GM-5's full-replacement reconcile (§5.4) issues an
-- upsert for every row present in the request body, including rows whose values are
-- unchanged from the prior call; without this guard every reconcile would churn
-- every unchanged row's updated_at/record_version, which is misleading in audit logs.
CREATE TRIGGER trg_touch_gdrm BEFORE UPDATE ON group_dept_role_mappings
  FOR EACH ROW WHEN (OLD.* IS DISTINCT FROM NEW.*) EXECUTE FUNCTION touch_row();
CREATE TRIGGER trg_touch_gtrm BEFORE UPDATE ON group_tenant_role_mappings
  FOR EACH ROW WHEN (OLD.* IS DISTINCT FROM NEW.*) EXECUTE FUNCTION touch_row();
CREATE TRIGGER trg_touch_gdm  BEFORE UPDATE ON group_dept_mappings
  FOR EACH ROW WHEN (OLD.* IS DISTINCT FROM NEW.*) EXECUTE FUNCTION touch_row();
```

As noted in §11.2/§17, `record_version` is **not** a client-supplied concurrency token for this service's writes — GM-2/GM-4/GM-5 are full-replacement reconciles, not single-row `PATCH`es gated by a caller-provided version (§9.1). The trigger's role here is purely to keep the column correct for audit/observability purposes, not to back an optimistic-lock check the API contract never asks for.

---

## 5. API Contract

### 5.1 Conventions

Identical to every sibling service (`org_membership_lld_5.md` §5.1, `iam-lld-user-profile v1.md` §5.1): JSON request/response bodies, RFC 9457 Problem Details (`application/problem+json`) for every non-2xx (§17), UUIDs as lowercase-hyphenated strings, timestamps as RFC 3339 in UTC. GM-2/GM-4/GM-5 share one shape family — `{ "mappings": [ {...} ] }` — a **full-replacement reconcile**: the body is the tenant's entire desired mapping set for that table, not an incremental patch (§9.2). GM-1/GM-3/GM-6 return the mirror-image read shape, `{ "mappings": [ {...} ] }`, with the same per-row fields. GM-I1 is the one endpoint with a distinct shape, since it resolves *across* all three tables for a caller-supplied group set rather than reading one table for a tenant (§8.1).

### 5.2 Authorization rules per route

| Route | Roles | Enforcement |
|---|---|---|
| GM-1, GM-3, GM-6 (`GET .../group-mappings/*`) | `tenant_admin`, `tenant_owner` | `rc.Roles` check in the handler, mirroring §3.3.1's stated non-use of the `gincommon` RBAC layer, **and** `rc.TenantID` must equal the `:id` path parameter (**GM-D9**, §22; amended 2.1 — see revision history) |
| GM-2, GM-4, GM-5 (`PUT .../group-mappings/*`) | `tenant_admin`, `tenant_owner` | Same mechanism, including the `rc.TenantID` == `:id` check; write additionally gated by RLS's `WITH CHECK` on the target tenant (§4.3). GM-5 also enforces the ownership rule below |
| GM-I1 (`POST /internal/tenants/:id/group-resolution`) | mesh-only, mTLS | No JWT/role check at all, and **no** `rc.TenantID` comparison — trust boundary is the service mesh itself, identically to every other `/internal/*` route in this stack (§10.2); RLS still applies under the target tenant's GUC (§4.3) |

**Ownership rule (revision 2.21; updated ADR-0009 2.33).** Group-to-role mappings follow the same authorization rules as direct role assignments: only an existing `tenant_owner` may grant, change, or remove the `tenant_owner` role. A `tenant_owner` may map groups to any assignable role; a `tenant_admin` may manage `tenant_admin` or `tender_admin` and may not touch `tenant_owner` (`member` is never assignable via a mapping). Because GM-5 is a full replacement, "may not touch" is enforced as: a non-owner's desired state must contain exactly the same `tenant_owner` mappings (by group name) as the current state — adding one would let a `tenant_admin` map a group it belongs to onto `tenant_owner` and become owner at its next login; omitting or re-roling one would strip an owner. `domain.CheckOwnerMappingsUnchanged` runs inside the reconcile transaction, after the advisory lock (§9.1), against the locked current rows; it compares by `RoleID` (UUID), not by `RoleName`, because `RoleName` is never stored in the DB column (`role_id` is the only persisted field) and would be `""` for every row fetched from Postgres — using `RoleName` would make `ownerGroups(current)` always return nil, letting any non-owner silently delete all owner group mappings (security-critical, see `authorization.go` comment). The owner `RoleID` is resolved from `gm:roles` via `lookupOwnerRoleID` before the lock is taken; for `tenant_owner` actors the lookup is skipped entirely. A violation aborts with `403 role_assignment_forbidden` and changes nothing. Ownership transfer beyond that is a `tenant_owner` action (or a dedicated transfer workflow owned elsewhere).

There is no route in this service reachable by a plain `member` — every public endpoint is tenant-admin-tier configuration, consistent with §2.1's framing that this is administrative tooling, not a user-facing surface.

**GM-D9 (2.1 amendment):** the role check alone does not stop a `tenant_admin` for tenant A from acting on tenant B's mappings — nothing before this amendment compared the caller's *own* tenant to the tenant named in the URL. RLS enforces isolation once it is given a tenant id, but it has no way to know whether that id legitimately belongs to the caller; that verification has to happen in the application layer, before the GUC is ever bound. GM-1..GM-6 now require `rc.TenantID` (the gateway-verified `x-tenant-id`) to equal `:id`, denying with `403 forbidden` on a mismatch — the same status and code as a role failure, so the response never discloses which check failed. GM-I1 is deliberately excluded: it has no per-caller "own tenant" concept (§10.2's mesh trust boundary), so there is nothing to compare.

### 5.3 Endpoint catalogue

| ID (new) | Old ID | Method & path | Auth | Cached | Notes |
|---|---|---|---|---|---|
| GM-1 | P-14 | `GET /api/v1/tenants/:id/group-mappings/department-roles` | `tenant_admin`/`tenant_owner` | Yes — `gm:mappings:{tenant}:local`, 120 s (§6) | Unchanged |
| GM-2 | P-15 | `PUT /api/v1/tenants/:id/group-mappings/department-roles` | `tenant_admin`/`tenant_owner` | No (write; invalidates the key above post-commit) | Unchanged — full-replacement reconcile (P15-1..P15-5 invariants transfer verbatim) |
| GM-3 | P-16 | `GET /api/v1/tenants/:id/group-mappings/departments` | `tenant_admin`/`tenant_owner` | Yes — same key | Unchanged |
| GM-4 | P-17 | `PUT /api/v1/tenants/:id/group-mappings/departments` | `tenant_admin`/`tenant_owner` | No (write; also reads `gm:departments` for catalog validation, §6) | Unchanged — same full-replacement model |
| GM-5 | P-29 | `PUT /api/v1/tenants/:id/group-mappings/tenant-roles` | `tenant_admin`/`tenant_owner` | No (write) | *(ADR-0009, 2.33)* Request body now carries `role_id` UUID (from Catalog) instead of `role_code` string. `role_id` resolving to the `member` role name is rejected with `400 INVALID_ROLE`. Catalog unreachable on a cold `gm:roles` cache → `503 CATALOG_SERVICE_UNAVAILABLE`. Response carries `role_id` + `role_name` + `role_display_name` (§5.4). |
| GM-6 | *(new)* | `GET /api/v1/tenants/:id/group-mappings/tenant-roles` | `tenant_admin`/`tenant_owner` | Yes — same key | Closes the P-15/P-17-vs-P-29 asymmetry (ADR-0007 Action Item 2). *(ADR-0009, 2.33)* Response shape matches GM-5's response: each item carries `role_id` UUID + `role_name` + `role_display_name` instead of `role_code`. |
| GM-I1 | *(new)* | `POST /internal/tenants/:id/group-resolution` | mesh-only (Core, I-10 caller) | **No — always a live read** (GM-D3, §6.2) | Consolidated resolution call — see §8.1. Served **only** on its own listener, `INTERNAL_HTTP_PORT` (default `8081`, `router.InternalHandler()`); `HTTP_PORT` never routes `/internal/*` (§10.2) |

**Infrastructure and documentation routes.** Unauthenticated, and deliberately not given a GM-ID — they carry no tenant-admin business semantics, but a reader auditing every route this service exposes should find them here, not only in `router.go`:

| Method & path | Purpose | Notes |
|---|---|---|
| `GET /healthz` | Liveness | `200`; never inspects an external dependency. *(2.32)* `503` only while platform-audit's outbox runner is stalled (§11.4) |
| `GET /readyz` | Readiness | `503` only if Postgres fails; Valkey/Catalog reported `"degraded"` without failing readiness (2 s budget, §11.4) |
| `GET /metrics` | Prometheus exposition | Separate port, `METRICS_PORT` (§12) |
| `GET /`, `GET /docs` | Docs landing page | Gated by `DocsConfig` (§12) — always on outside production; off by default in production unless `DOCS_ENABLED=true` |
| `GET /swagger/*any` | Interactive Swagger UI | Generated from handler annotations (`make swag`); the sole REST API doc surface — no hand-maintained OpenAPI spec (§3) |
| `GET /asyncapi` | Browsable AsyncAPI catalog | Published/Consumed sections (§7.3); only Consumed has content today |
| `GET /asyncapi.yaml` | Raw AsyncAPI 3.0 spec | Serves the compiled-in `api.AsyncAPISpec` (§3, `api/embed.go`), never a disk read |

### 5.4 Key endpoint specifications

#### GM-I1 — `POST /internal/tenants/:id/group-resolution`

Replaces the three independent local `SELECT`s I-10 used to issue against Core's own Postgres with a single call. Detailed in full, including the sequence diagram, in §8.1. Request/response shapes:

```jsonc
// Request
POST /internal/tenants/{tenant_id}/group-resolution
{ "groups": ["senior-engineers", "Tender-Admins"] }

// Response (ADR-0009, 2.33: tenant_role_mappings items carry role_id UUID + role_name instead of role_code)
{
  "dept_mappings":        [ { "keycloak_group_name": "senior-engineers", "department_id": "engr-uuid" } ],
  "dept_role_mappings":   [ { "keycloak_group_name": "senior-engineers", "role_code": "reviewer" } ],
  "tenant_role_mappings": [ { "keycloak_group_name": "Tender-Admins", "role_id": "<uuid-from-catalog>", "role_name": "tender_admin" } ]
}
```

A pure, side-effect-free read across all three tables for the given group set. Empty arrays are returned for any dimension with no match (never `null`, mirroring I8-4's normalization convention elsewhere in this stack).

#### GM-2 — `PUT /api/v1/tenants/:id/group-mappings/department-roles`

```jsonc
{ "mappings": [ { "keycloak_group_name": "senior-engineers", "role_code": "reviewer" } ] }
```

**Invariants** *(GM-4, against `group_dept_mappings`, and GM-5, against `group_tenant_role_mappings`, follow the identical model — restated per-table only where they diverge)*:

| # | Invariant |
|---|---|
| P15-1 | `PUT` is a **full-replacement reconcile**: after a successful call the tenant's `group_dept_role_mappings` **exactly match the request body** — no more, no less. |
| P15-2 | Mappings **present** in the request are **inserted or updated** by `(tenant_id, keycloak_group_name)` (upsert; GDRM-1 keeps one role per group). |
| P15-3 | Mappings **absent** from the request are **physically deleted** (`DELETE`) — `group_dept_role_mappings` has no `deleted_at` (it is configuration, not audit-retained). |
| P15-4 | Changes affect **future JIT provisioning only** and do **not** modify existing `dept_memberships` (GDRM-4). Re-running JIT for a user is what re-derives memberships from the new mapping set. |
| P15-5 | **No integration event is published** — the change is tenant-local configuration, persisted and **audit-logged locally** (§7.2). |

#### GM-4 — `PUT /api/v1/tenants/:id/group-mappings/departments`

Structurally identical to GM-2 against `group_dept_mappings`, plus one addition: every `department_id` in the request body is checked against this service's `gm:departments` cache (§6, GM-D3) before the reconcile commits. A `department_id` absent from the cache (or marked inactive) is rejected with `422 department_not_in_catalog` (§17); if the Catalog Service is unreachable and the cache is cold, the write fails closed with `503 catalog_service_unavailable` rather than accepting an unverifiable reference (§9.3).

#### GM-5 — `PUT /api/v1/tenants/:id/group-mappings/tenant-roles`

*(ADR-0009, 2.33)* The request body now carries `role_id` (UUID from the Catalog roles feed) instead of `role_code` (fixed enum string):

```jsonc
// ADR-0009: role_id replaces role_code
{ "mappings": [ { "keycloak_group_name": "Tender-Admins", "role_id": "<uuid-from-catalog>" } ] }
```

The response (and GM-6's response) carries `role_id` + `role_name` + `role_display_name`:

```jsonc
{ "mappings": [ {
    "keycloak_group_name": "Tender-Admins",
    "role_id":             "<uuid-from-catalog>",
    "role_name":           "tender_admin",
    "role_display_name":   "Tender Admin"
} ] }
```

**Validation (ADR-0009):** Each `role_id` is validated against the `gm:roles:{tenant}` cache (§6.5) via `port.RolesCatalogClient.ValidateRoles`. A `role_id` resolving to the `member` role name is rejected with `400 INVALID_ROLE` (`domain.CatalogRole.IsAssignable()` returns false for `member`; the same rule that `chk_gtrm_no_member` enforced at the DB level). An unknown or inactive `role_id` is rejected with `400 INVALID_ROLE`. If the Catalog Service is unreachable and `gm:roles` is cold, the write fails closed with `503 CATALOG_SERVICE_UNAVAILABLE`. Before the reconcile lock is taken, `lookupOwnerRoleID` resolves the `tenant_owner` role UUID from `gm:roles` so `CheckOwnerMappingsUnchanged` (§5.2) can compare by `RoleID` (UUID) rather than by name — which is essential because `RoleName` is never stored in the DB column (only `role_id` is) and would be `""` for every row fetched from Postgres.

| # | Invariant |
|---|---|
| P29-1..3 | Full-replacement reconcile, upsert-present/delete-absent, no `deleted_at` — identical to P15-1..3. |
| P29-4 | Changing or removing a mapping here **never revokes** an already-granted `tenant_roles` row (GTRM-4) — it only changes how *future* JIT logins resolve. To remove a role a user already holds, use **P-28** (explicit admin action in Core), matching this LLD's established passive-trigger philosophy. |
| P29-5 | **A `role_id` resolving to the `member` role is rejected** (`400 INVALID_ROLE`); **no integration event is published** for the mapping change itself — any `tenant_roles` grant a *subsequent* JIT login produces still emits `TenantRoleGranted` normally (TR-4, GTRM-4), and that event belongs to the grant, not to this configuration change. |

#### GM-1 / GM-3 / GM-6 — the three `GET` mirrors

Each returns `{ "mappings": [...] }` for its table, filtered to the caller's tenant by RLS (§4.3), optionally served from `gm:mappings:{tenant}:local` (§6). No request body; no pagination — mapping-set sizes are bounded by a tenant's realistic Keycloak group count, not expected to require it.

### 5.5 Status codes

Standard semantics across all endpoints (shared with every sibling service via RFC 9457 Problem Details, `Content-Type: application/problem+json`), including `404`/`405` (revision 2.21 removed the earlier plain-text `405` exception). The full error-code vocabulary is in §17.

| Code | Meaning | Representative triggers in this service |
|---|---|---|
| 200 | OK | Every successful GM-1/3/6 read and GM-I1 resolution call |
| 400 | Bad request | Malformed/empty body or a failed `binding:` tag (`VALIDATION_FAILED`, `gincommon.ShouldBindJSON`); a malformed `:id` or an invalid field value (`INVALID_REQUEST`); GM-5's `role_id` resolving to `member` or an unknown/inactive role (`INVALID_ROLE`, ADR-0009) |
| 413 | Payload too large | A request body over the 1 MiB cap (`maxBodySize` wraps POST/PUT/PATCH bodies in `http.MaxBytesReader`; `gincommon.ShouldBindJSON` maps the `*http.MaxBytesError` to `PAYLOAD_TOO_LARGE`, revision 2.31) |
| 401 | Unauthorized | GM-1..GM-6: no `RequestContext` resolvable (gateway didn't set `x-user-id`/`x-tenant-id`, or `gincommon.ProtectedMiddlewares`'s own `RequireAuth` already rejected the request before this service's checks even run), **or** (GM-D9) `x-tenant-id` is not a valid UUID — treated as a gateway misconfiguration, denied rather than guessed at, not a `403` |
| 403 | Forbidden | GM-1..GM-6: caller lacks `tenant_admin`/`tenant_owner`, **or** (GM-D9) `rc.TenantID` does not equal the `:id` path parameter — `requireOwnTenant` rejects the mismatch before RLS ever binds a GUC, returning the identical `403 FORBIDDEN` a role failure would, so the response never discloses which check failed |
| 404 | Not found | An unknown route (`NOT_FOUND`, `engine.NoRoute`) |
| 405 | Method not allowed | Any registered path called with an unsupported HTTP verb (e.g. `DELETE` on `/department-roles`) — `engine.HandleMethodNotAllowed = true` with an `engine.NoMethod` handler writing the standard envelope (`METHOD_NOT_ALLOWED`) |
| 409 | Conflict | GM-2/GM-4/GM-5: a concurrent reconcile for the same tenant+table held the advisory lock past `lock_timeout`, or a residual `23505` / retry-exhausted deadlock or serialization failure (`MAPPING_CONFLICT`, §9.1) |
| 415 | Unsupported media type | GM-2/GM-4/GM-5/GM-I1: a POST/PUT/PATCH request with a non-empty body whose `Content-Type` isn't `application/json` (`UNSUPPORTED_MEDIA_TYPE`) — `ShouldBindJSON` alone never checks `Content-Type`, so this is enforced by a dedicated `requireJSONContentType` middleware |
| 422 | Unprocessable | GM-4's `DEPARTMENT_NOT_IN_CATALOG` |
| 499 | Client closed request | The caller canceled the request (`CLIENT_CLOSED_REQUEST`, `respondDomainError`) — logged at debug, no 500 and no error span |
| 500 | Internal server error | An unclassified failure falls through to `INTERNAL_ERROR` (§17), logged with its cause and recorded on the span |
| 503 | Unavailable | `CATALOG_SERVICE_UNAVAILABLE` (GM-4: the Catalog Service is unreachable and `gm:departments` is cold; GM-5 *(ADR-0009)*: the Catalog Service is unreachable and `gm:roles` is cold — §9.3); `DB_UNAVAILABLE` (Postgres connectivity/resource failure or closed pool, §3.3.2); `REQUEST_TIMEOUT` (`statement_timeout` cancellation or an expired request deadline); and `/readyz` when Postgres fails (§11.4) |

---

## 6. Caching Design

| Key | Owner | Value | TTL | Invalidated by |
|---|---|---|---|---|
| `om:grm:{tenant}` | **Core** (unchanged name, new source) | group→department-role mappings | 600 s (unchanged) | none actively pushed; TTL self-heals |
| `om:gdm:{tenant}` | **Core** (unchanged name, new source) | group→department mappings | 600 s (unchanged) | same |
| `om:gtrm:{tenant}` | **Core** (**new** — closes a gap, §22 GM-D4) | group→tenant-role mappings | 600 s | same |
| `gm:departments` | **Group Mapping Service** (new, local) | department catalog, sourced from Catalog Service | 600 s | TTL expiry + explicit delete by `CatalogConsumer` on `DepartmentCatalogChanged` (GM-OMA-12) |
| `gm:roles:{tenant_id}` | **Group Mapping Service** (local, **new** — ADR-0009, 2.33) | assignable roles for the tenant (platform defaults + custom), sourced from Catalog Service CAT-I3; tenant_id `uuid.Nil` for the platform-default-only key | 600 s | TTL expiry + explicit delete by `RolesConsumer` on `RoleCatalogChanged` (§7.1, §6.5) |
| `gm:mappings:{tenant}:local` | **Group Mapping Service** (local, optional read-path optimization) | this service's own three mapping tables for GM-1/GM-3/GM-6 reads | 120 s | any GM-2/GM-4/GM-5 write for the tenant |

### 6.1 Keys, values, TTLs

The table above is exhaustive for this service. Two of the six keys (`om:grm`, `om:gdm`) are owned and populated by **Core**, not this service — they are listed here because this service is the origin their cache-miss path calls into (§8.1), and a reader auditing this service's cache footprint needs to see the full picture, not just the keys this service's own Valkey instance holds.

### 6.2 Resolution and local-read algorithm

For GM-I1: a pure `SELECT` across all three tables for the caller-supplied group set — no write, and no `gm:departments` interaction of any kind. Department validity against `gm:departments` is a **write-time-only** check, enforced exclusively on GM-4 (§5.4, §9.2, GM-D3); GM-I1 returns whatever `group_dept_mappings` rows already exist without re-validating each `department_id` against the Catalog Service on every resolution call — re-checking on read would be both redundant (GM-4 already rejected any invalid reference at write time) and a latency cost this service's ≤50 ms p99 budget (§11.1) can't afford. For GM-1/GM-3/GM-6: check `gm:mappings:{tenant}:local` first; on a miss, read Postgres (RLS-scoped to the caller's tenant) and populate the key with a 120 s TTL.

### 6.3 Invalidation

`gm:mappings:{tenant}:local` is invalidated (replaced by a 15 s `__invalidated__` fence, with population via `SET NX`, so a slow pre-write reader cannot re-poison it — revision 2.20/2.21) by any successful GM-2/GM-4/GM-5 write for that tenant, so a tenant admin's own subsequent `GET` never observes a stale pre-write value. `gm:departments` has two invalidation paths: (1) **TTL expiry** (600s, always active) and (2) **explicit delete** by `CatalogConsumer.Handle` on a `DepartmentCatalogChanged` event from `catalog-groupmap-q` when `CATALOG_SQS_QUEUE_URL` is set (`cache.InvalidateDepartments`, `port/cache.go`) — the invalidation fails-safe: a Valkey error is logged as a warning and the 600s TTL self-heals (GM-OMA-12 fix). `gm:roles:{tenant_id}` likewise has two paths: (1) **TTL expiry** (600s) and (2) **explicit delete** by `RolesConsumer.Handle` on a `RoleCatalogChanged` event from `catalog-groupmap-roles-q` when `CATALOG_ROLES_SQS_QUEUE_URL` is set (`cache.InvalidateRoles`, §6.5) — a Valkey error is logged as a warning and the 600s TTL self-heals. For platform-default role changes (`tenant_id IS NULL` in the event payload), `InvalidateRoles` is called with `uuid.Nil` as the key sentinel; tenant-custom role changes carry a `tenant_id` and evict that tenant's key. `om:grm`/`om:gdm`/`om:gtrm` are Core's own keys and are outside this service's invalidation authority; this service cannot push an eviction into Core's Valkey instance (§24.C.2 documents the manual-evict runbook for the one case this matters operationally).

### 6.4 Cache failure mode

**Cache-miss gap closed.** The O&M LLD's cache table documents `om:grm` and `om:gdm` but has no corresponding entry for `group_tenant_role_mappings`, even though the JIT flow (§8.2) issues a third `SELECT` against it on every resolution — meaning, as originally written, that third lookup was hitting Postgres on **every** JIT login, not just on a cache miss. This decomposition closes that latent gap by adding `om:gtrm` as a proper cache key with the same 600 s TTL and self-healing posture as its two siblings.

**Stale-if-error fallback:** same pattern as Document 2 §8 — Core additionally holds a 24 h `om:grm:stale`/`om:gdm:stale`/`om:gtrm:stale` snapshot, served only when the primary key is expired *and* GM-I1's live call fails, so a Group Mapping Service outage degrades a JIT login to "resolve against the last known mapping set" rather than "fail the provisioning step outright" (§9.3, §9.5).

### 6.5 `gm:roles:{tenant_id}` — tenant roles cache *(ADR-0009, 2.33)*

**Purpose.** GM-5 writes must validate every `role_id` in the request against the set of roles that exist and are assignable for the tenant. Rather than calling the Catalog Service (CAT-I3) on every PUT, `port.RolesCatalogClient` wraps a cache-aside layer backed by this key. The cache serves both platform defaults (`tenant_id IS NULL` in the Catalog — cached under `gm:roles:<nil UUID>` key sentinel) and tenant-custom roles (cached under `gm:roles:<tenant UUID>`).

**Key structure:** `gm:roles:{tenant_id}` where `tenant_id` is the standard UUID form. Platform default roles use `gm:roles:00000000-0000-0000-0000-000000000000` (the `uuid.Nil` sentinel), since they are not tenant-scoped. A GM-5 write fetches both the nil-UUID key (platform defaults) and the tenant's own key, merging the two lists before validation.

**Value:** a JSON-serialized `[]domain.CatalogRole` slice, each item carrying `id`, `name`, `display_name`, `tenant_id` (null for platform defaults), `requires_mfa`, and `is_active`. The slice is sourced from CAT-I3 (`GET /api/v1/internal/roles?tenant_id={tenant}`) on a cache miss.

**TTL:** 600s, same posture as `gm:departments`. A role retirement that lands while `gm:roles` is warm means GM-5 could accept the retired role's UUID for up to 600s — mitigated by `RolesConsumer`'s explicit eviction on `RoleCatalogChanged`.

**Fail-closed:** if the Catalog Service is unreachable on a cache miss, `port.RolesCatalogClient.ValidateRoles` returns `domain.ErrCatalogUnavailable` and GM-5 responds `503 CATALOG_SERVICE_UNAVAILABLE`. A warm cache allows the write to proceed even during a Catalog outage, since the validity answer is already available. This is the same asymmetry as `gm:departments`/GM-4 (§6.4, GM-D3).

**`lookupOwnerRoleID`:** before the reconcile lock is taken for a non-owner actor, `GroupMappingService.lookupOwnerRoleID` calls `port.RolesCatalogClient.GetRoles` and finds the role whose `name == domain.TenantOwnerRoleName`. Its UUID is passed to `domain.CheckOwnerMappingsUnchanged`, which compares current and desired owner-group mappings by `RoleID` (UUID) — not by `RoleName`, which is never stored in the DB and would be `""` on every row fetched from Postgres. For `tenant_owner` actors the lookup is skipped entirely (they may freely manage owner mappings), so a Catalog unavailability never blocks an owner's PUT.

**New platform default roles (ADR-0009):** `director` and `managing_director` are seeded by Catalog / Admin Config at startup alongside `tenant_owner`, `tenant_admin`, and `tender_admin`. Both have `requires_mfa=true`. They appear in `GetRoles` responses and in the `gm:roles` cache with no code change required in this service — the dynamic design means new platform roles are automatically validated as assignable once they exist in the Catalog.

---

## 7. Event Architecture

This is the one new service in the decomposition with a genuine (if narrow) inbound event-driven dependency — the tenant-offboarding cascade cleanup (§4.2.1, §8.4) — so, unlike Document 2's Catalog Service, this section carries real consumer-side mechanics, not just an explicit absence.

### 7.1 Inbound — SQS consumer

**Queue: `tenant-lifecycle-groupmap-q`** (subscribes to the same relay Core already emits internally for tenant hard-delete/GDPR-wipe; this is **not** a new event type invented for this service, it reuses Core's existing tenant-offboarding signal, narrowed by an SNS filter policy to the one event this service needs).

**Received events (summary reference, mirrors the §7.2 published-events table's column shape — `iam-lld-user-profile.md` §7.1/§7.4 convention).** Unlike `iam-user-profile`, this service has no synchronous HTTP inbound trigger to list alongside the one SQS row — every state change it makes is driven by an admin HTTP write (§5), not an inbound event; this table covers the *only* inbound event, full stop:

| Inbound type | Triggered when | Payload (key fields) | Producer — mechanics detailed in |
|---|---|---|---|
| `TenantMembershipsPurged` (SQS, `tenant-lifecycle-groupmap-q`) | Core (iam-org-membership) relays this on a real transition into `offboarded`, on topic `iam.membership.events` | `tenant_id`, `actor_id` (not read by this consumer — the envelope's own `tenant_id` is what drives the cascade) | Core (iam-org-membership) — §8.4 (idempotent cascade-delete loop) |
| `DepartmentCatalogChanged` (SQS, `catalog-groupmap-q`) | iam-catalog-admin emits this on every department create, rename, or retire | `department_id`, `code`, `change_type` (not read by this consumer — any `DepartmentCatalogChanged` triggers the invalidation) | iam-catalog-admin — `catalog_consumer.go` (`NewCatalogConsumer` now takes `tracer`, `Handle` opens a span; `cache.InvalidateDepartments`, 2s timeout; Valkey failure logged as warning, TTL self-heals); `catalogDeadLetterHandler` fires on delivery 5 (`catalogDLQObserveReceiveCount=4`), counts `dead_lettered_messages_total{reason="retries_exhausted"}`, returns error for SQS redrive; `WithVisibilityTimeout(cfg.CatalogSQSVisibilityTimeout)`; `catalogDrainTimeout=12s`; no inbox dedup; no DLQ forwarding; not started when `CATALOG_SQS_QUEUE_URL` is unset |
| `RoleCatalogChanged` (SQS, `catalog-groupmap-roles-q`) *(ADR-0009, 2.33)* | iam-catalog-admin emits this on every role create, update, or retire (platform defaults and tenant-custom) | `role_id`, `tenant_id` (null for platform defaults), `name`, `change_type` (`created`\|`updated`\|`retired`) — the consumer reads `tenant_id` and `name` for logging; any `RoleCatalogChanged` triggers cache eviction | iam-catalog-admin — `roles_consumer.go` (`RolesConsumer.Handle` opens a span; `cache.InvalidateRoles(ctx, tenantID)`, 2s timeout; Valkey failure logged as warning, TTL self-heals; for platform-default changes `tenant_id IS NULL` in the payload, `uuid.Nil` sentinel key is evicted; `rolesDeadLetterHandler` fires on delivery 5 (`rolesDLQObserveReceiveCount=4`), counts `dead_lettered_messages_total{reason="retries_exhausted"}`, returns error for SQS redrive; `WithVisibilityTimeout(cfg.CatalogRolesSQSVisibilityTimeout)`, `rolesHandlerTimeout=10s`, `rolesDrainTimeout=12s`; no inbox dedup; no DLQ forwarding); not started when `CATALOG_ROLES_SQS_QUEUE_URL` is unset |

> **Correction (post-2.5, completed):** this signal was originally named `TenantOffboarded` on `iam.tenant.events` in this document, matching what was then believed to be a direct relay of Realm Provisioner's own tenant-lifecycle event. Core (iam-org-membership) later renamed its own tenant-scoped cascade-delete relay to `TenantMembershipsPurged` on `iam.membership.events`, specifically to stop colliding with Realm Provisioner's own, separately-scoped `TenantOffboarded` event (which Core only consumes, never re-emits — "one producer per event name"). This service's consumer code dispatches on `TenantMembershipsPurged` (`internal/adapter/inbound/consumer/offboarding_consumer.go`), and this table, §8.5.5's sequence diagram, and `api/asyncapi.yaml`'s message/schema/operation names have all been updated to match.

State change driven in this service: cascade-delete this tenant's rows from `group_dept_role_mappings`, `group_tenant_role_mappings`, `group_dept_mappings` — the replacement for the lost `ON DELETE CASCADE` FK to `tenants(id)`, §4.2.1/§8.4.

**Mechanics, mirroring the platform-wide convention (HLD §9.3) exactly:**

- **Idempotency:** platform-events' inbox (`pkg/inbox`, §3.3.3) — the `processed_events` table owned by `inbox.ApplySchema` (identical shape to every other IAM consumer — composite PK `(event_id, consumer)`, `processed_at`, 8-day retention equal to the source queue's message retention, batched-delete pruning via `inbox.Store.Prune`, first sweep after up to 1 minute of startup jitter, then hourly) in this service's database, so a redelivered offboarding event is a no-op on replay. `inbox.Handler` skips a duplicate (counted in `platform_duplicate_messages_total`) and records the ID only after `Handle` succeeds.
- **Handler pipeline:** `OffboardingConsumer.Pipeline` runs, from the outside in: DLQ routing (`routeRejectsToDLQ`) → `rejectMalformed` (empty `type`, non-UUID `id`) → `validateConsumed` (the payload against the embedded `schemas/*.json` extracted from `api/asyncapi.yaml`; a type with no schema passes through) → the inbox → `Handle`. `Handle` errors on an empty `type`, validates `id`/`tenant_id` as UUIDs, rejects a payload `tenant_id` that differs from the envelope's, and refuses an envelope whose `time` is older than 8 days (`maxEventAge`, the dedup-retention window) unless its ID is listed in `STALE_PURGE_OVERRIDE_EVENT_IDS` (§12).
- **Decode (rev 2.19):** Core publishes this event through its Glue codec whenever its registry is configured — `dataschema` set, `data` a base64 string of `[0x03][0x00][16-byte schema version UUID]` + JSON. platform-events decodes `data` *before* calling `Handle` whenever `dataschema` is set, even though this consumer only reads envelope fields, so the consumer carries platform-events' registry-free `events.GlueDecodeCodec{}` (`events.WithConsumerCodec`, `consumer/options.go`; it replaced the in-repo `glue_decoder.go` of rev 2.19), which strips the self-describing header with no registry lookup or AWS permission. Without it every such message would fail decode and reach the DLQ with the cascade never run.
- **DLQ:** `tenant-lifecycle-groupmap-q-dlq` (14-day retention; the source queue keeps messages 8 days), `maxReceiveCount=5` — a message that fails processing five times moves to the DLQ for out-of-band handling, matching EVT-5's platform-wide convention. `Handle` sees deliveries 1–4; `DeadLetterHandler` (`WithMaxReceiveCount(4)`) logs the 5th and last delivery, counts it in `iam_group_mapping_dead_lettered_messages_total{reason="retries_exhausted"}` and returns nil, so platform-events (`WithDLQForwarding`) forwards it to the DLQ (`platform_dlq_messages_total{reason="max_receive_count"}`) and deletes it only once the forward succeeds — SQS's own redrive is the backstop if the forward fails (`platform_messages_failed_total{reason="dead_letter_error"}`, `GroupMappingDLQForwardFailing`). platform-events likewise forwards a body that is not a valid envelope (`reason="malformed"`) and a payload it cannot decode (`decode_error`) rather than deleting them. **Permanent rejects** — `schema_violation`, `malformed_envelope`, `payload_mismatch`, `stale_purge` — do not wait for redrive: `routeRejectsToDLQ` forwards them on first delivery through `DLQPublisher.SendToDLQ` as the original SQS message (raw body and attributes, with a `DLQReason` attribute; the decoded envelope with `dataschema` cleared only when the original is unavailable or refused), then acks, counting them in `platform_dlq_messages_total{reason="explicit"}` (platform-events) and `iam_group_mapping_dead_lettered_messages_total{reason}`. If a forward fails, the reject falls back to SQS retry and redrive. Because the stale-purge guard and the `processed_events` retention are both 8 days, a redrive from the DLQ applies in practice only within 8 days of the original event.
- **Ordering:** none required. A cascade-delete is idempotent and commutative with itself; this service has no multi-field projection to keep consistent — it only ever deletes rows for a tenant it will never hear from again.
- **Failure/retry:** a processing failure (e.g. a transient DB error mid-cascade) nacks the message for standard SQS redelivery; the cascade-delete's idempotency (`DELETE ... WHERE tenant_id = $1`, safe to repeat) means a retry after a partial failure is safe.
- **Polling:** `events.SQSConfig{MaxMessages: 10, WaitSeconds: 20}` — long-polling batches of up to 10 messages per receive call, 20s wait. `events.WithConcurrency` is set from `CONSUMER_CONCURRENCY` (default 4, §12). `WithVisibilityTimeout` is set from `SQS_VISIBILITY_TIMEOUT` (60s, which must equal the queue's own `VisibilityTimeout`), so platform-events extends visibility while a slow cascade is still running; `SQS_HANDLER_TIMEOUT` (30s) bounds one message's processing and `SQS_DRAIN_TIMEOUT` (35s, ≥ the handler timeout) bounds `Stop`'s wait for in-flight messages.
- **Forward-compatibility (unknown types, revision 2.16):** an envelope whose `type` isn't `TenantMembershipsPurged` is logged and acknowledged by `Handle`'s unknown-type branch, incrementing `iam_group_mapping_unknown_event_acknowledged_total{consumer,event_type}` (`event_type` capped at 20 values plus `other`); because `Handle` returns nil inside `inbox.Handler`, its ID is recorded too, so a redelivered unknown type is skipped as a duplicate rather than re-processed on every redelivery. Matches `iam-realm-provisioner`'s own forward-compat pattern.

### 7.2 Outbound — SNS topics and event types

**None.** Confirmed against the source LLD — P15-5/P29-5 both explicitly state "no integration event is published" for a group-mapping configuration change; the change is tenant-local configuration, audit-logged, never a bus event. This posture transfers unchanged: **this service never publishes to SNS, carries no outbox table, and runs no outbox-runner worker** (§3.3.3).

**Published events (summary reference, same column shape as §7.1's inbound table and `iam-lld-user-profile.md` §7.4 — deliberately empty, not omitted):**

| Event Type | Emitted when | Payload (key fields) | Consumers |
|---|---|---|---|
| *(no rows — this service publishes zero events, GM-EVT-1)* | — | — | — |

The table is kept, empty, rather than dropped, for the same reason `api/asyncapi.yaml`'s `components/tags/published` entry is kept declared-but-unused (§7.3): so a reader (or the `GET /asyncapi` catalog viewer) finds an explicit, structurally-symmetric "nothing here" rather than has to infer the absence from prose alone. A subsequent JIT login that resolves a mapping still produces `DepartmentMembershipGranted`/`DepartmentMembershipLevelChanged`/`TenantRoleGranted` — but those events belong to the *grant*, emitted by **Core**, not to this configuration change (GTRM-4/GDRM-4's own framing), so they do not appear as a row above.

### 7.3 AsyncAPI contract

This service **does** need a minimal `api/asyncapi.yaml` — not for anything it produces (§7.2), but as a `receive`-only operation declaring its subscription to the tenant-offboarding event, mirrored against the producer's (Core's) own `send` operation, per the platform-wide convention that every subscription is declared as an AsyncAPI operation on both sides (source LLD §7.3.2). `schema-gov register`/`diff` have nothing to do here since this service defines no schema of its own, only consumes an existing one. `make extract-schemas` runs `schema-gov extract` (Docker) to generate the consumed-payload schema the consumer validates against (`internal/adapter/inbound/consumer/schemas/tenant_memberships_purged.json`, checked in, never hand-edited), and `make schema-validate` runs `schema-gov validate` and fails on extract drift. **Revision 2.28 (GM-Q7 resolved):** `validate-chart.yml` now runs `make schema-validate` with `packages: read` and `docker/login-action` so schema drift is caught in CI on every PR and push — no longer only locally. The consumed schema must stay identical to the producer's (`iam-org-membership`'s `tenant_memberships_purged.json`), or real purges are rejected as `schema_violation` (§7.1).

**The canonical spec is referenced here, not reproduced** — mirroring `iam-lld-user-profile.md` §7.3's own anti-duplication rationale: embedding or paraphrasing the channel/operation/message/schema definitions in this document would duplicate them and invite drift. Consult the file directly for the exact `TenantMembershipsPurged` message shape, the `receiveTenantMembershipsPurged` operation, the `platformEventsEnvelope` trait (renamed from `plainJsonEnvelope` in rev 2.19), and the `components.tags` `published`/`consumed` blocks discussed below.

> **📄 [`api/asyncapi.yaml`](../../api/asyncapi.yaml)** — AsyncAPI 3.0, hand-authored, one `receive`-only operation, zero `send` operations (GM-EVT-5).
>
> Relative to this file (`docs/lld/iam-lld-group-mapping-jit-config-service.md`) the path is **`../../api/asyncapi.yaml`**; from the repository root it is **`api/asyncapi.yaml`**.

**Single source of truth, embedded once.** `api/asyncapi.yaml` is hand-maintained and embedded into the compiled binary exactly once, by `api/embed.go` (`//go:embed asyncapi.yaml` → `api.AsyncAPISpec`), mirroring `iam-tender-acl`'s own `api/embed.go` pattern — not a second, hand-synced copy under `internal/adapter/inbound/http/`, which this service's own earlier revision used and has since retired. `handler_docs.go`'s raw-spec handler and `asyncapi_catalog.go`'s rendered-catalog handler both import and read `api.AsyncAPISpec` directly.

**Tags (`components.tags`, mirroring `iam-lld-user-profile.md` §7.3's identical `published`/`consumed` convention).** `api/asyncapi.yaml` defines two reusable tags: `consumed` (this service is the subscriber — carried by the `TenantMembershipsPurged` message and the `receiveTenantMembershipsPurged` operation) and `published` (carried by nothing today, GM-EVT-1 — declared anyway, for symmetry with every sibling service's spec and so the `GET /asyncapi` catalog viewer's Published/Consumed split has somewhere to render a message if that ever changes, exactly matching `iam-tender-acl`'s own stated rationale for the same empty tag). The `GET /asyncapi` viewer (`asyncapi_catalog.go`) reads these tags to render "Published Messages" and "Consumed Messages" as two independent sidebar groups and page sections — a section with no messages in that direction is omitted, so "Published Messages" does not appear today.

### 7.4 AWS Glue Schema Registry and `platform-schemagov`

Explicitly out of scope for this service, for the same structural reason §3.1/§3.3.3 already state: **there is no Glue client dependency, no schema version to register, and no entry this service owns in the Glue Schema Registry**, because a service that publishes zero events has no event schema to register, diff, or version. (The consumer's codec, platform-events' `events.GlueDecodeCodec` — rev 2.19's in-repo `GlueDecoder` before it — is not a Glue integration in this sense: it only strips the self-describing 18-byte header from an inbound envelope, with no registry lookup and no AWS permission.) This is stated as an explicit, documented exemption rather than a silent gap — a future reader of this section should find this paragraph, not an unexplained absence next to every sibling LLD's substantial `platform-schemagov` integration writeup (`org_membership_lld_5.md` §7.3.1). The only Glue-adjacent fact relevant to this service is the receiving side of §7.3: `schema-gov validate` confirms this service's `receive` declaration matches the **existing** Glue-registered schema for the tenant-offboarding event — a read of the registry, never a write to it.

### 7.5 Event invariants and audit

*(2.32 — supersedes the best-effort AL-5 goroutine described in revisions 2.27–2.31.)* Audit Log (AL-5) entries go through **`platform-audit` v0.1.0 in outbox mode** (§3.3.4; platform-audit `docs/guides/iam-adopters.md` §5.4, library LLD §18.4). An entry is enqueued into the library-owned `pending_audit_entries` table **inside the change's own `withTenantTx`**, so it exists if and only if the change commits (PA-INV-3); `auditoutbox.Runner` delivers it to Audit Log afterwards with retries, so an Audit Log outage only grows the backlog and never fails, slows or rolls back a write (AUDIT-CALLER-1). The service builds a `port.AuditRecord` (`internal/core/port/audit.go`) and attaches it to the context (`port.WithAuditRecord`); `postgres.Auditor` (`internal/adapter/outbound/postgres/audit.go`, over one `auditoutbox.Enqueuer`) enqueues it in the repository's transaction. The core never imports the library.

| | GM-2 / GM-4 / GM-5 reconcile | `TenantMembershipsPurged` cascade (§8.4) |
|---|---|---|
| Entry type | `config.group_mapping.department_roles.changed` / `.departments.changed` / `.tenant_roles.changed` | `config.group_mapping.purged` — producer-restricted to `iam-group-mapping`, so `AUDIT_SOURCE_SERVICE` must stay `iam-group-mapping` (startup refuses any other value) |
| Action / `source_event_type` | `update` / `GroupMappingChanged` | `delete` / `GroupMappingsPurged` |
| Actor | `user`, the `x-user-id` IdP subject | `SystemActor()` (`iam_system`, `…00a1`) |
| Target | `{type: tenant, id: tenant_id}` | `{type: tenant, id: tenant_id}` |
| Metadata | `group_names` (the desired set's distinct names, request order) and `mapping_count` (the number of distinct group names, not of mapping rows). Over `AUDIT_MAX_METADATA_BYTES` (8 KiB), `group_names` is cut to the longest prefix that fits and `group_names_truncated: true` is set; `mapping_count` keeps the untruncated number of names | `event_id`, `dept_role_deleted`, `tenant_role_deleted`, `dept_deleted` |
| Key | `Enqueuer.NewKeyStrict(entry_type, tenant_id, reconcile_id)`, `reconcile_id` a UUID minted inside the transaction — a `40001`/`40P01` retry rolls the earlier attempt's row back, so each committed reconcile has exactly one key | `NewKeyStrict("purged", event_id)` |
| `occurred_at` | Taken inside the transaction | The envelope's `time` (`port.PurgeEvent.OccurredAt`); the processing time, with a WARN, when the envelope has none |
| Where | After the diff is applied, before the reselect — one entry per committed PUT, including one whose diff was empty | After the three deletes, in the same single transaction (`postgres.TenantPurgeRepository`) |
| Redelivery / retry | n/a (a new PUT is a new reconcile) | Same key and time: a no-op while the first entry is pending, an idempotent replay at Audit Log once delivered |

Keys use `NewKeyStrict`, the library's form for new call sites (platform-audit LLD §5.3): each part is length-prefixed, so distinct part lists never share a key. The adopters guide §5.4 and platform-audit LLD §18.4 write `NewKey`; this service had shipped no key, so it took the strict form from its first release. Switching the form later would change every key, so it is fixed now.

An entry the library rejects (e.g. an empty or non-UUID `x-user-id` actor — never attributed to the system actor, which only the purge sets via `AuditRecord.SystemActor`) is logged, counted in `platform_audit_invalid_entries_total{reason}` and skipped — the write still commits (PA-INV-1); only a database error on the transaction fails it. Delivery needs `serviceAccount.name: iam-group-mapping` (Audit Log admits only `cluster.local/ns/iam/sa/iam-group-mapping`), `networkPolicy.egress.auditLog`, and the runner's pool (`AUDIT_DRAINER_DATABASE_URL`); with `AUDIT_LOG_BASE_URL` empty, delivery is disabled and entries queue. Removed with this revision: `internal/adapter/outbound/auditlog`, `port.AuditLogClient`, `auditWorkerCap`/`auditSem`, `iam_group_mapping_audit_write_failures_total` and `GroupMappingAuditWriteFailing`. The cascade's operational log line (tenant ID, row counts, triggering event ID) is kept alongside the audit entry.

| # | Invariant |
|---|---|
| GM-EVT-1 | This service publishes **no** SNS events — no event outbox table, no publisher wiring, mirroring CAT-EVT-1. *(2.32)* platform-audit's `pending_audit_entries` is an **audit** outbox delivered to Audit Log over HTTP; it publishes nothing to the event bus and does not change this invariant. |
| GM-EVT-2 | This service consumes **exactly three** event types: `TenantMembershipsPurged` (via `tenant-lifecycle-groupmap-q`, with `processed_events` dedup, DLQ forwarding, and schema validation), `DepartmentCatalogChanged` (via `catalog-groupmap-q`, optional, no dedup, no DLQ — invalidation is idempotent), and `RoleCatalogChanged` (via `catalog-groupmap-roles-q`, optional, no dedup, no DLQ — `gm:roles` eviction is idempotent; ADR-0009, 2.33). |
| GM-EVT-3 | The tenant-offboarding cascade-delete is idempotent and requires no ordering guarantee — safe to redeliver, safe to retry after failure. *(2.32)* It runs as one transaction with its `config.group_mapping.purged` audit entry (keyed by the event id), so a retry never records a second entry. |
| GM-EVT-4 | A delayed or failed tenant-offboarding cleanup is never a live authorization risk (GM-FAIL-4) — Core has already stopped resolving against this tenant before this service's cascade runs. |
| GM-EVT-5 | This service's `asyncapi.yaml` declares one `receive` operation and zero `send` operations — it is a pure event consumer, never a producer. |

---

## 8. Key Request Flows

### 8.1 JIT resolution — consolidated call (GM-I1)

Replaces the three independent local `SELECT`s I-10 used to issue against Core's own Postgres with a single call (request/response shapes in §5.4). This is a pure, side-effect-free read across all three tables for the given group set — functionally equivalent to Core's old three local queries, just served over the network.

### 8.2 SAML/OIDC group assertion → JIT department + tenant-role assignment

```mermaid
sequenceDiagram
    participant EventConsumer as Event Consumer
    participant OrgMembership as Org & Membership (I-10, Core — unchanged owner)
    participant Valkey as Core's Valkey (om: keyspace)
    participant GroupMapping as Group Mapping Service
    participant OrgDB as Core Postgres

    EventConsumer->>OrgMembership: POST /api/v1/internal/tenants/:id/dept-memberships {user_id, groups:["senior-engineers","Tender-Admins"]}
    OrgMembership->>Valkey: GET om:grm:{tenant}, om:gdm:{tenant}, om:gtrm:{tenant}
    alt all three hit (600s TTL — steady state, the overwhelming majority of logins)
        Valkey-->>OrgMembership: cached mapping sets
    else any miss
        OrgMembership->>GroupMapping: POST /internal/tenants/:id/group-resolution {groups[]}
        GroupMapping-->>OrgMembership: {dept_mappings[], dept_role_mappings[], tenant_role_mappings[]}
        OrgMembership->>Valkey: SET om:grm/om:gdm/om:gtrm TTL 600s
    end
    OrgMembership->>OrgDB: RunInTx: upsert dept_memberships per resolved (dept,role) — insert tenant_roles per resolved tenant-role (ON CONFLICT DO NOTHING, additive-only)
    OrgMembership->>OrgDB: COMMIT
    OrgMembership->>Valkey: DEL om:memberships:{tenant}:{user}, DEL om:dept_members:{tenant}:{dept} (each affected dept)
    OrgMembership-->>EventConsumer: 200 OK {assigned_depts[], granted_tenant_roles[]}
    OrgMembership->>OrgDB: (outbox) DepartmentMembershipGranted/LevelChanged, TenantRoleGranted — unchanged emitter, unchanged events
```

**Everything downstream of the resolution call — the transaction, the upsert logic, the event-selection rule (grant vs. level-change vs. no-op), the additive-only tenant-role grant semantics — is byte-for-byte unchanged from the O&M LLD's §8.5.** The only thing this decomposition touches is *where the three `SELECT`s' data comes from*.

### 8.3 Relationship with the login flow

This service has **no direct relationship with the login flow itself** — it never sees a SAML assertion, a JWT, or a Keycloak event. Its only caller is Core's I-10 handler, which is itself only invoked by the Event Consumer after Keycloak has already authenticated the user and the Event Consumer has parsed the group assertion out of the federation response. This service is two hops removed from the login path: `Keycloak → Event Consumer → Core (I-10) → Group Mapping Service`.

This distance is the structural reason the synchronous call in §8.2 is safe (expanded fully in §9.5): I-10 is not itself a login-blocking synchronous call from the user's perspective in the way I-8 is for every subsequent request — it is a background provisioning step the Event Consumer performs after the user's session already exists. A slow or failed resolution delays *when the user's department/role assignments take effect*, not *whether the user can log in*.

### 8.4 Tenant-lifecycle cleanup flow

Because `fk_gdrm_tenant`/`fk_gtrm_tenant`/`fk_gdm_tenant`'s `ON DELETE CASCADE` cannot survive the physical split (§4.2.1), this service subscribes to Core's tenant-offboarding signal (§7.1) and performs its own cascade delete of the three tables' rows for that tenant. This is an **asynchronous, eventually-consistent** cleanup — acceptable because these rows carry no authorization weight on their own (they are inert configuration once nothing resolves them, since I-10 in Core will have already stopped calling GM-I1 for an offboarded tenant's users) and because the same eventual-consistency posture already governs every other cross-service cleanup in this stack (e.g. the pending-invitations Keycloak-user cleanup reconciler, PI-9).

*(2.32)* The cascade is **one** transaction (`postgres.TenantPurgeRepository`, `port.TenantMappingsPurger`): for each table in fixed order it takes the reconcile advisory lock (so it never interleaves with an in-flight PUT) and deletes the tenant's rows, then enqueues the `config.group_mapping.purged` audit entry (§7.5) — deletes and entry commit or roll back together. `HandleTenantOffboarded(ctx, tenantID, port.PurgeEvent{ID, OccurredAt})` receives the event id and envelope time for the entry's key and `occurred_at`. Before 2.32 the cascade was three independent transactions (one `DeleteTenantMappings` per repository).

### 8.5 API sequence diagram catalogue

Mirroring `iam-lld-user-profile.md` §8.8's per-endpoint diagram convention, scaled to this service's much smaller endpoint set: one diagram per structurally distinct request shape, rather than one per GM-ID, since GM-1/GM-3/GM-6 are mechanically identical to each other (only the table differs) and likewise GM-2/GM-5.

#### 8.5.1 GM-1 / GM-3 / GM-6 — cache-aside read

```mermaid
sequenceDiagram
    autonumber
    participant Admin as Tenant Admin
    participant Router as router.go
    participant Svc as GroupMappingService
    participant Valkey as Valkey (gm:mappings:{tenant}:local)
    participant PG as Postgres (RLS-scoped)

    Admin->>Router: GET .../department-roles (or /departments, /tenant-roles)
    Router->>Router: requireRoles(tenant_admin/tenant_owner) + requireOwnTenant() (GM-D9)
    Router->>Svc: Get*Mappings(ctx, tenantID)
    Svc->>Valkey: GET gm:mappings:{tenant}:local
    alt cache hit
        Valkey-->>Svc: cached snapshot
    else cache miss
        Svc->>PG: withTenantTx: SELECT ... WHERE tenant_id=$1
        PG-->>Svc: rows
        Svc->>Valkey: SET gm:mappings:{tenant}:local TTL 120s
    end
    Svc-->>Router: {mappings: [...]}
    Router-->>Admin: 200 OK
```

#### 8.5.2 GM-2 / GM-5 — full-replacement reconcile (no catalog check)

```mermaid
sequenceDiagram
    autonumber
    participant Admin as Tenant Admin
    participant Router as router.go
    participant Svc as GroupMappingService
    participant Repo as GroupDeptRole/TenantRoleRepository
    participant PG as Postgres
    participant Valkey as Valkey

    Admin->>Router: PUT .../department-roles (or /tenant-roles) {mappings: [...]}
    Router->>Router: requireRoles + requireOwnTenant() + requireJSONContentType()
    Router->>Svc: Replace*Mappings(ctx, tenantID, desired)
    Svc->>Svc: desired[i].Validate() — e.g. reject role_id=uuid.Nil (400 invalid_role); for GM-5: validateRoles via RolesCatalogClient (ADR-0009)
    Svc->>Svc: withWriteAudit — port.WithAuditRecord(ctx, config.group_mapping.*.changed, actor, group_names) (2.32)
    Svc->>Repo: ReplaceMappings(auditCtx, tenantID, desired)
    Repo->>PG: withTenantTx { pg_advisory_xact_lock(table:tenant); SELECT current rows }
    Repo->>Repo: domain.Reconcile(current, desired, key) → toInsert, toDelete
    Repo->>PG: DELETE ... WHERE id = ANY($1::uuid[])  (toDelete, if any)
    Repo->>PG: UPDATE ... SET role_id=...  (GM-5: retained rows whose role_id changed; GM-2: role_code — Reconcile alone can't see this)
    Repo->>PG: INSERT ...  (toInsert, one row at a time)
    Repo->>PG: Auditor.record — INSERT INTO pending_audit_entries (same tx; key = entry_type, tenant, reconcile id) (2.32)
    Repo->>PG: SELECT ... (final state) — COMMIT
    Repo-->>Svc: final mapping set
    Svc->>Svc: metrics.RecordWrite(mapping_type, "success")
    Svc->>Valkey: DEL gm:mappings:{tenant}:local  (post-commit, best-effort)
    Svc-->>Router: final mapping set
    Router-->>Admin: 200 OK
```

#### 8.5.3 GM-4 — full-replacement reconcile with catalog validation

```mermaid
sequenceDiagram
    autonumber
    participant Admin as Tenant Admin
    participant Router as router.go
    participant Svc as GroupMappingService
    participant Cat as CatalogClient
    participant CacheD as Valkey (gm:departments)
    participant CatSvc as Catalog Service
    participant Repo as GroupDeptRepository
    participant PG as Postgres
    participant Valkey as Valkey (gm:mappings)

    Admin->>Router: PUT .../departments {mappings: [...]}
    Router->>Svc: ReplaceDeptMappings(ctx, tenantID, desired)
    Svc->>Svc: de-dupe desired[].department_id
    Svc->>Cat: ValidateDepartments(ctx, ids)
    Cat->>CacheD: GET gm:departments
    alt cache hit
        CacheD-->>Cat: department list
    else cache miss
        Cat->>CatSvc: GET /internal/departments
        alt reachable
            CatSvc-->>Cat: department list
            Cat->>CacheD: SET gm:departments TTL 600s
        else unreachable
            Cat-->>Svc: error
            Svc-->>Router: 503 catalog_service_unavailable
        end
    end
    Cat-->>Svc: invalid[] (missing or inactive department_ids)
    alt any invalid
        Svc-->>Router: 422 department_not_in_catalog
    else all valid
        Svc->>Repo: ReplaceMappings(auditCtx, tenantID, desired)  (AuditRecord config.group_mapping.departments.changed on ctx, 2.32)
        Repo->>PG: withTenantTx { advisory lock → Reconcile diff → DELETE → INSERT → enqueue audit entry → re-SELECT } — COMMIT
        Repo-->>Svc: final mapping set
        Svc->>Valkey: DEL gm:mappings:{tenant}:local (post-commit)
        Svc-->>Router: final mapping set
    end
    Router-->>Admin: 200 OK / 422 / 503
```

Note the fail-closed asymmetry: an unreachable Catalog Service on a **cold** cache rejects the whole write (`503`); a **warm** cache lets the write proceed even while the Catalog Service is down, since the validity answer it needs is already cached (§6.4, GM-D3).

#### 8.5.4 GM-I1 — JIT resolution, in isolation

This is the same call §8.2's larger sequence diagram shows embedded inside I-10's flow; shown here focused on this service's own side only.

```mermaid
sequenceDiagram
    autonumber
    participant Core as Org & Membership (I-10)
    participant Router as router.go
    participant Svc as GroupMappingService
    participant Res as GroupResolutionRepository (port.GroupResolver)
    participant PG as Postgres (target tenant's GUC)

    Core->>Router: POST /internal/tenants/:id/group-resolution {groups:[...]} (INTERNAL_HTTP_PORT only)
    Note over Router: mesh-only, mTLS — no RBAC, no requireOwnTenant (GM-D9 excludes GM-I1)
    Router->>Svc: ResolveGroups(ctx, tenantID, groups)
    Svc->>Svc: normalizeGroupNames — trim + NFC, dedup by domain.GroupKey, drop names > 255 bytes (empty → no DB call)
    Svc->>Res: ResolveGroups(ctx, tenantID, names)
    Res->>PG: ONE withTenantTx on one connection — three SELECTs filtered by group_key = ANY($2)
    Note over Svc: never reads or writes gm:mappings:{tenant}:local (GM-D3) — always a live read
    Res-->>Svc: GroupResolution (never-nil arrays)
    Svc-->>Router: {dept_mappings[], dept_role_mappings[], tenant_role_mappings[]}
    Router-->>Core: 200 OK
```

#### 8.5.5 `TenantMembershipsPurged` — cascade-delete consumer

```mermaid
sequenceDiagram
    autonumber
    participant SQS as tenant-lifecycle-groupmap-q
    participant Consumer as OffboardingConsumer
    participant Idem as processed_events
    participant Svc as OffboardingService
    participant Repos as TenantPurgeRepository
    participant PG as Postgres
    participant Valkey as Valkey

    SQS->>Consumer: TenantMembershipsPurged envelope {id, tenant_id, type, time}
    Consumer->>Consumer: Pipeline — rejectMalformed (empty type, non-UUID id); validate payload against embedded schema
    Consumer->>Idem: inbox.Handler — already processed (event_id, "offboarding_consumer")?
    alt already processed
        Idem-->>Consumer: duplicate (platform_duplicate_messages_total++)
        Consumer-->>SQS: ack (no-op, GM-EVT-3)
    else not yet processed
        Consumer->>Consumer: Handle — unknown type → ack + iam_group_mapping_unknown_event_acknowledged_total;<br/>validate tenant_id, payload tenant_id == envelope's, time within 8 days
        Consumer->>Svc: HandleTenantOffboarded(ctx, tenantID, PurgeEvent{ID, OccurredAt: env.time})
        Svc->>Svc: port.WithAuditRecord — config.group_mapping.purged, system actor, key ("purged", event_id) (2.32)
        Svc->>Repos: PurgeTenantMappings(ctx, tenantID) — ONE withTenantTx (2.32)
        Repos->>PG: advisory lock + DELETE FROM group_dept_role_mappings WHERE tenant_id=$1
        Repos->>PG: advisory lock + DELETE FROM group_tenant_role_mappings WHERE tenant_id=$1
        Repos->>PG: advisory lock + DELETE FROM group_dept_mappings WHERE tenant_id=$1
        Repos->>PG: Auditor.record — INSERT INTO pending_audit_entries (event_id + per-table counts) — COMMIT
        Svc->>Valkey: InvalidateMappings(tenantID) — best-effort
        Svc-->>Consumer: nil (success)
        Consumer->>Idem: record event_id (only after success)
        Consumer-->>SQS: ack
    end
    Note over Consumer,SQS: a permanent reject (schema_violation, malformed_envelope, payload_mismatch, stale_purge) is forwarded<br/>to tenant-lifecycle-groupmap-q-dlq on first delivery (DLQPublisher.SendToDLQ) and acked;<br/>any other error leaves the message on the queue for redelivery; the 5th delivery goes to DeadLetterHandler and platform-events<br/>forwards it to the DLQ (WithDLQForwarding), with SQS's maxReceiveCount=5 redrive as the backstop
```

**Revision 2.23 note:** the per-step metrics are platform-events' own (`platform_messages_*`, `platform_duplicate_messages_total`, `platform_dlq_messages_total`) plus this service's `iam_group_mapping_unknown_event_acknowledged_total` and `iam_group_mapping_dead_lettered_messages_total{reason}`. The rev 2.16 `dedup.go` (`skipDuplicate`/`ackUnknown`) and its `group_mapping_processed_events_duplicates_total` counter no longer exist — dedup is `inbox.Handler`, and an unknown type is acknowledged by `Handle` and recorded by the inbox like any successful event.

---

## 9. Concurrency, Consistency, and Failure Handling

### 9.1 Optimistic concurrency

**Not applicable in the form every sibling service uses it, and this is deliberate, not an oversight.** GM-2/GM-4/GM-5 are full-replacement reconciles (§5.1, §5.4) — the caller submits the tenant's entire desired mapping set, not a version-qualified edit to one row, so there is no client-supplied `record_version` concurrency token to check against. The `record_version` column on all three tables (§4.2) exists for update-tracking and audit consistency with the rest of this stack's DDL conventions (§4.5), not as a request-time concurrency gate. Two concurrent GM-2 calls for the same tenant are **serialized**, and the later one wins with exactly its own desired state (P15-1's last-write-wins framing): every `ReplaceMappings` (and `DeleteTenantMappings`) first takes `pg_advisory_xact_lock(hashtextextended('<table>:<tenant>', 0))`, transaction-scoped and therefore PgBouncer-safe, before reading the current rows (revision 2.20). The previous `SELECT ... FOR UPDATE` did not serialize anything on a tenant with no rows, and under READ COMMITTED a waiter never saw rows the other transaction inserted — two concurrent PUTs could merge their desired states or fail with an unhandled unique violation. A waiter is bounded by the per-transaction `lock_timeout` (§12); on expiry, or on any residual `23505`, the request fails with `409 mapping_conflict` (§17) and can be retried.

### 9.2 Idempotency strategy

Two distinct idempotency stories, for the two distinct write surfaces this service has:

- **GM-2/GM-4/GM-5 (HTTP writes):** the full-replacement reconcile is naturally idempotent — replaying an identical request produces the identical end state, and the `WHEN (OLD.* IS DISTINCT FROM NEW.*)` trigger guard (§4.5) means a replay that changes nothing does not even churn `updated_at`/`record_version`.
- **The tenant-offboarding cascade-delete (§7.1):** idempotent by construction (`DELETE ... WHERE tenant_id = $1`), backed by the `processed_events` dedup ledger for observability, not correctness — a redelivered event is safe to reprocess even without the ledger, since a second `DELETE` against already-deleted rows is a no-op (GM-EVT-3). *(2.32)* Its audit entry is keyed by the event id and dated by the envelope time, so a reprocess enqueues the same key: a no-op while the first entry is pending, an idempotent replay at Audit Log once delivered.
- **Audit entries (2.32, §7.5):** keyed per committed reconcile (a reconcile id minted inside the transaction) or per purge event; Audit Log deduplicates on the key, so the runner's at-least-once delivery never creates a duplicate entry.

### 9.3 Failure scenarios

| Scenario | Detection | Effect on this service | Effect on I-10 / Core |
|---|---|---|---|
| Group Mapping Service DB down | `/readyz` fails; `iam_group_mapping_db_up` = 0 (`GroupMappingDatabaseDown`, §11.6) | `/readyz` itself reports `503`; a live GM-2/4/5 write or GM-1/3/6/I1 read that hits the DB failure gets `503 db_unavailable` (connectivity/resource SQLSTATE or closed pool) or `503 request_timeout` (statement timeout), classified by `wrapConnErr` (§3.3.2, §17) | I-10 serves from `om:grm`/`om:gdm`/`om:gtrm` cache (600 s) then the 24 h stale-if-error fallback; only a login whose group set was never previously seen for that tenant (cold cache, no fallback available) is affected — its JIT provisioning is deferred, not the login itself |
| Group Mapping Service fully down (pod-level) | Envoy circuit-breaker | n/a | Same as above |
| GM-I1 call times out | Caller-side timeout (50 ms budget) | No effect on this service | Falls through to stale-if-error; if genuinely cold, I-10 returns `200` with an empty resolution set (no mappings applied) rather than blocking — §9.5's fail-open rationale |
| Catalog Service unreachable during GM-4 write | Live validity check fails | GM-4 rejects with `503 catalog_service_unavailable` (fail-closed on writes — an admin can retry) | No effect — this is a write-path failure only |
| Audit Log unreachable, rejecting, or not admitting this service *(2.32)* | `platform_audit_pending_entries` / oldest-pending age, `platform_audit_deliveries_total{outcome,reason}`, `PlatformAudit*` alerts (§11.6) | None on writes: entries wait in `pending_audit_entries` and the runner retries; `/readyz` is unaffected. Entries the runner gives up on are parked for an operator | None |
| Tenant-offboarding cleanup event missed/delayed | Consumer lag metric | Stale rows for an offboarded tenant persist longer than intended | No security impact — Core's I-10 has already stopped calling GM-I1 for that tenant's (deleted) users; the rows are inert, cleaned up on redelivery/reconciliation |

**Fail-open vs. fail-closed decision for I-10 (ADR-0007 Action Item 4, resolved here): fail-open, with a bounded degradation.** If GM-I1 is unreachable and no cached or stale-if-error mapping set exists, I-10 completes the JIT department/role assignment with **whatever the resolution call returned** (an empty set, if nothing was available) rather than failing the whole SAML login. This mirrors the platform's existing precedent set by the Event Consumer's own JIT default — an incomplete JIT resolution has always been a recoverable, admin-correctable state, never a login blocker. A user who logs in during a Group Mapping Service outage still authenticates and still gets whatever memberships they already hold from a prior login. This is recorded as the closure of ADR-0007's Action Item 4.

### 9.4 Consistency guarantees

Every GM-2/GM-4/GM-5 write is a single `RunInTx` transaction covering the full upsert-present/delete-absent reconcile for one table — a caller never observes a partially-applied mapping set. Each also carries its Audit Log entry in the same transaction (2.32, §7.5). The only cross-table transaction is the tenant purge (§8.4, 2.32), which locks and deletes all three tables in one transaction; otherwise a GM-2 call touching `group_dept_role_mappings` and a concurrent GM-5 call touching `group_tenant_role_mappings` are independent, since the three tables have no relationship to each other (§4). Cross-service consistency (this service's rows vs. Core's `om:grm`/`om:gdm`/`om:gtrm` cache, and vs. this service's own `gm:departments` view of the Catalog Service) is **eventual, TTL-bounded**, never synchronous — stated explicitly as this service's consistency model, not left to be inferred from the cache tables in §6.

### 9.5 Why synchronous I-10 lookups are acceptable, and identical patterns on I-8 would not be

This is the central architectural argument for the entire Group Mapping extraction, so it is worth stating as its own comparison rather than leaving it distributed across §6–§8.

| Dimension | I-8 (`GET /internal/users/:id/memberships`) | I-10 (`POST /internal/tenants/:id/dept-memberships`) |
|---|---|---|
| **Trigger** | Every authenticated request, on an AuthZ Enrichment cache miss | A SAML/OIDC login carrying a group assertion — a small fraction of authentication events, and only for tenants using federated SSO |
| **Frequency** | Platform-wide hot path; HLD's own capacity model sizes this to ~500 RPS sustained | Bounded by login rate for SSO tenants only — orders of magnitude lower, and itself bounded by session lifetimes (SSO session 12h idle/24h max, so a given user re-triggers this at most a few times a day) |
| **SLO budget** | 15 ms p99 cache-hit / **30 ms p99 cache-miss** — the tightest latency budget in the entire platform | Part of the federated-login flow's **800 ms p99 end-to-end** budget (HLD §3.4) — over 25× looser even on a cache miss |
| **What a cache miss already costs today** | A four-table Postgres join, already budgeted at up to 30 ms | Three (now one consolidated) lookups against small, low-cardinality tenant-scoped tables — cheap regardless of where they run |
| **What adding a network hop does** | Would consume the *entire* 30 ms budget in transit alone on some infrastructure, before any work is done — structurally incompatible with the SLO, which is exactly why this decomposition keeps every extracted table off I-8's join | Consumes at most ~6% of I-10's budget in the worst case (cache miss + Group Mapping Service call), and 0% in the common case (600 s TTL cache hit) |
| **Failure consequence** | A failure here would mean AuthZ Enrichment cannot resolve a user's tenant/department/role context at all — the request is denied. This is why I-8 has **zero** new cross-service dependencies in this decomposition, full stop. | A failure here means one login's *new* group-based provisioning is deferred (§9.3, fail-open) — the user still authenticates, still gets their existing memberships, and the platform's steady-state authorization behaviour for every other user is completely unaffected |
| **Blast radius of a dependency outage** | Would be platform-wide and immediate — every authenticated request, every tenant | Confined to federated-login users, for the specific window an outage overlaps with their login, and only affects *new* JIT grants, not existing access |

**The structural reason these two paths can be held to such different standards is where each one sits relative to the request that depends on it.** I-8 *is* the authorization decision for the request in front of it, made under that request's own SLO. I-10 is a **side effect of a login that has already succeeded** — Keycloak has already issued the token, the user already has a session, by the time the Event Consumer even calls I-10. This is precisely the distinction ADR-0007 relies on when it states the extraction "has zero exposure to the 30 ms cache-miss SLO," and it is why the same synchronous-call pattern that would be an unconditional rejection on I-8 is a reasonable, bounded trade-off on I-10.

| # | Invariant |
|---|---|
| GM-FAIL-1 | A Group Mapping Service outage never blocks a SAML/OIDC login. It can only delay or omit a *new* JIT department/tenant-role grant, which is always recoverable via a subsequent login or explicit admin action (P-10/P-28-equivalent). |
| GM-FAIL-2 | GM-1/GM-3/GM-6 reads and GM-2/GM-4/GM-5 writes are ordinary tenant-scoped API calls with no cross-service dependency other than GM-4's write-time department-validity check — an admin-configuration outage is never a login-path outage. |
| GM-FAIL-3 | This service's own cache (`gm:departments`) is advisory; its own Postgres is authoritative for the three mapping tables themselves. |
| GM-FAIL-4 | Tenant-offboarding cleanup is eventually consistent and non-security-bearing — a delayed cleanup leaves inert rows, never a live authorization gap, because Core stops resolving against them the moment the tenant is gone. |

---

## 10. Security

### 10.1 Tenant isolation — three layers

Mirroring `org_membership_lld_5.md` §10.1's three-layer model: **Layer 1** (network) is §10.2 below; **Layer 2** (RLS) is §4.3 — every tenant-scoped table's `tenant_isolation` policy, keyed on the transaction-locally-bound `app.tenant_id` GUC; **Layer 3** (audit) is any `BYPASSRLS` cross-tenant read via the `group_mapping_migrator`-equivalent support role, which writes an audit event, never used by the application role itself.

**Layer 0 (application, added GM-D9, 2.1):** Layer 2's GUC is only as trustworthy as the value bound into it, and for GM-1..GM-6 that value originates from the `:id` URL path parameter, not from the caller's own verified identity — RLS has no way to tell the difference between a legitimate same-tenant request and an authenticated caller pointing at someone else's tenant id. Layer 0 is the check, upstream of RLS, that the two must match (`rc.TenantID == :id`) before a request is allowed to bind any GUC at all. This layer did not exist prior to 2.1; see §5.2 and §10.4 for the specifics.

### 10.2 Network isolation

Internal routes (`GM-I1`) are mesh-only, mTLS-authenticated, no external ingress — the same `/internal/*` boundary as every other IAM internal route (§5.2). GM-I1 is served on a separate listener (`INTERNAL_HTTP_PORT`, default `8081`) that routes nothing else, and the public listener (`HTTP_PORT`) never routes `/internal/*`: the tenant-admin API trusts gateway identity headers, so on a shared port any internal caller could forge `x-tenant-roles`. The chart's NetworkPolicy is split by port accordingly (`internalCallers` allowlist on the internal port). *(2.32)* Egress gains `networkPolicy.egress.auditLog` (port 8080, the Audit Log pods) for the platform-audit outbox runner, and the pod's ServiceAccount is explicitly `iam-group-mapping` — the mesh principal Audit Log admits (`cluster.local/ns/iam/sa/iam-group-mapping`); the IRSA trust subject (`deploy/iam/policy.tf.example`) follows it, while the IAM role name is unchanged. GM-1 through GM-6 sit behind the platform's standard authenticated ingress. GM-I1 additionally runs under the **target tenant's** `x-tenant-id` GUC (mirroring IAPI-3's "internal routes are trusted for authentication, never exempt from tenant isolation" rule) — Core's I-10 call carries the tenant it is resolving for, and this service's RLS policy still applies to that call exactly as it would to a tenant-facing request.

### 10.3 Input validation

`keycloak_group_name` is validated non-empty at the DB level (`CHECK (keycloak_group_name <> '')`, §4.2) and is otherwise treated as an opaque string — this service does not attempt to validate it against Keycloak's actual group namespace, since it has no Keycloak Admin API dependency (§3.1) and a mapping to a group that does not (yet, or ever) exist in Keycloak is harmless configuration, not a security issue (it simply never matches an assertion). For GM-1/GM-2: `role_code` is validated against the local `dept_role` ENUM at the database level. For GM-5 *(ADR-0009)*: `role_id` is validated against the `gm:roles:{tenant}` cache via `port.RolesCatalogClient.ValidateRoles` — the DB no longer enforces `member`-rejection via `chk_gtrm_no_member` (removed in migration 0003); `domain.CatalogRole.IsAssignable()` is the sole backstop (§4.1, §5.4). `department_id` is validated at GM-4 write time against the `gm:departments` cache (§6), not against a local FK — the one validation this service performs that crosses a service boundary rather than staying purely local. `role_id` for GM-5 is a second cross-service validation, via `gm:roles` (§6.5).

### 10.4 Authorization rules

Restated from §5.2 in security-review form: every public write (GM-2/4/5) and read (GM-1/3/6) requires `tenant_admin` or `tenant_owner`, enforced in the handler layer against `rc.Roles`, **and** requires `rc.TenantID` to equal the `:id` path parameter being acted on (**GM-D9**, added 2.1 — closes a cross-tenant read/write gap that existed under the pre-2.1 role-only check); every internal route (GM-I1) requires mesh membership and mTLS, with no role check and no tenant-match check, because the trust boundary for `/internal/*` is the mesh itself, not a per-caller role or identity (§10.2). There is no route this service exposes that a plain `member` principal can reach, and there is no route reachable by a `tenant_admin`/`tenant_owner` of one tenant that resolves against another tenant's data.

### 10.5 Rate limiting

**None.** Stated explicitly rather than left as a silent gap, matching this document's own convention (§6.3, §7.2, §7.4): none of GM-1 through GM-I1 enforce a per-user or per-tenant request-rate limiter, unlike `iam-user-profile`'s `POST /users/:id/signature` presign endpoint, which does (its §10.5). This is a deliberate scope decision, not an oversight — every public route requires `tenant_admin`/`tenant_owner` (§5.2), a low-cardinality, low-frequency caller population by construction, and GM-I1 is mesh-only, called by exactly one caller (Core's I-10 handler) at a rate bounded by SSO login volume (§9.5). If a future caller population changes either assumption, a limiter should be added at that point — no `x-ratelimit-*` header or `429` status appears anywhere in §5.5/§17 today.

---

## 11. Observability

### 11.1 SLOs

| SLO | Target | Source |
|---|---|---|
| GM-1/GM-3/GM-6 (tenant-admin reads), `gm:mappings:{tenant}:local` cache hit | 15 ms p99 | New — proposed for this LLD, mirroring Document 2's own cache-hit/cache-miss SLO split for a comparably simple read (`org_membership_lld_5.md` §11.1) |
| GM-1/GM-3/GM-6, cache miss | 40 ms p99 | New |
| GM-I1 (`POST /internal/tenants/:id/group-resolution`) | ≤50 ms p99 | Already stated in §8.1 |
| GM-2/GM-5 (full-replacement reconcile writes, no downstream call) | 100 ms p99 | New — single-transaction upsert/delete reconcile, no synchronous outbound dependency (§3's dependency rule) |
| GM-4 (full-replacement reconcile write, gated by the Catalog Service validity check, §6) | 150 ms p99 | New — includes headroom for Document 2's own ≤30 ms p99 cache-miss dependency on top of the base reconcile cost |
| Availability | 99.9% monthly | Platform-wide default, reused by every sibling LLD |

None of these figures existed in the source LLD for the tenant-admin-facing group-mapping endpoints. They are this document's own proposal, tracked as an open confirmation item (**GM-Q2**, §16).

**As implemented** (`deploy/monitoring/slo-rules.yml`, rule groups `group-mapping-jit-config.slo.records`/`.slo.burn`; summarized in [`docs/observability/README.md`](../observability/README.md) "SLOs"), three SLOs are recorded and alerted on, all on `iam_group_mapping:*` recording rules: **SLO-1** — 99 % of GM-I1 requests complete within 100 ms (`platform_http_request_duration_seconds`, `le="0.1"`; the metric is registry-`proposed`, so these alerts carry `metric_status: proposed`); **SLO-2** — 99.9 % of reconcile writes do not fail server-side (`iam_group_mapping_writes_total{result="error"}`; `rejected` is excluded from numerator and denominator), gated on a minimum write rate; **SLO-3** — every `TenantMembershipsPurged` cascade succeeds (`iam_group_mapping_tenant_offboarding_cascade_total`). Burn-rate alerts follow the multi-window pattern (fast 14.4× over 5 m + 1 h → `page`, slow 6× over 6 h + 30 m → `ticket`, §11.6). The per-route p99 targets in the table above are not themselves alerted on.

### 11.2 Metrics

Prometheus scrape of this service's `/metrics` (`METRICS_PORT`, `gincommon.MetricsHandler()`), classified under the **Enterprise Platform Observability Standard**. How the standard is applied is in [`docs/observability/README.md`](../observability/README.md); the full family-by-family list is [`docs/observability/metric-registry.md`](../observability/metric-registry.md), **generated** by `make metrics-inventory` (`.github/scripts/render-metric-registry.py`) from `deploy/monitoring/metrics-inventory.yaml`, `deploy/monitoring/metrics-registry.yaml`, and the flat rule files — never hand-edited. **`deploy/monitoring/metrics-inventory.yaml` is the contract**: a new or changed metric updates it in the same change. `make metrics-check` (`check-metrics-standard.py` plus `render-metric-registry.py --check`, also run by `.github/scripts/validate-chart.sh` in CI) fails on any drift between the inventory, the registry mirror, the generated page, and every rule, dashboard, HPA, and CI-script reference; `cmd/group-mapping/metrics_contract_test.go` checks the real `/metrics` wiring against the inventory (type, labels, required labels, prohibited labels). `make metrics-lint` (`.github/scripts/metricslint.sh`) complements it with platform-gincommon's own `metricslint`, run against a real `/metrics` scrape and against every rule, dashboard, and HPA reference.

**Identity labels.** Every series this service serves carries `domain="iam"`, `service` (`APP_NAME`, else `"group-mapping"`), and `environment` (`ENVIRONMENT` normalized by `observability.MetricsEnvironment`/`NormalizeEnvironment` to `dev`|`test`|`staging`|`prod`), injected centrally — `gincommon.Config{Domain, ServiceName, Environment}` for gincommon's and this service's collectors, and the same identity passed to `events.InitMetrics`, `pgmetrics.InitWithIdentity` and (2.32) `audit.InitMetrics` for the libraries' (§3.3). No call site sets them. `version` exists **only** on `platform_build_info` — a per-build label on every series would multiply series on each deploy. The Go runtime/process/promhttp families (`go_*`, `process_*`, `promhttp_*`) carry none of them and are exempt. The ServiceMonitor sets `honorLabels: true`, so the app's own `service`/`environment` survive the scrape. `additional_prohibited_labels` in the inventory keeps identifiers this service handles (`actor_id`, `group_name`, `group_key`, `department_id`, `trace_id`, `span_id`) from ever becoming a label.

**Tier 1 (`platform_*`)** — none emitted by this service itself; every `platform_*` family on `/metrics` is a shared library's (below). **Tier 2 (`iam_*`)** — none adopted: no IAM domain metric in the registry (the mirror lists eight proposed `iam_*` metrics, synced with platform-gincommon v2.0.0) has this service's semantics. **Tier 3 (`iam_group_mapping_*`)** — twelve collectors (eleven counters/gauges + one histogram; thirteen before 2.32 removed `audit_write_failures_total`), built by `gincommon.NewCounterVec`/`NewGaugeVec`/`NewHistogramVec` in `internal/observability/metrics.go`:

- `iam_group_mapping_writes_total{mapping_type, result}` — reconcile writes, `mapping_type` `dept_role`|`dept`|`tenant_role` (GM-2/GM-4/GM-5). `result` is `success`, `rejected` (4xx: validation, `403 role_assignment_forbidden`, `409 mapping_conflict`, `422`), `canceled` (the client went away), or `error` (server-side only) — the write-path SLO counts `error` alone (revision 2.22).
- `iam_group_mapping_resolution_calls_total{result}` — GM-I1 call volume and outcome (`success`|`canceled`|`error`).
- `iam_group_mapping_tenant_offboarding_cascade_total{result}` — the §7.1 cascade-delete's outcome per processed `TenantMembershipsPurged` event; pre-initialized at 0 so a pod's first error is visible to `increase()`.
- `iam_group_mapping_cache_requests_total{key, result}` and `iam_group_mapping_cache_hit_ratio{key}` — this service's own `gm:departments`/`gm:mappings` caches (§6); the counter is what the cache alert rates, the gauge (since process start) is deliberately not pre-initialized.
- `iam_group_mapping_cache_invalidation_failures_total` — post-commit `gm:mappings` invalidations that failed after retry.
- `iam_group_mapping_unknown_event_acknowledged_total{consumer, event_type}` — an SQS delivery whose type has no wired handler, acknowledged and recorded by the inbox (§7.1). A sustained nonzero rate means a producer added a new event type.
- `iam_group_mapping_db_up` — 1 if the last real Postgres readiness ping succeeded, else 0 (§11.4).
- `iam_group_mapping_request_timeouts_total{route}` — *(2.25)* requests this service's handlers answered `503 request_timeout` (request deadline or statement timeout expired), recorded in `respondDomainError` and pre-initialized at 0 for every `/api/*` and `/internal/*` route in `NewRouter`. gincommon's `platform_http_request_timeouts_total` counts only a timeout no handler answered, which these handlers never leave, so `GroupMappingRequestTimeouts` fires on either counter; on the gincommon counter alone it could never fire.
- `iam_group_mapping_dead_lettered_messages_total{queue, event_type, reason}` — messages on their way to the DLQ: `retries_exhausted` (`DeadLetterHandler`, the 5th delivery) or a permanent reject forwarded on first delivery (`malformed_envelope`, `payload_mismatch`, `stale_purge`, `schema_violation`). The purge-message alerts read this metric, since `platform_dlq_messages_total` records those forwards only as `reason="explicit"` and does not count the `DeadLetterHandler` observation at all.
- `iam_group_mapping_catalog_request_seconds{outcome}` — *(2.29, GM-GAP-005)* histogram (buckets 10ms–1s) recording per-call CAT-I1 `fetchDepartments` HTTP latency, `outcome=success|error`. A named-return defer in `fetchDepartments` records the outcome on every code path. Feeds the Catalog Service dependency p99 latency alert.
- ~~`iam_group_mapping_audit_write_failures_total{entry_type}`~~ — *(2.27, removed in 2.32)* counted failed best-effort AL-5 writes; gone with the goroutine dispatch. Audit delivery is now observed through platform-audit's `platform_audit_*` families (below).
- `iam_group_mapping_catalog_invalidations_total{result}` — *(2.27)* `gm:departments` invalidations from `DepartmentCatalogChanged`; pre-initialized at 0 for `success`/`error`.

**Library-owned families** (emitted under the service's identity, so the service cannot rename them; listed in the inventory with their registry status, and every alert reading a `proposed` one carries `metric_status: proposed`):

- **platform-gincommon:** `platform_http_requests_total` / `platform_http_request_duration_seconds` / `platform_http_request_size_bytes` / `platform_http_response_size_bytes` `{method, route, status_class, error_class}` — every GM-1 through GM-I1 call; `status_class` is bucketed (`2xx`/`4xx`/`5xx`), never the raw status code. Also `platform_http_active_requests{route}`, `platform_http_request_timeouts_total{method, route}` (the 15 s `Config.RequestTimeout` expiring with **no handler answer** — only a backstop here, since this service's handlers answer `503 request_timeout` themselves), `platform_http_panics_total`, `platform_http_rate_limited_requests_total`, `platform_unclassified_errors_total{transport}` *(v2.0.0)* (counts errors that fall outside all classified error categories, by transport layer — HTTP in this service), and `platform_build_info{version}`.
- **platform-events:** `platform_messages_received_total`, `platform_messages_processed_total`, `platform_messages_failed_total{reason}` (`malformed`|`decode_error`|`handler_error`|`handler_panic`|`dead_letter_error`), `platform_retry_total`, `platform_dlq_messages_total{reason}`, `platform_duplicate_messages_total`, `platform_message_processing_duration_seconds`, `platform_message_timeouts_total`, `platform_messages_in_flight`, `platform_event_propagation_seconds`, `platform_dependency_request_seconds{dependency, operation, outcome}` (SQS and codec), `platform_telemetry_label_overflow_total`, `platform_queue_depth` / `platform_dlq_depth` (`{queue}`, the source queue's name; sampled every `SQS_QUEUE_DEPTH_INTERVAL` by `WithQueueDepthMetrics`, registry-proposed so graphed only), `platform_outbox_*` (always zero here, GM-EVT-1), and `platform_library_info{library, library_version}` (also emitted by pgcommon). The message counters do not partition `received`: a malformed or undecodable message counts as failed and, once forwarded, dead-lettered (`reason="malformed"`/`"decode_error"`); a permanent reject `Pipeline` forwards counts only as dead-lettered (`reason="explicit"`), never as processed; the 5th delivery counts as dead-lettered `reason="max_receive_count"`, or as `failed{reason="dead_letter_error"}` if the dead-letter handler or forward fails (`GroupMappingDLQForwardFailing`).
- **platform-pgcommon:** `platform_db_queries_total{pool, operation, outcome}`, `platform_db_query_duration_seconds{pool, operation}`, `platform_db_pool_acquires_total`, `platform_db_pool_acquire_duration_seconds`, `platform_db_pool_empty_acquires_total`, `platform_db_slow_queries_total`, `platform_db_transaction_retries_total` / `platform_db_transaction_retries_exhausted_total{pool, reason}`, `platform_db_pool_connections{pool, state}`, `platform_db_pool_max_connections{pool}`. *(2.32)* The audit outbox runner's pool reports as `pool="audit_drainer"`.
- **platform-audit** *(2.32, §3.3.4)*: 17 families, all governance-approved (`canonical`), registered by `audit.InitMetrics(audit.MetricsIdentity{Domain, Service, Environment}, reg)` in `initMetrics` with the same identity — the outbox backlog gauges `platform_audit_pending_entries`, `platform_audit_waiting_entries`, `platform_audit_failed_entries`, `platform_audit_disposed_entries`, `platform_audit_oldest_pending_age_seconds`, `platform_audit_oldest_failed_age_seconds`; `platform_audit_deliveries_total{operation, outcome, reason}`, `platform_audit_delivery_lag_seconds{operation}`, `platform_audit_invalid_entries_total{reason}` (e.g. `reason="actor"` for an empty or non-UUID `x-user-id`; the write still commits), `platform_audit_errors_total{operation}`, `platform_audit_batch_fallbacks_total{reason}`, `platform_audit_delivery_enabled`, `platform_audit_buffer_entries` / `platform_audit_buffer_dropped_total{reason}` (buffer mode, unused here), and the runner heartbeat `platform_audit_runner_last_tick_timestamp_seconds` / `platform_audit_runner_up` / `platform_audit_runner_stall_threshold_seconds{operation}`. Counters are pre-created at 0; the runner gauges appear once the runner starts.

All of them register onto `gincommon.MetricsRegisterer()`, so one `/metrics` scrape serves HTTP + business + events + pg + audit collectors together; no collector is an OTel `Meter` instrument.

**No compatibility period.** The pre-standard names — the `group_mapping_*` metrics, the `group_mapping:*` recording rules, and the HPA metric `group_mapping_requests_per_second` — were removed outright, not deprecated: neither this service nor any platform library had been deployed, so no dashboard or alert queried them. Nothing emits them, there are no recording-rule aliases, and `deploy/monitoring/prometheus-adapter-rule.yaml` serves only `iam_group_mapping_requests_per_second` (sourced from `platform_http_requests_total`). The old-to-new name table is in [`docs/observability/migration.md`](../observability/migration.md).

**No optimistic-lock-conflict metric is emitted, and this is deliberate** — see §9.1. **Consumer-side metrics this service does not itself emit:** `om:grm`/`om:gdm`/`om:gtrm` cache-miss rate and stale-if-error activation count are emitted by Core, not by this service.

### 11.3 Tracing and logging

OTel traces with W3C Trace Context, identical convention to every sibling service (HLD §12.1), created only through platform-gincommon (`gincommon.InitTracingWithConfig` installs the TracerProvider and propagator; `observability.NewTracer`/`NewPgTracer` wrap `gincommon.NewTracer`/`NewSpanTracer` — no production package imports OpenTelemetry directly) — a trace through this service typically shows `inbound.http → core.service.<use_case> → outbound.postgres → outbound.valkey (gm:* read/DEL)`, with an additional `outbound.catalog-service` hop appearing only on a GM-4 write that misses `gm:departments` (§6). Tracing SDK bootstrap (`cmd/group-mapping/telemetry.go`'s `setupTelemetry`) calls `gincommon.InitTracingWithConfig(TracingConfig{ServiceName, BuildVersion, Domain, Environment, Logger})` with values already resolved in Go — **not** `InitTracingFromEnv`'s env-var-reading convention, and not `InitTracing(service, version, endpoint)`, which would take the trace domain and environment from `OBSERVABILITY_DOMAIN`/`APP_ENV` (rev 2.24); tracing warnings and OTel SDK errors reach the service logger rather than stderr. The OTLP endpoint is not overridden, so gincommon reads `OTEL_EXPORTER_OTLP_ENDPOINT` itself (default `localhost:4317`) — so startup never has to round-trip already-known values through the process's own environment (`os.Setenv`) purely to feed a function that reads them back out again (revision 2.17: a prior implementation did exactly that, mutating `APP_ENV`/`APP_NAME`/`OTEL_SERVICE_NAME`/`BUILD_VERSION`, with no functional benefit since every real deployment already sets them explicitly). Logging is one Zap-backed logger built once in `main.go` via `platform-gincommon/pkg/logger.NewLogger(observability.NormalizeEnvironment(ENVIRONMENT))` — JSON to stdout in production, a dev-console format for `ENVIRONMENT=dev`/`development`/`local` (normalized to `dev` first; gincommon itself only treats `dev`/`local` as development) — matching `iam-user-profile`'s and `iam-org-membership`'s own wiring, and passed into every layer (HTTP middleware, the SQS consumer, the core services, `catalogclient`) with no adapter code at any boundary. Unwired paths and `main()`'s fatal exit use `observability.FallbackLogger`/`ReportFatal`, which build the same logger from `ENVIRONMENT` (default `production`), normalized — not gincommon's `logger.Default()`, which reads `APP_ENV`/`ENVIRONMENT` raw. The startup line reports `BUILD_VERSION` (else the ldflags value), the same version the metrics carry. Logs scraped to Loki carry `trace_id`, `request_id`, `tenant_id` (this service, unlike Document 2's Catalog Service, is genuinely tenant-scoped, §10.1), and the `tenant_admin`/`tenant_owner` principal's `sub` for every GM-2/GM-4/GM-5 write (§7.5).

### 11.4 Health

`GET /healthz` — liveness, `200 {"status":"ok"}`, never inspects an external dependency. *(2.32)* It returns `503 {"status":"unhealthy","audit_runner":"stalled"}` while platform-audit's outbox runner loop has stopped making progress (`Runner.Alive`, passed to `NewRouter` as its `liveness` argument), so the kubelet restarts the pod; the runner stays alive through an Audit Log or database outage. The runner is **never** part of `/readyz` — an Audit Log outage only grows the backlog (platform-audit §11.6). `GET /readyz` — checks Postgres, Valkey, and the Catalog Service concurrently via a shared `Pinger` interface within a 2 s budget (below the probe's 3 s `timeoutSeconds`). **Only Postgres gates readiness** (revision 2.20): its failure returns `503` with `checks.postgres: "error"`. The Postgres check is pgcommon's `Pool.Health` (`cmd/group-mapping/readiness.go`): a saturated pool whose server answered a query within the last 10 s is reported ready without a ping (busy, not down — pinging through a full pool timed out on every pod at once under login load) and leaves `iam_group_mapping_db_up` untouched; every other result comes from a real ping and sets `iam_group_mapping_db_up`, so a saturated pool whose server stopped answering fails and drives the gauge to 0 (`GroupMappingDatabaseDown`). A Valkey or Catalog failure is reported as `"degraded"` (overall `status: "degraded"`, still `200`) — every read falls back from Valkey, and only GM-4 needs the Catalog, so gating on either would let one soft-dependency outage pull every pod from the Service and take GM-I1 down with it. The soft checks are cached for 30 s so pods don't list the Catalog's departments on every probe. `/readyz` failing is this service's own primary detection signal for the "Group Mapping Service DB down" and equivalent rows in §9.3's failure table, and is the trigger condition for the first row of §11.6's alert table below.

### 11.5 Dashboards

The service's own dashboard ships with the chart (`deploy/helm/group-mapping/dashboards/group-mapping.json`, provisioned by `templates/grafana-dashboard.yaml`; flat copy `deploy/monitoring/grafana-dashboard.json`): HTTP (request rate, 5xx ratio, latency by route, GM-I1 latency against SLO-1's 100 ms, handler timeouts), Business (reconcile writes, cache hit ratio, GM-I1 calls, offboarding cascade), the SQS consumer (failures by reason, duplicates/unknown types, Tier 1 `platform_messages_*`, and a "Queue backlog" panel of `platform_queue_depth`/`platform_dlq_depth` — graphed only, the backlog alerts read CloudWatch until those gauges are ratified), and Postgres (pgcommon pool and query panels). Beyond it, a "Group Mapping / JIT Config" Grafana folder: **Requests & Writes** (request rate/latency for GM-1 through GM-I1 by route, cache hit ratios); **JIT Resolution Health** (cross-service panel, sourced from Core's own metrics: `om:grm`/`om:gdm`/`om:gtrm` cache-miss rate and stale-if-error fallback activation count, GM-I1 latency/error rate as observed by the caller); **Tenant-Offboarding Cleanup** (`tenant-lifecycle-groupmap-q` consumer lag, DLQ depth, cascade-delete outcome).

### 11.6 Alerts

Alerts are defined in `deploy/helm/group-mapping/templates/prometheusrule.yaml`, with flat copies in `deploy/monitoring/app-alerts.yml` (application alerts) and `deploy/monitoring/slo-rules.yml` (SLO recording rules and burn-rate alerts); `validate-chart.sh` fails on drift between them and runs the promtool tests in `deploy/monitoring/tests/`. Severity is `page`, `warning`, or `ticket`; `page` is the one pageable severity (routing and inhibit rules: `deploy/monitoring/alertmanager/routing.example.yaml`).

| Alert | Condition (summary) | Severity |
|---|---|---|
| `GroupMappingDown` | No `up{job="group-mapping"} == 1` for 2 m | page |
| `GroupMappingReplicasMissing` | Fewer scraped instances than `autoscaling.minReplicas` (3 in `values-production.yaml`, 2 by default) for 5 m | warning |
| `GroupMappingNotReady` | No available replica (kube-state-metrics) for 2 m, unless already explained by `GroupMappingDatabaseDown`/`GroupMappingDown` | page |
| `GroupMappingDatabaseDown` | `iam_group_mapping_db_up` = 0 on every pod while pods are up, 3 m | page |
| `GroupMappingHighErrorRate` / `…CriticalErrorRate` | 5xx ratio (probes excluded) > 5 % for 5 m / > 20 % for 2 m, with a traffic floor | warning / page |
| `GroupMappingCatalogServiceUnavailable` | 5xx on `PUT …/group-mappings/departments` (GM-4) only, 5 m | warning |
| `GroupMappingRequestTimeouts` | `iam_group_mapping_request_timeouts_total` (handler-answered `503 request_timeout`) **or** gincommon's `platform_http_request_timeouts_total` (no handler answer) increasing, 5 m (revision 2.25) | warning |
| `GroupMappingResolutionCanceledHigh` | > 5 % of GM-I1 calls `canceled` for 10 m | warning |
| `GroupMappingResolutionHotPathLatency` | GM-I1 p95 > 100 ms for 5 m | warning |
| `GroupMappingHighLatency` / `…CriticalLatency` | Overall p99 > 2 s for 10 m / > 10 s for 5 m | warning / page |
| `GroupMappingCacheHitRatioLow` | A cache key's hit ratio < 30 % over 15 m, with a traffic floor, for 30 m | warning |
| `GroupMappingCacheInvalidationFailures` | Any `iam_group_mapping_cache_invalidation_failures_total` increase in 15 m | warning |
| `GroupMappingOffboardingCascadeFailing` | Any cascade `result="error"` in 30 m — the GDPR deletion path | page |
| `GroupMappingSQSReceiveErrors` / `GroupMappingSQSDeleteErrors` | `platform_dependency_request_seconds_count{dependency="sqs", outcome="error"}` for `receive_message` / `delete_message`, 10 m | warning |
| `GroupMappingPurgeMessageMalformed` | Any `platform_messages_failed_total{reason="malformed"}` in 15 m — a purge body that is not a valid envelope, forwarded to the DLQ by platform-events before `Handle`, so the purge was not applied | page |
| `GroupMappingPurgeMessageDeadLettered` | Any `iam_group_mapping_dead_lettered_messages_total{reason!="schema_violation"}` or `platform_messages_failed_total{reason="decode_error"}` in 15 m — a lost purge is a missed GDPR deletion (revision 2.21) | page |
| `GroupMappingDLQForwardFailing` | `platform_messages_failed_total{reason="dead_letter_error", queue="tenant-lifecycle-groupmap-q"}` > 0 in 15 m — a dead-letter handler or DLQ forward failed on the **offboarding** queue only (scoped in revision 2.28; catalog consumer's intentional error return is excluded); SQS's redrive is the backstop | warning |
| ~~`GroupMappingAuditWriteFailing`~~ | *(2.27, removed in 2.32)* Read `iam_group_mapping_audit_write_failures_total`, which is gone with the best-effort AL-5 goroutine. Audit delivery is alerted on by platform-audit's own rules (`PlatformAudit*`, below) | — |
| `GroupMappingCatalogInvalidationFailing` | >50% of `iam_group_mapping_catalog_invalidations_total` are `result="error"` sustained for 15 m — `gm:departments` invalidations are failing; GM-4 may validate against stale catalog data for up to 600s. Likely cause: Valkey unreachable | warning |
| `GroupMappingConsumedSchemaViolation` | Any `iam_group_mapping_dead_lettered_messages_total{reason="schema_violation"}` in 15 m — producer/consumer schema drift (§7.3) | page |
| `GroupMappingOffboardingQueueStalled` | Source queue's oldest message > 900 s (CloudWatch via YACE) for 10 m | warning |
| `GroupMappingOffboardingDLQGrowing` | `tenant-lifecycle-groupmap-q-dlq` has visible messages for 5 m | ticket |
| `GroupMappingSQSCloudWatchMetricsAbsent` | The CloudWatch exporter's SQS series for the queue or its DLQ are absent for 30 m | ticket |
| `GroupMappingConsumerHandlerErrors` | `platform_messages_failed_total{reason=~"handler_error\|handler_panic"}` increasing for 10 m — the consumer's handler keeps failing before any message exhausts its retries (revision 2.25) | warning |
| `GroupMappingDBPoolSaturated` | Worst pod's pool utilization (`iam_group_mapping:db_pool_utilization:ratio`, from `platform_db_pool_connections`/`platform_db_pool_max_connections`) > 90 % for 10 m | warning |
| `GroupMappingDBPoolAcquireErrors` | Worst pod's pool-acquire error ratio > 5 % for 5 m | page |
| `GroupMappingDBQueryErrorRatioHigh` | > 5 % of Postgres statements failing (`platform_db_queries_total`) for 10 m | warning |
| `GroupMappingDBQueryLatencyHigh` | Postgres statement p99 > 1 s for 10 m | warning |
| `GroupMappingDBRetriesExhausted` | Any `platform_db_transaction_retries_exhausted_total` increase in 15 m | warning |
| `GroupMappingDBSlowQueriesSustained` | `platform_db_slow_queries_total` > 0.1/s for 15 m | ticket |
| `GroupMappingSLO1_GMI1LatencyFastBurn` / `…SlowBurn` | SLO-1 (GM-I1 within 100 ms) burning 14.4× over 5 m and 1 h / 6× over 6 h and 30 m | page / ticket |
| `GroupMappingSLO2_WriteErrorRateFastBurn` / `…SlowBurn` | SLO-2 (write-path server errors) multi-window burn, with a traffic floor (revision 2.22) | page / ticket |
| `GroupMappingSLO3_OffboardingErrorRateElevated` | SLO-3 (offboarding cascade error rate) elevated | ticket |

Core's own stale-if-error activation (`om:*:stale`) and its GM-I1 error rate as observed by the caller are alerted on in Core, not here (§11.5). Alerts that read a `proposed` registry metric carry `metric_status: proposed` (§11.2) — among them the six `GroupMappingDB*` alerts, which read the `platform_db_*` families through four `iam_group_mapping:db_*` recording rules (rule group `group_mapping_postgres`). In total there are 36 alerts: 31 application alerts in `app-alerts.yml` and 5 SLO burn-rate alerts in `slo-rules.yml`.

Every alert links (`runbook_url`) to its section of [`docs/observability/runbooks.md`](../observability/runbooks.md) — `alerts.runbookBaseURL` (`https://github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/blob/main/docs/observability/runbooks.md`) plus `#<lower-cased alert name>`; `validate-chart.sh` fails if an anchor is missing. Procedures not tied to an alert (deploy/rollback, startup refused, stale `TenantMembershipsPurged` refused, accepted risks, backup/restore) are in [`docs/runbooks.md`](../runbooks.md).

*(2.32)* **platform-audit's reference rules** (recording, SLO and `PlatformAudit*` alerts over the outbox runner — backlog, delivery failures, `not_admitted`, parked entries, delivery disabled, runner stalled/absent) are loaded as a second PrometheusRule, `templates/prometheusrule-platform-audit.yaml`, rendering `files/platform-audit.rules.yml` vendored verbatim from the library with `<service>` = `env.APP_NAME`, `<environment>` = `env.APP_ENV`, `<mode>` = `outbox_deliver`. They have no flat copy in `deploy/monitoring/` (the drift check skips the `-platform-audit` rule; `validate-chart.sh` checks it renders with every placeholder filled and passes `promtool check rules`), and their `runbook_url`s are the library's own (`docs/observability/runbook.md` in platform-audit). Service-specific notes are in `docs/observability/runbooks.md`, "Audit delivery (platform-audit)".

---

## 12. Configuration

Configuration is a flat map of literal environment variable names (`deploy/helm/group-mapping/values.yaml`'s `env:`), not a nested `groupMappingConfig`-style structure — matching how `cmd/group-mapping/config.go` loads them via plain `os.Getenv` calls, one per field:

```yaml
# deploy/helm/group-mapping/values.yaml (excerpt)
replicaCount: 2                      # §13.1
env:
  ENVIRONMENT: "production"
  APP_ENV: "prod"                    # gincommon's OTLP TLS / sampling / log-format defaults only
  APP_NAME: "group-mapping"          # the metrics `service` label; must stay group-mapping (§11.2)
  OBSERVABILITY_DOMAIN: "iam"
  HTTP_PORT: "8080"                  # METRICS_PORT / INTERNAL_HTTP_PORT are rendered from service.*Port
  VALKEY_ADDR: "valkey.group-mapping.svc.cluster.local:6379"
  VALKEY_TLS: "false"
  VALKEY_ALLOW_NO_AUTH: "true"
  CATALOG_SERVICE_BASE_URL: "http://catalog-service.catalog.svc.cluster.local:8080"
  PG_BOUNCER_MODE: "true"            # §3.3.2/§4.3
  PG_STATEMENT_TIMEOUT: "5s"
  PG_LOCK_TIMEOUT: "3s"
  PG_MAX_CONNS: "20"                 # PG_MIN_CONNS unset = 0 (PgBouncer manages the server pool)
  SQS_QUEUE_URL: ""                  # tenant-lifecycle-groupmap-q (§7.1)
  AWS_REGION: "us-east-1"
  CONSUMER_CONCURRENCY: "4"
  SQS_VISIBILITY_TIMEOUT: "60s"
  SQS_HANDLER_TIMEOUT: "30s"
  SQS_DRAIN_TIMEOUT: "35s"
  SQS_QUEUE_DEPTH_INTERVAL: "60s"
  OTEL_EXPORTER_OTLP_ENDPOINT: "otel-collector.observability.svc.cluster.local:4317"
  OTEL_EXPORTER_OTLP_INSECURE: "true"  # set explicitly: gincommon's default follows APP_ENV
  OTEL_TRACES_SAMPLER_RATIO: "0.1"     # likewise
  # (2.32) platform-audit outbox mode — AUDIT_SOURCE_SERVICE defaults to, and
  # must be, iam-group-mapping; other AUDIT_* keep the library defaults.
  AUDIT_LOG_BASE_URL: "http://iam-audit-log.iam.svc.cluster.local:8080"
  AUDIT_LOG_TIMEOUT: "5s"
# DATABASE_URL / VALKEY_PASSWORD / VALKEY_USERNAME / AUDIT_DRAINER_DATABASE_URL (2.32) come from envFromSecret,
# not this map; MIGRATION_DATABASE_URL reaches only the migration Job (§4.4).
```

**Full variable reference**, matching `iam-lld-user-profile.md` §12's own `Var | Default | Notes` table shape:

| Var | Default | Notes |
|---|---|---|
| `HTTP_PORT` | `8080` | Public API server port (GM-1..GM-6, `/healthz`, `/readyz`, docs) |
| `INTERNAL_HTTP_PORT` | `8081` | GM-I1-only listener (§5.3, §10.2); the chart renders it from `service.internalPort` |
| `METRICS_PORT` | `9090` | `/metrics` server, separate port from the public API; `HTTP_PORT`, `INTERNAL_HTTP_PORT`, and `METRICS_PORT` must all differ or startup fails |
| `DATABASE_URL` | — (required) | Postgres DSN for the `group_mapping_app` runtime role; from `envFromSecret`, not the flat map above. Parsed by `pgcommon.ConfigFromEnv()` (§3.3.2), not this service's own code |
| `PG_HOST`/`PG_PORT`/`PG_USER`/`PG_PASSWORD`/`PG_DBNAME`/`PG_SSLMODE` | `localhost`/`5432`/—/—/—/`require` | DSN parts used only when `DATABASE_URL` is unset (`ConfigFromEnv()`) |
| `PG_MAX_CONNS`/`PG_MIN_CONNS`/`PG_SLOW_QUERY_THRESHOLD` | `10`/`0`/`200ms` (the chart sets `PG_MAX_CONNS=20` and leaves `PG_MIN_CONNS` unset, which means 0 behind PgBouncer; each GM-I1 call holds one connection for one transaction) | Pool sizing + the WARN-log threshold for `LoggerAdapter` (§3.3.2). A `PG_MAX_CONNS`/`PG_MIN_CONNS` that is not a valid integer fails startup |
| `MIGRATION_DATABASE_URL` | — (**required** when `MIGRATE_ONLY` or `RUN_MIGRATIONS` is true; no fallback to `DATABASE_URL`/`PG_*`) | DSN this service applies its own migrations against (§4.4). Under Helm it lives only in the migration Job's Secret; with `migration.enabled=false` the pods need it (`migration.existingSecret`, or a required `envFromSecret` key). Must bypass PgBouncer and hold DDL privileges — never `group_mapping_app` |
| `RUN_MIGRATIONS` | `true` | Apply migrations in-process at startup (§4.4); the Helm chart sets `false` when its migration Job is enabled |
| `MIGRATE_ONLY` | `false` | Apply migrations and exit — the Helm migration Job's mode; `CATALOG_SERVICE_BASE_URL`/`SQS_QUEUE_URL` not required |
| `PG_STATEMENT_TIMEOUT` / `PG_LOCK_TIMEOUT` | `5s` / `3s` | Per-transaction `statement_timeout` / `lock_timeout` (`set_config(..., true)`), honored with `DATABASE_URL` and behind PgBouncer; malformed values fail startup |
| `PG_BOUNCER_MODE` | `true` | Forces transaction-local RLS GUC binding (§3.3.2, §4.3) — deliberately not `platform-pgcommon`'s own `false` default; an explicit `false` fails startup |
| `WRITE_CONCURRENCY` | `4` | Concurrent GM-2/GM-4/GM-5 reconciles per pod (1–64); a write waits for a slot without holding a DB connection, and one whose deadline expires while queued fails `503 request_timeout` |
| `VALKEY_ADDR` | `localhost:6379` | Valkey/Redis address |
| `VALKEY_PASSWORD` | `""` | Valkey auth password; from `envFromSecret` |
| `VALKEY_USERNAME` | `""` | Valkey ACL user (ElastiCache RBAC); optional `envFromSecret` key (revision 2.21) |
| `VALKEY_TLS` | `false` | In-transit TLS to Valkey — required by ElastiCache with transit encryption (revision 2.21) |
| `VALKEY_ALLOW_NO_AUTH` | `false` | In production, startup requires `VALKEY_PASSWORD` and `VALKEY_TLS=true` unless this is `true` (only for a cache no other workload can reach) |
| `CATALOG_SERVICE_BASE_URL` | — (required) | Base URL of the Catalog Service (§6, GM-4 department validation) |
| `SQS_QUEUE_URL` | — (required) | `tenant-lifecycle-groupmap-q` queue URL (§7.1) |
| `CATALOG_SQS_QUEUE_URL` | `""` (optional) | SQS URL for `catalog-groupmap-q`; when set, starts `CatalogConsumer` (§7.1). When unset, `gm:departments` relies only on its 600s TTL |
| `CATALOG_SQS_VISIBILITY_TIMEOUT` | `SQS_VISIBILITY_TIMEOUT` (60s default) | VisibilityTimeout of `catalog-groupmap-q`. Platform-events extends a message's visibility while the catalog handler runs. Defaults to `SQS_VISIBILITY_TIMEOUT` so both queues share 60s unless independently tuned. Validated ≥1s / ≤12h. Must start with `https://` or `http://` does not apply — this is a duration, not a URL |
| `CATALOG_ROLES_SQS_QUEUE_URL` | `""` (optional) | *(ADR-0009, 2.33)* SQS URL for `catalog-groupmap-roles-q`; when set, starts `RolesConsumer` (§7.1). When unset, `gm:roles` relies only on its 600s TTL — a role retirement will not invalidate the cache until TTL expiry. Required when `CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT` is set |
| `CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT` | `SQS_VISIBILITY_TIMEOUT` (60s default) | *(ADR-0009, 2.33)* VisibilityTimeout of `catalog-groupmap-roles-q`. Same posture as `CATALOG_SQS_VISIBILITY_TIMEOUT`. Validated ≥1s / ≤12h |
| `AUDIT_LOG_BASE_URL` | `""` (chart: `http://iam-audit-log.iam.svc.cluster.local:8080`) | *(2.32)* Audit Log base URL (`http(s)://host[:port]`, no path) the platform-audit outbox runner delivers AL-5 entries to. Empty disables delivery: entries still enqueue and wait in `pending_audit_entries` (`PlatformAuditDeliveryDisabled`). Read by platform-audit's `config.FromLookup` (`loadAuditConfig`), which replaced this service's own parsing of the same names |
| `AUDIT_LOG_TIMEOUT` | `5s` | Bounds each AL-5 request; `1s`–`25s` (platform-audit; startup fails otherwise). Go duration |
| `AUDIT_SOURCE_SERVICE` | `iam-group-mapping` | *(2.32)* AL-5 `source_service`; any other value fails startup (`config.group_mapping.purged` is producer-restricted to it, §7.5) |
| `AUDIT_CALLER_DOMAIN` | `iam` | *(2.32)* platform-audit caller domain (`iam` or `commercial`) |
| `AUDIT_MAX_METADATA_BYTES` | `8192` | *(2.32)* Must equal Audit Log's limit; oversized GM-2/GM-4/GM-5 metadata has `group_names` truncated (§7.5) |
| other `AUDIT_*` | library defaults | *(2.32)* Runner tuning (`AUDIT_DELIVERY_*`, `AUDIT_DISPOSED_RETENTION`, `AUDIT_PURGE_INTERVAL`, …) — platform-audit LLD §12 |
| `AUDIT_DRAINER_DATABASE_URL` | — (**required** in production unless `MIGRATE_ONLY`) | *(2.32)* DSN of `group_mapping_audit_drainer` (§4.3) for the outbox runner's own pool (`audit_drainer`, 2 connections, no tenant GUC); from `envFromSecret`. Unset outside production: the runner is not started (WARN) and entries queue. Production refuses the dev `group_mapping_audit_drainer_dev_password` |
| `AWS_REGION` | `us-east-1` | Region for the SQS client and the DLQ publisher |
| `AWS_ENDPOINT_URL` | `""` | SQS endpoint override (local floci); unset in deployed environments |
| `CONSUMER_CONCURRENCY` | `4` | `events.WithConcurrency` for the SQS consumer (§3.3.3); must be 1–64, malformed values fail startup |
| `STALE_PURGE_OVERRIDE_EVENT_IDS` | `""` | Comma-separated event UUIDs whose `TenantMembershipsPurged` may be applied although older than 8 days (§7.1); logged as a warning at startup. Procedure: `docs/runbooks.md`, "Stale TenantMembershipsPurged refused" |
| `APP_NAME` | `group-mapping` | Service name on metrics (`service` label), traces, and logs; platform-gincommon derives the `iam_group_mapping_` prefix from it and refuses any other (§11.2) |
| `BUILD_VERSION` | the `-ldflags` value, else `dev` | `platform_build_info{version}` and the trace resource version |
| `SQS_QUEUE_DEPTH_INTERVAL` | `60s` | platform-events' queue/DLQ backlog sampler (`WithQueueDepthMetrics`); `0s` disables, below `10s` fails startup |
| `SQS_VISIBILITY_TIMEOUT` / `SQS_HANDLER_TIMEOUT` / `SQS_DRAIN_TIMEOUT` | `60s` / `30s` / `35s` | The queue's own visibility timeout (1s..12h) / one message's processing bound / how long shutdown waits for in-flight messages; `SQS_DRAIN_TIMEOUT` must be ≥ `SQS_HANDLER_TIMEOUT` (§7.1) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` | OTLP/gRPC collector endpoint, bare `host:port` (no scheme); read by gincommon itself, not passed by this service |
| `OTEL_EXPORTER_OTLP_INSECURE` | read by platform-gincommon (TLS on unless `APP_ENV` is `dev`/`local`) | Plaintext vs. TLS to the collector; the chart sets `true` (the in-cluster collector has no TLS listener) |
| `OTEL_TRACES_SAMPLER_RATIO` | read by platform-gincommon | Trace sampling ratio; the Helm chart sets `0.1` |
| `OTEL_TRACES_IGNORE_REMOTE_PARENT_SAMPLED` | `false` (chart sets it explicitly) | Read by platform-gincommon. `false` honours an incoming `traceparent`'s sampled flag (ParentBased), which is right because every caller is a platform service; `true` re-samples such spans so an outside caller cannot force 100% sampling |
| `LOG_LEVEL` | `debug` in dev, else `info` (chart: `info`) | Read by platform-gincommon's logger: `debug`/`info`/`warn`/`error` |
| `LOG_SAMPLING` | `false` (chart sets it explicitly) | Read by platform-gincommon's logger; `true` enables Zap sampling, which could drop audit lines |
| `ENVIRONMENT` | `production` | One of `dev`, `development`, `local`, `test`, `staging`, `production` (anything else fails startup). Gates the docs-surface default (below), the production-only startup guards, and the logger's dev-console vs. production-JSON format; normalized to `dev`/`test`/`staging`/`prod` for the metrics `environment` label (§11.2) |
| `DOCS_ENABLED` | `false` | Exposes the docs surface (§5.3) when `ENVIRONMENT=production`; always on otherwise |
| `DOCS_AUTH_TOKEN` | `""` | If set **and** in production, requires `Authorization: Bearer <token>` on every docs route (constant-time compare). Production startup fails when `DOCS_ENABLED=true` without it |

`DOCS_ENABLED`/`DOCS_AUTH_TOKEN` are the one pair of variables this table adds relative to earlier revisions of this document — they gate the `/`, `/docs`, `/swagger/*any`, `/asyncapi`, `/asyncapi.yaml` routes §5.3 lists, which no prior revision of this section mentioned at all.

Not everything is externalized this way: the SQS dead-letter observe threshold `WithMaxReceiveCount(4)` (§7.1, `internal/adapter/inbound/consumer/options.go`), the `processed_events` retention window (8 days, `cmd/group-mapping/main.go`) and its hourly sweep, the consumer's 8-day `maxEventAge`, and the HTTP shutdown timeout (20 s, §13.7) are compiled Go constants, not Helm values — changing any of them today requires a code change and redeploy, not a config update. `gm:mappings:{tenant}:local`'s 120 s TTL and `gm:departments`' 600 s TTL (§6) are likewise compiled into the cache adapter, not externalized.

Secrets: the RDS Postgres connection string (`DATABASE_URL`; the migration Job's `MIGRATION_DATABASE_URL`) the Valkey credentials (`VALKEY_PASSWORD`, optional `VALKEY_USERNAME`), and *(2.32)* the audit drainer role's DSN (`AUDIT_DRAINER_DATABASE_URL`), plus `DOCS_AUTH_TOKEN` when the production docs surface is enabled — nothing else: this service never calls Keycloak directly (§3.1), and its outbound HTTP dependencies (the Catalog Service, §6, and — via the platform-audit runner — Audit Log, §18.3) are mesh-internal and authenticated by mesh identity, not credentialed via a separate secret. Managed via the platform's existing External Secrets Operator convention. Configuration is validated at startup, failing fast on an invalid or missing required value.

---

## 13. Deployment and Scaling

### 13.1 Topology

Runs in the `iam` namespace alongside its sibling services, at 2 replicas by default (`replicaCount`/`autoscaling.minReplicas`; the production overlay `values-production.yaml` sets the HPA's `minReplicas: 3`, one per AZ — sizing still tracked as an open confirmation item, **GM-Q2**, §16), behind a Pod Disruption Budget. GM-I1 terminates no public ingress — mesh-only, mTLS-authenticated (§10.2); GM-1 through GM-6 sit behind the platform's standard authenticated ingress.

### 13.2 Repository and package layout

`yourorg/group-mapping-jit-config`, one-repo-per-microservice, following the identical Clean Architecture layout every sibling service uses (§3).

### 13.3 Scaling triggers

| Signal | Action |
|---|---|
| GM-I1 request rate exceeds what 2 replicas comfortably serve (bounded by SSO-tenant login rate) | Add replicas; no per-tenant sharding to rebalance — RLS provides logical isolation, not physical partitioning |
| `gm:departments`/`gm:mappings:{tenant}:local` cache hit ratio drops sustained | Investigate Valkey health before adding replicas |
| `tenant-lifecycle-groupmap-q` consumer lag grows sustained | Investigate SQS consumer throughput/DB contention on the cascade-delete path |
| Sustained CPU/memory > 70% | Revisit replica count — indicates load beyond this document's MVP assumptions |
| HPA (`templates/hpa.yaml`, when `autoscaling` is enabled) | Scales on CPU/memory utilization and, when `autoscaling.targetRPSPerReplica` is set, the custom metric `iam_group_mapping_requests_per_second` (prometheus-adapter, from `platform_http_requests_total`); the pre-standard `group_mapping_requests_per_second` was removed with no compatibility period and is not served (§11.2) |

### 13.4 Environments

Dev, staging, and production follow the platform-wide isolation model. Staging seeds its own independent set of group-mapping rows and its own `tenant-lifecycle-groupmap-q` subscription, so destructive testing of the full-replacement reconcile and the tenant-offboarding cascade-delete never touches production data.

### 13.5 CI/CD

Seven GitHub Actions workflows, mirroring every sibling IAM service's convention (`iam-lld-user-profile.md` §13's own CI/CD bullet):

- **`ci.yml`** — on push/PR to `main`: `validate-test` + `validate-quality` + `validate-chart` in parallel (a `changes` job skips the expensive jobs for Markdown/mermaid-only commits, except `docs/observability/runbooks.md` and `docs/observability/metric-registry.md`, which the chart gate checks), then `build-image` (Hadolint, Buildx build, no push), `trivy` (CRITICAL/HIGH CVE scan, SARIF + SBOM), `smoke` (image smoke tests), `pr-summary`; on push to `main` only, a final `push` job builds+pushes to GHCR with Cosign keyless signing and self-verification.
- **`validate-test.yml`** (reusable) — `make test-ci` (unit + integration + RLS, `-race`, merged coverage) gated at a **98% statement-coverage threshold** (merged coverage ~99.8%, database error paths covered by fault injection in `test/integration/db_fault_test.go`); `go-arch-lint` (§3.2's dependency rules); Swagger staleness check; `make test-e2e`.
- **`validate-quality.yml`** (reusable) — `gofmt`, `go mod tidy` drift check, `go vet`, `golangci-lint`, `govulncheck`, *(2.32)* `make audit-typecheck` (platform-audit's `audittypecheck`, warnings only), a Dockerfile base-image digest-pin check, and a custom grep rejecting any non-transaction-local `SET app.tenant_id` in source (the CI-enforced counterpart to §14.5's RLS test suite).
- **Chart gate — `.github/scripts/validate-chart.sh`**, run in CI by `validate-chart.yml` (job `Validate / Chart`, which gates the image push) and runnable locally: Helm lint and three renders (default, exposed, production), kubeconform, `promtool check rules` and `promtool test rules`, drift between the rendered `PrometheusRule` and `deploy/monitoring/*.yml`, every alert's `runbook_url` anchor in `docs/observability/runbooks.md`, the chart's `fail()` guards, and the metrics standard (`check-metrics-standard.py` and `render-metric-registry.py --check` — the same checks as `make metrics-check`, §11.2).
- **`scheduled-security.yml`** — nightly `make vuln-check` (govulncheck) on the default branch and a Trivy scan of the latest released image.

**Local gates mirroring CI:** `.githooks/pre-commit` (installed by `make setup` / `make install-hooks`) runs `tidy → fmt-check → vet → lint` on every commit. `.githooks/pre-push` runs `make trivy` — a full `linux/amd64` Docker image build + Trivy CRITICAL/HIGH/UNKNOWN CVE scan — on every `git push`, mirroring the `ci.yml` `trivy` job; skippable with `SKIP_TRIVY=1 git push` when Docker is unavailable.
- **`changelog-check.yml`** — fails any PR touching `internal/**`/`api/**`/`deploy/**`/`cmd/**` that doesn't also modify `CHANGELOG.md`.
- **`release.yml`** — on a `v*.*.*` tag: validate → cross-compile release binaries → multi-arch Docker build+push with SLSA provenance + SBOM → Cosign sign+verify → a **deploy-gate** job (`helm upgrade --install --wait --atomic`, then a 120 s Prometheus 5xx-rate health check with automatic `helm rollback` above 1%) → GitHub Release publication.

**Container image:** multi-stage `Dockerfile`, `golang:1.26.10-bookworm` builder (digest-pinned) using a transient `go_private_token` build secret to resolve the private `BCBP-SOLUTIONS-FZC-LLC` module graph, final stage `gcr.io/distroless/static-debian12:nonroot` (digest-pinned, no shell, `nonroot` uid/gid 65532) — `CGO_ENABLED=0`, `-trimpath`. `make pin-base-images` maintains the pinned digests; CI rejects any un-pinned `FROM`.

### 13.6 DR and backup posture

Mirroring `iam-lld-user-profile.md` §13.1's own DR/backup subsection shape. This service's database (`group_mapping`) sits on the platform's shared RDS PostgreSQL Multi-AZ instance (§4), inheriting that instance's automated backup and point-in-time-recovery posture — there is no service-specific backup job. Recovery time is dominated by the shared RDS instance's own failover characteristics, not by anything this service's own code does. Because all three mapping tables are pure configuration with no `deleted_at`/soft-delete state (§4, §15.1) and are re-derivable from a tenant admin's own records if ever lost, this service carries no independent disaster-recovery runbook beyond the platform-wide RDS restore procedure — a gap worth flagging explicitly rather than silently assuming parity with a stateful membership service's own DR posture, but not treated as blocking (tracked informally, not under a `GM-Q#` id, since no cross-team decision is needed to close it — only a documentation pass on the shared RDS runbook, which is out of this document's scope).

### 13.7 Graceful shutdown

`cmd/group-mapping/main.go` runs the public HTTP server (`HTTP_PORT`), the internal GM-I1 server (`INTERNAL_HTTP_PORT`), the metrics server, the SQS consumer(s), *(2.32)* platform-audit's outbox runner (when `AUDIT_DRAINER_DATABASE_URL` is set; a loop that exits on its own is logged and fails `/healthz`), and the `processed_events` cleanup loop (first sweep after up to 1 minute of startup jitter, then hourly) under one `errgroup`, plus a dedicated shutdown-waiter goroutine that blocks on the process context (`SIGINT`/`SIGTERM` via `signal.NotifyContext`). All three HTTP servers are built with `ReadHeaderTimeout: 5s`, `WriteTimeout: 30s`, `IdleTimeout: 120s` (the public and internal API servers additionally set `ReadTimeout: 10s`, revision 2.20, bounding slow-body clients the header timeout does not cover) — the `requestTimeout = 15s` deadline (gincommon `Config.RequestTimeout`, §5.1) is deliberately well under `WriteTimeout` so a slow downstream call is canceled and answered with an explicit response before the server's own write budget would otherwise truncate the connection.

On shutdown, the waiter goroutine builds a **fresh** `context.Background()` with `httpShutdownTimeout` (20 s — longer than the 15 s request timeout, so an in-flight request finishes before the pool is drained under it; deliberately not derived from the already-canceled group context) and, in order:

1. `httpServer.Shutdown(shutdownCtx)` and `internalServer.Shutdown(shutdownCtx)`, concurrently — stop accepting new requests, drain in-flight ones.
2. `metricsServer.Shutdown(shutdownCtx)` — same, for `/metrics`.
3. `eventsConsumer.Stop()` — waits for any in-flight handler call to finish before returning. *(2.32)* In parallel, `auditRunner.Stop` on its own fresh context (`auditStopTimeout` 10 s): the row in flight finishes within `AUDIT_LOG_TIMEOUT`, claimed rows are released for the next pod, and undelivered rows stay in `pending_audit_entries` — it adds nothing to the worst case below. Then the catalog consumer's `Stop`, when started.

After `group.Wait()` returns, `main`'s deferred cleanup runs — as Go's `defer` always does — in the **reverse** of the order the `defer` statements were registered during startup: *(2.32)* the audit drainer pool's `DrainAndClose` (2 s, `auditDrainerCloseTimeout`, after the runner has stopped) first, then `valkeyClient.Close()`, then `pgPool.DrainAndClose` (10 s timeout — waits for in-flight `Pool.WithConn` callbacks; repository transactions go through `pgcommon.RunInTx`, which pgcommon does not track, so those are bounded instead by HTTP shutdown finishing first, the consumer's `Stop`, and the per-transaction `statement_timeout`), then the telemetry shutdown last (the tracing shutdown returned by `gincommon.InitTracingWithConfig`, then `gincommon.Shutdown(logger)`, which flushes the Zap logger's buffered writes and the TracerProvider). There is no `MeterProvider` to shut down (§3.3.1), no event outbox to drain, and no publisher to stop (§3.3.3, §7.2) — this is the full shutdown sequence, not an abbreviated one. The whole sequence (5 s `preStop` + 20 s HTTP + 35 s SQS drain + 12 s catalog drain + *(2.32)* 2 s audit drainer pool drain + 10 s pool drain = 84 s worst case; the audit runner's `Stop` runs in parallel with the SQS drain and adds nothing) stays inside the chart's 90 s termination grace period (`terminationGracePeriodSeconds: 90`, raised from 80 in revision 2.28 to restore the 8 s margin after the catalog consumer's drain was added); *(2.32)* the margin is now 6 s.

---

## 14. Testing Strategy

This service's testing surface sits between Document 2's (no RLS, no real event consumer) and a full membership service's — it has RLS and a genuine event subscription, but no membership state and no outbound event of its own. Two properties are worth designing tests around specifically: the full-replacement reconcile semantics (§5.4, transferred verbatim from P15-1..5/P29-1..5) and the RLS/GUC bridge (§4.3), since it is genuinely new code, not a lifted pattern with an existing test suite to inherit.

### 14.1 Unit tests

Table-driven, `core/service` use cases tested against mocked repository interfaces. Coverage: the uniqueness/many-to-one invariants (GDRM-1/2, GTRM-1/2, GDM-1), rejection of a `role_id` resolving to `member` or an inactive role on GM-5 (`domain.CatalogRole.IsAssignable()`, ADR-0009 — the old `chk_gtrm_no_member`-backed `role_code='member'` check is replaced), and the full-replacement reconcile's upsert-present/delete-absent logic for all three tables. Unit tests live beside production code (no `test/unit/` directory). `cmd/group-mapping/metrics_contract_test.go` (`TestMetricsContract_ScrapeMatchesInventory`) scrapes the real `/metrics` wiring and checks it against `deploy/monitoring/metrics-inventory.yaml` — types, labels, the required `domain`/`service`/`environment` labels, `version` only on `platform_build_info`, and no prohibited label (§11.2).

### 14.2 Integration tests

`testcontainers`-based (Postgres + Valkey, plus a local SQS-compatible container — floci — for §7.1's inbound consumer; **rev 2.26:** `consumer_queue_depth_floci_test.go` checks `platform_queue_depth`/`platform_dlq_depth` against it, since platform-events silently skips sampling without initialized metrics). Coverage: the full-replacement reconcile against real Postgres for all three tables, `gm:departments` cache population from a mocked Catalog Service response, and the tenant-offboarding cascade-delete consumer against a redelivered/duplicate event (confirming `processed_events` dedup). **Rev 2.19:** `test/integration/consumer_floci_test.go` runs the consumer's real `consumer.Options` against a floci SQS queue with production's redrive policy — a Glue-framed `TenantMembershipsPurged` reaches `Handle` header-stripped and is deleted (fails without `WithConsumerCodec`), and an always-failing message is seen by `Handle` exactly 4 times, observed once by `DeadLetterHandler`, then redriven to the DLQ (failed with the old `WithMaxReceiveCount(5)`: the handler never fired). `test/integration/consumer_dlq_floci_test.go` drives the full `Pipeline` against floci SQS: a schema-violating purge is forwarded to the DLQ on first delivery through platform-events' `DLQPublisher`, a valid purge passes through the inbox and the cascade, and a Glue-framed message never reaches the handler without the codec. *(2.32)* `audit_outbox_test.go` covers the audit outbox: one `pending_audit_entries` row per committed GM-2/GM-4/GM-5 PUT (including an empty diff) and none on rollback, a non-UUID actor never failing the write, oversized `group_names` truncation, the purge's single entry across redelivery, RLS on the table for the app role, the app role's enqueue access, and the runner delivering from the `group_mapping_audit_drainer` role to an `audittest.Server`; `audittest.RequireKnownTypes` checks every type in `port.AuditEntryTypes` against Audit Log's taxonomy (blocking), and `make audit-typecheck` repeats it as warnings in `validate-quality.yml`. `audit_roles_test.go` covers `VerifyRuntime` outbox drift, the membership refusals (including the migration's), `VerifyDrainerRuntime`, and the down migration keeping RLS on; `audit_fault_test.go` injects faults (an enqueue DB error rolls the write back, purge delete/lock errors, an `ApplySchema` error). The testcontainers fixture gives the drainer role its dev login.

### 14.3 Contract tests

**HTTP contract** (§5.3): every GM-1 through GM-I1 shape validated in CI against the byte-identical shapes §4.2.4 commits to relative to the old P-14/15/16/17/29 handlers. **AsyncAPI contract (GM-Q7 resolved, revision 2.28):** `validate-chart.yml` now runs `make schema-validate` (schema-gov, Docker) on every PR and push — `packages: read` permission and a `docker/login-action` step authenticate to ghcr.io so the private `platform-schemagov:0.4` image is accessible. This step fails on extract drift (the checked-in `schemas/*.json` diverge from `api/asyncapi.yaml`) and on schema violations. Combined with the consumer's own schema tests (`schema_validator_internal_test.go`, `pipeline_test.go`), schema drift is caught in CI on every change.

### 14.4 End-to-end tests

A single chain, run against staging: tenant admin configures a `group_dept_role_mappings` row (GM-2) and a `group_tenant_role_mappings` row (GM-5) → a federated SSO login carrying a matching group assertion triggers I-10 → I-10's cache miss calls GM-I1 → asserts the resulting `dept_memberships`/`tenant_roles` rows land in Core exactly as §8.2's sequence describes → a second login within the 600 s TTL window resolves entirely from Core's cache, with **zero** additional GM-I1 calls.

### 14.5 RLS test cases (canonical)

Mirroring `org_membership_lld_5.md`'s own canonical RLS suite, adapted to this service's tables and its own GUC bridge (§3.3.2/§4.3):

```sql
-- Case 1: Missing GUC → 0 rows
RESET app.tenant_id;
SELECT count(*) FROM group_dept_role_mappings;  -- expect: 0

-- Case 2: Cross-tenant write rejected
SET LOCAL app.tenant_id = 'aaaaaaaa-...';
INSERT INTO group_dept_role_mappings (tenant_id, keycloak_group_name, role_code)
VALUES ('bbbbbbbb-...', 'senior-engineers', 'reviewer');  -- expect: ERROR

-- Case 3: group_dept_mappings — many-departments-per-group visibility
SET LOCAL app.tenant_id = 'aaaaaaaa-...';
SELECT count(*) FROM group_dept_mappings WHERE keycloak_group_name = 'senior-engineers';  -- expect: only tenant A's rows

-- Case 4: group_tenant_role_mappings write with wrong tenant rejected (ADR-0009: role_id uuid replaces role_code)
SET LOCAL app.tenant_id = 'aaaaaaaa-...';
INSERT INTO group_tenant_role_mappings (tenant_id, keycloak_group_name, role_id)
VALUES ('bbbbbbbb-...', 'Tender-Admins', '<tender-admin-role-uuid>');  -- expect: ERROR
```

**Case 5 — no cross-tenant GUC leak across a pooled connection** (mirroring RLS-6). Run against a pool pinned to **a single backend** (`MaxConns=1`, or a testcontainer PgBouncer in transaction mode) so the two transactions below are forced onto the **same** reused connection:

```
1. As tenant A: RunInTx { set app.tenant_id=A (is_local); INSERT a group_dept_role_mappings row for A } → COMMIT
2. As tenant B: RunInTx { set app.tenant_id=B (is_local); SELECT count(*) FROM group_dept_role_mappings }
   → assert count sees ONLY B's rows, ZERO of A's.
3. As tenant B on the same backend, WITHOUT any GUC set (simulate a query that forgot to bind):
   SELECT count(*) FROM group_dept_role_mappings → assert 0 (RLS-2 fail-closed), NOT A's leftover rows.
4. Attempt, as B, an UPDATE of A's row by id → assert 0 rows affected.
```

CI also greps this service's codebase for a non-`LOCAL` `SET app.tenant_id` as a forbidden pattern, exactly as RLS-6 requires of Core.

*(2.32)* `test/rls/audit_outbox_rls_test.go` extends the suite to `pending_audit_entries`: a cross-tenant insert is denied, a missing or empty GUC fails closed, no GUC leaks across a pooled connection, the drainer role reaches only the outbox, and the app and drainer roles are unrelated (no membership either way).

### 14.6 Migration tests

Every migration in §19 is tested for forward-only application against a snapshot of the previous schema version, with each of the four Wave-2 cutover stages tested independently in staging before running against production.

### 14.7 Chaos and failure-injection tests

Two scenarios worth deliberately injecting: (1) a GM-I1 call failure coinciding with Core's `om:grm`/`om:gdm`/`om:gtrm` primary **and** stale-if-error cache both being empty — verified as part of Core's own chaos-testing surface, since the fail-open assertion in §9.3/§9.5 lives in I-10's code; and (2) a redelivered `TenantMembershipsPurged` event arriving after this service's own cascade-delete has already completed for that tenant — confirming the `processed_events` dedup ledger makes the redelivery a true no-op.

---

## 15. GDPR, Data Lifecycle, and Compliance

### 15.1 What PII actually passes through this service

None directly. All three tables hold Keycloak group *names* (administrator-chosen configuration strings, e.g. `senior-engineers`, `Tender-Admins`), a department ID, and a role code — no `user_id`, no email, no name, no attribute describing an individual data subject. The `tenant_admin`/`tenant_owner` principal's identity is captured in this service's audit trail and structured logs (§11.3) for accountability — provenance metadata about who made a configuration change, not personal data this service holds *about* a data subject. *(2.32)* The same applies to `pending_audit_entries`: an entry holds the actor's IdP subject (a UUID) and group names until delivered, or, if parked, until an operator disposes of it.

### 15.2 This service's role in tenant offboarding and GDPR erasure

Real, and narrow. Unlike Document 2's Catalog Service (no tenant-scoped row at all), this service **does** hold tenant-scoped rows, and they are exactly what §8.4's cascade-delete removes on a `TenantMembershipsPurged` signal. The rows carry no PII (§15.1), so their removal is a data-hygiene and FK-loss-mitigation concern, not itself a privacy-erasure obligation — but the cascade still runs unconditionally on offboarding.

### 15.3 Data residency

All three tables live in the platform's single active region alongside every other IAM service's database. RLS is an isolation mechanism (§4.3, §10.1), not itself a residency mechanism; residency is governed by the platform-wide region-placement policy applied identically to every tenant-scoped IAM database.

### 15.4 Retention schedule summary

| Data | Retention | Owner |
|---|---|---|
| `group_dept_role_mappings`/`group_tenant_role_mappings`/`group_dept_mappings` rows | Until the tenant's offboarding cascade fires (§8.4); no independent pruning otherwise | This service |
| `processed_events` dedup ledger | 8-day retention, batched-delete pruning (§7.1) | This service |
| Audit-log entries for GM-2/GM-4/GM-5 writes and the tenant-offboarding cascade | Platform general-configuration-change retention tier (§7.5) | Audit Log service |
| `pending_audit_entries` rows *(2.32)* | Until delivered (deleted on success); a parked row keeps the full entry (group names, actor) until an operator requeues, discards or resolves it, and a disposed row is purged after `AUDIT_DISPOSED_RETENTION` (library default 90 days) | This service's database, platform-audit runner |
| `gm:departments` / `gm:mappings:{tenant}:local` cache | 600 s / 120 s TTL, no durable retention (§6) | This service (Valkey) |

---

## 16. Open Questions and Sign-off Register

Following the same classification convention as the sibling LLDs (Groups **A** — cross-document amendments, **B** — product/cross-team decisions to confirm, **C** — resolved, **D** — deferred), with items under the **GM-Q#** prefix, distinct from this document's decision register (**GM-D#**, §22). None of the items below blocks this document's "Approved for implementation" status.

### Group A — Cross-document amendments

**GM-Q1 — The `om:gtrm` cache-key addition (§6, GM-D4) is this document's proposal for code in Core's repository, not a confirmed Core commitment.** *(§6)* **Status: Proposed** — needs Core Org & Membership's confirmation before their cache-population code is implemented.

**GM-Q6 — This §2.0 renumbering breaks Document 1's and Document 4's existing section-number cross-references into this document** *(revision history, above)*. **Status: Proposed** — needs a follow-up pass on `01-hld-delta-decomposition.md` and `04-tender-acl-service-lld.md` to repoint their "Document 3 §…" references at this document's new section numbers (or, preferably, at the stable `GM-D#`/`GM-EVT#`/`GM-FAIL#` IDs that survived the renumbering unaffected).

### Group B — Product / cross-team decisions to confirm

**GM-Q2 — Two-replica capacity sizing and the proposed §11.1 SLO figures are this document's own judgment, not confirmed by SRE.** *(§11, §13.1)* **Status: Proposed.**

**GM-Q3 — The tenant-offboarding cascade-delete (§8.4/§7.1) has no monitoring-confirmed "cleanup complete" signal.** *(§7.1, §11.5)* **Status: Proposed** — needs agreement on whether a per-tenant cascade-completion audit-log entry is sufficient, or a dedicated reconciliation report is required.

**GM-Q5 — Cross-database ENUM drift between this service's local `dept_role`/`tenant_role` copies and Core's own types has no automated detection.** *(§4.1)* **Status: Proposed** — needs agreement on whether a CI cross-repo check is worth building, or whether documentation-level discipline is accepted as sufficient given how rarely these ENUMs change.

~~**GM-Q7 — `schema-gov validate` was not wired into CI.**~~ **Resolved (revision 2.28):** `validate-chart.yml` now runs `make schema-validate` with `packages: read` + `docker/login-action` on every PR and push. Schema drift between `api/asyncapi.yaml` and the embedded `schemas/*.json` is now caught automatically.

### Group D — Deferred decisions (not blocking implementation)

~~**GM-Q4 — Active (push-based) invalidation of `gm:departments` on a Catalog Service department change.**~~ *Resolved (revision 2.27, GM-OMA-12):* `CatalogConsumer` now subscribes to `catalog-groupmap-q` (when `CATALOG_SQS_QUEUE_URL` is set) and calls `cache.InvalidateDepartments` on every `DepartmentCatalogChanged` event — explicit push-based invalidation. The 600s TTL remains as the self-healing fallback when the consumer is not started.

### Group C — Resolved (recorded for traceability)

Decisions already made are tracked in **§22** as **GM-D1** through **GM-D8** and are not duplicated here.

---

## 17. Appendix — Error Taxonomy

Every error response from this service is an RFC 9457 problem (`Content-Type: application/problem+json`) written by `platform-gincommon/v2` (`gincommon.AbortWithProblem`) — including `404` for an unknown route and `405` for a wrong verb on a known path (`engine.NoRoute`/`engine.NoMethod`, `router.go`). The service defines no error model, DTO, middleware or serializer of its own. Each business code is registered once with `problem.MustType("iam-group-mapping", name, title, status, CODE)` in `errors.go` (`domainTypes`, keyed by the `domain.ErrCode*` constant): the status is fixed per code, the `errorCode` a client branches on is the domain code in UPPER_SNAKE, the type URI is `{base}/iam-group-mapping/{name}`, and `detail` is the `domain.Error`'s own message (a sentence the service wrote — never infrastructure error text, which stays in `Cause` and the logs). Cross-cutting errors use the platform types (`problem.New*Error`, `problem.Type*`). Unclassified failures are a `500 INTERNAL_ERROR` with no `detail`, logged with their cause and `traceId` (revision 2.31; before it, every code was sent as the platform's generic `errorCode` with the domain code in `detail`).

```jsonc
{
  "type": "https://errors.company.com/iam-group-mapping/invalid-role",
  "title": "Invalid Role",
  "status": 400,
  "detail": "role_id resolves to the member role, which cannot be assigned via a group mapping",
  "instance": "/api/v1/tenants/3fa85f64-5717-4562-b3fc-2c963f66afa6/group-mappings/tenant-roles",
  "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
  "errorCode": "INVALID_ROLE",
  "tenantId": "3fa85f64-5717-4562-b3fc-2c963f66afa6",
  "timestamp": "2026-10-21T10:00:00Z"
}
```

**Business codes** (`domain.ErrCode*` → `problem.MustType`, domain `iam-group-mapping`):

| `errorCode` | HTTP | Meaning |
|---|---|---|
| `INVALID_ROLE` | 400 | GM-5 request contains a `role_id` that resolves to the `member` role (never assignable via a mapping, `domain.CatalogRole.IsAssignable()` returns false) or to an unknown/inactive role UUID. *(ADR-0009, 2.33)* Replaces the old `role_code = 'member'` check and the removed `chk_gtrm_no_member` DB backstop. |
| `INVALID_REQUEST` | 400 | A well-formed body or path with an invalid value — a malformed `:id` tenant UUID, an unknown `dept_role`, a non-UUID `department_id` or `role_id`, an empty/over-long/null-byte `keycloak_group_name`, or a case-insensitive duplicate group name. |
| `ROLE_ASSIGNMENT_FORBIDDEN` | 403 | GM-5 by a caller without `tenant_owner` that adds, changes, or removes a `tenant_owner` mapping (§10, revision 2.21). |
| `MAPPING_CONFLICT` | 409 | A concurrent write to the same tenant+table: `lock_timeout` expired waiting for another reconcile's advisory lock (`55P03`, in `lockTenantTable` only), or a residual `23505 unique_violation` / retry-exhausted deadlock or serialization failure (§9.1). Safe to retry (revision 2.20). A `55P03` anywhere else — e.g. a read stuck behind a migration's DDL lock — is `DB_UNAVAILABLE` (revision 2.21). |
| `DEPARTMENT_NOT_IN_CATALOG` | 422 | GM-4 write references a `department_id` not found (or not active) in `gm:departments` at write time (GDM-2/GM-D3); `detail` lists the offending IDs. |
| `CATALOG_SERVICE_UNAVAILABLE` | 503 | GM-4 write rejected because the live department-validity check (§6) could not reach the Catalog Service and `gm:departments` is cold; or *(ADR-0009, 2.33)* GM-5 write rejected because `gm:roles` is cold and the Catalog Service is unreachable (§6.5). |
| `DB_UNAVAILABLE` | 503 | A Postgres connectivity/resource failure — classified by `wrapConnErr` (`tenanttx.go`) entirely through pgcommon's helpers: `IsConnectionException`/`IsInsufficientResources` (class 08/53), `IsOperatorIntervention`/`IsSystemError` (class 57/58; `query_canceled` is `REQUEST_TIMEOUT` instead), `IsLockNotAvailable` outside the reconcile lock (e.g. a read stuck behind a migration's DDL lock), or `IsPoolClosed` — so no handler ever inspects a raw driver error. |
| `REQUEST_TIMEOUT` | 503 | A `statement_timeout` cancellation (`57014`) or the request's own deadline expiring — a slow request, distinguishable from an outage in monitoring (revision 2.22; previously an unexplained 500). |
| `CLIENT_CLOSED_REQUEST` | 499 | The caller canceled the request (`context.Canceled`) — not a server failure, kept out of the 5xx SLOs. |

**Platform codes** (`platform-gincommon/v2` types, domain `platform`):

| `errorCode` | HTTP | Meaning |
|---|---|---|
| `VALIDATION_FAILED` | 400 | `gincommon.ShouldBindJSON` rejected the body: empty or malformed JSON, or a failed `binding:` tag — GM-I1's `groups[]` missing or over 1000 entries, a PUT body whose `mappings` key is missing, misspelled, `null`, or over 500 entries, or a mapping entry missing `keycloak_group_name`/`role_code` (GM-2)/`role_id` (GM-5, ADR-0009)/`department_id` (GM-4). Field failures are listed in `validationErrors`. |
| `UNAUTHORIZED` | 401 | No `RequestContext` resolvable, or (GM-D9) `x-tenant-id` is not a valid UUID — a gateway misconfiguration, not a caller error; also a missing/wrong docs bearer token in production. |
| `FORBIDDEN` | 403 | Caller lacks `tenant_admin`/`tenant_owner`, **or** (GM-D9) `rc.TenantID` doesn't equal the `:id` path parameter — both return the identical code/status so a caller cannot distinguish which check failed. |
| `NOT_FOUND` / `METHOD_NOT_ALLOWED` | 404 / 405 | Unknown route / wrong verb on a known path. |
| `PAYLOAD_TOO_LARGE` | 413 | A request body over the 1 MiB cap (`maxBodySize`). |
| `UNSUPPORTED_MEDIA_TYPE` | 415 | A POST/PUT/PATCH request with a non-empty body whose `Content-Type` isn't `application/json`. |
| `INTERNAL_ERROR` | 500 | Unhandled failure — a DB error mid-transaction on a reconcile, or mid-cascade on the tenant-offboarding consumer. No `detail`. |

`optimistic_lock_conflict` is **not applicable to this service** (§9.1, §11.2) — stated here only to make the absence explicit.

No error code in this table has drifted from what §5 (API Contract), §8 (Key Request Flows), and §9 (Failure Handling) already state.

---

## 18. Integration Details

This service's integration surface is small by design (§2.3): one inbound caller, two outbound dependencies (the Catalog Service, synchronous for GM-4 only, and Audit Log, reached asynchronously by the platform-audit outbox runner since 2.32), and two inbound event types. Mirroring `iam-lld-org-membership-service.md` §18's per-service breakdown plus a closing cross-service dependency table, restated here rather than left scattered across §6–§9 — no new claim is introduced in this section that §6, §7.1, §8, and §9.5 don't already state.

### 18.1 Integration with `iam-org-membership` (Core)

| Direction | Mechanism | Description |
|---|---|---|
| Core (I-10) → This | HTTP `POST /internal/tenants/:id/group-resolution {groups[]}` (**GM-I1**) | SAML/OIDC JIT resolution: returns `{dept_mappings[], dept_role_mappings[], tenant_role_mappings[]}` for the given Keycloak group names, always a live read across all three tables (GM-D3, never cached on this side — §6, §8.5.4). Core caches the result in `om:grm`/`om:gdm`/`om:gtrm` (600 s TTL); this service has no visibility into, and no invalidation authority over, that cache (§6.3). |
| Core → (events) → This | `TenantMembershipsPurged` on `tenant-lifecycle-groupmap-q` (§7.1) | Tenant-offboarding cascade-delete trigger — Core is this event's sole producer (§8.4, §8.5.5). |

Core is this service's **only** caller of any kind — GM-1 through GM-6 are reached directly by tenant admins through the platform's authenticated ingress, not by Core, and GM-I1 is reached by no other service. §9.5 states in full why a synchronous call on this edge is an acceptable trade-off despite Core's own I-8 hot path tolerating no new cross-service dependency at all: I-10 sits two hops downstream of the login itself (§8.3), with a 600–800 ms budget two orders of magnitude looser than I-8's 15/30 ms.

### 18.2 Integration with `iam-catalog-admin` (Catalog Service)

| Direction | Mechanism | Description |
|---|---|---|
| This (GM-4 only) → Catalog | HTTP `GET /internal/departments` | Department-catalog validity check for `group_dept_mappings` writes (§6, §8.5.3) — the one outbound call this service makes to any other service. Cache-aside on `gm:departments` (600 s TTL); a cold-cache miss with the Catalog Service unreachable fails the write closed (`503 catalog_service_unavailable`); a warm cache lets the write proceed even while the Catalog Service is down (GM-D3). |

This is deliberately the **only** outbound dependency this service has (§2.3, §3.1) — GM-1/GM-2/GM-3/GM-5/GM-6 and GM-I1 touch no other service at all. `port.CatalogClient`, implemented by `internal/adapter/outbound/catalogclient/client.go` (`ValidateDepartments`, `Ping`), is mesh-internal and mTLS-authenticated, carrying W3C `traceparent` propagation (§11.3) but no credential beyond mesh identity (§12).

### 18.3 Integration with `iam-audit-log` (Audit Log service — platform-audit outbox, 2.32)

| Direction | Mechanism | Description |
|---|---|---|
| This (GM-2/GM-4/GM-5 and the purge cascade) → Audit Log | HTTP (AL-5), from platform-audit's `auditoutbox.Runner` | *(2.32)* The entry is enqueued into `pending_audit_entries` in the change's own transaction (§7.5) and delivered asynchronously, with retries, by the in-process runner on the `group_mapping_audit_drainer` pool. Audit Log availability never delays, fails or rolls back a write; an outage grows the backlog. Audit Log admits only the principal `cluster.local/ns/iam/sa/iam-group-mapping`, so the chart sets `serviceAccount.name: iam-group-mapping` explicitly and opens `networkPolicy.egress.auditLog` (8080); until Audit Log admits it in an environment, deliveries wait as `not_admitted`. Go-live per environment: Audit Log's `internalCallerPrincipals`/`networkPolicy.internalCallers` admit it and `Client.Probe` from a pod returns `ProbeAdmitted`. *(Before 2.32: a best-effort POST in a detached goroutine after the 200, cap-50 semaphore, no retry — an entry was lost on any failure.)* |

### 18.4 Cross-service dependency table

Every synchronous edge this service participates in, with its budget and failure posture (mirrors  §18.10's shape):

| Contract | Caller → Callee | Path | Latency budget (p99) | Posture on failure | Ref |
|---|---|---|---|---|---|
|  (GM-I1) | Core (I-10) → This | §18.1 | ≤50 ms | Fail-open on the caller's side — a cache/stale-if-error miss defers one login's new JIT grant, never blocks the login (§9.3, §9.5, GM-FAIL-1) | §8.1, §9.5 |
|  | This (GM-4) → Catalog | §18.2 | ≤30 ms | Cache-miss only; fails GM-4 writes closed on a cold cache, never touches GM-1/2/3/5/6/I1 | §6.4, GM-D3 |
| AL-5 (audit entries) | This (GM-2/4/5, purge cascade) → Audit Log | §18.3 | not latency-critical — off the request path (outbox runner) | *(2.32)* Entries wait in `pending_audit_entries` and are retried; parked entries (`failed`) wait for an operator (IAM platform team, `group-mapping audit-admin`); `skew`/`not_admitted` entries wait and deliver on their own once the cause is fixed. Never fails a write | §7.5 |
|  (inbound event) | Core → This | §7.1, §8.4 | at-least-once, not latency-sensitive | Idempotent cascade-delete on redelivery (GM-EVT-3); a missed/delayed event leaves inert rows, no live authorization gap (GM-FAIL-4) | §9.3 |

**No edge in this table touches Core's I-8 hot path** — the same property `iam-lld-org-membership-service.md` §18.10 states for its own decomposition-era additions, restated here from this service's side: GM-I1 is called only from I-10, which is itself two hops downstream of login (§8.3), and the Catalog Service call is confined to a single admin-facing write endpoint (GM-4).

---

## 19. Migration Strategy

Follows Document 1 §11/§19 Wave 2 at the cross-service level; table/endpoint detail here.

1. **Expand.** Stand up Group Mapping Service and its `group_mapping` database, including the new `platform-pgcommon` RLS/GUC bridge (§3.3.2, §4.3). One-time export (or logical replication) of Core's current `group_dept_role_mappings`/`group_tenant_role_mappings`/`group_dept_mappings` rows. Core's tables and P-14 through P-29 handlers remain fully live throughout.
2. **Refactor I-10 first, before cutting over the admin endpoints.** Deploy Core's I-10 handler to call GM-I1 (behind the `om:grm`/`om:gdm`/`om:gtrm` cache, sourced from the replicated copy in the new service) while GM-2/GM-4/GM-5 writes still land on **Core's** original tables (dual-write window). This order — refactor the *reader* before the *writer* — lets I-10's new call path be validated in production against real traffic before any admin write path changes at all.
3. **Cut over writes.** Repoint GM-1 through GM-6 at the new service; Core's original P-14/15/16/17/29 handlers return `410 Gone` for one release. Replication is retired once monitoring confirms zero writes to Core's copies.
4. **Contract.** Drop `group_dept_role_mappings`/`group_tenant_role_mappings`/`group_dept_mappings` from Core's schema; remove the retired handlers permanently (IDs never reused, matching the I-6/I-7 precedent).

**Rollback:** reversible through the end of step 3 by repointing I-10 and the admin endpoints back at Core's still-live tables. Post-contract, rollback requires restoring from the pre-drop snapshot and replaying any Group-Mapping-Service-only writes since cutover.

### Backward-compatibility summary

| Table | New system of record | Read path | Write path | Backward-compat plan |
|---|---|---|---|---|
| `group_dept_role_mappings` | Group Mapping Service | GM-1, GM-I1 | GM-2 | Byte-identical GM-1/GM-2 shapes to P-14/P-15 |
| `group_tenant_role_mappings` | Group Mapping Service | GM-6 (new), GM-I1 | GM-5 | GM-5 identical to P-29; GM-6 additive, no behaviour change to existing callers |
| `group_dept_mappings` | Group Mapping Service | GM-3, GM-I1 | GM-4 | Byte-identical GM-3/GM-4 shapes to P-16/P-17; `fk_gdm_department` becomes a write-time cached validity check |

---

## 20. Operational Considerations

Mirroring `iam-lld-org-membership-service.md` §20's shape — topics an on-call engineer needs, restated here rather than left scattered across §6, §7.1, §9.3, §11, and Appendix C. No new behavior is introduced in this section; each topic cross-references the section that already states it in full.

### 20.1 Tenant-offboarding cascade health

`tenant-lifecycle-groupmap-q` consumer lag (`GroupMappingOffboardingQueueStalled`) and `tenant-lifecycle-groupmap-q-dlq` depth (`GroupMappingOffboardingDLQGrowing`) are the two signals that matter (§11.2, §11.6), with `iam_group_mapping_dead_lettered_messages_total{reason}` saying why each message got there. A DLQ'd message either failed on all 5 deliveries allowed by the queue's `maxReceiveCount=5` (`reason="retries_exhausted"`; `DeadLetterHandler` logs the 5th, `message exhausted retries`) or was a permanent reject forwarded on first delivery (`schema_violation`, `malformed_envelope`, `payload_mismatch`, `stale_purge`, §7.1) — for those, fix the cause (or, for `stale_purge`, follow `docs/runbooks.md` "Stale TenantMembershipsPurged refused") before redriving — redriving is always safe, since the delete is idempotent by construction (`DELETE ... WHERE tenant_id = $1`, GM-EVT-3, §9.2) — never a data-loss risk, only a delayed cleanup (GM-FAIL-4). See §24.C.1 for the full recovery runbook.

### 20.2 Cache health — `gm:departments` and `gm:mappings:{tenant}:local`

Both caches are advisory (GM-FAIL-3): Postgres, via the Catalog Service for `gm:departments`, is always authoritative. `gm:departments` is TTL-only — no active push from the Catalog Service on a department change (§6.3, GM-D3) — so a sustained `department_not_in_catalog` rejection for a department the Catalog Service shows as active is a cache-staleness symptom, not a defect; §24.C.2 documents the manual-evict runbook for the rare case the 600 s window is genuinely too slow. `gm:mappings:{tenant}:local` is invalidated synchronously on every successful GM-2/GM-4/GM-5 write (§6.3), so it should never observably lag a tenant admin's own writes.

### 20.3 Catalog Service dependency health

GM-4 is this service's only outbound-dependent write path (§18.2). A sustained Catalog Service outage overlapping a cold `gm:departments` cache produces a run of `503 catalog_service_unavailable` on GM-4 only — GM-1/2/3/5/6 and GM-I1 are entirely unaffected, since none of them call the Catalog Service (§9.3, §18.3). The §11.6 alert `GroupMappingCatalogServiceUnavailable` (5xx on GM-4 only, sustained 5 minutes) is the detection signal; this is a Catalog Service incident surfacing here, not a defect in this service.

### 20.4 RLS violation monitoring

This service does not implement a `rls_violation_log`/`rls_check_tenant()` SECURITY DEFINER forensic-logging wrapper the way `iam-user-profile` does (GM-D8, §22) — a deliberate scope reduction for three small, low-write-volume configuration tables, not an oversight. RLS enforcement itself (§4.3) is unaffected; there is simply no dedicated cross-tenant-access audit trail beyond the standard Postgres/application logs and the `requireOwnTenant` (GM-D9) 403 response an operator would see in request logs for any attempted cross-tenant call.

### 20.5 Cross-service dependency & degradation matrix

Every write/admin/JIT-resolution path and its posture on a dependency failure — GM-1/GM-3/GM-6 reads have **no** synchronous cross-service dependency at all (Postgres + Valkey only, GM-FAIL-2):

| Operation | Sync dependency | Posture | On dependency failure | Ref |
|---|---|---|---|---|
| GM-2/GM-5 (dept-role / tenant-role reconcile) | none | n/a | Ordinary DB-only failure mode (`500` on a Postgres error, §9.3) | §8.5.2 |
| GM-4 (dept reconcile) | Catalog Service (`GET /internal/departments`) | fail-closed on a cold cache; cache + last-known-good on a warm one | `503 catalog_service_unavailable` only when both the cache is cold and the Catalog Service is unreachable | §8.5.3, §18.2 |
| GM-I1 (JIT resolution) | *(this service is the callee)* | — | This service down blocks only *new* JIT grants for federated logins; Core's I-10 falls through to its own cache/stale-if-error tier and the login itself always completes (§9.5, GM-FAIL-1) | §9.3, §18.1 |
| Tenant-offboarding cascade (consumer) | none (Postgres + Valkey only) | async, idempotent | A stalled consumer strands inert rows for an already-offboarded tenant — never a live authorization gap (GM-FAIL-4) | §8.4, §20.1 |
| Audit entries for GM-2/GM-4/GM-5 and the purge cascade *(2.32)* | none — enqueued in the write's own transaction; Audit Log is called later by the outbox runner | async, at-least-once, keyed | An Audit Log outage only grows `pending_audit_entries` (`PlatformAudit*` alerts); never fails or delays a write; never part of `/readyz` | §7.5, §18.3 |

The pattern is the same one `iam-lld-org-membership-service.md` §20.5 draws for its own decomposition-era additions: every edge this service owns is either cache-fronted, fail-open on the caller's side, or asynchronous — none is a synchronous dependency capable of taking down another service's hot path.

---

## 21. Performance Considerations

Mirroring `iam-lld-org-membership-service.md` §21's shape. This service's endpoint set is small and none of it sits on a platform-wide hot path (§9.5), so the performance story is short: three cheap, tenant-scoped tables, one cache-aside read path, one cache-fronted outbound dependency, and one resolution path that is deliberately never cached.

### 21.1 GM-1 / GM-3 / GM-6 — cache-aside reads

Cache hit (`gm:mappings:{tenant}:local`, 120 s TTL): a single Valkey `GET` plus deserialize, sub-millisecond. Cache miss: `loadFullSnapshot` reads all three tables concurrently (an `errgroup` of three `withTenantTx SELECT ... WHERE tenant_id=$1`, one per small, tenant-scoped table, no join) and repopulates the key with `SET NX` — budgeted at 40 ms p99 (§11.1) with substantial headroom, since these tables hold at most a few hundred rows per tenant in the expected case (§4).

### 21.2 GM-2 / GM-4 / GM-5 — full-replacement reconcile writes

Each write takes a transaction-scoped advisory lock keyed by table and tenant (`pg_advisory_xact_lock(hashtextextended('<table>:<tenant>', 0))`) before reading the current rows and computing `domain.Reconcile` (§4's `reconcile.go`, §8.5.2, §9.1) — this serializes concurrent writers for the *same tenant and table* only, including a tenant's first write when there are no rows to lock; writes for different tenants never contend. Budgeted at 100 ms p99 for GM-2/GM-5 (no outbound call) and 150 ms p99 for GM-4 (includes the Catalog Service round trip on a cache miss, §11.1) — both single-transaction operations — one bulk `DELETE ... WHERE id = ANY($1::uuid[])`, one `UPDATE ... FROM unnest(...)` for retained-but-changed rows, and one `INSERT ... SELECT FROM unnest(...)` for new rows — against tables sized in the hundreds of rows per tenant, not the thousands. Per pod, at most `WRITE_CONCURRENCY` (default 4) reconciles run at once (§12).

### 21.3 GM-I1 — JIT resolution latency

`GroupResolutionRepository.ResolveGroups` (`port.GroupResolver`, §8.5.4) runs the three lookups — each filtered in SQL on the `(tenant_id, group_key)` unique index with `group_key = ANY($2)` — as three statements inside **one** `withTenantTx` on one connection (this replaced three concurrent transactions/connections per login). (`loadFullSnapshot`'s concurrent `errgroup` read of all three tables backs only the GM-1/GM-3/GM-6 cache-miss path, §21.1.) Budgeted at ≤50 ms p99 (§11.1, §18.3) against Core's 600–800 ms end-to-end login SLO — two orders of magnitude of headroom, the central performance argument for keeping GM-I1 a live, uncached read (GM-D3, §9.5) rather than adding a cache layer this service would then have to invalidate on every GM-2/4/5 write.

### 21.4 `gm:departments` cache economics

Department catalogs change at admin cadence — rare relative to GM-4 write volume — so the 600 s TTL absorbs the overwhelming majority of GM-4 writes at zero Catalog Service cost (§6, §18.2), the same reasoning `iam-lld-org-membership-service.md` §21.3 applies to its own `om:grm`/`om:gdm`/`om:gtrm` keys on the other side of this same call.

---

## 22. Decision Register

| # | Decision |
|---|---|
| GM-D1 | This service requires a genuinely new RLS/GUC bridge (reusing `platform-pgcommon`), unlike Document 2's Catalog Service — the one piece of new infrastructure ADR-0007 calls out explicitly for this wave. |
| GM-D2 | `fk_gdrm_tenant`/`fk_gtrm_tenant`/`fk_gdm_tenant`'s `ON DELETE CASCADE` is replaced by an asynchronous tenant-offboarding cleanup consumer, not a synchronous check — this FK loss is not discussed in ADR-0007 but follows directly from the physical split and is closed here rather than left implicit. |
| GM-D3 | `fk_gdm_department` becomes a write-time-only cached validity check against the Catalog Service (via `gm:departments`) — not re-validated on every GM-I1 resolution read, since department-activation authority lives in Core's `tenant_departments`, which I-10 already re-checks when it upserts `dept_memberships`. |
| GM-D4 | The `om:gtrm` cache key is added to close a latent gap in the source LLD, where `group_tenant_role_mappings` was queried on every JIT resolution with no corresponding cache entry (§6). |
| GM-D5 | I-10's failure posture on a Group Mapping Service outage is **fail-open** (§9.3/§9.5), resolving ADR-0007 Action Item 4: a SAML login always completes; only the *new* JIT grant may be deferred. |
| GM-D6 | The rollout order refactors I-10 (the reader) before cutting over the admin write endpoints (GM-2/4/5), so the new cross-service call path is validated against production JIT traffic before any admin-facing behaviour changes. |
| GM-D7 | GM-6 (the new tenant-roles `GET`) is added in this service's own numbering, standing up the read endpoint the source LLD's own documentation gap flagged as missing, rather than retrofitting it into Core first and then moving it. |
| GM-D8 | This service does **not** implement a `rls_violation_log`/`rls_check_tenant()` SECURITY DEFINER forensic-logging wrapper the way `iam-user-profile` does (§4.3) — a deliberate scope reduction for three small, low-write-volume configuration tables, not an oversight. |
| GM-D9 | *(added 2.1)* GM-1..GM-6 require `rc.TenantID` (the gateway-verified caller identity) to equal the `:id` path parameter, in addition to the existing role check — closing a gap where the pre-2.1 design let any tenant's `tenant_admin`/`tenant_owner` read or write any *other* tenant's mappings, since RLS (§4.3) enforces isolation against whatever GUC it is given and cannot independently verify that the given tenant id belongs to the caller. Found by a post-implementation audit, not by design review; the fix is Layer 0 in the tenant-isolation model (§10.1) and is deliberately not applied to GM-I1, which has no per-caller "own tenant" concept (§5.2, §10.2). |
| GM-D10 | *(added 2.2)* `router.go` adopts `gincommon.ObservabilityMiddlewares` (panic recovery, request-id, OTel HTTP span, correlation headers, Prometheus `platform_http_*` metrics, structured logging) and `cmd/group-mapping/telemetry.go` adopts `gincommon.InitTracingWithConfig` (OTLP/gRPC) — resolving a since-2.0 gap between §3.3.1's claim of "identical to every sibling service" and the actual hand-rolled middleware/tracing bootstrap that had existed since this service's first cut, kept specifically to avoid renaming the Prometheus metrics its own alerts depended on. The alert rewrite that had to accompany this closed that trade-off; see the 2.2 revision-history entry for the one precision loss (the 503-specific catalog-unavailable alert can no longer key on the exact status code, only `status_class="5xx"` scoped to its route). |

---

## 23. Appendix B — Glossary

- **JIT provisioning** — the just-in-time creation/update of a user's department and tenant-level role assignments, triggered by a SAML/OIDC group assertion at login time and resolved via this service's three mapping tables (§8).
- **Keycloak group** — an administrator-managed group name in the federated identity provider, asserted at login and matched against this service's `keycloak_group_name` columns; never itself a stored user identity (§15.1).
- **Full-replacement reconcile** — the write model shared by GM-2/GM-4/GM-5: a `PUT` whose body is the tenant's *entire* desired mapping set for that table; rows present are upserted, rows absent are physically deleted, in one transaction (§4, §5.4).
- **Additive-only grant** — the JIT resolution's tenant-role semantics (GTRM-4): a matched `group_tenant_role_mappings` row only ever grants a role in Core's `tenant_roles`, never revokes one; revocation requires an explicit admin action (P-28) in Core.
- **`gm:departments`** — this service's own local cache of the Catalog Service's department catalog, consulted only at GM-4 write time (§6).
- **`om:grm` / `om:gdm` / `om:gtrm`** — Core's consumer-side caches of this service's three mapping tables, populated via GM-I1 on a miss (§6). `om:gtrm` is new as of this extraction (GM-D4).
- **Stale-if-error** — the 24-hour-TTL fallback cache key Core maintains for each of `om:grm`/`om:gdm`/`om:gtrm`, served only when the primary key has expired **and** a live GM-I1 call fails (§6, §9.3).
- **GUC bridge** — the `platform-pgcommon`-provided mechanism binding `app.tenant_id` transaction-locally via `SET LOCAL`, safe under PgBouncer transaction pooling; the one genuinely new piece of infrastructure this wave builds (§3.3.2, §4.3, GM-D1).
- **Cascade-delete (tenant-offboarding)** — this service's asynchronous, idempotent removal of a tenant's rows from all three mapping tables on a `TenantMembershipsPurged` signal, replacing the cross-database `ON DELETE CASCADE` FK loss (§4.2.1, §7.1, §8.4).
- **Document 1 / Document 2 / Document 3 / Document 4** — this decomposition's own shorthand: Document 1 is `01-hld-delta-decomposition.md`; Document 2 is the Catalog / Admin Config Service LLD (Wave 1); Document 3 is this document (Wave 2); Document 4 is the Tender ACL Service LLD (Wave 3).

---

## 24. Appendix C — Operational Runbooks

The procedures below are this document's design-level summaries. The operational runbooks themselves live in the repository: every alert's runbook is a section of [`docs/observability/runbooks.md`](../observability/runbooks.md) (the alert's `runbook_url` anchor, §11.6), and procedures not tied to an alert — deploy and rollback, startup refused (unsafe role or stale schema), stale `TenantMembershipsPurged` refused, accepted residual risks, backup and restore — are in [`docs/runbooks.md`](../runbooks.md).

### C.1 Recovering a stalled or failing tenant-offboarding cleanup

Trigger: `GroupMappingOffboardingDLQGrowing` (`tenant-lifecycle-groupmap-q-dlq` depth > 0), or one of the purge-message pages (`GroupMappingOffboardingCascadeFailing`, `GroupMappingPurgeMessageMalformed`, `GroupMappingPurgeMessageDeadLettered`, `GroupMappingConsumedSchemaViolation`, §11.6) — full procedures under those anchors in `docs/observability/runbooks.md`. Procedure: (1) inspect the DLQ'd message(s) to identify the failing tenant ID and the underlying error (a forwarded permanent reject carries a `DLQReason` attribute, §7.1); (2) if transient, redrive the message from the DLQ back onto the primary queue — the cascade-delete is idempotent (GM-EVT-3), so redelivery is always safe; (3) if a genuine defect, fix and deploy before redriving; (4) confirm via the `iam_group_mapping_tenant_offboarding_cascade_total` metric (§11.2) that the tenant's rows are now zero across all three tables before closing the incident (non-security-bearing, GM-FAIL-4).

### C.2 Forcing a `gm:departments` cache refresh ahead of its TTL

Trigger: a tenant admin's GM-4 write is being rejected with `department_not_in_catalog` for a department the Catalog Service shows as active. Procedure: (1) confirm this is genuinely time-sensitive — most catalog changes can tolerate the documented 600 s window (§6, GM-D3/GM-Q4); (2) if not, use this service's own operational tooling to manually evict the `gm:departments` key; (3) confirm the next GM-4 write succeeds; (4) document the manual evict in the change log.

### C.3 Rolling back a Wave-2 cutover before the Contract step

Trigger: a defect discovered in this service's own behavior after the read or write cutover (§19 steps 2–3) but before the Contract step (§19 step 4) has run. Procedure: (1) repoint I-10 and the GM-1 through GM-6 admin endpoints back at Core's original tables and handlers, which remain live and authoritative until Contract runs; (2) confirm Core's original P-14/15/16/17/29 handlers are still serving correctly; (3) file the defect against this service before attempting cutover again — this rollback path does not exist once Contract has executed.

### C.4 Group Mapping database credential rotation

This service has no third-party credential (§12) — only the standard RDS Postgres connection string. Rotation follows the platform's standard External Secrets Operator rotation hook identically to every sibling service; no service-specific runbook step exists beyond confirming (via §11.5's dashboards) at least one successful RLS-scoped query using the new credential before considering rotation complete.
