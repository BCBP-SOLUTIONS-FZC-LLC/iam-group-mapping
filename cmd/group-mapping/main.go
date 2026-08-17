// Command group-mapping runs the group-mapping-jit-config service: the
// system of record for group_dept_role_mappings, group_tenant_role_mappings,
// and group_dept_mappings, exposing tenant-admin configuration APIs and an
// internal JIT group-resolution API, and consuming TenantOffboarded events
// to cascade-delete a tenant's mappings. It stores no memberships, makes no
// authorization decisions, and publishes zero events.
package main

import (
	"context"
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
	"github.com/prometheus/client_golang/prometheus/promhttp"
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

	tel, err := setupTelemetry(baseCtx, cfg)
	if err != nil {
		return fmt.Errorf("setup telemetry: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tel.Shutdown(shutdownCtx)
	}()

	// PGBouncerMode:true forces platform-pgcommon to bind RLS GUCs
	// transaction-locally (set_config(..., true)) rather than session-wide on
	// every connection acquire — the invariant this service's RLS test suite
	// (TestRLS_NoGUCLeakageAcrossPooledConnection) depends on, matching the
	// migrations' own transaction-local set_config calls. GUCProvider reads
	// the domain.GUCSet bound per tenant-scoped repository call via
	// withTenantTx (see internal/adapter/outbound/postgres/tenanttx.go).
	pgPool, err := pgcommon.NewPool(baseCtx, pgcommon.Config{
		DSN:           cfg.DatabaseURL,
		GUCProvider:   pgcommon.GUCSetFromContext,
		PGBouncerMode: true,
	})
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer pgPool.Close()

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

	router := httpadapter.NewRouter(groupMappingService, pgPool, cache, catalogClient, metrics, logger, tel.Tracer, httpadapter.DocsConfig{
		Environment: cfg.Environment,
		Enabled:     cfg.DocsEnabled,
		AuthToken:   cfg.DocsAuthToken,
	})
	httpServer := &http.Server{
		Addr:              ":" + cfg.HTTPPort,
		Handler:           router.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", promhttp.Handler())
	metricsServer := &http.Server{
		Addr:              ":" + cfg.MetricsPort,
		Handler:           metricsMux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	offboardingConsumer := consumeradapter.NewOffboardingConsumer(offboardingService, processedEvents, logger, tel.Tracer)
	eventsConsumer, err := events.NewSQSConsumer(events.SQSConfig{
		QueueURL:    cfg.SQSQueueURL,
		Region:      cfg.AWSRegion,
		MaxMessages: 10,
		WaitSeconds: 20,
		Logger:      slogEventsLogger{logger},
	}, offboardingConsumer.Handle, events.WithConcurrency(getEnvInt("CONSUMER_CONCURRENCY", 4)))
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

func runProcessedEventsCleanup(ctx context.Context, repo *postgres.ProcessedEventsRepository, interval time.Duration, logger *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			deleted, err := repo.CleanupExpired(ctx)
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
