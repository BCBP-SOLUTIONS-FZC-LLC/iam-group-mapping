package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
)

// ErrUnsafeRuntimeRole is returned by VerifyRuntime when the role the pool
// connects as — or any role it is a member of, and so can SET ROLE to — is
// SUPERUSER or BYPASSRLS, or owns a mapping table. Row-level security does
// not apply to the first two, and an owner can switch it off (ALTER TABLE
// ... DISABLE / NO FORCE ROW LEVEL SECURITY, DROP POLICY), so every
// tenant-isolation guarantee would rest on nobody doing so.
var ErrUnsafeRuntimeRole = errors.New("postgres: runtime role is SUPERUSER/BYPASSRLS, owns a mapping table, or is a member of such a role — row-level security would not reliably apply; DATABASE_URL must use group_mapping_app")

// ErrRLSNotEnforced is returned by VerifyRuntime when a mapping table has
// row-level security disabled or not forced, or its policies are not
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
// missing from the search_path or lacks the group_key column. The latter
// means a database migrated by the pre-release 0001_init, which was amended
// in place: the migration runner does not checksum files, so it reports "no
// change". See docs/runbooks.md ("Startup refused").
var ErrSchemaOutOfDate = errors.New("postgres: schema out of date")

// mappingTables are the tenant-scoped tables that must carry group_key and
// enforce RLS.
var mappingTables = []string{"group_dept_role_mappings", "group_tenant_role_mappings", "group_dept_mappings"}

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
		name                            string
		found, hasKey, rlsForced, owner bool
		permissive                      int
		isolationOK                     bool
	}
	var tables []tableState
	err := withPool(ctx, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_roles r
				WHERE pg_has_role(current_user, r.oid, 'MEMBER')
				  AND (r.rolsuper OR r.rolbypassrls)
			)`).Scan(&unsafeRole); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT t.name,
			       c.oid IS NOT NULL,
			       EXISTS (SELECT 1 FROM pg_attribute a
			               WHERE a.attrelid = c.oid AND a.attname = 'group_key' AND NOT a.attisdropped),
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
			LEFT JOIN pg_class c ON c.oid = to_regclass(t.name)`, mappingTables, tenantIsolationExpr)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s tableState
			if err := rows.Scan(&s.name, &s.found, &s.hasKey, &s.rlsForced, &s.owner, &s.permissive, &s.isolationOK); err != nil {
				return err
			}
			tables = append(tables, s)
		}
		return rows.Err()
	})
	if err != nil {
		return fmt.Errorf("postgres: verify runtime preconditions: %w", err)
	}

	var missing, noKey, noRLS []string
	for _, t := range tables {
		switch {
		case !t.found:
			missing = append(missing, t.name)
		case t.owner:
			unsafeRole = true
		case !t.hasKey:
			noKey = append(noKey, t.name)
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
	if len(noRLS) > 0 {
		return fmt.Errorf("%w: %s", ErrRLSNotEnforced, strings.Join(noRLS, ", "))
	}
	return nil
}
