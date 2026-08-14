package gincommon

import (
	"context"
	"slices"
)

// RequestContext carries the identity and tracing metadata that every
// downstream layer (service, repository, cache, catalog client) needs for
// structured logging, tracing correlation, and tenant scoping.
//
// TenantID, UserID, and Roles are populated from headers that the upstream
// API gateway sets after it has already validated the caller's JWT
// (X-Tenant-Id, X-User-Id, X-User-Roles). This service never validates a
// JWT itself for public endpoints.
type RequestContext struct {
	TraceID   string
	RequestID string
	TenantID  string
	UserID    string
	Roles     []string
}

// HasAnyRole reports whether the request context carries at least one of
// the given roles.
func (r RequestContext) HasAnyRole(roles ...string) bool {
	for _, want := range roles {
		if slices.Contains(r.Roles, want) {
			return true
		}
	}
	return false
}

type requestContextKey struct{}

// WithRequestContext stores rc on ctx.
func WithRequestContext(ctx context.Context, rc RequestContext) context.Context {
	return context.WithValue(ctx, requestContextKey{}, rc)
}

// FromContext retrieves the RequestContext previously stored by
// RequestContextMiddleware. ok is false if none is present.
func FromContext(ctx context.Context) (RequestContext, bool) {
	rc, ok := ctx.Value(requestContextKey{}).(RequestContext)
	return rc, ok
}
