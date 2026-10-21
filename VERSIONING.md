# Versioning and releases

This repository is a **deployed Go microservice**, not a library other services `go get` — `github.com/bcbp/group-mapping-jit-config`'s `go.mod` module path exists so this repo's own code compiles, not for import by sibling repos. What gets versioned here is the **container image** (`ghcr.io/bcbp-solutions-fzc-llc/iam-group-mapping`) and the **Helm chart** (`deploy/helm/group-mapping/`) that deploys it, plus the runtime contract Org & Membership (I-10, GM-I1's sole caller), tenant admins (GM-1..GM-6), and the tenant-offboarding event producer depend on. Versions are published with **Git tags** and described in [CHANGELOG.md](./CHANGELOG.md).

This document follows the same SemVer / image-tag / maintainer-process layout as [`iam-org-membership/versioning.md`](https://github.com/BCBP-SOLUTIONS-FZC-LLC/iam-org-membership/blob/main/versioning.md), itself modeled on `iam-realm-provisioner/VERSIONING.md`.

## Semantic versioning (SemVer)

We use [SemVer 2.0.0](https://semver.org/): `MAJOR.MINOR.PATCH` (e.g. `v1.2.3`).

| Bump | When you change | Examples |
|------|-----------------|----------|
| **MAJOR** | Breaking change in the runtime contract (§ below) | Removing/renaming a GM-*/GM-I1 route, the `TenantMembershipsPurged` event name or the envelope/payload fields this consumer depends on, the `processed_events.consumer` value, a required env var, a domain error **code**, or an incompatible `values.yaml` restructure |
| **MINOR** | New backward-compatible capability | A new endpoint (new ID, never reuse a retired one), a new optional env var / Helm value, a new `iam_group_mapping_*` metric, an additive request/response field |
| **PATCH** | Backward-compatible fix | Bug fix (e.g. the DSN-separator and SQLSTATE-classification fixes documented in [ARCHITECTURE.md § Session-specific decisions](ARCHITECTURE.md#session-specific-decisions)), performance improvement, dependency bump with no observable behavior change, documentation-only correction |

### What counts as the runtime contract

This service has no Go package for another service to import — its "public API" is the wire/deployment contract every caller and operator depends on. The LLD (`docs/lld/iam-lld-group-mapping-jit-config-service.md`) §5 (API Contract) and §17 (Error Taxonomy) are the closest thing to a frozen-name registry this service has; treat both as frozen in the same spirit a dedicated registry section would.

| In scope (SemVer applies) | Out of scope (may change without MAJOR) |
|---------------------------|------------------------------------------|
| The 6 tenant-admin routes under `/api/v1/tenants/:id/group-mappings/*` (GM-1..GM-6: 3 `GET`/3 `PUT` pairs across `department-roles`, `departments`, `tenant-roles`) plus the 1 internal route `POST /internal/tenants/:id/group-resolution` (GM-I1) — method, path, and documented request/response field names (LLD §5.3/§5.4, README.md) | `internal/*` package structure, exported Go identifiers, file layout — nothing here is imported by another module. Gin's internal route-group structure is not part of the wire contract |
| The 1 consumed event — `TenantMembershipsPurged` on `tenant-lifecycle-groupmap-q` — the envelope fields this consumer reads (`id`, `type`, `tenant_id`, `time`, per `api/asyncapi.yaml`'s `x-consumer-schema-dependency` block), the `data` schema it validates (`TenantMembershipsPurgedPayload`; tightening it is breaking for the producer), and the `DLQReason` attribute values on messages it forwards to the DLQ (`schema_violation`, `malformed_envelope`, `payload_mismatch`, `stale_purge`) | This service publishes **zero** events, has no outbox, and has no Glue/`platform-schemagov` schema-registry integration — there is no producer-side contract here to version at all (see [ARCHITECTURE.md § Event contract governance](ARCHITECTURE.md#event-contract-governance)) |
| `processed_events.consumer = "offboarding_consumer"` (a single literal — this service has exactly one consumer) | Internal dedup-check implementation details (`inbox.Ledger` (platform-events), platform-events `inbox.Handler`) |
| Domain error **codes** (`internal/core/domain/errors.go`) — `invalid_role`, `invalid_request`, `department_not_in_catalog`, `catalog_service_unavailable`, `db_unavailable`, `internal_server_error`, plus the literal `unauthorized`/`forbidden`/`unsupported_media_type` codes `respondError` writes directly — and their HTTP statuses (`respondDomainError`, LLD §17) | Exact error `message` wording |
| Required env var **names and semantics** (`.env.example`; genuinely required outside dev: `DATABASE_URL`/`PG_*`, `CATALOG_SERVICE_BASE_URL`, `SQS_QUEUE_URL`) | Env var **defaults** (`PG_BOUNCER_MODE=true`, `CONSUMER_CONCURRENCY=4`, cache TTLs, etc.) — tunable without a MAJOR bump unless the new default itself breaks a documented invariant |
| `deploy/helm/group-mapping/values.yaml` top-level key names and shapes consumers actually set (`image.*`, `env`, `envFromSecret`, `autoscaling`, `service.*`, `networkPolicy.*`, `ingress.*`, replica/HPA/PDB fields) | Chart internals (`_helpers.tpl`, template structure) not exposed as a `values.yaml` key. There is deliberately no `cronjobs` key — this service has no CronJob template (see [ARCHITECTURE.md § Deployment](ARCHITECTURE.md#deployment)) |
| Prometheus metric **names, label names and documented label values**: everything `deploy/monitoring/metrics-inventory.yaml` lists as `tier: platform` or `tier: service` (`platform_messages_*`, `platform_retry_total`, `platform_dlq_messages_total`, `iam_group_mapping_*`), the required `domain`/`environment`/`service` labels, the `iam_group_mapping:*` recording rules and the `iam_group_mapping_requests_per_second` HPA metric. Dashboards, alerts, SLOs and the HPA key off these names. Renaming or removing one once deployed is a MAJOR change. The pre-standard `group_mapping_*` names, `group_mapping:*` rules and `group_mapping_requests_per_second` were removed with no compatibility period, because nothing had been deployed — there is no `tier: legacy` name | Metric **label cardinality** beyond what's documented, histogram bucket boundaries; the `tier: library` passthrough names owned by `platform-gincommon` / `platform-events` / `platform-pgcommon` (`platform_http_*`, `platform_build_info`, `platform_message_processing_duration_seconds`, `platform_duplicate_messages_total`, `platform_db_*`, …) |
| `GET /healthz` / `/readyz` (HTTP) — existence and meaning (`/readyz` returns 503 only when Postgres is unreachable; Valkey and the Catalog Service are reported `"degraded"` without failing readiness; checks run concurrently within a 2s budget) | `GET /swagger/*any`, `GET /asyncapi`, `GET /asyncapi.yaml`, `GET /`, `GET /docs` content shape — documentation surfaces, not a contract a caller must hold stable. `METRICS_PORT`'s default value is a Helm default, not a SemVer surface |

There are no retired route/event IDs today — GM-1 through GM-6 and GM-I1 are this service's entire history of endpoints since its Wave-2 extraction from `iam-org-membership` (ADR-0007). If an ID is ever retired, it is permanently unregistered, never reused for a new endpoint, matching the platform-wide convention.

This service has one outbound HTTP dependency (the Catalog Service, for GM-4's department validation) — a platform-internal service tracked by its own repo's releases, not by a client-library version pinned here. It has no Keycloak Admin API client or any other third-party admin-API dependency to track in a compatibility row.

### Guarantees

- **Pre-`v1.0.0` (current status):** per [SemVer §4](https://semver.org/#spec-item-4), anything may change at any time while the major version is `0`. **No Git tag has ever been pushed for this repository** (`git tag -l` is empty) and this service has never been deployed to any environment (per `CHANGELOG.md`'s and the LLD's own repeated statements) — `CHANGELOG.md` accordingly carries everything, from the initial implementation through the pgcommon/gincommon v1.3.0 migration and the fixes in [ARCHITECTURE.md § Session-specific decisions](ARCHITECTURE.md#session-specific-decisions), under a single `[Unreleased]` section rather than a versioned one, since none of it has ever actually shipped. Treat this service as `v0.x` in spirit regardless of what `Chart.yaml`'s `appVersion` says until a real tag exists.
- **MAJOR (once `v1` ships):** we avoid breaking changes to the runtime contract within `v1.x`. A breaking change ships as `v2.0.0` with migration notes in the CHANGELOG.
- **MINOR:** safe to redeploy without changing caller URLs, event filters, or Helm values, unless you opt into a new capability.
- **PATCH:** drop-in image replacement; upgrade recommended for security fixes (every image is CVE-scanned, see below).

## Supported releases

| Version | Status | Image tag | Notes |
|---------|--------|-----------|-------|
| *(none tagged)* | **Unreleased** | — | `git tag -l` is empty — no release has ever been cut. `deploy/helm/group-mapping/Chart.yaml` carries `version: 0.1.0` / `appVersion: "1.0.0"` — a mismatch worth reconciling (chart version pre-1.0, app version claiming 1.0.0) before the first real tag, alongside deciding which one that tag should actually match. No live deployment yet, so no support window has started |
| `< v0.1.0` | — | — | No tagged Git releases |

This service has no formal support-window policy yet, since nothing is running in production against a tagged release. Once a `v1.0.0` ships to a real environment, this section will define how long a superseded major line receives security-only fixes (expect the same platform convention `platform-events`/`iam-realm-provisioner`/`iam-org-membership` use: security fixes only, for a period the platform team sets, typically ~6 months after the next major).

## Consume a release

This service is **not** consumed via `go get` — do not add this module as a dependency of another Go service. It is consumed as a **container image** on the mesh (public `/api/v1/tenants/:id/group-mappings/*`, internal `/internal/tenants/:id/group-resolution`), via the **Helm chart** in `deploy/helm/group-mapping/`. `iam-org-membership`'s I-10 handler is GM-I1's sole caller.

### Pull and verify the image

Once a tag exists:

```bash
docker pull ghcr.io/bcbp-solutions-fzc-llc/iam-group-mapping:v0.1.0
```

**Today** only `main`-branch images are published (see CI below). Every image pushed from `ci.yml` is signed keylessly via Sigstore/Cosign (no long-lived key) — verify before deploying:

```bash
# main-branch builds (current — signed by ci.yml's push job)
cosign verify \
  --certificate-identity-regexp "^https://github\.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/.github/workflows/.*@refs/heads/(main|master)$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/bcbp-solutions-fzc-llc/iam-group-mapping@<digest>
```

Tagged releases, published by `.github/workflows/release.yml`, use `@refs/tags/` in the identity regexp instead of `@refs/heads/(main|master)`:

```bash
# tagged releases (signed by release.yml's docker job)
cosign verify \
  --certificate-identity-regexp "^https://github\.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/.github/workflows/.*@refs/tags/.*$" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/bcbp-solutions-fzc-llc/iam-group-mapping@<digest>
```

See [README.md § CI](README.md#ci).

### Image tag scheme

`release.yml`'s `docker/metadata-action` step produces, per tag push (same scheme as `iam-org-membership`/`iam-realm-provisioner`):

| Tag pattern | Produced for | Example (from `v1.2.3`) |
|-------------|--------------|--------------------------|
| `vMAJOR.MINOR.PATCH` | Every release | `v1.2.3` |
| `vMAJOR.MINOR` | Every release | `v1.2` |
| `vMAJOR` | Every release | `v1` |
| `latest` | Stable releases only (no pre-release suffix) | `latest` |

Separately, `ci.yml` pushes the image on every merge to `main` with git SHA / branch tags — pin production by a **release tag or digest**, not `latest` or an untagged `main` build.

| Pin style | Use when |
|-----------|----------|
| `vMAJOR.MINOR.PATCH` | Production; exact reproducibility (recommended — also enables digest verification) |
| `vMAJOR.MINOR` | Accept PATCH updates automatically |
| `vMAJOR` | Accept MINOR/PATCH updates automatically — not recommended before `v1.0.0` |
| `latest` / untagged `main` | Local/dev experiments only; never production |

### Deploy via Helm

```bash
helm upgrade group-mapping ./deploy/helm/group-mapping \
  --install \
  --namespace group-mapping \
  --set image.tag=v0.1.0
```

`image.tag` (`deploy/helm/group-mapping/values.yaml`) defaults to the chart's own `appVersion` (`Chart.yaml`) when unset. Chart `version`/`appVersion` are bumped manually alongside the Git tag (see the maintainer process below); they are **not** derived automatically from the tag by any workflow today.

The chart deploys exactly **one** `Deployment` (`group-mapping` — HTTP API across both route prefixes plus the in-process SQS consumer plus the hourly `processed_events` cleanup goroutine) and, deliberately, **no `CronJob`** — there is no separate reconciler binary the way some sibling services ship, since this service's only periodic work runs as a goroutine inside the same pod (see [ARCHITECTURE.md § Deployment](ARCHITECTURE.md#deployment)).

## Maintainer release process

`.github/workflows/release.yml` implements the validate → build → docker (CVE scan/sign) → **deploy-gate** → publish pipeline, modeled on sibling `iam-org-membership`'s release workflow — with the same deliberate property worth knowing before you tag: **the deploy-gate here is not optional.** The `deploy-gate` job fails immediately if the `KUBECONFIG_B64` secret isn't set, and the final `publish` job (the one that creates the GitHub Release) requires `deploy-gate` to have *succeeded* — not merely run. Practically: **you cannot complete a tagged release of this service today without a real cluster to deploy to and verify against.** `ci.yml`'s push-to-`main` path (image to GHCR + Cosign, unversioned SHA/branch tags) keeps running independently of tagging — it is not replaced by `release.yml`.

When cutting a tagged release:

1. **Merge** all changes for the release to `main`.

2. **Update `CHANGELOG.md`:** move `[Unreleased]` entries into a new `## [X.Y.Z] - YYYY-MM-DD` section. `release.yml`'s `build` job runs `.github/scripts/verify-changelog-entry.sh`, which fails the release if this section is missing — cut it *before* tagging.

3. **Bump `deploy/helm/group-mapping/Chart.yaml`'s `version`/`appVersion`** to match `X.Y.Z`, and reconcile the current `version: 0.1.0` / `appVersion: "1.0.0"` mismatch (see [Supported releases](#supported-releases) above) as part of the first real tag, not after it. Nothing does this automatically — a consumer who deploys the chart without setting `image.tag` explicitly gets whatever `appVersion` was last committed, so a forgotten bump here silently ships a stale image.

4. **Run `make ci` locally** to confirm everything is green before tagging:
   ```bash
   make ci   # tidy + fmt-check + vet + lint + test-ci + build
   ```
   Note that `make ci` does **not** currently include `go-arch-lint` — `go-arch-lint check --project-path .` is run separately in `validate-test.yml` (`.github/scripts/arch-lint.sh`). Unlike some sibling services, this repo's arch-lint run is currently clean (`OK - No warnings found`) — check it manually before tagging in case that regresses, since a red arch-lint run doesn't fail `make ci` by itself.

5. **Create and push an annotated tag** — this is what triggers `release.yml`:
   ```bash
   git tag -a v0.1.0 -m "v0.1.0"
   git push origin v0.1.0
   ```

6. **The release workflow** (`.github/workflows/release.yml`) runs:
   - `validate-test` / `validate-quality` — the same reusable gates `ci.yml` uses, re-run at the exact tagged commit. `validate-test.yml`'s coverage gate defaults `COVERAGE_THRESHOLD` to 95% (`.github/scripts/coverage-gate.sh`) — unlike a sibling service whose own gate sits unmet against its actual coverage, this repo's merged coverage runs **above** the gate today (~96.0%, per `CLAUDE.md`), so this gate genuinely passes rather than needing to be worked around.
   - `build` — verifies the tag matches HEAD (`verify-release-tag.sh`), verifies the CHANGELOG entry exists (`verify-changelog-entry.sh`), cross-compiles the single `group-mapping` binary (`./cmd/group-mapping`) for 5 platforms (`prepare-release-binary.sh`) — unlike a sibling service that ships two binaries in its image but cross-compiles only one for release assets, this repo has exactly one binary total, so there is no equivalent gap here.
   - `docker` — builds and pushes the semver-tagged image (see tag scheme above), CVE-scans it (fails the release on CRITICAL/HIGH), generates a CycloneDX SBOM and SLSA provenance, signs with Cosign, then verifies the signature.
   - `deploy-gate` (requires `KUBECONFIG_B64`; **not skippable** — see above) — live Helm deploy to the target namespace, deployed-digest verification against what was pushed, `kubectl rollout status`, then a 2-minute Prometheus-backed error-rate check (`group_mapping_requests_total{status=~"5.."}` — see `release.yml`'s query) that auto-rolls-back via `helm rollback` on failure. The error-rate check itself is skipped (not failed) if `PROMETHEUS_URL` isn't set, but the job as a whole still requires `KUBECONFIG_B64`.
   - `publish` — creates the GitHub Release with the CHANGELOG section as notes, plus the binary/checksums/SBOM/provenance attached. Runs only if `build`, `docker`, **and** `deploy-gate` all succeeded.

7. **Notify consumers** — `iam-org-membership` (I-10's GM-I1 caller) and whoever owns the Helm deployment — with upgrade notes if MINOR or MAJOR. Coordinate anything that touches the `TenantMembershipsPurged` envelope shape this consumer depends on, a route ID, or the `processed_events.consumer` value first — those are the highest-blast-radius parts of this contract given this service has exactly one HTTP caller and one event producer, but a wrong assumption on either side breaks JIT provisioning or tenant-offboarding cleanup platform-wide.

### Pre-release tags (optional)

| Tag pattern | Meaning |
|-------------|---------|
| `v1.1.0-rc.1` | Release candidate; not for production unless approved |
| `v1.1.0-beta.1` | Early integration testing |

Both should match a `v[0-9]*.[0-9]*.[0-9]*-*` tag trigger and produce a signed, scanned image — but never a `latest` tag (see the tag scheme table above).

## Compatibility matrix

| iam-group-mapping | Go (`go.mod`) | Shared platform libraries | `platform-schemagov` (`schema-gov` CLI) |
|---|---|---|---|
| Unreleased (`main`) | `1.26.10` | `platform-gincommon/v2` v2.1.0, `platform-events/v2` v2.0.0, `platform-pgcommon/v2` v2.0.0 (golangci `depguard` rule `platform-libraries-current-major` bans the pre-`/v2` import paths) | Not a dependency — this service publishes zero events, so there is nothing for `schema-gov` to govern here (contrast a producing sibling service, which pins an image tag for it) |

None of those libraries is re-exported — a consumer of this *service* never needs them as a direct dependency of *this* module. Callers depend on the HTTP/event contract, not on any Go package here. This service has no Keycloak Admin API dependency (see the note above the Guarantees section) — Keycloak server version is entirely Realm Provisioner's and Keycloak ops' concern, invisible to this compatibility matrix.

## Related files

| File | Purpose |
|------|---------|
| [CHANGELOG.md](./CHANGELOG.md) | User-facing history per version — currently entirely under `[Unreleased]`; no version has ever actually been tagged |
| [README.md](./README.md) | Mental model, API/event overview, local dev, CI/CD summary |
| [CONTRIBUTING.md](./CONTRIBUTING.md#deployment) | Deployment pipeline as it exists today (`ci.yml`) |
| [docs/lld/iam-lld-group-mapping-jit-config-service.md](./docs/lld/iam-lld-group-mapping-jit-config-service.md) | The runtime contract in full — §16 open-question register, §17 error taxonomy, §18 integration details, §19 migration strategy |
| [ARCHITECTURE.md](./ARCHITECTURE.md) | Layer model, ports, failure domains, key invariants, threat model |
| [.github/workflows/ci.yml](./.github/workflows/ci.yml) | Current image build / Trivy / Cosign-on-`main` pipeline |
| [.github/workflows/release.yml](./.github/workflows/release.yml) | Tag-triggered release pipeline (validate → build → docker → deploy-gate → publish) |
| [deploy/helm/group-mapping/Chart.yaml](./deploy/helm/group-mapping/Chart.yaml) | Helm chart version / app version |
| [go.mod](./go.mod) | Module path and minimum Go version — not a consumable package |
