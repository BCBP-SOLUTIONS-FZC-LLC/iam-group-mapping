package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// deptMappingGroupNames returns a deduplicated slice of group names from
// mappings. A group can appear more than once in a GM-4 desired set (mapped
// to multiple departments), so deduplication is required to avoid reporting
// the same group multiple times in the audit entry metadata.
func deptMappingGroupNames(mappings []domain.GroupDeptMapping) []string {
	seen := make(map[string]struct{}, len(mappings))
	names := make([]string, 0, len(mappings))
	for _, m := range mappings {
		if _, ok := seen[m.KeycloakGroupName]; !ok {
			seen[m.KeycloakGroupName] = struct{}{}
			names = append(names, m.KeycloakGroupName)
		}
	}
	return names
}

// getDeptMappings implements GM-3.
//
// @Summary      List department mappings
// @Description  Returns every group→department mapping configured for the tenant. Never returns null.
// @Tags         departments
// @Security     BearerAuth
// @Produce      json
// @Param        id  path      string  true  "Tenant ID (UUID)"
// @Success      200  {object}  DeptMappingListResponse
// @Failure      400  {object}  ProblemResponse  "INVALID_REQUEST — tenant id is not a valid UUID"
// @Failure      401  {object}  ProblemResponse
// @Failure      403  {object}  ProblemResponse
// @Failure      500  {object}  ProblemResponse
// @Failure      503  {object}  ProblemResponse  "DB_UNAVAILABLE — Postgres connectivity/resource failure"
// @Router       /api/v1/tenants/{id}/group-mappings/departments [get]
func (h *handlers) getDeptMappings(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	mappings, err := h.svc.GetDeptMappings(c.Request.Context(), tenantID)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, DeptMappingListResponse{Mappings: toDeptMappingDTOs(mappings)})
}

// putDeptMappings implements GM-4: full-replacement reconcile, with every
// referenced department validated against the Catalog Service.
//
// @Summary      Replace department mappings
// @Description  Full-replacement reconcile, atomic and idempotent. Every referenced department is validated against the Catalog Service (cache-aside, 600s TTL) before any write — see the 422/503 responses.
// @Tags         departments
// @Security     BearerAuth
// @Accept       json
// @Produce      json
// @Param        id    path      string                   true  "Tenant ID (UUID)"
// @Param        body  body      DeptMappingListRequest  true  "Complete desired set of department mappings"
// @Success      200  {object}  DeptMappingListResponse
// @Failure      400  {object}  ProblemResponse  "VALIDATION_FAILED (malformed/empty body or missing field) or INVALID_REQUEST (tenant id or field value invalid)"
// @Failure      413  {object}  ProblemResponse  "PAYLOAD_TOO_LARGE — request body over 1 MiB"
// @Failure      401  {object}  ProblemResponse
// @Failure      403  {object}  ProblemResponse
// @Failure      415  {object}  ProblemResponse  "UNSUPPORTED_MEDIA_TYPE — Content-Type must be application/json"
// @Failure      422  {object}  ProblemResponse  "DEPARTMENT_NOT_IN_CATALOG — the department does not exist or is inactive"
// @Failure      503  {object}  ProblemResponse  "CATALOG_SERVICE_UNAVAILABLE or DB_UNAVAILABLE"
// @Failure      500  {object}  ProblemResponse
// @Failure      409  {object}  ProblemResponse  "MAPPING_CONFLICT — a concurrent write to this tenant's mappings is in progress; retry"
// @Router       /api/v1/tenants/{id}/group-mappings/departments [put]
func (h *handlers) putDeptMappings(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	var req DeptMappingListRequest
	if !bindJSON(c, &req) {
		return
	}

	desired := make([]domain.GroupDeptMapping, 0, len(req.Mappings))
	for _, in := range req.Mappings {
		m, err := fromDeptMappingInput(in)
		if err != nil {
			h.respondDomainError(c, err)
			return
		}
		desired = append(desired, m)
	}

	if err := checkNoDuplicateDeptKeys(desired); err != nil {
		h.respondDomainError(c, err)
		return
	}

	actor := actorFrom(c)
	result, err := h.svc.ReplaceDeptMappings(c.Request.Context(), tenantID, actor, desired)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, DeptMappingListResponse{Mappings: toDeptMappingDTOs(result)})
	h.auditGroupMappingWrite(c.Request.Context(), tenantID, "config.group_mapping.departments.changed", actor.UserID, deptMappingGroupNames(desired))
}
