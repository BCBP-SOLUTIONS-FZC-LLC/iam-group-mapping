# Action Required: Catalog Admin — Roles Feature (ADR-0009)

| Field | Value |
|---|---|
| **From** | IAM / Group Mapping team |
| **To** | IAM / Catalog Admin team |
| **Date** | 23 December 2026 |
| **Priority** | 🔴 Blocking — Group Mapping cannot go live until this is resolved |
| **Reference** | handoff-01-catalog-admin-config.md (original build spec) |

---

## Status Summary

**Group Mapping side: ✅ Complete**
All ADR-0009 implementation is done and merged to `main`:
- GM-5 accepts `role_id` UUID and validates against CAT-I3
- GM-6 returns `role_id` + `role_name` + `role_display_name`
- GM-I1 returns `role_id` + `role_name` in resolution response
- `RoleCatalogChanged` consumer live on `catalog-groupmap-roles-q`
- `gm:roles` cache implemented (600s TTL)
- All tests passing (681 unit tests, ~99.8% coverage)

**Catalog Admin side: ❌ Image not rebuilt**
The source code has the roles feature (migration 000005 + `role_handler.go`) but
the published `:main` Docker image was built BEFORE the roles feature was merged.
The `/api/v1/internal/roles` endpoint returns **404** in the current `:main` image.

---

## Verification

Run this against the current `:main` image:

```bash
curl http://<catalog-admin-host>/api/v1/internal/roles
```

**Current response (wrong):**
```json
{ "errorCode": "ROUTE_NOT_FOUND", "status": 404 }
```

**Expected response (after fix):**
```json
{
  "roles": [
    { "id": "uuid", "name": "tenant_owner",      "display_name": "Tenant Owner",      "tenant_id": null, "requires_mfa": true,  "is_active": true },
    { "id": "uuid", "name": "tenant_admin",      "display_name": "Tenant Admin",      "tenant_id": null, "requires_mfa": true,  "is_active": true },
    { "id": "uuid", "name": "tender_admin",      "display_name": "Tender Admin",      "tenant_id": null, "requires_mfa": false, "is_active": true },
    { "id": "uuid", "name": "director",          "display_name": "Director",          "tenant_id": null, "requires_mfa": true,  "is_active": true },
    { "id": "uuid", "name": "managing_director", "display_name": "Managing Director", "tenant_id": null, "requires_mfa": true,  "is_active": true },
    { "id": "uuid", "name": "member",            "display_name": "Member",            "tenant_id": null, "requires_mfa": false, "is_active": true }
  ]
}
```

---

## What Group Mapping Needs from Catalog Admin

### 1. Rebuild and push `:main` Docker image (Root blocker)

The source code already has everything — it just needs to be built and pushed:

```bash
# In iam-catalog-admin repo
docker build -t ghcr.io/bcbp-solutions-fzc-llc/iam-catalog-admin:main .
docker push ghcr.io/bcbp-solutions-fzc-llc/iam-catalog-admin:main
```

The new image must include:
- Migration `000005_roles.up.sql` — creates `roles` table
- `role_handler.go` — serves `GET /api/v1/internal/roles`
- Platform default roles seeded at startup (`tenant_owner`, `tenant_admin`, `tender_admin`, `director`, `managing_director`, `member`)

---

### 2. Confirm `RoleCatalogChanged` event routing

The `RoleCatalogChanged` event must be routed from the `iam-catalog-events` SNS topic
to Group Mapping's SQS queue.

| SNS Topic | SQS Queue (Group Mapping) |
|-----------|--------------------------|
| `iam-catalog-events` | `catalog-groupmap-roles-q` |

**Please confirm:**
- [ ] SNS subscription exists for `catalog-groupmap-roles-q`
- [ ] Filter policy passes `RoleCatalogChanged` event type to this queue
- [ ] Group Mapping's IRSA policy has `sqs:ReceiveMessage` on `catalog-groupmap-roles-q`
  (already added on our side: `deploy/iam/policy.json`)

---

### 3. Share stable platform role UUIDs

Once the image is rebuilt, platform default roles will be seeded with
auto-generated UUIDs. Group Mapping needs these UUIDs for:
- Local development seed data
- Test cases that reference specific role IDs

**Please share** the UUID for each platform default role after first deploy:

| Role name | UUID |
|-----------|------|
| `tenant_owner` | |
| `tenant_admin` | |
| `tender_admin` | |
| `director` | |
| `managing_director` | |
| `member` | |

> **Note:** Group Mapping's local dev seed uses fixed UUIDs
> (`00000001-0001-0001-0001-00000000000N`) via `deploy/local/postgres-init/04-catalog-roles.sh`.
> These only apply to local development. Production UUIDs will differ.

---

## Impact of Not Fixing

| Endpoint | Current behaviour | After fix |
|----------|-------------------|-----------|
| `PUT /api/v1/tenants/:id/group-mappings/tenant-roles` (GM-5) | **503** CATALOG_SERVICE_UNAVAILABLE | 200 with role validation |
| `GET /api/v1/tenants/:id/group-mappings/tenant-roles` (GM-6) | 200 but `role_name` empty | 200 with enriched role fields |
| `POST /internal/tenants/:id/group-resolution` (GM-I1) | 200 but `role_name` empty | 200 with enriched role fields |

GM-5 is completely blocked — **companies cannot configure custom role group mappings at all** until this is resolved.

---

## Deployment Sequence (once image is ready)

```
1. Deploy new catalog-admin image  →  roles table seeded, CAT-I3 live
2. Apply group-mapping migration 0004  →  enforces NOT NULL on role_id, drops role_code
3. No group-mapping binary redeploy needed  →  already running with role_id support
```

---

## Done When

- [ ] `GET /api/v1/internal/roles` returns 200 with 6 platform default roles
- [ ] `RoleCatalogChanged` event arrives on `catalog-groupmap-roles-q` after a role write
- [ ] Platform role UUIDs shared with Group Mapping team
- [ ] Group Mapping GM-5 `PUT` returns 200 (end-to-end verified)

---

*Prepared by IAM / Group Mapping team — 23 December 2026*
