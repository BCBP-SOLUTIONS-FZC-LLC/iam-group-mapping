# Changelog

All notable changes to group-mapping-jit-config are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
`.github/workflows/changelog-check.yml` requires every PR touching
`cmd/`, `internal/`, `api/`, or `deploy/` to add an entry under
`## [Unreleased]`; `.github/scripts/verify-changelog-entry.sh` requires a
matching `## [X.Y.Z]` section before a version tag can be released.

## [Unreleased]

### Documentation
- Aligned `docs/lld/iam-lld-group-mapping-jit-config-service.md` §7,
  `ARCHITECTURE.md`, and `README.md` with this session's `api/embed.go`/
  tags/catalog-rendering changes:
  - LLD §7.1/§7.2 gained four-column inbound/outbound summary tables
    matching `iam-lld-user-profile.md` §7.1/§7.4's shape (§7.2's is
    deliberately empty — GM-EVT-1); §7.3 gained `api/embed.go` and
    `components.tags` write-ups; revision history gained a `2.3` entry
    and the header `Version` field (stale at `2.0` since the `2.1`/`2.2`
    amendments) is corrected to match.
  - **Correction:** LLD §14.3 previously asserted the AsyncAPI `receive`
    declaration is "validated in CI against Core's corresponding `send`
    declaration" — false; no CI step invokes `schema-gov` for it
    (already tracked as open in GM-Q7, §16, but contradicted by §14.3's
    own claim until now).
  - `ARCHITECTURE.md`: the layer-model Mermaid diagram (both the inline
    copy and `docs/architecture/mermaid/layer-model.mmd`) gained an
    `api/` node — the new `api/embed.go` package was otherwise invisible
    in the dependency graph; "Schema dependency on the producer"'s stale
    `event_id`/`event_type`/`occurred_at` field names (never matched
    `platform-events`' real `Envelope[T]` wire shape) corrected to
    `id`/`type`/`tenant_id`/`time`; new "Single source of truth,
    embedded once" subsection; "Developer tools" and "Documentation
    assets" updated to describe the Published/Consumed catalog split
    and `api/embed.go`.
  - `README.md`: the `/asyncapi` docs-surface row now mentions the
    Published/Consumed Messages grouping.

- `api/asyncapi.yaml` expanded, using `iam-user-profile`'s
  `api/asyncapi.yaml` as a structural reference, scaled down to this
  service's much narrower receive-only footprint. Added: a `##
  Delivery semantics` / `## Retry & DLQ behavior` / `## Replay &
  recovery` / `## Consumer conformance` write-up in `info.description`
  grounded in `offboarding_consumer.go`, `offboarding_service.go`,
  `cmd/group-mapping/main.go`'s `deadLetterHandler`/
  `WithMaxReceiveCount(5)` wiring, and LLD Appendix C.1's poison-message
  runbook; a `components/tags/consumed` tag (mirroring the platform-wide
  published/consumed tagging convention) applied to the
  `TenantOffboarded` message and its one operation; a
  `securitySchemes.iamRole` entry describing the pod's IRSA role, scoped
  per `deploy/iam/policy.json`; and a `messageTraits.plainJsonEnvelope`
  trait documenting that this service has no Glue wire-format header to
  strip (no Glue client dependency exists in this codebase, §7.4). No
  factual claim already present changed — this is additive documentation
  only, verified against `go build`/`go test ./internal/adapter/inbound/
  http/...` (asyncapi_catalog parses only a handful of known fields via
  `gopkg.in/yaml.v3`, so the added `tags`/`traits`/`securitySchemes` keys
  are inert to that renderer, confirmed by the existing
  `TestAsyncAPICatalog_Renders`/`TestParseAsyncSpec_Valid` suite staying
  green).
- Added a `components/tags/published` entry to `api/asyncapi.yaml`
  (empty today — GM-EVT-1, this service publishes zero events) for
  symmetry with `iam-tender-acl`'s own asyncapi.yaml, which declares the
  unused tag "so the `GET /asyncapi` viewer's Published/Consumed split
  has somewhere to render a message if that ever changes."

### Fixed
- **The `/asyncapi` catalog page never actually grouped `TenantOffboarded`
  under a "Consumed Messages" heading**, even after `api/asyncapi.yaml`
  gained a `components/tags/consumed` tag: this service's hand-rolled
  `asyncMessage` YAML model (`asyncapi_catalog.go`) had no `Tags` field at
  all, so the tag was silently dropped on parse and the page always
  rendered a single untitled "Messages" section with a hardcoded
  `RECEIVE` badge. Ported `iam-tender-acl`'s `isConsumed()`/
  `splitAsyncMessagesByDirection()` pattern: `asyncMessage` now decodes
  `tags`, and the page renders "Published Messages"/"Consumed Messages"
  as two independent sections (each omitted when empty), with the
  message badge (`SEND`/`RECEIVE`) now derived from the tag instead of
  hardcoded. As a side effect, replaced the hardcoded
  `asyncMessageOrder`/`asyncSchemaOrder` name lists with a walk over
  `s.Comps.Messages`/`s.Comps.Schemas` directly (mirroring
  `iam-tender-acl`'s own rationale) — a future message or schema added to
  `api/asyncapi.yaml` now always renders, with no matching code change
  required here. Verified against the real embedded spec: the page now
  contains `Consumed Messages` and `id="messages-consumed"`, and
  `Published Messages` correctly stays absent since no message carries
  that tag yet.

### Changed
- **Retired the hand-synced duplicate AsyncAPI spec.** `api/asyncapi.yaml`
  is now embedded exactly once, by a new `api/embed.go`
  (`//go:embed asyncapi.yaml` → `api.AsyncAPISpec`), mirroring
  `iam-tender-acl`'s own `api/embed.go` pattern. Previously this service
  kept a second, manually-synced copy at
  `internal/adapter/inbound/http/asyncapi.yaml` (embedded there instead,
  refreshed via `make docs-sync`) — that copy is deleted,
  `handler_docs.go`'s `serveAsyncAPISpec` and `asyncapi_catalog.go`'s
  `loadAsyncSpec` now both read `api.AsyncAPISpec` directly, and the
  `docs-sync` Make target (along with every reference to it in
  `CONTRIBUTING.md`, `.github/pull_request_template.md`, and this LLD's
  package-tree diagram) is removed — there is nothing left to drift out
  of sync. `go build ./...` and `go test ./internal/adapter/inbound/
  http/...` both pass unchanged.

### Fixed
- `api/asyncapi.yaml`'s `TenantOffboardedPayload` schema corrected against
  an LLD/AsyncAPI/code cross-check: the `time` field's description claimed
  "this service does not use it for any ordering/recency decision — it
  just logs it," which is false — `offboarding_consumer.go`'s `Handle`
  never references `env.Timestamp` at all, in any form. Also added the
  `ip_address`/`user_agent` properties, which are real fields on
  `platform-events`' `events.Envelope[T]` struct (confirmed against
  `pkg/events/envelope.go`) but were missing from the documented schema
  entirely. Applied identically to the embedded copy at
  `internal/adapter/inbound/http/asyncapi.yaml`.
- **GM-2/GM-5: a role-code change on an existing group name was silently
  dropped.** `ReplaceMappings` on `group_dept_role_mappings` and
  `group_tenant_role_mappings` computed only `toInsert`/`toDelete` from
  `domain.Reconcile`, which keys entries by `keycloak_group_name` alone —
  `role_code` isn't part of the key. A PUT that changed an existing
  group's `role_code` without renaming the group was classified
  "retained" (present in both current and desired key sets) and never
  written: the request returned `200 OK`, but the database — and the
  response body's own re-selected rows — still showed the *old*
  `role_code`. Found via an LLD-vs-code audit: §5.4's P15-2/P29-1..3 and
  §20's Glossary already documented "insert or update" as the intended
  semantics; the code only ever did "insert or no-op." Fixed by detecting
  same-key/changed-`role_code` pairs and issuing an explicit `UPDATE` in
  both repositories, with new integration tests
  (`TestGroupDeptRoleRepository_ReplaceMappings_UpdatesRoleCodeForRetainedGroup`,
  `TestGroupTenantRoleRepository_ReplaceMappings_UpdatesRoleCodeForRetainedGroup`)
  that assert both the returned row and an independent re-read reflect the
  new role. GM-4 (`group_dept_mappings`) was never affected — its key
  includes `department_id`, so a changed department for a group name is
  already a different key and correctly becomes delete+insert.

### Added
- `engine.HandleMethodNotAllowed = true` in `NewRouter`
  (`internal/adapter/inbound/http/router.go`): Gin now returns **405 Method
  Not Allowed** when a request's HTTP verb does not match any route registered
  for that path, instead of falling through to a generic 404. This is the
  correct RFC 7231 behavior and was already asserted by the existing
  `TestHTTPMethodNotAllowed_*` suite (13 subtests across 5 parent tests) —
  the flag was never set, so those tests were consistently failing.
- `maxBodySize()` global middleware (1 MiB cap for POST/PUT/PATCH) in
  `NewRouter`: wraps each request body with `http.MaxBytesReader` so
  oversized payloads (> 1 MiB) cause `ShouldBindJSON` to return an error and
  the handler to respond **400** rather than buffering an arbitrarily large
  body into memory. Closes the memory-exhaustion vector that
  `TestBodySizeLimit_OversizedPayload_Rejected` was already asserting.

### Changed
- **Observability (LLD amendment GM-D10, revision 2.2):** `router.go` now
  routes every HTTP-layer log, metric, and trace through
  `platform-gincommon`'s `ObservabilityMiddlewares` bundle (panic recovery,
  request-id, OTel HTTP server span, correlation headers,
  `http_requests_total`/`http_request_duration_seconds`/`http_request_timeout_total`,
  structured `http_request` logging), replacing the hand-rolled
  `otelgin.Middleware` + local request-id/recovery/logging/metrics
  middleware this service had kept since its first cut specifically to
  avoid renaming the Prometheus metrics its own alerts depended on. That
  trade-off is resolved by rewriting every `PrometheusRule`/
  `app-alerts.yml` alert to gincommon's metric names and `status_class`/
  `route` label scheme; one precision loss survives — the
  `GroupMappingCatalogServiceUnavailable` alert can no longer key on the
  literal 503 (gincommon only exposes bucketed `status_class`), so it's
  scoped to method+route instead. A new alert,
  `GroupMappingRequestTimeouts`, comes free from gincommon's
  `http_request_timeout_total`. Business-level metrics
  (`group_mapping_writes_total`, `_resolution_calls_total`,
  `_tenant_offboarding_cascade_total`, `_cache_hit_ratio`) are untouched.
  `respondError` now sources `trace_id`/`request_id` via
  `gincommon.TraceIDFromContext`/`RequestIDFromContext` instead of a local
  context key. As a side effect this also fixes a latent bug: nothing
  previously called `otel.SetTextMapPropagator`, so the global W3C
  propagator was OTel's no-op default — incoming trace context via the
  old `otelgin.Middleware` and the outbound `traceparent` injection added
  to `catalogclient` were both silently inert. Gincommon's tracing
  bootstrap installs a real propagator, fixing both.
