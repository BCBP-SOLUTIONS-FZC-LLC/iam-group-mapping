// Package catalogclient (internal test) — CAT-I1 response contract test
// (GM-GAP-004). Verifies that internalDepartmentsResponse and departmentDTO
// carry the JSON field names documented in the Catalog Service LLD §7.1.
// A rename of any json tag breaks this test before it breaks at runtime.
package catalogclient

import (
	"reflect"
	"strings"
	"testing"
)

// requireJSONTag asserts that the named field on struct type rt has the
// expected JSON key as its first json tag segment (ignoring omitempty etc.).
func requireJSONTag(t *testing.T, rt reflect.Type, fieldName, wantJSON string) {
	t.Helper()
	f, ok := rt.FieldByName(fieldName)
	if !ok {
		t.Errorf("%s missing field %s", rt.Name(), fieldName)
		return
	}
	tag := f.Tag.Get("json")
	if idx := strings.IndexByte(tag, ','); idx >= 0 {
		tag = tag[:idx]
	}
	if tag != wantJSON {
		t.Errorf("%s.%s json tag = %q, want %q", rt.Name(), fieldName, tag, wantJSON)
	}
}

// TestCATI1ResponseContract pins the JSON field names that internalDepartmentsResponse
// and departmentDTO decode from CAT-I1. Any rename that diverges from the
// Catalog Service LLD §7.1 shape will make group-mapping silently zero fields
// (GM-GAP-004). If this test breaks, update both this service and the
// Catalog Service contract test atomically.
func TestCATI1ResponseContract(t *testing.T) {
	rt := reflect.TypeFor[internalDepartmentsResponse]()
	requireJSONTag(t, rt, "Departments", "departments")
	requireJSONTag(t, rt, "AsOf", "as_of")

	dt := reflect.TypeFor[departmentDTO]()
	requireJSONTag(t, dt, "ID", "id")
	requireJSONTag(t, dt, "Code", "code")
	requireJSONTag(t, dt, "Name", "name")
	requireJSONTag(t, dt, "IsActive", "is_active")
}
