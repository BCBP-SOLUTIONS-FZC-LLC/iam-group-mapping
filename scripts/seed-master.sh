#!/usr/bin/env bash
# seed-master.sh — Manual-testing seed for iam-group-mapping (ADR-0009).
#
# Seeds:
#   1. catalog_admin — custom tenant roles (platform roles + departments are
#      already seeded by catalog-admin's own migrations at startup)
#   2. group_mapping  — all three mapping tables with realistic test tenants
#
# Idempotent: re-running is safe (ON CONFLICT DO NOTHING / DO UPDATE).
# Uses the BYPASSRLS migration/superuser role so no GUC is required.
#
# Prerequisites:
#   make docker-up          # Postgres + Valkey + floci running
#   make run  (or compose-up)   # service migrated so schema is current
#
# Usage:
#   ./scripts/seed-master.sh                        # uses DSNs from .env
#   GM_DSN=postgres://... CAT_DSN=postgres://... ./scripts/seed-master.sh
#
# After seeding, verify with:
#   psql "$GM_DSN" -c "SELECT table_name, count(*) FROM ..."

set -euo pipefail

# ── Source .env ───────────────────────────────────────────────────────────────
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENV_FILE="$SCRIPT_DIR/../.env"
if [[ -f "$ENV_FILE" ]]; then
  set -a && source "$ENV_FILE" && set +a
fi

# ── DSNs ──────────────────────────────────────────────────────────────────────
# GM_DSN  — iam-group-mapping DB (superuser / BYPASSRLS so no GUC needed)
# CAT_DSN — catalog_admin DB    (same superuser, different database)
GM_DSN="${GM_DSN:-${MIGRATION_DATABASE_URL:-postgres://group_mapping:group_mapping@localhost:5535/group_mapping?sslmode=disable}}"
CAT_DSN="${CAT_DSN:-postgres://group_mapping:group_mapping@localhost:5535/catalog_admin?sslmode=disable}"

psql_gm()  { command psql -v ON_ERROR_STOP=1 -q "$GM_DSN"  "$@"; }
psql_cat() { command psql -v ON_ERROR_STOP=1 -q "$CAT_DSN" "$@"; }

echo "==> Seeding iam-group-mapping test data"
echo "    GM  DSN : $GM_DSN"
echo "    CAT DSN : $CAT_DSN"
echo ""

# ── Fixed tenant UUIDs ────────────────────────────────────────────────────────
# Format: aaaa00NN-... (read-only scenario tenants)
#         bbbb00NN-... (mutation scenario tenants — safe to overwrite in tests)
#
# TENANT_ALPHA       — full dataset: all 3 mapping tables seeded
# TENANT_BETA        — cross-tenant isolation: separate rows, used to verify no leakage
# TENANT_OWNER       — has tenant_owner role mapping (ADR-0009 owner guard tests)
# TENANT_CUSTOM      — has company-defined custom roles (ADR-0009 custom role tests)
# TENANT_EMPTY       — no mappings at all (empty-list / clear tests)
# TENANT_MUTATION_A  — first mutation tenant, safe to PUT over in reconcile tests
# TENANT_MUTATION_B  — second mutation tenant, used for idempotency tests

TENANT_ALPHA="aaaa0001-0001-0001-0001-000000000001"
TENANT_BETA="aaaa0002-0001-0001-0001-000000000002"
TENANT_OWNER="aaaa0003-0001-0001-0001-000000000003"
TENANT_CUSTOM="aaaa0004-0001-0001-0001-000000000004"
TENANT_EMPTY="aaaa0005-0001-0001-0001-000000000005"
TENANT_MUTATION_A="bbbb0001-0001-0001-0001-000000000001"
TENANT_MUTATION_B="bbbb0002-0001-0001-0001-000000000002"

# ── Fixed custom role UUIDs ───────────────────────────────────────────────────
# Company-defined (tenant-scoped) roles for TENANT_CUSTOM.
# Platform default roles (tenant_owner, tenant_admin, tender_admin, director,
# managing_director, member) are seeded by catalog-admin's migration and have
# auto-generated UUIDs — we query them below.

CUSTOM_ROLE_SITE_MANAGER="00000002-0001-0001-0001-000000000001"
CUSTOM_ROLE_PROJECT_COORDINATOR="00000002-0001-0001-0001-000000000002"