- Also fixes a gap in the pgcommon `Config.Tracer` wiring added earlier:
  `pgmetrics.Init(serviceName, buildVersion)` is now called at startup
  (`cmd/group-mapping/main.go`) — without it, pgcommon's own
  `pgcommon_query_total`/`pgcommon_query_duration_seconds` Prometheus
  collectors stay unregistered (nil package-level vars silently no-op)
  even with `Config.Tracer` set; only the `db.query` OTel spans were
  actually active before this. Verified end-to-end against a running
  instance — confirmed no sibling service (`iam-org-membership`,
  `iam-catalog-admin`) calls this either, despite their own LLDs
  documenting it.

### Added
- `requireJSONContentType` middleware on GM-2/GM-4/GM-5/GM-I1: rejects
  POST/PUT/PATCH requests carrying a body whose `Content-Type` isn't
  `application/json` with `415 unsupported_media_type`, matching the
  sibling `iam-user-profile` service's `RequireJSONContentType`. Gin's own
  `ShouldBindJSON` never checks `Content-Type` — it will happily decode a
  JSON body sent as e.g. `text/plain` — so this closes a real (if minor)
  input-validation gap found during a production-readiness review.

### Fixed
- Synced `deploy/helm/group-mapping/templates/prometheusrule.yaml` with
  `deploy/monitoring/app-alerts.yml`, its documented source of truth —
  the two had drifted: the deployed PrometheusRule was missing
  `GroupMappingCriticalLatency` (p99 > 10s) and
  `GroupMappingOffboardingDLQGrowing` (SQS DLQ depth > 0) entirely, meaning
  a growing dead-letter queue had no cluster-native alert; every
  `runbook:` annotation was also missing; and severity/label taxonomy had
  diverged (e.g. `GroupMappingOffboardingCascadeFailing` was
  `severity: page` / `service: group-mapping-jit-config` in the flat file
  but `severity: critical` / `team: platform` in the Helm template for the
  identical alert). All three now match exactly.

