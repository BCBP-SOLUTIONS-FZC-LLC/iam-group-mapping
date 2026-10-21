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
// @Failure      400  {object}  ProblemResponse  "VALIDATION_FAILED (malformed/empty body or missing field) or INVALID_REQUEST (tenant id or field value invalid)"
// @Failure      413  {object}  ProblemResponse  "PAYLOAD_TOO_LARGE — request body over 1 MiB"
// @Failure      415  {object}  ProblemResponse  "UNSUPPORTED_MEDIA_TYPE — Content-Type must be application/json"
// @Failure      500  {object}  ProblemResponse
// @Failure      503  {object}  ProblemResponse  "DB_UNAVAILABLE — Postgres connectivity/resource failure"
// @Router       /internal/tenants/{id}/group-resolution [post]
func (h *handlers) resolveGroups(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	var req GroupResolutionRequest
	if !bindJSON(c, &req) {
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
