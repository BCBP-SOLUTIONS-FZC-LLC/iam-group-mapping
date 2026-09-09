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
	ErrCodeInternal               = "internal_server_error"
)

// Error is a domain-level error carrying a stable machine-readable code, so
// outer layers (HTTP handlers) can translate it to the correct status code
// and response body without inspecting error strings.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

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
