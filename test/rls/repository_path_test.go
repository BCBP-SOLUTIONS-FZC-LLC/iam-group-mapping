//go:build rls

package rls

import (
	"context"
	"testing"

	"github.com/google/uuid"

	pgdomain "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/domain"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// newProductionShapedPool builds an app-role pool configured the way
// cmd/group-mapping/main.go configures it (GUCProvider +
// PGBouncerMode), single-connection so every transaction below reuses one
// physical connection. The other tests in this package bind app.tenant_id
// by hand; these exercise the real injection path, withTenantTx →
// pgcommon.WithGUCSet → RunInTx, so a regression there (or a dropped
// GUCProvider) fails here.
func newProductionShapedPool(ctx context.Context, t *testing.T) *pgcommon.Pool {
	t.Helper()
	pool, err := pgcommon.NewPool(ctx, pgcommon.Config{
		DSN:           appDSN,
		MaxConns:      1,
		MinConns:      1,
		PGBouncerMode: true,
		GUCProvider:   pgcommon.GUCSetFromContext,
	})
	if err != nil {
		t.Fatalf("connect app pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestRLS_RepositoryPath_IsolatesTenants(t *testing.T) {
	ctx := context.Background()
	pool := newProductionShapedPool(ctx, t)
	repo := postgres.NewGroupTenantRoleRepository(pool)
	resolver := postgres.NewGroupResolutionRepository(pool)
	tenantA, tenantB := uuid.New(), uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantA, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "Owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName}}); err != nil {
		t.Fatalf("write tenant A: %v", err)
	}
	if _, _, err := repo.ReplaceMappings(ctx, tenantB, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "Owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName}}); err != nil {
		t.Fatalf("write tenant B: %v", err)
	}

	got, err := repo.GetMappings(ctx, tenantB)
	if err != nil {
		t.Fatalf("read tenant B: %v", err)
	}
	// RoleName is never stored in the DB (ADR-0009: only role_id is persisted);
	// compare by RoleID instead.
	if len(got) != 1 || got[0].TenantID != tenantB || got[0].RoleID != uuid.MustParse("00000001-0000-0000-0000-000000000002") {
		t.Fatalf("tenant B saw %+v", got)
	}

	res, err := resolver.ResolveGroups(ctx, tenantA, []string{"OWNERS"})
	if err != nil {
		t.Fatalf("resolve tenant A: %v", err)
	}
	if len(res.TenantRoleMappings) != 1 || res.TenantRoleMappings[0].TenantID != tenantA {
		t.Fatalf("tenant A resolution leaked or missed: %+v", res.TenantRoleMappings)
	}

	// The offboarding delete is RLS-scoped too: purging B leaves A intact.
	if _, delErr := repo.DeleteTenantMappings(ctx, tenantB); delErr != nil {
		t.Fatalf("delete tenant B: %v", delErr)
	}
	if got, err = repo.GetMappings(ctx, tenantA); err != nil || len(got) != 1 {
		t.Fatalf("tenant A after purging B: %+v, err=%v", got, err)
	}
}

// TestRLS_DeletePolicy_CannotReachOtherTenant: a DELETE with tenant A's GUC
// bound cannot remove tenant B's rows even when it names them by id.
func TestRLS_DeletePolicy_CannotReachOtherTenant(t *testing.T) {
	ctx := context.Background()
	pool := newProductionShapedPool(ctx, t)
	repo := postgres.NewGroupDeptRepository(pool)
	tenantA, tenantB := uuid.New(), uuid.New()

	rows, _, err := repo.ReplaceMappings(ctx, tenantB, []domain.GroupDeptMapping{{KeycloakGroupName: "eng", DepartmentID: uuid.New()}})
	if err != nil {
		t.Fatalf("write tenant B: %v", err)
	}
	victim := rows[0].ID

	var deleted int64
	err = pgcommon.RunInTx(pgcommon.WithGUCSet(ctx, pgdomain.GUCSet{TenantID: tenantA.String()}), pool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		tag, execErr := tx.Exec(ctx, `DELETE FROM group_dept_mappings WHERE id = $1`, victim)
		deleted = tag.RowsAffected()
		return execErr
	})
	if err != nil {
		t.Fatalf("delete as tenant A: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("tenant A deleted %d of tenant B's rows", deleted)
	}
	if got, err := repo.GetMappings(ctx, tenantB); err != nil || len(got) != 1 {
		t.Fatalf("tenant B after cross-tenant delete attempt: %+v, err=%v", got, err)
	}
}
