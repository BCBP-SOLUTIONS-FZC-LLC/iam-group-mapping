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
	// IsAssignable is now the catalog-authoritative field decoded from CAT-I3
	// is_assignable. These tests verify the field is correctly propagated —
	// not derived locally from Name or IsActive.
	t.Run("catalog says assignable — field is true", func(t *testing.T) {
		r := domain.CatalogRole{ID: uuid.New(), Name: domain.DirectorRoleName, IsActive: true, IsAssignable: true}
		if !r.IsAssignable {
			t.Error("expected IsAssignable field to be true")
		}
	})

	t.Run("catalog says not assignable — field is false (inactive role)", func(t *testing.T) {
		r := domain.CatalogRole{ID: uuid.New(), Name: domain.TenantAdminRoleName, IsActive: false, IsAssignable: false}
		if r.IsAssignable {
			t.Error("expected IsAssignable field to be false")
		}
	})

	t.Run("catalog says not assignable — member role (is_assignable=false from catalog)", func(t *testing.T) {
		r := domain.CatalogRole{ID: uuid.New(), Name: domain.MemberRoleName, IsActive: true, IsAssignable: false}
		if r.IsAssignable {
			t.Error("expected member role IsAssignable field to be false")
		}
	})

	t.Run("catalog says assignable — managing_director", func(t *testing.T) {
		r := domain.CatalogRole{ID: uuid.New(), Name: domain.ManagingDirectorRoleName, IsActive: true, IsAssignable: true}
		if !r.IsAssignable {
			t.Error("expected managing_director IsAssignable field to be true")
		}
	})

	t.Run("catalog says assignable — custom active role", func(t *testing.T) {
		tid := uuid.New()
		r := domain.CatalogRole{ID: uuid.New(), Name: "vp_finance", TenantID: &tid, IsActive: true, IsAssignable: true}
		if !r.IsAssignable {
			t.Error("expected custom active role IsAssignable field to be true")
		}
	})

	t.Run("catalog says not assignable — future custom non-assignable role", func(t *testing.T) {
		tid := uuid.New()
		r := domain.CatalogRole{ID: uuid.New(), Name: "read_only_viewer", TenantID: &tid, IsActive: true, IsAssignable: false}
		if r.IsAssignable {
			t.Error("expected custom non-assignable role IsAssignable field to be false")
		}
	})
}
