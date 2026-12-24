package catalogclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

func testRolesTracer() observability.Tracer {
	return nooptrace.NewTracerProvider().Tracer("test")
}

var errFake = errors.New("fake error")

// rolesCache is a minimal port.Cache for roles client tests,
// focusing only on the gm:roles cache methods.
type rolesCacheAdapter struct {
	roles    map[uuid.UUID][]domain.CatalogRole
	setErr   error
	setCalls int
}

func newRolesCacheAdapter() *rolesCacheAdapter {
	return &rolesCacheAdapter{roles: map[uuid.UUID][]domain.CatalogRole{}}
}

func (f *rolesCacheAdapter) GetDepartments(context.Context) ([]domain.DepartmentValidity, bool, error) {
	return nil, false, nil
}
func (f *rolesCacheAdapter) SetDepartments(context.Context, []domain.DepartmentValidity) error {
	return nil
}
func (f *rolesCacheAdapter) GetMappings(context.Context, uuid.UUID) (domain.GroupResolution, bool, error) {
	return domain.GroupResolution{}, false, nil
}
func (f *rolesCacheAdapter) SetMappings(context.Context, uuid.UUID, domain.GroupResolution) error {
	return nil
}
func (f *rolesCacheAdapter) InvalidateMappings(context.Context, uuid.UUID) error { return nil }
func (f *rolesCacheAdapter) InvalidateDepartments(context.Context) error         { return nil }
func (f *rolesCacheAdapter) GetRoles(_ context.Context, tenantID uuid.UUID) ([]domain.CatalogRole, bool, error) {
	r, ok := f.roles[tenantID]
	return r, ok, nil
}
func (f *rolesCacheAdapter) SetRoles(_ context.Context, tenantID uuid.UUID, roles []domain.CatalogRole) error {
	f.setCalls++
	if f.setErr != nil {
		return f.setErr
	}
	f.roles[tenantID] = roles
	return nil
}
func (f *rolesCacheAdapter) InvalidateRoles(_ context.Context, tenantID uuid.UUID) error {
	delete(f.roles, tenantID)
	return nil
}
func (f *rolesCacheAdapter) Ping(context.Context) error { return nil }

func catalogRolesServer(t *testing.T, roles []domain.CatalogRole) *httptest.Server {
	t.Helper()
	type wireRole struct {
		ID           string  `json:"id"`
		Name         string  `json:"name"`
		DisplayName  string  `json:"display_name"`
		TenantID     *string `json:"tenant_id"`
		RequiresMFA  bool    `json:"requires_mfa"`
		IsActive     bool    `json:"is_active"`
		IsAssignable bool    `json:"is_assignable"`
	}
	type wireResp struct {
		Roles []wireRole `json:"roles"`
	}
	wire := wireResp{}
	for _, r := range roles {
		wr := wireRole{
			ID:           r.ID.String(),
			Name:         r.Name,
			DisplayName:  r.DisplayName,
			RequiresMFA:  r.RequiresMFA,
			IsActive:     r.IsActive,
			IsAssignable: r.IsAssignable,
		}
		if r.TenantID != nil {
			s := r.TenantID.String()
			wr.TenantID = &s
		}
		wire.Roles = append(wire.Roles, wr)
	}
	body, _ := json.Marshal(wire)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body) // test server: ignore write error (headers already sent)
	}))
}

func unavailableServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
}

// platformRoles returns platform default roles for use in tests.
// IsAssignable reflects catalog-authoritative values: false for member, true for all others.
func platformRoles() []domain.CatalogRole {
	return []domain.CatalogRole{
		{ID: uuid.MustParse("00000001-0000-0000-0000-000000000005"), Name: domain.DirectorRoleName, DisplayName: "Director", RequiresMFA: true, IsActive: true, IsAssignable: true},
		{ID: uuid.MustParse("00000001-0000-0000-0000-000000000006"), Name: domain.ManagingDirectorRoleName, DisplayName: "Managing Director", RequiresMFA: true, IsActive: true, IsAssignable: true},
		{ID: uuid.MustParse("00000001-0000-0000-0000-000000000004"), Name: domain.MemberRoleName, DisplayName: "Member", RequiresMFA: false, IsActive: true, IsAssignable: false},
	}
}

