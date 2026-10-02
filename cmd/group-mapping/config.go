package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
)

// devAppRolePassword is the dev-only group_mapping_app password the local
// stacks provision (deploy/local/postgres-init, the testcontainers
// fixture); migration 0001 creates the role NOLOGIN without one. A
// production DATABASE_URL carrying it means someone copied the dev
// credential, so startup refuses rather than running on a password that is
// checked into this repository.
const devAppRolePassword = "group_mapping_app_dev_password"

// maxConsumerConcurrency bounds CONSUMER_CONCURRENCY: each worker holds a
// pool connection while its cascade runs (the three per-table deletes run
// one after another), so an unbounded value can starve the HTTP path —
// where each GM-I1 call holds three at once — of connections.
const maxConsumerConcurrency = 64

// config holds every environment-variable-driven setting for this process,
// except PostgreSQL connection settings — those are read directly from
// DATABASE_URL/PG_* by pgcommon.ConfigFromEnv() in main.go (see
// internal/adapter/outbound/postgres/dsn.go), matching iam-user-profile's
// and iam-org-membership's own wiring, so there is exactly one DSN/pool
// config implementation instead of a second one hand-rolled here. All
// fields below have sensible local-dev defaults except
// CATALOG_SERVICE_BASE_URL, which has no safe default and is required.
type config struct {
	HTTPPort string
	// InternalHTTPPort serves only the internal GM-I1 group-resolution
	// endpoint, on its own listener, so a network rule can grant internal
	// callers that port without also granting them the header-trusting
	// tenant-admin API on HTTPPort (and vice versa for the gateway).
	InternalHTTPPort string
	MetricsPort      string

	ValkeyAddr     string
	ValkeyUsername string
	ValkeyPassword string
	ValkeyTLS      bool

	CatalogServiceBaseURL string

	SQSQueueURL    string
	AWSRegion      string
	AWSEndpointURL string

	Environment string

	DocsEnabled   bool
	DocsAuthToken string

	ProcessedEventsCleanupInterval time.Duration

	ConsumerConcurrency int

	// WriteConcurrency (WRITE_CONCURRENCY, default 4) bounds concurrent
	// tenant-admin writes per process so they can never occupy the whole
	// Postgres pool GM-I1 needs; see service.SetWriteConcurrency.
	WriteConcurrency int

	// ValkeyAllowNoAuth (VALKEY_ALLOW_NO_AUTH) opts out of the production
	// requirement for Valkey auth + TLS. Anything that can write to Valkey
	// can poison gm:departments (GM-4's validation) and gm:mappings (admin
	// reads), so an unauthenticated plaintext cache is refused by default.
	ValkeyAllowNoAuth bool

	// StalePurgeOverrideEventIDs (STALE_PURGE_OVERRIDE_EVENT_IDS,
	// comma-separated UUIDs) are TenantMembershipsPurged events an operator
	// has confirmed may be applied despite being older than the consumer's
	// 8-day dedup window. Empty in normal operation.
	StalePurgeOverrideEventIDs []uuid.UUID

	// MigrateOnly (MIGRATE_ONLY=true) applies the embedded migrations and
	// exits — the Helm pre-install/pre-upgrade migration Job's mode, so the
	// DDL-privileged MIGRATION_DATABASE_URL never has to live in the
	// long-running app pods. RunMigrations (RUN_MIGRATIONS, default true)
	// controls whether the server itself migrates at startup; the chart
	// sets it to false when the Job is enabled.
	MigrateOnly   bool
	RunMigrations bool
}

// validEnvironments is the closed set ENVIRONMENT may take. Anything else
// fails startup: a typo like "prod" would otherwise silently switch off every
// production-only guard below (docs auth, the dev-password check).
var validEnvironments = map[string]struct{}{
	"dev": {}, "development": {}, "local": {}, "test": {}, "staging": {}, "production": {},
}

