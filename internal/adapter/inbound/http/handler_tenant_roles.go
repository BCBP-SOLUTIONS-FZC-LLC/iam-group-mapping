package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// putTenantRoleMappings implements GM-5: full-replacement reconcile.
// ADR-0009: request body carries role_id (UUID from Catalog) instead of role_code enum.
// The member role UUID is always rejected with INVALID_ROLE.
//
// @Summary      Replace tenant-role mappings
// @Description  Full-replacement reconcile, atomic and idempotent. ADR-0009: each mapping carries role_id (UUID from the Catalog roles feed, GET /api/v1/internal/roles) instead of a fixed role_code enum. The member role UUID is rejected (INVALID_ROLE, 400). A non-owner adding, changing, or removing a tenant_owner mapping is rejected (ROLE_ASSIGNMENT_FORBIDDEN, 403). A catalog outage during role validation returns 503 CATALOG_SERVICE_UNAVAILABLE.
// @Tags         tenant-roles
// @Security     BearerAuth
// @Accept       json
// @Produce      json
// @Param        id    path      string                         true  "Tenant ID (UUID)"
// @Param        body  body      TenantRoleMappingListRequest  true  "Complete desired set of tenant-role mappings (role_id UUIDs from Catalog)"
// @Success      200  {object}  TenantRoleMappingListResponse
// @Failure      400  {object}  ProblemResponse  "INVALID_ROLE (role_id resolves to member role), VALIDATION_FAILED (malformed/empty body or missing field) or INVALID_REQUEST (unknown or inactive role_id)"
// @Failure      413  {object}  ProblemResponse  "PAYLOAD_TOO_LARGE — request body over 1 MiB"
// @Failure      401  {object}  ProblemResponse
// @Failure      403  {object}  ProblemResponse  "FORBIDDEN (caller lacks tenant_admin/tenant_owner, or another tenant) or ROLE_ASSIGNMENT_FORBIDDEN (a non-owner added, changed, or removed a tenant_owner mapping)"
// @Failure      415  {object}  ProblemResponse  "UNSUPPORTED_MEDIA_TYPE — Content-Type must be application/json"
// @Failure      500  {object}  ProblemResponse
// @Failure      503  {object}  ProblemResponse  "DB_UNAVAILABLE — Postgres connectivity/resource failure, or CATALOG_SERVICE_UNAVAILABLE — Catalog unreachable and gm:roles cache cold"
// @Failure      409  {object}  ProblemResponse  "MAPPING_CONFLICT — a concurrent write to this tenant's mappings is in progress; retry"
// @Router       /api/v1/tenants/{id}/group-mappings/tenant-roles [put]
func (h *handlers) putTenantRoleMappings(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	var req TenantRoleMappingListRequest
	if !bindJSON(c, &req) {
		return
	}

	desired := make([]domain.GroupTenantRoleMapping, 0, len(req.Mappings))
	for _, in := range req.Mappings {
		m, err := fromTenantRoleMappingInput(in)
		if err != nil {
			h.respondDomainError(c, err)
			return
		}
		desired = append(desired, m)
	}

	if err := checkNoDuplicateTenantRoleKeys(desired); err != nil {
		h.respondDomainError(c, err)
		return
	}

	actor, ok := writeActor(c)
	if !ok {
		return
	}
	result, err := h.svc.ReplaceTenantRoleMappings(c.Request.Context(), tenantID, actor, desired)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, TenantRoleMappingListResponse{Mappings: toTenantRoleMappingDTOs(result)})
}

// getTenantRoleMappings implements GM-6.
//
// @Summary      List tenant-role mappings
// @Description  Returns every group→role_id mapping configured for the tenant. ADR-0009: each item carries role_id (UUID), role_name, and role_display_name resolved from the Catalog roles feed. Never returns null.
// @Tags         tenant-roles
// @Security     BearerAuth
// @Produce      json
// @Param        id  path      string  true  "Tenant ID (UUID)"
// @Success      200  {object}  TenantRoleMappingListResponse
// @Failure      400  {object}  ProblemResponse  "INVALID_REQUEST — tenant id is not a valid UUID"
// @Failure      401  {object}  ProblemResponse
// @Failure      403  {object}  ProblemResponse
// @Failure      500  {object}  ProblemResponse
// @Failure      503  {object}  ProblemResponse  "DB_UNAVAILABLE — Postgres connectivity/resource failure"
// @Router       /api/v1/tenants/{id}/group-mappings/tenant-roles [get]
func (h *handlers) getTenantRoleMappings(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	mappings, err := h.svc.GetTenantRoleMappings(c.Request.Context(), tenantID)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, TenantRoleMappingListResponse{Mappings: toTenantRoleMappingDTOs(mappings)})
}
