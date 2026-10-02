package http

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// resolveGroups implements GM-I1: internal, mTLS-only JIT group
// resolution. No JWT/role check is performed here — access is restricted
// at the mesh/network layer — but tenant isolation is still fully enforced
// by PostgreSQL Row-Level Security using the tenant id from the path.
//
// @Summary      Resolve IdP groups to configured mappings (internal)
// @Description  mTLS-only, no JWT validation. Given a set of IdP group names, returns every configured mapping across all three tables whose keycloak_group_name matches one of them (case-insensitively). Pure read with no side effects; unlike the tenant-admin read endpoints, this never reads from or populates gm:mappings:{tenant}:local — every call is a live read. All three response arrays are always present, never null.
// @Tags         resolution
// @Accept       json
// @Produce      json
// @Param        id    path      string                    true  "Tenant ID (UUID)"
// @Param        body  body      GroupResolutionRequest  true  "IdP group names from the caller's token/claims"
// @Success      200  {object}  GroupResolutionResponse
// @Failure      400  {object}  gincommon.ErrorResponse
// @Failure      415  {object}  gincommon.ErrorResponse  "unsupported_media_type — Content-Type must be application/json"
// @Failure      500  {object}  gincommon.ErrorResponse
// @Failure      503  {object}  gincommon.ErrorResponse  "db_unavailable — Postgres connectivity/resource failure"
// @Router       /internal/tenants/{id}/group-resolution [post]
func (h *handlers) resolveGroups(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	var req GroupResolutionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondInvalidRequest(c)
		return
	}

	result, err := h.svc.ResolveGroups(c.Request.Context(), tenantID, req.Groups)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}

	c.JSON(http.StatusOK, GroupResolutionResponse{
		DeptMappings:       toDeptMappingDTOs(result.DeptMappings),
		DeptRoleMappings:   toDeptRoleMappingDTOs(result.DeptRoleMappings),
		TenantRoleMappings: toTenantRoleMappingDTOs(result.TenantRoleMappings),
	})
}
