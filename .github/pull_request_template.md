
## Description
Provide a clear description of the changes.

---

## Type of Change
- [ ] Bug fix
- [ ] New feature
- [ ] Refactor
- [ ] Documentation
- [ ] Test
- [ ] Breaking change
- [ ] New migration
- [ ] Event contract change (`api/asyncapi.yaml` — the TenantOffboarded schema this service consumes)

---

## Testing
- [ ] Unit tests added/updated (`make test-unit`)
- [ ] RLS integration tests added/updated (`make test-rls`)
- [ ] Integration tests added/updated (`make test-integration`)
- [ ] End-to-end tests added/updated (`make test-e2e`)
- [ ] All tests passing with race detector (`make race`)
- [ ] Manual testing performed (if required)

---

## Checklist

### Code Quality
- [ ] Code is properly formatted (`make fmt-check`)
- [ ] Linting passed (`make lint`)
- [ ] Vet passed (`make vet`)
- [ ] Architecture lint passed (`make -C .github/scripts arch-lint.sh` / `go-arch-lint check`) — no adapter code imported by `internal/core/domain` or `internal/core/service`
- [ ] No debug logs / commented-out code
- [ ] No secrets or DSNs hardcoded

### API Contract
- [ ] `api/openapi.yaml` updated if a GM-1..GM-6 or GM-I1 request/response shape changed
- [ ] `api/asyncapi.yaml` updated if the consumed `TenantOffboarded` payload changed
- [ ] Swagger docs regenerated if handler annotations changed (`make swag` — `docs/swagger/` committed)
- [ ] `make docs-sync` run if `api/openapi.yaml` or `api/asyncapi.yaml` changed (keeps the embedded copies under `internal/adapter/inbound/http/` current)

### Database / Migrations
- [ ] New migrations have matching `.up.sql` and `.down.sql`
- [ ] Down migration correctly reverses the up migration
- [ ] RLS policies tested with `FORCE ROW LEVEL SECURITY` (`make test-rls`) — including the fail-closed (missing GUC) and no-leak-across-pooled-connection cases
- [ ] New/changed reconcile writes remain atomic, transactional, and idempotent (repeated identical PUTs produce no spurious writes)

### Security
- [ ] No secrets or DSNs hardcoded
- [ ] The runtime app role (`group_mapping_app`) is never granted `BYPASSRLS`, and no migration accidentally widens its privileges
- [ ] `app.tenant_id` is only ever bound via `pgcommon.WithTenantTx` (`SELECT set_config(..., true)`) — never a session-level `SET`
- [ ] New config fields documented in `.env.example` and `internal/cmd/group-mapping/config.go`'s `loadConfig`

### Documentation
- [ ] README updated (if public API, env vars, or deployment topology changed)

---

## Related Issue
Closes #<issue-id>

---

## Deployment Notes
Mention anything important for operators upgrading (migration steps, new required env vars, config changes, breaking event schema changes).
