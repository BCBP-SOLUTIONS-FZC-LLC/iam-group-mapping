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
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
)

// Client implements port.CatalogClient over HTTP.
type Client struct {
	baseURL    string
	httpClient *http.Client
	cache      port.Cache
	metrics    port.MetricsRecorder
	logger     port.SlogStyleLogger
	tracer     trace.Tracer
}

var _ port.CatalogClient = (*Client)(nil)

// NewClient builds a Client. If httpClient is nil, a client with a 5s
// timeout is used. logger is the shared gincommon-backed Logger built
// once in main() — see service.NewGroupMappingService's doc comment.
func NewClient(baseURL string, httpClient *http.Client, cache port.Cache, metrics port.MetricsRecorder, logger port.Logger, tracer trace.Tracer) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: httpClient,
		cache:      cache,
		metrics:    metrics,
		logger:     port.NewSlogStyleLogger(logger),
		tracer:     tracer,
	}
}

func (c *Client) closeBody(ctx context.Context, resp *http.Response) {
	if err := resp.Body.Close(); err != nil {
		c.logger.WarnContext(ctx, "failed to close catalog service response body", "error", err.Error())
	}
}

// catalogAPIVersion is the catalog-admin API version this client targets.
// Bump to "v2" here (and update catalog-admin to serve /api/v2/...) when a
// breaking schema change requires a coordinated deploy.
const catalogAPIVersion = "v1"

// internalDepartmentsPath is CAT-I1 (Catalog Service LLD §7.1): mesh-only
// by role check + NetworkPolicy, NOT by a distinct URL namespace — it
// keeps the same /api/v1 prefix as every other route in that service
// (CAT-D8).
const internalDepartmentsPath = "/api/" + catalogAPIVersion + "/internal/departments"

// setInternalHeaders authenticates as the reserved iam-system principal,
// which CAT-I1's RequireSystemRole middleware checks for — the mesh-only
// boundary is authorization + NetworkPolicy, not the URL shape. Catalog
// Service's IdentityBridgeMiddleware requires lowercase x-user-id/
// x-tenant-roles headers and a well-formed UUID in x-tenant-id — that
// service has no tenant concept, but its identity-bridge middleware still
// requires a well-formed UUID in x-tenant-id; uuid.Nil is the placeholder
// value, ignored server-side.
func setInternalHeaders(req *http.Request) {
	req.Header.Set("x-user-id", "iam-system")
	req.Header.Set("x-tenant-id", uuid.Nil.String())
	req.Header.Set("x-tenant-roles", "iam-system")
}

// injectTraceContext writes the W3C traceparent (and baggage, if any) from
// ctx onto req's headers, so the client-side span started by fetchDepartments
// actually links to the Catalog Service's own server-side span instead of
// producing two disconnected traces. httpClient has no otelhttp.Transport, so
// this has to be done explicitly — the same mechanism
// platform-gincommon's PropagateHeaders uses, adapted here since this call
// site has no *gin.Context to read identity headers back from.
func injectTraceContext(ctx context.Context, req *http.Request) {
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))
}

type departmentDTO struct {
	ID       uuid.UUID `json:"id"`
	Code     string    `json:"code"`
	Name     string    `json:"name"`
	IsActive bool      `json:"is_active"`
}

// internalDepartmentsResponse mirrors CAT-I1's bulk-read response shape
// verbatim (Catalog Service LLD §7.1): a wrapped list, not a bare array.
type internalDepartmentsResponse struct {
	Departments []departmentDTO `json:"departments"`
	AsOf        string          `json:"as_of"`
}

func (c *Client) fetchDepartments(ctx context.Context) ([]domain.DepartmentValidity, error) {
	ctx, span := c.tracer.Start(ctx, "CatalogClient.fetchDepartments")
	defer span.End()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+internalDepartmentsPath, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("catalogclient: build request: %w", err)
	}
	setInternalHeaders(req)
	injectTraceContext(ctx, req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("catalogclient: request failed: %w", err)
	}
	defer c.closeBody(ctx, resp)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("catalogclient: unexpected status %d", resp.StatusCode)
	}

	var out internalDepartmentsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("catalogclient: decode response: %w", err)
	}

	result := make([]domain.DepartmentValidity, len(out.Departments))
	for i, d := range out.Departments {
		result[i] = domain.DepartmentValidity{ID: d.ID, Code: d.Code, Name: d.Name, Active: d.IsActive}
	}
	return result, nil
}

// departments returns the full department list, preferring the warm cache
// and falling back to the Catalog Service on a miss.
//
// Gap-18: cache propagation delay — a department retirement (is_active=false)
// takes up to ~10 min to be reflected here:
//   - Catalog Service's own cat:departments TTL: 60s
//   - This service's gm:departments TTL:         600s
//   - Total worst case:                          ~660s (~11 min)
//
// This is accepted (CAT-D7) — retirements are rare planned operator actions.
// Operators should wait ~11 min before assuming a retirement is enforced in
// GM-4 validation.
//
// Gap-16: on a cache miss + live-call failure, the 24h stale-if-error key
// (gm:departments:stale) is served instead of failing the write outright.
func (c *Client) departments(ctx context.Context) ([]domain.DepartmentValidity, error) {
	if cached, hit, err := c.cache.GetDepartments(ctx); err != nil {
		c.logger.WarnContext(ctx, "departments cache read failed, falling back to catalog service", "error", err.Error())
	} else if hit {
		c.metrics.RecordCacheHit(port.CacheKeyDepartments, true)
		return cached, nil
	}
	c.metrics.RecordCacheHit(port.CacheKeyDepartments, false)

	fetched, err := c.fetchDepartments(ctx)
	if err != nil {
		// Gap-16: primary cache missed AND live call failed — try stale fallback.
		if stale, hit, serr := c.cache.GetDepartmentsStale(ctx); serr == nil && hit {
			c.logger.WarnContext(ctx, "catalog service unreachable — serving stale gm:departments (up to 24h old)",
				"live_error", err.Error())
			return stale, nil
		}
		return nil, err
	}

	// Populate both primary (600s) and stale (24h) keys on every successful fetch.
	if err := c.cache.SetDepartments(ctx, fetched); err != nil {
		c.logger.WarnContext(ctx, "departments cache population failed", "error", err.Error())
	}
	if err := c.cache.SetDepartmentsStale(ctx, fetched); err != nil {
		c.logger.WarnContext(ctx, "departments stale cache population failed", "error", err.Error())
	}
	return fetched, nil
}

// ValidateDepartments implements port.CatalogClient. department_id is a
// cross-*service* reference to the Catalog Service's departments(id)
// (LLD §4.2.3) — validated by UUID, not by a human-readable code.
func (c *Client) ValidateDepartments(ctx context.Context, departmentIDs []uuid.UUID) ([]uuid.UUID, error) {
	ctx, span := c.tracer.Start(ctx, "CatalogClient.ValidateDepartments")
	defer span.End()

	departments, err := c.departments(ctx)
	if err != nil {
		return nil, err
	}

	activeByID := make(map[uuid.UUID]bool, len(departments))
	for _, d := range departments {
		activeByID[d.ID] = d.Active
	}

	var invalid []uuid.UUID
	for _, id := range departmentIDs {
		if !activeByID[id] {
			invalid = append(invalid, id)
		}
	}
	return invalid, nil
}

// Ping implements port.CatalogClient, for use by readiness probes.
func (c *Client) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+internalDepartmentsPath, http.NoBody)
	if err != nil {
		return fmt.Errorf("catalogclient: build ping request: %w", err)
	}
	setInternalHeaders(req)
	injectTraceContext(ctx, req)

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