func loadConfig() (config, error) {
	cfg := config{
		HTTPPort:                       getEnv("HTTP_PORT", "8080"),
		InternalHTTPPort:               getEnv("INTERNAL_HTTP_PORT", "8081"),
		MetricsPort:                    getEnv("METRICS_PORT", "9090"),
		ValkeyAddr:                     getEnv("VALKEY_ADDR", "localhost:6379"),
		ValkeyUsername:                 os.Getenv("VALKEY_USERNAME"),
		ValkeyPassword:                 os.Getenv("VALKEY_PASSWORD"),
		CatalogServiceBaseURL:          os.Getenv("CATALOG_SERVICE_BASE_URL"),
		SQSQueueURL:                    os.Getenv("SQS_QUEUE_URL"),
		AWSRegion:                      getEnv("AWS_REGION", "us-east-1"),
		AWSEndpointURL:                 os.Getenv("AWS_ENDPOINT_URL"),
		Environment:                    getEnv("ENVIRONMENT", "production"),
		DocsAuthToken:                  os.Getenv("DOCS_AUTH_TOKEN"),
		ProcessedEventsCleanupInterval: time.Hour,
	}

	var errs []error
	var err error
	if _, ok := validEnvironments[cfg.Environment]; !ok {
		errs = append(errs, fmt.Errorf("ENVIRONMENT must be one of dev, development, local, test, staging, production, got %q", cfg.Environment))
	}
	if cfg.ValkeyTLS, err = getEnvBool("VALKEY_TLS", false); err != nil {
		errs = append(errs, err)
	}
	if cfg.DocsEnabled, err = getEnvBool("DOCS_ENABLED", false); err != nil {
		errs = append(errs, err)
	}
	if cfg.MigrateOnly, err = getEnvBool("MIGRATE_ONLY", false); err != nil {
		errs = append(errs, err)
	}
	if cfg.RunMigrations, err = getEnvBool("RUN_MIGRATIONS", true); err != nil {
		errs = append(errs, err)
	}
	// pgcommon reads PG_BOUNCER_MODE itself; main forces it on. An explicit
	// false is refused rather than silently overridden — see main.go.
	if bouncer, bErr := getEnvBool("PG_BOUNCER_MODE", true); bErr != nil {
		errs = append(errs, bErr)
	} else if !bouncer {
		errs = append(errs, errors.New("PG_BOUNCER_MODE=false is not supported: tenant GUCs must be bound transaction-locally for row-level security to fail closed"))
	}
	if cfg.HTTPPort == cfg.InternalHTTPPort || cfg.InternalHTTPPort == cfg.MetricsPort || cfg.HTTPPort == cfg.MetricsPort {
		errs = append(errs, fmt.Errorf("HTTP_PORT (%s), INTERNAL_HTTP_PORT (%s) and METRICS_PORT (%s) must all differ", cfg.HTTPPort, cfg.InternalHTTPPort, cfg.MetricsPort))
	}
	if cfg.WriteConcurrency, err = getEnvInt("WRITE_CONCURRENCY", 4); err != nil {
		errs = append(errs, err)
	} else if cfg.WriteConcurrency < 1 || cfg.WriteConcurrency > maxConsumerConcurrency {
		errs = append(errs, fmt.Errorf("WRITE_CONCURRENCY must be between 1 and %d, got %d", maxConsumerConcurrency, cfg.WriteConcurrency))
	}
	if cfg.ValkeyAllowNoAuth, err = getEnvBool("VALKEY_ALLOW_NO_AUTH", false); err != nil {
		errs = append(errs, err)
	}
	if cfg.StalePurgeOverrideEventIDs, err = getEnvUUIDs("STALE_PURGE_OVERRIDE_EVENT_IDS"); err != nil {
		errs = append(errs, err)
	}
	if cfg.ConsumerConcurrency, err = getEnvInt("CONSUMER_CONCURRENCY", 4); err != nil {
		errs = append(errs, err)
	} else if cfg.ConsumerConcurrency < 1 || cfg.ConsumerConcurrency > maxConsumerConcurrency {
		errs = append(errs, fmt.Errorf("CONSUMER_CONCURRENCY must be between 1 and %d, got %d", maxConsumerConcurrency, cfg.ConsumerConcurrency))
	}

	// The migrate-only Job needs nothing but the migration DSN.
	if !cfg.MigrateOnly {
		if cfg.CatalogServiceBaseURL == "" {
			errs = append(errs, errors.New("CATALOG_SERVICE_BASE_URL is required"))
		}
		if cfg.SQSQueueURL == "" {
			errs = append(errs, errors.New("SQS_QUEUE_URL is required"))
		}
	}

	if cfg.Environment == "production" {
		if cfg.DocsEnabled && cfg.DocsAuthToken == "" {
			errs = append(errs, errors.New("DOCS_ENABLED=true in production requires DOCS_AUTH_TOKEN"))
		}
		if !cfg.MigrateOnly && !cfg.ValkeyAllowNoAuth && (cfg.ValkeyPassword == "" || !cfg.ValkeyTLS) {
			errs = append(errs, errors.New("production requires Valkey auth and TLS (VALKEY_PASSWORD and VALKEY_TLS=true): an unauthenticated cache lets anything that reaches it poison GM-4 department validation and admin reads — set VALKEY_ALLOW_NO_AUTH=true only for a cache no other workload can reach"))
		}
		if strings.Contains(os.Getenv("DATABASE_URL"), devAppRolePassword) || os.Getenv("PG_PASSWORD") == devAppRolePassword {
			errs = append(errs, errors.New("DATABASE_URL/PG_PASSWORD uses the dev-only group_mapping_app password in production; provision the role's password out of band"))
		}
	}

	if len(errs) > 0 {
		return config{}, errors.Join(errs...)
	}
	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// getEnvBool parses key with strconv.ParseBool. An unrecognized value is an
// error: treating anything but the exact string "true" as false turned
// MIGRATE_ONLY=1 into a full server start inside the migration Job and
// VALKEY_TLS=True into a plaintext connection.
func getEnvBool(key string, fallback bool) (bool, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean (true/false), got %q", key, raw)
	}
	return v, nil
}

