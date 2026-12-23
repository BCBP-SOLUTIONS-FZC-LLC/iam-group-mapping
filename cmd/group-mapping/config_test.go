package main

import (
	"strings"
	"testing"
	"time"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
)

// setBaseEnv sets the minimum environment loadConfig needs to succeed.
func setBaseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CATALOG_SERVICE_BASE_URL", "http://catalog:8080")
	t.Setenv("SQS_QUEUE_URL", "http://sqs/000000000000/q")
	t.Setenv("ENVIRONMENT", "development")
	t.Setenv("MIGRATION_DATABASE_URL", "postgres://migrator:pw@db:5432/group_mapping?sslmode=disable")
	t.Setenv("AUDIT_DRAINER_DATABASE_URL", "postgres://group_mapping_audit_drainer:pw@db:5432/group_mapping?sslmode=disable")
	t.Setenv("AUDIT_LOG_BASE_URL", "http://iam-audit-log.iam.svc.cluster.local:8080")
}

func TestLoadConfig_Defaults(t *testing.T) {
	setBaseEnv(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ConsumerConcurrency != 4 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if !cfg.RunMigrations || cfg.MigrateOnly {
		t.Fatalf("expected RunMigrations=true, MigrateOnly=false by default, got %+v", cfg)
	}
	if cfg.SQSVisibilityTimeout != 60*time.Second || cfg.SQSHandlerTimeout != 30*time.Second || cfg.SQSDrainTimeout != 35*time.Second {
		t.Fatalf("unexpected SQS timeout defaults: visibility %s handler %s drain %s", cfg.SQSVisibilityTimeout, cfg.SQSHandlerTimeout, cfg.SQSDrainTimeout)
	}
}

// MIGRATION_DATABASE_URL may be omitted only when no migration runs here:
// the runner's session advisory lock must not go through PgBouncer.
func TestLoadConfig_MigrationDSNRequiredWhenMigrating(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("MIGRATION_DATABASE_URL", "")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "MIGRATION_DATABASE_URL") {
		t.Fatalf("RUN_MIGRATIONS defaults to true: want a MIGRATION_DATABASE_URL error, got %v", err)
	}
	t.Setenv("RUN_MIGRATIONS", "false")
	if _, err := loadConfig(); err != nil {
		t.Fatalf("no migration runs: MIGRATION_DATABASE_URL must be optional, got %v", err)
	}
}

func TestLoadConfig_SQSAndRegionSettings(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "ap-south-1")
	t.Setenv("SQS_VISIBILITY_TIMEOUT", "2m")
	t.Setenv("SQS_HANDLER_TIMEOUT", "45s")
	t.Setenv("SQS_DRAIN_TIMEOUT", "50s")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AWSRegion != "ap-south-1" || cfg.SQSVisibilityTimeout != 2*time.Minute || cfg.SQSHandlerTimeout != 45*time.Second || cfg.SQSDrainTimeout != 50*time.Second {
		t.Fatalf("got region %q visibility %s handler %s drain %s", cfg.AWSRegion, cfg.SQSVisibilityTimeout, cfg.SQSHandlerTimeout, cfg.SQSDrainTimeout)
	}
	t.Setenv("AWS_REGION", "eu-west-1")
	if cfg, _ = loadConfig(); cfg.AWSRegion != "eu-west-1" {
		t.Fatalf("AWS_REGION must win over AWS_DEFAULT_REGION, got %q", cfg.AWSRegion)
	}
}

func TestLoadConfig_QueueDepthInterval(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("SQS_QUEUE_DEPTH_INTERVAL", "")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SQSQueueDepthInterval != time.Minute {
		t.Fatalf("default queue-depth interval = %s, want 1m", cfg.SQSQueueDepthInterval)
	}
	t.Setenv("SQS_QUEUE_DEPTH_INTERVAL", "0s")
	if cfg, err = loadConfig(); err != nil || cfg.SQSQueueDepthInterval != 0 {
		t.Fatalf("0s must disable sampling: interval %s, err %v", cfg.SQSQueueDepthInterval, err)
	}
}

