package main

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// config holds every environment-variable-driven setting for this process,
// except PostgreSQL connection settings — those are read directly from
// DATABASE_URL/PG_* by pgcommon.ConfigFromEnv() in main.go (see
// internal/adapter/outbound/postgres/dsn.go), matching iam-user-profile's
// and iam-org-membership's own wiring, so there is exactly one DSN/pool
// config implementation instead of a second one hand-rolled here. All
// fields below have sensible local-dev defaults except
// CATALOG_SERVICE_BASE_URL, which has no safe default and is required.
type config struct {
	HTTPPort    string
	MetricsPort string

	ValkeyAddr     string
	ValkeyPassword string

	CatalogServiceBaseURL      string
	CatalogDepartmentsCacheTTL time.Duration
	CatalogDepartmentsStaleTTL time.Duration

	SQSQueueURL        string
	CatalogSQSQueueURL string
	AWSRegion          string
	AWSEndpointURL     string

	Environment string

	DocsEnabled   bool
	DocsAuthToken string

	ProcessedEventsCleanupInterval time.Duration
}

func loadConfig() (config, error) {
	cfg := config{
		HTTPPort:                       getEnv("HTTP_PORT", "8080"),
		MetricsPort:                    getEnv("METRICS_PORT", "9090"),
		ValkeyAddr:                     getEnv("VALKEY_ADDR", "localhost:6379"),
		ValkeyPassword:                 os.Getenv("VALKEY_PASSWORD"),
		CatalogServiceBaseURL:          os.Getenv("CATALOG_SERVICE_BASE_URL"),
		CatalogDepartmentsCacheTTL:     time.Duration(getEnvInt("CATALOG_DEPARTMENTS_CACHE_TTL_SECONDS", 600)) * time.Second,
		CatalogDepartmentsStaleTTL:     time.Duration(getEnvInt("CATALOG_DEPARTMENTS_STALE_TTL_SECONDS", 86400)) * time.Second,
		SQSQueueURL:                    os.Getenv("SQS_QUEUE_URL"),
		CatalogSQSQueueURL:             os.Getenv("CATALOG_SQS_QUEUE_URL"),
		AWSRegion:                      getEnv("AWS_REGION", "us-east-1"),
		AWSEndpointURL:                 os.Getenv("AWS_ENDPOINT_URL"),
		Environment:                    getEnv("ENVIRONMENT", "production"),
		DocsEnabled:                    getEnv("DOCS_ENABLED", "false") == "true",
		DocsAuthToken:                  os.Getenv("DOCS_AUTH_TOKEN"),
		ProcessedEventsCleanupInterval: time.Hour,
	}

	if cfg.CatalogServiceBaseURL == "" {
		return config{}, fmt.Errorf("CATALOG_SERVICE_BASE_URL is required")
	}
	if cfg.SQSQueueURL == "" {
		return config{}, fmt.Errorf("SQS_QUEUE_URL is required")
	}
	if cfg.CatalogSQSQueueURL == "" {
		return config{}, fmt.Errorf("CATALOG_SQS_QUEUE_URL is required")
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
