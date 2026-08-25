package domain

import (
	"strings"
	"time"

	"github.com/google/uuid"
)

// maxGroupNameLen is the maximum allowed byte length of a keycloak_group_name.
// Postgres TEXT has no inherent limit, but unbounded lengths serve no
// operational purpose and waste index space; 255 bytes covers every realistic
// Keycloak group name.
const maxGroupNameLen = 255

// validateGroupName enforces the three character-level invariants that apply
// to every keycloak_group_name before it is persisted:
//   - non-empty after whitespace trim
//   - no null bytes (U+0000) — pgx rejects them with a driver error that
//     surfaces as an unhandled 500 without this guard (EDGE-08)
//   - at most 255 bytes — prevents unbounded-length inputs (EDGE-09)
func validateGroupName(name string) error {
	if strings.TrimSpace(name) == "" {
		return NewError(ErrCodeInvalidRequest, "keycloak_group_name is required")
	}
	if strings.IndexByte(name, 0) >= 0 {
		return NewError(ErrCodeInvalidRequest, "keycloak_group_name must not contain null bytes")
	}
	if len(name) > maxGroupNameLen {
		return NewError(ErrCodeInvalidRequest, "keycloak_group_name must not exceed 255 characters")
	}
	return nil
}

// Base holds the fields common to every entity owned by this service:
// identity, tenant scoping, optimistic-concurrency versioning, and
// timestamps. touch_row() (a PostgreSQL trigger) is the sole writer of
// RecordVersion and UpdatedAt on update.
type Base struct {
	ID            uuid.UUID
	TenantID      uuid.UUID
	RecordVersion int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// GroupDeptRoleMapping maps a Keycloak group name to a department-role
// level within a tenant. Backed by group_dept_role_mappings, unique on
// (tenant_id, keycloak_group_name) — a group maps to at most one dept_role,
// not one per department (GDRM-1: LLD §4.2.1 carries no department
// component on this table at all).
type GroupDeptRoleMapping struct {
	Base
	KeycloakGroupName string
	RoleCode          DeptRole
}

// Validate checks field-level invariants that must hold before a
// GroupDeptRoleMapping is persisted.
func (m GroupDeptRoleMapping) Validate() error {
	if err := validateGroupName(m.KeycloakGroupName); err != nil {
		return err
	}
	if !m.RoleCode.Valid() {
		return NewError(ErrCodeInvalidRequest, "role_code is invalid")
	}
	return nil
}

// GroupTenantRoleMapping maps a Keycloak group name to a tenant-level role
// within a tenant. Backed by group_tenant_role_mappings.
type GroupTenantRoleMapping struct {
	Base
	KeycloakGroupName string
	RoleCode          TenantRole
}

// Validate checks field-level invariants, including the business rule that
// "member" can never be assigned via a group mapping.
func (m GroupTenantRoleMapping) Validate() error {
	if err := validateGroupName(m.KeycloakGroupName); err != nil {
		return err
	}
	if !m.RoleCode.Valid() {
		return NewError(ErrCodeInvalidRequest, "role_code is invalid")
	}
	return ValidateAssignableTenantRole(m.RoleCode)
}

// GroupDeptMapping maps a Keycloak group name to a department within a
// tenant. Backed by group_dept_mappings, unique on (tenant_id,
// keycloak_group_name, department_id) — unlike GroupDeptRoleMapping, a
// group may map to more than one department (GDM-1). department_id is a
// cross-*service* reference to the Catalog Service's departments(id)
// (LLD §4.2.3) — validated against the Catalog Service before being
// persisted (see GM-4), not against a local FK.
type GroupDeptMapping struct {
	Base
	KeycloakGroupName string
	DepartmentID      uuid.UUID
}

// Validate checks field-level invariants that must hold before a
// GroupDeptMapping is persisted. Catalog existence/activeness is checked
// separately by the service layer, since it requires an outbound call.
func (m GroupDeptMapping) Validate() error {
	if err := validateGroupName(m.KeycloakGroupName); err != nil {
		return err
	}
	if m.DepartmentID == uuid.Nil {
		return NewError(ErrCodeInvalidRequest, "department_id is required")
	}
	return nil
}

// DepartmentValidity is the Catalog Service's verdict on a single
// department: whether it exists and whether it is currently active. It is
// the unit cached under the gm:departments cache key, sourced from
// GET /api/v1/internal/departments (CAT-I1).
type DepartmentValidity struct {
	ID     uuid.UUID
	Code   string
	Name   string
	Active bool
}

// GroupResolution is the result of resolving a set of IdP group names to
// their configured mappings for a tenant (GM-I1). All three slices default
// to empty (never nil) so JSON serialization always emits "[]" rather than
// "null".
type GroupResolution struct {
	DeptMappings       []GroupDeptMapping
	DeptRoleMappings   []GroupDeptRoleMapping
	TenantRoleMappings []GroupTenantRoleMapping
}

// NewGroupResolution builds a GroupResolution with all slices initialized
// to non-nil empty slices.
func NewGroupResolution() GroupResolution {
	return GroupResolution{
		DeptMappings:       []GroupDeptMapping{},
		DeptRoleMappings:   []GroupDeptRoleMapping{},
		TenantRoleMappings: []GroupTenantRoleMapping{},
	}
}
