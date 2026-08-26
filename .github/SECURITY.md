# Security Policy

## Supported Versions

| Version | Supported |
|---------|-----------|
| 1.x     | ✅ Active |

Older major versions are not patched. Deploy the latest 1.x image.

## Reporting a Vulnerability

**Do not open a public GitHub issue for security vulnerabilities.**

Email: vijay@bcbpsolutions.com
Subject: `[group-mapping-jit-config] Security vulnerability`

Include in your report:
- Description of the vulnerability and the affected component (HTTP handler, RLS policy, consumer, cache, catalog client, etc.)
- Steps to reproduce
- Potential impact (RLS bypass, tenant data leakage, privilege escalation via a group mapping, DoS, etc.)
- Suggested fix or patch (if any)

### Response timeline

| Step | Target |
|------|--------|
| Initial acknowledgement | 48 hours |
| Severity assessment | 5 business days |
| Patch release (critical/high) | 14 days |
| Public disclosure | After patch ships |

We follow responsible disclosure. Reporters will be credited in release notes unless anonymity is requested.

## Scope

Areas of particular sensitivity in this service:

- **Row-Level Security (RLS)** — tenant isolation for group_dept_role_mappings, group_tenant_role_mappings, and group_dept_mappings is enforced entirely at the Postgres layer via `FORCE ROW LEVEL SECURITY`; a bypass would expose or let one tenant modify another tenant's group-to-role mappings.
- **GUC binding under connection pooling** — `app.tenant_id` is bound transaction-locally via `pgcommon.WithTenantTx` (`SELECT set_config('app.tenant_id', $1, true)`). An incorrect or leaked value under PgBouncer-style connection reuse would allow cross-tenant access; see `test/rls/` for the fail-closed and no-leak test cases this guards against.
- **Internal JIT resolution endpoint** — `POST /internal/tenants/:id/group-resolution` is mTLS-only with no JWT validation by design; it relies entirely on network-layer trust (mesh mTLS + NetworkPolicy) plus RLS for tenant isolation. Any exposure of this route beyond the mesh is a critical finding.
- **Tenant offboarding cascade** — the `TenantMembershipsPurged` consumer deletes all of a tenant's mappings. An attacker able to forge or replay this event for an arbitrary `tenant_id` could destroy another tenant's configuration; idempotency (`processed_events`) is a correctness/dedup mechanism, not an authentication boundary — the authentication boundary is the SQS queue's IAM policy (see `deploy/iam/`).
- **Catalog Service trust** — GM-4 department validation trusts the Catalog Service's response as authoritative; a compromised or spoofed Catalog Service could mark inactive/nonexistent departments as valid.
