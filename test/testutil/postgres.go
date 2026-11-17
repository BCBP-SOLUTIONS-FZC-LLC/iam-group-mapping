// Package testutil provides shared Testcontainers-based fixtures for the
// integration, RLS, and e2e test suites under test/. It is not part of the
// production build. Every Start* function returns an explicit teardown
// function rather than registering via t.Cleanup, so it can be used from
// TestMain (which has no *testing.T) to share one container across an
// entire test binary.
package testutil

import (
	"context"
	"fmt"
	"os"
	"time"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
)

// PostgresFixture is a running PostgreSQL container with migrations
// already applied, exposing both the superuser ("admin") DSN used for
// out-of-band setup/verification and the group_mapping_app ("app") DSN
// that production code and RLS tests must use.
type PostgresFixture struct {
	AdminDSN string
	AppDSN   string
	// DrainerDSN is group_mapping_audit_drainer's (0002_audit_outbox): the
	// platform-audit runner's NOBYPASSRLS role.
	DrainerDSN string
}

// StartPostgres launches a postgres:16-alpine container and applies every
// migration in migrations/. The returned teardown function must be called
// (typically via defer in TestMain) to terminate the container.
func StartPostgres(ctx context.Context) (*PostgresFixture, func(), error) {
	req := testcontainers.ContainerRequest{
		Image:        "postgres:16-alpine",
		ExposedPorts: []string{"5432/tcp"},
		Env: map[string]string{
			"POSTGRES_DB":       "group_mapping",
			"POSTGRES_USER":     "group_mapping",
			"POSTGRES_PASSWORD": "group_mapping",
		},
		WaitingFor: wait.ForListeningPort("5432/tcp").WithStartupTimeout(60 * time.Second),
	}

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("start postgres container: %w", err)
	}
	// Deliberately uses a fresh background context rather than the ctx
	// passed to StartPostgres: teardown typically runs from a deferred
	// TestMain call after that ctx's deadline (or the whole test run) has
	// already elapsed, and termination must still be attempted.
	teardown := func() { //nolint:contextcheck // see comment above
		if termErr := container.Terminate(context.Background()); termErr != nil {
			fmt.Fprintln(os.Stderr, "testutil: terminate postgres container:", termErr)
		}
	}

	host, err := container.Host(ctx)
	if err != nil {
		teardown()
		return nil, nil, fmt.Errorf("get postgres host: %w", err)
	}
	port, err := container.MappedPort(ctx, "5432")
	if err != nil {
		teardown()
		return nil, nil, fmt.Errorf("get postgres port: %w", err)
	}

	adminDSN := fmt.Sprintf("postgres://group_mapping:group_mapping@%s:%s/group_mapping?sslmode=disable", host, port.Port())
	if err := waitForPing(ctx, adminDSN); err != nil {
		teardown()
		return nil, nil, fmt.Errorf("wait for postgres readiness: %w", err)
	}

	if err := postgres.RunMigrations(ctx, adminDSN); err != nil {
		teardown()
		return nil, nil, fmt.Errorf("apply migrations: %w", err)
	}

	// The migration creates group_mapping_app NOLOGIN with no password; its
	// login is provisioned out of band — here, as the fixture's superuser.
	if err := execAdmin(ctx, adminDSN, `ALTER ROLE group_mapping_app LOGIN PASSWORD 'group_mapping_app_dev_password'`); err != nil {
		teardown()
		return nil, nil, fmt.Errorf("provision app role login: %w", err)
	}

	appDSN := fmt.Sprintf("postgres://group_mapping_app:group_mapping_app_dev_password@%s:%s/group_mapping?sslmode=disable", host, port.Port())

	// Likewise the audit drainer role (0002_audit_outbox).
	if err := execAdmin(ctx, adminDSN, `ALTER ROLE group_mapping_audit_drainer LOGIN PASSWORD 'group_mapping_audit_drainer_dev_password'`); err != nil {
		teardown()
		return nil, nil, fmt.Errorf("provision audit drainer role login: %w", err)
	}
	drainerDSN := fmt.Sprintf("postgres://group_mapping_audit_drainer:group_mapping_audit_drainer_dev_password@%s:%s/group_mapping?sslmode=disable", host, port.Port())

	return &PostgresFixture{AdminDSN: adminDSN, AppDSN: appDSN, DrainerDSN: drainerDSN}, teardown, nil
}

// NewPool opens a pgcommon pool against dsn with no GUCProvider. Used by
// TestMain for the BYPASSRLS admin role and by RLS tests for the app role
// (those tests bind app.tenant_id themselves via set_config).
func NewPool(ctx context.Context, dsn string) (*pgcommon.Pool, error) {
	return pgcommon.NewPool(ctx, pgcommon.Config{
		DSN:           dsn,
		PGBouncerMode: true,
	})
}

// Exec runs sql on pool inside pgcommon.RunInTx so test seed/verify SQL
// never opens a raw pgxpool.
func Exec(ctx context.Context, pool *pgcommon.Pool, sql string, args ...any) error {
	return pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

// QueryRowScan runs query on pool inside pgcommon.RunInTx and scans into dest.
func QueryRowScan(ctx context.Context, pool *pgcommon.Pool, dest []any, query string, args ...any) error {
	return pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		return tx.QueryRow(ctx, query, args...).Scan(dest...)
	})
}

func execAdmin(ctx context.Context, dsn, sql string) error {
	pool, err := NewPool(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	return Exec(ctx, pool, sql)
}

func waitForPing(ctx context.Context, dsn string) error {
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		pool, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: dsn})
		if err == nil {
			pool.Close()
			return nil
		}
		lastErr = err
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("postgres never became ready: %w", lastErr)
}
