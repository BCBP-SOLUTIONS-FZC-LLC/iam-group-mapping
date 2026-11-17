package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"time"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/auditoutbox"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/inbox"
	pgmigrate "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/migrate"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// migrationsFS embeds every .sql file under migrations/ into the binary,
// matching iam-user-profile's and iam-org-membership's own pattern —
// migrations ship with the service, applied by the service itself at
// startup via pgmigrate.Runner (platform-pgcommon/v2/pkg/migrate), rather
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
	// platform-events' inbox schema (processed_events) first: 0001_init
	// grants the app role on it. It has its own tracking table
	// (inbox_migrations), so it never collides with pgcommon_migrations.
	inboxRunner := &pgmigrate.Runner{DSN: dsn}
	if len(log) > 0 && log[0] != nil {
		inboxRunner.Logger = NewLoggerAdapter(log[0])
	}
	if err := inbox.ApplySchema(ctx, inboxRunner); err != nil {
		return fmt.Errorf("postgres: apply platform-events inbox schema: %w", err)
	}
	// platform-audit's outbox schema (pending_audit_entries) next, also
	// before this service's migrations: 0002_audit_outbox adds its RLS and
	// grants and fails if the table is missing. Own tracking table
	// (platform_audit_schema_migrations); never vendored, so later library
	// migrations arrive with the library (platform-audit LLD §4.4).
	if err := auditoutbox.ApplySchema(ctx, inboxRunner); err != nil {
		return fmt.Errorf("postgres: apply platform-audit outbox schema: %w", err)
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
	// A one-connection pgcommon pool (direct to Postgres, like the migration
	// runner itself) — every connection this service opens goes through
	// pgcommon.
	pool, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: stripMigrateParams(dsn), MaxConns: 1, MinConns: 1})
	if err != nil {
		return fmt.Errorf("postgres: migration preflight connect: %w", err)
	}
	defer pool.Close()
	var unsafe bool
	if err := pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT COALESCE((
				SELECT bool_or(r.rolsuper OR r.rolbypassrls)
				FROM pg_roles app, pg_roles r
				WHERE app.rolname = 'group_mapping_app'
				  AND pg_has_role(app.oid, r.oid, 'MEMBER')
			), false)`).Scan(&unsafe)
	}); err != nil {
		return fmt.Errorf("postgres: migration preflight: %w", err)
	}
	if unsafe {
		return ErrUnsafeAppRole
	}
	return nil
}

// stripMigrateParams removes golang-migrate's own x-* options
// (x-migrations-table, …) from a URL-form DSN: the migration runner strips
// them itself, but a pgcommon pool would send them to the server as
// run-time parameters, which it rejects. A keyword/value DSN is returned
// unchanged.
func stripMigrateParams(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		return dsn
	}
	q := u.Query()
	changed := false
	for k := range q {
		if strings.HasPrefix(k, "x-") {
			q.Del(k)
			changed = true
		}
	}
	if !changed {
		return dsn
	}
	u.RawQuery = q.Encode()
	return u.String()
}
