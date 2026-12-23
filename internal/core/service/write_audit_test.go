package service_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// Each Replace* hands its repository exactly one AuditRecord on ctx, with
// the entry type, the reconciling user, and the desired set's distinct
// group names (iam-adopters guide §5.4).
func TestReplace_AttachesTheWriteAuditRecord(t *testing.T) {
	dept := uuid.New()
	d := newTestDepsWithMetrics(t, dept)
	tenantID := uuid.New()
	actor := domain.Actor{UserID: uuid.NewString(), Roles: []string{"tenant_owner"}}
	ctx := context.Background()

	if _, err := d.svc.ReplaceDeptRoleMappings(ctx, tenantID, actor, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.svc.ReplaceDeptMappings(ctx, tenantID, actor, []domain.GroupDeptMapping{
		{KeycloakGroupName: "eng", DepartmentID: dept},
		{KeycloakGroupName: "ops", DepartmentID: dept},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.svc.ReplaceTenantRoleMappings(ctx, tenantID, actor, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		records   []port.AuditRecord
		entryType string
		names     []string
	}{
		{d.deptRoleRepo.auditRecords, port.AuditEntryDeptRolesChanged, []string{"reviewers"}},
		{d.deptRepo.auditRecords, port.AuditEntryDeptsChanged, []string{"eng", "ops"}},
		{d.tenantRoleRepo.auditRecords, port.AuditEntryTenantRolesChanged, []string{"admins"}},
	}
	for _, tc := range cases {
		if len(tc.records) != 1 {
			t.Fatalf("%s: expected one record, got %d", tc.entryType, len(tc.records))
		}
		rec := tc.records[0]
		if rec.EntryType != tc.entryType || rec.Action != "update" || rec.SourceEventType != port.AuditSourceEventGroupMappingChanged ||
			rec.ActorUserID != actor.UserID || rec.KeyParts != nil || !rec.OccurredAt.IsZero() {
			t.Fatalf("%s: unexpected record %+v", tc.entryType, rec)
		}
		if !reflect.DeepEqual(rec.Metadata["group_names"], tc.names) || rec.Metadata["mapping_count"] != len(tc.names) {
			t.Fatalf("%s: unexpected metadata %v", tc.entryType, rec.Metadata)
		}
	}
}

// A GM-4 desired set may map one group to several departments: its name is
// listed once.
func TestReplaceDeptMappings_AuditGroupNamesAreDistinct(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	d := newTestDepsWithMetrics(t, a, b)
	if _, err := d.svc.ReplaceDeptMappings(context.Background(), uuid.New(), testOwner, []domain.GroupDeptMapping{
		{KeycloakGroupName: "eng", DepartmentID: a},
		{KeycloakGroupName: "eng", DepartmentID: b},
	}); err != nil {
		t.Fatal(err)
	}
	md := d.deptRepo.auditRecords[0].Metadata
	if !reflect.DeepEqual(md["group_names"], []string{"eng"}) || md["mapping_count"] != 1 {
		t.Fatalf("unexpected metadata %v", md)
	}
}
