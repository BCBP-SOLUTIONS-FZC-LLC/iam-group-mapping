// Package catalogclient implements internal/core/port.CatalogClient
// against the organization's internal Catalog Service, applying the
// Cache-Aside pattern for its department list (gm:departments, 600s TTL,
// owned by internal/adapter/outbound/valkey). It is consulted only by GM-4
// (department mapping) writes.
package catalogclient

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// Client implements port.CatalogClient over HTTP.
type Client struct {
	baseURL    string
	httpClient *http.Client
	cache      port.Cache
	logger     *slog.Logger
	tracer     trace.Tracer
}

var _ port.CatalogClient = (*Client)(nil)

// NewClient builds a Client. If httpClient is nil, a client with a 5s
// timeout is used.
func NewClient(baseURL string, httpClient *http.Client, cache port.Cache, logger *slog.Logger, tracer trace.Tracer) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: httpClient,
		cache:      cache,
		logger:     logger,
		tracer:     tracer,
	}
}

func (c *Client) closeBody(ctx context.Context, resp *http.Response) {
	if err := resp.Body.Close(); err != nil {
		c.logger.WarnContext(ctx, "failed to close catalog service response body", slog.String("error", err.Error()))
	}
}

type departmentDTO struct {
	Code   string `json:"code"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

func (c *Client) fetchDepartments(ctx context.Context) ([]domain.DepartmentValidity, error) {
	ctx, span := c.tracer.Start(ctx, "CatalogClient.fetchDepartments")
	defer span.End()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/departments", http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("catalogclient: build request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("catalogclient: request failed: %w", err)
	}
	defer c.closeBody(ctx, resp)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("catalogclient: unexpected status %d", resp.StatusCode)
	}

	var dtos []departmentDTO
	if err := json.NewDecoder(resp.Body).Decode(&dtos); err != nil {
		return nil, fmt.Errorf("catalogclient: decode response: %w", err)
	}

	result := make([]domain.DepartmentValidity, len(dtos))
	for i, d := range dtos {
		result[i] = domain.DepartmentValidity{Code: d.Code, Name: d.Name, Active: d.Active}
	}
	return result, nil
}

// departments returns the full department list, preferring the warm cache
// and falling back to the Catalog Service on a miss. The only case that
// returns an error is a cold cache combined with an unreachable/erroring
// Catalog Service — exactly the condition the service layer maps to
// domain.ErrCatalogUnavailable (HTTP 503).
func (c *Client) departments(ctx context.Context) ([]domain.DepartmentValidity, error) {
	if cached, hit, err := c.cache.GetDepartments(ctx); err != nil {
		c.logger.WarnContext(ctx, "departments cache read failed, falling back to catalog service", slog.String("error", err.Error()))
	} else if hit {
		return cached, nil
	}

	fetched, err := c.fetchDepartments(ctx)
	if err != nil {
		return nil, err
	}

	if err := c.cache.SetDepartments(ctx, fetched); err != nil {
		c.logger.WarnContext(ctx, "departments cache population failed", slog.String("error", err.Error()))
	}
	return fetched, nil
}

// ValidateDepartments implements port.CatalogClient.
func (c *Client) ValidateDepartments(ctx context.Context, codes []string) ([]string, error) {
	ctx, span := c.tracer.Start(ctx, "CatalogClient.ValidateDepartments")
	defer span.End()

	departments, err := c.departments(ctx)
	if err != nil {
		return nil, err
	}

	activeByCode := make(map[string]bool, len(departments))
	for _, d := range departments {
		activeByCode[d.Code] = d.Active
	}

	var invalid []string
	for _, code := range codes {
		if !activeByCode[code] {
			invalid = append(invalid, code)
		}
	}
	return invalid, nil
}

// Ping implements port.CatalogClient, for use by readiness probes.
func (c *Client) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/departments", http.NoBody)
	if err != nil {
		return fmt.Errorf("catalogclient: build ping request: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("catalogclient: ping failed: %w", err)
	}
	defer c.closeBody(ctx, resp)

	if resp.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("catalogclient: ping returned status %d", resp.StatusCode)
	}
	return nil
}
