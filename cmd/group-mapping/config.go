package main

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// config holds every environment-variable-driven setting for this
// process. All fields have sensible local-dev defaults except DATABASE_URL
// and CATALOG_SERVICE_BASE_URL, which have no safe default and are
// required.
type config struct {
	HTTPPort    string
	MetricsPort string

	DatabaseURL string

	ValkeyAddr     string
	ValkeyPassword string

	CatalogServiceBaseURL string

	SQSQueueURL string
	AWSRegion   string

	OTELExporterOTLPEndpoint string

	LogLevel    string
	Environment string

	DocsEnabled   bool
	DocsAuthToken string

	// PGBouncerMode forces platform-pgcommon to bind RLS GUCs
	// transaction-locally rather than session-wide on every connection
	// acquire (see cmd/group-mapping/main.go). Defaults to true, NOT
	// pgcommon's own library default of false: this service's RLS test
	// suite (TestRLS_NoGUCLeakageAcrossPooledConnection) and its migrations'
	// fail-closed design both depend on transaction-local binding, so the
	// safe choice has to be the default, with PG_BOUNCER_MODE=false
	// available only as a deliberate, explicit opt-out.
	PGBouncerMode bool

	ProcessedEventsCleanupInterval time.Duration
}

func loadConfig() (config, error) {
	cfg := config{
		HTTPPort:                       getEnv("HTTP_PORT", "8080"),
		MetricsPort:                    getEnv("METRICS_PORT", "9090"),
		DatabaseURL:                    os.Getenv("DATABASE_URL"),
		ValkeyAddr:                     getEnv("VALKEY_ADDR", "localhost:6379"),
		ValkeyPassword:                 os.Getenv("VALKEY_PASSWORD"),
		CatalogServiceBaseURL:          os.Getenv("CATALOG_SERVICE_BASE_URL"),
		SQSQueueURL:                    os.Getenv("SQS_QUEUE_URL"),
		AWSRegion:                      getEnv("AWS_REGION", "us-east-1"),
		OTELExporterOTLPEndpoint:       os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"),
		LogLevel:                       getEnv("LOG_LEVEL", "info"),
		Environment:                    getEnv("ENVIRONMENT", "production"),
		DocsEnabled:                    getEnv("DOCS_ENABLED", "false") == "true",
		DocsAuthToken:                  os.Getenv("DOCS_AUTH_TOKEN"),
		PGBouncerMode:                  getEnvBool("PG_BOUNCER_MODE", true),
		ProcessedEventsCleanupInterval: time.Hour,
	}

	if cfg.DatabaseURL == "" {
		return config{}, fmt.Errorf("DATABASE_URL is required")
	}
	if cfg.CatalogServiceBaseURL == "" {
		return config{}, fmt.Errorf("CATALOG_SERVICE_BASE_URL is required")
	}
	if cfg.SQSQueueURL == "" {
		return config{}, fmt.Errorf("SQS_QUEUE_URL is required")
	}

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

func getEnvBool(key string, fallback bool) bool {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback
	}
	return v
}