// --- GetRoles ---

func TestRolesClient_GetRoles_CacheMiss_FetchesAndCaches(t *testing.T) {
	roles := platformRoles()
	srv := catalogRolesServer(t, roles)
	defer srv.Close()

	cache := newRolesCacheAdapter()
	client := catalogclient.NewRolesClient(srv.URL, nil, cache, nil, nil, testRolesTracer())
	tenantID := uuid.New()

	got, err := client.GetRoles(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != len(roles) {
		t.Fatalf("expected %d roles, got %d", len(roles), len(got))
	}
	if cache.setCalls != 1 {
		t.Fatalf("expected 1 SetRoles call after cache miss, got %d", cache.setCalls)
	}
}

func TestRolesClient_GetRoles_CacheHit_SkipsHTTP(t *testing.T) {
	roles := platformRoles()
	cache := newRolesCacheAdapter()
	tenantID := uuid.New()
	cache.roles[tenantID] = roles

	// Server that always fails — if the client calls it, the test fails.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("HTTP should not be called on cache hit")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := catalogclient.NewRolesClient(srv.URL, nil, cache, nil, nil, testRolesTracer())
	got, err := client.GetRoles(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != len(roles) {
		t.Fatalf("expected %d roles from cache, got %d", len(roles), len(got))
	}
}

func TestRolesClient_GetRoles_CatalogUnavailable_ReturnsError(t *testing.T) {
	srv := unavailableServer(t)
	defer srv.Close()

	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())
	_, err := client.GetRoles(context.Background(), uuid.New())
	if err == nil {
		t.Fatal("expected error when catalog returns 503, got nil")
	}
}

func TestRolesClient_GetRoles_CacheWriteError_IsNonFatal(t *testing.T) {
	roles := platformRoles()
	srv := catalogRolesServer(t, roles)
	defer srv.Close()

	cache := newRolesCacheAdapter()
	cache.setErr = errFake

	client := catalogclient.NewRolesClient(srv.URL, nil, cache, nil, nil, testRolesTracer())
	got, err := client.GetRoles(context.Background(), uuid.New())
	if err != nil {
		t.Fatalf("cache write error must be non-fatal, got %v", err)
	}
	if len(got) != len(roles) {
		t.Fatalf("expected %d roles despite cache write error, got %d", len(roles), len(got))
	}
}

func TestRolesClient_GetRoles_EmptyList(t *testing.T) {
	srv := catalogRolesServer(t, nil)
	defer srv.Close()

	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())
	got, err := client.GetRoles(context.Background(), uuid.New())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty slice, got %d", len(got))
	}
}

// --- ValidateRoles ---

