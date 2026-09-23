# The Reconcile Algorithm

`internal/core/domain/reconcile.go`:
```go
func Reconcile[T any](current, desired []T, key func(T) string) (toInsert, toDelete []T)
```

1. Builds `currentByKey map[string]T` from `current`, keyed by `key(c)`.
2. For each `d` in `desired`: compute `k := key(d)`; record `k` in a `desiredKeys` set; if `k` is **not** in `currentByKey`, append `d` to `toInsert`.
3. For each `k` in `currentByKey` **not** present in `desiredKeys`: append the current row to `toDelete`.
4. Rows whose key exists in **both** sets are returned in neither slice — the "retained" set, left completely untouched by `Reconcile` itself (no `UPDATE`, no `updated_at` bump).

`Reconcile` does no field-value comparison — equality is entirely delegated to the caller-supplied `key` function. All three call sites lower-case the group name (`strings.ToLower(m.KeycloakGroupName)`), so group-name matching is case-insensitive at the reconcile layer independent of Postgres collation. `group_dept_repository.go`'s key additionally appends `"\x00" + m.DepartmentID.String()` (GDM-1's natural key includes department).

**Important caveat — retained-but-changed rows:** because the dept-role/tenant-role key is `keycloak_group_name` only (not `role_code`), a "retained" row can still carry a *different* desired `role_code`. `Reconcile` has no notion of this. Each of those two repositories therefore does a manual second pass after calling `Reconcile`: for every `desired` row whose key is retained but whose `RoleCode` differs from the existing row, issue an explicit `UPDATE ... SET role_code = $1 WHERE id = $2`. **This was a real, previously-silent bug** — a role-code-only change on an existing group would return `200` but write nothing — fixed and documented in CHANGELOG. `group_dept_mappings` needs no such pass since its key already includes `department_id`.

Called from all three repositories' `ReplaceMappings`, inside `withTenantTx`, immediately after the `SELECT ... FOR UPDATE` lock and before any DELETE/UPDATE/INSERT.

# Full-Replacement Write Flow (GM-2, GM-4, GM-6)

Same shape for all three PUT endpoints:

1. **Handler** (`handler_dept_roles.go` / `handler_dept_mappings.go` / `handler_tenant_roles.go`): parses `:id`, binds the JSON body (415/400 on failure), converts DTOs to domain structs, calls `svc.Replace*Mappings(ctx, tenantID, desired)`.
2. **Service** (`group_mapping_service.go`):
   - `m.Validate()` on every desired row first — pure, no I/O (e.g. rejects `role_code == "member"` before any DB/catalog call).
   - **GM-4 only:** `validateDepartments(ctx, desired)` against the Catalog Service (see next section) — gates whether the repository is even called.
   - `repo.ReplaceMappings(ctx, tenantID, desired)`.
   - On success: `metrics.RecordWrite(ctx, mappingType, "success")`, then `invalidateMappingsCache(ctx, tenantID)` — **after** the repository call returns, i.e. after the transaction has already committed.
3. **Repository** (`ReplaceMappings`), one `withTenantTx` call — one transaction, one GUC bind:
   - `SELECT ... WHERE tenant_id=$1 FOR UPDATE` — locks and loads `current`.
   - `domain.Reconcile(current, desired, key)` → `toInsert, toDelete`.
   - `DELETE FROM ... WHERE id = ANY($1::uuid[])` for `toDelete` (skipped if empty).
   - Dept-role/tenant-role only: the retained-but-changed `UPDATE` pass.
   - `INSERT INTO ...` per row in `toInsert`.
   - Re-`SELECT` the final tenant state to return.
   - **Everything above is inside one transaction** — commits or rolls back atomically together.
4. **Cache invalidation timing:** strictly after commit, best-effort. A failed `DEL` is logged and does not fail the request — the stale `gm:mappings:{tenant}:local` entry simply expires on its 120s TTL. Invalidating before commit would race a concurrent read and re-populate stale data.

The `SELECT ... FOR UPDATE` lock is the concurrency-control mechanism (see "Concurrency" below) — GM-4's catalog validation happens entirely outside and before any transaction/repository call, as a separate (possibly cache-served) HTTP round-trip.

# Department Validation Flow (GM-4)

`ReplaceDeptMappings` validates the **whole batch at once**, before `deptRepo.ReplaceMappings` is ever invoked — whole-request, fail-closed: if any single referenced department is invalid, **nothing** is written.

