package gincommon

import (
	"log/slog"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

const (
	headerRequestID = "X-Request-Id"
	headerTenantID  = "X-Tenant-Id"
	headerUserID    = "X-User-Id"
	headerUserRoles = "X-User-Roles"
)

// RequestContextMiddleware extracts (or generates) the request id, derives
// the trace id from the active OpenTelemetry span (expected to already be
// started by an upstream tracing middleware such as otelgin), and reads
// tenant/user/role identity from the gateway-populated headers. The
// resulting RequestContext is stored on both the Gin context and the
// request's context.Context so every downstream layer can retrieve it via
// FromContext.
func RequestContextMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		requestID := c.GetHeader(headerRequestID)
		if requestID == "" {
			requestID = uuid.NewString()
		}
		c.Header(headerRequestID, requestID)

		traceID := ""
		if span := trace.SpanContextFromContext(c.Request.Context()); span.HasTraceID() {
			traceID = span.TraceID().String()
		} else {
			traceID = uuid.NewString()
		}

		var roles []string
		if raw := c.GetHeader(headerUserRoles); raw != "" {
			for _, r := range strings.Split(raw, ",") {
				r = strings.TrimSpace(r)
				if r != "" {
					roles = append(roles, r)
				}
			}
		}

		rc := RequestContext{
			TraceID:   traceID,
			RequestID: requestID,
			TenantID:  c.GetHeader(headerTenantID),
			UserID:    c.GetHeader(headerUserID),
			Roles:     roles,
		}

		ctx := WithRequestContext(c.Request.Context(), rc)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// RequireRoles aborts the request with 403 forbidden unless the caller's
// RequestContext carries at least one of the given roles. It must run after
// RequestContextMiddleware.
func RequireRoles(roles ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		rc, ok := FromContext(c.Request.Context())
		if !ok || rc.TenantID == "" {
			RespondError(c, 401, ErrCodeUnauthorized)
			return
		}
		if !rc.HasAnyRole(roles...) {
			RespondError(c, 403, ErrCodeForbidden)
			return
		}
		c.Next()
	}
}

// Logger returns a Gin middleware that emits one structured slog record per
// request, tagged with trace_id, request_id, tenant_id, and user_id.
func Logger(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path
		c.Next()
		rc, _ := FromContext(c.Request.Context())
		logger.LogAttrs(c.Request.Context(), slog.LevelInfo, "http_request",
			slog.String("trace_id", rc.TraceID),
			slog.String("request_id", rc.RequestID),
			slog.String("tenant_id", rc.TenantID),
			slog.String("user_id", rc.UserID),
			slog.String("method", c.Request.Method),
			slog.String("path", path),
			slog.Int("status", c.Writer.Status()),
			slog.Duration("latency", time.Since(start)),
		)
	}
}

// Recovery returns a Gin middleware that recovers from panics in downstream
// handlers, logs them with full request correlation, and responds with the
// standard internal_server_error envelope instead of crashing the process.
func Recovery(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				rc, _ := FromContext(c.Request.Context())
				logger.LogAttrs(c.Request.Context(), slog.LevelError, "panic_recovered",
					slog.Any("panic", rec),
					slog.String("trace_id", rc.TraceID),
					slog.String("request_id", rc.RequestID),
					slog.String("tenant_id", rc.TenantID),
				)
				RespondError(c, 500, ErrCodeInternal)
			}
		}()
		c.Next()
	}
}