# ── Platform role UUIDs (fixed by deploy/local/postgres-init/04-catalog-roles.sh) ──
# These match the fixed UUIDs seeded into catalog_admin.roles by the postgres
# init script. They are stable across docker compose down -v + make docker-up.
ROLE_TENANT_OWNER="00000001-0001-0001-0001-000000000001"
ROLE_TENANT_ADMIN="00000001-0001-0001-0001-000000000002"
ROLE_TENDER_ADMIN="00000001-0001-0001-0001-000000000003"
ROLE_DIRECTOR="00000001-0001-0001-0001-000000000004"
ROLE_MANAGING_DIRECTOR="00000001-0001-0001-0001-000000000005"

# ══════════════════════════════════════════════════════════════════════════════
# 1. catalog_admin — custom tenant roles + department IDs
# ══════════════════════════════════════════════════════════════════════════════
echo "==> 1. Seeding catalog_admin — custom tenant roles for TENANT_CUSTOM"
psql_cat <<SQL
-- Company-defined roles for TENANT_CUSTOM (ADR-0009: tenant_id IS NOT NULL).
-- Platform defaults are seeded with fixed UUIDs by 04-catalog-roles.sh (postgres init).
INSERT INTO public.roles
    (id, name, display_name, tenant_id, requires_mfa, is_assignable)
VALUES
    ('$CUSTOM_ROLE_SITE_MANAGER',
     'site_manager', 'Site Manager', '$TENANT_CUSTOM', false, true),
    ('$CUSTOM_ROLE_PROJECT_COORDINATOR',
     'project_coordinator', 'Project Coordinator', '$TENANT_CUSTOM', false, true)
ON CONFLICT (id) DO NOTHING;
SQL

# ══════════════════════════════════════════════════════════════════════════════
# 2. Read department UUIDs from catalog_admin
# ══════════════════════════════════════════════════════════════════════════════
# Departments are seeded by catalog-admin's own migration (000001_init_schema)
# with auto-generated UUIDs, so we read them here.
echo "==> 2. Reading department UUIDs from catalog_admin"

DEPT_ENGINEERING=$(psql_cat -tAc "SELECT id FROM public.departments WHERE code='ENGINEERING'")
DEPT_FINANCE=$(psql_cat -tAc "SELECT id FROM public.departments WHERE code='FINANCE'")
DEPT_PROCUREMENT=$(psql_cat -tAc "SELECT id FROM public.departments WHERE code='PROCUREMENT'")
DEPT_LEGAL=$(psql_cat -tAc "SELECT id FROM public.departments WHERE code='LEGAL'")
DEPT_TENDER_BD=$(psql_cat -tAc "SELECT id FROM public.departments WHERE code='TENDER_BD'")

for var_name in DEPT_ENGINEERING DEPT_FINANCE DEPT_PROCUREMENT DEPT_LEGAL DEPT_TENDER_BD; do
  if [[ -z "${!var_name}" ]]; then
    echo "ERROR: $var_name is empty — is catalog-admin running and healthy?" >&2
    echo "       Run: docker compose up -d catalog-admin && docker compose ps" >&2
    exit 1
  fi
done

echo "    tenant_owner      = $ROLE_TENANT_OWNER  (fixed)"
echo "    tenant_admin      = $ROLE_TENANT_ADMIN  (fixed)"
echo "    tender_admin      = $ROLE_TENDER_ADMIN  (fixed)"
echo "    director          = $ROLE_DIRECTOR  (fixed)"
echo "    managing_director = $ROLE_MANAGING_DIRECTOR  (fixed)"
echo "    ENGINEERING dept  = $DEPT_ENGINEERING"
echo "    FINANCE dept      = $DEPT_FINANCE"
echo "    PROCUREMENT dept  = $DEPT_PROCUREMENT"
echo "    LEGAL dept        = $DEPT_LEGAL"
echo "    TENDER_BD dept    = $DEPT_TENDER_BD"
echo ""

# ══════════════════════════════════════════════════════════════════════════════
# 3. group_dept_role_mappings (GM-1 GET / GM-2 PUT testing)
# ══════════════════════════════════════════════════════════════════════════════
# role_code is a dept_role ENUM: preparator | reviewer | approver.
# group_key = NFC + Unicode case folding of keycloak_group_name.
# For ASCII-only names (all names below), group_key = lower(keycloak_group_name).
echo "==> 3. Seeding group_dept_role_mappings"
psql_gm <<SQL

-- TENANT_ALPHA: three dept-role mappings covering all three enum values.
-- Used for GM-1 happy-path reads, GM-2 reconcile tests, GM-I1 resolution.
INSERT INTO group_dept_role_mappings
    (tenant_id, keycloak_group_name, group_key, role_code)
