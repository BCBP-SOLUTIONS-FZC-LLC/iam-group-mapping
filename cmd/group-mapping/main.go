// Command group-mapping runs the group-mapping-jit-config service: the
// system of record for group_dept_role_mappings, group_tenant_role_mappings,
// and group_dept_mappings, exposing tenant-admin configuration APIs and an
// internal JIT group-resolution API, and consuming TenantOffboarded events
// to cascade-delete a tenant's mappings. It stores no memberships, makes no
// authorization decisions, and publishes zero events.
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
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
	pgmetrics "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgmetrics"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	httpadapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/http"

	consumeradapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// buildVersion is stamped at build time via
// -ldflags="-X main.buildVersion=...", see Makefile's BUILD_VERSION.
var buildVersion = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("group-mapping exited with error", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := newLogger(cfg)
	slog.SetDefault(logger)

	baseCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	tel, err := setupTelemetry(cfg)
	if err != nil {
		return fmt.Errorf("setup telemetry: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tel.Shutdown(shutdownCtx)
	}()

	// pgmetrics.Init registers pgcommon's own pgcommon_query_total /
	// pgcommon_query_duration_seconds (and pool-acquire/retry) Prometheus
	// collectors — internal/adapter/outbound/metrics' package-level vars
	// inside pgcommon stay nil, and every metrics.X != nil guard in
	// pool.go/retry.go silently no-ops, until this is called. Setting
	// Config.Tracer below only activates the db.query OTel spans; the
	// metrics half of that same tracer needs this separate call. No
	// sibling service actually calls this today (confirmed by grepping
	// iam-org-membership/iam-catalog-admin) despite their own LLDs
	// documenting it — this service does, so its query metrics are real.
	pgmetrics.Init(serviceName, buildVersion)

	// PGBouncerMode (env: PG_BOUNCER_MODE, default true — see config.go)
	// forces platform-pgcommon to bind RLS GUCs transaction-locally
	// (set_config(..., true)) rather than session-wide on every connection
	// acquire — the invariant this service's RLS test suite
	// (TestRLS_NoGUCLeakageAcrossPooledConnection) depends on, matching the
	// migrations' own transaction-local set_config calls. GUCProvider reads
	// the domain.GUCSet bound per tenant-scoped repository call via
	// withTenantTx (see internal/adapter/outbound/postgres/tenanttx.go).
	pgPool, err := pgcommon.NewPool(baseCtx, pgcommon.Config{
		DSN:           cfg.DatabaseURL,
		GUCProvider:   pgcommon.GUCSetFromContext,
		PGBouncerMode: cfg.PGBouncerMode,
		// MinConns: 0 (Go zero-value) and MaxConns: 10 are the values
		// specified in LLD §3.3.2 — MaxConns is set explicitly rather than
		// relying on pgcommon's library default, which may differ.
		MaxConns: 10,
		// Tracer activates pgcommon's own per-query OTel spans (db.query)
		// and, now that pgmetrics.Init has run above, its
		// pgcommon_query_total/pgcommon_query_duration_seconds Prometheus
		// metrics (see pgcommon/pool.go's otelQueryTracer) — otherwise
		// every Postgres call is invisible in traces and unmeasured,
		// despite every other component in this service (catalogClient,
		// the services, router, consumer) already receiving tel.Tracer.
		//
		// Logger is deliberately NOT set here: pgcommon.Config.Logger is
		// typed port.Logger, an unexported interface from
		// platform-pgcommon's internal/core/port package whose methods take
		// ...port.Field (also unexported) — an external module cannot
		// construct a value satisfying it (Go requires identical named
		// types for interface method parameters, and that type cannot be
		// spelled outside the module). Confirmed by grepping the v1.1.2
		// module tree: the only real implementation is a Mock in
		// test/fixtures, not suitable for production. This disables
		// pgcommon's built-in slow-query WARN log only — the OTel span and
		// Prometheus metrics paths above are unaffected.
		Tracer: otelPgcommonTracer{tracer: tel.Tracer},
	})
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
			logger.Error("postgres pool drain failed", slog.String("error", drainErr.Error()))
		}
	}()

	valkeyClient := valkey.NewClient(valkey.ClientConfig{Addr: cfg.ValkeyAddr, Password: cfg.ValkeyPassword})
	defer func() {
		if closeErr := valkeyClient.Close(); closeErr != nil {
			logger.Error("valkey client close failed", slog.String("error", closeErr.Error()))
		}
	}()
	cache := valkey.NewCache(valkeyClient)

	metrics, err := observability.NewMetrics(tel.Meter)
	if err != nil {
		return fmt.Errorf("build metrics: %w", err)
	}

	catalogClient := catalogclient.NewClient(cfg.CatalogServiceBaseURL, nil, cache, metrics, logger, tel.Tracer)

	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	deptRepo := postgres.NewGroupDeptRepository(pgPool)
	processedEvents := postgres.NewProcessedEventsRepository(pgPool)

	groupMappingService := service.NewGroupMappingService(deptRoleRepo, tenantRoleRepo, deptRepo, cache, catalogClient, metrics, logger, tel.Tracer)
	offboardingService := service.NewOffboardingService(deptRoleRepo, tenantRoleRepo, deptRepo, cache, metrics, logger, tel.Tracer)

	router := httpadapter.NewRouter(groupMappingService, pgPool, cache, catalogClient, logger, tel.Tracer, buildVersion, httpadapter.DocsConfig{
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

	offboardingConsumer := consumeradapter.NewOffboardingConsumer(offboardingService, processedEvents, logger, tel.Tracer)
	eventsConsumer, err := events.NewSQSConsumer(events.SQSConfig{
		QueueURL:    cfg.SQSQueueURL,
		Region:      cfg.AWSRegion,
		MaxMessages: 10,
		WaitSeconds: 20,
		Logger:      slogEventsLogger{logger},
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
		events.WithDeadLetterHandler(deadLetterHandler(logger)),
	)
	if err != nil {
		return fmt.Errorf("create events consumer: %w", err)
	}

	group, gctx := errgroup.WithContext(baseCtx)

	group.Go(func() error {
		logger.Info("http server listening", slog.String("addr", httpServer.Addr))
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	})

	group.Go(func() error {
		logger.Info("metrics server listening", slog.String("addr", metricsServer.Addr))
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
		runProcessedEventsCleanup(gctx, processedEvents, cfg.ProcessedEventsCleanupInterval, logger)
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
			logger.Error("http server shutdown failed", slog.String("error", err.Error()))
		}
		if err := metricsServer.Shutdown(shutdownCtx); err != nil { //nolint:contextcheck // see above
			logger.Error("metrics server shutdown failed", slog.String("error", err.Error()))
		}
		if err := eventsConsumer.Stop(); err != nil {
			logger.Error("events consumer stop failed", slog.String("error", err.Error()))
		}
		return nil
	})

	logger.Info("group-mapping started", slog.String("environment", cfg.Environment), slog.String("build_version", buildVersion))
	return group.Wait()
}

// deadLetterHandler returns an events.Handler invoked when a message's
// ApproximateReceiveCount exceeds WithMaxReceiveCount — i.e. a poison
// message SQS's own redrive policy is about to move to the DLQ. This
// handler is deliberately observability-only: it always returns a non-nil
// error, so platform-events never deletes the message itself on our
// behalf, leaving the actual DLQ move entirely to SQS's redrive policy.
// Its only job is to emit one clearly-labeled, immediately-actionable log
// line — with the tenant id that's about to fail cascade-delete — before
// the CloudWatch DLQ-depth alert (deploy/monitoring/app-alerts.yml) would
// otherwise be the first signal an operator sees.
func deadLetterHandler(logger *slog.Logger) events.Handler {
	return func(_ context.Context, env events.Envelope[json.RawMessage]) error {
		logger.Error("tenant-lifecycle-groupmap-q: message exhausted retries, SQS will move it to the DLQ",
			slog.String("event_id", env.ID),
			slog.String("event_type", env.Type),
			slog.String(observability.LogFieldTenantID, env.TenantID),
		)
		return errors.New("deadLetterHandler: observability-only, leaving DLQ routing to SQS's own redrive policy")
	}
}

// otelPgcommonTracer adapts trace.Tracer to platform-pgcommon's internal
// port.Tracer interface (StartSpan(ctx, name) (context.Context, func())),
// which — unlike port.Logger (see the Config.Tracer wiring above) — uses
// only exported/built-in types, so it's satisfiable from outside the
// module despite living under internal/.
type otelPgcommonTracer struct{ tracer trace.Tracer }

func (t otelPgcommonTracer) StartSpan(ctx context.Context, name string) (spanCtx context.Context, end func()) {
	spanCtx, span := t.tracer.Start(ctx, name)
	return spanCtx, func() { span.End() }
}

// slogEventsLogger adapts *slog.Logger to platform-events' internal
// port.Logger interface (Debug/Info/Warn/Error(msg string, fields
// map[string]any)), which uses only exported/built-in types so it's
// satisfiable from outside the module despite living under internal/.
type slogEventsLogger struct{ logger *slog.Logger }

func (l slogEventsLogger) log(level slog.Level, msg string, fields map[string]any) {
	attrs := make([]slog.Attr, 0, len(fields))
	for k, v := range fields {
		attrs = append(attrs, slog.Any(k, v))
	}
	l.logger.LogAttrs(context.Background(), level, msg, attrs...)
}

func (l slogEventsLogger) Debug(msg string, fields map[string]any) {
	l.log(slog.LevelDebug, msg, fields)
}
func (l slogEventsLogger) Info(msg string, fields map[string]any) {
	l.log(slog.LevelInfo, msg, fields)
}
func (l slogEventsLogger) Warn(msg string, fields map[string]any) {
	l.log(slog.LevelWarn, msg, fields)
}
func (l slogEventsLogger) Error(msg string, fields map[string]any) {
	l.log(slog.LevelError, msg, fields)
}

func newLogger(cfg config) *slog.Logger {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		level = slog.LevelInfo
	}
	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})
	return slog.New(handler)
}

// processedEventRetention is how long a processed_events row is kept
// before it becomes eligible for cleanup (LLD EVENTS section: 8 days),
// matching the SQS DLQ's own message retention so a dedup record never
// expires while a redelivery could still plausibly arrive. Applied at
// CleanupExpired time as a batched-delete cutoff against processed_at, not
// stored as a per-row expires_at.
const processedEventRetention = 8 * 24 * time.Hour

func runProcessedEventsCleanup(ctx context.Context, repo *postgres.ProcessedEventsRepository, interval time.Duration, logger *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			deleted, err := repo.CleanupExpired(ctx, processedEventRetention)
			if err != nil {
				logger.Error("processed_events cleanup failed", slog.String("error", err.Error()))
				continue
			}
			if deleted > 0 {
				logger.Info("processed_events cleanup complete", slog.Int64("deleted", deleted))
			}
		}
	}
}