### Testing
- Statement coverage raised from ~56% to 97.8% across every package:
  new unit tests for the AsyncAPI catalog renderer, the full docs/RBAC
  surface, domain validation branches, and OTel instrument registration;
  new integration tests for previously-untested repository methods
  (`ResolveGroups`/`DeleteTenantMappings` on `GroupDeptRepository` and
  `GroupTenantRoleRepository`, `ProcessedEventsRepository.CleanupExpired`)
  and for real Postgres/Valkey error paths (unique-constraint conflicts,
  revoked-privilege permission errors, connection failures, malformed
  cached values). A residual ~2% — pgx v5's deferred (`rows.Err()`, not
  `Query()`-return) error reporting, a handful of `Scan`/`json.Marshal`
  branches unreachable without corrupting the schema or the domain types,
  and a `sync.Once`-memoized parse-error branch — is intentionally left
  uncovered rather than forced with brittle tests.

### Added
- Interactive API docs: a landing page (`/`, `/docs`), Swagger UI at
  `/swagger` generated from handler annotations via `swag` (the only REST
  API doc surface — there is no hand-maintained OpenAPI spec), and a raw
  spec endpoint at `/asyncapi.yaml` serving the hand-maintained AsyncAPI
  spec under `api/`.
- `make swag` / `make swag-check` / `make docs-sync` targets; CI now
  regenerates and drift-checks `docs/swagger/` on every PR.
