package postgres

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

// stripMigrateParams drops only golang-migrate's own x-* options, which a
// pgcommon pool would otherwise send to the server as run-time parameters.
func TestStripMigrateParams(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"keyword/value DSN unchanged": {"host=db user=app dbname=gm", "host=db user=app dbname=gm"},
		"unparseable URL unchanged":   {"postgres://app@db/%zz", "postgres://app@db/%zz"},
		"no x- params unchanged":      {"postgres://app:pw@db:5432/gm?sslmode=require&b=1&a=2", "postgres://app:pw@db:5432/gm?sslmode=require&b=1&a=2"},
		"x- params removed":           {"postgres://app:pw@db:5432/gm?x-migrations-table=m&sslmode=require&x-multi-statement=true", "postgres://app:pw@db:5432/gm?sslmode=require"},
		"only x- params":              {"postgres://app@db/gm?x-migrations-table=m", "postgres://app@db/gm"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := stripMigrateParams(tc.in); got != tc.want {
				t.Fatalf("stripMigrateParams(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	// The remaining query must still parse to the same non-x- values.
	got, err := url.Parse(stripMigrateParams("postgres://db/gm?x-a=1&application_name=gm&sslmode=disable"))
	if err != nil {
		t.Fatal(err)
	}
	if q := got.Query(); q.Get("application_name") != "gm" || q.Get("sslmode") != "disable" || q.Has("x-a") {
		t.Fatalf("unexpected query after strip: %v", q)
	}
}

// An unreachable database fails RunMigrations in the preflight connect,
// before the migration runner (and its dirty-version bookkeeping) starts.
func TestRunMigrations_PreflightConnectFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := RunMigrations(ctx, "postgres://app:pw@127.0.0.1:1/gm?sslmode=disable&connect_timeout=2&x-migrations-table=m")
	if err == nil || !strings.Contains(err.Error(), "postgres: migration preflight connect") {
		t.Fatalf("expected a preflight connect error, got %v", err)
	}
}
