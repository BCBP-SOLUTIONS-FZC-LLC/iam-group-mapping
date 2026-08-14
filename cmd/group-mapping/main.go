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

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/errgroup"

	httpadapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/http"

	consumeradapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
	events "github.com/bcbp/platform-events"
	pgcommon "github.com/bcbp/platform-pgcommon"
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

	pgPool, err := pgcommon.NewPool(baseCtx, pgcommon.Config{DSN: cfg.DatabaseURL})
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
	processedEvents := postgres.NewProcessedEventsRepository(pgPool.Raw())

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

	awsCfg, err := awsconfig.LoadDefaultConfig(baseCtx, awsconfig.WithRegion(cfg.AWSRegion))
	if err != nil {
		return fmt.Errorf("load aws config: %w", err)
	}
	sqsClient := sqs.NewFromConfig(awsCfg)
	queueClient := events.NewSQSQueueClient(sqsClient, cfg.SQSQueueURL)
	offboardingConsumer := consumeradapter.NewOffboardingConsumer(offboardingService, processedEvents, logger, tel.Tracer)
	eventsConsumer := events.NewConsumer(queueClient, offboardingConsumer, events.ConsumerConfig{
		Concurrency: getEnvInt("CONSUMER_CONCURRENCY", 4),
	}, logger)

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
		return eventsConsumer.Run(gctx)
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
		return nil
	})

	logger.Info("group-mapping started", slog.String("environment", cfg.Environment), slog.String("build_version", buildVersion))
	return group.Wait()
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
