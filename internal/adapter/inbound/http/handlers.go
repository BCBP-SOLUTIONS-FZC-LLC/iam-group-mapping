package http

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// auditWorkerCap is the maximum number of in-flight AL-5 goroutines.
// When the cap is reached, the audit write is dropped (logged as a warning)
// rather than accumulating an unbounded number of blocked goroutines during
// an AL-5 outage.
const auditWorkerCap = 50

type handlers struct {
	svc         port.GroupMappingService
	tracer      observability.Tracer
	logger      observability.SlogStyleLogger
	metrics     *observability.Metrics
	auditClient port.AuditLogClient
	auditSem    chan struct{} // buffered semaphore, nil when auditClient is nil
}

// actorFrom builds the domain.Actor for a write from the gateway-verified
// RequestContext. requireRoles has already rejected requests without one,
// so the zero Actor (no roles, so no owner rights) is only a defensive
// fallback.
func actorFrom(c *gin.Context) domain.Actor {
	rc, ok := gincommon.RequestContext(c)
	if !ok {
		return domain.Actor{}
	}
	return domain.Actor{UserID: rc.UserID, Roles: rc.Roles}
}

// parseTenantID extracts and validates the ":id" path parameter shared by
// every route in this adapter. On failure it writes the 400 INVALID_REQUEST
// problem itself and returns ok == false, so callers can just `return`.
func parseTenantID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondInvalidRequest(c, "tenant id must be a valid UUID")
		return uuid.UUID{}, false
	}
	return id, true
}
