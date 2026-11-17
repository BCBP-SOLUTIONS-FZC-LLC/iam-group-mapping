---
name: oq-response
description: Draft Group Mapping's written reply to a cross-team open question (PA-OQ-n, AL-Qn, TAC-Qn, an LLD review item) addressed to this service. Verifies every claim in the question against this repo's code and the sibling repos and documents, states a decision with conditions, lists corrections to the other team's LLD, and writes a response file in the format of platform/pa-oq-8-tender-acl-response.md. Use when the user pastes an open-question row or asks for Group Mapping's position on one.
argument-hint: "<question id and text, or a path to the doc that holds it>"
---

# Open-question response for iam-group-mapping

Input: `$ARGUMENTS` — the question row (id, text, owner, status, any recommendation), or the document that holds it.

The workspace layout this skill relies on:
- this repo: `/Users/vijayaragavan/XPertPMS/IAM/iam-group-mapping`
- sibling IAM services: `/Users/vijayaragavan/XPertPMS/IAM/iam-*` (Audit Log's taxonomy is `iam-audit-log/api/taxonomy.json` and `internal/core/domain/taxonomy.go`; its admitted callers are in `iam-audit-log/deploy/helm/values.yaml`)
- platform LLDs and earlier replies: `/Users/vijayaragavan/XPertPMS/platform/` (e.g. `platform-lld-audit.md`, `platform-team-open-items.md`, `pa-oq-8-tender-acl-response.md`)
- HLDs: `/Users/vijayaragavan/XPertPMS/IAM/iam-hld-*.md`

If a path has moved, find it with Glob before giving up.

## 1. Find the question and its context

- Locate the question's row and every section it cites in the source document (Grep the id, then read the cited sections in full — e.g. "§18.4" means read §18.4, and also §16.1 where open items usually live).
- Read any earlier reply to a sibling question it references ("same problem as PA-OQ-8") — that reply sets the format and the bar for conditions.

## 2. Verify every factual claim against code

For each claim the question or the cited sections make about Group Mapping, find the code that proves or disproves it and note `file:line`. Typical places:
- HTTP handlers: `internal/adapter/inbound/http/`; the audit record: `internal/core/port/audit.go`, `withWriteAudit` in the service, `Auditor.record` in the repositories
- outbound clients: `internal/adapter/outbound/{catalogclient,valkey,postgres}/` (Audit Log entries: `postgres/audit.go`, platform-audit outbox)
- service logic: `internal/core/service/group_mapping_service.go`
- DB roles, RLS, grants: `internal/adapter/outbound/postgres/migrations/0001_init.up.sql`, `0002_audit_outbox.up.sql`, `tenanttx.go`
- config and defaults: `cmd/group-mapping/config.go`, `.env.example`
- consumers and dedup: `internal/adapter/inbound/consumer/` (note: `inbox.Handler` is check-then-mark, *not* the same transaction as the handler)
- release state: `git tag`, `CHANGELOG.md` `[Unreleased]`, `VERSIONING.md`

Also verify claims the other side makes about *its* system when our answer depends on them (library release status, taxonomy entries, admission lists, BYPASSRLS requirements).

Record anything in the source document that is **wrong about Group Mapping** — these become the "Corrections" section.

## 3. Decide, then ask only if needed

Form a recommendation (accept / accept with conditions / reject / needs discussion). Conditions are things the other team must provide for us to proceed, each concrete and testable (e.g. "a non-BYPASSRLS drainer role supported by `NewRunner`", "a tagged `v0.1.0`").

If the decision trades off something this repo has deliberately chosen (no BYPASSRLS runtime role, zero published events, GM-I1 never cached, full-replacement PUTs), say so explicitly and keep the existing invariant unless the user says otherwise. Ask the user only when the decision genuinely hinges on product or ownership intent the code can't answer.

## 4. Write the response

Write `/Users/vijayaragavan/XPertPMS/platform/<id-lowercase>-group-mapping-response.md` (or next to the source document if it lives elsewhere). Do not overwrite an existing file without showing the user its current content first.

Sections, in order:
1. Header: From (`iam-group-mapping`), To, Date (today), Re (document + sections).
2. **Decision** — one paragraph, plus the suggested status line.
3. **Why** — numbered reasons, each backed by a `file:line` or a fact checked in step 2.
4. **Conditions** — C-1, C-2, … each with the concrete ask.
5. **Corrections** — every wrong statement about this service in the source document, with the true statement and its proof.
6. Optional proposals — clearly marked optional, with what they depend on.
7. **What Group Mapping will change** — table by area. Always consider: migrations (`0001_init` while the service is undeployed), RLS + grants, the service/port/adapter split (arch-lint), `main.go` wiring and shutdown order, config/Helm, `deploy/monitoring/metrics-inventory.yaml` and alerts (`make metrics-check`), tests (unit, integration, RLS, fault injection for the ≥ 98% coverage gate), docs (LLD revision row, README env table, CHANGELOG, ARCHITECTURE, `.claude/*.md`).
8. **Effect on Group Mapping's own design** — which invariants change and which are explicitly kept.
9. **Requested updates to the other LLD** — numbered, by section.

Style: plain, specific, no marketing. Code identifiers in backticks. Every claim about code carries a path.

## 5. Report back

In chat: the decision in one line, the file path, the conditions, the corrections, and anything the user should decide before sending (optional sections, judgement calls). Do not send the response anywhere or edit the other team's document unless asked.