VALUES
    ('$TENANT_ALPHA', 'procurement-leads',  'procurement-leads',  'preparator'),
    ('$TENANT_ALPHA', 'review-committee',   'review-committee',   'reviewer'),
    ('$TENANT_ALPHA', 'approval-board',     'approval-board',     'approver')
ON CONFLICT (tenant_id, group_key) DO UPDATE
    SET role_code = EXCLUDED.role_code;

-- TENANT_BETA: one dept-role mapping, isolated from TENANT_ALPHA.
-- Used for cross-tenant isolation / RLS tests (GM1-RLS-01, RLS-01).
INSERT INTO group_dept_role_mappings
    (tenant_id, keycloak_group_name, group_key, role_code)
VALUES
    ('$TENANT_BETA', 'beta-reviewers', 'beta-reviewers', 'reviewer')
ON CONFLICT (tenant_id, group_key) DO UPDATE
    SET role_code = EXCLUDED.role_code;

-- TENANT_MUTATION_A: minimal data to overwrite during reconcile tests.
-- GM-2 PUT tests will replace / clear this row freely.
INSERT INTO group_dept_role_mappings
    (tenant_id, keycloak_group_name, group_key, role_code)
VALUES
    ('$TENANT_MUTATION_A', 'mutation-team', 'mutation-team', 'preparator')
ON CONFLICT (tenant_id, group_key) DO UPDATE
    SET role_code = EXCLUDED.role_code;

-- TENANT_EMPTY and TENANT_MUTATION_B intentionally have no rows here —
-- they model the "empty list" and "idempotent write to empty" test cases.
SQL

# ══════════════════════════════════════════════════════════════════════════════
# 4. group_tenant_role_mappings (GM-5 PUT / GM-6 GET testing — ADR-0009)
# ══════════════════════════════════════════════════════════════════════════════
# ADR-0009: role_id uuid references catalog_admin.roles.id.
# role_code is nullable after migration 0003 — new rows leave it NULL.
echo "==> 4. Seeding group_tenant_role_mappings (ADR-0009 role_id)"
psql_gm <<SQL

-- TENANT_ALPHA: three platform roles including ADR-0009 Director.
-- Used for GM-6 happy-path reads, GM-5 reconcile tests, GM-I1 resolution.
INSERT INTO group_tenant_role_mappings
    (tenant_id, keycloak_group_name, group_key, role_id)
VALUES
    ('$TENANT_ALPHA', 'alpha-admins',       'alpha-admins',       '$ROLE_TENANT_ADMIN'),
    ('$TENANT_ALPHA', 'alpha-tender-leads', 'alpha-tender-leads', '$ROLE_TENDER_ADMIN'),
    ('$TENANT_ALPHA', 'alpha-directors',    'alpha-directors',    '$ROLE_DIRECTOR')
ON CONFLICT (tenant_id, group_key) DO UPDATE
    SET role_id = EXCLUDED.role_id;

-- TENANT_OWNER: owner role mapping present — required for ADR-0009 owner guard
-- tests (CR-OWN-01). non-owner admin trying to remove 'owner-group' must get 409.
INSERT INTO group_tenant_role_mappings
    (tenant_id, keycloak_group_name, group_key, role_id)
VALUES
    ('$TENANT_OWNER', 'owner-group', 'owner-group', '$ROLE_TENANT_OWNER'),
    ('$TENANT_OWNER', 'admin-group', 'admin-group', '$ROLE_TENANT_ADMIN')
ON CONFLICT (tenant_id, group_key) DO UPDATE
    SET role_id = EXCLUDED.role_id;

-- TENANT_CUSTOM: company-defined custom roles (ADR-0009 test scenario).
-- Proves a company can create its own roles and assign them via group mapping.
-- Also includes a platform Managing Director role.
INSERT INTO group_tenant_role_mappings
    (tenant_id, keycloak_group_name, group_key, role_id)
VALUES
    ('$TENANT_CUSTOM', 'site-engineers',     'site-engineers',     '$CUSTOM_ROLE_SITE_MANAGER'),
    ('$TENANT_CUSTOM', 'project-leads',      'project-leads',      '$CUSTOM_ROLE_PROJECT_COORDINATOR'),
    ('$TENANT_CUSTOM', 'managing-directors', 'managing-directors', '$ROLE_MANAGING_DIRECTOR')
ON CONFLICT (tenant_id, group_key) DO UPDATE
    SET role_id = EXCLUDED.role_id;

