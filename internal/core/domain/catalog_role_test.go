package domain_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// TestCatalogRoleNames_HaveExpectedValues pins the platform default role name
// constants so a typo or rename is caught at compile/test time.
func TestCatalogRoleNames_HaveExpectedValues(t *testing.T) {
	cases := []struct {
		constant string
		want     string
	}{
		{domain.TenantOwnerRoleName, "tenant_owner"},
		{domain.TenantAdminRoleName, "tenant_admin"},
		{domain.TenderAdminRoleName, "tender_admin"},
		{domain.MemberRoleName, "member"},
		{domain.DirectorRoleName, "director"},
		{domain.ManagingDirectorRoleName, "managing_director"},
	}
	for _, tc := range cases {
		if tc.constant != tc.want {
			t.Errorf("constant value %q, want %q", tc.constant, tc.want)
		}
	}
}

func TestCatalogRole_IsPlatformDefault(t *testing.T) {
	t.Run("nil TenantID is platform default", func(t *testing.T) {
		r := domain.CatalogRole{ID: uuid.New(), Name: domain.DirectorRoleName}
		if !r.IsPlatformDefault() {
			t.Error("expected IsPlatformDefault=true when TenantID is nil")
		}
	})

	t.Run("non-nil TenantID is tenant custom", func(t *testing.T) {
		tid := uuid.New()
		r := domain.CatalogRole{ID: uuid.New(), Name: "vp_finance", TenantID: &tid}
		if r.IsPlatformDefault() {
			t.Error("expected IsPlatformDefault=false when TenantID is set")
		}
	})
}

func TestCatalogRole_IsAssignable(t *testing.T) {
	t.Run("active non-member role is assignable", func(t *testing.T) {
		r := domain.CatalogRole{ID: uuid.New(), Name: domain.DirectorRoleName, IsActive: true}
		if !r.IsAssignable() {
			t.Error("expected director to be assignable")
		}
	})

	t.Run("inactive role is not assignable", func(t *testing.T) {
		r := domain.CatalogRole{ID: uuid.New(), Name: domain.TenantAdminRoleName, IsActive: false}
		if r.IsAssignable() {
			t.Error("expected inactive role to not be assignable")
		}
	})

	t.Run("member role is never assignable even when active", func(t *testing.T) {
		r := domain.CatalogRole{ID: uuid.New(), Name: domain.MemberRoleName, IsActive: true}
		if r.IsAssignable() {
			t.Error("expected member role to not be assignable")
		}
	})

	t.Run("managing_director is assignable when active", func(t *testing.T) {
		r := domain.CatalogRole{ID: uuid.New(), Name: domain.ManagingDirectorRoleName, IsActive: true}
		if !r.IsAssignable() {
			t.Error("expected managing_director to be assignable")
		}
	})

	t.Run("custom active role is assignable", func(t *testing.T) {
		tid := uuid.New()
		r := domain.CatalogRole{ID: uuid.New(), Name: "vp_finance", TenantID: &tid, IsActive: true}
		if !r.IsAssignable() {
			t.Error("expected custom active role to be assignable")
		}
	})

	t.Run("custom inactive role is not assignable", func(t *testing.T) {
		tid := uuid.New()
		r := domain.CatalogRole{ID: uuid.New(), Name: "vp_finance", TenantID: &tid, IsActive: false}
		if r.IsAssignable() {
			t.Error("expected custom inactive role to not be assignable")
		}
	})
}
