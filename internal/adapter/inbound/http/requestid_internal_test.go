package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// The request ID gincommon assigns (and echoes as X-Request-Id) reaches the
// request's context.Context, where outbound clients read it.
func TestRequestIDReachesRequestContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := newEngine(nil, "test-version", "test")
	var inCtx string
	engine.GET("/probe", func(c *gin.Context) {
		inCtx = observability.RequestIDFromContext(c.Request.Context())
		c.Status(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/probe", http.NoBody)
	req.Header.Set("X-Request-Id", "0f8fad5b-d9cb-469f-a165-70867728950e")
	engine.ServeHTTP(rec, req)

	echoed := rec.Header().Get("X-Request-Id")
	if echoed == "" || inCtx != echoed {
		t.Fatalf("context request ID %q, response X-Request-Id %q: want the same non-empty ID", inCtx, echoed)
	}
}
