package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	pgmigrate "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/migrate"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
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
	if err := preflightAppRole(ctx, dsn); err != nil {
		return err
	}
	// fs.Sub on an embedded FS with a known directory path is infallible;
	// an error here would be a build-time programming mistake.
	sub, _ := fs.Sub(migrationsFS, "migrations") //nolint:errcheck // infallible: see comment above
	runner := &pgmigrate.Runner{FS: sub, DSN: dsn}
	if len(log) > 0 && log[0] != nil {
		runner.Logger = NewLoggerAdapter(log[0])
	}
	return runner.Up(ctx)
}

// ErrUnsafeAppRole is returned by RunMigrations when a pre-existing
// group_mapping_app is SUPERUSER or BYPASSRLS (or a member of such a role).
var ErrUnsafeAppRole = errors.New("postgres: group_mapping_app must be NOSUPERUSER NOBYPASSRLS (and not a member of such a role) — row-level security would not apply to it")

// preflightTimeout bounds the migration preflight connection and query.
const preflightTimeout = 30 * time.Second

// preflightAppRole refuses an unsafe pre-existing group_mapping_app BEFORE
// the migration runner starts. 0001_init makes the same check in SQL, but
// by then golang-migrate has already marked the version dirty, so a refusal
// there left every later run failing with ErrMigrationDirty until someone
// hand-edited pgcommon_migrations. Checked here, a refusal leaves the
// database untouched and a re-run after the DBA fixes the role just works.
func preflightAppRole(ctx context.Context, dsn string) error {
	// Bounded: without it a blackholed database address hangs for the OS
	// TCP timeout before the runner even starts.
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("postgres: migration preflight: parse DSN: %w", err)
	}
	// golang-migrate's own x-* DSN options (x-migrations-table, …) are
	// stripped by the runner, but pgx would send them to the server as
	// run-time parameters, which rejects them.
	for k := range cfg.RuntimeParams {
		if strings.HasPrefix(k, "x-") {
			delete(cfg.RuntimeParams, k)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("postgres: migration preflight connect: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }() //nolint:errcheck // best-effort close of a one-shot connection
	var unsafe bool
	if err := conn.QueryRow(ctx, `
		SELECT COALESCE((
			SELECT bool_or(r.rolsuper OR r.rolbypassrls)
			FROM pg_roles app, pg_roles r
			WHERE app.rolname = 'group_mapping_app'
			  AND pg_has_role(app.oid, r.oid, 'MEMBER')
		), false)`).Scan(&unsafe); err != nil {
		return fmt.Errorf("postgres: migration preflight: %w", err)
	}
	if unsafe {
		return ErrUnsafeAppRole
	}
	return nil
}
