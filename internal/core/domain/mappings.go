package domain

import (
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// maxGroupNameLen is the maximum allowed byte length of a keycloak_group_name.
// Postgres TEXT has no inherent limit, but unbounded lengths serve no
// operational purpose and waste index space; 255 bytes covers every realistic
// Keycloak group name.
const maxGroupNameLen = 255

// NormalizeGroupName is the canonical form a group name is stored and
// looked up in: surrounding whitespace trimmed and Unicode NFC-normalized,
// so a name typed with a combining accent ("e" + U+0301) and one with the
// precomposed character ("é") are the same group — both when written by a
// PUT and when presented by an IdP token to GM-I1. Case is NOT folded
// here — the stored name keeps the admin's spelling; see GroupKey.
func NormalizeGroupName(name string) string {
	return norm.NFC.String(strings.TrimSpace(name))
}

// GroupKey is the case-insensitive match key for a group name: the
// normalized name with full Unicode case folding. It is the single
// case-folding authority for this service — the stored group_key column
// and its unique indexes, the reconcile diff, the request DTOs' duplicate
// checks, and GM-I1's lookup all use it. Folding in Postgres (lower())
// instead would depend on the database's LC_CTYPE: on a C/POSIX-ctype
// database lower() folds only ASCII, so a PUT and a login would disagree
// on whether "Äpfel" and "äpfel" are the same group.
func GroupKey(name string) string {
	// A cases.Caser is stateful and not safe for concurrent use, so one is
	// built per call.
	return cases.Fold().String(NormalizeGroupName(name))
}

// GroupNameFits reports whether name is within the stored-name length
// limit. A longer name can never match a stored mapping.
func GroupNameFits(name string) bool {
	return len(name) <= maxGroupNameLen
}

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
//
// ADR-0009 (Option C): RoleCode (fixed enum) is replaced by RoleID (uuid from
// Catalog) + RoleName (resolved from gm:roles cache for display and owner-guard).
// Validation against Catalog happens in the service layer via validateRoles;
// Validate() here only checks the group name and that RoleID is non-nil.
type GroupTenantRoleMapping struct {
	Base
	KeycloakGroupName string
	RoleID            uuid.UUID
	RoleName          string // resolved from gm:roles cache; empty until enriched
}

// Validate checks field-level invariants for persistence. Catalog role
// existence and assignability are checked separately by the service layer.
func (m GroupTenantRoleMapping) Validate() error {
	if err := validateGroupName(m.KeycloakGroupName); err != nil {
		return err
	}
	if m.RoleID == uuid.Nil {
		return NewError(ErrCodeInvalidRequest, "role_id is required")
	}
	return nil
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
