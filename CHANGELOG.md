# Changelog

All notable changes to group-mapping-jit-config are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
`.github/workflows/changelog-check.yml` requires every PR touching
`cmd/`, `internal/`, `api/`, or `deploy/` to add an entry under
`## [Unreleased]`; `.github/scripts/verify-changelog-entry.sh` requires a
matching `## [X.Y.Z]` section before a version tag can be released.

## [Unreleased]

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

### Fixed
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
