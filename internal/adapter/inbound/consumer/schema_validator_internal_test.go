package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// These run against the REAL embedded schemas (schemas/*.json, extracted
// from api/asyncapi.yaml), so a schema change that would reject real
// producer traffic fails here.

func realValidator(t *testing.T) *SchemaValidator {
	t.Helper()
	v, err := NewSchemaValidator()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSchemaValidator_EmbedsEveryConsumedEvent(t *testing.T) {
	if _, ok := realValidator(t).schemas[tenantMembershipsPurgedEventType]; !ok {
		t.Fatalf("no embedded schema for %s — run make extract-schemas", tenantMembershipsPurgedEventType)
	}
}

func TestSchemaValidator_TenantMembershipsPurged(t *testing.T) {
	v := realValidator(t)
	tenant := uuid.NewString()
	for _, tc := range []struct {
		name    string
		payload string
		ok      bool
	}{
		{"valid", `{"tenant_id":"` + tenant + `","actor_id":"` + uuid.NewString() + `"}`, true},
		{"actor_id is optional", `{"tenant_id":"` + tenant + `"}`, true},
		{"extra fields pass (open schema)", `{"tenant_id":"` + tenant + `","reason":"gdpr","nested":{"a":1}}`, true},
		{"missing required tenant_id", `{"actor_id":"` + uuid.NewString() + `"}`, false},
		{"wrong type for tenant_id", `{"tenant_id":42}`, false},
		{"wrong type for actor_id", `{"tenant_id":"` + tenant + `","actor_id":true}`, false},
		{"not an object", `["` + tenant + `"]`, false},
		{"null", `null`, false},
		{"non-JSON", `{"tenant_id":`, false},
		{"empty", ``, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := v.Validate(tenantMembershipsPurgedEventType, []byte(tc.payload))
			if (err == nil) != tc.ok {
				t.Fatalf("Validate(%s) = %v, want ok=%v", tc.payload, err, tc.ok)
			}
			if err != nil && errors.Is(err, ErrNoSchema) {
				t.Fatalf("a violation must not look like a missing schema: %v", err)
			}
		})
	}
}

func TestSchemaValidator_UnknownTypeHasNoSchema(t *testing.T) {
	if err := realValidator(t).Validate("SomethingElse", []byte(`{}`)); !errors.Is(err, ErrNoSchema) {
		t.Fatalf("got %v, want ErrNoSchema", err)
	}
}

func TestSchemaValidator_LoadErrors(t *testing.T) {
	for name, fsys := range map[string]fstest.MapFS{
		"no schemas dir": {},
		"not JSON":       {"schemas/a.json": {Data: []byte(`{`)}},
		"invalid schema": {"schemas/a.json": {Data: []byte(`{"type":7}`)}},
		// Both names map to event type "AB": a second schema for one event
		// type must fail loudly rather than silently shadow the first.
		"duplicate event type": {
			"schemas/a_b.json":  {Data: []byte(`{"type":"object"}`)},
			"schemas/a__b.json": {Data: []byte(`{"type":"object"}`)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := newSchemaValidatorFromFS(fsys); err == nil {
				t.Fatal("expected a load error")
			}
		})
	}
	if _, err := newSchemaValidatorFromFS(unreadableFS{fstest.MapFS{"schemas/a.json": {Data: []byte(`{}`)}}}); err == nil || !strings.Contains(err.Error(), "read schema a.json") {
		t.Fatalf("unreadable schema file: got %v, want a read error", err)
	}
	v, err := newSchemaValidatorFromFS(fstest.MapFS{
		"schemas/readme.txt":    {Data: []byte("ignored")},
		"schemas/my_event.json": {Data: []byte(`{"type":"object"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := v.schemas["MyEvent"]; !ok || len(v.schemas) != 1 {
		t.Fatalf("schemas = %v, want only MyEvent", v.schemas)
	}
}

// unreadableFS lists its schemas/ directory but fails every file read.
type unreadableFS struct{ fstest.MapFS }

func (unreadableFS) ReadFile(name string) ([]byte, error) {
	return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrPermission}
}

func TestEventTypeFromSchemaFile(t *testing.T) {
	for in, want := range map[string]string{
		"tenant_memberships_purged.json": "TenantMembershipsPurged",
		"mfa_reset.json":                 "MfaReset",
		"a__b.json":                      "AB",
	} {
		if got := eventTypeFromSchemaFile(in); got != want {
			t.Errorf("eventTypeFromSchemaFile(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDLQReason(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
		ok     bool
	}{
		{ErrSchemaViolation, observability.DLQReasonSchemaViolation, true},
		{ErrMalformedEnvelope, observability.DLQReasonMalformedEnvelope, true},
		{ErrPayloadMismatch, observability.DLQReasonPayloadMismatch, true},
		{ErrStalePurge, observability.DLQReasonStalePurge, true},
		{errors.Join(errors.New("ctx"), ErrStalePurge), observability.DLQReasonStalePurge, true},
		{errors.New("db down"), "", false},
		{nil, "", false},
	} {
		reason, ok := dlqReason(tc.err)
		if reason != tc.reason || ok != tc.ok {
			t.Errorf("dlqReason(%v) = %q, %v; want %q, %v", tc.err, reason, ok, tc.reason, tc.ok)
		}
	}
}

// validateConsumed: a violation never reaches the handler; everything else
// does, and the handler's own error comes back unchanged.
func TestValidateConsumed(t *testing.T) {
	c := NewOffboardingConsumer(nil, nil, nil, nooptrace.NewTracerProvider().Tracer("test"))
	calls := 0
	handlerErr := errors.New("handler failed")
	h := c.validateConsumed(func(context.Context, events.Envelope[json.RawMessage]) error {
		calls++
		return handlerErr
	}, realValidator(t))

	env := func(eventType, payload string) events.Envelope[json.RawMessage] {
		return events.Envelope[json.RawMessage]{ID: uuid.NewString(), Type: eventType, Payload: json.RawMessage(payload)}
	}
	if err := h(context.Background(), env(tenantMembershipsPurgedEventType, `{"tenant_id":1}`)); !errors.Is(err, ErrSchemaViolation) || calls != 0 {
		t.Fatalf("violation: err %v, handler calls %d; want ErrSchemaViolation and 0", err, calls)
	}
	if err := h(context.Background(), env("SomethingElse", `not json`)); !errors.Is(err, handlerErr) || calls != 1 {
		t.Fatalf("unknown type must pass through: err %v, calls %d", err, calls)
	}
	if err := h(context.Background(), env(tenantMembershipsPurgedEventType, `{"tenant_id":"`+uuid.NewString()+`"}`)); err != handlerErr || calls != 2 { //nolint:errorlint // must be the identical error
		t.Fatalf("valid payload: err %v, calls %d; want the handler's own error", err, calls)
	}
}
