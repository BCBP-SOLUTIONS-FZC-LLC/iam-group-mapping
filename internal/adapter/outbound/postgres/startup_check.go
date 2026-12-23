package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
)

// ErrUnsafeRuntimeRole is returned by VerifyRuntime when the role the pool
// connects as — or any role it is a member of, and so can SET ROLE to — is
// SUPERUSER or BYPASSRLS, or owns a mapping table. Row-level security does
// not apply to the first two, and an owner can switch it off (ALTER TABLE
// ... DISABLE / NO FORCE ROW LEVEL SECURITY, DROP POLICY), so every
// tenant-isolation guarantee would rest on nobody doing so.
var ErrUnsafeRuntimeRole = errors.New("postgres: runtime role is SUPERUSER/BYPASSRLS, owns a table it is subject to RLS on, or is a member of such a role or of group_mapping_audit_drainer — row-level security would not reliably apply; DATABASE_URL must use group_mapping_app")

// ErrRLSNotEnforced is returned by VerifyRuntime when a mapping table has
// row-level security disabled or not forced (a mapping table or pending_audit_entries), or its policies are not
// exactly the migration's: tenant_isolation must be the ONLY permissive
// policy applying to the runtime role, cover all commands, and carry the
// expected USING / WITH CHECK expressions. Permissive policies are OR'd, so
// one extra `USING (true)` policy — or an ALTER POLICY loosening
// tenant_isolation in place — exposes every tenant's rows while the
// policy still "exists". Restrictive policies (AND'd) may be added freely.
var ErrRLSNotEnforced = errors.New("postgres: row-level security is not enforced as migrated on every mapping table (RLS disabled or not FORCEd, tenant_isolation missing or altered, or an extra permissive policy)")

// tenantIsolationExpr is Postgres's deparsed form (pg_get_expr) of
// 0001_init's tenant_isolation USING and WITH CHECK expression.
const tenantIsolationExpr = `(tenant_id = (NULLIF(current_setting('app.tenant_id'::text, true), ''::text))::uuid)`

// ErrSchemaOutOfDate is returned by VerifyRuntime when a mapping table is
// missing from the search_path, lacks the group_key column, or — after
// ADR-0009 — lacks the role_id column in group_tenant_role_mappings.
// group_key absence means a pre-release 0001_init; role_id absence means
// migration 0003_dynamic_tenant_roles has not been applied yet.
// See docs/runbooks.md ("Startup refused").
var ErrSchemaOutOfDate = errors.New("postgres: schema out of date")

// mappingTables are the tenant-scoped tables that must carry group_key and
// enforce RLS.
var mappingTables = []string{"group_dept_role_mappings", "group_tenant_role_mappings", "group_dept_mappings"}

// roleIDTables are the tables that must carry the role_id column (ADR-0009).
// group_tenant_role_mappings replaces role_code (fixed enum) with role_id
// (UUID from the Catalog roles table). VerifyRuntime rejects a pod booting
// against a database that has not yet had migration 0003 applied.
var roleIDTables = []string{"group_tenant_role_mappings"}

// rlsTables are the tables whose RLS VerifyRuntime checks: the mapping
// tables and platform-audit's outbox, which holds every tenant's pending
// audit entries (0002_audit_outbox). Only the mapping tables need group_key.
var rlsTables = append(append([]string{}, mappingTables...), "pending_audit_entries")

// drainerRole is the platform-audit runner's role (0002_audit_outbox). Its
// audit_drainer_all policy sees every outbox row, so the runtime role must
// never be a member of it.
const drainerRole = "group_mapping_audit_drainer"

