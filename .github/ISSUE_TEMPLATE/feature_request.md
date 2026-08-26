---
name: Feature request
about: Propose a new endpoint, domain field, validation rule, or service behaviour
title: '[FEAT] '
labels: enhancement
assignees: ''
---

## Problem / motivation
What problem does this solve? Which callers or use cases are affected (tenant-admin UI, JIT resolution callers, the offboarding consumer)?

## Proposed solution
Describe the API or behaviour change you'd like.

```
// Example: new endpoint, request/response shape, or domain type
```

## Affected areas
- [ ] Public HTTP API (new or changed GM-1..GM-6 endpoint)
- [ ] Internal HTTP API (GM-I1 group resolution)
- [ ] Domain model (new field or entity in `internal/core/domain`)
- [ ] Database schema (new migration required)
- [ ] Event contract (this service only ever *consumes* `TenantMembershipsPurged` — it publishes zero events; a change here should not introduce a producer)
- [ ] Cache strategy (gm:departments / gm:mappings TTLs or invalidation)
- [ ] Catalog Service integration
- [ ] Helm / deployment config

## Alternatives considered
Other approaches you evaluated and why you ruled them out.

## Acceptance criteria
- [ ]
- [ ]
- [ ]

## Additional context
Links to related issues or prior art.
