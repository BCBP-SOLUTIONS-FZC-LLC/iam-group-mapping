package gincommon

import "github.com/gin-gonic/gin"

// Standard error codes shared across services that use this envelope.
const (
	ErrCodeInvalidRequest = "invalid_request"
	ErrCodeUnauthorized   = "unauthorized"
	ErrCodeForbidden      = "forbidden"
	ErrCodeNotFound       = "not_found"
	ErrCodeInternal       = "internal_server_error"
)

// ErrorResponse is the standard JSON error envelope returned by every
// non-2xx response across the organization's Gin-based services.
type ErrorResponse struct {
	Error     string `json:"error"`
	Status    int    `json:"status"`
	TraceID   string `json:"trace_id"`
	RequestID string `json:"request_id"`
}

// RespondError writes the standard error envelope to the response,
// populating trace_id and request_id from the request's RequestContext
// when available.
func RespondError(c *gin.Context, status int, code string) {
	rc, _ := FromContext(c.Request.Context())
	c.AbortWithStatusJSON(status, ErrorResponse{
		Error:     code,
		Status:    status,
		TraceID:   rc.TraceID,
		RequestID: rc.RequestID,
	})
}
