package catalogclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// rolesMaxResponseBytes bounds the CAT-I3 response body.
const rolesMaxResponseBytes = 4 << 20

// rolesAPITimeout is the per-request timeout for CAT-I3 calls.
const rolesAPITimeout = 5 * time.Second

// RolesClient implements port.RolesCatalogClient against the Catalog / Admin
// Config service's internal roles API (CAT-I3). It uses the gm:roles cache
// (port.Cache) as a 600 s cache-aside layer, the same pattern as the
// department client. All logs, metrics, and traces go through platform-gincommon.
type RolesClient struct {
	baseURL    string
	httpClient *http.Client
	cache      port.Cache
	metrics    *observability.Metrics
	logger     observability.SlogStyleLogger
	tracer     observability.Tracer
}

var _ port.RolesCatalogClient = (*RolesClient)(nil)

// NewRolesClient builds a RolesClient. If httpClient is nil, a client with a
// 5 s timeout is used. metrics and logger may be nil (nop in that case).
func NewRolesClient(
	baseURL string,
	httpClient *http.Client,
	cache port.Cache,
	metrics *observability.Metrics,
	logger port.Logger,
	tracer observability.Tracer,
) *RolesClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: rolesAPITimeout}
	}
	if tracer == nil {
		tracer = observability.NoopTracer()
	}
	return &RolesClient{
		baseURL:    baseURL,
		httpClient: httpClient,
		cache:      cache,
		metrics:    metrics,
		logger:     observability.NewSlogStyleLogger(logger),
		tracer:     tracer,
	}
}

// catalogRoleResponse is the wire shape from CAT-I3.
type catalogRoleResponse struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	DisplayName  string  `json:"display_name"`
	TenantID     *string `json:"tenant_id"`
	RequiresMFA  bool    `json:"requires_mfa"`
	IsActive     bool    `json:"is_active"`
	IsAssignable bool    `json:"is_assignable"`
}

type catalogRolesListResponse struct {
	Roles []catalogRoleResponse `json:"roles"`
}

// fetchFromCatalog calls CAT-I3 and returns the roles list. It records
// latency via iam_group_mapping_roles_catalog_request_seconds and injects
// the W3C trace context header on the outbound request.
func (c *RolesClient) fetchFromCatalog(ctx context.Context, tenantID uuid.UUID) ([]domain.CatalogRole, error) {
	ctx, span := c.tracer.Start(ctx, "RolesClient.fetchFromCatalog")
	defer span.End()

	url := fmt.Sprintf("%s/api/v1/internal/roles?tenant_id=%s", c.baseURL, tenantID.String())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		observability.RecordSpanError(ctx, err, "build_request")
		return nil, fmt.Errorf("roles catalog: build request: %w", err)
	}
	req.Header.Set("x-tenant-roles", "iam-system")
	observability.InjectTraceContext(ctx, req.Header)

	start := time.Now()
	resp, err := c.httpClient.Do(req)
	elapsed := time.Since(start).Seconds()

	if err != nil {
		c.metrics.RecordRolesCatalogRequest(elapsed, false)
		observability.RecordSpanError(ctx, err, "http_error")
		c.logger.WarnContext(ctx, "roles catalog: HTTP request failed",
			"url", url,
			"error", err.Error(),
		)
		return nil, fmt.Errorf("roles catalog: GET %s: %w", url, err)
	}
	defer resp.Body.Close() //nolint:errcheck // closing response body; error irrelevant after body fully read

	if resp.StatusCode != http.StatusOK {
		c.metrics.RecordRolesCatalogRequest(elapsed, false)
		statusErr := fmt.Errorf("roles catalog: GET %s returned %d", url, resp.StatusCode)
		observability.RecordSpanError(ctx, statusErr, "bad_status")
		c.logger.WarnContext(ctx, "roles catalog: unexpected status",
			"url", url,
			"status_code", resp.StatusCode,
		)
		return nil, statusErr
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, rolesMaxResponseBytes))
	if err != nil {
		c.metrics.RecordRolesCatalogRequest(elapsed, false)
		observability.RecordSpanError(ctx, err, "read_body")
		return nil, fmt.Errorf("roles catalog: read body: %w", err)
	}

	var list catalogRolesListResponse
	if err := json.Unmarshal(body, &list); err != nil {
		c.metrics.RecordRolesCatalogRequest(elapsed, false)
		observability.RecordSpanError(ctx, err, "decode_body")
		return nil, fmt.Errorf("roles catalog: decode body: %w", err)
	}

	c.metrics.RecordRolesCatalogRequest(elapsed, true)

	roles := make([]domain.CatalogRole, 0, len(list.Roles))
	for _, r := range list.Roles {
		id, err := uuid.Parse(r.ID)
		if err != nil {
			continue
		}
		cr := domain.CatalogRole{
			ID:           id,
			Name:         r.Name,
			DisplayName:  r.DisplayName,
			RequiresMFA:  r.RequiresMFA,
			IsActive:     r.IsActive,
			IsAssignable: r.IsAssignable,
		}
		if r.TenantID != nil {
			tid, err := uuid.Parse(*r.TenantID)
			if err == nil {
				cr.TenantID = &tid
			}
		}
		roles = append(roles, cr)
	}

	c.logger.DebugContext(ctx, "roles catalog: fetched roles from CAT-I3",
		observability.LogFieldTenantID, tenantID.String(),
		"roles_count", len(roles),
		"elapsed_ms", int(elapsed*1000),
	)
	return roles, nil
}

