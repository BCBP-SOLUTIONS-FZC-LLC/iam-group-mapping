package http

import (
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
)

type handlers struct {
	svc    port.GroupMappingService
	tracer trace.Tracer
}

// parseTenantID extracts and validates the ":id" path parameter shared by
// every route in this adapter. On failure it writes the invalid_request
// envelope itself and returns ok == false, so callers can just `return`.
func parseTenantID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondInvalidRequest(c)
		return uuid.UUID{}, false
	}
	return id, true
}
