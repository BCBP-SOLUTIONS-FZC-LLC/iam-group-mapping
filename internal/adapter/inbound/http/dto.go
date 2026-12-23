// Package http implements the inbound Gin adapter for
// group-mapping-jit-config: the tenant-admin configuration APIs
// (GM-1..GM-6), the internal JIT resolution API (GM-I1), and the
// liveness/readiness health checks. It depends only on
// internal/core/port and internal/core/domain, plus platform-gincommon for
// request-context extraction, RBAC, and RFC 9457 Problem Details responses.
package http

import (
	"time"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/problem"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// DeptRoleMappingDTO is the wire representation of a
// domain.GroupDeptRoleMapping.
type DeptRoleMappingDTO struct {
	ID                string    `json:"id"`
	TenantID          string    `json:"tenant_id"`
	KeycloakGroupName string    `json:"keycloak_group_name"`
	RoleCode          string    `json:"role_code"`
	RecordVersion     int64     `json:"record_version"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// DeptRoleMappingInput is a single entry of a GM-2 request body.
type DeptRoleMappingInput struct {
	KeycloakGroupName string `json:"keycloak_group_name" binding:"required"`
	RoleCode          string `json:"role_code" binding:"required"`
}

// DeptRoleMappingListRequest is the GM-2 request body (LLD §5.1: every
// GM-2/GM-4/GM-5 body shares the "mappings" envelope key). "mappings" is
// required: a PUT is a full replacement, so a missing or misspelled key
// must be a 400, never an implicit "delete everything" (send an explicit
// [] for that). max=500 caps entries per request: the 1 MiB body limit
// alone admits ~10k mappings — one oversized reconcile transaction (and,
// for GM-4, one oversized Catalog validation) per request. The same
// envelope tags apply to the GM-4/GM-5 bodies below; GM-I1 caps groups at
// 1000.
type DeptRoleMappingListRequest struct {
	Mappings []DeptRoleMappingInput `json:"mappings" binding:"required,max=500,dive"`
}

// DeptRoleMappingListResponse is the GM-1/GM-2 response body.
type DeptRoleMappingListResponse struct {
	Mappings []DeptRoleMappingDTO `json:"mappings"`
}

// DeptMappingDTO is the wire representation of a domain.GroupDeptMapping.
type DeptMappingDTO struct {
	ID                string    `json:"id"`
	TenantID          string    `json:"tenant_id"`
	KeycloakGroupName string    `json:"keycloak_group_name"`
	DepartmentID      string    `json:"department_id"`
	RecordVersion     int64     `json:"record_version"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// DeptMappingInput is a single entry of a GM-4 request body. DepartmentID
// is a cross-*service* reference to the Catalog Service's departments(id)
// (LLD §4.2.3) — bound as a string and parsed explicitly so a malformed
// UUID produces INVALID_REQUEST rather than a silently-zeroed value.
type DeptMappingInput struct {
	KeycloakGroupName string `json:"keycloak_group_name" binding:"required"`
	DepartmentID      string `json:"department_id" binding:"required"`
}

// DeptMappingListRequest is the GM-4 request body.
type DeptMappingListRequest struct {
	Mappings []DeptMappingInput `json:"mappings" binding:"required,max=500,dive"`
}

// DeptMappingListResponse is the GM-3/GM-4 response body.
type DeptMappingListResponse struct {
	Mappings []DeptMappingDTO `json:"mappings"`
}

// TenantRoleMappingDTO is the wire representation of a
// domain.GroupTenantRoleMapping.
//
// ADR-0009 (Option C): role_code (fixed enum string) is replaced by role_id
// (uuid from Catalog), role_name and role_display_name (resolved from
// gm:roles cache). Callers that previously matched on role_code must switch
// to role_name.
type TenantRoleMappingDTO struct {
	ID                string    `json:"id"`
	TenantID          string    `json:"tenant_id"`
	KeycloakGroupName string    `json:"keycloak_group_name"`
	RoleID            string    `json:"role_id"`
	RoleName          string    `json:"role_name"`
	RoleDisplayName   string    `json:"role_display_name"`
	RecordVersion     int64     `json:"record_version"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// TenantRoleMappingInput is a single entry of a GM-5 request body.
// ADR-0009: accepts role_id (UUID from Catalog) instead of role_code string.
type TenantRoleMappingInput struct {
	KeycloakGroupName string `json:"keycloak_group_name" binding:"required"`
	RoleID            string `json:"role_id" binding:"required"`
}

// TenantRoleMappingListRequest is the GM-5 request body.
type TenantRoleMappingListRequest struct {
	Mappings []TenantRoleMappingInput `json:"mappings" binding:"required,max=500,dive"`
}

// TenantRoleMappingListResponse is the GM-5/GM-6 response body.
type TenantRoleMappingListResponse struct {
	Mappings []TenantRoleMappingDTO `json:"mappings"`
}

// GroupResolutionRequest is the GM-I1 request body.
// groups is capped at 1000: callers with more Keycloak groups MUST truncate
// before sending — a body with >1000 names returns 400 VALIDATION_FAILED.
// SLO: ≤50ms p99, ≤200ms p99.9 (live Postgres read, no cache on this path).
type GroupResolutionRequest struct {
	Groups []string `json:"groups" binding:"required,max=1000"`
}

// GroupResolutionResponse is the GM-I1 response body — the one endpoint
// whose shape is NOT the generic "mappings" envelope, since it resolves
// across all three tables at once (LLD §5.1/§5.4). All three fields are
// always emitted as "[]" rather than "null" when empty.
type GroupResolutionResponse struct {
	DeptMappings       []DeptMappingDTO       `json:"dept_mappings"`
	DeptRoleMappings   []DeptRoleMappingDTO   `json:"dept_role_mappings"`
	TenantRoleMappings []TenantRoleMappingDTO `json:"tenant_role_mappings"`
}

func toDeptRoleMappingDTO(m domain.GroupDeptRoleMapping) DeptRoleMappingDTO {
	return DeptRoleMappingDTO{
		ID:                m.ID.String(),
		TenantID:          m.TenantID.String(),
		KeycloakGroupName: m.KeycloakGroupName,
		RoleCode:          m.RoleCode.String(),
		RecordVersion:     m.RecordVersion,
		CreatedAt:         m.CreatedAt,
		UpdatedAt:         m.UpdatedAt,
	}
}

func toDeptRoleMappingDTOs(mappings []domain.GroupDeptRoleMapping) []DeptRoleMappingDTO {
	out := make([]DeptRoleMappingDTO, len(mappings))
	for i, m := range mappings {
		out[i] = toDeptRoleMappingDTO(m)
	}
	return out
}

func toDeptMappingDTO(m domain.GroupDeptMapping) DeptMappingDTO {
	return DeptMappingDTO{
		ID:                m.ID.String(),
		TenantID:          m.TenantID.String(),
		KeycloakGroupName: m.KeycloakGroupName,
		DepartmentID:      m.DepartmentID.String(),
		RecordVersion:     m.RecordVersion,
		CreatedAt:         m.CreatedAt,
		UpdatedAt:         m.UpdatedAt,
	}
}

func toDeptMappingDTOs(mappings []domain.GroupDeptMapping) []DeptMappingDTO {
	out := make([]DeptMappingDTO, len(mappings))
	for i, m := range mappings {
		out[i] = toDeptMappingDTO(m)
	}
	return out
}

func toTenantRoleMappingDTO(m domain.GroupTenantRoleMapping) TenantRoleMappingDTO {
	return TenantRoleMappingDTO{
		ID:                m.ID.String(),
		TenantID:          m.TenantID.String(),
		KeycloakGroupName: m.KeycloakGroupName,
		RoleID:            m.RoleID.String(),
		RoleName:          m.RoleName,
		RecordVersion:     m.RecordVersion,
		CreatedAt:         m.CreatedAt,
		UpdatedAt:         m.UpdatedAt,
	}
}

func toTenantRoleMappingDTOs(mappings []domain.GroupTenantRoleMapping) []TenantRoleMappingDTO {
	out := make([]TenantRoleMappingDTO, len(mappings))
	for i, m := range mappings {
		out[i] = toTenantRoleMappingDTO(m)
	}
	return out
}

// checkNoDuplicateDeptRoleKeys returns INVALID_REQUEST if any
// keycloak_group_name appears more than once in a GM-2 request body.
// Names compare by domain.GroupKey, matching GM-I1 resolution, the
// reconcile key, and the DB's unique (tenant_id, group_key) index
// (0001_init) — "Admins" and "admins" are the same group
// (GM2-VAL-07).
func checkNoDuplicateDeptRoleKeys(mappings []domain.GroupDeptRoleMapping) error {
	seen := make(map[string]struct{}, len(mappings))
	for _, m := range mappings {
		key := domain.GroupKey(m.KeycloakGroupName)
		if _, dup := seen[key]; dup {
			return domain.NewError(domain.ErrCodeInvalidRequest,
				"duplicate keycloak_group_name in request: "+m.KeycloakGroupName)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// checkNoDuplicateDeptKeys returns INVALID_REQUEST if any
// (keycloak_group_name, department_id) pair appears more than once in a GM-4
// request body (group name compared by domain.GroupKey), matching the DB
// unique index on (tenant_id, group_key, department_id)
// (GM2-VAL-07 equivalent).
func checkNoDuplicateDeptKeys(mappings []domain.GroupDeptMapping) error {
	seen := make(map[string]struct{}, len(mappings))
	for _, m := range mappings {
		key := domain.GroupKey(m.KeycloakGroupName) + "|" + m.DepartmentID.String()
		if _, dup := seen[key]; dup {
			return domain.NewError(domain.ErrCodeInvalidRequest,
				"duplicate (keycloak_group_name, department_id) pair in request: "+m.KeycloakGroupName)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// checkNoDuplicateTenantRoleKeys returns INVALID_REQUEST if any
// keycloak_group_name appears more than once in a GM-5 request body.
func checkNoDuplicateTenantRoleKeys(mappings []domain.GroupTenantRoleMapping) error {
	seen := make(map[string]struct{}, len(mappings))
	for _, m := range mappings {
		key := domain.GroupKey(m.KeycloakGroupName)
		if _, dup := seen[key]; dup {
			return domain.NewError(domain.ErrCodeInvalidRequest,
				"duplicate keycloak_group_name in request: "+m.KeycloakGroupName)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// The from*Input converters store group names in canonical form
// (domain.NormalizeGroupName: trimmed, NFC): GM-I1 normalizes the names it
// is asked to resolve the same way, so a stored "Admins " or a decomposed
// accent would otherwise never match anything.
func fromDeptRoleMappingInput(in DeptRoleMappingInput) (domain.GroupDeptRoleMapping, error) {
	role, err := domain.ParseDeptRole(in.RoleCode)
	if err != nil {
		return domain.GroupDeptRoleMapping{}, err
	}
	m := domain.GroupDeptRoleMapping{KeycloakGroupName: domain.NormalizeGroupName(in.KeycloakGroupName), RoleCode: role}
	if err := m.Validate(); err != nil {
		return domain.GroupDeptRoleMapping{}, err
	}
	return m, nil
}

func fromDeptMappingInput(in DeptMappingInput) (domain.GroupDeptMapping, error) {
	departmentID, err := uuid.Parse(in.DepartmentID)
	if err != nil {
		return domain.GroupDeptMapping{}, domain.NewError(domain.ErrCodeInvalidRequest, "department_id must be a valid UUID")
	}
	m := domain.GroupDeptMapping{KeycloakGroupName: domain.NormalizeGroupName(in.KeycloakGroupName), DepartmentID: departmentID}
	if err := m.Validate(); err != nil {
		return domain.GroupDeptMapping{}, err
	}
	return m, nil
}

func fromTenantRoleMappingInput(in TenantRoleMappingInput) (domain.GroupTenantRoleMapping, error) {
	// ADR-0009: role_id is now a UUID from Catalog. Catalog existence and
	// assignability are validated by the service layer (validateRoles).
	roleID, err := uuid.Parse(in.RoleID)
	if err != nil {
		return domain.GroupTenantRoleMapping{}, domain.NewError(domain.ErrCodeInvalidRequest, "role_id must be a valid UUID")
	}
	m := domain.GroupTenantRoleMapping{
		KeycloakGroupName: domain.NormalizeGroupName(in.KeycloakGroupName),
		RoleID:            roleID,
	}
	if err := m.Validate(); err != nil {
		return domain.GroupTenantRoleMapping{}, err
	}
	return m, nil
}

// ProblemResponse is a transparent alias for the platform's RFC 9457 error
// body (problem.Problem). Declared here so swaggo can resolve the type from
// handler @Failure annotations; platform-gincommon owns the serialization.
type ProblemResponse = problem.Problem
