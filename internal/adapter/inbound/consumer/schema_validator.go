package consumer

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// schemasFS embeds the JSON Schema (Draft-07) of every event this service
// consumes, one snake_case file per AsyncAPI *Payload, written by
// `make extract-schemas` (platform-schemagov) from api/asyncapi.yaml. Never
// hand-edit them: change the AsyncAPI document and re-run
// `make schema-validate`.
//
//go:embed schemas/*.json
var schemasFS embed.FS

// ErrNoSchema is returned (wrapped) by Validate when no embedded schema
// exists for the event type. validateConsumed treats it as pass-through, so
// an event type this service does not model still reaches Handle's
// acknowledge-unknown path.
var ErrNoSchema = errors.New("no embedded schema for this event type")

// SchemaValidator validates consumed payloads against the embedded schemas.
// It checks what this service relies on (its own api/asyncapi.yaml), not
// what the producer claims to send, and makes no Glue call, so it keeps
// working through a Glue outage.
type SchemaValidator struct {
	schemas map[string]*jsonschema.Schema
}

// NewSchemaValidator compiles every embedded schema. A schema that does not
// compile fails startup.
func NewSchemaValidator() (*SchemaValidator, error) {
	return newSchemaValidatorFromFS(schemasFS)
}

// newSchemaValidatorFromFS is NewSchemaValidator over any fs.FS with a
// schemas/ directory, so tests can drive each error branch.
func newSchemaValidatorFromFS(fsys fs.FS) (*SchemaValidator, error) {
	entries, err := fs.ReadDir(fsys, "schemas")
	if err != nil {
		return nil, fmt.Errorf("read embedded schemas: %w", err)
	}
	v := &SchemaValidator{schemas: make(map[string]*jsonschema.Schema, len(entries))}
	compiler := jsonschema.NewCompiler()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := fs.ReadFile(fsys, path.Join("schemas", e.Name()))
		if err != nil {
			return nil, fmt.Errorf("read schema %s: %w", e.Name(), err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("parse schema %s: %w", e.Name(), err)
		}
		eventType := eventTypeFromSchemaFile(e.Name())
		if err = compiler.AddResource(eventType, doc); err != nil {
			return nil, fmt.Errorf("register schema %s: %w", e.Name(), err)
		}
		sch, err := compiler.Compile(eventType)
		if err != nil {
			return nil, fmt.Errorf("compile schema %s: %w", e.Name(), err)
		}
		v.schemas[eventType] = sch
	}
	return v, nil
}

// eventTypeFromSchemaFile maps schema-gov's file name back to the envelope
// type: tenant_memberships_purged.json -> TenantMembershipsPurged.
func eventTypeFromSchemaFile(name string) string {
	var b strings.Builder
	for part := range strings.SplitSeq(strings.TrimSuffix(name, ".json"), "_") {
		if part != "" {
			b.WriteString(strings.ToUpper(part[:1]))
			b.WriteString(part[1:])
		}
	}
	return b.String()
}

// Validate checks payload against the embedded schema for eventType. It
// returns an error wrapping ErrNoSchema when eventType has none; any other
// error means the payload is not JSON or violates the schema.
func (v *SchemaValidator) Validate(eventType string, payload []byte) error {
	sch, ok := v.schemas[eventType]
	if !ok {
		return fmt.Errorf("validate %s: %w", eventType, ErrNoSchema)
	}
	// jsonschema.UnmarshalJSON keeps numbers exact (json.Number), unlike a
	// plain json.Unmarshal into any. It also rejects trailing data.
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("validate %s: payload is not JSON: %w", eventType, err)
	}
	if err := sch.Validate(doc); err != nil {
		return fmt.Errorf("validate %s: %w", eventType, err)
	}
	return nil
}
