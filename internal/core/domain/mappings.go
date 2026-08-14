package domain

import (
	"strings"
	"time"

	"github.com/google/uuid"
)

// Base holds the fields common to every entity owned by this service:
// identity, tenant scoping, optimistic-concurrency versioning, and
// timestamps. touch_row() (a PostgreSQL trigger) is the sole writer of
// RecordVersion and UpdatedAt on update.
type Base struct {
	ID            uuid.UUID
	TenantID      uuid.UUID
	RecordVersion int
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// GroupDeptRoleMapping maps an IdP group name to a (department, dept_role)
// pair within a tenant. Backed by group_dept_role_mappings.
type GroupDeptRoleMapping struct {
	Base
	GroupName  string
	Department string
	DeptRole   DeptRole
}

// Validate checks field-level invariants that must hold before a
// GroupDeptRoleMapping is persisted.
func (m GroupDeptRoleMapping) Validate() error {
	if strings.TrimSpace(m.GroupName) == "" {
		return NewError(ErrCodeInvalidRequest, "group_name is required")
	}
	if strings.TrimSpace(m.Department) == "" {
		return NewError(ErrCodeInvalidRequest, "department is required")
	}
	if !m.DeptRole.Valid() {
		return NewError(ErrCodeInvalidRequest, "dept_role is invalid")
	}
	return nil
}

// GroupTenantRoleMapping maps an IdP group name to a tenant_role within a
// tenant. Backed by group_tenant_role_mappings.
type GroupTenantRoleMapping struct {
	Base
	GroupName  string
	TenantRole TenantRole
}

// Validate checks field-level invariants, including the business rule that
// "member" can never be assigned via a group mapping.
func (m GroupTenantRoleMapping) Validate() error {
	if strings.TrimSpace(m.GroupName) == "" {
		return NewError(ErrCodeInvalidRequest, "group_name is required")
	}
	if !m.TenantRole.Valid() {
		return NewError(ErrCodeInvalidRequest, "role_code is invalid")
	}
	return ValidateAssignableTenantRole(m.TenantRole)
}

// GroupDeptMapping maps an IdP group name to a department within a tenant.
// Backed by group_dept_mappings. Unlike GroupDeptRoleMapping, the
// department referenced here is validated against the Catalog Service
// before being persisted (see GM-4).
type GroupDeptMapping struct {
	Base
	GroupName  string
	Department string
}

// Validate checks field-level invariants that must hold before a
// GroupDeptMapping is persisted. Catalog existence/activeness is checked
// separately by the service layer, since it requires an outbound call.
func (m GroupDeptMapping) Validate() error {
	if strings.TrimSpace(m.GroupName) == "" {
		return NewError(ErrCodeInvalidRequest, "group_name is required")
	}
	if strings.TrimSpace(m.Department) == "" {
		return NewError(ErrCodeInvalidRequest, "department is required")
	}
	return nil
}

// DepartmentValidity is the Catalog Service's verdict on a single
// department code: whether it exists and whether it is currently active.
// It is the unit cached under the gm:departments cache key.
type DepartmentValidity struct {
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