-- TENANT_BETA: one tenant-role mapping for isolation tests.
INSERT INTO group_tenant_role_mappings
    (tenant_id, keycloak_group_name, group_key, role_id)
VALUES
    ('$TENANT_BETA', 'beta-admins', 'beta-admins', '$ROLE_TENANT_ADMIN')
ON CONFLICT (tenant_id, group_key) DO UPDATE
    SET role_id = EXCLUDED.role_id;

-- TENANT_MUTATION_A: single row safe to overwrite.
INSERT INTO group_tenant_role_mappings
    (tenant_id, keycloak_group_name, group_key, role_id)
VALUES
    ('$TENANT_MUTATION_A', 'mutation-admins', 'mutation-admins', '$ROLE_TENDER_ADMIN')
ON CONFLICT (tenant_id, group_key) DO UPDATE
    SET role_id = EXCLUDED.role_id;

SQL

# ══════════════════════════════════════════════════════════════════════════════
# 5. group_dept_mappings (GM-3 GET / GM-4 PUT testing)
# ══════════════════════════════════════════════════════════════════════════════
# department_id is a cross-service reference to catalog_admin.departments.id.
# A group may map to MULTIPLE departments (GDM-1): natural key includes dept_id.
echo "==> 5. Seeding group_dept_mappings"
psql_gm <<SQL

-- TENANT_ALPHA: BEH-01 scenario — 'procurement-leads' → 2 departments (1 group, 2 rows).
-- Also shows 'tech-team' → ENGINEERING as a single-dept mapping.
INSERT INTO group_dept_mappings
    (tenant_id, keycloak_group_name, group_key, department_id)
VALUES
    ('$TENANT_ALPHA', 'procurement-leads', 'procurement-leads', '$DEPT_PROCUREMENT'),
    ('$TENANT_ALPHA', 'procurement-leads', 'procurement-leads', '$DEPT_FINANCE'),
    ('$TENANT_ALPHA', 'tech-team',         'tech-team',         '$DEPT_ENGINEERING'),
    ('$TENANT_ALPHA', 'tender-bd-team',    'tender-bd-team',    '$DEPT_TENDER_BD')
ON CONFLICT (tenant_id, group_key, department_id) DO NOTHING;

-- TENANT_BETA: one department mapping for isolation tests.
INSERT INTO group_dept_mappings
    (tenant_id, keycloak_group_name, group_key, department_id)
VALUES
    ('$TENANT_BETA', 'beta-legal', 'beta-legal', '$DEPT_LEGAL')
ON CONFLICT (tenant_id, group_key, department_id) DO NOTHING;

-- TENANT_MUTATION_A: minimal data for GM-4 reconcile tests.
INSERT INTO group_dept_mappings
    (tenant_id, keycloak_group_name, group_key, department_id)
VALUES
    ('$TENANT_MUTATION_A', 'mutation-dept-team', 'mutation-dept-team', '$DEPT_ENGINEERING')
ON CONFLICT (tenant_id, group_key, department_id) DO NOTHING;

SQL

# ══════════════════════════════════════════════════════════════════════════════
# 6. SSO / GM-I1 resolution scenario
# ══════════════════════════════════════════════════════════════════════════════
# SSO-02 scenario: one group in all 3 tables simultaneously — GM-I1 returns
# all 3 arrays populated in a single call. The group 'procurement-leads' for
# TENANT_ALPHA is already in both group_dept_role_mappings (preparator) and
# group_dept_mappings (PROCUREMENT + FINANCE). Add it to group_tenant_role_mappings.
echo "==> 6. Seeding SSO-02 scenario — 'procurement-leads' in all 3 tables (TENANT_ALPHA)"
psql_gm <<SQL
INSERT INTO group_tenant_role_mappings
    (tenant_id, keycloak_group_name, group_key, role_id)
VALUES
    ('$TENANT_ALPHA', 'procurement-leads', 'procurement-leads', '$ROLE_TENDER_ADMIN')
ON CONFLICT (tenant_id, group_key) DO UPDATE
    SET role_id = EXCLUDED.role_id;
SQL

