// Package domain holds the core entities, enums, validation rules, and the
// generic full-replacement reconcile algorithm for
// group-mapping-jit-config. It has no dependency on any other layer of
// this service.
package domain

import "errors"

// Error codes shared with the HTTP error envelope (see LLD "ERRORS" section).
// The HTTP adapter maps these directly to response bodies; they are not an
// implementation detail of any single layer.
const (
	ErrCodeInvalidRole            = "invalid_role"
	ErrCodeInvalidRequest         = "invalid_request"
	ErrCodeDepartmentNotInCatalog = "department_not_in_catalog"
	ErrCodeCatalogUnavailable     = "catalog_service_unavailable"
	ErrCodeDBUnavailable          = "db_unavailable"
	ErrCodeConflict               = "mapping_conflict"
	ErrCodeRoleAssignmentDenied   = "role_assignment_forbidden"
	ErrCodeTimeout                = "request_timeout"
	ErrCodeInternal               = "internal_server_error"
)

// Error is a domain-level error carrying a stable machine-readable code, so
// outer layers (HTTP handlers) can translate it to the correct status code
// and response body without inspecting error strings.
//
// Cause, when set, is the underlying infrastructure error the domain error
// classifies (e.g. the *pgconn.PgError behind db_unavailable). It is
// reachable via errors.Unwrap for logging, but Error() never includes it,
// and the HTTP envelope never returns it.
type Error struct {
	Code    string
	Message string
	Cause   error
}

func (e *Error) Error() string { return e.Message }

// Unwrap exposes Cause to errors.Is / errors.As / errors.Unwrap.
func (e *Error) Unwrap() error { return e.Cause }

// WithCause returns a copy of a domain error carrying cause, so a shared
// classification (code + message) can keep the specific failure for logs.
func WithCause(code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, Cause: cause}
}

// IsClientError reports whether err is a domain error the caller caused or
// can resolve by retrying (the 4xx family), as opposed to a server-side
// failure. Metrics use it to keep client outcomes out of error-rate SLOs.
func IsClientError(err error) bool {
	code, ok := CodeOf(err)
	if !ok {
		return false
	}
	switch code {
	case ErrCodeInvalidRole, ErrCodeInvalidRequest, ErrCodeDepartmentNotInCatalog, ErrCodeConflict, ErrCodeRoleAssignmentDenied:
		return true
	default:
		return false
	}
}

// NewError constructs a domain Error with the given code and message.
func NewError(code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// CodeOf extracts the domain error code from err, if any. It walks the error
// chain via errors.As, so wrapped domain errors are still recognized.
func CodeOf(err error) (string, bool) {
	var de *Error
	if errors.As(err, &de) {
		return de.Code, true
	}
	return "", false
}

var (
	// ErrInvalidRequest is a generic validation failure with no more
	// specific code.
	ErrInvalidRequest = NewError(ErrCodeInvalidRequest, "invalid request")
	// ErrInvalidRole is returned specifically when a tenant-role mapping
	// attempts to assign the implicit "member" role via a group mapping.
	ErrInvalidRole = NewError(ErrCodeInvalidRole, `role_code "member" cannot be assigned via a group mapping`)
	// ErrRoleAssignmentForbidden is returned when a caller without
	// tenant_owner tries to add, change, or remove a group mapping to
	// tenant_owner (see CanManageOwnerMappings). HTTP maps it to 403.
	ErrRoleAssignmentForbidden = NewError(ErrCodeRoleAssignmentDenied, "only a tenant_owner may grant, change, or remove tenant_owner group mappings")
	// ErrDepartmentNotInCatalog is returned when a department referenced by
	// a department mapping does not exist, or is not active, in the
	// Catalog Service.
	ErrDepartmentNotInCatalog = NewError(ErrCodeDepartmentNotInCatalog, "department does not exist or is not active in the catalog")
	// ErrCatalogUnavailable is returned when the Catalog Service cannot be
	// reached and the local department cache is cold.
	ErrCatalogUnavailable = NewError(ErrCodeCatalogUnavailable, "catalog service is unavailable")
	// ErrDBUnavailable is returned when Postgres is unreachable or reports
	// a connectivity/resource SQLSTATE (classes 08/53/57/58) or the pool
	// is closed. HTTP maps this to 503, matching iam-org-membership and
	// iam-realm-provisioner.
	ErrDBUnavailable = NewError(ErrCodeDBUnavailable, "database unavailable")
)
