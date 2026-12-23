// Command group-mapping runs the group-mapping-jit-config service: the
// system of record for group_dept_role_mappings, group_tenant_role_mappings,
// and group_dept_mappings, exposing tenant-admin configuration APIs and an
// internal JIT group-resolution API, and consuming TenantMembershipsPurged events
// to cascade-delete a tenant's mappings. It stores no memberships, makes no
// authorization decisions, and publishes zero events.
package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/auditoutbox"
	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/inbox"
	gincommonlogger "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/logger"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"golang.org/x/sync/errgroup"

	httpadapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/http"

	consumeradapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// buildVersion is stamped at build time via
// -ldflags="-X main.buildVersion=...", see Makefile's BUILD_VERSION.
var buildVersion = "dev"

func main() {
	// `group-mapping audit-admin …`: the operator tool for parked audit
	// entries (auditadmin.go); it never starts the service.
	if len(os.Args) > 1 && os.Args[1] == "audit-admin" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		code := runAuditAdmin(ctx, os.Args[2:], os.Stdout, os.Stderr)
		stop()
		os.Exit(code)
	}
	if err := run(); err != nil {
		// Through gincommon's logger even when run() failed before building
		// its own (a config error): never a second logging stack.
		observability.ReportFatal("group-mapping exited with error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	// The shared, gincommon-backed Zap logger (development console format
	// for ENVIRONMENT dev/development/local, JSON otherwise) — built once
	// here and passed to every layer below (HTTP middleware via
	// router.go, the SQS consumer via platform-events' Logger, the core
	// services, and catalogclient), matching iam-user-profile's and
	// iam-org-membership's own wiring. This replaces a hand-rolled
	// slog.NewJSONHandler logger plus two bespoke slog-to-vendor-interface
	// adapters (gincommonLogger, slogEventsLogger) that existed solely to
	// satisfy those libraries' identical Debug/Info/Warn/Error(msg,
	// map[string]any) shape — port.Logger now matches that shape exactly,
	// so the concrete *ZapLogger this returns satisfies gincommon's,
	// platform-events', and this service's own port.Logger with zero
	// adapter code at any of those boundaries.
	// gincommon's logger takes the platform vocabulary: only dev and local
	// get the dev console at debug, so ENVIRONMENT=development is normalized
	// first (it would otherwise get production JSON at info).
	logger, err := gincommonlogger.NewLogger(observability.NormalizeEnvironment(cfg.Environment))
	if err != nil {
		return fmt.Errorf("init logger: %w", err)
	}

	baseCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// MIGRATE_ONLY: the Helm pre-install/pre-upgrade Job's mode — apply
	// the embedded migrations with the DDL-privileged migration DSN, then
	// exit, so that credential never lives in the long-running app pods.
	if cfg.MigrateOnly {
		if migErr := postgres.RunMigrations(baseCtx, pgcommon.MigrationDSNFromEnv(), logger); migErr != nil {
			return fmt.Errorf("run migrations: %w", migErr)
		}
		logger.Info("migrations applied, exiting (MIGRATE_ONLY=true)", nil)
		return nil
	}

	// Tracing + metrics init through platform-gincommon, matching
	// iam-realm-provisioner / iam-org-membership line-for-line. See
	// setupTelemetry in telemetry.go.
	ginCfg, tracer, shutdownTelemetry, err := setupTelemetry(logger, cfg.Environment)
	if err != nil {
		return err
	}
	defer shutdownTelemetry()

	metrics, err := initMetrics(ginCfg, logger)
	if err != nil {
		return err
	}

	// pgCfg — pgcommon.ConfigFromEnv() reads DATABASE_URL/PG_* directly so
	// DSN assembly and pool sizing have exactly one implementation instead
	// of a second one hand-rolled here, matching iam-user-profile's and
	// iam-org-membership's own wiring. Warnings describe invalid/insecure
	// env values that were replaced by safe defaults.
	pgCfg, pgWarnings := pgcommon.ConfigFromEnv()
	// Logged before finalizePgConfig, so a startup refused for one setting
	// still reports every other warning (an insecure sslmode, say).
	for _, w := range pgWarnings {
		logger.Warn("postgres config warning", map[string]any{"key": w.Key, "reason": w.Reason})
	}
	if pgErr := finalizePgConfig(&pgCfg, pgWarnings); pgErr != nil {
		return fmt.Errorf("postgres config: %w", pgErr)
	}
	pgCfg.GUCProvider = pgcommon.GUCSetFromContext
	// PGBouncerMode is forced on by finalizePgConfig (loadConfig refuses
	// PG_BOUNCER_MODE=false): pgcommon then binds app.tenant_id
	// transaction-locally on every RunInTx — the fail-closed invariant
	// TestRLS_NoGUCLeakageAcrossPooledConnection depends on.
	// Slow-query warnings route through the same Zap-backed sink as
	// everything else (Config.Logger takes pgcommon's public domain.Logger),
	// at the SlowQueryThreshold already resolved by ConfigFromEnv above.
	pgCfg.Logger = postgres.NewLoggerAdapter(logger)
	// db.query spans export through the TracerProvider
	// gincommon.InitTracingWithConfig installed above — same OTLP pipeline as
	// HTTP spans from ObservabilityMiddlewares.
	pgCfg.Tracer = observability.NewPgTracer(ginCfg.ServiceName)

	// Migrations MUST run before pgcommon.NewPool below opens the app pool:
	// the migration creates the runtime group_mapping_app role if it is
	// absent (NOLOGIN — its login is provisioned out of band), and
	// pgcommon.NewPool eagerly Pings the pool it opens, so on a fresh
	// database the app pool cannot open before the schema and role exist.
	// Migrations ship embedded in this binary (internal/adapter/outbound/
	// postgres/migrations) and run here via platform-pgcommon's
	// migrate.Runner, matching iam-user-profile's and iam-org-membership's
	// own wiring. MigrationDSNFromEnv bypasses PgBouncer (the runner's
	// advisory lock is session-scoped) and should point at a role with DDL
	// privileges, never the runtime group_mapping_app role. Concurrent
	// callers (two pods starting during a rolling deploy) serialize on the
	// advisory lock; the runner's own 30s lock_timeout keeps a stuck deploy
	// from blocking indefinitely.
	//
	// RUN_MIGRATIONS=false skips this when a separate migration Job
	// (MIGRATE_ONLY above, the Helm chart's pre-upgrade hook) owns it.
	if cfg.RunMigrations {
		if migErr := postgres.RunMigrations(baseCtx, pgcommon.MigrationDSNFromEnv(), logger); migErr != nil {
			return fmt.Errorf("run migrations: %w", migErr)
		}
	}

	pgPool, err := pgcommon.NewPool(baseCtx, pgCfg)
	if err != nil {
		// On a fresh database this is most often the app role still being
		// NOLOGIN: the migration creates it without a password, and its
		// login is provisioned out of band.
		return fmt.Errorf("connect to postgres (if the role cannot log in, provision it: docs/runbooks.md \"Required before the first release\"): %w", err)
	}
	defer func() {
		// DrainAndClose waits (bounded by drainCtx) for in-flight RunInTx
		// and Pool.WithConn callbacks — pgcommon counts every checked-out
		// connection — then closes the pool. By the time it runs, HTTP
		// shutdown has finished (httpShutdownTimeout > the 15s request
		// timeout) and the SQS consumer's Stop has drained its handlers, so
		// it rarely has anything left to wait for; the per-transaction
		// statement_timeout bounds any straggler.
		drainCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if drainErr := pgPool.DrainAndClose(drainCtx); drainErr != nil {
			logger.Error("postgres pool drain failed", map[string]any{"error": drainErr.Error()})
		}
	}()

	// Refuse to serve on a role RLS does not apply to, or on a schema this
	// binary was not built against — see postgres.VerifyRuntime.
	if verifyErr := postgres.VerifyRuntime(baseCtx, pgPool); verifyErr != nil {
		return verifyErr
	}

	valkeyClient := valkey.NewClient(valkey.ClientConfig{Addr: cfg.ValkeyAddr, Username: cfg.ValkeyUsername, Password: cfg.ValkeyPassword, TLS: cfg.ValkeyTLS})
	defer func() {
		if closeErr := valkeyClient.Close(); closeErr != nil {
			logger.Error("valkey client close failed", map[string]any{"error": closeErr.Error()})
		}
	}()
	cache := valkey.NewCache(valkeyClient)

	catalogClient := catalogclient.NewClient(cfg.CatalogServiceBaseURL, nil, cache, metrics, logger, tracer)

	// platform-audit outbox mode: GM-2/4/5 and the purge cascade enqueue
	// their AL-5 entries into pending_audit_entries on their own
	// transaction (app pool, RLS-scoped); auditRunner delivers them to
	// iam-audit-log from the group_mapping_audit_drainer pool.
	auditor, auditRunner, closeAudit, err := buildAudit(baseCtx, cfg, pgCfg, pgPool, logger)
	if err != nil {
		return err
	}
	defer closeAudit()

	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool).WithAuditor(auditor)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool).WithAuditor(auditor)
	deptRepo := postgres.NewGroupDeptRepository(pgPool).WithAuditor(auditor)
	resolver := postgres.NewGroupResolutionRepository(pgPool)
	// platform-events' inbox: the processed_events dedup ledger for the SQS
	// consumer (schema applied by postgres.RunMigrations via
	// inbox.ApplySchema).
	inboxStore, err := inbox.NewStore(pgPool, consumeradapter.ConsumerName)
	if err != nil {
		return fmt.Errorf("inbox store: %w", err)
	}

	rolesClient := catalogclient.NewRolesClient(cfg.CatalogServiceBaseURL, nil, cache, metrics, logger, tracer)
	groupMappingService := service.NewGroupMappingService(deptRoleRepo, tenantRoleRepo, deptRepo, resolver, cache, catalogClient, rolesClient, metrics, logger, tracer)
	groupMappingService.SetWriteConcurrency(cfg.WriteConcurrency)
	offboardingService := service.NewOffboardingService(postgres.NewTenantPurgeRepository(pgPool, auditor), cache, metrics, logger, tracer)

	// The audit runner is in liveness (/healthz), never readiness: an Audit
	// Log outage only grows the backlog (platform-audit §11.6).
	var auditLiveness func() error
	if auditRunner != nil {
		auditLiveness = auditRunner.Alive
	}

	router := httpadapter.NewRouter(groupMappingService, newDBReadiness(pgPool, metrics), cache, catalogClient, logger, tracer, metrics, ginCfg.BuildVersion, httpadapter.DocsConfig{
		Environment: cfg.Environment,
		Enabled:     cfg.DocsEnabled,
		AuthToken:   cfg.DocsAuthToken,
	}, auditLiveness)
	httpServer := &http.Server{
		Addr:              ":" + cfg.HTTPPort,
		Handler:           router.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		// ReadTimeout bounds the whole request read, body included —
		// ReadHeaderTimeout alone lets a client trickle a (<=1 MiB) body
		// indefinitely, and the 15s TimeoutMiddleware context does not
		// interrupt a blocked body read.
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// GM-I1 only, on its own port — see httpadapter.Router.
	internalServer := &http.Server{
		Addr:              ":" + cfg.InternalHTTPPort,
		Handler:           router.InternalHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	metricsMux := http.NewServeMux()
	// gincommon's registry (gincommon.MetricsRegisterer): platform_http_* plus every
	// business / events / pgcommon collector registered onto it.
	metricsMux.Handle("/metrics", observability.MetricsHandler())
	metricsServer := &http.Server{
		Addr:              ":" + cfg.MetricsPort,
		Handler:           metricsMux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	offboardingConsumer := consumeradapter.NewOffboardingConsumer(offboardingService, metrics, logger, tracer)
	if len(cfg.StalePurgeOverrideEventIDs) > 0 {
		offboardingConsumer.AllowStaleEvents(cfg.StalePurgeOverrideEventIDs)
		logger.Warn("stale-purge override active", map[string]any{"event_ids": fmt.Sprint(cfg.StalePurgeOverrideEventIDs)})
	}
	// Consumed payloads are validated against the embedded schemas
	// (make extract-schemas). Permanent rejects are forwarded to the queue's
	// own RedrivePolicy DLQ at once by Pipeline, and platform-events'
	// WithDLQForwarding (Options) forwards malformed bodies and the last
	// delivery of a message that kept failing — all through the same
	// DLQPublisher. A missing or malformed RedrivePolicy fails startup.
	schemaValidator, err := consumeradapter.NewSchemaValidator()
	if err != nil {
		return fmt.Errorf("load consumed event schemas: %w", err)
	}
	dlqPublisher, err := events.NewSQSDLQPublisher(events.DLQConfig{
		Region:       cfg.AWSRegion,
		EndpointURL:  cfg.AWSEndpointURL,
		ConsumerName: consumeradapter.ConsumerName,
		Logger:       logger,
	})
	if err != nil {
		return fmt.Errorf("create DLQ publisher: %w", err)
	}
	handler, err := offboardingConsumer.Pipeline(baseCtx, consumeradapter.PipelineConfig{
		Ledger:    inboxStore,
		Validator: schemaValidator,
		DLQ:       dlqPublisher,
		QueueURL:  cfg.SQSQueueURL,
	})
	if err != nil {
		return fmt.Errorf("build consumer pipeline: %w", err)
	}
	eventsConsumer, err := events.NewSQSConsumer(events.SQSConfig{
		QueueURL:    cfg.SQSQueueURL,
		Region:      cfg.AWSRegion,
		EndpointURL: cfg.AWSEndpointURL,
		MaxMessages: 10,
		WaitSeconds: 20,
		Logger:      logger,
	}, handler, consumeradapter.Options(consumeradapter.Settings{
		Concurrency:        cfg.ConsumerConcurrency,
		VisibilityTimeout:  cfg.SQSVisibilityTimeout,
		QueueDepthInterval: cfg.SQSQueueDepthInterval,
		HandlerTimeout:     cfg.SQSHandlerTimeout,
		DrainTimeout:       cfg.SQSDrainTimeout,
		DLQ:                dlqPublisher,
	}, logger, metrics)...,
	)
	if err != nil {
		return fmt.Errorf("create events consumer: %w", err)
	}

	// Catalog consumer — optional: only started when CATALOG_SQS_QUEUE_URL is
	// set. Receives DepartmentCatalogChanged from catalog-groupmap-q and
	// invalidates gm:departments so GM-4 validates against fresh data (GM-OMA-12
	// fix). No DLQ, no inbox dedup — invalidation is idempotent.
	var catalogConsumer interface {
		Start(context.Context) error
		Stop() error
	}
	if cfg.CatalogSQSQueueURL != "" {
		catalogHandler := consumeradapter.NewCatalogConsumer(cache, metrics, logger, tracer)
		var catalogErr error
		catalogConsumer, catalogErr = events.NewSQSConsumer(events.SQSConfig{
			QueueURL:    cfg.CatalogSQSQueueURL,
			Region:      cfg.AWSRegion,
			EndpointURL: cfg.AWSEndpointURL,
			MaxMessages: 10,
			WaitSeconds: 20,
			Logger:      logger,
		}, catalogHandler.Handle, consumeradapter.CatalogOptions(cfg.CatalogSQSVisibilityTimeout, logger, metrics)...)
		if catalogErr != nil {
			return fmt.Errorf("create catalog events consumer: %w", catalogErr)
		}
	}

	// Roles consumer — optional: only started when CATALOG_ROLES_SQS_QUEUE_URL
	// is set. Receives RoleCatalogChanged from catalog-groupmap-roles-q and
	// invalidates gm:roles so GM-5 validates against fresh role data
	// (ADR-0009 Option C — dynamic tenant-level roles). No DLQ, no inbox
	// dedup — gm:roles invalidation is idempotent and self-heals on 600s TTL.
	var rolesConsumer interface {
		Start(context.Context) error
		Stop() error
	}
	if cfg.CatalogRolesSQSQueueURL != "" {
		rolesHandler := consumeradapter.NewRolesConsumer(cache, metrics, logger, tracer)
		var rolesErr error
		rolesConsumer, rolesErr = events.NewSQSConsumer(events.SQSConfig{
			QueueURL:    cfg.CatalogRolesSQSQueueURL,
			Region:      cfg.AWSRegion,
			EndpointURL: cfg.AWSEndpointURL,
			MaxMessages: 10,
			WaitSeconds: 20,
			Logger:      logger,
		}, rolesHandler.Handle, consumeradapter.RolesOptions(cfg.CatalogRolesSQSVisibilityTimeout, logger, metrics)...)
		if rolesErr != nil {
			return fmt.Errorf("create roles events consumer: %w", rolesErr)
		}
	}

	group, gctx := errgroup.WithContext(baseCtx)

	group.Go(func() error {
		logger.Info("http server listening", map[string]any{"addr": httpServer.Addr})
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	})

	group.Go(func() error {
		logger.Info("internal http server listening", map[string]any{"addr": internalServer.Addr})
		if err := internalServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("internal http server: %w", err)
		}
		return nil
	})

	group.Go(func() error {
		logger.Info("metrics server listening", map[string]any{"addr": metricsServer.Addr})
		if err := metricsServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("metrics server: %w", err)
		}
		return nil
	})

	group.Go(func() error {
		if err := eventsConsumer.Start(gctx); err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("events consumer: %w", err)
		}
		return nil
	})

	if catalogConsumer != nil {
		group.Go(func() error {
			if err := catalogConsumer.Start(gctx); err != nil && !errors.Is(err, context.Canceled) {
				return fmt.Errorf("catalog events consumer: %w", err)
			}
			return nil
		})
	}

	if rolesConsumer != nil {
		group.Go(func() error {
			if err := rolesConsumer.Start(gctx); err != nil && !errors.Is(err, context.Canceled) {
				return fmt.Errorf("roles events consumer: %w", err)
			}
			return nil
		})
	}

	group.Go(func() error {
		runProcessedEventsCleanup(gctx, inboxStore, cfg.ProcessedEventsCleanupInterval, logger)
		return nil
	})

	if auditRunner != nil {
		group.Go(func() error {
			// A loop that exits on its own fails /healthz (Runner.Alive), so
			// the kubelet restarts the pod; it does not stop serving here.
			// The loop does not stop on SIGTERM: it keeps delivering what the
			// HTTP drain commits, and the shutdown goroutine's Stop (after
			// the HTTP servers have shut down) ends it. WithoutCancel keeps
			// gctx's values but not its cancellation.
			if err := auditRunner.Start(context.WithoutCancel(gctx)); err != nil && !errors.Is(err, auditoutbox.ErrRunnerStopped) && !errors.Is(err, context.Canceled) {
				logger.Error("audit outbox runner stopped", map[string]any{"error": err.Error()})
			}
			return nil
		})
	}

	group.Go(func() error { //nolint:contextcheck // shutdown deliberately uses a fresh context; see below
		<-gctx.Done()
		// Deliberately derived from context.Background(), not gctx: gctx
		// is already canceled at this point, so shutdown needs its own
		// bounded deadline rather than inheriting a context that's already
		// done. httpShutdownTimeout outlasts the 15s request timeout, so an
		// in-flight request finishes before the pool is drained under it.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
		defer cancel()
		shutdownErrs := make(chan error, 2)
		go func() { shutdownErrs <- httpServer.Shutdown(shutdownCtx) }()
		go func() { shutdownErrs <- internalServer.Shutdown(shutdownCtx) }()
		for range 2 {
			if err := <-shutdownErrs; err != nil {
				logger.Error("http server shutdown failed", map[string]any{"error": err.Error()})
			}
		}
		if err := metricsServer.Shutdown(shutdownCtx); err != nil { //nolint:contextcheck // see above
			logger.Error("metrics server shutdown failed", map[string]any{"error": err.Error()})
		}
		// The audit runner stops alongside the SQS consumer: the row in
		// flight finishes within AUDIT_LOG_TIMEOUT, claimed rows are
		// released for the next pod, and nothing is lost — undelivered rows
		// stay in pending_audit_entries.
		auditStopped := make(chan struct{})
		go func() { //nolint:contextcheck // shutdown uses a fresh context; see above
			defer close(auditStopped)
			if auditRunner == nil {
				return
			}
			auditCtx, cancelAudit := context.WithTimeout(context.Background(), auditStopTimeoutFor(cfg.Audit.Timeout))
			defer cancelAudit()
			if err := auditRunner.Stop(auditCtx); err != nil {
				logger.Error("audit outbox runner stop failed", map[string]any{"error": err.Error()})
			}
		}()
		if err := eventsConsumer.Stop(); err != nil {
			logger.Error("events consumer stop failed", map[string]any{"error": err.Error()})
		}
		<-auditStopped
		// Stop optional consumers concurrently so their combined drain time
		// is max(catalog drain, roles drain) ≈ 12 s instead of 24 s sequential.
		// Sequential would push worst-case shutdown past terminationGracePeriodSeconds=90.
		optionalStopped := make(chan struct{})
		go func() {
			defer close(optionalStopped)
			type stoppable interface {
				Stop() error
			}
			type namedConsumer struct {
				name string
				c    stoppable
			}
			var optional []namedConsumer
			if catalogConsumer != nil {
				optional = append(optional, namedConsumer{"catalog events consumer", catalogConsumer})
			}
			if rolesConsumer != nil {
				optional = append(optional, namedConsumer{"roles events consumer", rolesConsumer})
			}
			stopErrs := make(chan error, len(optional))
			for _, nc := range optional {
				nc := nc
				go func() { stopErrs <- nc.c.Stop() }()
			}
			for range optional {
				if err := <-stopErrs; err != nil {
					logger.Error("optional consumer stop failed", map[string]any{"error": err.Error()})
				}
			}
		}()
		<-optionalStopped
		return nil
	})

	logger.Info("group-mapping started", map[string]any{"environment": cfg.Environment, "build_version": ginCfg.BuildVersion})
	return group.Wait()
}

