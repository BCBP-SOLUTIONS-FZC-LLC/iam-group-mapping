# The Reconcile Algorithm

`internal/core/domain/reconcile.go`:
```go
func Reconcile[T any](current, desired []T, key func(T) string) (toInsert, toDelete []T)
```

1. Builds `currentByKey map[string]T` from `current`, keyed by `key(c)`.
2. For each `d` in `desired`: compute `k := key(d)`; record `k` in a `desiredKeys` set; if `k` is **not** in `currentByKey`, append `d` to `toInsert`.
3. For each `k` in `currentByKey` **not** present in `desiredKeys`: append the current row to `toDelete`.
4. Rows whose key exists in **both** sets are returned in neither slice — the "retained" set, left completely untouched by `Reconcile` itself (no `UPDATE`, no `updated_at` bump).

`Reconcile` does no field-value comparison — equality is entirely delegated to the caller-supplied `key` function. All three call sites key on `domain.GroupKey(m.KeycloakGroupName)` (NFC + Unicode case folding) — the same function that fills the stored `group_key` column behind the unique indexes and that GM-I1 and the DTO duplicate checks use — so group-name matching is case-insensitive identically everywhere, independent of the database's `LC_CTYPE`. `group_dept_repository.go`'s key additionally appends `"\x00" + m.DepartmentID.String()` (GDM-1's natural key includes department).

**Important caveat — retained-but-changed rows:** because the dept-role/tenant-role key is `keycloak_group_name` only (not `role_code`), a "retained" row can still carry a *different* desired `role_code`. `Reconcile` has no notion of this. Each of those two repositories therefore does a manual second pass after calling `Reconcile`: for every `desired` row whose key is retained but whose `RoleCode` differs from the existing row, include it in one batched `UPDATE ... SET role_code = u.role_code, keycloak_group_name = u.name FROM unnest($1::uuid[], $2::text[], $3::text[]) AS u(id, name, role_code) WHERE m.id = u.id`. **This was a real, previously-silent bug** — a role-code-only change on an existing group would return `200` but write nothing — fixed and documented in CHANGELOG. The same pass also fires when only the **spelling** of a retained name changed (the key is case-insensitive, so `Owners` → `owners` is the same row) — otherwise a case-only rename would also be a silent no-op. `group_dept_mappings` gets a rename-only pass for the same reason (its key already includes `department_id`, so there is no role to change). Every UPDATE counts toward `ReconcileSummary.Updated`. Repository errors identify rows by index (`desired row N` / `new row N`), never by group name, so a logged cause never leaks tenant configuration.

Called from all three repositories' `ReplaceMappings`, inside `withTenantTx`, immediately after the per-tenant advisory lock and current-state read, before any DELETE/UPDATE/INSERT.

# Full-Replacement Write Flow (GM-2, GM-4, GM-6)

Same shape for all three PUT endpoints:

1. **Handler** (`handler_dept_roles.go` / `handler_dept_mappings.go` / `handler_tenant_roles.go`): parses `:id`, binds the JSON body (415/400 on failure), converts DTOs to domain structs (`domain.NormalizeGroupName`: trims surrounding whitespace and NFC-normalizes `keycloak_group_name`), rejects case-insensitive duplicate keys (400), calls `svc.Replace*Mappings(ctx, tenantID, actorFrom(c), desired)` — the `domain.Actor` (gateway-verified user id + roles) drives GM-5's ownership rule and the write audit log. `mappings` is `binding:"required,max=500,dive"` — a missing, misspelled, or `null` key is a 400, never an implicit "delete everything"; an explicit `[]` still clears. Unknown JSON fields are ignored deliberately (clients round-trip GET DTOs).
2. **Service** (`group_mapping_service.go`):
   - `m.Validate()` on every desired row first — pure, no I/O (e.g. rejects `role_code == "member"` before any DB/catalog call).
   - **GM-4 only:** `validateDepartments(ctx, desired)` against the Catalog Service (see next section) — gates whether the repository is even called.
   - `repo.ReplaceMappings(ctx, tenantID, desired)`.
   - On success: `metrics.RecordWrite(ctx, mappingType, "success")`, then `invalidateMappingsCache(ctx, tenantID)` — **after** the repository call returns, i.e. after the transaction has already committed. On failure the result label is `rejected` (4xx: validation, 403, 409, 422), `canceled` (the client went away — `context.Canceled`), or `error` (5xx) only. A Catalog failure keeps its cause (`domain.WithCause`).
3. **Repository** (`ReplaceMappings`), one `withTenantTx` call — one transaction, one GUC bind:
   - `lockTenantTable` — `pg_advisory_xact_lock(hashtextextended('<table>:<tenant>', 0))`, released at COMMIT/ROLLBACK.
   - Plain `SELECT ... WHERE tenant_id=$1` — loads `current` (taken after the lock, so it sees the previous writer's committed rows).
   - `domain.Reconcile(current, desired, key)` → `toInsert, toDelete`.
   - `DELETE FROM ... WHERE id = ANY($1::uuid[])` for `toDelete` (skipped if empty).
   - The retained-but-changed `UPDATE` pass (role change and/or case-only rename; dept mappings: rename only) — **one** statement over `unnest()`ed arrays.
   - `INSERT INTO ... SELECT ... FROM unnest(...)` — **one** statement for all of `toInsert` (was one per row; per-row round trips under the lock pushed concurrent writers past `lock_timeout` into spurious 409s).
   - Re-`SELECT` the final tenant state to return.
   - **Everything above is inside one transaction** — commits or rolls back atomically together.
4. **Cache invalidation timing:** strictly after commit, best-effort. `InvalidateMappings` overwrites `gm:mappings:{tenant}:local` with a 15s `__invalidated__` fence (not a `DEL`); `SetMappings` is `SET NX` and `GetMappings` treats the fence as a miss, so a reader that loaded a pre-write snapshot can't write it back over the fence. Consequence: reads in the 15s after a write go to Postgres uncached. The invalidation runs on `context.WithoutCancel(ctx)` — the write already committed, so a client disconnect or the request deadline must not skip the fence (go-redis fails fast on a done context) — with a 1s timeout per attempt and one retry. A final failure is logged, increments `iam_group_mapping_cache_invalidation_failures_total`, and does not fail the request — the stale entry expires on its 120s TTL.

The advisory lock is the concurrency-control mechanism (see "Concurrency" below) — GM-4's catalog validation happens entirely outside and before any transaction/repository call, as a separate (possibly cache-served) HTTP round-trip.

# Department Validation Flow (GM-4)

`ReplaceDeptMappings` validates the **whole batch at once**, before `deptRepo.ReplaceMappings` is ever invoked — whole-request, fail-closed: if any single referenced department is invalid, **nothing** is written.

1. `validateDepartments(ctx, desired)` de-dupes `desired[].DepartmentID` into a unique set, then calls `catalog.ValidateDepartments(ctx, ids)` **once** for the entire set (not per-row).
2. `catalogclient.Client.ValidateDepartments`: fetches the full department list via `departments(ctx)` (cache-aside on `gm:departments`, 600s TTL — see `api-and-events.md`), builds `activeByID`, returns every input ID that is missing or `is_active=false`. If the list came from cache and rejects any ID, it refetches once (a department created in the last 600s would otherwise be a false 422); if that refetch fails, the cached verdict stands.
3. `departments(ctx)` tries the cache first; on miss (or a cache read error, which is logged and falls through), calls the Catalog Service (`GET /api/v1/internal/departments`, headers `X-User-Id: iam-system` / `X-User-Roles: iam-system`, W3C traceparent injected) and back-fills the cache on success. Fetches are collapsed via `singleflight` (on a context detached from any one caller's cancellation) and the response body is capped at 8 MiB.
4. Back in the service:
   - `ValidateDepartments` itself returning an error (cache cold **and** the HTTP call failed) → `domain.ErrCatalogUnavailable` → **503 `catalog_service_unavailable`**. This only happens when the cache is cold; a warm cache means the PUT succeeds even if the Catalog Service is currently down.
   - Call succeeds but `len(invalid) > 0` → `domain.NewError(ErrCodeDepartmentNotInCatalog, ...)` listing every invalid ID → **422 `department_not_in_catalog`**.
   - Only a `nil` result proceeds to `deptRepo.ReplaceMappings`.

# Internal JIT Resolution Flow (GM-I1)

1. **Handler** (`handler_resolution.go`), registered only on the internal engine (`Router.InternalHandler()`, served on `INTERNAL_HTTP_PORT`; `HTTP_PORT` does not route `/internal/*`): parses `:id`, binds `{groups: [...]}` (`binding:"required,max=1000"` — missing key → 400), no RBAC/JWT check in-process (mTLS-only network boundary). Calls `svc.ResolveGroups(ctx, tenantID, req.Groups)`.
2. **Service** `GroupMappingService.ResolveGroups`: `normalizeGroupNames` applies `domain.NormalizeGroupName` (trim + NFC), drops blanks, duplicates (judged by `domain.GroupKey`), and names over 255 bytes (no stored name can match them). Empty after normalization → returns an empty `NewGroupResolution()` with **no DB call**.
3. Otherwise one call to `port.GroupResolver.ResolveGroups` (`postgres.GroupResolutionRepository`): the three per-table lookups run as three statements inside **one** `withTenantTx`, on one pooled connection (`WHERE tenant_id = $1 AND group_key = ANY($2::text[])`, names mapped through `domain.GroupKey` in Go, served by the `(tenant_id, group_key)` unique indexes). This replaced three concurrent transactions via `errgroup`, which held three connections per login and could exhaust the pool at a handful of concurrent logins; the per-repo `ResolveGroups` methods still exist. Postgres `lower()` is not used — its result depends on `LC_CTYPE` (a C-ctype database folds only ASCII). Not `mappingsSnapshot` (the cache-aside path GM-1/3/6 use) and not `loadFullSnapshot` — always a live, filtered DB read, never touching `gm:mappings:{tenant}:local`.
4. No cache interaction anywhere in this path (GM-D3) — `metrics.RecordCacheHit` is never called here (only `mappingsSnapshot` calls it).
5. Response: `GroupResolutionResponse{DeptMappings, DeptRoleMappings, TenantRoleMappings}` — all three arrays always present, never null. A caller that cancels mid-call gets `499 client_closed_request` and the call is counted `resolution_calls_total{result="canceled"}`, not `error`.

# Offboarding (`TenantMembershipsPurged`) Consumer Flow

0. If the envelope carries a `dataschema` (Core published it through its Glue codec), platform-events decodes `data` first via the consumer's `GlueDecodeCodec` (strips the 18-byte header, no registry). Without that codec the decode fails and the message never reaches `Handle`.
1. SQS delivers `events.Envelope[json.RawMessage]` to `OffboardingConsumer.Handle` — `events.NewSQSConsumer`'s dispatch loop has already bound `pgcommon.WithGUCSet(ctx, GUCSet{TenantID: env.TenantID})` onto `ctx` from the envelope before calling `Handle`, though the repository layer's own `withTenantTx` binding below remains the sanctioned path regardless.
1a. **Pipeline** (`pipeline.go`), outermost first: DLQ routing → `platform_messages_*` metrics → `rejectMalformed` (empty type or non-UUID id → `ErrMalformedEnvelope`, before the inbox) → `validateConsumed` (`data` against the embedded schema; a violation → `ErrSchemaViolation`; a type with no schema passes through) → inbox dedup → `Handle`. The DLQ router forwards every **permanent reject** (`dlqReason`: `schema_violation`, `malformed_envelope`, `payload_mismatch`, `stale_purge`) to the RedrivePolicy DLQ on its **first** delivery through platform-events' `DLQPublisher`, with `DLQReason`/`EventType` attributes and `dataschema` cleared, then acks it. If `ResolveDLQ` failed at startup, or a forward fails, the reject takes the normal retry-then-redrive path.
2. An **empty** `env.Type` is a permanent reject (`ErrMalformedEnvelope`, forwarded to the DLQ), never treated as a purge. Any other non-matching type is rejected via the unknown-type branch of `OffboardingConsumer.Handle` (platform-events `inbox.Handler`) — logs, increments `iam_group_mapping_unknown_event_acknowledged_total`, and **`MarkProcessed`s the id anyway** so a redelivered unknown type can't storm the consumer forever (not a bare log-and-ignore); reject invalid/missing `id`/`tenant_id` UUIDs (`ErrMalformedEnvelope`), and a payload `data.tenant_id` that differs from the envelope's (`ErrPayloadMismatch`). A payload without `tenant_id`, or an absent/null one, now fails `validateConsumed` first (`schema_violation`): the producer's schema requires `tenant_id`. An envelope whose `time` is older than 8 days (`maxEventAge`, equal to the `processed_events` retention) is `ErrStalePurge` → forwarded to the DLQ: past that window its dedup record may be pruned, and a late redrive could wipe a tenant re-onboarded under the same id since. A zero timestamp is accepted.
3. `inbox.Handler` (platform-events)(ctx, idempotency, metrics, eventID)` (platform-events `inbox.Handler`) — composite key `(event_id, consumer="offboarding_consumer")`. Already processed → increments `platform_duplicate_messages_total{consumer="offboarding_consumer"}` (platform-events), logs "duplicate TenantMembershipsPurged delivery, skipping cascade" + return `nil` (acked, no re-run).
4. `OffboardingService.HandleTenantOffboarded(ctx, tenantID)` — **three independent** repository calls, each its own `withTenantTx` transaction, **not** one shared transaction: `deptRoleRepo.DeleteTenantMappings`, `tenantRoleRepo.DeleteTenantMappings`, `deptRepo.DeleteTenantMappings` — each takes the same per-tenant advisory lock as `ReplaceMappings`, so a cascade can't interleave with an in-flight PUT. Each is independently idempotent (deleting nonexistent rows is a no-op) — exactly why three separate transactions is safe under partial-failure retry.
5. `cache.InvalidateMappings(ctx, tenantID)` — best-effort, logged on failure.
6. Only after step 4 returns `nil`: `idempotency.MarkProcessed(ctx, eventID)`.
7. **Ack/nack:** `Handle` returning `nil` → message deleted (ack). A permanent reject is forwarded to the DLQ and acked. Any other non-nil error (idempotency-check failure, cascade failure, mark-processed failure) leaves the message on the queue for redelivery; after `maxReceiveCount=5` SQS moves it to the DLQ. `WithDeadLetterHandler` is purely observability — it takes the 5th delivery (`WithMaxReceiveCount(4)`; `Handle` sees deliveries 1–4) and always returns a non-nil error itself so it never intercepts the actual SQS deletion.

# Concurrency & Consistency

## No optimistic locking

There is **no** per-row `WHERE ... AND record_version = $n` anywhere in this codebase. Reconcile writes never `UPDATE` an existing row except the dept-role/tenant-role role_code-change case above. `record_version` is a pure audit column, bumped by the `touch_row()` trigger — every mapping's `record_version` field is only ever scanned/read, never compared or set by application code. (Contrast with `iam-user-profile`, which does use `record_version` for optimistic concurrency on its endpoints — this service does not.)

## Concurrent PUTs — per-tenant advisory lock, not versioning

Every `ReplaceMappings` (and every `DeleteTenantMappings`) calls `lockTenantTable` first: `SELECT pg_advisory_xact_lock(hashtextextended('<table>:<tenant_id>', 0))`, then reads `current` with a plain `SELECT`. Two concurrent PUTs for the **same tenant + same table** serialize: the second blocks until the first commits/rolls back, then reads its committed rows. `SELECT ... FOR UPDATE` was replaced because it locks nothing on a tenant with no rows, and under READ COMMITTED a waiter never sees rows a concurrent transaction inserted — two concurrent first PUTs could merge or hit a unique violation. The lock is transaction-scoped, so it is safe under PgBouncer transaction pooling. Each table has its own lock key — a PUT to department-roles and a concurrent PUT to tenant-roles for the same tenant do **not** block each other.

A waiter is bounded by the per-transaction `lock_timeout` (`PG_LOCK_TIMEOUT`, default 3s; `statement_timeout` from `PG_STATEMENT_TIMEOUT`, default 5s — both applied via `set_config(..., true)` at the start of every `withTenantTx`/`withPool` transaction). Expiry while waiting for **the reconcile lock** (`55P03`, mapped in `lockTenantTable` itself) a residual `23505 unique_violation`, or a deadlock/serialization failure (`40P01`/`40001`) that exhausted `RunInTxWithRetryOpts`' three attempts (`wrapConnErr`) is **409 `mapping_conflict`** — retryable, not a server fault. `loadConfig` requires `PG_LOCK_TIMEOUT` to be non-zero and less than `PG_STATEMENT_TIMEOUT`, so the lock wait always gives up (409) before the statement does (`57014` → `503 request_timeout`). A `55P03` anywhere else (e.g. a read stuck behind a migration's `ACCESS EXCLUSIVE` lock) is a database-side stall: `db_unavailable` (503), visible to 5xx alerting. So is a request that reaches a pool already closed by shutdown (`puddle.ErrClosedPool`, `wrapConnErr`).

**GM-5 ownership rule.** After the lock and the current-rows read, `GroupTenantRoleRepository.ReplaceMappings` runs the guards the service passed — for a caller without `tenant_owner`, `domain.CheckOwnerMappingsUnchanged(current, desired)`: the desired state must map exactly the same groups to `tenant_owner` as the locked current state, compared by exact (NFC-normalized) name — not by `GroupKey` — so a non-owner cannot change even the casing of an owner mapping. Any addition, removal, re-role, or case-only rename of a `tenant_owner` mapping aborts the transaction with `403 role_assignment_forbidden`, changing nothing. Running it under the lock (not as a pre-read in the service) means a concurrent owner write cannot slip between the check and the reconcile.

## Idempotency

- **Offboarding consumer:** `processed_events`, composite key `(event_id, consumer)`, hardcoded `consumer = "offboarding_consumer"`. Check-then-mark: `IsProcessed` before the cascade, `MarkProcessed` (`ON CONFLICT DO NOTHING`) only after it succeeds. Retention: 8 days via a batched sweep (`inbox.Store.Prune`) at startup and then hourly, not a per-row expiry column — and the consumer refuses envelopes older than that window, so dedup never silently lapses.

## Known accepted gap — writes after a purge

There is no tombstone table. After `TenantMembershipsPurged` cascades a tenant's mappings away, a tenant admin still holding a valid (not yet expired) token can `PUT` again and **recreate** that tenant's rows — nothing records that the tenant was offboarded. This is accepted for now: closing it needs a product decision on re-onboarding semantics (a tombstone that blocks writes forever vs. allowing a tenant id to be re-onboarded). The stale-event guard above covers only the reverse direction (an old purge wiping a re-onboarded tenant).
- **HTTP endpoints:** no `Idempotency-Key` header support anywhere. GM-2/4/5's idempotency is a natural byproduct of full-replacement semantics — the same desired set submitted twice produces zero writes the second time — not a request-deduplication mechanism.

## Background work & shutdown (`cmd/group-mapping/main.go`)

**There is exactly one periodic background goroutine that writes to the DB:** `runProcessedEventsCleanup` (deletes `processed_events` rows older than 8 days — once shortly after startup, after up to 1 minute of jitter so replicas started together by a rollout don't sweep in lockstep, then hourly; with only the ticker, pods that never lived a full hour never swept). Everything else running under the top-level `errgroup` is a long-lived server/consumer, not a sweeper:
1. HTTP server (`httpServer.ListenAndServe`, `HTTP_PORT` — `router.Handler()`)
2. Internal server (`internalServer.ListenAndServe`, `INTERNAL_HTTP_PORT` — `router.InternalHandler()`, GM-I1 only)
3. Metrics server (separate port)
4. SQS events consumer (`eventsConsumer.Start`)
5. `runProcessedEventsCleanup` (startup sweep, then hourly ticker)
6. A shutdown-waiter goroutine: on `SIGINT`/`SIGTERM`, uses a **fresh** `context.Background()` with `httpShutdownTimeout` (20s — longer than the 15s request timeout, so an in-flight request finishes before the pool is drained under it; deliberately not derived from the already-canceled base context) to shut down the HTTP and internal servers **concurrently**, then metrics, then `eventsConsumer.Stop()` — in that explicit order.

After `group.Wait()` returns, `main`'s `defer`s run in reverse registration order (as Go always does): `valkeyClient.Close()`, then `pgPool.DrainAndClose` (10s; it waits only for `Pool.WithConn` callbacks — repository transactions go through `pgcommon.RunInTx`, which pgcommon does not track, so they are bounded instead by HTTP shutdown finishing first, the consumer's `Stop`, and `statement_timeout`; pgxpool's `Close` then waits for any connection still checked out), then `tel.Shutdown` last (5s — `gincommon.Shutdown(logger)` flushes tracing + the Zap logger, then the business-metrics `MeterProvider` shuts down).

**There is deliberately no outbox, no SNS publisher, and no other background sweeper.** This confirms the zero-events-published design at the code level, not just the docs: the only DB-writing background loop besides request/event handling is the `processed_events` retention cleanup.
