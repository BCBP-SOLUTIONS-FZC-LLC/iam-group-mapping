#!/usr/bin/env bash
# 04-catalog-roles.sh — Creates the roles table in catalog_admin and seeds
# platform default roles with FIXED UUIDs for local development.
#
# Why this exists: the iam-catalog-admin:main Docker image only includes
# migrations up to v4; migration 000005_roles.up.sql (ADR-0009) is not yet
# in the published image. This script fills that gap so make seed works
# without requiring a newer catalog-admin build.
#
# Fixed UUID scheme: 00000001-0001-0001-0001-00000000000N
# These are stable across docker compose down -v + make docker-up cycles.
set -euo pipefail

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname catalog_admin <<'EOSQL'

CREATE TABLE IF NOT EXISTS public.roles (
    id              uuid        NOT NULL DEFAULT gen_random_uuid(),
    name            text        NOT NULL,
    display_name    text        NOT NULL,
    tenant_id       uuid,
    requires_mfa    boolean     NOT NULL DEFAULT false,
    is_active       boolean     NOT NULL DEFAULT true,
    is_assignable   boolean     NOT NULL DEFAULT true,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT roles_pkey                   PRIMARY KEY (id),
    CONSTRAINT uq_role_name_tenant          UNIQUE (name, tenant_id),
    CONSTRAINT roles_name_not_empty         CHECK (name <> ''),
    CONSTRAINT roles_display_name_not_empty CHECK (display_name <> ''),
    CONSTRAINT roles_name_format            CHECK (name ~ '^[a-z0-9_]{1,64}$')
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_roles_name_platform_default
    ON public.roles (name) WHERE tenant_id IS NULL;

CREATE INDEX IF NOT EXISTS idx_roles_tenant_id ON public.roles (tenant_id);
CREATE INDEX IF NOT EXISTS idx_roles_is_active  ON public.roles (is_active);

-- Platform default roles with fixed UUIDs (tenant_id IS NULL = global).
-- ON CONFLICT DO NOTHING so catalog-admin's own migration is safe to re-apply.
INSERT INTO public.roles (id, name, display_name, tenant_id, requires_mfa, is_assignable) VALUES
    ('00000001-0001-0001-0001-000000000001', 'tenant_owner',      'Tenant Owner',      NULL, true,  true),
    ('00000001-0001-0001-0001-000000000002', 'tenant_admin',      'Tenant Admin',      NULL, true,  true),
    ('00000001-0001-0001-0001-000000000003', 'tender_admin',      'Tender Admin',      NULL, false, true),
    ('00000001-0001-0001-0001-000000000004', 'director',          'Director',          NULL, true,  true),
    ('00000001-0001-0001-0001-000000000005', 'managing_director', 'Managing Director', NULL, true,  true),
    ('00000001-0001-0001-0001-000000000006', 'member',            'Member',            NULL, false, false)
ON CONFLICT (name) WHERE tenant_id IS NULL DO NOTHING;

EOSQL

echo "04-catalog-roles.sh: roles table seeded in catalog_admin"
