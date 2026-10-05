package http

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// auditGroupMappingWrite fires a best-effort AL-5 write in a detached
// goroutine so Audit Log latency or unavailability never delays the response.
// A nil auditClient is a no-op (tests, or when AUDIT_LOG_BASE_URL is unset).
func (h *handlers) auditGroupMappingWrite(ctx context.Context, tenantID uuid.UUID, entryType, actorID string, groupNames []string) {
	if h.auditClient == nil {
		return
	}
	occurredAt := time.Now()
	detached := context.WithoutCancel(ctx)
	go func() {
		auditCtx, cancel := context.WithTimeout(detached, 5*time.Second)
		defer cancel()
		if err := h.auditClient.WriteGroupMappingEntry(auditCtx, tenantID, entryType, actorID, groupNames, occurredAt); err != nil {
			h.logger.WarnContext(detached, "audit log write failed (best-effort, not retried)",
				"entry_type", entryType, "error", err.Error())
		}
	}()
}

func deptRoleGroupNames(mappings []domain.GroupDeptRoleMapping) []string {
	names := make([]string, len(mappings))
	for i, m := range mappings {
		names[i] = m.KeycloakGroupName
	}
	return names
}

// getDeptRoleMappings implements GM-1.
//
// @Summary      List department-role mappings
// @Description  Returns every group→role_code mapping configured for the tenant. Never returns null — an empty tenant gets an empty array.
// @Tags         department-roles
// @Security     BearerAuth
// @Produce      json
// @Param        id  path      string  true  "Tenant ID (UUID)"
// @Success      200  {object}  DeptRoleMappingListResponse
// @Failure      400  {object}  gincommon.ErrorResponse
// @Failure      401  {object}  gincommon.ErrorResponse
// @Failure      403  {object}  gincommon.ErrorResponse
// @Failure      500  {object}  gincommon.ErrorResponse
// @Failure      503  {object}  gincommon.ErrorResponse  "db_unavailable — Postgres connectivity/resource failure"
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
// @Failure      400  {object}  gincommon.ErrorResponse
// @Failure      401  {object}  gincommon.ErrorResponse
// @Failure      403  {object}  gincommon.ErrorResponse
// @Failure      415  {object}  gincommon.ErrorResponse  "unsupported_media_type — Content-Type must be application/json"
// @Failure      500  {object}  gincommon.ErrorResponse
// @Failure      503  {object}  gincommon.ErrorResponse  "db_unavailable — Postgres connectivity/resource failure"
// @Failure      409  {object}  gincommon.ErrorResponse  "mapping_conflict — a concurrent write to this tenant's mappings is in progress; retry"
// @Router       /api/v1/tenants/{id}/group-mappings/department-roles [put]
func (h *handlers) putDeptRoleMappings(c *gin.Context) {
	tenantID, ok := parseTenantID(c)
	if !ok {
		return
	}

	var req DeptRoleMappingListRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondInvalidRequest(c)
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

	actor := actorFrom(c)
	result, err := h.svc.ReplaceDeptRoleMappings(c.Request.Context(), tenantID, actor, desired)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, DeptRoleMappingListResponse{Mappings: toDeptRoleMappingDTOs(result)})
	h.auditGroupMappingWrite(c.Request.Context(), tenantID, "config.group_mapping.department_roles.changed", actor.UserID, deptRoleGroupNames(desired))
}
