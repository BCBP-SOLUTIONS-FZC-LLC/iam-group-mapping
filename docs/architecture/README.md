# Architecture diagrams

Standalone Mermaid source files for `ARCHITECTURE.md`. Each `.mmd` file is embedded as a fenced code block in the parent document with a `> Source:` back-reference.

| File | Diagram | Embedded in |
|------|---------|------------|
| [`layer-model.mmd`](mermaid/layer-model.mmd) | Clean Architecture layer graph | ARCHITECTURE.md §Layer model |
| [`package-dependencies.mmd`](mermaid/package-dependencies.mmd) | Go import graph | ARCHITECTURE.md §Package dependency graph |
| [`request-flow.mmd`](mermaid/request-flow.mmd) | HTTP request lifecycle (middleware, RBAC, RLS) | ARCHITECTURE.md §Request flow |
| [`reconcile-write-flow.mmd`](mermaid/reconcile-write-flow.mmd) | Full-replacement reconcile PUT (GM-2/GM-4/GM-5), including the in-transaction audit outbox enqueue | ARCHITECTURE.md §Reconcile write flow |
| [`event-consumer-flow.mmd`](mermaid/event-consumer-flow.mmd) | SQS consume → Glue header strip (`GlueDecodeCodec`) → DLQ forwarding (malformed bodies, 5th delivery, permanent rejects) → schema check → idempotency check → one-transaction purge cascade with its `config.group_mapping.purged` audit entry | ARCHITECTURE.md §Event consumer flow |
| [`cache-strategy.mmd`](mermaid/cache-strategy.mmd) | Cache keys, TTLs, read/write/invalidation paths | ARCHITECTURE.md §Cache strategy |
| [`rls-guc-flow.mmd`](mermaid/rls-guc-flow.mmd) | RLS GUC injection per transaction, fail-closed | ARCHITECTURE.md §Row-Level Security |
| [`observability-stack.mmd`](mermaid/observability-stack.mmd) | OTel + Prometheus + structured logs | ARCHITECTURE.md §Observability stack |

To render locally, open any `.mmd` file in a Mermaid-aware IDE (VS Code + Mermaid Preview, IntelliJ + Mermaid plugin) or paste into [mermaid.live](https://mermaid.live).