1. `validateDepartments(ctx, desired)` de-dupes `desired[].DepartmentID` into a unique set, then calls `catalog.ValidateDepartments(ctx, ids)` **once** for the entire set (not per-row).
2. `catalogclient.Client.ValidateDepartments`: fetches the full department list via `departments(ctx)` (cache-aside on `gm:departments`, 600s TTL — see `api-and-events.md`), builds `activeByID`, returns every input ID that is missing or `is_active=false`.
3. `departments(ctx)` tries the cache first; on miss (or a cache read error, which is logged and falls through), calls the Catalog Service (`GET /api/v1/internal/departments`, headers `X-User-Id: iam-system` / `X-User-Roles: iam-system`, W3C traceparent injected) and back-fills the cache on success.
4. Back in the service:
   - `ValidateDepartments` itself returning an error (cache cold **and** the HTTP call failed) → `domain.ErrCatalogUnavailable` → **503 `catalog_service_unavailable`**. This only happens when the cache is cold; a warm cache means the PUT succeeds even if the Catalog Service is currently down.
   - Call succeeds but `len(invalid) > 0` → `domain.NewError(ErrCodeDepartmentNotInCatalog, ...)` listing every invalid ID → **422 `department_not_in_catalog`**.
   - Only a `nil` result proceeds to `deptRepo.ReplaceMappings`.

# Internal JIT Resolution Flow (GM-I1)

1. **Handler** (`handler_resolution.go`): parses `:id`, binds `{groups: [...]}`, no RBAC/JWT check in-process (mTLS-only network boundary). Calls `svc.ResolveGroups(ctx, tenantID, req.Groups)`.
2. **Service** `GroupMappingService.ResolveGroups`: calls `loadFullSnapshot(ctx, tenantID)` **directly** — not `mappingsSnapshot` (the cache-aside path GM-1/3/6 use). Always a live DB read, never touching `gm:mappings:{tenant}:local`.
3. `loadFullSnapshot` fans out concurrently via `errgroup` to all three repositories' `GetMappings(ctx, tenantID)` (a plain, unfiltered `SELECT` per table).
4. `filterResolution(snapshot, groupNames)`: builds a `wanted` set of `strings.ToLower(strings.TrimSpace(g))` for every input name, then keeps only rows from each of the three slices where `strings.ToLower(m.KeycloakGroupName)` is in `wanted`. **This is a Go-side filter, not a SQL `ILIKE`/citext comparison** — matching happens in-process after an unfiltered `SELECT`.
   - Each repository *also* exposes a SQL-level `ResolveGroups(tenantID, groupNames)` method (`WHERE lower(keycloak_group_name) = ANY($2)`) on the port/interface, but it is **not** the code path this flow actually exercises today — `GroupMappingService.ResolveGroups` calls `loadFullSnapshot` → repo `GetMappings`, not repo `ResolveGroups`. Worth confirming with the team before assuming the docs/diagrams describe SQL-side filtering.
5. Response: `GroupResolutionResponse{DeptMappings, DeptRoleMappings, TenantRoleMappings}` — all three arrays always present, never null.
6. Confirmed no cache interaction anywhere in this path — `metrics.RecordCacheHit` is never called here (only `mappingsSnapshot` calls it).

# Offboarding (`TenantMembershipsPurged`) Consumer Flow

0. If the envelope carries a `dataschema` (Core published it through its Glue codec), platform-events decodes `data` first via the consumer's `GlueDecoder` (strips the 18-byte header, no registry). Without that codec the decode fails and the message never reaches `Handle`.
1. SQS delivers `events.Envelope[json.RawMessage]` to `OffboardingConsumer.Handle` — `events.NewSQSConsumer`'s dispatch loop has already bound `pgcommon.WithGUCSet(ctx, GUCSet{TenantID: env.TenantID})` onto `ctx` from the envelope before calling `Handle`, though the repository layer's own `withTenantTx` binding below remains the sanctioned path regardless.
2. Reject wrong `env.Type` via `ackUnknown` (`dedup.go`) — logs, increments `group_mapping_unknown_event_acknowledged_total`, and **`MarkProcessed`s the id anyway** so a redelivered unknown type can't storm the consumer forever (not a bare log-and-ignore); reject invalid/missing `id`/`tenant_id` UUIDs (error, left on queue).
3. `skipDuplicate(ctx, idempotency, metrics, eventID)` (`dedup.go`) — composite key `(event_id, consumer="offboarding_consumer")`. Already processed → increments `group_mapping_processed_events_duplicates_total`, logs "duplicate TenantMembershipsPurged delivery, skipping cascade" + return `nil` (acked, no re-run).
4. `OffboardingService.HandleTenantOffboarded(ctx, tenantID)` — **three independent** repository calls, each its own `withTenantTx` transaction, **not** one shared transaction: `deptRoleRepo.DeleteTenantMappings`, `tenantRoleRepo.DeleteTenantMappings`, `deptRepo.DeleteTenantMappings`. Each is independently idempotent (deleting nonexistent rows is a no-op) — exactly why three separate transactions is safe under partial-failure retry.
5. `cache.InvalidateMappings(ctx, tenantID)` — best-effort, logged on failure.
6. Only after step 4 returns `nil`: `idempotency.MarkProcessed(ctx, eventID)`.
7. **Ack/nack:** `Handle` returning `nil` → message deleted (ack). Any non-nil error (invalid envelope, idempotency-check failure, cascade failure, mark-processed failure) leaves the message on the queue for redelivery; after `maxReceiveCount=5` SQS moves it to the DLQ. `WithDeadLetterHandler` is purely observability — it takes the 5th delivery (`WithMaxReceiveCount(4)`; `Handle` sees deliveries 1–4) and always returns a non-nil error itself so it never intercepts the actual SQS deletion.

