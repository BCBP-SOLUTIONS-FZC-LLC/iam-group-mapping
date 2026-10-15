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
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// Client implements port.CatalogClient over HTTP.
type Client struct {
	baseURL    string
	httpClient *http.Client
	cache      port.Cache
	metrics    port.MetricsRecorder
	logger     observability.SlogStyleLogger
	tracer     observability.Tracer

	// fetches collapses concurrent Catalog fetches (a cold cache under a
	// burst of GM-4 writes) into one request.
	fetches singleflight.Group
	// lastRefresh (unix nanos) rate-limits the refetch-on-rejection path in
	// ValidateDepartments to one per minRefetchInterval.
	lastRefresh atomic.Int64
	// lastHealthy (unix nanos) is the last successful fetch as seen by Ping;
	// any failed fetch zeroes it, so readiness reports a Catalog outage (or
	// a 401/403 auth break) on the next probe instead of up to
	// pingFreshness later.
	lastHealthy atomic.Int64
}

// minRefetchInterval bounds how often a cached rejection may trigger a
// fresh Catalog listing. Without it, every sequential GM-4 carrying a
// genuinely unknown department — a UI retry loop, or a caller probing IDs —
// would cost one full department listing against the Catalog Service.
const minRefetchInterval = 30 * time.Second

// maxResponseBytes bounds the CAT-I1 response body decoded into memory, so
// a misbehaving Catalog Service cannot exhaust this process's heap.
const maxResponseBytes = 8 << 20

var _ port.CatalogClient = (*Client)(nil)

// NewClient builds a Client. If httpClient is nil, a client with a 5s
// timeout is used. logger is the shared gincommon-backed Logger built
// once in main() — see service.NewGroupMappingService's doc comment.
func NewClient(baseURL string, httpClient *http.Client, cache port.Cache, metrics port.MetricsRecorder, logger port.Logger, tracer observability.Tracer) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: httpClient,
		cache:      cache,
		metrics:    metrics,
		logger:     observability.NewSlogStyleLogger(logger),
		tracer:     tracer,
	}
}

func (c *Client) closeBody(ctx context.Context, resp *http.Response) {
	if err := resp.Body.Close(); err != nil {
		c.logger.WarnContext(ctx, "failed to close catalog service response body", "error", err.Error())
	}
}

// internalDepartmentsPath is CAT-I1 (Catalog Service LLD §7.1): mesh-only
// by role check + NetworkPolicy, NOT by a distinct URL namespace — it
// keeps the same /api/v1 prefix as every other route in that service
// (CAT-D8).
const internalDepartmentsPath = "/api/v1/internal/departments"

// setInternalHeaders authenticates as the reserved iam-system principal,
// which CAT-I1's RequireSystemRole middleware checks for — the mesh-only
// boundary is authorization + NetworkPolicy, not the URL shape. Catalog
// Service's IdentityBridgeMiddleware requires a well-formed UUID in
// x-tenant-id on every route; CAT-I1 is a global (cross-tenant) endpoint
// so it never uses the value in business logic, but the header is
// mandatory. The caller's own tenant ID is forwarded when present in ctx
// (stored by the HTTP adapter's callerTenantIDToContext middleware,
// CAT-GAP-008 fix); uuid.Nil is the fallback for paths without a request
// context (e.g. Ping from readyz before any tenant request has been handled,
// or test contexts that bypass the middleware stack).
func setInternalHeaders(ctx context.Context, req *http.Request) {
	tenantID := uuid.Nil
	if tid, err := uuid.Parse(observability.CallerTenantIDFromContext(ctx)); err == nil {
		tenantID = tid
	}
	req.Header.Set("x-user-id", "iam-system")
	req.Header.Set("x-tenant-id", tenantID.String())
	req.Header.Set("x-tenant-roles", "iam-system")
}

// injectTraceContext writes what platform-gincommon's PropagateHeaders
// would, from a context.Context instead of a *gin.Context: the W3C
// traceparent (and baggage, if any), so the client-side span started by
// fetchDepartments links to the Catalog Service's own server-side span, and
// the caller's x-request-id, so the two services' logs correlate. httpClient
// has no otelhttp.Transport, so this is done explicitly. A refresh shared by
// several callers (singleflight) carries the first caller's ID.
func injectTraceContext(ctx context.Context, req *http.Request) {
	observability.InjectTraceContext(ctx, req.Header)
	observability.InjectRequestID(ctx, req.Header)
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

func (c *Client) fetchDepartments(ctx context.Context) (_ []domain.DepartmentValidity, err error) {
	ctx, span := c.tracer.Start(ctx, "CatalogClient.fetchDepartments")
	defer span.End()

	start := time.Now()
	defer func() { c.metrics.RecordCatalogRequest(time.Since(start).Seconds(), err == nil) }()

	req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+internalDepartmentsPath, http.NoBody)
	if reqErr != nil {
		return nil, fmt.Errorf("catalogclient: build request: %w", reqErr)
	}
	setInternalHeaders(ctx, req)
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
	if err = json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&out); err != nil {
		return nil, fmt.Errorf("catalogclient: decode response: %w", err)
	}

	result := make([]domain.DepartmentValidity, len(out.Departments))
	for i, d := range out.Departments {
		result[i] = domain.DepartmentValidity{ID: d.ID, Code: d.Code, Name: d.Name, Active: d.IsActive}
	}
	return result, nil
}

