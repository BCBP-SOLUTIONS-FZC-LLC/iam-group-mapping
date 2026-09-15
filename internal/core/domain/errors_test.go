package domain_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
)

func TestError_Error(t *testing.T) {
	err := domain.NewError(domain.ErrCodeInvalidRequest, "something went wrong")
	if got := err.Error(); got != "something went wrong" {
		t.Fatalf("expected %q, got %q", "something went wrong", got)
	}
}

func TestCodeOf_NonDomainError(t *testing.T) {
	_, ok := domain.CodeOf(errors.New("plain error, not a domain.Error"))
	if ok {
		t.Fatal("expected ok=false for a non-domain error")
	}
}

func TestCodeOf_DBUnavailable(t *testing.T) {
	code, ok := domain.CodeOf(domain.ErrDBUnavailable)
	if !ok || code != domain.ErrCodeDBUnavailable {
		t.Fatalf("expected db_unavailable, got %q (ok=%v)", code, ok)
	}
}

func TestCodeOf_WrappedDomainError(t *testing.T) {
	wrapped := errors.New("outer: " + domain.ErrCatalogUnavailable.Error())
	_, ok := domain.CodeOf(wrapped)
	if ok {
		t.Fatal("expected ok=false for an error that merely mentions a domain error in its message")
	}

	actuallyWrapped := fmt.Errorf("outer: %w", domain.ErrCatalogUnavailable)
	code, ok := domain.CodeOf(actuallyWrapped)
	if !ok || code != domain.ErrCodeCatalogUnavailable {
		t.Fatalf("expected catalog_service_unavailable via errors.As, got %q (ok=%v)", code, ok)
	}
}
