package observability_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

func TestRequestIDRoundTrip(t *testing.T) {
	ctx := observability.WithRequestID(context.Background(), "abc")
	if got := observability.RequestIDFromContext(ctx); got != "abc" {
		t.Fatalf("RequestIDFromContext = %q, want abc", got)
	}
	h := http.Header{}
	observability.InjectRequestID(ctx, h)
	if h.Get(observability.HeaderRequestID) != "abc" {
		t.Fatalf("header = %q, want abc", h.Get(observability.HeaderRequestID))
	}
}

func TestRequestIDAbsent(t *testing.T) {
	ctx := observability.WithRequestID(context.Background(), "")
	if got := observability.RequestIDFromContext(ctx); got != "" {
		t.Fatalf("empty id must not be stored, got %q", got)
	}
	h := http.Header{}
	observability.InjectRequestID(ctx, h)
	if _, ok := h[http.CanonicalHeaderKey(observability.HeaderRequestID)]; ok {
		t.Fatal("no header without an id")
	}
}

func TestWithCallerTenantID_EmptyIDReturnsSameCtx(t *testing.T) {
	ctx := context.Background()
	if got := observability.WithCallerTenantID(ctx, ""); got != ctx {
		t.Fatal("expected the same context instance when id is empty")
	}
}

func TestWithCallerTenantID_RoundTrip(t *testing.T) {
	ctx := observability.WithCallerTenantID(context.Background(), "t-123")
	if got := observability.CallerTenantIDFromContext(ctx); got != "t-123" {
		t.Fatalf("CallerTenantIDFromContext = %q, want t-123", got)
	}
	if got := observability.CallerTenantIDFromContext(context.Background()); got != "" {
		t.Fatalf("absent CallerTenantID = %q, want empty", got)
	}
}
