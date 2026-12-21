package main

import (
	"errors"
	"fmt"
	auditconfig "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/config"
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

// devAuditDrainerPassword is the dev-only group_mapping_audit_drainer
// password (deploy/local/postgres-init/02-audit-drainer-role.sql), refused
// in production like devAppRolePassword.
const devAuditDrainerPassword = "group_mapping_audit_drainer_dev_password"

// SQS consumer timeout defaults. Visibility matches the queue's own
// VisibilityTimeout (60s, deploy/iam/policy.tf.example); SQS caps it at 12h.
// The handler bound is well above a cascade's worst case (three DELETEs at
// the 5s statement timeout) and below the visibility timeout. The drain is
// the shutdown budget terminationGracePeriodSeconds is sized for.
const (
	defaultSQSVisibilityTimeout  = 60 * time.Second
	maxSQSVisibilityTimeout      = 12 * time.Hour
	defaultSQSHandlerTimeout     = 30 * time.Second
	defaultSQSDrainTimeout       = 35 * time.Second
	defaultSQSQueueDepthInterval = 60 * time.Second
	minSQSQueueDepthInterval     = 10 * time.Second
)

// maxConsumerConcurrency bounds CONSUMER_CONCURRENCY: each worker holds a
// pool connection while its cascade runs (the three per-table deletes run
// one after another), so an unbounded value can starve the HTTP path —
// where each GM-I1 call holds three at once — of connections.
const maxConsumerConcurrency = 64

// config holds every environment-variable-driven setting for this process,
// except PostgreSQL connection settings — those are read directly from
// DATABASE_URL/PG_* by pgcommon.ConfigFromEnv() in main.go (and adjusted
// by finalizePgConfig below), matching iam-user-profile's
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

	// CatalogSQSQueueURL (CATALOG_SQS_QUEUE_URL) is the SQS URL for
	// catalog-groupmap-q, the queue that receives DepartmentCatalogChanged
	// events from iam-catalog-admin. When empty the catalog consumer is not
	// started and gm:departments is invalidated only by its 600s TTL (same as
	// before the GM-OMA-12 fix). Optional: the queue may not be provisioned
	// yet in all environments.
	CatalogSQSQueueURL string

	// CatalogSQSVisibilityTimeout (CATALOG_SQS_VISIBILITY_TIMEOUT) is the
	// VisibilityTimeout of catalog-groupmap-q. Platform-events uses it to
	// extend a message's visibility while the catalog handler is running so
	// the message is not redelivered to another pod. When unset (zero),
	// defaults to SQSVisibilityTimeout (the offboarding queue's value, 60s)
	// — both queues share the same default, but operators can tune them
	// independently if the queues are configured differently.
	CatalogSQSVisibilityTimeout time.Duration

	// CatalogRolesSQSQueueURL (CATALOG_ROLES_SQS_QUEUE_URL) is the SQS URL
	// for catalog-groupmap-roles-q, the queue that receives RoleCatalogChanged
	// events from iam-catalog-admin (ADR-0009 Option C — dynamic tenant roles).
	// When empty the roles consumer is not started and gm:roles is invalidated
	// only by its 600s TTL. Optional: the queue may not be provisioned in all
	// environments.
	CatalogRolesSQSQueueURL string

	// CatalogRolesSQSVisibilityTimeout (CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT)
	// is the VisibilityTimeout of catalog-groupmap-roles-q. Defaults to
	// SQSVisibilityTimeout (60s) when unset. Same rationale as
	// CatalogSQSVisibilityTimeout.
	CatalogRolesSQSVisibilityTimeout time.Duration

	// Audit is platform-audit's configuration, read from the AUDIT_*
	// variables by the library (platform-audit LLD §12): AUDIT_LOG_BASE_URL
	// (empty disables delivery — entries queue in pending_audit_entries and
	// the backlog gauges report them), AUDIT_LOG_TIMEOUT (default 5s),
	// AUDIT_SOURCE_SERVICE (default and only accepted value
	// iam-group-mapping), and the runner's tuning knobs.
	Audit auditconfig.Config
	// AuditDrainerDatabaseURL (AUDIT_DRAINER_DATABASE_URL) is the DSN of
	// group_mapping_audit_drainer, the NOBYPASSRLS role the outbox runner
	// drains pending_audit_entries as (0002_audit_outbox). Required in
	// production; elsewhere, when unset, the runner is not started and
	// entries queue.
	AuditDrainerDatabaseURL string

	Environment string

	DocsEnabled   bool
	DocsAuthToken string

	ProcessedEventsCleanupInterval time.Duration

	ConsumerConcurrency int

	// SQS consumer timeouts (platform-events' env names). Visibility is the
	// queue's own VisibilityTimeout, extended while a message is processed;
	// handler bounds one message; drain is how long Stop waits on shutdown.
	SQSVisibilityTimeout time.Duration
	SQSHandlerTimeout    time.Duration
	SQSDrainTimeout      time.Duration
	// SQSQueueDepthInterval is how often platform-events samples the queue
	// and DLQ backlog (platform_queue_depth / platform_dlq_depth); 0 disables.
	SQSQueueDepthInterval time.Duration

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
		AWSRegion:                      getEnv("AWS_REGION", getEnv("AWS_DEFAULT_REGION", "us-east-1")),
		AWSEndpointURL:                 os.Getenv("AWS_ENDPOINT_URL"),
		CatalogSQSQueueURL:             os.Getenv("CATALOG_SQS_QUEUE_URL"),
		CatalogRolesSQSQueueURL:        os.Getenv("CATALOG_ROLES_SQS_QUEUE_URL"),
		AuditDrainerDatabaseURL:        os.Getenv("AUDIT_DRAINER_DATABASE_URL"),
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

	if cfg.SQSVisibilityTimeout, err = getEnvDuration("SQS_VISIBILITY_TIMEOUT", defaultSQSVisibilityTimeout); err != nil {
		errs = append(errs, err)
	} else if cfg.SQSVisibilityTimeout < time.Second || cfg.SQSVisibilityTimeout > maxSQSVisibilityTimeout {
		errs = append(errs, fmt.Errorf("SQS_VISIBILITY_TIMEOUT must be between 1s and %s, got %s", maxSQSVisibilityTimeout, cfg.SQSVisibilityTimeout))
	}
	// CATALOG_SQS_VISIBILITY_TIMEOUT defaults to SQS_VISIBILITY_TIMEOUT when
	// unset — both queues share 60s by default, but can be tuned independently.
	// Fall back to defaultSQSVisibilityTimeout (not cfg.SQSVisibilityTimeout)
	// when the offboarding-queue timeout itself failed validation, so a single
	// SQS_VISIBILITY_TIMEOUT=bad typo does not produce a second spurious error
	// for an env var the operator never set.
	catalogVTDefault := cfg.SQSVisibilityTimeout
	if catalogVTDefault <= 0 {
		catalogVTDefault = defaultSQSVisibilityTimeout
	}
	if cfg.CatalogSQSVisibilityTimeout, err = getEnvDuration("CATALOG_SQS_VISIBILITY_TIMEOUT", catalogVTDefault); err != nil {
		errs = append(errs, err)
	} else if cfg.CatalogSQSVisibilityTimeout < time.Second || cfg.CatalogSQSVisibilityTimeout > maxSQSVisibilityTimeout {
		errs = append(errs, fmt.Errorf("CATALOG_SQS_VISIBILITY_TIMEOUT must be between 1s and %s, got %s", maxSQSVisibilityTimeout, cfg.CatalogSQSVisibilityTimeout))
	}
	// CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT follows the same pattern as
	// CATALOG_SQS_VISIBILITY_TIMEOUT — defaults to catalogVTDefault (60s)
	// when unset, same guard. ADR-0009.
	if cfg.CatalogRolesSQSVisibilityTimeout, err = getEnvDuration("CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT", catalogVTDefault); err != nil {
		errs = append(errs, err)
	} else if cfg.CatalogRolesSQSVisibilityTimeout < time.Second || cfg.CatalogRolesSQSVisibilityTimeout > maxSQSVisibilityTimeout {
		errs = append(errs, fmt.Errorf("CATALOG_ROLES_SQS_VISIBILITY_TIMEOUT must be between 1s and %s, got %s", maxSQSVisibilityTimeout, cfg.CatalogRolesSQSVisibilityTimeout))
	}
	if cfg.SQSHandlerTimeout, err = getEnvDuration("SQS_HANDLER_TIMEOUT", defaultSQSHandlerTimeout); err != nil {
		errs = append(errs, err)
	} else if cfg.SQSHandlerTimeout <= 0 {
		errs = append(errs, fmt.Errorf("SQS_HANDLER_TIMEOUT must be positive, got %s", cfg.SQSHandlerTimeout))
	}
	if cfg.SQSDrainTimeout, err = getEnvDuration("SQS_DRAIN_TIMEOUT", defaultSQSDrainTimeout); err != nil {
		errs = append(errs, err)
	} else if cfg.SQSDrainTimeout <= 0 {
		errs = append(errs, fmt.Errorf("SQS_DRAIN_TIMEOUT must be positive, got %s", cfg.SQSDrainTimeout))
	} else if cfg.SQSHandlerTimeout > 0 && cfg.SQSDrainTimeout < cfg.SQSHandlerTimeout {
		// A shorter drain would cancel in-flight cascades on every shutdown.
		errs = append(errs, fmt.Errorf("SQS_DRAIN_TIMEOUT (%s) must be at least SQS_HANDLER_TIMEOUT (%s)", cfg.SQSDrainTimeout, cfg.SQSHandlerTimeout))
	}
	// platform-events would silently raise an interval below 10s to 10s;
	// refuse it instead so the configured value is the one that runs.
	if cfg.SQSQueueDepthInterval, err = getEnvDuration("SQS_QUEUE_DEPTH_INTERVAL", defaultSQSQueueDepthInterval); err != nil {
		errs = append(errs, err)
	} else if cfg.SQSQueueDepthInterval != 0 && cfg.SQSQueueDepthInterval < minSQSQueueDepthInterval {
		errs = append(errs, fmt.Errorf("SQS_QUEUE_DEPTH_INTERVAL must be 0 (disabled) or at least %s, got %s", minSQSQueueDepthInterval, cfg.SQSQueueDepthInterval))
	}

	// Migrations take a session-scoped advisory lock, which does not survive
	// PgBouncer's transaction pooling, so they must not fall back to
	// DATABASE_URL (pgcommon.MigrationDSNFromEnv does; platform-pgcommon's
	// own migrate CLI refuses the same fallback in PgBouncer mode, which
	// this service always runs in).
	if (cfg.MigrateOnly || cfg.RunMigrations) && os.Getenv("MIGRATION_DATABASE_URL") == "" {
		errs = append(errs, errors.New("MIGRATION_DATABASE_URL is required when MIGRATE_ONLY or RUN_MIGRATIONS is true: migrations need a direct (non-PgBouncer) connection and must not fall back to DATABASE_URL"))
	}

	// The migrate-only Job needs nothing but the migration DSN.
	if !cfg.MigrateOnly {
		if cfg.CatalogServiceBaseURL == "" {
			errs = append(errs, errors.New("CATALOG_SERVICE_BASE_URL is required"))
		} else if !strings.HasPrefix(cfg.CatalogServiceBaseURL, "https://") &&
			!strings.HasPrefix(cfg.CatalogServiceBaseURL, "http://") {
			errs = append(errs, errors.New("CATALOG_SERVICE_BASE_URL must start with https:// or http://"))
		}
		if cfg.SQSQueueURL == "" {
			errs = append(errs, errors.New("SQS_QUEUE_URL is required"))
		}
		// CATALOG_SQS_QUEUE_URL is optional (consumer not started when unset),
		// but when provided it must be a plausible SQS URL — a malformed value
		// passes NewSQSConsumer() and surfaces only at the first poll, crashing
		// the process after full initialisation.
		if cfg.CatalogSQSQueueURL != "" &&
			!strings.HasPrefix(cfg.CatalogSQSQueueURL, "https://") &&
			!strings.HasPrefix(cfg.CatalogSQSQueueURL, "http://") {
			errs = append(errs, errors.New("CATALOG_SQS_QUEUE_URL must start with https:// or http://"))
		}
		// Same URL-format validation for the roles queue (ADR-0009). Without
		// this guard a malformed CATALOG_ROLES_SQS_QUEUE_URL passes NewSQSConsumer,
		// the service starts successfully, and the first SQS poll crashes the process.
		if cfg.CatalogRolesSQSQueueURL != "" &&
			!strings.HasPrefix(cfg.CatalogRolesSQSQueueURL, "https://") &&
			!strings.HasPrefix(cfg.CatalogRolesSQSQueueURL, "http://") {
			errs = append(errs, errors.New("CATALOG_ROLES_SQS_QUEUE_URL must start with https:// or http://"))
		}
		if cfg.Audit, err = loadAuditConfig(); err != nil {
			errs = append(errs, err)
		}
	}

	if cfg.Environment == "production" {
		if cfg.DocsEnabled && cfg.DocsAuthToken == "" {
			errs = append(errs, errors.New("DOCS_ENABLED=true in production requires DOCS_AUTH_TOKEN"))
		}
		if !cfg.MigrateOnly && !cfg.ValkeyAllowNoAuth && (cfg.ValkeyPassword == "" || !cfg.ValkeyTLS) {
			errs = append(errs, errors.New("production requires Valkey auth and TLS (VALKEY_PASSWORD and VALKEY_TLS=true): an unauthenticated cache lets anything that reaches it poison GM-4 department validation and admin reads — set VALKEY_ALLOW_NO_AUTH=true only for a cache no other workload can reach"))
		}
		if strings.Contains(cfg.AuditDrainerDatabaseURL, devAuditDrainerPassword) {
			errs = append(errs, errors.New("AUDIT_DRAINER_DATABASE_URL uses the dev-only group_mapping_audit_drainer password in production; provision the role's password out of band"))
		}
		if !cfg.MigrateOnly && strings.TrimSpace(cfg.Audit.BaseURL) == "" {
			errs = append(errs, errors.New("AUDIT_LOG_BASE_URL is required in production: without it the runner delivers nothing and every audit entry queues in pending_audit_entries (http://iam-audit-log.iam.svc.cluster.local:8080)"))
		}
		if !cfg.MigrateOnly && cfg.AuditDrainerDatabaseURL == "" {
			errs = append(errs, errors.New("AUDIT_DRAINER_DATABASE_URL is required in production: without the group_mapping_audit_drainer pool no audit entry is ever delivered to Audit Log"))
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

// auditSourceService is this service's AL-5 source_service. It must equal
// the name used everywhere else (the chart's serviceAccount.name, the
// principal in Audit Log's internalCallerPrincipals), and
// config.group_mapping.purged is producer-restricted to it: any other value
// would leave every purge entry waiting as skew.
const auditSourceService = "iam-group-mapping"

// loadAuditConfig reads the AUDIT_* variables through platform-audit's
// config.FromLookup, with AUDIT_SOURCE_SERVICE defaulting to
// auditSourceService and refusing any other value.
func loadAuditConfig() (auditconfig.Config, error) {
	cfg, err := auditconfig.FromLookup("", func(name string) (string, bool) {
		v, ok := os.LookupEnv(name)
		if name == auditconfig.EnvSourceService && v == "" {
			return auditSourceService, true
		}
		return v, ok
	})
	if err != nil {
		return cfg, fmt.Errorf("audit config: %w", err)
	}
	if cfg.SourceService != auditSourceService {
		return cfg, fmt.Errorf("audit config: AUDIT_SOURCE_SERVICE must be %q (config.group_mapping.purged is producer-restricted to it), got %q", auditSourceService, cfg.SourceService)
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

func getEnvDuration(key string, fallback time.Duration) (time.Duration, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	v, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration such as 30s, got %q", key, raw)
	}
	return v, nil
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
//     503 request_timeout), or every contended PUT surfaces as a timeout,
//     and
//   - resets MinConns when PG_MIN_CONNS is unset. ConfigFromEnv derives that
//     default from PG_BOUNCER_MODE, which it defaults to false, before
//     PGBouncerMode is forced on here, so it would keep 2 idle connections
//     per pod. Zero hands the choice back to NewPool, whose PgBouncer-mode
//     default is 0: PgBouncer manages the server-side pool.
//
// PG_BOUNCER_MODE=false is already refused by loadConfig; pgCfg.PGBouncerMode
// is forced on here.
func finalizePgConfig(pgCfg *pgcommon.Config, warnings []pgcommon.ConfigWarning) error {
	var errs []error
	for _, w := range warnings {
		switch w.Key {
		case "PG_STATEMENT_TIMEOUT", "PG_LOCK_TIMEOUT":
			errs = append(errs, fmt.Errorf("%s must be a non-negative Go duration (e.g. 5s): %s", w.Key, w.Reason))
		case "PG_MAX_CONNS", "PG_MIN_CONNS":
			// pgcommon would fall back to its default; for PG_MIN_CONNS that
			// default was derived before PgBouncer mode is forced on below, so
			// a typo would silently keep 2 idle connections per pod.
			errs = append(errs, fmt.Errorf("%s must be a valid connection count: %s", w.Key, w.Reason))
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
	if os.Getenv("PG_MIN_CONNS") == "" {
		pgCfg.MinConns = 0
	}
	return errors.Join(errs...)
}
