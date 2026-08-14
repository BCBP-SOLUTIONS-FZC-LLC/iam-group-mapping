// Package pgcommon provides the shared PostgreSQL access layer used across
// the organization's multi-tenant backend services: pgx/v5 pool
// construction and the mandatory tenant GUC bridge that every tenant-scoped
// transaction must go through.
//
// The GUC bridge binds app.tenant_id for the lifetime of a single
// transaction using "SELECT set_config('app.tenant_id', $1, true)" — the
// parameterized, transaction-local ("true" = is_local) form. This is safe
// under PgBouncer transaction pooling because the setting is scoped to the
// transaction, not the underlying server connection: it is unset the moment
// the transaction commits or rolls back, so it can never leak into a
// different tenant's transaction that later reuses the same pooled
// connection. Session-level SET (without LOCAL) is intentionally not
// exposed by this package because it is not safe under transaction pooling.
//
// This is a locally vendored stand-in for the organization's internal
// platform-pgcommon module, mirroring its public API so that services can
// be built and tested without access to the private module registry.
package pgcommon
