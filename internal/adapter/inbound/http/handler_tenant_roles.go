package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

func tenantRoleGroupNames(mappings []domain.GroupTenantRoleMapping) []string {
	names := make([]string, len(mappings))
	for i, m := range mappings {
		names[i] = m.KeycloakGroupName
	}
	return names
}

// putTenantRoleMappings implements GM-5: full-replacement reconcile.
// role_code == "member" is rejected with 400 INVALID_ROLE.
//
// @Summary      Replace tenant-role mappings
// @Description  Full-replacement reconcile, atomic and idempotent. role_code must not be "member" — every tenant member already holds it implicitly, so assigning it via a group mapping is rejected with INVALID_ROLE.
// @Tags         tenant-roles
// @Security     BearerAuth
// @Accept       json
// @Produce      json
// @Param        id    path      string                         true  "Tenant ID (UUID)"
// @Param        body  body      TenantRoleMappingListRequest  true  "Complete desired set of tenant-role mappings"
// @Success      200  {object}  TenantRoleMappingListResponse
// @Failure      400  {object}  ProblemResponse  "INVALID_ROLE (role_code=member), VALIDATION_FAILED (malformed/empty body or missing field) or INVALID_REQUEST"
// @Failure      413  {object}  ProblemResponse  "PAYLOAD_TOO_LARGE — request body over 1 MiB"
// @Failure      401  {object}  ProblemResponse
// @Failure      403  {object}  ProblemResponse  "FORBIDDEN (caller lacks tenant_admin/tenant_owner, or another tenant) or ROLE_ASSIGNMENT_FORBIDDEN (a non-owner added, changed, or removed a tenant_owner mapping)"
// @Failure      415  {object}  ProblemResponse  "UNSUPPORTED_MEDIA_TYPE — Content-Type must be application/json"
// @Failure      500  {object}  ProblemResponse
// @Failure      503  {object}  ProblemResponse  "DB_UNAVAILABLE — Postgres connectivity/resource failure"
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

	actor := actorFrom(c)
	result, err := h.svc.ReplaceTenantRoleMappings(c.Request.Context(), tenantID, actor, desired)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, TenantRoleMappingListResponse{Mappings: toTenantRoleMappingDTOs(result)})
	h.auditGroupMappingWrite(c.Request.Context(), tenantID, "config.group_mapping.tenant_roles.changed", actor.UserID, tenantRoleGroupNames(desired))
}

// getTenantRoleMappings implements GM-6.
//
// @Summary      List tenant-role mappings
// @Description  Returns every group→tenant_role mapping configured for the tenant. Never returns null.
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
