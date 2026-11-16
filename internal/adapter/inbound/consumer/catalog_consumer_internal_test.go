package consumer

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

func catalogTestEnv() events.Envelope[json.RawMessage] {
	return events.Envelope[json.RawMessage]{
		ID:   uuid.NewString(),
		Type: eventDepartmentCatalogChanged,
	}
}

// TestCatalogDeadLetterHandler_ReturnsError verifies that the dead letter
// handler always returns an error (so platform-events leaves the message for
// SQS's own redrive rather than deleting it).
func TestCatalogDeadLetterHandler_ReturnsError(t *testing.T) {
	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatalf("new metrics: %v", err)
	}
	handler := catalogDeadLetterHandler(nil, metrics)
	if err := handler(context.Background(), catalogTestEnv()); err == nil {
		t.Fatal("catalogDeadLetterHandler must return an error so the message is left for SQS redrive")
	}
}

// TestCatalogDeadLetterHandler_NilMetricsNoPanic verifies nil metrics does not
// panic and the handler still returns an error.
func TestCatalogDeadLetterHandler_NilMetricsNoPanic(t *testing.T) {
	handler := catalogDeadLetterHandler(nil, nil)
	if err := handler(context.Background(), catalogTestEnv()); err == nil {
		t.Fatal("catalogDeadLetterHandler must return an error")
	}
}
