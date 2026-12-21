// Package domain — tenant_role.go
//
// ADR-0009 (Option C): The fixed TenantRole enum has been removed. Tenant-level
// roles are now dynamic, owned by the Catalog / Admin Config service (CAT-I3)
// and validated at runtime against the gm:roles cache. Platform default role
// names are defined as string constants in catalog_role.go.
//
// This file is intentionally empty except for this comment. It is kept to
// preserve the git history and to make the removal explicit. All callers that
// previously imported TenantRole, ParseTenantRole, AllTenantRoles or
// ValidateAssignableTenantRole must be updated — see the hand-off document.
package domain
