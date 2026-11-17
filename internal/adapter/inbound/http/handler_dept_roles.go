package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// getDeptRoleMappings implements GM-1.
//
// @Summary      List department-role mappings
// @Description  Returns every group→role_code mapping configured for the tenant. Never returns null — an empty tenant gets an empty array.
// @Tags         department-roles
// @Security     BearerAuth
// @Produce      json
// @Param        id  path      string  true  "Tenant ID (UUID)"
// @Success      200  {object}  DeptRoleMappingListResponse
// @Failure      400  {object}  ProblemResponse  "INVALID_REQUEST — tenant id is not a valid UUID"
// @Failure      401  {object}  ProblemResponse
// @Failure      403  {object}  ProblemResponse
// @Failure      500  {object}  ProblemResponse
// @Failure      503  {object}  ProblemResponse  "DB_UNAVAILABLE — Postgres connectivity/resource failure"
// @Router       /api/v1/tenants/{id}/group-mappings/department-roles [get]
func (h *handlers) getDeptRoleMappings(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	mappings, err := h.svc.GetDeptRoleMappings(c.Request.Context(), tenantID)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, DeptRoleMappingListResponse{Mappings: toDeptRoleMappingDTOs(mappings)})
}

// putDeptRoleMappings implements GM-2: full-replacement reconcile.
//
// @Summary      Replace department-role mappings
// @Description  Full-replacement reconcile: the request body is the complete desired state for this tenant. Retains unchanged rows, inserts new ones, deletes removed ones — atomically, transactionally, and idempotently.
// @Tags         department-roles
// @Security     BearerAuth
// @Accept       json
// @Produce      json
// @Param        id    path      string                       true  "Tenant ID (UUID)"
// @Param        body  body      DeptRoleMappingListRequest  true  "Complete desired set of department-role mappings"
// @Success      200  {object}  DeptRoleMappingListResponse
// @Failure      400  {object}  ProblemResponse  "VALIDATION_FAILED (malformed/empty body or missing field) or INVALID_REQUEST (tenant id or field value invalid)"
// @Failure      413  {object}  ProblemResponse  "PAYLOAD_TOO_LARGE — request body over 1 MiB"
// @Failure      401  {object}  ProblemResponse
// @Failure      403  {object}  ProblemResponse
// @Failure      415  {object}  ProblemResponse  "UNSUPPORTED_MEDIA_TYPE — Content-Type must be application/json"
// @Failure      500  {object}  ProblemResponse
// @Failure      503  {object}  ProblemResponse  "DB_UNAVAILABLE — Postgres connectivity/resource failure"
// @Failure      409  {object}  ProblemResponse  "MAPPING_CONFLICT — a concurrent write to this tenant's mappings is in progress; retry"
// @Router       /api/v1/tenants/{id}/group-mappings/department-roles [put]
func (h *handlers) putDeptRoleMappings(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	var req DeptRoleMappingListRequest
	if !bindJSON(c, &req) {
		return
	}

	desired := make([]domain.GroupDeptRoleMapping, 0, len(req.Mappings))
	for _, in := range req.Mappings {
		m, err := fromDeptRoleMappingInput(in)
		if err != nil {
			h.respondDomainError(c, err)
			return
		}
		desired = append(desired, m)
	}

	if err := checkNoDuplicateDeptRoleKeys(desired); err != nil {
		h.respondDomainError(c, err)
		return
	}

	actor, ok := writeActor(c)
	if !ok {
		return
	}
	result, err := h.svc.ReplaceDeptRoleMappings(c.Request.Context(), tenantID, actor, desired)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, DeptRoleMappingListResponse{Mappings: toDeptRoleMappingDTOs(result)})
}
