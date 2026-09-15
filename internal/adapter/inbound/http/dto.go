// Package http implements the inbound Gin adapter for
// group-mapping-jit-config: the tenant-admin configuration APIs
// (GM-1..GM-6), the internal JIT resolution API (GM-I1), and the
// liveness/readiness health checks. It depends only on
// internal/core/port and internal/core/domain, plus platform-gincommon for
// request-context extraction, RBAC, and the error envelope.
package http

import (
	"time"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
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
// GM-2/GM-4/GM-5 body shares the "mappings" envelope key).
type DeptRoleMappingListRequest struct {
	Mappings []DeptRoleMappingInput `json:"mappings"`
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
// UUID produces invalid_request rather than a silently-zeroed value.
type DeptMappingInput struct {
	KeycloakGroupName string `json:"keycloak_group_name" binding:"required"`
	DepartmentID      string `json:"department_id" binding:"required"`
}

// DeptMappingListRequest is the GM-4 request body.
type DeptMappingListRequest struct {
	Mappings []DeptMappingInput `json:"mappings"`
}

// DeptMappingListResponse is the GM-3/GM-4 response body.
type DeptMappingListResponse struct {
	Mappings []DeptMappingDTO `json:"mappings"`
}

// TenantRoleMappingDTO is the wire representation of a
// domain.GroupTenantRoleMapping.
type TenantRoleMappingDTO struct {
	ID                string    `json:"id"`
	TenantID          string    `json:"tenant_id"`
	KeycloakGroupName string    `json:"keycloak_group_name"`
	RoleCode          string    `json:"role_code"`
	RecordVersion     int64     `json:"record_version"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// TenantRoleMappingInput is a single entry of a GM-5 request body.
type TenantRoleMappingInput struct {
	KeycloakGroupName string `json:"keycloak_group_name" binding:"required"`
	RoleCode          string `json:"role_code" binding:"required"`
}

// TenantRoleMappingListRequest is the GM-5 request body.
type TenantRoleMappingListRequest struct {
	Mappings []TenantRoleMappingInput `json:"mappings"`
}

// TenantRoleMappingListResponse is the GM-5/GM-6 response body.
type TenantRoleMappingListResponse struct {
	Mappings []TenantRoleMappingDTO `json:"mappings"`
}

// GroupResolutionRequest is the GM-I1 request body.
type GroupResolutionRequest struct {
	Groups []string `json:"groups"`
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
		RoleCode:          m.RoleCode.String(),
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

// checkNoDuplicateDeptRoleKeys returns invalid_request if any
// keycloak_group_name appears more than once in a GM-2 request body.
// The DB unique constraint on (tenant_id, keycloak_group_name) would catch
// this too, but surfaces as an unhandled 500 unique_violation without this
// pre-check (GM2-VAL-07).
func checkNoDuplicateDeptRoleKeys(mappings []domain.GroupDeptRoleMapping) error {
	seen := make(map[string]struct{}, len(mappings))
	for _, m := range mappings {
		if _, dup := seen[m.KeycloakGroupName]; dup {
			return domain.NewError(domain.ErrCodeInvalidRequest,
				"duplicate keycloak_group_name in request: "+m.KeycloakGroupName)
		}
		seen[m.KeycloakGroupName] = struct{}{}
	}
	return nil
}

// checkNoDuplicateDeptKeys returns invalid_request if any
// (keycloak_group_name, department_id) pair appears more than once in a GM-4
// request body, matching the DB unique constraint on
// (tenant_id, keycloak_group_name, department_id) (GM2-VAL-07 equivalent).
func checkNoDuplicateDeptKeys(mappings []domain.GroupDeptMapping) error {
	seen := make(map[string]struct{}, len(mappings))
	for _, m := range mappings {
		key := m.KeycloakGroupName + "|" + m.DepartmentID.String()
		if _, dup := seen[key]; dup {
			return domain.NewError(domain.ErrCodeInvalidRequest,
				"duplicate (keycloak_group_name, department_id) pair in request: "+m.KeycloakGroupName)
		}
		seen[key] = struct{}{}
	}
	return nil
}

// checkNoDuplicateTenantRoleKeys returns invalid_request if any
// keycloak_group_name appears more than once in a GM-5 request body.
func checkNoDuplicateTenantRoleKeys(mappings []domain.GroupTenantRoleMapping) error {
	seen := make(map[string]struct{}, len(mappings))
	for _, m := range mappings {
		if _, dup := seen[m.KeycloakGroupName]; dup {
			return domain.NewError(domain.ErrCodeInvalidRequest,
				"duplicate keycloak_group_name in request: "+m.KeycloakGroupName)
		}
		seen[m.KeycloakGroupName] = struct{}{}
	}
	return nil
}

func fromDeptRoleMappingInput(in DeptRoleMappingInput) (domain.GroupDeptRoleMapping, error) {
	role, err := domain.ParseDeptRole(in.RoleCode)
	if err != nil {
		return domain.GroupDeptRoleMapping{}, err
	}
	m := domain.GroupDeptRoleMapping{KeycloakGroupName: in.KeycloakGroupName, RoleCode: role}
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
	m := domain.GroupDeptMapping{KeycloakGroupName: in.KeycloakGroupName, DepartmentID: departmentID}
	if err := m.Validate(); err != nil {
		return domain.GroupDeptMapping{}, err
	}
	return m, nil
}

func fromTenantRoleMappingInput(in TenantRoleMappingInput) (domain.GroupTenantRoleMapping, error) {
	role, err := domain.ParseTenantRole(in.RoleCode)
	if err != nil {
		return domain.GroupTenantRoleMapping{}, err
	}
	m := domain.GroupTenantRoleMapping{KeycloakGroupName: in.KeycloakGroupName, RoleCode: role}
	if err := m.Validate(); err != nil {
		return domain.GroupTenantRoleMapping{}, err
	}
	return m, nil
}
