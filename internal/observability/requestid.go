package observability

import (
	"context"
	"net/http"
)

// HeaderRequestID is the correlation header platform-gincommon reads and
// forwards (RequestIDMiddleware, PropagateHeaders).
const HeaderRequestID = "x-request-id"

type requestIDKey struct{}

// WithRequestID returns ctx carrying the request's correlation ID.
// gincommon keeps that ID on the *gin.Context only, so the HTTP adapter
// copies it here for code that sees just a context.Context (outbound
// clients). An empty id returns ctx unchanged.
func WithRequestID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestIDFromContext returns the ID WithRequestID stored, or "".
func RequestIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(requestIDKey{}).(string); ok {
		return id
	}
	return ""
}

// InjectRequestID sets x-request-id on h from ctx, the context.Context
// counterpart of the request-ID half of gincommon.PropagateHeaders. A ctx
// without an ID leaves h untouched.
func InjectRequestID(ctx context.Context, h http.Header) {
	if id := RequestIDFromContext(ctx); id != "" {
		h.Set(HeaderRequestID, id)
	}
}
