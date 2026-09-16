// Command group-mapping runs the group-mapping-jit-config service: the
// system of record for group_dept_role_mappings, group_tenant_role_mappings,
// and group_dept_mappings, exposing tenant-admin configuration APIs and an
// internal JIT group-resolution API, and consuming two event types:
// TenantMembershipsPurged (cascade-delete a tenant's mappings) and
// DepartmentCatalogChanged (evict the gm:departments cache immediately so
// GM-4 validation reflects catalog changes in <1 second). It stores no
// memberships, makes no authorization decisions, and publishes zero events.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/pkg/events"
	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/gincommon"
	gincommonlogger "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/logger"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
	pgmetrics "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgmetrics"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/errgroup"

	httpadapter "github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/inbound/http"

	consumeradapter "github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/inbound/consumer"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/outbound/catalogclient"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/outbound/postgres"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/outbound/valkey"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/service"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/observability"
)

// buildVersion is stamped at build time via
// -ldflags="-X main.buildVersion=...", see Makefile's BUILD_VERSION.
var buildVersion = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("group-mapping exited with error", "error", err.Error())
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	// The shared, gincommon-backed Zap logger (development console format
	// for APP_ENV=dev/development/local, JSON otherwise) — built once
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
	logger, err := gincommonlogger.NewLogger(cfg.Environment)
	if err != nil {
		return fmt.Errorf("init logger: %w", err)
	}

	baseCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Tracing + metrics init through platform-gincommon, matching
	// iam-realm-provisioner / iam-org-membership line-for-line. See
	// setupTelemetry in telemetry.go.
	ginCfg, tracer, shutdownTelemetry := setupTelemetry(logger)
	defer shutdownTelemetry()

	metrics, err := observability.NewMetrics("iam", cfg.Environment)
	if err != nil {
		return fmt.Errorf("build metrics: %w", err)
	}

	// platform-events consume-side collectors and platform-pgcommon
	// query/pool metrics share gincommon's registerer so a single
	// /metrics scrape (promhttp on METRICS_PORT) serves HTTP + business
	// + events + pg collectors together.
	events.InitWithRegisterer(ginCfg.ServiceName, ginCfg.BuildVersion, gincommon.MetricsRegisterer())
	pgmetrics.InitWithRegisterer(ginCfg.ServiceName, ginCfg.BuildVersion, gincommon.MetricsRegisterer())

	// pgCfg — pgcommon.ConfigFromEnv() reads DATABASE_URL/PG_* directly so
	// DSN assembly and pool sizing have exactly one implementation instead
	// of a second one hand-rolled here, matching iam-user-profile's and
	// iam-org-membership's own wiring. Warnings describe invalid/insecure
	// env values that were replaced by safe defaults.
	pgCfg, pgWarnings := pgcommon.ConfigFromEnv()
	for _, w := range pgWarnings {
		logger.Warn("postgres config warning", map[string]any{"key": w.Key, "reason": w.Reason})
	}
	// DSNFromEnv (not a bare pgCfg.DSN) so the DATABASE_URL bypass applies
	// here too: PG_STATEMENT_TIMEOUT must be ignored when DATABASE_URL is
	// set verbatim, per DSNFromEnv/ApplyStatementTimeout's own contract.
	pgCfg.DSN = postgres.DSNFromEnv()
	pgCfg.GUCProvider = pgcommon.GUCSetFromContext
	// PG_BOUNCER_MODE's library default is false; this service's RLS test
	// suite (TestRLS_NoGUCLeakageAcrossPooledConnection) and its
	// migrations' fail-closed design both depend on transaction-local GUC
	// binding, so the safe choice has to be the default here, with
	// PG_BOUNCER_MODE=false available only as a deliberate, explicit
	// opt-out — see .env.example/values.yaml, which both set it to true
	// explicitly for exactly this reason.
	if os.Getenv("PG_BOUNCER_MODE") == "" {
		pgCfg.PGBouncerMode = true
	}
	// pgcommon v1.2.0 retyped Config.Logger against a public domain.Logger
	// (previously typed against an internal, externally-unimplementable
	// interface) — slow-query warnings now route through the same
	// Zap-backed sink as everything else, at the SlowQueryThreshold already
	// resolved by ConfigFromEnv above.
	pgCfg.Logger = postgres.NewLoggerAdapter(logger)
	// db.query spans export through the TracerProvider
	// gincommon.InitTracingFromEnv installed above — same OTLP pipeline as
	// HTTP spans from ObservabilityMiddlewares.
	pgCfg.Tracer = postgres.NewOTelTracer(ginCfg.ServiceName)

	// Migrations MUST run before pgcommon.NewPool below opens the app pool.
	// This service's own migration creates the runtime group_mapping_app
	// role from scratch (CREATE ROLE ... IF NOT EXISTS); pgcommon.NewPool
	// eagerly Pings the pool it opens, so on a genuinely fresh database
	// opening the app pool first would fail every time — group_mapping_app
	// wouldn't exist yet for it to authenticate as. Migrations ship
	// embedded in this binary (internal/adapter/outbound/postgres/
	// migrations) and run here via platform-pgcommon's migrate.Runner,
	// matching iam-user-profile's and iam-org-membership's own wiring —
	// replacing the external golang-migrate CLI step this service
	// previously required before every deploy. MigrationDSNFromEnv bypasses
	// PgBouncer (the runner's advisory lock is session-scoped) and should
	// point at a role with DDL privileges, never the runtime
	// group_mapping_app role. Concurrent callers (two pods starting during
	// a rolling deploy) serialize on the advisory lock; the runner's own
	// 30s lock_timeout keeps a stuck deploy from blocking indefinitely.
	if migErr := postgres.RunMigrations(baseCtx, postgres.MigrationDSNFromEnv(), logger); migErr != nil {
		return fmt.Errorf("run migrations: %w", migErr)
	}

	pgPool, err := pgcommon.NewPool(baseCtx, pgCfg)
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer func() {
		// DrainAndClose, not Close: waits for in-flight WithConn/RunInTx
		// callbacks (an active request's transaction) to finish before
		// closing the pool, rather than abruptly terminating them. Bounded
		// so shutdown can't hang forever on a stuck query.
		drainCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if drainErr := pgPool.DrainAndClose(drainCtx); drainErr != nil {
			logger.Error("postgres pool drain failed", map[string]any{"error": drainErr.Error()})
		}
	}()

	valkeyClient := valkey.NewClient(valkey.ClientConfig{Addr: cfg.ValkeyAddr, Password: cfg.ValkeyPassword})
	defer func() {
		if closeErr := valkeyClient.Close(); closeErr != nil {
			logger.Error("valkey client close failed", map[string]any{"error": closeErr.Error()})
		}
	}()
	cache := valkey.NewCache(valkeyClient, valkey.CacheConfig{
		DepartmentsTTL:      cfg.CatalogDepartmentsCacheTTL,
		DepartmentsStaleTTL: cfg.CatalogDepartmentsStaleTTL,
	})

	catalogClient := catalogclient.NewClient(cfg.CatalogServiceBaseURL, nil, cache, metrics, logger, tracer)

	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	deptRepo := postgres.NewGroupDeptRepository(pgPool)
	// Each consumer gets its own ProcessedEventsRepository so their dedup
	// namespaces are isolated in the composite (event_id, consumer) PK.
	// The cleanup goroutine only needs to run once — CleanupExpired prunes
	// by time across all consumer rows.
	offboardingEvents := postgres.NewProcessedEventsRepository(pgPool, "offboarding_consumer")
	catalogEvents := postgres.NewProcessedEventsRepository(pgPool, "catalog_consumer")

	groupMappingService := service.NewGroupMappingService(deptRoleRepo, tenantRoleRepo, deptRepo, cache, catalogClient, metrics, logger, tracer)
	offboardingService := service.NewOffboardingService(deptRoleRepo, tenantRoleRepo, deptRepo, cache, metrics, logger, tracer)

	router := httpadapter.NewRouter(groupMappingService, pgPool, cache, catalogClient, logger, tracer, ginCfg.BuildVersion, httpadapter.DocsConfig{
		Environment: cfg.Environment,
		Enabled:     cfg.DocsEnabled,
		AuthToken:   cfg.DocsAuthToken,
	})
	httpServer := &http.Server{
		Addr:              ":" + cfg.HTTPPort,
		Handler:           router.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", promhttp.Handler())
	metricsServer := &http.Server{
		Addr:              ":" + cfg.MetricsPort,
		Handler:           metricsMux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	offboardingConsumer := consumeradapter.NewOffboardingConsumer(offboardingService, offboardingEvents, metrics, logger, tracer)
	eventsConsumer, err := events.NewSQSConsumer(events.SQSConfig{
		QueueURL:    cfg.SQSQueueURL,
		Region:      cfg.AWSRegion,
		EndpointURL: cfg.AWSEndpointURL,
		MaxMessages: 10,
		WaitSeconds: 20,
		Logger:      logger,
	}, offboardingConsumer.Handle,
		events.WithConcurrency(getEnvInt("CONSUMER_CONCURRENCY", 4)),
		// WithMaxReceiveCount matches tenant-lifecycle-groupmap-q-dlq's own
		// SQS redrive policy (maxReceiveCount=5, see api/asyncapi.yaml) so
		// deadLetterHandler observes a poison message at the same
		// threshold SQS itself uses to move it to the DLQ. Deliberately
		// observability-only: it always returns a non-nil error, so
		// platform-events never deletes the message itself — the actual
		// DLQ move stays entirely SQS's own redrive policy's job, exactly
		// as documented in api/asyncapi.yaml and ARCHITECTURE.md. This
		// mirrors iam-tender-acl's real WithMaxReceiveCount(5) usage;
		// WithVisibilityTimeout is deliberately not set here, matching
		// every sibling service's own consumer — none overrides it, and no
		// specific value is documented anywhere for this queue, so the
		// SQS queue's own configured VisibilityTimeout remains the source
		// of truth.
		events.WithMaxReceiveCount(5),
		events.WithDeadLetterHandler(deadLetterHandler(logger, "tenant-lifecycle-groupmap-q")),
	)
	if err != nil {
		return fmt.Errorf("create events consumer: %w", err)
	}

	catalogConsumer := consumeradapter.NewCatalogConsumer(cache, catalogEvents, metrics, logger, tracer)
	catalogEventsConsumer, err := events.NewSQSConsumer(events.SQSConfig{
		QueueURL:    cfg.CatalogSQSQueueURL,
		Region:      cfg.AWSRegion,
		EndpointURL: cfg.AWSEndpointURL,
		MaxMessages: 10,
		WaitSeconds: 20,
		Logger:      logger,
	}, catalogConsumer.Handle,
		events.WithConcurrency(getEnvInt("CONSUMER_CONCURRENCY", 4)),
		events.WithMaxReceiveCount(5),
		events.WithDeadLetterHandler(deadLetterHandler(logger, "catalog-groupmap-q")),
	)
	if err != nil {
		return fmt.Errorf("create catalog events consumer: %w", err)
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

	group.Go(func() error {
		if err := catalogEventsConsumer.Start(gctx); err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("catalog events consumer: %w", err)
		}
		return nil
	})

	group.Go(func() error {
		runProcessedEventsCleanup(gctx, offboardingEvents, cfg.ProcessedEventsCleanupInterval, logger)
		return nil
	})

	group.Go(func() error {
		<-gctx.Done()
		// Deliberately derived from context.Background(), not gctx: gctx
		// is already canceled at this point, so shutdown needs its own
		// bounded deadline rather than inheriting a context that's already
		// done.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil { //nolint:contextcheck // see above
			logger.Error("http server shutdown failed", map[string]any{"error": err.Error()})
		}
		if err := metricsServer.Shutdown(shutdownCtx); err != nil { //nolint:contextcheck // see above
			logger.Error("metrics server shutdown failed", map[string]any{"error": err.Error()})
		}
		if err := eventsConsumer.Stop(); err != nil {
			logger.Error("events consumer stop failed", map[string]any{"error": err.Error()})
		}
		if err := catalogEventsConsumer.Stop(); err != nil {
			logger.Error("catalog events consumer stop failed", map[string]any{"error": err.Error()})
		}
		return nil
	})

	logger.Info("group-mapping started", map[string]any{"environment": cfg.Environment, "build_version": buildVersion})
	return group.Wait()
}

