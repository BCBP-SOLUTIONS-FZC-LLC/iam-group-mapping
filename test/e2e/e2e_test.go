//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	httpadapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/http"
)

func doJSON(t *testing.T, method, path string, body any, tenantID uuid.UUID, roles string) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-Id", tenantID.String())
	if roles != "" {
		req.Header.Set("X-User-Roles", roles)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// TestE2E_ConfigureThenResolve_PopulatesAndHitsCache exercises the exact
// flow called out by the LLD:
//
//	GM-2 -> GM-I1 -> JIT resolution -> cache population -> cache hit path
func TestE2E_ConfigureThenResolve_PopulatesAndHitsCache(t *testing.T) {
	tenantID := uuid.New()

	// GM-2: configure department-role mappings for this tenant.
	putBody := httpadapter.DeptRoleMappingListRequest{
		DeptRoleMappings: []httpadapter.DeptRoleMappingInput{
			{GroupName: "senior-engineers", Department: "engineering", DeptRole: "reviewer"},
			{GroupName: "junior-engineers", Department: "engineering", DeptRole: "preparator"},
		},
	}
	putRec := doJSON(t, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", putBody, tenantID, "tenant_admin")
	if putRec.Code != http.StatusOK {
		t.Fatalf("GM-2 expected 200, got %d: %s", putRec.Code, putRec.Body.String())
	}

	// Sanity: the cache must be cold immediately after a write, since GM-2
	// invalidates it.
	if _, hit, err := cache.GetMappings(context.Background(), tenantID); err != nil {
		t.Fatalf("cache get: %v", err)
	} else if hit {
		t.Fatal("expected cache to be cold right after GM-2 (invalidated on write)")
	}

	// GM-I1: first JIT resolution call — this is the cache-miss path,
	// which must populate the cache as a side effect.
	resolveBody := httpadapter.GroupResolutionRequest{Groups: []string{"senior-engineers", "Tender-Admins"}}
	firstRec := doJSON(t, http.MethodPost, "/internal/tenants/"+tenantID.String()+"/group-resolution", resolveBody, tenantID, "")
	if firstRec.Code != http.StatusOK {
		t.Fatalf("GM-I1 (first call) expected 200, got %d: %s", firstRec.Code, firstRec.Body.String())
	}

	var firstResp httpadapter.GroupResolutionResponse
	if err := json.Unmarshal(firstRec.Body.Bytes(), &firstResp); err != nil {
		t.Fatalf("unmarshal first response: %v", err)
	}
	if len(firstResp.DeptRoleMappings) != 1 || firstResp.DeptRoleMappings[0].GroupName != "senior-engineers" {
		t.Fatalf("expected exactly the senior-engineers dept role mapping, got %+v", firstResp.DeptRoleMappings)
	}
	if len(firstResp.DeptMappings) != 0 || len(firstResp.TenantRoleMappings) != 0 {
		t.Fatalf("expected empty (not null) dept/tenant-role arrays, got %+v", firstResp)
	}

	// Cache population: the miss above must have warmed
	// gm:mappings:{tenant}:local with the tenant's FULL mapping snapshot
	// (both senior- and junior-engineers), not just what was asked for.
	snapshot, hit, err := cache.GetMappings(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("cache get after miss: %v", err)
	}
	if !hit {
		t.Fatal("expected the cache-miss resolution to populate gm:mappings:{tenant}:local")
	}
	if len(snapshot.DeptRoleMappings) != 2 {
		t.Fatalf("expected the full 2-mapping snapshot to be cached, got %d entries", len(snapshot.DeptRoleMappings))
	}

	// GM-I1 again, with a DIFFERENT group covered by the same cached
	// snapshot: this must be served from cache (the cache-hit path) and
	// still return the correct, filtered result.
	secondBody := httpadapter.GroupResolutionRequest{Groups: []string{"junior-engineers"}}
	secondRec := doJSON(t, http.MethodPost, "/internal/tenants/"+tenantID.String()+"/group-resolution", secondBody, tenantID, "")
	if secondRec.Code != http.StatusOK {
		t.Fatalf("GM-I1 (second call) expected 200, got %d: %s", secondRec.Code, secondRec.Body.String())
	}

	var secondResp httpadapter.GroupResolutionResponse
	if err := json.Unmarshal(secondRec.Body.Bytes(), &secondResp); err != nil {
		t.Fatalf("unmarshal second response: %v", err)
	}
	if len(secondResp.DeptRoleMappings) != 1 || secondResp.DeptRoleMappings[0].GroupName != "junior-engineers" {
		t.Fatalf("expected exactly the junior-engineers dept role mapping from the cache hit path, got %+v", secondResp.DeptRoleMappings)
	}
}