// GetRoles returns the cached role list for tenantID, fetching from CAT-I3 on miss.
// Records cache hit/miss via iam_group_mapping_cache_requests_total{key="gm:roles"}.
func (c *RolesClient) GetRoles(ctx context.Context, tenantID uuid.UUID) ([]domain.CatalogRole, error) {
	ctx, span := c.tracer.Start(ctx, "RolesClient.GetRoles")
	defer span.End()

	cached, hit, err := c.cache.GetRoles(ctx, tenantID)
	if err != nil {
		c.logger.WarnContext(ctx, "roles catalog: gm:roles cache read failed, falling back to CAT-I3",
			observability.LogFieldTenantID, tenantID.String(),
			"error", err.Error(),
		)
		// fall through to live fetch
	}
	// Use port.CacheKeyRoles (not observability.CacheKeyRoles directly) so
	// outbound adapters don't bypass the port layer's cache-key vocabulary.
	c.metrics.RecordCacheHit(port.CacheKeyRoles, err == nil && hit)
	if err == nil && hit {
		c.logger.DebugContext(ctx, "roles catalog: gm:roles cache hit",
			observability.LogFieldTenantID, tenantID.String(),
			"roles_count", len(cached),
		)
		return cached, nil
	}

	roles, fetchErr := c.fetchFromCatalog(ctx, tenantID)
	if fetchErr != nil {
		observability.RecordSpanError(ctx, fetchErr, "fetch_error")
		return nil, fetchErr
	}

	// Best-effort cache population — a failure self-heals on the next request.
	if setErr := c.cache.SetRoles(ctx, tenantID, roles); setErr != nil {
		c.logger.WarnContext(ctx, "roles catalog: gm:roles cache write failed — self-heals on next fetch",
			observability.LogFieldTenantID, tenantID.String(),
			"error", setErr.Error(),
		)
	}
	return roles, nil
}

// ValidateRoles checks each roleID against the roles list for tenantID.
// Returns invalid role IDs (not found or inactive) and non-assignable role IDs
// (e.g. the member role). Records a trace span for the full validation.
func (c *RolesClient) ValidateRoles(ctx context.Context, tenantID uuid.UUID, roleIDs []uuid.UUID) (invalid, nonAssignable []uuid.UUID, err error) {
	ctx, span := c.tracer.Start(ctx, "RolesClient.ValidateRoles")
	defer span.End()

	if len(roleIDs) == 0 {
		return nil, nil, nil
	}

	roles, err := c.GetRoles(ctx, tenantID)
	if err != nil {
		observability.RecordSpanError(ctx, err, "get_roles_error")
		return nil, nil, fmt.Errorf("roles catalog: validate: %w", err)
	}

	byID := make(map[uuid.UUID]domain.CatalogRole, len(roles))
	for _, r := range roles {
		byID[r.ID] = r
	}

	for _, id := range roleIDs {
		r, found := byID[id]
		if !found || !r.IsActive {
			invalid = append(invalid, id)
			continue
		}
		if !r.IsAssignable {
			nonAssignable = append(nonAssignable, id)
		}
	}

	if len(invalid) > 0 || len(nonAssignable) > 0 {
		c.logger.InfoContext(ctx, "roles catalog: validation found invalid or non-assignable roles",
			observability.LogFieldTenantID, tenantID.String(),
			"invalid_count", len(invalid),
			"non_assignable_count", len(nonAssignable),
		)
	}
	return invalid, nonAssignable, nil
}

// RoleNameByID returns the role_name for a given role_id from the gm:roles
// cache. Returns an empty string when the role is not found — the caller
// decides how to handle a missing name.
func (c *RolesClient) RoleNameByID(ctx context.Context, tenantID, roleID uuid.UUID) (string, error) {
	ctx, span := c.tracer.Start(ctx, "RolesClient.RoleNameByID")
	defer span.End()

	roles, err := c.GetRoles(ctx, tenantID)
	if err != nil {
		observability.RecordSpanError(ctx, err, "get_roles_error")
		return "", err
	}
	for _, r := range roles {
		if r.ID == roleID {
			return r.Name, nil
		}
	}
	c.logger.DebugContext(ctx, "roles catalog: role_id not found in gm:roles — name not enriched",
		observability.LogFieldTenantID, tenantID.String(),
		"role_id", roleID.String(),
	)
	return "", nil
}