- Browsable AsyncAPI event catalog at `/asyncapi` — same BCBP dark theme,
  sidebar search, and deep-linkable schemas as the sibling `iam-user-profile`
  service's catalog, rendered from the embedded `api/asyncapi.yaml`. Scoped
  to this service's single consumed event (`TenantOffboarded`, over SQS);
  the raw spec is still served unrendered at `/asyncapi.yaml`.
- Custom BCBP-branded dark/purple-gradient theme for Swagger UI
  (`/swagger/index.css`, `/swagger/swagger-initializer.js`), matching the
  sibling `iam-org-membership` service's look. The whole docs surface now
  carries security headers (CSP, X-Frame-Options, X-Content-Type-Options)
  and, in production, is off by default (`DOCS_ENABLED`) and optionally
  gated behind a bearer token (`DOCS_AUTH_TOKEN`).

### Changed
- `api/asyncapi.yaml`'s `TenantOffboarded` message now carries an
  `x-consumer-schema-dependency` annotation documenting the payload shape
  this service depends on. This service has no `platform-schemagov`/Glue
  Schema Registry integration — it publishes zero events, so there is
  nothing for it to register or version — this is a lightweight,
  tooling-free note for the consumer side only. See ARCHITECTURE.md
  § Event consumer flow → Schema dependency on the producer.

### Changed
- Tracing bootstrap now delegates to `platform-gincommon`'s `InitTracing`
  (OTLP/gRPC) instead of a hand-rolled `sdktrace.TracerProvider` +
  `otlptracehttp` setup in `cmd/group-mapping/telemetry.go` — matching the
  sibling `iam-user-profile` service's own `gincommon.InitTracingFromEnv()`
  call. As a side effect this also fixes a latent bug: nothing previously
  called `otel.SetTextMapPropagator`, so the global propagator was the
  OTel default no-op — meaning incoming trace context via `otelgin` and the
  outbound `traceparent` injection just added to `catalogclient` were both
  silently inert. Gincommon's bootstrap installs a real W3C
  traceparent/baggage propagator, fixing both. Metrics are unaffected —
  gincommon has no OTel `MeterProvider`/Prometheus bootstrap of its own, so
  this service still builds its own for `/metrics`.
  - `OTEL_EXPORTER_OTLP_ENDPOINT` changes from an HTTP URL on port 4318 to
    a bare `host:port` on port 4317 (gRPC) — `otlptracegrpc.WithEndpoint`
    rejects a `http://` scheme prefix. Updated in `values.yaml`,
    `.env.example`, `docker-compose.yml`, and the egress `NetworkPolicy`.
  - Added `OTEL_EXPORTER_OTLP_INSECURE=true` and
    `OTEL_TRACES_SAMPLER_RATIO=1` everywhere the endpoint is set, to
    preserve this service's previous plaintext/always-sample behavior —
    gincommon's own defaults are TLS and 10%-sampled outside
    `APP_ENV=dev`, which would otherwise silently drop 90% of traces and
    fail every export against the in-cluster collector's plaintext
    listener.
  - This also fixed a previously-dead config value: `cfg.OTELExporterOTLPEndpoint`
    was loaded but never read (the old exporter picked up
    `OTEL_EXPORTER_OTLP_ENDPOINT` from the process environment directly);
    it's now passed explicitly into `gincommon.InitTracing`.

