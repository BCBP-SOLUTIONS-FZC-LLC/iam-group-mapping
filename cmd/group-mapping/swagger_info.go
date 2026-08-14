// Package main global Swagger annotations. `swag init` reads this file
// (via `-g swagger_info.go`) to build the top-level OpenAPI/Swagger
// specification — title, version, host, base path, security scheme, and
// tag descriptions. Per-handler `// @…` annotations live next to each
// handler function under internal/adapter/inbound/http/.
//
// This is a generated-docs surface layered on top of the hand-maintained
// api/openapi.yaml (OpenAPI 3.1) and api/asyncapi.yaml — those two remain
// the source of truth for the contract; this Swagger 2.0 spec exists so
// /swagger serves an interactive, "Try it out"-capable UI without vendoring
// swagger-ui assets by hand. Regenerate with:
//
//	make swag
//
// The generated files under docs/swagger/ are checked into the repo; CI's
// `make swag-check` fails a PR whose annotations diverge from them.
//
// @title           Group Mapping & JIT Config Service
// @version         1.0.0
// @description     System of record for group_dept_role_mappings, group_tenant_role_mappings, and group_dept_mappings. Exposes tenant-admin configuration APIs (GM-1..GM-6) and an internal JIT group-resolution API (GM-I1). This service stores no memberships, makes no authorization decisions, and publishes zero events — it only consumes TenantOffboarded.
// @description
// @description     **Tenant isolation.** Every resource is scoped by the `:id` path parameter (tenant ID); cross-tenant access is blocked by PostgreSQL Row-Level Security, fail-closed on a missing tenant GUC.
// @description
// @description     **Route prefixes.** `/api/v1/*` — tenant-admin users (JWT validated upstream by the gateway; roles forwarded via header). `/internal/*` — mTLS-only, in-mesh callers; no JWT validation is performed by this service for that route.
// @description
// @description     Every mapping response includes `record_version`, bumped by the `touch_row()` trigger on any real change.
//
// @contact.name   BCBP Solutions IAM Team
// @contact.email  vijay@bcbpsolutions.com
//
// @license.name   Proprietary
//
// @host      localhost:8080
// @BasePath  /
//
// @securityDefinitions.apikey BearerAuth
// @in                         header
// @name                       Authorization
// @description                JWT bearer token, already validated by the upstream API gateway. The gateway forwards the caller's tenant ID, user ID, and roles via X-Tenant-Id/X-User-Id/X-User-Roles; RequireRoles enforces tenant_admin or owner on every GM-1..GM-6 route.
//
// @tag.name         department-roles
// @tag.description  GM-1/GM-2 — group→role_code mappings (department-scoped roles)
//
// @tag.name         departments
// @tag.description  GM-3/GM-4 — group→department mappings, catalog-validated
//
// @tag.name         tenant-roles
// @tag.description  GM-5/GM-6 — group→tenant_role mappings
//
// @tag.name         resolution
// @tag.description  GM-I1 — internal, mTLS-only JIT group resolution
//
// @tag.name         infra
// @tag.description  Health & metrics (unauthenticated)
package main
