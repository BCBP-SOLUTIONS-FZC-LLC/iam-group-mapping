---
name: Bug report
about: Report a defect in the group-mapping-jit-config service (HTTP API, event consumption, caching, or database layer)
title: '[BUG] '
labels: bug
assignees: ''
---

## Description
A clear description of the bug.

## Service version
`github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping` — tag / commit SHA:

## Go version
`go version goX.Y.Z ...`

## Environment
- [ ] Local dev (`make run`)
- [ ] Docker Compose (`make compose-up`)
- [ ] Staging
- [ ] Production

## Affected area
- [ ] Public HTTP API (endpoint: `METHOD /api/v1/tenants/:id/group-mappings/...`)
- [ ] Internal HTTP API (`POST /internal/tenants/:id/group-resolution`)
- [ ] TenantMembershipsPurged consumer (tenant-lifecycle-groupmap-q)
- [ ] Cache (Valkey — gm:departments / gm:mappings)
- [ ] Catalog Service client (GM-4 department validation)
- [ ] Database / migrations / RLS

## Steps to reproduce
1.
2.
3.

## Expected behaviour
What you expected to happen.

## Actual behaviour
What actually happened. Include error messages, HTTP status codes, log output, or stack traces.

```
// paste relevant log output or error here
```

## Minimal reproduction
```
// paste the smallest curl command, request payload, or Go snippet that triggers the bug
```

## Additional context
Any other relevant context (Postgres version, whether RLS was involved, tenant/group names if not sensitive, related issues).
