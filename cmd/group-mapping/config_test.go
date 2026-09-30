package main

import (
	"strings"
	"testing"
	"time"
)

// setBaseEnv sets the minimum environment loadConfig needs to succeed.
func setBaseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CATALOG_SERVICE_BASE_URL", "http://catalog:8080")
	t.Setenv("SQS_QUEUE_URL", "http://sqs/000000000000/q")
	t.Setenv("ENVIRONMENT", "development")
}

func TestLoadConfig_Defaults(t *testing.T) {
	setBaseEnv(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ConsumerConcurrency != 4 || cfg.StatementTimeout != 5*time.Second || cfg.LockTimeout != 3*time.Second {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if !cfg.RunMigrations || cfg.MigrateOnly {
		t.Fatalf("expected RunMigrations=true, MigrateOnly=false by default, got %+v", cfg)
	}
}

func TestLoadConfig_RejectsInvalidValues(t *testing.T) {
	cases := map[string]map[string]string{
		"missing catalog URL":       {"CATALOG_SERVICE_BASE_URL": ""},
		"missing queue URL":         {"SQS_QUEUE_URL": ""},
		"non-numeric concurrency":   {"CONSUMER_CONCURRENCY": "four"},
		"zero concurrency":          {"CONSUMER_CONCURRENCY": "0"},
		"excessive concurrency":     {"CONSUMER_CONCURRENCY": "65"},
		"malformed statement limit": {"PG_STATEMENT_TIMEOUT": "5"},
		"negative lock timeout":     {"PG_LOCK_TIMEOUT": "-1s"},
		"zero lock timeout":         {"PG_LOCK_TIMEOUT": "0s"},
		"lock timeout >= statement": {"PG_LOCK_TIMEOUT": "5s", "PG_STATEMENT_TIMEOUT": "5s"},
		"unknown environment":       {"ENVIRONMENT": "prod"},
		"non-boolean MIGRATE_ONLY":  {"MIGRATE_ONLY": "yes"},
		"non-boolean VALKEY_TLS":    {"VALKEY_TLS": "enabled"},
		"non-boolean DOCS_ENABLED":  {"DOCS_ENABLED": "on"},
		"non-boolean RUN_MIGRATION": {"RUN_MIGRATIONS": "nope"},
		"internal port collides":    {"INTERNAL_HTTP_PORT": "8080"},
		"metrics port collides":     {"METRICS_PORT": "8081"},
		"pgbouncer mode disabled":   {"PG_BOUNCER_MODE": "false"},
		"pgbouncer mode garbage":    {"PG_BOUNCER_MODE": "maybe"},
		"bad stale override id":     {"STALE_PURGE_OVERRIDE_EVENT_IDS": "not-a-uuid"},
		"zero write concurrency":    {"WRITE_CONCURRENCY": "0"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			setBaseEnv(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := loadConfig(); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestLoadConfig_MigrateOnlyNeedsNoServiceSettings(t *testing.T) {
	t.Setenv("MIGRATE_ONLY", "true")
	t.Setenv("CATALOG_SERVICE_BASE_URL", "")
	t.Setenv("SQS_QUEUE_URL", "")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.MigrateOnly {
		t.Fatal("expected MigrateOnly=true")
	}
}

func TestLoadConfig_ProductionGuards(t *testing.T) {
	t.Run("docs enabled without token", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("ENVIRONMENT", "production")
		t.Setenv("DOCS_ENABLED", "true")
		t.Setenv("DOCS_AUTH_TOKEN", "")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "DOCS_AUTH_TOKEN") {
			t.Fatalf("expected a DOCS_AUTH_TOKEN error, got %v", err)
		}
	})
	t.Run("valkey without auth/tls", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("ENVIRONMENT", "production")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "Valkey auth and TLS") {
			t.Fatalf("expected a Valkey auth/TLS error, got %v", err)
		}
		t.Setenv("VALKEY_ALLOW_NO_AUTH", "true")
		if _, err := loadConfig(); err != nil {
			t.Fatalf("explicit opt-out must pass: %v", err)
		}
	})
	t.Run("docs enabled with token", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("ENVIRONMENT", "production")
		t.Setenv("DOCS_ENABLED", "true")
		t.Setenv("DOCS_AUTH_TOKEN", "s3cret")
		t.Setenv("VALKEY_PASSWORD", "v")
		t.Setenv("VALKEY_TLS", "true")
		if _, err := loadConfig(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
	t.Run("dev app-role password", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("ENVIRONMENT", "production")
		t.Setenv("DATABASE_URL", "postgres://group_mapping_app:"+devAppRolePassword+"@db:5432/group_mapping")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "dev-only") {
			t.Fatalf("expected a dev-password error, got %v", err)
		}
	})
	t.Run("dev app-role password via PG_PASSWORD", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("ENVIRONMENT", "production")
		t.Setenv("PG_PASSWORD", devAppRolePassword)
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "dev-only") {
			t.Fatalf("expected a dev-password error, got %v", err)
		}
	})
	t.Run("dev password allowed outside production", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("DATABASE_URL", "postgres://group_mapping_app:"+devAppRolePassword+"@db:5432/group_mapping")
		if _, err := loadConfig(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestLoadConfig_ParsesBooleansLeniently(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("VALKEY_TLS", "True")
	t.Setenv("RUN_MIGRATIONS", "0")
	t.Setenv("DOCS_ENABLED", "1")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.ValkeyTLS || cfg.RunMigrations || !cfg.DocsEnabled {
		t.Fatalf("booleans parsed wrong: %+v", cfg)
	}
	if cfg.InternalHTTPPort != "8081" {
		t.Fatalf("expected default INTERNAL_HTTP_PORT 8081, got %q", cfg.InternalHTTPPort)
	}
}

func TestLoadConfig_MigrateOneEnablesMigrateOnly(t *testing.T) {
	t.Setenv("MIGRATE_ONLY", "1")
	t.Setenv("CATALOG_SERVICE_BASE_URL", "")
	t.Setenv("SQS_QUEUE_URL", "")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.MigrateOnly {
		t.Fatal("expected MIGRATE_ONLY=1 to enable migrate-only mode")
	}
}
