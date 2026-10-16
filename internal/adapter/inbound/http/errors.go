package http

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/problem"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// statusClientClosedRequest is the non-standard 499 status reported for a
// request its client canceled.
const statusClientClosedRequest = 499

// errClientClosedType is the problem type for non-standard 499 responses.
var errClientClosedType = problem.MustType("iam-group-mapping", "client-closed-request", "Client Closed Request", statusClientClosedRequest, "CLIENT_CLOSED_REQUEST")

// respondError writes an RFC 9457 problem response for the given domain code.
func respondError(c *gin.Context, status int, code string) {
	gincommon.AbortWithProblem(c, domainProblem(status, code))
}

// domainProblem maps an HTTP status and domain error code to a *problem.Error.
func domainProblem(status int, code string) *problem.Error {
	switch status {
	case http.StatusBadRequest:
		return problem.NewBadRequestError(code)
	case http.StatusUnauthorized:
		return problem.NewUnauthorizedError(code)
	case http.StatusForbidden:
		return problem.NewForbiddenError(code)
	case http.StatusNotFound:
		return problem.NewNotFoundError(code)
	case http.StatusMethodNotAllowed:
		return problem.NewError(problem.TypeMethodNotAllowed, code)
	case http.StatusUnsupportedMediaType:
		return problem.NewError(problem.TypeUnsupportedMediaType, code)
	case http.StatusConflict:
		return problem.NewConflictError(code)
	case http.StatusUnprocessableEntity:
		return problem.NewBusinessRuleError(code)
	case http.StatusServiceUnavailable:
		return problem.NewServiceUnavailableError(code)
	case statusClientClosedRequest:
		return problem.NewError(errClientClosedType, code)
	default:
		return problem.NewInternalError(errors.New(code))
	}
}

// respondDomainError translates a domain.Error's code into the correct
// HTTP status and writes the standard error envelope. Errors with no
// recognized domain code (i.e. an unexpected infrastructure failure) are
// treated as internal_server_error, never leaking implementation detail to
// the caller — but the cause is logged (with trace_id) and recorded on the
// request span, since the response body deliberately carries none of it.
// 503s are logged at warn for the same reason: the envelope only says
// which dependency was down, not why.
func (h *handlers) respondDomainError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	// The client went away (disconnect, or an upstream caller canceling its
	// own GM-I1 call): nobody reads this response, and it is not a server
	// failure — so no 500, no ERROR log, no failed span (logged at INFO so a
	// latency-driven surge of caller give-ups stays visible; the
	// GroupMappingResolutionCanceledHigh alert watches the rate). 499 (the nginx
	// "client closed request" convention) keeps it out of the 5xx
	// error-rate SLOs while still being visible in platform_http_requests_total.
	// Checked before the domain code, since a canceled query can surface
	// wrapped as db_unavailable.
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		h.logger.InfoContext(ctx, "request canceled by client", "route", c.FullPath())
		respondError(c, statusClientClosedRequest, "client_closed_request")
		return
	}
	code, ok := domain.CodeOf(err)
	// A request whose own deadline expired outside the repository layer
	// (e.g. while waiting on the Catalog Service) is a timeout, not a bug.
	if !ok && errors.Is(err, context.DeadlineExceeded) {
		code, ok = domain.ErrCodeTimeout, true
	}
	if !ok {
		observability.RecordSpanError(ctx, err, "internal_server_error")
		h.logger.ErrorContext(ctx, "request failed with an unclassified error", "route", c.FullPath(), "error", err.Error())
		gincommon.AbortWithProblem(c, problem.NewInternalError(err))
		return
	}

	status := http.StatusInternalServerError
	switch code {
	case domain.ErrCodeInvalidRole, domain.ErrCodeInvalidRequest:
		status = http.StatusBadRequest
	case domain.ErrCodeDepartmentNotInCatalog:
		status = http.StatusUnprocessableEntity
	case domain.ErrCodeConflict:
		status = http.StatusConflict
		h.logger.InfoContext(ctx, "request rejected: concurrent write", "route", c.FullPath(), "code", code, "cause", causeOf(err))
	case domain.ErrCodeRoleAssignmentDenied:
		status = http.StatusForbidden
	case domain.ErrCodeCatalogUnavailable, domain.ErrCodeDBUnavailable, domain.ErrCodeTimeout:
		status = http.StatusServiceUnavailable
		// gincommon's platform_http_request_timeouts_total counts only a
		// timeout no handler answered; this handler always answers, so the
		// service counts its own (GroupMappingRequestTimeouts).
		if code == domain.ErrCodeTimeout {
			h.metrics.RecordRequestTimeout(c.FullPath())
		}
		h.logger.WarnContext(ctx, "request failed: dependency unavailable or timed out", "route", c.FullPath(), "code", code, "cause", causeOf(err))
	}
	respondError(c, status, code)
}

// causeOf renders the underlying cause of a classified error for logs (the
// SQLSTATE-bearing pg error behind db_unavailable, say), falling back to the
// error itself. Repository errors never embed group names or other tenant
// configuration, so this is safe to log.
func causeOf(err error) string {
	var de *domain.Error
	if errors.As(err, &de) && de.Cause != nil {
		return de.Cause.Error()
	}
	return err.Error()
}

func respondInvalidRequest(c *gin.Context) {
	respondError(c, http.StatusBadRequest, domain.ErrCodeInvalidRequest)
}