func TestRolesClient_ValidateRoles_AllValid(t *testing.T) {
	roles := platformRoles()
	directorID := roles[0].ID
	mdID := roles[1].ID

	srv := catalogRolesServer(t, roles)
	defer srv.Close()
	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())

	invalid, nonAssignable, err := client.ValidateRoles(context.Background(), uuid.New(), []uuid.UUID{directorID, mdID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 0 {
		t.Fatalf("expected no invalid roles, got %v", invalid)
	}
	if len(nonAssignable) != 0 {
		t.Fatalf("expected no non-assignable roles, got %v", nonAssignable)
	}
}

func TestRolesClient_ValidateRoles_UnknownRoleID_ReturnsInvalid(t *testing.T) {
	srv := catalogRolesServer(t, platformRoles())
	defer srv.Close()
	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())

	unknownID := uuid.New()
	invalid, _, err := client.ValidateRoles(context.Background(), uuid.New(), []uuid.UUID{unknownID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 1 || invalid[0] != unknownID {
		t.Fatalf("expected [%s] in invalid, got %v", unknownID, invalid)
	}
}

func TestRolesClient_ValidateRoles_MemberRole_ReturnsNonAssignable(t *testing.T) {
	roles := platformRoles()
	memberID := roles[2].ID // member is last in platformRoles()

	srv := catalogRolesServer(t, roles)
	defer srv.Close()
	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())

	_, nonAssignable, err := client.ValidateRoles(context.Background(), uuid.New(), []uuid.UUID{memberID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(nonAssignable) != 1 || nonAssignable[0] != memberID {
		t.Fatalf("expected member role in nonAssignable, got %v", nonAssignable)
	}
}

func TestRolesClient_ValidateRoles_InactiveRole_ReturnsInvalid(t *testing.T) {
	inactiveID := uuid.New()
	roles := []domain.CatalogRole{
		{ID: inactiveID, Name: "cfo", IsActive: false},
	}
	srv := catalogRolesServer(t, roles)
	defer srv.Close()
	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())

	invalid, _, err := client.ValidateRoles(context.Background(), uuid.New(), []uuid.UUID{inactiveID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 1 || invalid[0] != inactiveID {
		t.Fatalf("expected inactive role in invalid, got %v", invalid)
	}
}

func TestRolesClient_ValidateRoles_EmptyInput_ReturnsEmpty(t *testing.T) {
	// Server should not be called for an empty input.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("HTTP should not be called for empty ValidateRoles input")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())
	invalid, nonAssignable, err := client.ValidateRoles(context.Background(), uuid.New(), nil)
	if err != nil || len(invalid) != 0 || len(nonAssignable) != 0 {
		t.Fatalf("empty input: want (nil,nil,nil), got (%v,%v,%v)", invalid, nonAssignable, err)
	}
}

func TestRolesClient_ValidateRoles_CatalogUnavailable_ReturnsError(t *testing.T) {
	srv := unavailableServer(t)
	defer srv.Close()
	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())

	_, _, err := client.ValidateRoles(context.Background(), uuid.New(), []uuid.UUID{uuid.New()})
	if err == nil {
		t.Fatal("expected error when catalog unavailable, got nil")
	}
}

func TestRolesClient_ValidateRoles_MixedValidAndInvalid(t *testing.T) {
	roles := platformRoles()
	directorID := roles[0].ID
	unknownID := uuid.New()

	srv := catalogRolesServer(t, roles)
	defer srv.Close()
	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())

	invalid, nonAssignable, err := client.ValidateRoles(context.Background(), uuid.New(), []uuid.UUID{directorID, unknownID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 1 || invalid[0] != unknownID {
		t.Fatalf("expected only unknown ID in invalid, got %v", invalid)
	}
	if len(nonAssignable) != 0 {
		t.Fatalf("expected no non-assignable, got %v", nonAssignable)
	}
}

// --- RoleNameByID ---

func TestRolesClient_RoleNameByID_Found(t *testing.T) {
	roles := platformRoles()
	directorID := roles[0].ID

	srv := catalogRolesServer(t, roles)
	defer srv.Close()
	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())

	name, err := client.RoleNameByID(context.Background(), uuid.New(), directorID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != domain.DirectorRoleName {
		t.Fatalf("expected %q, got %q", domain.DirectorRoleName, name)
	}
}

func TestRolesClient_RoleNameByID_NotFound_ReturnsEmpty(t *testing.T) {
	srv := catalogRolesServer(t, platformRoles())
	defer srv.Close()
	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())

	name, err := client.RoleNameByID(context.Background(), uuid.New(), uuid.New())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != "" {
		t.Fatalf("expected empty string for unknown role, got %q", name)
	}
}

func TestRolesClient_RoleNameByID_ManagingDirector(t *testing.T) {
	roles := platformRoles()
	mdID := roles[1].ID

	srv := catalogRolesServer(t, roles)
	defer srv.Close()
	client := catalogclient.NewRolesClient(srv.URL, nil, newRolesCacheAdapter(), nil, nil, testRolesTracer())

	name, err := client.RoleNameByID(context.Background(), uuid.New(), mdID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != domain.ManagingDirectorRoleName {
		t.Fatalf("expected %q, got %q", domain.ManagingDirectorRoleName, name)
	}
}