func TestLoadConfig_RejectsInvalidValues(t *testing.T) {
	cases := map[string]map[string]string{
		"missing catalog URL":          {"CATALOG_SERVICE_BASE_URL": ""},
		"missing queue URL":            {"SQS_QUEUE_URL": ""},
		"non-numeric concurrency":      {"CONSUMER_CONCURRENCY": "four"},
		"zero concurrency":             {"CONSUMER_CONCURRENCY": "0"},
		"excessive concurrency":        {"CONSUMER_CONCURRENCY": "65"},
		"unknown environment":          {"ENVIRONMENT": "prod"},
		"non-boolean MIGRATE_ONLY":     {"MIGRATE_ONLY": "yes"},
		"non-boolean VALKEY_TLS":       {"VALKEY_TLS": "enabled"},
		"non-boolean DOCS_ENABLED":     {"DOCS_ENABLED": "on"},
		"non-boolean RUN_MIGRATION":    {"RUN_MIGRATIONS": "nope"},
		"internal port collides":       {"INTERNAL_HTTP_PORT": "8080"},
		"metrics port collides":        {"METRICS_PORT": "8081"},
		"pgbouncer mode disabled":      {"PG_BOUNCER_MODE": "false"},
		"pgbouncer mode garbage":       {"PG_BOUNCER_MODE": "maybe"},
		"bad stale override id":        {"STALE_PURGE_OVERRIDE_EVENT_IDS": "not-a-uuid"},
		"zero write concurrency":       {"WRITE_CONCURRENCY": "0"},
		"malformed visibility":         {"SQS_VISIBILITY_TIMEOUT": "60"},
		"visibility below 1s":          {"SQS_VISIBILITY_TIMEOUT": "500ms"},
		"visibility above 12h":         {"SQS_VISIBILITY_TIMEOUT": "13h"},
		"zero handler timeout":         {"SQS_HANDLER_TIMEOUT": "0s"},
		"malformed drain timeout":      {"SQS_DRAIN_TIMEOUT": "soon"},
		"drain below handler":          {"SQS_DRAIN_TIMEOUT": "10s", "SQS_HANDLER_TIMEOUT": "30s"},
		"queue depth below 10s":        {"SQS_QUEUE_DEPTH_INTERVAL": "5s"},
		"malformed queue depth":        {"SQS_QUEUE_DEPTH_INTERVAL": "often"},
		"malformed catalog URL":        {"CATALOG_SERVICE_BASE_URL": "grpc://catalog:8080"},
		"malformed catalog SQS URL":    {"CATALOG_SQS_QUEUE_URL": "arn:aws:sqs:us-east-1:000000000000:catalog-q"},
		"malformed roles SQS URL":      {"CATALOG_ROLES_SQS_QUEUE_URL": "arn:aws:sqs:us-east-1:000000000000:roles-q"},
		"roles visibility below 1s":    {"CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT": "500ms"},
		"roles visibility above 12h":   {"CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT": "13h"},
		"malformed audit log URL":      {"AUDIT_LOG_BASE_URL": "grpc://audit:8080"},
		"audit log URL with a path":    {"AUDIT_LOG_BASE_URL": "http://audit:8080/api"},
		"audit timeout out of range":   {"AUDIT_LOG_TIMEOUT": "30s"},
		"malformed audit timeout":      {"AUDIT_LOG_TIMEOUT": "soon"},
		"foreign audit source service": {"AUDIT_SOURCE_SERVICE": "iam-org-membership"},
		"bad audit caller domain":      {"AUDIT_CALLER_DOMAIN": "billing"},
		"malformed catalog visibility": {"CATALOG_SQS_VISIBILITY_TIMEOUT": "60"},
		"catalog visibility below 1s":  {"CATALOG_SQS_VISIBILITY_TIMEOUT": "500ms"},
		"catalog visibility above 12h": {"CATALOG_SQS_VISIBILITY_TIMEOUT": "13h"},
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
	t.Setenv("MIGRATION_DATABASE_URL", "postgres://migrator:pw@db:5432/group_mapping?sslmode=disable")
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

func TestLoadConfig_AuditDefaults(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("AUDIT_LOG_BASE_URL", "") // development: empty disables delivery
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Audit.SourceService != "iam-group-mapping" || cfg.Audit.Timeout != 5*time.Second || cfg.Audit.CallerDomain != "iam" {
		t.Fatalf("unexpected audit defaults: source %q timeout %s domain %q", cfg.Audit.SourceService, cfg.Audit.Timeout, cfg.Audit.CallerDomain)
	}
	if cfg.Audit.DeliveryEnabled() {
		t.Fatal("an empty AUDIT_LOG_BASE_URL must disable delivery")
	}
	if cfg.AuditDrainerDatabaseURL == "" {
		t.Fatal("expected AUDIT_DRAINER_DATABASE_URL to be read")
	}
}

func TestLoadConfig_ProductionGuards(t *testing.T) {
	t.Run("dev audit drainer password", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("ENVIRONMENT", "production")
		t.Setenv("VALKEY_ALLOW_NO_AUTH", "true")
		t.Setenv("AUDIT_DRAINER_DATABASE_URL", "postgres://group_mapping_audit_drainer:group_mapping_audit_drainer_dev_password@db:5432/group_mapping")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "dev-only group_mapping_audit_drainer") {
			t.Fatalf("expected a dev drainer password error, got %v", err)
		}
	})
	t.Run("audit drainer DSN required", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("ENVIRONMENT", "production")
		t.Setenv("VALKEY_ALLOW_NO_AUTH", "true")
		t.Setenv("AUDIT_DRAINER_DATABASE_URL", "")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "AUDIT_DRAINER_DATABASE_URL") {
			t.Fatalf("expected an AUDIT_DRAINER_DATABASE_URL error, got %v", err)
		}
	})
	t.Run("audit log URL required", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("ENVIRONMENT", "production")
		t.Setenv("VALKEY_ALLOW_NO_AUTH", "true")
		t.Setenv("AUDIT_LOG_BASE_URL", "")
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "AUDIT_LOG_BASE_URL") {
			t.Fatalf("expected an AUDIT_LOG_BASE_URL error, got %v", err)
		}
	})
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
	t.Setenv("MIGRATION_DATABASE_URL", "postgres://migrator:pw@db:5432/group_mapping?sslmode=disable")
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

