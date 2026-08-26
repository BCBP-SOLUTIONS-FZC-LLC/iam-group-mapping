package postgres_test

import (
	"testing"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
)

func TestDSNFromEnv_UsesDATABASE_URL(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://app:pw@db:5432/group_mapping?sslmode=disable")

	if got, want := postgres.DSNFromEnv(), "postgres://app:pw@db:5432/group_mapping?sslmode=disable"; got != want {
		t.Fatalf("DSNFromEnv() = %q, want %q", got, want)
	}
}

func TestMigrationDSNFromEnv_UsesMIGRATION_DATABASE_URL_WhenSet(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://app:pw@db:5432/group_mapping?sslmode=disable")
	t.Setenv("MIGRATION_DATABASE_URL", "postgres://migrator:pw@db:5432/group_mapping?sslmode=disable")

	if got, want := postgres.MigrationDSNFromEnv(), "postgres://migrator:pw@db:5432/group_mapping?sslmode=disable"; got != want {
		t.Fatalf("MigrationDSNFromEnv() = %q, want %q", got, want)
	}
}

func TestMigrationDSNFromEnv_FallsBackToDSNFromEnv_WhenUnset(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://app:pw@db:5432/group_mapping?sslmode=disable")
	t.Setenv("MIGRATION_DATABASE_URL", "")

	if got, want := postgres.MigrationDSNFromEnv(), postgres.DSNFromEnv(); got != want {
		t.Fatalf("MigrationDSNFromEnv() = %q, want fallback %q", got, want)
	}
}
