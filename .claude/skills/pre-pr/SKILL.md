---
name: pre-pr
description: Run every local CI gate before opening a PR for iam-group-mapping — catches formatting, lint, arch violations, swagger drift, metrics drift, schema drift, and vuln issues before wasting a CI round-trip. Invoke just before `git push`.
disable-model-invocation: true
---

Run the following checks in order. Stop at the first failure for slow checks and report what failed with the fix command.

## Sequence

```bash
# 1. go.mod / go.sum sync
make tidy

# 2. Formatting (if this fails run `make fmt` then re-check)
make fmt-check

# 3. go vet (all build tags)
make vet

# 4. golangci-lint (default + integration,rls,e2e tags)
make lint

# 5. Clean Architecture layer boundaries
make arch-lint

# 6. Swagger drift gate (run `make swag` to fix)
make swag-check

# 7. Observability contract: inventory vs registry, dashboard/alert/HPA refs
#    (run `make metrics-inventory` if metric-registry.md drifted)
make metrics-check

# 8. AsyncAPI + embedded JSON schema validation
make schema-validate

# 9. govulncheck
make vuln-check

# 10. Final build sanity
make build
```

## Pass criteria

All 10 commands exit 0.

## Common fixes

| Failure | Fix |
|---------|-----|
| `fmt-check` | `make fmt` |
| `swag-check` | `make swag` |
| `metrics-check` (inventory drift) | Update `deploy/monitoring/metrics-inventory.yaml` and re-run |
| `metrics-check` (metric-registry.md drift) | `make metrics-inventory` |
| `schema-validate` | `make extract-schemas` then fix `api/asyncapi.yaml` |
| `arch-lint` | Move adapter import behind a port interface in `internal/core/port/` |

## Not included here (run separately)

- `make test-ci` — requires Docker (Postgres + Valkey testcontainers); slow
- `make test-e2e` — Docker required
- `make trivy` — runs via `.githooks/pre-push` automatically on `git push`
- `make metrics-lint` — requires a running service instance

## On success

Report: "All pre-PR gates green. Safe to push."
