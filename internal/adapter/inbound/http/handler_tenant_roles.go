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
// role_code == "member" is rejected with 400 invalid_role.
//
// @Summary      Replace tenant-role mappings
// @Description  Full-replacement reconcile, atomic and idempotent. role_code must not be "member" — every tenant member already holds it implicitly, so assigning it via a group mapping is rejected with invalid_role.
// @Tags         tenant-roles
// @Security     BearerAuth
// @Accept       json
// @Produce      json
// @Param        id    path      string                         true  "Tenant ID (UUID)"
// @Param        body  body      TenantRoleMappingListRequest  true  "Complete desired set of tenant-role mappings"
// @Success      200  {object}  TenantRoleMappingListResponse
// @Failure      400  {object}  gincommon.ErrorResponse  "invalid_role (role_code=member) or invalid_request"
// @Failure      401  {object}  gincommon.ErrorResponse
// @Failure      403  {object}  gincommon.ErrorResponse  "forbidden (caller lacks tenant_admin/tenant_owner, or another tenant) or role_assignment_forbidden (a non-owner added, changed, or removed a tenant_owner mapping)"
// @Failure      415  {object}  gincommon.ErrorResponse  "unsupported_media_type — Content-Type must be application/json"
// @Failure      500  {object}  gincommon.ErrorResponse
// @Failure      503  {object}  gincommon.ErrorResponse  "db_unavailable — Postgres connectivity/resource failure"
// @Failure      409  {object}  gincommon.ErrorResponse  "mapping_conflict — a concurrent write to this tenant's mappings is in progress; retry"
// @Router       /api/v1/tenants/{id}/group-mappings/tenant-roles [put]
func (h *handlers) putTenantRoleMappings(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	var req TenantRoleMappingListRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondInvalidRequest(c)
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
// @Failure      400  {object}  gincommon.ErrorResponse
// @Failure      401  {object}  gincommon.ErrorResponse
// @Failure      403  {object}  gincommon.ErrorResponse
// @Failure      500  {object}  gincommon.ErrorResponse
// @Failure      503  {object}  gincommon.ErrorResponse  "db_unavailable — Postgres connectivity/resource failure"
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