# Concurrency & Consistency

## No optimistic locking

There is **no** per-row `WHERE ... AND record_version = $n` anywhere in this codebase. Reconcile writes never `UPDATE` an existing row except the dept-role/tenant-role role_code-change case above. `record_version` is a pure audit column, bumped by the `touch_row()` trigger — every mapping's `record_version` field is only ever scanned/read, never compared or set by application code. (Contrast with `iam-user-profile`, which does use `record_version` for optimistic concurrency on its endpoints — this service does not.)

## Concurrent PUTs — row-level lock, not versioning

Every `ReplaceMappings` opens its transaction with `SELECT ... WHERE tenant_id = $1 FOR UPDATE`. Two concurrent PUTs for the **same tenant + same table** serialize: the second blocks on the lock until the first transaction commits/rolls back, so they never compute conflicting `{toInsert, toDelete}` sets against a stale snapshot. Each of the three mapping tables has its own independent lock scope — a PUT to department-roles and a concurrent PUT to tenant-roles for the same tenant do **not** block each other. No advisory locks (`pg_advisory_lock`) exist anywhere in this codebase — the row-level `FOR UPDATE` is the only explicit locking primitive.

## Idempotency

- **Offboarding consumer:** `processed_events`, composite key `(event_id, consumer)`, hardcoded `consumer = "offboarding_consumer"`. Check-then-mark: `IsProcessed` before the cascade, `MarkProcessed` (`ON CONFLICT DO NOTHING`) only after it succeeds. Retention: 8 days via an hourly batched sweep (`CleanupExpired`), not a per-row expiry column.
- **HTTP endpoints:** no `Idempotency-Key` header support anywhere. GM-2/4/5's idempotency is a natural byproduct of full-replacement semantics — the same desired set submitted twice produces zero writes the second time — not a request-deduplication mechanism.

## Background work & shutdown (`cmd/group-mapping/main.go`)

**There is exactly one periodic background goroutine that writes to the DB:** `runProcessedEventsCleanup` (hourly, deletes `processed_events` rows older than 8 days). Everything else running under the top-level `errgroup` is a long-lived server/consumer, not a sweeper:
1. HTTP server (`httpServer.ListenAndServe`)
2. Metrics server (separate port)
3. SQS events consumer (`eventsConsumer.Start`)
4. `runProcessedEventsCleanup` (hourly ticker)
5. A shutdown-waiter goroutine: on `SIGINT`/`SIGTERM`, uses a **fresh** `context.Background()` with a 10s timeout (deliberately not derived from the already-canceled base context) to shut down HTTP, then metrics, then `eventsConsumer.Stop()` — in that explicit order.

After `group.Wait()` returns, `main`'s `defer`s run in reverse registration order (as Go always does): `valkeyClient.Close()`, then `pgPool.DrainAndClose` (10s, waits for in-flight `WithConn`/`RunInTx` callbacks rather than aborting them), then `tel.Shutdown` last (5s — `gincommon.Shutdown(logger)` flushes tracing + the Zap logger, then the business-metrics `MeterProvider` shuts down).

**There is deliberately no outbox, no SNS publisher, and no other background sweeper.** This confirms the zero-events-published design at the code level, not just the docs: the only DB-writing background loop besides request/event handling is the `processed_events` retention cleanup.
