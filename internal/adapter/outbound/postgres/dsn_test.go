package postgres_test

import (
	"os"
	"strings"
	"testing"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
)

func TestDSNFromEnv_UsesDATABASE_URL(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://app:pw@db:5432/group_mapping?sslmode=disable")
	t.Setenv("PG_STATEMENT_TIMEOUT", "5s")

	if got, want := postgres.DSNFromEnv(), "postgres://app:pw@db:5432/group_mapping?sslmode=disable"; got != want {
		t.Fatalf("DSNFromEnv() = %q, want %q (DATABASE_URL must short-circuit statement_timeout)", got, want)
	}
}

func TestDSNFromEnv_AppendsStatementTimeoutWhenSet(t *testing.T) {
	_ = os.Unsetenv("DATABASE_URL")
	t.Setenv("PG_USER", "group_mapping_app")
	t.Setenv("PG_DBNAME", "group_mapping")
	t.Setenv("PG_STATEMENT_TIMEOUT", "5s")

	dsn := postgres.DSNFromEnv()
	if !strings.Contains(dsn, "statement_timeout%3D5000") {
		t.Fatalf("DSNFromEnv() = %q, want statement_timeout=5000 encoded in options", dsn)
	}
}

func TestDSNFromEnv_InvalidStatementTimeoutIgnored(t *testing.T) {
	_ = os.Unsetenv("DATABASE_URL")
	t.Setenv("PG_USER", "group_mapping_app")
	t.Setenv("PG_DBNAME", "group_mapping")
	t.Setenv("PG_STATEMENT_TIMEOUT", "not-a-duration")

	dsn := postgres.DSNFromEnv()
	if strings.Contains(dsn, "statement_timeout") {
		t.Fatalf("DSNFromEnv() = %q, invalid duration must not append statement_timeout", dsn)
	}
}

func TestDSNFromEnv_ZeroStatementTimeoutIgnored(t *testing.T) {
	_ = os.Unsetenv("DATABASE_URL")
	t.Setenv("PG_USER", "group_mapping_app")
	t.Setenv("PG_DBNAME", "group_mapping")
	t.Setenv("PG_STATEMENT_TIMEOUT", "0s")

	dsn := postgres.DSNFromEnv()
	if strings.Contains(dsn, "statement_timeout") {
		t.Fatalf("DSNFromEnv() = %q, zero timeout must not append statement_timeout", dsn)
	}
}

func TestApplyStatementTimeout_EmptyDSN(t *testing.T) {
	t.Setenv("PG_STATEMENT_TIMEOUT", "5s")
	if got := postgres.ApplyStatementTimeout(""); got != "" {
		t.Fatalf("ApplyStatementTimeout(\"\") = %q, want empty", got)
	}
}

func TestApplyStatementTimeout_Idempotent(t *testing.T) {
	t.Setenv("PG_STATEMENT_TIMEOUT", "5s")
	once := postgres.ApplyStatementTimeout("postgres://u@h/db?sslmode=disable")
	if got := postgres.ApplyStatementTimeout(once); got != once {
		t.Fatalf("ApplyStatementTimeout is not idempotent: first %q, second %q", once, got)
	}
}

// TestApplyStatementTimeout_BareDSNWithNoQueryString guards against a DSN
// that carries no "?" at all — e.g. a MIGRATION_DATABASE_URL set as a bare
// "postgres://user:pass@host:5432/db" rather than one that already ends in
// "?sslmode=...". Appending "&options=..." unconditionally would produce an
// invalid ".../db&options=..." DSN with no preceding "?" (pgconn's DSN
// parser rejects it, though net/url's own lenient parser does not — it
// happily treats "&options=..." as part of the path); the separator must
// be "?" here instead.
func TestApplyStatementTimeout_BareDSNWithNoQueryString(t *testing.T) {
	t.Setenv("PG_STATEMENT_TIMEOUT", "5s")

	const bare = "postgres://migrator:pw@host:5432/group_mapping"
	want := bare + "?options=-c%20statement_timeout%3D5000"

	if got := postgres.ApplyStatementTimeout(bare); got != want {
		t.Fatalf("ApplyStatementTimeout(%q) = %q, want %q (must use \"?\" as the separator, not \"&\", when the DSN has no existing query string)", bare, got, want)
	}
}

func TestMigrationDSNFromEnv_UsesMIGRATION_DATABASE_URL_WhenSet(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://app:pw@db:5432/group_mapping?sslmode=disable")
	t.Setenv("MIGRATION_DATABASE_URL", "postgres://migrator:pw@db:5432/group_mapping?sslmode=disable")
	_ = os.Unsetenv("PG_STATEMENT_TIMEOUT")

	if got, want := postgres.MigrationDSNFromEnv(), "postgres://migrator:pw@db:5432/group_mapping?sslmode=disable"; got != want {
		t.Fatalf("MigrationDSNFromEnv() = %q, want %q", got, want)
	}
}

func TestMigrationDSNFromEnv_NeverAppliesStatementTimeout(t *testing.T) {
	t.Setenv("PG_STATEMENT_TIMEOUT", "5s")

	t.Setenv("MIGRATION_DATABASE_URL", "postgres://migrator:pw@db:5432/group_mapping?sslmode=disable")
	if got := postgres.MigrationDSNFromEnv(); strings.Contains(got, "statement_timeout") {
		t.Fatalf("MigrationDSNFromEnv() = %q, must not carry the request-path statement_timeout", got)
	}

	t.Setenv("MIGRATION_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("PG_HOST", "db")
	t.Setenv("PG_USER", "migrator")
	t.Setenv("PG_PASSWORD", "pw")
	t.Setenv("PG_DBNAME", "group_mapping")
	if got := postgres.MigrationDSNFromEnv(); strings.Contains(got, "statement_timeout") {
		t.Fatalf("MigrationDSNFromEnv() fallback = %q, must not carry the request-path statement_timeout", got)
	}
}

func TestMigrationDSNFromEnv_FallsBackToDSNFromEnv_WhenUnset(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://app:pw@db:5432/group_mapping?sslmode=disable")
	t.Setenv("MIGRATION_DATABASE_URL", "")
	_ = os.Unsetenv("PG_STATEMENT_TIMEOUT")

	if got, want := postgres.MigrationDSNFromEnv(), postgres.DSNFromEnv(); got != want {
		t.Fatalf("MigrationDSNFromEnv() = %q, want fallback %q", got, want)
	}
}
