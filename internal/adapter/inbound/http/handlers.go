package http

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

type handlers struct {
	svc     port.GroupMappingService
	tracer  observability.Tracer
	logger  observability.SlogStyleLogger
	metrics *observability.Metrics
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

// writeActor is actorFrom for a write (GM-2/4/5), which records an audit
// entry whose actor is the caller: a missing, nil or non-UUID x-user-id is
// refused (401) before the transaction. Otherwise platform-audit would skip
// the invalid entry and the change would commit unaudited (PA-INV-3).
func writeActor(c *gin.Context) (domain.Actor, bool) {
	actor := actorFrom(c)
	id, err := uuid.Parse(actor.UserID)
	if err != nil || id == uuid.Nil {
		gincommon.AbortWithProblem(c, errNoIdentity())
		return domain.Actor{}, false
	}
	return actor, true
}