// processedEventRetention is how long a processed_events row is kept
// before it becomes eligible for cleanup (LLD EVENTS section: 8 days),
// matching the source queue's 8-day message retention so a dedup record
// never expires while a redelivery could still plausibly arrive. (The DLQ
// keeps messages 14 days; a redrive older than 8 days is refused by the
// consumer's stale-purge guard, maxEventAge.) Applied at
// inbox.Store.Prune time as a batched-delete cutoff against processed_at, not
// stored as a per-row expires_at.
const processedEventRetention = 8 * 24 * time.Hour

// httpShutdownTimeout bounds graceful HTTP shutdown. It must exceed the
// router's 15s per-request timeout: shorter, and a slow in-flight request
// outlived Shutdown, reaching Postgres after the deferred DrainAndClose had
// closed the pool. Worst-case shutdown sequence:
//
//	5s  preStop sleep (Kubernetes lifecycle hook, within grace period)
//	20s this constant            (HTTP + internal + metrics Shutdown)
//	35s SQS_DRAIN_TIMEOUT        (eventsConsumer.Stop, in parallel with
//	                              auditRunner.Stop, ≤ auditStopTimeoutFor ≤ 30s)
//	12s catalogDrainTimeout      (catalogConsumer.Stop, when started)
//	2s  audit drainer pool DrainAndClose (auditDrainerCloseTimeout)
//	10s pool DrainAndClose
//	── total ≤ 84s ──
//
// terminationGracePeriodSeconds=90s (values.yaml) leaves 85s after the 5s
// preStop sleep. Sequential worst-case is 20+35+12+2+10=79s, inside
// the 85s available. In practice HTTP drains in ≤15s, SQS in <5s between
// deploys, and the catalog consumer in <1s — actual p99 is well under 60s.
const httpShutdownTimeout = 20 * time.Second

