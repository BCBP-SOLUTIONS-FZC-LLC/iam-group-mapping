package postgres

import (
	"os"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
)

// DSNFromEnv returns the application pool's DSN, delegating parsing and
// assembly entirely to pgcommon.ConfigFromEnv() (DATABASE_URL, or the
// PG_HOST/PG_PORT/PG_USER/PG_PASSWORD/PG_DBNAME/PG_SSLMODE fallback) so
// there is exactly one DSN-assembly implementation instead of a second one
// hand-rolled here, matching iam-user-profile's and iam-org-membership's
// own DSNFromEnv.
func DSNFromEnv() string {
	cfg, _ := pgcommon.ConfigFromEnv()
	return cfg.DSN
}

// MigrationDSNFromEnv returns the DSN used to apply schema migrations.
// Migrations MUST bypass PgBouncer — the migration runner acquires a
// Postgres advisory lock, which is session-scoped and breaks under
// transaction pooling. MIGRATION_DATABASE_URL should point at a role with
// DDL privileges (see the CREATE ROLE/GRANT block in
// migrations/0001_init.up.sql) — never the runtime app role
// (group_mapping_app), which deliberately has no such privileges. Falls
// back to DSNFromEnv() for local dev, where the app role's own Postgres
// user may already have the needed privileges.
func MigrationDSNFromEnv() string {
	if dsn := os.Getenv("MIGRATION_DATABASE_URL"); dsn != "" {
		return dsn
	}
	return DSNFromEnv()
}