// getEnvUUIDs parses key as a comma-separated list of UUIDs; blank entries
// are ignored, a malformed one is an error.
func getEnvUUIDs(key string) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	for _, raw := range strings.Split(os.Getenv(key), ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s must be a comma-separated list of UUIDs, got %q", key, raw)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func getEnvInt(key string, fallback int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer, got %q", key, raw)
	}
	return v, nil
}

// Service defaults for the per-transaction timeouts pgcommon applies
// (pgcommon.Config.StatementTimeout / LockTimeout), used when
// PG_STATEMENT_TIMEOUT / PG_LOCK_TIMEOUT are unset.
const (
	defaultStatementTimeout = 5 * time.Second
	defaultLockTimeout      = 3 * time.Second
)

// finalizePgConfig applies this service's rules on top of pgcommon's own
// env parsing (pgcommon.ConfigFromEnv): every database setting is read and
// applied by pgcommon; this only
//   - fails startup on a malformed PG_STATEMENT_TIMEOUT / PG_LOCK_TIMEOUT
//     (pgcommon warns and falls back to 0 — a typo'd timeout must stop
//     startup, not silently disable the timeout),
//   - defaults them to 5s / 3s when unset, and
//   - requires lock_timeout < statement_timeout: a lock wait must give up
//     (55P03 → 409 mapping_conflict) before the statement does (57014 →
//     503 request_timeout), or every contended PUT surfaces as a timeout.
//
// PG_BOUNCER_MODE=false is already refused by loadConfig; pgCfg.PGBouncerMode
// is forced on here.
func finalizePgConfig(pgCfg *pgcommon.Config, warnings []pgcommon.ConfigWarning) error {
	var errs []error
	for _, w := range warnings {
		if w.Key == "PG_STATEMENT_TIMEOUT" || w.Key == "PG_LOCK_TIMEOUT" {
			errs = append(errs, fmt.Errorf("%s must be a non-negative Go duration (e.g. 5s): %s", w.Key, w.Reason))
		}
	}
	if os.Getenv("PG_STATEMENT_TIMEOUT") == "" {
		pgCfg.StatementTimeout = defaultStatementTimeout
	}
	if os.Getenv("PG_LOCK_TIMEOUT") == "" {
		pgCfg.LockTimeout = defaultLockTimeout
	}
	if len(errs) == 0 && pgCfg.StatementTimeout > 0 && (pgCfg.LockTimeout <= 0 || pgCfg.LockTimeout >= pgCfg.StatementTimeout) {
		errs = append(errs, fmt.Errorf("PG_LOCK_TIMEOUT (%s) must be non-zero and less than PG_STATEMENT_TIMEOUT (%s)", pgCfg.LockTimeout, pgCfg.StatementTimeout))
	}
	pgCfg.PGBouncerMode = true
	return errors.Join(errs...)
}