// Timeouts are parsed by pgcommon.ConfigFromEnv and applied by pgcommon's
// RunInTx; finalizePgConfig only adds the service's defaults and rules.
func TestFinalizePgConfig(t *testing.T) {
	load := func(t *testing.T, env map[string]string) (pgcommon.Config, error) {
		t.Helper()
		t.Setenv("DATABASE_URL", "postgres://app:pw@db:5432/group_mapping?sslmode=disable")
		t.Setenv("PG_STATEMENT_TIMEOUT", "")
		t.Setenv("PG_LOCK_TIMEOUT", "")
		for k, v := range env {
			t.Setenv(k, v)
		}
		cfg, warnings := pgcommon.ConfigFromEnv()
		err := finalizePgConfig(&cfg, warnings)
		return cfg, err
	}

	t.Run("defaults", func(t *testing.T) {
		cfg, err := load(t, nil)
		if err != nil || cfg.StatementTimeout != 5*time.Second || cfg.LockTimeout != 3*time.Second || !cfg.PGBouncerMode {
			t.Fatalf("cfg=%+v err=%v", cfg, err)
		}
	})
	t.Run("explicit", func(t *testing.T) {
		cfg, err := load(t, map[string]string{"PG_STATEMENT_TIMEOUT": "10s", "PG_LOCK_TIMEOUT": "2s"})
		if err != nil || cfg.StatementTimeout != 10*time.Second || cfg.LockTimeout != 2*time.Second {
			t.Fatalf("cfg=%+v err=%v", cfg, err)
		}
	})
	// ConfigFromEnv derives MinConns from PG_BOUNCER_MODE before it is forced
	// on, so unset it must come back 0 (NewPool's PgBouncer-mode default),
	// not the direct-mode 2; an explicit PG_MIN_CONNS is kept.
	t.Run("min conns default is the PgBouncer one", func(t *testing.T) {
		t.Setenv("PG_MIN_CONNS", "")
		t.Setenv("PG_BOUNCER_MODE", "")
		cfg, err := load(t, nil)
		if err != nil || cfg.MinConns != 0 {
			t.Fatalf("MinConns=%d err=%v, want 0", cfg.MinConns, err)
		}
	})
	t.Run("explicit min conns kept", func(t *testing.T) {
		cfg, err := load(t, map[string]string{"PG_MIN_CONNS": "3"})
		if err != nil || cfg.MinConns != 3 {
			t.Fatalf("MinConns=%d err=%v, want 3", cfg.MinConns, err)
		}
	})
	for name, env := range map[string]map[string]string{
		"malformed statement timeout": {"PG_STATEMENT_TIMEOUT": "5"},
		"negative lock timeout":       {"PG_LOCK_TIMEOUT": "-1s"},
		"zero lock timeout":           {"PG_LOCK_TIMEOUT": "0s"},
		"lock timeout >= statement":   {"PG_LOCK_TIMEOUT": "5s", "PG_STATEMENT_TIMEOUT": "5s"},
		"malformed min conns":         {"PG_MIN_CONNS": "abc"},
		"malformed max conns":         {"PG_MAX_CONNS": "-3"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := load(t, env); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestAuditStopTimeoutFor(t *testing.T) {
	for _, tc := range []struct{ in, want time.Duration }{
		{0, 10 * time.Second},
		{5 * time.Second, 10 * time.Second},
		{8 * time.Second, 13 * time.Second},
		{25 * time.Second, 30 * time.Second},
		{60 * time.Second, 30 * time.Second},
	} {
		if got := auditStopTimeoutFor(tc.in); got != tc.want {
			t.Errorf("auditStopTimeoutFor(%s) = %s, want %s", tc.in, got, tc.want)
		}
	}
}