### Fixed
- Removed a second leftover `SQS_DLQ_URL` reference in `docker-compose.yml`
  (the config field itself was already removed from `config.go` earlier;
  this dev-stack env var was simply never read).
- Closed three shared-library usage gaps found during an audit of how this
  service consumes `platform-pgcommon`, `platform-gincommon`, and
  `platform-events`:
  - `pgcommon.Config` now sets `Tracer` (an `otelPgcommonTracer` adapter
    wrapping `tel.Tracer`, see `cmd/group-mapping/main.go`), activating
    pgcommon's own per-query `db.query` OTel spans and
    `pgcommon_query_total`/`pgcommon_query_duration_seconds` Prometheus
    metrics — previously every Postgres call was invisible to both. Setting
    `Config.Logger` for pgcommon's built-in slow-query log is not possible
    from outside the module: v1.1.2's `port.Logger` takes an unexported
    `port.Field` in its method signature, so no external package can
    construct a conforming value (confirmed by inspecting the module; the
    only real implementation is a test-only mock). This is a
    `platform-pgcommon` API gap, not something fixable here.
  - Added `gincommon.TimeoutMiddleware(15s)` to both the public GM-1..GM-6
    and internal GM-I1 route groups (`internal/adapter/inbound/http/router.go`),
    so a slow Postgres/Valkey/Catalog Service call is cancelled and answered
    with an explicit 503 well under the HTTP server's 30s `WriteTimeout`,
    instead of running for the server's whole write budget.
  - `catalogclient.Client` now injects the W3C `traceparent` header (and
    baggage) into its outbound Catalog Service requests
    (`injectTraceContext`, `internal/adapter/outbound/catalogclient/client.go`)
    — previously the client-side span it started never linked to the
    Catalog Service's own server-side trace, producing two disconnected
    traces for every department-validation call.
- **Security:** closed a cross-tenant authorization gap in GM-1..GM-6
  (LLD amendment GM-D9, §5.2/§10.1/§10.4): an authenticated `tenant_admin`
  or `owner` for one tenant could read or overwrite *another* tenant's
  group mappings by naming that tenant's UUID in the `:id` path parameter
  — the handler layer checked the caller's role but never checked that
  the caller's own tenant (`rc.TenantID`, from the gateway-verified
  `x-tenant-id`) matched the tenant being acted on. RLS enforces isolation
  against whatever GUC it's given; it has no way to detect that the given
  tenant id came from an untrusted URL segment rather than the caller's
  identity. Fixed with a new `requireOwnTenant` middleware, layered after
  the existing role check, returning the same `403 forbidden` a role
  mismatch would (so the response never discloses which check failed).
  Deliberately not applied to GM-I1 (mesh-only, no per-caller tenant
  concept). Found by a post-implementation production-readiness audit.
- Brought the GM-1..GM-6 request/response DTOs, the
  `group_dept_role_mappings` / `group_tenant_role_mappings` /
  `group_dept_mappings` schema, and the Catalog Service integration into
  conformance with this service's own approved LLD contract, which the
  implementation had silently drifted from: fields renamed to
  `keycloak_group_name` / `role_code` / `department_id` (a Catalog Service
  UUID cross-reference, not a text department code); GM-1..GM-6 requests
  and responses now share the generic `{"mappings": [...]}` envelope;
  `group_dept_role_mappings` and `group_tenant_role_mappings` each enforce
  one role per group (no department component); `group_dept_mappings`
  correctly allows a group to map to multiple departments; and the Catalog
  Service client now calls `/api/v1/internal/departments` with the
  `iam-system` role header and parses its real `{"departments": [...],
  "as_of": ...}` envelope. Also corrects the cache semantics per LLD §6.2
  (decision GM-D3): `gm:mappings:{tenant}:local` now backs the GM-1/GM-3/
  GM-6 tenant-admin reads, and GM-I1 (JIT resolution) is now always a
  live, uncached read — the reverse of the original implementation. This
  was a real interoperability blocker, since sibling services (e.g.
  `iam-org-membership`) built their clients against the approved LLD
  rather than this drifted implementation.
