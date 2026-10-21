package http

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/problem"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// statusClientClosedRequest is the non-standard 499 status reported for a
// request its client canceled.
const statusClientClosedRequest = 499

// problemDomain is this service's RFC 9457 error domain: every business
// type below renders as https://errors…/iam-group-mapping/{name}.
const problemDomain = "iam-group-mapping"

// up converts a domain error code (lowercase snake_case, see domain.ErrCode*)
// to the UPPER_SNAKE_CASE errorCode problem.MustType requires, so the wire
// errorCode and the domain code are the same identifier.
func up(code string) string { return strings.ToUpper(code) }

// Business problem types — one per domain.ErrCode* (LLD "ERRORS" section),
// registered once via problem.MustType. Status is fixed per code; the
// errorCode a client branches on is the domain code uppercased.
// Cross-cutting errors (unauthorized, forbidden, not found, method not
// allowed, unsupported media type, validation failed, internal error) use the
// platform types in pkg/problem instead.
var (
	typeInvalidRequest            = problem.MustType(problemDomain, "invalid-request", "Invalid Request", http.StatusBadRequest, up(domain.ErrCodeInvalidRequest))
	typeInvalidRole               = problem.MustType(problemDomain, "invalid-role", "Invalid Role", http.StatusBadRequest, up(domain.ErrCodeInvalidRole))
	typeRoleAssignmentForbidden   = problem.MustType(problemDomain, "role-assignment-forbidden", "Role Assignment Forbidden", http.StatusForbidden, up(domain.ErrCodeRoleAssignmentDenied))
	typeMappingConflict           = problem.MustType(problemDomain, "mapping-conflict", "Mapping Conflict", http.StatusConflict, up(domain.ErrCodeConflict))
	typeDepartmentNotInCatalog    = problem.MustType(problemDomain, "department-not-in-catalog", "Department Not In Catalog", http.StatusUnprocessableEntity, up(domain.ErrCodeDepartmentNotInCatalog))
	typeCatalogServiceUnavailable = problem.MustType(problemDomain, "catalog-service-unavailable", "Catalog Service Unavailable", http.StatusServiceUnavailable, up(domain.ErrCodeCatalogUnavailable))
	typeDBUnavailable             = problem.MustType(problemDomain, "db-unavailable", "Database Unavailable", http.StatusServiceUnavailable, up(domain.ErrCodeDBUnavailable))
	typeRequestTimeout            = problem.MustType(problemDomain, "request-timeout", "Request Timeout", http.StatusServiceUnavailable, up(domain.ErrCodeTimeout))
	typeClientClosedRequest       = problem.MustType(problemDomain, "client-closed-request", "Client Closed Request", statusClientClosedRequest, "CLIENT_CLOSED_REQUEST")
)

// domainTypes maps each domain.ErrCode* to its registered problem type. A
// code absent from this map (domain.ErrCodeInternal, or an unknown code) is
// a 500 internal-error with no detail.
var domainTypes = map[string]problem.Type{
	domain.ErrCodeInvalidRequest:         typeInvalidRequest,
	domain.ErrCodeInvalidRole:            typeInvalidRole,
	domain.ErrCodeRoleAssignmentDenied:   typeRoleAssignmentForbidden,
	domain.ErrCodeConflict:               typeMappingConflict,
	domain.ErrCodeDepartmentNotInCatalog: typeDepartmentNotInCatalog,
	domain.ErrCodeCatalogUnavailable:     typeCatalogServiceUnavailable,
	domain.ErrCodeDBUnavailable:          typeDBUnavailable,
	domain.ErrCodeTimeout:                typeRequestTimeout,
}

// respondDomainError renders a domain.Error as its registered problem type
// (domainTypes: fixed status, UPPER_SNAKE errorCode, the error's message as
// detail). Errors with no mapped domain code (an unexpected infrastructure
// failure, or domain.ErrCodeInternal) are a 500 INTERNAL_ERROR, never
// leaking implementation detail to the caller — but the cause is logged (with trace_id) and recorded on the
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
		gincommon.AbortWithProblem(c, problem.NewError(typeClientClosedRequest, "The client closed the request before the server responded."))
		return
	}
	code, ok := domain.CodeOf(err)
	// A request whose own deadline expired outside the repository layer
	// (e.g. while waiting on the Catalog Service) is a timeout, not a bug.
	if !ok && errors.Is(err, context.DeadlineExceeded) {
		code, ok = domain.ErrCodeTimeout, true
	}
	t, known := domainTypes[code]
	if !ok || !known {
		observability.RecordSpanError(ctx, err, "internal_server_error")
		h.logger.ErrorContext(ctx, "request failed with an unclassified error", "route", c.FullPath(), "code", code, "error", err.Error())
		gincommon.AbortWithProblem(c, problem.NewInternalError(err))
		return
	}
	switch t.Status {
	case http.StatusConflict:
		h.logger.InfoContext(ctx, "request rejected: concurrent write", "route", c.FullPath(), "code", code, "cause", causeOf(err))
	case http.StatusServiceUnavailable:
		// gincommon's platform_http_request_timeouts_total counts only a
		// timeout no handler answered; this handler always answers, so the
		// service counts its own (GroupMappingRequestTimeouts).
		if code == domain.ErrCodeTimeout {
			h.metrics.RecordRequestTimeout(c.FullPath())
		}
		h.logger.WarnContext(ctx, "request failed: dependency unavailable or timed out", "route", c.FullPath(), "code", code, "cause", causeOf(err))
	}
	gincommon.AbortWithProblem(c, problem.NewError(t, detailOf(err, t)))
}

// detailOf is the problem detail for a classified domain error: the
// domain.Error's own message (a fixed or validation sentence the service
// wrote, never infrastructure error text — that stays in Cause), else the
// type's title.
func detailOf(err error, t problem.Type) string {
	var de *domain.Error
	if errors.As(err, &de) && de.Message != "" {
		return de.Message
	}
	return t.Title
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

// respondInvalidRequest writes the 400 INVALID_REQUEST problem with detail.
func respondInvalidRequest(c *gin.Context, detail string) {
	gincommon.AbortWithProblem(c, problem.NewError(typeInvalidRequest, detail))
}

// bindJSON binds the JSON request body into obj via gincommon.ShouldBindJSON.
// On failure it writes the platform binding problem — 400 VALIDATION_FAILED
// (validationErrors per invalid field, or a fixed detail for an empty or
// malformed body), or 413 PAYLOAD_TOO_LARGE for a body over maxBodyBytes —
// and returns false, so callers can just `return`.
func bindJSON(c *gin.Context, obj any) bool {
	if err := gincommon.ShouldBindJSON(c, obj); err != nil {
		gincommon.AbortWithProblem(c, err)
		return false
	}
	return true
}