# ══════════════════════════════════════════════════════════════════════════════
# 7. Purge SQS queues — clean state for testing
# ══════════════════════════════════════════════════════════════════════════════
echo ""
echo "==> 7. Purging SQS queues (clean state for testing)"
FLOCI_URL="${AWS_ENDPOINT_URL:-http://localhost:4568}"
REGION="${AWS_REGION:-us-east-1}"
for Q in tenant-lifecycle-groupmap-q tenant-lifecycle-groupmap-q-dlq \
          catalog-groupmap-q catalog-groupmap-roles-q; do
  Q_URL="${FLOCI_URL}/000000000000/${Q}"
  if aws --endpoint-url "$FLOCI_URL" --region "$REGION" sqs get-queue-url \
         --queue-name "$Q" --output text >/dev/null 2>&1; then
    aws --endpoint-url "$FLOCI_URL" --region "$REGION" \
        sqs purge-queue --queue-url "$Q_URL" 2>/dev/null \
      && echo "    Purged: $Q" \
      || echo "    Skip  : $Q (purge failed — queue may be empty)"
  else
    echo "    Skip  : $Q (not provisioned — run make docker-up first)"
  fi
done

# ══════════════════════════════════════════════════════════════════════════════
# 8. Verification
# ══════════════════════════════════════════════════════════════════════════════
echo ""
echo "==> Seed complete. Row counts:"
psql_gm <<'SQL'
SELECT 'group_dept_role_mappings'  AS "table", count(*) AS rows FROM group_dept_role_mappings
UNION ALL
SELECT 'group_tenant_role_mappings',           count(*)         FROM group_tenant_role_mappings
UNION ALL
SELECT 'group_dept_mappings',                  count(*)         FROM group_dept_mappings
ORDER BY 1;
SQL

echo ""
echo "==> Tenant UUIDs for manual test cases:"
printf "    %-22s = %s\n" "TENANT_ALPHA"      "$TENANT_ALPHA      (all 3 tables + SSO-02 group)"
printf "    %-22s = %s\n" "TENANT_BETA"       "$TENANT_BETA       (cross-tenant isolation)"
printf "    %-22s = %s\n" "TENANT_OWNER"      "$TENANT_OWNER      (owner guard — ADR-0009 CR-OWN-01)"
printf "    %-22s = %s\n" "TENANT_CUSTOM"     "$TENANT_CUSTOM     (company-defined roles — ADR-0009)"
printf "    %-22s = %s\n" "TENANT_EMPTY"      "$TENANT_EMPTY      (no mappings — empty-list tests)"
printf "    %-22s = %s\n" "TENANT_MUTATION_A" "$TENANT_MUTATION_A (safe to overwrite — reconcile tests)"
printf "    %-22s = %s\n" "TENANT_MUTATION_B" "$TENANT_MUTATION_B (safe to overwrite — idempotency tests)"
echo ""
echo "==> Platform role UUIDs (fixed — seeded by 04-catalog-roles.sh):"
printf "    %-22s = %s\n" "tenant_owner"      "$ROLE_TENANT_OWNER"
printf "    %-22s = %s\n" "tenant_admin"      "$ROLE_TENANT_ADMIN"
printf "    %-22s = %s\n" "tender_admin"      "$ROLE_TENDER_ADMIN"
printf "    %-22s = %s\n" "director"          "$ROLE_DIRECTOR"
printf "    %-22s = %s\n" "managing_director" "$ROLE_MANAGING_DIRECTOR"
echo ""
echo "==> Custom role UUIDs (TENANT_CUSTOM company roles):"
printf "    %-22s = %s\n" "site_manager"          "$CUSTOM_ROLE_SITE_MANAGER"
printf "    %-22s = %s\n" "project_coordinator"   "$CUSTOM_ROLE_PROJECT_COORDINATOR"
echo ""
echo "==> Department UUIDs (live from catalog_admin):"
printf "    %-22s = %s\n" "ENGINEERING"  "$DEPT_ENGINEERING"
printf "    %-22s = %s\n" "FINANCE"      "$DEPT_FINANCE"
printf "    %-22s = %s\n" "PROCUREMENT"  "$DEPT_PROCUREMENT"
printf "    %-22s = %s\n" "LEGAL"        "$DEPT_LEGAL"
printf "    %-22s = %s\n" "TENDER_BD"    "$DEPT_TENDER_BD"
echo ""
echo "==> Ready for manual testing. Use the UUIDs above in your HTTP requests."
echo "    Quick-start curl (GM-6 GET tenant-roles for TENANT_ALPHA):"
echo "      curl -s -H 'x-tenant-id: $TENANT_ALPHA' \\"
echo "              -H 'x-user-id: 00000000-0000-0000-0000-000000000001' \\"
echo "              -H 'x-tenant-roles: tenant_admin' \\"
echo "              http://localhost:8085/api/v1/tenants/$TENANT_ALPHA/group-mappings/tenant-roles | jq ."
