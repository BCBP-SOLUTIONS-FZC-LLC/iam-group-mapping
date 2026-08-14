package http

import (
	"bytes"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestParseAsyncSpec_Valid(t *testing.T) {
	raw := []byte(`
asyncapi: 3.0.0
info:
  title: Test Spec
  version: "1.0.0"
  description: a short description
`)
	spec, err := parseAsyncSpec(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if spec.Info.Title != "Test Spec" {
		t.Fatalf("unexpected title: %q", spec.Info.Title)
	}
}

func TestParseAsyncSpec_Invalid(t *testing.T) {
	_, err := parseAsyncSpec([]byte("not: valid: yaml: at: all: [["))
	if err == nil {
		t.Fatal("expected an error for malformed YAML")
	}
}

func TestAsyncProp_ExampleValue(t *testing.T) {
	cases := []struct {
		name string
		prop asyncProp
		want any
	}{
		{"example set", asyncProp{Example: "direct"}, "direct"},
		{"examples fallback", asyncProp{Examples: []any{"first", "second"}}, "first"},
		{"neither set", asyncProp{}, nil},
		{"example wins over examples", asyncProp{Example: "direct", Examples: []any{"other"}}, "direct"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.prop.exampleValue(); got != tc.want {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestResolveAsyncSchema_NoRefNoAllOf(t *testing.T) {
	sc := &asyncSchema{Type: "object"}
	comps := &asyncComponents{Schemas: map[string]asyncSchema{}}
	got := resolveAsyncSchema(sc, comps)
	if got != sc {
		t.Fatalf("expected the same schema back, got %+v", got)
	}
}

func TestResolveAsyncSchema_RefFound(t *testing.T) {
	comps := &asyncComponents{Schemas: map[string]asyncSchema{
		"Target": {Type: "object", Properties: map[string]asyncProp{"a": {Type: "string"}}},
	}}
	sc := &asyncSchema{Ref: "#/components/schemas/Target"}
	got := resolveAsyncSchema(sc, comps)
	if _, ok := got.Properties["a"]; !ok {
		t.Fatalf("expected the referenced schema's properties, got %+v", got)
	}
}

func TestResolveAsyncSchema_RefNotFound(t *testing.T) {
	comps := &asyncComponents{Schemas: map[string]asyncSchema{}}
	sc := &asyncSchema{Ref: "#/components/schemas/Missing"}
	got := resolveAsyncSchema(sc, comps)
	if got != sc {
		t.Fatalf("expected the original schema back when the ref can't be resolved, got %+v", got)
	}
}

func TestResolveAsyncSchema_AllOfMerge(t *testing.T) {
	comps := &asyncComponents{Schemas: map[string]asyncSchema{}}
	sc := &asyncSchema{
		AllOf: []asyncSchema{
			{Required: []string{"a"}, PropertyOrder: []string{"a"}, Properties: map[string]asyncProp{"a": {Type: "string"}}},
			{Required: []string{"b"}, PropertyOrder: []string{"a", "b"}, Properties: map[string]asyncProp{"a": {Type: "string"}, "b": {Type: "integer"}}},
		},
	}
	got := resolveAsyncSchema(sc, comps)
	if len(got.Required) != 2 {
		t.Fatalf("expected merged required to have 2 entries (dupes allowed), got %v", got.Required)
	}
	if len(got.PropertyOrder) != 2 || got.PropertyOrder[0] != "a" || got.PropertyOrder[1] != "b" {
		t.Fatalf("expected deduped property order [a b], got %v", got.PropertyOrder)
	}
	if len(got.Properties) != 2 {
		t.Fatalf("expected 2 merged properties, got %+v", got.Properties)
	}
}

func TestAsyncPropType(t *testing.T) {
	cases := []struct {
		name string
		prop asyncProp
		want string
	}{
		{"ref", asyncProp{Ref: "#/components/schemas/Foo"}, "Foo"},
		{"bare type", asyncProp{Type: "string"}, "string"},
		{"type with format", asyncProp{Type: "string", Format: "uuid"}, "string(uuid)"},
		{"array of primitive", asyncProp{Type: "array", Items: &asyncProp{Type: "string"}}, "array<string>"},
		{"array of ref", asyncProp{Type: "array", Items: &asyncProp{Ref: "#/components/schemas/Bar"}}, "array<Bar>"},
		{"array with nil items", asyncProp{Type: "array"}, "array"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := asyncPropType(&tc.prop); got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestAsyncTypeHTML(t *testing.T) {
	if got := asyncTypeHTML(&asyncProp{Ref: "#/components/schemas/Foo"}); !strings.Contains(got, `href="#schema-Foo"`) {
		t.Fatalf("expected a schema link for a $ref prop, got %q", got)
	}
	if got := asyncTypeHTML(&asyncProp{Type: "array", Items: &asyncProp{Ref: "#/components/schemas/Bar"}}); !strings.Contains(got, `href="#schema-Bar"`) {
		t.Fatalf("expected a schema link inside array<>, got %q", got)
	}
	if got := asyncTypeHTML(&asyncProp{Type: "string"}); !strings.Contains(got, "string") {
		t.Fatalf("expected the bare type rendered, got %q", got)
	}
}

func TestSortedKeys(t *testing.T) {
	got := sortedKeys(map[string]int{"c": 3, "a": 1, "b": 2})
	want := []string{"a", "b", "c"}
	if len(got) != len(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expected %v, got %v", want, got)
		}
	}
}

func yamlNodeOf(t *testing.T, doc string) yaml.Node {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(doc), &n); err != nil {
		t.Fatalf("unmarshal test yaml.Node: %v", err)
	}
	// yaml.Unmarshal into a yaml.Node produces a DocumentNode; the
	// production code always works with the already-unwrapped mapping
	// node (as decoded for the `servers:` field), so unwrap here too.
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		return *n.Content[0]
	}
	return n
}

func TestRenderAsyncServers_NilAndZero(t *testing.T) {
	var buf bytes.Buffer
	renderAsyncServers(&buf, nil)
	if buf.Len() != 0 {
		t.Fatalf("expected nothing written for a nil node, got %q", buf.String())
	}

	var zero yaml.Node
	renderAsyncServers(&buf, &zero)
	if buf.Len() != 0 {
		t.Fatalf("expected nothing written for a zero-value node, got %q", buf.String())
	}
}

func TestRenderAsyncServers_NonMappingNode(t *testing.T) {
	node := yamlNodeOf(t, `"just-a-scalar"`)
	var buf bytes.Buffer
	renderAsyncServers(&buf, &node)
	if !strings.Contains(buf.String(), `id="servers"`) {
		t.Fatalf("expected the section wrapper even with no server entries, got %q", buf.String())
	}
}

func TestRenderAsyncServers_MappingWithLongDescription(t *testing.T) {
	longDesc := strings.Repeat("x", 350)
	doc := "myServer:\n  host: sqs.amazonaws.com\n  protocol: sqs\n  description: " + longDesc + "\n"
	node := yamlNodeOf(t, doc)

	var buf bytes.Buffer
	renderAsyncServers(&buf, &node)
	out := buf.String()
	if !strings.Contains(out, "myServer") || !strings.Contains(out, "SQS") || !strings.Contains(out, "sqs.amazonaws.com") {
		t.Fatalf("expected server name/protocol/host rendered, got %q", out)
	}
	if !strings.Contains(out, "…") {
		t.Fatalf("expected the long description to be truncated with an ellipsis, got %q", out)
	}
}

func TestRenderAsyncMessage_Variants(t *testing.T) {
	comps := &asyncComponents{Schemas: map[string]asyncSchema{
		"FooPayload": {Properties: map[string]asyncProp{"a": {Type: "string"}}},
	}}

	// No title (falls back to name), no summary, no payload ref.
	var buf bytes.Buffer
	renderAsyncMessage(&buf, "Foo", &asyncMessage{}, comps)
	if !strings.Contains(buf.String(), ">Foo<") {
		t.Fatalf("expected the message name used as a title fallback, got %q", buf.String())
	}

	// Title, summary, and a payload ref that resolves.
	buf.Reset()
	renderAsyncMessage(&buf, "Foo", &asyncMessage{
		Title: "Foo Title", Summary: "a summary",
		Payload: asyncRef{Ref: "#/components/schemas/FooPayload"},
	}, comps)
	out := buf.String()
	if !strings.Contains(out, "Foo Title") || !strings.Contains(out, "a summary") || !strings.Contains(out, "FooPayload") {
		t.Fatalf("expected title/summary/payload rendered, got %q", out)
	}

	// Payload ref that does NOT resolve — the payload block is skipped.
	buf.Reset()
	renderAsyncMessage(&buf, "Foo", &asyncMessage{Payload: asyncRef{Ref: "#/components/schemas/Missing"}}, comps)
	if strings.Contains(buf.String(), "Payload:") {
		t.Fatalf("expected no payload block for an unresolved ref, got %q", buf.String())
	}
}

func TestRenderAsyncSchema(t *testing.T) {
	comps := &asyncComponents{}
	sc := &asyncSchema{Properties: map[string]asyncProp{"a": {Type: "string"}}}
	var buf bytes.Buffer
	renderAsyncSchema(&buf, "Foo", sc, comps)
	if !strings.Contains(buf.String(), `id="schema-Foo"`) {
		t.Fatalf("expected the schema card id, got %q", buf.String())
	}
}

func TestRenderAsyncPropsTable_NilAndEmpty(t *testing.T) {
	var buf bytes.Buffer
	renderAsyncPropsTable(&buf, nil, "x")
	if !strings.Contains(buf.String(), "No properties") {
		t.Fatalf("expected the no-properties message for a nil schema, got %q", buf.String())
	}

	buf.Reset()
	renderAsyncPropsTable(&buf, &asyncSchema{}, "x")
	if !strings.Contains(buf.String(), "No properties") {
		t.Fatalf("expected the no-properties message for an empty schema, got %q", buf.String())
	}
}

func TestRenderAsyncPropsTable_FullFieldSet(t *testing.T) {
	longDesc := strings.Repeat("d", 320)
	sc := &asyncSchema{
		Required:      []string{"event_type"},
		PropertyOrder: []string{"event_type"}, // "extra" is deliberately NOT in PropertyOrder
		Properties: map[string]asyncProp{
			"event_type": {Type: "string", Const: "TenantOffboarded", Desc: "a short description", Enum: []string{"TenantOffboarded"}, Example: "TenantOffboarded"},
			"extra":      {Type: "string", Desc: longDesc, Examples: []any{"fallback-example"}},
		},
	}
	var buf bytes.Buffer
	renderAsyncPropsTable(&buf, sc, "TenantOffboardedPayload")
	out := buf.String()

	for _, want := range []string{
		"event_type", "extra", "required", "constant", "TenantOffboarded",
		"enum-list", "fallback-example", "…",
		`id="field--TenantOffboardedPayload--event_type"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected output to contain %q, got %q", want, out)
		}
	}
}

func TestRenderAsyncPropsTable_NoSchemaID(t *testing.T) {
	sc := &asyncSchema{Properties: map[string]asyncProp{"a": {Type: "string"}}}
	var buf bytes.Buffer
	renderAsyncPropsTable(&buf, sc, "")
	if strings.Contains(buf.String(), `id="field--`) {
		t.Fatalf("expected no field row id when schemaID is empty, got %q", buf.String())
	}
}

func TestRenderAsyncAPIPage_EnvLabelBranches(t *testing.T) {
	spec := &asyncSpec{
		AsyncAPI: "3.0.0",
		Info:     asyncInfo{Title: "Test", Version: "1.0.0", Desc: strings.Repeat("y", 1300)},
		Comps: asyncComponents{
			Messages: map[string]asyncMessage{"TenantOffboarded": {Payload: asyncRef{Ref: "#/components/schemas/TenantOffboardedPayload"}}},
			Schemas:  map[string]asyncSchema{"TenantOffboardedPayload": {Properties: map[string]asyncProp{"tenant_id": {Type: "string"}}}},
		},
	}

	for _, env := range []string{"production", "staging", "development", ""} {
		t.Run(env, func(t *testing.T) {
			var buf bytes.Buffer
			renderAsyncAPIPage(&buf, spec, env)
			out := buf.String()
			if !strings.Contains(out, "<html") || !strings.Contains(out, "TenantOffboarded") {
				t.Fatalf("expected a full HTML page referencing the message, got %q", out[:200])
			}
			if !strings.Contains(out, "[truncated") {
				t.Fatalf("expected the long info description to be truncated")
			}
		})
	}
}

func TestRenderAsyncAPIPage_SkipsMissingMessageOrSchema(t *testing.T) {
	// asyncMessageOrder/asyncSchemaOrder always name "TenantOffboarded" /
	// "TenantOffboardedPayload"; a spec that defines neither must still
	// render without panicking, skipping both loop bodies.
	spec := &asyncSpec{Info: asyncInfo{Title: "Empty"}}
	var buf bytes.Buffer
	renderAsyncAPIPage(&buf, spec, "test")
	if !strings.Contains(buf.String(), "Empty") {
		t.Fatalf("expected the page to still render, got %q", buf.String()[:200])
	}
}

func TestUnmarshalYAML_DecodeError(t *testing.T) {
	raw := []byte(`
asyncapi: 3.0.0
info:
  title: t
  version: "1"
components:
  messages: {}
  schemas:
    Bad:
      required: "this should be a list, not a scalar"
`)
	if _, err := parseAsyncSpec(raw); err == nil {
		t.Fatal("expected a decode error for a malformed schema field")
	}
}

func TestUnmarshalYAML_PropertyOrderCapture(t *testing.T) {
	raw := []byte(`
asyncapi: 3.0.0
info:
  title: t
  version: "1"
components:
  messages: {}
  schemas:
    WithProps:
      type: object
      properties:
        z:
          type: string
        a:
          type: string
    WithoutProps:
      type: object
`)
	spec, err := parseAsyncSpec(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	withProps := spec.Comps.Schemas["WithProps"]
	if len(withProps.PropertyOrder) != 2 || withProps.PropertyOrder[0] != "z" || withProps.PropertyOrder[1] != "a" {
		t.Fatalf("expected PropertyOrder [z a] preserving YAML declaration order, got %v", withProps.PropertyOrder)
	}

	withoutProps := spec.Comps.Schemas["WithoutProps"]
	if len(withoutProps.PropertyOrder) != 0 {
		t.Fatalf("expected no PropertyOrder for a schema with no properties key, got %v", withoutProps.PropertyOrder)
	}
}