// departments returns the full department list, preferring the warm cache
// and falling back to the Catalog Service on a miss. The only case that
// returns an error is a cold cache combined with an unreachable/erroring
// Catalog Service — exactly the condition the service layer maps to
// domain.ErrCatalogUnavailable (HTTP 503). fromCache reports whether the
// list came from the cache (and so may be up to 600s old).
func (c *Client) departments(ctx context.Context) (departments []domain.DepartmentValidity, fromCache bool, err error) {
	if cached, hit, cacheErr := c.cache.GetDepartments(ctx); cacheErr != nil {
		c.logger.WarnContext(ctx, "departments cache read failed, falling back to catalog service", "error", cacheErr.Error())
	} else if hit {
		c.metrics.RecordCacheHit(port.CacheKeyDepartments, true)
		return cached, true, nil
	}
	c.metrics.RecordCacheHit(port.CacheKeyDepartments, false)

	fetched, err := c.refresh(ctx)
	return fetched, false, err
}

// refresh fetches the department list from the Catalog Service (collapsing
// concurrent callers into one request) and repopulates the cache. The
// shared fetch runs on a context detached from any one caller's
// cancellation, so one canceled request cannot fail the others waiting on
// it; the HTTP client's own timeout still bounds it.
func (c *Client) refresh(ctx context.Context) ([]domain.DepartmentValidity, error) {
	ch := c.fetches.DoChan("departments", func() (any, error) {
		fetchCtx := context.WithoutCancel(ctx)
		fetched, err := c.fetchDepartments(fetchCtx)
		if err != nil {
			c.lastHealthy.Store(0)
			return nil, err
		}
		now := time.Now().UnixNano()
		c.lastRefresh.Store(now)
		c.lastHealthy.Store(now)
		if err := c.cache.SetDepartments(fetchCtx, fetched); err != nil {
			c.logger.WarnContext(fetchCtx, "departments cache population failed", "error", err.Error())
		}
		return fetched, nil
	})
	// A caller whose own request is canceled stops waiting immediately;
	// the shared fetch carries on for the others.
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("catalogclient: %w", ctx.Err())
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		departments, _ := res.Val.([]domain.DepartmentValidity) //nolint:errcheck // the callback only ever returns this type
		return departments, nil
	}
}

// refetchAllowed reports whether a cached rejection may trigger a refetch
// now (see minRefetchInterval).
func (c *Client) refetchAllowed() bool {
	last := c.lastRefresh.Load()
	return last == 0 || time.Since(time.Unix(0, last)) >= minRefetchInterval
}

// ValidateDepartments implements port.CatalogClient. department_id is a
// cross-*service* reference to the Catalog Service's departments(id)
// (LLD §4.2.3) — validated by UUID, not by a human-readable code.
//
// When a cached list rejects any ID, the list is refetched once before
// answering: a department created in the Catalog within the last 600s is
// otherwise absent from the cache and would be rejected with a false 422.
// If that refetch fails, the cached verdict stands. Refetches are limited to
// one per minRefetchInterval.
func (c *Client) ValidateDepartments(ctx context.Context, departmentIDs []uuid.UUID) ([]uuid.UUID, error) {
	ctx, span := c.tracer.Start(ctx, "CatalogClient.ValidateDepartments")
	defer span.End()

	departments, fromCache, err := c.departments(ctx)
	if err != nil {
		return nil, err
	}

	invalid := invalidDepartments(departments, departmentIDs)
	if len(invalid) > 0 && fromCache && c.refetchAllowed() {
		fresh, refreshErr := c.refresh(ctx)
		if refreshErr != nil {
			c.logger.WarnContext(ctx, "catalog refetch after cache rejection failed, using cached department list", "error", refreshErr.Error())
			return invalid, nil
		}
		invalid = invalidDepartments(fresh, departmentIDs)
	}
	return invalid, nil
}

func invalidDepartments(departments []domain.DepartmentValidity, departmentIDs []uuid.UUID) []uuid.UUID {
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
	return invalid
}

// pingFreshness is how long a successful department fetch vouches for the
// Catalog Service in Ping — the gm:departments TTL (600s), i.e. as long as
// GM-4 could validate from that fetch's cached list anyway.
const pingFreshness = 10 * time.Minute

// Ping implements port.CatalogClient, for use by readiness probes. It
// reports whether GM-4 can validate departments right now, via the same
// fetch path GM-4 uses: a successful fetch within pingFreshness answers
// without any I/O; otherwise it refreshes (which also warms
// gm:departments). Any non-200 — including 401/403, an auth
// misconfiguration under which every GM-4 write would fail — or an
// undecodable body is unhealthy. It used to GET the full listing (up to
// 8 MiB) on every check, discard the body, and treat every status below 500
// as healthy.
func (c *Client) Ping(ctx context.Context) error {
	if last := c.lastHealthy.Load(); last != 0 && time.Since(time.Unix(0, last)) < pingFreshness {
		return nil
	}
	if _, err := c.refresh(ctx); err != nil {
		return fmt.Errorf("catalogclient: ping failed: %w", err)
	}
	return nil
}
