package http

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/trace"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/gincommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// respondError writes the standard gincommon.ErrorResponse envelope,
// populating trace_id from the active OTel span (started by otelgin, see
// router.go) and request_id from the value requestIDMiddleware stored on
// this request. Real gincommon exposes ErrorResponse as a wire-format type
// only — no standalone writer function — so this repo owns the writer, the
// way iam-user-profile's own newErrorResponse does.
func respondError(c *gin.Context, status int, code string) {
	traceID := ""
	if span := trace.SpanContextFromContext(c.Request.Context()); span.HasTraceID() {
		traceID = span.TraceID().String()
	}

	c.AbortWithStatusJSON(status, gincommon.ErrorResponse{
		Error:     code,
		Status:    status,
		TraceID:   traceID,
		RequestID: c.GetString(requestIDContextKey),
	})
}

// respondDomainError translates a domain.Error's code into the correct
// HTTP status and writes the standard error envelope. Errors with no
// recognized domain code (i.e. an unexpected infrastructure failure) are
// treated as internal_server_error, never leaking implementation detail.
func respondDomainError(c *gin.Context, err error) {
	code, ok := domain.CodeOf(err)
	if !ok {
		respondError(c, http.StatusInternalServerError, domain.ErrCodeInternal)
		return
	}

	status := http.StatusInternalServerError
	switch code {
	case domain.ErrCodeInvalidRole, domain.ErrCodeInvalidRequest:
		status = http.StatusBadRequest
	case domain.ErrCodeDepartmentNotInCatalog:
		status = http.StatusUnprocessableEntity
	case domain.ErrCodeCatalogUnavailable:
		status = http.StatusServiceUnavailable
	}
	respondError(c, status, code)
}

func respondInvalidRequest(c *gin.Context) {
	respondError(c, http.StatusBadRequest, domain.ErrCodeInvalidRequest)
}
