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
		// gincommon.ProtectedMiddlewares (applied only to the public
		// tenant-admin group, see router.go) requires both x-user-id and
		// x-tenant-id to be present; roles come from x-tenant-roles.
		req.Header.Set("X-User-Id", uuid.NewString())
		req.Header.Set("X-Tenant-Roles", roles)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// TestE2E_ConfigureThenResolve_AlwaysReadsLive exercises the exact flow
// called out by the LLD:
//
//	GM-2 -> GM-I1 -> JIT resolution, live every time
//
// LLD §6.2 (decision GM-D3) deliberately excludes GM-I1 from
// gm:mappings:{tenant}:local: that cache backs the GM-1/GM-3/GM-6 admin
// reads only. So unlike a typical cache-aside flow, resolution must stay
// correct and NEVER populate or consult the cache, even across repeated
// calls for the same tenant.
func TestE2E_ConfigureThenResolve_AlwaysReadsLive(t *testing.T) {
	tenantID := uuid.New()

	// GM-2: configure department-role mappings for this tenant.
	putBody := httpadapter.DeptRoleMappingListRequest{
		Mappings: []httpadapter.DeptRoleMappingInput{
			{KeycloakGroupName: "senior-engineers", RoleCode: "reviewer"},
			{KeycloakGroupName: "junior-engineers", RoleCode: "preparator"},
		},
	}
	putRec := doJSON(t, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", putBody, tenantID, "tenant_admin")
	if putRec.Code != http.StatusOK {
		t.Fatalf("GM-2 expected 200, got %d: %s", putRec.Code, putRec.Body.String())
	}

	// Sanity: the mappings cache must be cold right after a write, since
	// GM-2 invalidates it.
	if _, hit, err := cache.GetMappings(context.Background(), tenantID); err != nil {
		t.Fatalf("cache get: %v", err)
	} else if hit {
		t.Fatal("expected cache to be cold right after GM-2 (invalidated on write)")
	}

	// GM-I1: first JIT resolution call.
	resolveBody := httpadapter.GroupResolutionRequest{Groups: []string{"senior-engineers", "Tender-Admins"}}
	firstRec := doJSON(t, http.MethodPost, "/internal/tenants/"+tenantID.String()+"/group-resolution", resolveBody, tenantID, "")
	if firstRec.Code != http.StatusOK {
		t.Fatalf("GM-I1 (first call) expected 200, got %d: %s", firstRec.Code, firstRec.Body.String())
	}

	var firstResp httpadapter.GroupResolutionResponse
	if err := json.Unmarshal(firstRec.Body.Bytes(), &firstResp); err != nil {
		t.Fatalf("unmarshal first response: %v", err)
	}
	if len(firstResp.DeptRoleMappings) != 1 || firstResp.DeptRoleMappings[0].KeycloakGroupName != "senior-engineers" {
		t.Fatalf("expected exactly the senior-engineers dept role mapping, got %+v", firstResp.DeptRoleMappings)
	}
	if len(firstResp.DeptMappings) != 0 || len(firstResp.TenantRoleMappings) != 0 {
		t.Fatalf("expected empty (not null) dept/tenant-role arrays, got %+v", firstResp)
	}

	// GM-I1 must NOT populate gm:mappings:{tenant}:local as a side effect —
	// that cache is reserved for GM-1/GM-3/GM-6 admin reads (LLD §6.2).
	if _, hit, err := cache.GetMappings(context.Background(), tenantID); err != nil {
		t.Fatalf("cache get after first resolution: %v", err)
	} else if hit {
		t.Fatal("GM-I1 must never populate gm:mappings:{tenant}:local")
	}

	// GM-I1 again, with a DIFFERENT group: since resolution is always a
	// live read, this must still return the correct, filtered result even
	// though nothing was ever cached.
	secondBody := httpadapter.GroupResolutionRequest{Groups: []string{"junior-engineers"}}
	secondRec := doJSON(t, http.MethodPost, "/internal/tenants/"+tenantID.String()+"/group-resolution", secondBody, tenantID, "")
	if secondRec.Code != http.StatusOK {
		t.Fatalf("GM-I1 (second call) expected 200, got %d: %s", secondRec.Code, secondRec.Body.String())
	}

	var secondResp httpadapter.GroupResolutionResponse
	if err := json.Unmarshal(secondRec.Body.Bytes(), &secondResp); err != nil {
		t.Fatalf("unmarshal second response: %v", err)
	}
	if len(secondResp.DeptRoleMappings) != 1 || secondResp.DeptRoleMappings[0].KeycloakGroupName != "junior-engineers" {
		t.Fatalf("expected exactly the junior-engineers dept role mapping from the live read, got %+v", secondResp.DeptRoleMappings)
	}

	// And the cache must still be untouched after the second live read too.
	if _, hit, err := cache.GetMappings(context.Background(), tenantID); err != nil {
		t.Fatalf("cache get after second resolution: %v", err)
	} else if hit {
		t.Fatal("GM-I1 must never populate gm:mappings:{tenant}:local, even on repeated calls")
	}
}

// TestE2E_ConfigureThenList_PopulatesAndHitsAdminCache exercises the GM-D3
// counterpart to the resolution flow above: gm:mappings:{tenant}:local DOES
// back the GM-1 admin read, and a subsequent GM-1 call for the same tenant
// must be served from that warm cache.
func TestE2E_ConfigureThenList_PopulatesAndHitsAdminCache(t *testing.T) {
	tenantID := uuid.New()

	putBody := httpadapter.DeptRoleMappingListRequest{
		Mappings: []httpadapter.DeptRoleMappingInput{
			{KeycloakGroupName: "owners", RoleCode: "reviewer"},
		},
	}
	putRec := doJSON(t, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", putBody, tenantID, "tenant_admin")
	if putRec.Code != http.StatusOK {
		t.Fatalf("GM-2 expected 200, got %d: %s", putRec.Code, putRec.Body.String())
	}

	if _, hit, err := cache.GetMappings(context.Background(), tenantID); err != nil {
		t.Fatalf("cache get: %v", err)
	} else if hit {
		t.Fatal("expected cache to be cold right after GM-2 (invalidated on write)")
	}

	// GM-2's invalidation leaves a short-lived fence (valkey.Cache
	// InvalidateMappings) that deliberately stops reads from repopulating
	// the cache for a few seconds, so a reader holding a pre-write
	// snapshot cannot re-poison it. Expire it here rather than sleeping.
	if err := redisC.Del(context.Background(), "gm:mappings:"+tenantID.String()+":local").Err(); err != nil {
		t.Fatalf("expire invalidation fence: %v", err)
	}

	// GM-1: first admin read — cache-miss path, must populate the cache.
	firstRec := doJSON(t, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", nil, tenantID, "tenant_admin")
	if firstRec.Code != http.StatusOK {
		t.Fatalf("GM-1 (first call) expected 200, got %d: %s", firstRec.Code, firstRec.Body.String())
	}

	if _, hit, err := cache.GetMappings(context.Background(), tenantID); err != nil {
		t.Fatalf("cache get after GM-1 miss: %v", err)
	} else if !hit {
		t.Fatal("expected the GM-1 cache-miss read to populate gm:mappings:{tenant}:local")
	}

	// GM-1 again: cache-hit path, must still return the correct mapping.
	secondRec := doJSON(t, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", nil, tenantID, "tenant_admin")
	if secondRec.Code != http.StatusOK {
		t.Fatalf("GM-1 (second call) expected 200, got %d: %s", secondRec.Code, secondRec.Body.String())
	}

	var secondResp httpadapter.DeptRoleMappingListResponse
	if err := json.Unmarshal(secondRec.Body.Bytes(), &secondResp); err != nil {
		t.Fatalf("unmarshal second response: %v", err)
	}
	if len(secondResp.Mappings) != 1 || secondResp.Mappings[0].KeycloakGroupName != "owners" {
		t.Fatalf("expected exactly the owners dept role mapping from the cache-hit path, got %+v", secondResp.Mappings)
	}
}

// TestE2E_OnlyOwnerManagesOwnerMappings exercises the ownership rule over
// the full stack (gateway headers → handler → service → real Postgres,
// guard evaluated under the reconcile lock): a tenant_admin can neither
// grant tenant_owner nor strip it by omission, while a tenant_owner can.
func TestE2E_OnlyOwnerManagesOwnerMappings(t *testing.T) {
	tenantID := uuid.New()
	path := "/api/v1/tenants/" + tenantID.String() + "/group-mappings/tenant-roles"
	body := func(entries ...httpadapter.TenantRoleMappingInput) httpadapter.TenantRoleMappingListRequest {
		return httpadapter.TenantRoleMappingListRequest{Mappings: entries}
	}
	owners := httpadapter.TenantRoleMappingInput{KeycloakGroupName: "owners", RoleID: "00000001-0000-0000-0000-000000000001"}
	admins := httpadapter.TenantRoleMappingInput{KeycloakGroupName: "admins", RoleID: "00000001-0000-0000-0000-000000000002"}

	if rec := doJSON(t, http.MethodPut, path, body(owners, admins), tenantID, "tenant_owner"); rec.Code != http.StatusOK {
		t.Fatalf("owner seeding owner mapping: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	escalate := httpadapter.TenantRoleMappingInput{KeycloakGroupName: "admins", RoleID: "00000001-0000-0000-0000-000000000001"}
	if rec := doJSON(t, http.MethodPut, path, body(owners, escalate), tenantID, "tenant_admin"); rec.Code != http.StatusForbidden {
		t.Fatalf("admin promoting a group to owner: expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, http.MethodPut, path, body(admins), tenantID, "tenant_admin"); rec.Code != http.StatusForbidden {
		t.Fatalf("admin dropping the owner mapping: expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	ops := httpadapter.TenantRoleMappingInput{KeycloakGroupName: "ops", RoleID: "00000001-0000-0000-0000-000000000003"}
	if rec := doJSON(t, http.MethodPut, path, body(owners, admins, ops), tenantID, "tenant_admin"); rec.Code != http.StatusOK {
		t.Fatalf("admin changing non-owner mappings: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, http.MethodPut, path, body(admins), tenantID, "tenant_owner"); rec.Code != http.StatusOK {
		t.Fatalf("owner removing the owner mapping: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestE2E_NonASCIIGroupNames_ResolveAcrossCaseAndNormalization verifies a
// group stored with a decomposed accent ("A" + U+0308) and upper-case is
// resolved by a login presenting the precomposed, lower-case spelling —
// case folded by domain.GroupKey (the stored group_key), Unicode by NFC on write
// and on lookup.
func TestE2E_NonASCIIGroupNames_ResolveAcrossCaseAndNormalization(t *testing.T) {
	tenantID := uuid.New()
	put := httpadapter.DeptRoleMappingListRequest{Mappings: []httpadapter.DeptRoleMappingInput{
		{KeycloakGroupName: "ÄRZTE", RoleCode: "reviewer"},
	}}
	if rec := doJSON(t, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", put, tenantID, "tenant_admin"); rec.Code != http.StatusOK {
		t.Fatalf("PUT expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec := doJSON(t, http.MethodPost, "/internal/tenants/"+tenantID.String()+"/group-resolution",
		httpadapter.GroupResolutionRequest{Groups: []string{"ärzte"}}, tenantID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GM-I1 expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp httpadapter.GroupResolutionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.DeptRoleMappings) != 1 {
		t.Fatalf("expected the ÄRZTE mapping to resolve for \"ärzte\", got %+v", resp.DeptRoleMappings)
	}
}
