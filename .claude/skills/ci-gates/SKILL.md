---
name: ci-gates
description: Run the CI gates that the git pre-commit hook does not (arch-lint, swag-check, metrics-check, schema-validate, chart gate, changelog check, tagged vet/lint, coverage gate, e2e), choosing them from the paths the branch changes, and report pass/fail with the fix for each failure. Use before opening or updating a PR.
disable-model-invocation: true
argument-hint: "[--all] [--base <ref>]"
---

# CI gates for iam-group-mapping

The pre-commit hook (`.githooks/pre-commit`) runs only `tidy`, `fmt-check`, `vet` and `lint`. CI runs much more (`ci.yml`, `validate-quality.yml`, `validate-test.yml`, `validate-chart.yml`, `changelog-check.yml`). This skill runs the rest locally, before a PR does.

Arguments: `$ARGUMENTS`. `--all` runs every gate regardless of paths. `--base <ref>` sets the comparison base (default `origin/main`).

## 1. Work out the change set

```bash
git fetch -q origin main || true
BASE=${BASE:-origin/main}
{ git diff --name-only "$BASE"...HEAD; git diff --name-only HEAD; git ls-files --others --exclude-standard; } | sort -u
```

If the list is empty and `--all` was not given, say so and stop.

## 2. Pick the gates

Always run, in this order (cheap first):

| Gate | Command | Why it's not covered by pre-commit |
|---|---|---|
| Tidy is clean | `make tidy && git diff --exit-code go.mod go.sum` | pre-commit runs tidy but doesn't fail on a diff |
| Tagged vet + lint | `make vet && make lint` | already in pre-commit; re-run only if pre-commit hasn't run since the last edit |
| Architecture | `make arch-lint` | not in pre-commit |

Then add gates by path (a path can trigger several):

| Changed paths | Gate | Command |
|---|---|---|
| `internal/adapter/inbound/http/**` (handlers, annotations, router) | Swagger drift | `make swag-check` |
| `internal/observability/**`, `deploy/monitoring/**`, `deploy/helm/**/prometheusrule.yaml`, any `iam_group_mapping_` metric | Metrics standard + registry drift | `make metrics-check` (then `make metrics-lint` if the service can start) |
| `api/asyncapi.yaml`, `internal/adapter/inbound/consumer/**` | Schema extraction drift | `make schema-validate` (Docker; pulls `SCHEMA_GOV_IMAGE`) |
| `deploy/helm/**`, `deploy/monitoring/**` | Chart gate | `bash .github/scripts/validate-chart.sh` (needs helm, kubeconform, promtool, python3+PyYAML) |
| `cmd/**`, `internal/**`, `api/**`, `deploy/**` | CHANGELOG | the diff must include `CHANGELOG.md` with an entry under `## [Unreleased]` |
| any `*.go` outside `docs/swagger` | Tests + coverage | `make test-ci` then `bash .github/scripts/coverage-gate.sh` (gate ≥ 98%, never lower it) |
| `internal/adapter/**`, `cmd/**`, `test/e2e/**` | End-to-end | `make test-e2e` |
| `go.mod`, `go.sum` | Vulnerabilities + modules | `make vuln-check && make mod-verify` |
| `Dockerfile`, `.docker-digests` | Build | `make build` |

Docker is required for `test-ci`, `test-e2e` and `schema-validate`. Check `docker info` first; if Docker is down, skip those gates and report them as **not run**, never as passed.

Run independent gates in parallel where it is safe (e.g. `swag-check` and `metrics-check`); run `test-ci` → coverage gate in sequence.

## 3. Report

One table: gate, why it ran (the triggering path), result (pass / fail / not run + reason), duration.

For each failure, give the first relevant error lines and the fix. Common ones:

- **swag-check:** run `make swag` and commit `docs/swagger/`. Never hand-edit those files.
- **metrics-check:** update `deploy/monitoring/metrics-inventory.yaml` (and the registry mirror), then `make metrics-inventory`. Identity labels (`domain`/`service`/`environment`) are never added at a call site.
- **schema-validate drift:** run `make extract-schemas` and commit `internal/adapter/inbound/consumer/schemas/*.json`. The source of truth is `api/asyncapi.yaml`.
- **coverage below 98%:** name the uncovered statements (`go tool cover -func=coverage.out | sort -k3 -n | head`). DB error branches are covered by fault injection in `test/integration/db_fault_test.go`.
- **arch-lint:** `internal/core` must not import adapters; add a port in `internal/core/port`.
- **CHANGELOG:** add an entry under `## [Unreleased]` (this service has never been tagged or deployed; do not invent a version).

End with a one-line verdict: **ready for PR** or **N gates failing / M not run**. Do not fix failures unless the user asks.
