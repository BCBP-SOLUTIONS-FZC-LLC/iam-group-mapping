package domain

import "github.com/google/uuid"

// Platform default tenant-level role names. These are the stable names seeded
// by Catalog / Admin Config at startup. Use these constants for the owner-guard
// logic only — do not add new fixed role names here; roles are dynamic (ADR-0009).
const (
	TenantOwnerRoleName      = "tenant_owner"
	TenantAdminRoleName      = "tenant_admin"
	TenderAdminRoleName      = "tender_admin"
	MemberRoleName           = "member"
	DirectorRoleName         = "director"
	ManagingDirectorRoleName = "managing_director"
)

// CatalogRole is the runtime representation of a role fetched from the
// Catalog / Admin Config service (CAT-I3). It is cached under gm:roles:{tenant}
// (600 s TTL) and used to validate role_id values on GM-5 writes.
type CatalogRole struct {
	ID           uuid.UUID
	Name         string
	DisplayName  string
	TenantID     *uuid.UUID // nil = platform default; non-nil = tenant custom
	RequiresMFA  bool
	IsActive     bool
	IsAssignable bool // populated from CAT-I3 is_assignable field — authoritative for all roles
}

// IsPlatformDefault reports whether this role is a platform default (tenant_id IS NULL).
func (r CatalogRole) IsPlatformDefault() bool { return r.TenantID == nil }
