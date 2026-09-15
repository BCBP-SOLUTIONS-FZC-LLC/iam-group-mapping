package postgres

import (
	"context"
	"embed"
	"io/fs"

	pgmigrate "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/migrate"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
)

// migrationsFS embeds every .sql file under migrations/ into the binary,
// matching iam-user-profile's and iam-org-membership's own pattern —
// migrations ship with the service, applied by the service itself at
// startup via pgmigrate.Runner (platform-pgcommon/pkg/migrate), rather
// than by a separate external golang-migrate CLI invocation.
//
//go:embed migrations/*.sql
var migrationsFS embed.FS

// RunMigrations applies all pending migrations against dsn. dsn MUST bypass
// PgBouncer (see MigrationDSNFromEnv) — the runner acquires a Postgres
// advisory lock, which is session-scoped and breaks under transaction
// pooling. Concurrent callers (e.g. two pods starting simultaneously during
// a rolling deploy) serialize on that lock; pgmigrate.Runner sets a 30s
// lock_timeout so a stuck deploy doesn't block indefinitely.
//
// log is optional (variadic so a bare RunMigrations(ctx, dsn) still
// compiles) — when provided, each migration step is logged through it via
// LoggerAdapter instead of going nowhere.
func RunMigrations(ctx context.Context, dsn string, log ...port.Logger) error {
	// fs.Sub on an embedded FS with a known directory path is infallible;
	// an error here would be a build-time programming mistake.
	sub, _ := fs.Sub(migrationsFS, "migrations") //nolint:errcheck // infallible: see comment above
	runner := &pgmigrate.Runner{FS: sub, DSN: dsn}
	if len(log) > 0 && log[0] != nil {
		runner.Logger = NewLoggerAdapter(log[0])
	}
	return runner.Up(ctx)
}