// VerifyRuntime checks, once at startup, the preconditions the service
// cannot enforce per query: the runtime role is subject to RLS and cannot
// switch it off, RLS is still enforced on every mapping table, and the
// schema is the one this binary was built against. The migration checks
// the role's attributes too, but only once, only for the role by name, and
// not for later drift or role membership.
//
// Tables are resolved exactly as the runtime's unqualified queries resolve
// them — to_regclass() over the session search_path — not by
// current_schema(), which is the first schema on the path that exists: a
// schema named after the role ("$user") would shadow public for that test
// while every real query still found the tables.
func VerifyRuntime(ctx context.Context, pool *pgcommon.Pool) error {
	var unsafeRole bool
	type tableState struct {
		name                                       string
		found, hasKey, hasRoleID, rlsForced, owner bool
		permissive                                 int
		isolationOK                                bool
	}
	var tables []tableState
	err := withPool(ctx, pool, func(tx pgcommon.Tx) error {
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_roles r
				WHERE pg_has_role(current_user, r.oid, 'MEMBER')
				  AND (r.rolsuper OR r.rolbypassrls OR r.rolname = $1)
			)`, drainerRole).Scan(&unsafeRole); err != nil {
			return err
		}
		// hasRoleID: whether the table carries the role_id uuid column added
		// by migration 0003_dynamic_tenant_roles (ADR-0009). Only checked for
		// tables in roleIDTables; other tables get false and are not tested.
		rows, err := tx.Query(ctx, `
			SELECT t.name,
			       c.oid IS NOT NULL,
			       EXISTS (SELECT 1 FROM pg_attribute a
			               WHERE a.attrelid = c.oid AND a.attname = 'group_key' AND NOT a.attisdropped),
			       EXISTS (SELECT 1 FROM pg_attribute a
			               WHERE a.attrelid = c.oid AND a.attname = 'role_id' AND NOT a.attisdropped),
			       COALESCE(c.relrowsecurity AND c.relforcerowsecurity, false),
			       COALESCE(pg_has_role(current_user, c.relowner, 'MEMBER'), false),
			       -- permissive policies that apply to the runtime role
			       (SELECT count(*) FROM pg_policy p
			        WHERE p.polrelid = c.oid AND p.polpermissive
			          AND (0 = ANY (p.polroles)
			               OR EXISTS (SELECT 1 FROM unnest(p.polroles) AS r(oid) WHERE pg_has_role(current_user, r.oid, 'MEMBER')))),
			       EXISTS (SELECT 1 FROM pg_policy p
			               WHERE p.polrelid = c.oid AND p.polname = 'tenant_isolation'
			                 AND p.polpermissive AND p.polcmd = '*' AND 0 = ANY (p.polroles)
			                 AND pg_get_expr(p.polqual, p.polrelid) = $2
			                 AND pg_get_expr(p.polwithcheck, p.polrelid) = $2)
			FROM unnest($1::text[]) AS t(name)
			LEFT JOIN pg_class c ON c.oid = to_regclass(t.name)`, rlsTables, tenantIsolationExpr)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s tableState
			if err := rows.Scan(&s.name, &s.found, &s.hasKey, &s.hasRoleID, &s.rlsForced, &s.owner, &s.permissive, &s.isolationOK); err != nil {
				return err
			}
			tables = append(tables, s)
		}
		return rows.Err()
	})
	if err != nil {
		return fmt.Errorf("postgres: verify runtime preconditions: %w", err)
	}

	var missing, noKey, noRoleID, noRLS []string
	for _, t := range tables {
		switch {
		case !t.found:
			missing = append(missing, t.name)
		case t.owner:
			unsafeRole = true
		case !t.hasKey && slices.Contains(mappingTables, t.name):
			noKey = append(noKey, t.name)
		// ADR-0009: role_id column required in group_tenant_role_mappings after
		// migration 0003. A missing role_id means the migration has not run;
		// any INSERT or UPDATE would use the wrong column and fail at runtime
		// or silently produce NULL role_ids that break GM-5 and GM-I1.
		case !t.hasRoleID && slices.Contains(roleIDTables, t.name):
			noRoleID = append(noRoleID, t.name)
		case !t.rlsForced || t.permissive != 1 || !t.isolationOK:
			noRLS = append(noRLS, t.name)
		}
	}
	if unsafeRole {
		return ErrUnsafeRuntimeRole
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: table(s) %s not found on the search_path — check DATABASE_URL points at the migrated database and that migrations ran", ErrSchemaOutOfDate, strings.Join(missing, ", "))
	}
	if len(noKey) > 0 {
		return fmt.Errorf("%w: table(s) %s have no group_key column — the database was migrated by a pre-release 0001_init (see docs/runbooks.md)", ErrSchemaOutOfDate, strings.Join(noKey, ", "))
	}
	if len(noRoleID) > 0 {
		return fmt.Errorf("%w: table(s) %s have no role_id column — migration 0003_dynamic_tenant_roles has not been applied (ADR-0009); run migrations before deploying this binary", ErrSchemaOutOfDate, strings.Join(noRoleID, ", "))
	}
	if len(noRLS) > 0 {
		return fmt.Errorf("%w: %s", ErrRLSNotEnforced, strings.Join(noRLS, ", "))
	}
	return nil
}

// ErrUnsafeDrainerRole is returned by VerifyDrainerRuntime when the audit
// runner's role can reach more than the outbox.
var ErrUnsafeDrainerRole = errors.New("postgres: AUDIT_DRAINER_DATABASE_URL role is SUPERUSER/BYPASSRLS, a member of group_mapping_app or of such a role, owns pending_audit_entries, or has a privilege on a mapping table or processed_events — it must be group_mapping_audit_drainer with access to pending_audit_entries only")

// drainerForbiddenTables are the tables the audit runner's role must have no
// privilege on.
var drainerForbiddenTables = append(append([]string{}, mappingTables...), "processed_events")

// VerifyDrainerRuntime checks, once at startup, that the audit runner's pool
// connects as a role that can reach only pending_audit_entries. Its
// credential lives in the app pods, so a drainer that inherited
// group_mapping_app's grants (it may bind any tenant's GUC) or a bypass role
// would be a second, unaudited path to every tenant's mappings.
// NewRunner checks the opposite direction (that it sees every outbox row).
func VerifyDrainerRuntime(ctx context.Context, pool *pgcommon.Pool) error {
	var unsafe bool
	err := withPool(ctx, pool, func(tx pgcommon.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM pg_roles r
			               WHERE pg_has_role(current_user, r.oid, 'MEMBER')
			                 AND (r.rolsuper OR r.rolbypassrls OR r.rolname = 'group_mapping_app'))
			    OR COALESCE((SELECT pg_has_role(current_user, c.relowner, 'MEMBER')
			                 FROM pg_class c WHERE c.oid = to_regclass('pending_audit_entries')), false)
			    OR COALESCE((SELECT bool_or(has_table_privilege(current_user, to_regclass(t), 'SELECT,INSERT,UPDATE,DELETE'))
			                 FROM unnest($1::text[]) AS t WHERE to_regclass(t) IS NOT NULL), false)`,
			drainerForbiddenTables).Scan(&unsafe)
	})
	if err != nil {
		return fmt.Errorf("postgres: verify audit drainer role: %w", err)
	}
	if unsafe {
		return ErrUnsafeDrainerRole
	}
	return nil
}