// auditStopTimeoutFor bounds the audit outbox runner's Stop: the row in
// flight (≤ AUDIT_LOG_TIMEOUT, 5s default, at most 25s) plus 5s to release
// the rest of its claim, at least 10s. At most 30s, it runs in parallel with
// the SQS consumer's 35s drain, so it adds nothing to the worst case above.
// A fixed 10s would time out under a long AUDIT_LOG_TIMEOUT and leave the
// claimed rows waiting for their lease.
func auditStopTimeoutFor(auditLogTimeout time.Duration) time.Duration {
	return min(max(auditLogTimeout+5*time.Second, 10*time.Second), 30*time.Second)
}

// auditDrainerCloseTimeout bounds the drainer pool's DrainAndClose, after
// the runner has stopped.
const auditDrainerCloseTimeout = 2 * time.Second

// auditDrainerMaxConns sizes the drainer pool: the runner holds one
// connection per claim or mark, never more than a couple at once.
const auditDrainerMaxConns = 2

// buildAudit wires platform-audit's outbox mode (iam-adopters guide §4.3):
//
//   - fails startup when the app role cannot INSERT into
//     pending_audit_entries — Enqueue swallows that permission error so the
//     write commits, so without the check every entry would be lost;
//   - the Auditor (over one Enqueuer) the repositories record through;
//   - the delivery Runner, on its own pool as group_mapping_audit_drainer
//     (AUDIT_DRAINER_DATABASE_URL, NOBYPASSRLS, sees every tenant's rows
//     through its audit_drainer_all policy). NewRunner verifies that access
//     from the catalog. When the URL is unset (refused in production) the
//     runner is nil: entries queue, and a WARN says why.
//
// AUDIT_LOG_BASE_URL empty disables delivery but keeps the runner (backlog
// gauges, PlatformAuditDeliveryDisabled). The returned close func drains the
// drainer pool; call it after the runner has stopped.
func buildAudit(ctx context.Context, cfg config, pgCfg pgcommon.Config, appPool *pgcommon.Pool, logger port.Logger) (*postgres.Auditor, *auditoutbox.Runner, func(), error) {
	noop := func() {}
	if err := auditoutbox.CheckEnqueueAccess(ctx, appPool); err != nil {
		return nil, nil, noop, fmt.Errorf("audit enqueue access check (0002_audit_outbox grants group_mapping_app INSERT): %w", err)
	}
	enq, err := auditoutbox.NewEnqueuer(cfg.Audit.EnqueueConfig(logger))
	if err != nil {
		return nil, nil, noop, fmt.Errorf("audit enqueuer: %w", err)
	}
	auditor := postgres.NewAuditor(enq, cfg.Audit.MaxMetadataBytes)
	if cfg.AuditDrainerDatabaseURL == "" {
		logger.Warn("AUDIT_DRAINER_DATABASE_URL not set — audit delivery runner not started; audit entries queue in pending_audit_entries", nil)
		return auditor, nil, noop, nil
	}
	drainerCfg := pgCfg
	drainerCfg.DSN = cfg.AuditDrainerDatabaseURL
	drainerCfg.PoolName = "audit_drainer"
	drainerCfg.MaxConns = auditDrainerMaxConns
	drainerCfg.MinConns = 0
	drainerCfg.GUCProvider = nil // drains across tenants; no tenant GUC
	drainerPool, err := pgcommon.NewPool(ctx, drainerCfg)
	if err != nil {
		return nil, nil, noop, fmt.Errorf("connect audit drainer pool (AUDIT_DRAINER_DATABASE_URL, role group_mapping_audit_drainer): %w", err)
	}
	closePool := func() { //nolint:contextcheck // runs at shutdown, after ctx is done: needs its own deadline
		// The runner has stopped by now, so nothing is in flight: a short
		// bound (counted in httpShutdownTimeout's worst-case sum).
		drainCtx, cancel := context.WithTimeout(context.Background(), auditDrainerCloseTimeout)
		defer cancel()
		if drainErr := drainerPool.DrainAndClose(drainCtx); drainErr != nil {
			logger.Error("audit drainer pool drain failed", map[string]any{"error": drainErr.Error()})
		}
	}
	if verifyErr := postgres.VerifyDrainerRuntime(ctx, drainerPool); verifyErr != nil {
		closePool()
		return nil, nil, noop, verifyErr
	}
	client, err := cfg.Audit.NewClient(logger) // nil when AUDIT_LOG_BASE_URL is empty: delivery disabled
	if err != nil {
		closePool()
		return nil, nil, noop, fmt.Errorf("audit client: %w", err)
	}
	runner, err := auditoutbox.NewRunner(cfg.Audit.RunnerConfig(drainerPool, client, enq, logger))
	if err != nil {
		closePool()
		return nil, nil, noop, fmt.Errorf("audit runner: %w", err)
	}
	return auditor, runner, closePool, nil
}

// cleanupStartupJitterMax spreads the first processed_events sweep across
// replicas that start together (a rollout).
const cleanupStartupJitterMax = time.Minute

// runProcessedEventsCleanup sweeps expired processed_events rows once
// shortly after startup and then every interval. The startup sweep matters:
// with only the ticker, a pod that never lived a full interval (frequent
// deploys, autoscaler scale-in) never swept at all, and the table grew
// without bound.
func runProcessedEventsCleanup(ctx context.Context, store *inbox.Store, interval time.Duration, logger port.Logger) {
	sweep := func() {
		deleted, err := store.Prune(ctx, processedEventRetention, 0)
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("processed_events cleanup failed", map[string]any{"error": err.Error()})
			}
			return
		}
		if deleted > 0 {
			logger.Info("processed_events cleanup complete", map[string]any{"deleted": deleted})
		}
	}

	jitter := time.NewTimer(rand.N(cleanupStartupJitterMax)) //nolint:gosec // scheduling jitter, not security-sensitive
	defer jitter.Stop()
	select {
	case <-ctx.Done():
		return
	case <-jitter.C:
		sweep()
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}
