package http_test

// method_allowed_test.go verifies that every route in this service returns
// HTTP 405 Method Not Allowed when an unsupported HTTP verb is used.
// Gin's HandleMethodNotAllowed=true (set in NewRouter) distinguishes a
// wrong-method request on a known path from a completely unknown route (404).

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestHTTPMethodNotAllowed_DeptRoles(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	base := "/api/v1/tenants/" + uuid.New().String() + "/group-mappings/department-roles"
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPatch} {
		method := method
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(method, base, http.NoBody))
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s /department-roles: expected 405, got %d", method, rec.Code)
			}
		})
	}
}

func TestHTTPMethodNotAllowed_Departments(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	base := "/api/v1/tenants/" + uuid.New().String() + "/group-mappings/departments"
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPatch} {
		method := method
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(method, base, http.NoBody))
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s /departments: expected 405, got %d", method, rec.Code)
			}
		})
	}
}

func TestHTTPMethodNotAllowed_TenantRoles(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	base := "/api/v1/tenants/" + uuid.New().String() + "/group-mappings/tenant-roles"
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPatch} {
		method := method
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(method, base, http.NoBody))
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s /tenant-roles: expected 405, got %d", method, rec.Code)
			}
		})
	}
}

func TestHTTPMethodNotAllowed_GroupResolution(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	path := "/internal/tenants/" + uuid.New().String() + "/group-resolution"
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		method := method
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(method, path, http.NoBody))
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s /group-resolution: expected 405, got %d", method, rec.Code)
			}
		})
	}
}

func TestHTTPMethodNotAllowed_HealthProbes(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	for _, path := range []string{"/healthz", "/readyz"} {
		path := path
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, http.NoBody))
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("POST %s: expected 405, got %d", path, rec.Code)
			}
		})
	}
}
