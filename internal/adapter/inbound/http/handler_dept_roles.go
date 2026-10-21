package http

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// auditGroupMappingWrite fires a best-effort AL-5 write in a detached
// goroutine so Audit Log latency or unavailability never delays the response.
// A nil auditClient is a no-op (tests, or when AUDIT_LOG_BASE_URL is unset).
func (h *handlers) auditGroupMappingWrite(ctx context.Context, tenantID uuid.UUID, entryType, actorID string, groupNames []string) {
	if h.auditClient == nil {
		return
	}
	// Validate actorID is a UUID before sending to AL-5. Non-UUID identities
	// (e.g. service accounts like "iam-system") would be rejected by AL-5's
	// ProtectedMiddlewares with a 4xx, permanently losing the audit entry.
	if _, err := uuid.Parse(actorID); err != nil {
		h.logger.WarnContext(ctx, "audit write skipped — actorID is not a UUID",
			"entry_type", entryType, "actor_id", actorID)
		if h.metrics != nil {
			h.metrics.RecordAuditWriteFailure(entryType)
		}
		return
	}

	// Enforce a concurrency cap so a sustained AL-5 outage cannot accumulate
	// unbounded goroutines. Audit writes are best-effort; dropping is safe.
	select {
	case h.auditSem <- struct{}{}:
	default:
		h.logger.WarnContext(ctx, "audit write dropped — AL-5 goroutine cap reached",
			"entry_type", entryType)
		if h.metrics != nil {
			h.metrics.RecordAuditWriteFailure(entryType)
		}
		return
	}

	occurredAt := time.Now()
	// Capture propagation headers synchronously while the handler's OTel span
	// is still active — the goroutine may be scheduled after span.End().
	propHeaders := make(http.Header)
	observability.InjectTraceContext(ctx, propHeaders)
	observability.InjectRequestID(ctx, propHeaders)
	detached := context.WithoutCancel(ctx)
	go func() {
		defer func() { <-h.auditSem }()
		// No context deadline: http.Client.Timeout (from AUDIT_LOG_TIMEOUT,
		// default 5s) already bounds the request.
		if err := h.auditClient.WriteGroupMappingEntry(detached, tenantID, entryType, actorID, groupNames, occurredAt, propHeaders); err != nil {
			h.logger.WarnContext(detached, "audit log write failed (best-effort, not retried)",
				"entry_type", entryType, "error", err.Error())
			if h.metrics != nil {
				h.metrics.RecordAuditWriteFailure(entryType)
			}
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

	actor := actorFrom(c)
	result, err := h.svc.ReplaceDeptRoleMappings(c.Request.Context(), tenantID, actor, desired)
	if err != nil {
		h.respondDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, DeptRoleMappingListResponse{Mappings: toDeptRoleMappingDTOs(result)})
	h.auditGroupMappingWrite(c.Request.Context(), tenantID, "config.group_mapping.department_roles.changed", actor.UserID, deptRoleGroupNames(desired))
}