- Aligned several remaining implementation details with sibling-service
  precedent (`iam-catalog-admin`, `iam-org-membership`, `iam-tender-acl`)
  found during a follow-up production-readiness pass:
  - `record_version` is now `bigint` with a `CHECK (record_version > 0)`
    constraint on all three mapping tables, matching `iam-catalog-admin`'s
    `departments`/`plans` tables and the LLD's literal DDL (was `integer`,
    no check — functionally inert but a real deviation).
  - `PGBouncerMode` is now driven by `PG_BOUNCER_MODE` (default `true`,
    matching this service's existing safe default — see
    `cmd/group-mapping/config.go` for why that default deliberately
    differs from `platform-pgcommon`'s own library default of `false`),
    rather than hardcoded, matching the `PG_BOUNCER_MODE` pattern in
    `iam-catalog-admin`.
  - `processed_events` now uses a composite `(event_id, consumer)` primary
    key, matching `iam-org-membership`'s real schema, so a second consumer
    of the same queue (if one is ever added) cannot collide on another
    consumer's dedup entries. Retention moved from a per-row `expires_at`
    to batched-delete pruning against `processed_at`
    (`ProcessedEventsRepository.CleanupExpired`, now parameterized by
    retention duration); `IdempotencyStore.MarkProcessed` no longer takes
    `eventType`/`retention` params, since both are now handled elsewhere.
  - The SQS consumer now sets `events.WithMaxReceiveCount(5)` and a
    `WithDeadLetterHandler` that only logs (matching `iam-tender-acl`'s
    consumer options) — deliberately always returns an error rather than
    `nil`, so it stays observability-only and never deletes a poison
    message itself, leaving SQS's own redrive-to-DLQ policy as the sole
    mechanism that moves messages to the DLQ. `WithVisibilityTimeout` was
    considered but not added: no sibling service sets it and no reviewed
    value exists, so the library default stands.
  - Removed the dead `SQS_DLQ_URL` config value (loaded, never used — the
    DLQ is configured entirely via the source queue's SQS redrive policy).
  - Added a `preStop` lifecycle hook (`preStopSleepSeconds`, default 5s)
    to `deployment.yaml`, closing a small window during rolling updates
    where a pod could receive SIGTERM and start draining before the
    Service's endpoint list finished propagating its removal.
    `terminationGracePeriodSeconds` raised 75s → 80s to keep covering the
    full shutdown chain with the new sleep included. Neither
    `iam-catalog-admin` nor `iam-org-membership` has this hook yet; this
    is a new pattern, not a ported one.

### Documentation
- `ARCHITECTURE.md`, matching the sibling `iam-user-profile` service's
  structure: layer model, package dependency graph, request/reconcile-write/
  event-consumer flows, cache strategy, RLS + GUC injection, observability
  stack, concurrency, failure domains, key invariants, and threat model —
  each backed by a Mermaid source file under `docs/architecture/mermaid/`.
- `CONTRIBUTING.md`: development setup, extending the service, testing
  requirements, documentation update checklist, branch naming, and PR
  checklist.
- `README.md` rewritten: full API overview, input validation rules,
  environment variables table, local dev, Docker, security, and CI sections.

## [1.0.0] - 2026-08-14

### Added
- Initial implementation: system of record for `group_dept_role_mappings`,
  `group_tenant_role_mappings`, and `group_dept_mappings`.
- Tenant-admin configuration APIs (GM-1..GM-6) with full-replacement
  reconcile semantics on every PUT.
- Internal JIT group-resolution API (GM-I1), cache-aside backed by Valkey.
- Catalog Service integration for GM-4 department validation.
- `TenantOffboarded` consumer with idempotent, retry-safe cascade delete.
- PostgreSQL Row-Level Security on all three mapping tables, fail-closed
  under a missing tenant GUC and safe under PgBouncer-style connection
  pooling.
- OpenTelemetry tracing/metrics, structured slog logging, `/healthz` and
  `/readyz`.
- Helm chart, IAM policy reference, and Prometheus alerting/SLO rules
  under `deploy/`.
