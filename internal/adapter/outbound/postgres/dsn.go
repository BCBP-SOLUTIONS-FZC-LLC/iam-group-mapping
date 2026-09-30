package postgres

import (
	"fmt"
	"os"
	"strings"
	"time"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
)

// DSNFromEnv returns the application pool's DSN, delegating parsing and
// assembly entirely to pgcommon.ConfigFromEnv() (DATABASE_URL, or the
// PG_HOST/PG_PORT/PG_USER/PG_PASSWORD/PG_DBNAME/PG_SSLMODE fallback) so
// there is exactly one DSN-assembly implementation instead of a second one
// hand-rolled here, matching iam-org-membership's and iam-realm-provisioner's
// own DSNFromEnv.
//
// When DATABASE_URL is set it is returned verbatim. When the DSN is
// assembled from PG_* parts, ApplyStatementTimeout also layers
// PG_STATEMENT_TIMEOUT on as a startup option — but that is only a
// connection-level fallback: behind PgBouncer startup options are dropped
// or rejected, and with DATABASE_URL they are never added. The
// authoritative timeouts are the per-transaction ones withTenantTx applies
// (tenanttx.go's applyTxTimeouts / SetTxTimeouts).
func DSNFromEnv() string {
	cfg, _ := pgcommon.ConfigFromEnv()
	if os.Getenv("DATABASE_URL") != "" {
		return cfg.DSN
	}
	return ApplyStatementTimeout(cfg.DSN)
}

// ApplyStatementTimeout appends a server-side statement_timeout option to dsn
// so hung queries release pool connections instead of holding them for the
// full HTTP deadline. PG_STATEMENT_TIMEOUT accepts a Go duration string
// (e.g. "5s", "500ms"). This has no pgcommon equivalent — pgcommon.Config has
// no statement-timeout field — so it remains a small extension layered on
// top of the pgcommon-built DSN rather than a full DSN builder. Ignored when
// dsn is empty or PG_STATEMENT_TIMEOUT is unset, invalid, or non-positive.
func ApplyStatementTimeout(dsn string) string {
	if dsn == "" {
		return dsn
	}
	if t := os.Getenv("PG_STATEMENT_TIMEOUT"); t != "" {
		if d, err := time.ParseDuration(t); err == nil && d > 0 {
			if strings.Contains(dsn, "statement_timeout") {
				return dsn
			}
			// dsn may or may not already carry a query string (e.g. a bare
			// MIGRATION_DATABASE_URL with no "?sslmode=..." suffix) — using
			// "&" unconditionally would produce an invalid DSN like
			// ".../db&options=..." with no preceding "?".
			sep := "?"
			if strings.Contains(dsn, "?") {
				sep = "&"
			}
			dsn += fmt.Sprintf("%soptions=-c%%20statement_timeout%%3D%d", sep, d.Milliseconds())
		}
	}
	return dsn
}

// MigrationDSNFromEnv returns the DSN used to apply schema migrations.
// Migrations MUST bypass PgBouncer — the migration runner acquires a
// Postgres advisory lock, which is session-scoped and breaks under
// transaction pooling. MIGRATION_DATABASE_URL should point at a role with
// DDL privileges (see the CREATE ROLE/GRANT block in
// migrations/0001_init.up.sql) — never the runtime app role
// (group_mapping_app), which deliberately has no such privileges. Falls
// back to the app DSN for local dev, where the app role's own Postgres
// user may already have the needed privileges.
//
// PG_STATEMENT_TIMEOUT is deliberately NOT applied here: it is sized for
// request-path queries (5s), and a migration inheriting it would fail any
// future index build or backfill on a populated table mid-way, leaving the
// schema marked dirty until someone forces the version by hand.
func MigrationDSNFromEnv() string {
	if dsn := os.Getenv("MIGRATION_DATABASE_URL"); dsn != "" {
		return dsn
	}
	cfg, _ := pgcommon.ConfigFromEnv()
	return cfg.DSN
}