// deadLetterHandler returns an events.Handler invoked when a message's
// ApproximateReceiveCount exceeds WithMaxReceiveCount — i.e. a poison
// message SQS's own redrive policy is about to move to the DLQ. This
// handler is deliberately observability-only: it always returns a non-nil
// error, so platform-events never deletes the message itself on our
// behalf, leaving the actual DLQ move entirely to SQS's redrive policy.
// queue is the source queue name, used only for the log message.
func deadLetterHandler(logger port.Logger, queue string) events.Handler {
	return func(_ context.Context, env events.Envelope[json.RawMessage]) error {
		logger.Error(queue+": message exhausted retries, SQS will move it to the DLQ", map[string]any{
			"event_id":                     env.ID,
			"event_type":                   env.Type,
			observability.LogFieldTenantID: env.TenantID,
		})
		return errors.New("deadLetterHandler: observability-only, leaving DLQ routing to SQS's own redrive policy")
	}
}

// processedEventRetention is how long a processed_events row is kept
// before it becomes eligible for cleanup (LLD EVENTS section: 8 days),
// matching the SQS DLQ's own message retention so a dedup record never
// expires while a redelivery could still plausibly arrive. Applied at
// CleanupExpired time as a batched-delete cutoff against processed_at, not
// stored as a per-row expires_at.
const processedEventRetention = 8 * 24 * time.Hour

func runProcessedEventsCleanup(ctx context.Context, repo *postgres.ProcessedEventsRepository, interval time.Duration, logger port.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			deleted, err := repo.CleanupExpired(ctx, processedEventRetention)
			if err != nil {
				logger.Error("processed_events cleanup failed", map[string]any{"error": err.Error()})
				continue
			}
			if deleted > 0 {
				logger.Info("processed_events cleanup complete", map[string]any{"deleted": deleted})
			}
		}
	}
}
