// Package http implements the inbound Gin adapter for
// group-mapping-jit-config: the tenant-admin configuration APIs
// (GM-1..GM-6), the internal JIT resolution API (GM-I1), and the
// liveness/readiness health checks. It depends only on
// internal/core/port and internal/core/domain, plus platform-gincommon for
// request-context extraction, RBAC, and the error envelope.
package http

import (
	"time"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// DeptRoleMappingDTO is the wire representation of a
// domain.GroupDeptRoleMapping.
type DeptRoleMappingDTO struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	GroupName     string    `json:"group_name"`
	Department    string    `json:"department"`
	DeptRole      string    `json:"dept_role"`
	RecordVersion int       `json:"record_version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// DeptRoleMappingInput is a single entry of a GM-2 request body.
type DeptRoleMappingInput struct {
	GroupName  string `json:"group_name" binding:"required"`
	Department string `json:"department" binding:"required"`
	DeptRole   string `json:"dept_role" binding:"required"`
}

// DeptRoleMappingListRequest is the GM-2 request body.
type DeptRoleMappingListRequest struct {
	DeptRoleMappings []DeptRoleMappingInput `json:"dept_role_mappings"`
}

// DeptRoleMappingListResponse is the GM-1/GM-2 response body.
type DeptRoleMappingListResponse struct {
	DeptRoleMappings []DeptRoleMappingDTO `json:"dept_role_mappings"`
}

// DeptMappingDTO is the wire representation of a domain.GroupDeptMapping.
type DeptMappingDTO struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	GroupName     string    `json:"group_name"`
	Department    string    `json:"department"`
	RecordVersion int       `json:"record_version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// DeptMappingInput is a single entry of a GM-4 request body.
type DeptMappingInput struct {
	GroupName  string `json:"group_name" binding:"required"`
	Department string `json:"department" binding:"required"`
}

// DeptMappingListRequest is the GM-4 request body.
type DeptMappingListRequest struct {
	DeptMappings []DeptMappingInput `json:"dept_mappings"`
}

// DeptMappingListResponse is the GM-3/GM-4 response body.
type DeptMappingListResponse struct {
	DeptMappings []DeptMappingDTO `json:"dept_mappings"`
}

// TenantRoleMappingDTO is the wire representation of a
// domain.GroupTenantRoleMapping.
type TenantRoleMappingDTO struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	GroupName     string    `json:"group_name"`
	RoleCode      string    `json:"role_code"`
	RecordVersion int       `json:"record_version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// TenantRoleMappingInput is a single entry of a GM-5 request body.
type TenantRoleMappingInput struct {
	GroupName string `json:"group_name" binding:"required"`
	RoleCode  string `json:"role_code" binding:"required"`
}

// TenantRoleMappingListRequest is the GM-5 request body.
type TenantRoleMappingListRequest struct {
	TenantRoleMappings []TenantRoleMappingInput `json:"tenant_role_mappings"`
}

// TenantRoleMappingListResponse is the GM-5/GM-6 response body.
type TenantRoleMappingListResponse struct {
	TenantRoleMappings []TenantRoleMappingDTO `json:"tenant_role_mappings"`
}

// GroupResolutionRequest is the GM-I1 request body.
type GroupResolutionRequest struct {
	Groups []string `json:"groups"`
}

// GroupResolutionResponse is the GM-I1 response body. All three fields are
// always emitted as "[]" rather than "null" when empty.
type GroupResolutionResponse struct {
	DeptMappings       []DeptMappingDTO       `json:"dept_mappings"`
	DeptRoleMappings   []DeptRoleMappingDTO   `json:"dept_role_mappings"`
	TenantRoleMappings []TenantRoleMappingDTO `json:"tenant_role_mappings"`
}

func toDeptRoleMappingDTO(m domain.GroupDeptRoleMapping) DeptRoleMappingDTO {
	return DeptRoleMappingDTO{
		ID:            m.ID.String(),
		TenantID:      m.TenantID.String(),
		GroupName:     m.GroupName,
		Department:    m.Department,
		DeptRole:      m.DeptRole.String(),
		RecordVersion: m.RecordVersion,
		CreatedAt:     m.CreatedAt,
		UpdatedAt:     m.UpdatedAt,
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
		ID:            m.ID.String(),
		TenantID:      m.TenantID.String(),
		GroupName:     m.GroupName,
		Department:    m.Department,
		RecordVersion: m.RecordVersion,
		CreatedAt:     m.CreatedAt,
		UpdatedAt:     m.UpdatedAt,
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
		ID:            m.ID.String(),
		TenantID:      m.TenantID.String(),
		GroupName:     m.GroupName,
		RoleCode:      m.TenantRole.String(),
		RecordVersion: m.RecordVersion,
		CreatedAt:     m.CreatedAt,
		UpdatedAt:     m.UpdatedAt,
	}
}

func toTenantRoleMappingDTOs(mappings []domain.GroupTenantRoleMapping) []TenantRoleMappingDTO {
	out := make([]TenantRoleMappingDTO, len(mappings))
	for i, m := range mappings {
		out[i] = toTenantRoleMappingDTO(m)
	}
	return out
}

func fromDeptRoleMappingInput(in DeptRoleMappingInput) (domain.GroupDeptRoleMapping, error) {
	role, err := domain.ParseDeptRole(in.DeptRole)
	if err != nil {
		return domain.GroupDeptRoleMapping{}, err
	}
	m := domain.GroupDeptRoleMapping{GroupName: in.GroupName, Department: in.Department, DeptRole: role}
	if err := m.Validate(); err != nil {
		return domain.GroupDeptRoleMapping{}, err
	}
	return m, nil
}

func fromDeptMappingInput(in DeptMappingInput) (domain.GroupDeptMapping, error) {
	m := domain.GroupDeptMapping{GroupName: in.GroupName, Department: in.Department}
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
	m := domain.GroupTenantRoleMapping{GroupName: in.GroupName, TenantRole: role}
	if err := m.Validate(); err != nil {
		return domain.GroupTenantRoleMapping{}, err
	}
	return m, nil
}
