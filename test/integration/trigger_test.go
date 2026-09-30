//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// TestTrigger_NewRow_RecordVersionIsOne verifies that a freshly inserted
// mapping row has record_version = 1 (the DB column DEFAULT).
func TestTrigger_NewRow_RecordVersionIsOne(t *testing.T) {
	t.Parallel()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantID := uuid.New()

	result, _, err := repo.ReplaceMappings(context.Background(), tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "new-group", RoleCode: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("ReplaceMappings: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 result, got %d", len(result))
	}
	if result[0].RecordVersion != 1 {
		t.Errorf("expected RecordVersion=1 for new row, got %d", result[0].RecordVersion)
	}
}

// TestTrigger_ReconcileRetainedRow_RecordVersionStaysOne verifies that
// the reconcile's retain path (same lowercase group name already in DB)
// does not delete+re-insert the row, so record_version stays at 1.
// The deptRoleKey function uses strings.ToLower for reconcile identity, so
// a row that is "retained" is never touched and its record_version is
// never incremented by the DB trigger.
func TestTrigger_ReconcileRetainedRow_RecordVersionStaysOne(t *testing.T) {
	t.Parallel()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantID := uuid.New()
	ctx := context.Background()

	// Insert a row
	first, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "stable-grp", RoleCode: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("first ReplaceMappings: %v", err)
	}
	if first[0].RecordVersion != 1 {
		t.Fatalf("expected RecordVersion=1 for new row, got %d", first[0].RecordVersion)
	}

	// Re-PUT with the same group name (retained by reconcile — no DB write at all)
	second, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "stable-grp", RoleCode: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("second (retained) ReplaceMappings: %v", err)
	}
	if second[0].RecordVersion != 1 {
		t.Errorf("retained row: expected RecordVersion still 1, got %d", second[0].RecordVersion)
	}
}

// TestTrigger_IdenticalWrite_RecordVersionUnchanged verifies that the
// touch_row() trigger's WHEN (OLD.* IS DISTINCT FROM NEW.*) guard fires only
// when data actually changes. An identical PUT must not increment
// record_version.
func TestTrigger_IdenticalWrite_RecordVersionUnchanged(t *testing.T) {
	t.Parallel()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantID := uuid.New()
	ctx := context.Background()

	mapping := []domain.GroupDeptRoleMapping{{KeycloakGroupName: "stable-grp", RoleCode: domain.Reviewer}}

	first, _, err := repo.ReplaceMappings(ctx, tenantID, mapping)
	if err != nil {
		t.Fatalf("first ReplaceMappings: %v", err)
	}

	// Identical write — trigger WHEN clause should skip the update
	second, _, err := repo.ReplaceMappings(ctx, tenantID, mapping)
	if err != nil {
		t.Fatalf("second (identical) ReplaceMappings: %v", err)
	}

	if first[0].RecordVersion != second[0].RecordVersion {
		t.Errorf("record_version must not change on no-op write: was %d, now %d",
			first[0].RecordVersion, second[0].RecordVersion)
	}
}

// TestTrigger_DeleteAndReinsert_FreshRecordVersion verifies that after a
// group name is removed (cleared) and then re-added in a subsequent PUT,
// the new row gets record_version=1 (a fresh INSERT, not an UPDATE).
func TestTrigger_DeleteAndReinsert_FreshRecordVersion(t *testing.T) {
	t.Parallel()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantID := uuid.New()
	ctx := context.Background()

	// Insert a row
	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "ephemeral-grp", RoleCode: domain.Preparator},
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}

	// Clear it (empty PUT → DELETE)
	if _, _, err := repo.ReplaceMappings(ctx, tenantID, nil); err != nil {
		t.Fatalf("clear: %v", err)
	}

	// Re-insert — a brand-new row, record_version must be 1
	reinserted, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "ephemeral-grp", RoleCode: domain.Approver},
	})
	if err != nil {
		t.Fatalf("reinsert: %v", err)
	}
	if reinserted[0].RecordVersion != 1 {
		t.Errorf("expected record_version=1 for re-inserted row, got %d", reinserted[0].RecordVersion)
	}
}

// TestTrigger_ServerAssignedFields_NonZero verifies that the PUT 200
// response includes non-zero server-assigned fields: ID, TenantID,
// CreatedAt, UpdatedAt (populated by the DB, not client-supplied).
func TestTrigger_ServerAssignedFields_NonZero(t *testing.T) {
	t.Parallel()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantID := uuid.New()

	result, _, err := repo.ReplaceMappings(context.Background(), tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "assigned-grp", RoleCode: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("ReplaceMappings: %v", err)
	}
	row := result[0]
	if row.ID == uuid.Nil {
		t.Error("expected non-nil ID from DB")
	}
	if row.TenantID != tenantID {
		t.Errorf("expected TenantID=%v, got %v", tenantID, row.TenantID)
	}
	if row.CreatedAt.IsZero() {
		t.Error("expected non-zero CreatedAt")
	}
	if row.UpdatedAt.IsZero() {
		t.Error("expected non-zero UpdatedAt")
	}
}
